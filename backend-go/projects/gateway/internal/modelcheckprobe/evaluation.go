package modelcheckprobe

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

// Evaluation is credential-free evidence suitable for durable projection.
// 2026-12-17 通用化契约：模型检测不再逐项打分——题库是唯一质量分（owner 侧
// 聚合），探针层只输出 Kind/Status/Evidence；Evidence 保留通用模型匹配/输出
// 匹配/请求失败/重试/超时等证据。所有 Evaluate* 不得输出任何数值
// score/maxScore 键。
type Evaluation struct {
	Kind     string
	Status   string
	Evidence map[string]any
}

// ProtocolBasicExpectedOutput 是 protocol_basic 的固定回复契约（设计 §5.2）。
const ProtocolBasicExpectedOutput = "OK-MODEL-CHECK"

// ProtocolStreamExpectedOutput 是 SSE 模式 protocol_stream 的固定回复契约。
const ProtocolStreamExpectedOutput = "STREAM-OK"

func EvaluateBasic(result Result, expectedModel string) Evaluation {
	if !result.Success {
		return requestFailureEvaluation("protocol_basic", result, expectedModel)
	}
	responseModel, matched, modelMismatch := matchProbeResponseModel(result, expectedModel)
	outputMatches := strings.TrimSpace(result.Output) == ProtocolBasicExpectedOutput
	evidence := probeModelEvidence(result, expectedModel, responseModel, matched, modelMismatch)
	evidence["success"], evidence["outputMatches"] = result.Success, outputMatches
	// 状态矩阵（设计 §5.2/§6，消费方固定按此定级）：
	//   - passed：完整 200 且模型匹配 + 固定输出；
	//   - failed + modelMismatch：完整 200 的模型冲突（硬异常证据，success 恒
	//     true、responseModel 非空）；
	//   - warning：完整 200、success=true 的中性门失败——模型匹配但输出不符
	//     固定文本，或模型字段缺失但输出匹配；
	//   - 其余完整 200 非 mismatch 失败（内容/解析/模型缺失且输出不符）：failed。
	//   - 请求失败/非 200/不完整/terminal/模型不可用：requestFailureEvaluation
	//     的 skipped + requestFailure（核心传输不可用）。
	status := "failed"
	switch {
	case modelMismatch:
		status = "failed"
	case matched && outputMatches:
		status = "passed"
	case outputMatches || matched:
		status = "warning"
	}
	return withRetryEvidence(Evaluation{Kind: "protocol_basic", Status: status, Evidence: evidence}, result)
}

// EvaluateProtocolStream evaluates the independent STREAM-OK probe that is
// issued when the resolved account health-check mode is streaming. It is kept
// separate from the basic probe: a successful basic response does not prove
// that the provider can emit the stream framing required by the target.
//
// 状态矩阵（设计 §5.2）：完整 200 且 STREAM-OK 匹配 + 无 modelMismatch =>
// passed；完整 200 且 modelMismatch => failed（硬异常证据，success 恒 true）；
// 完整 200 内容/格式/终态结构失败（无 modelMismatch）=> failed/warning（辅助
// 失败，不硬异常、不停顿）；skipped/requestFailure/terminal => 核心传输不可用。
func EvaluateProtocolStream(result Result, expectedModel string, protocol modelcheckprotocol.Protocol) Evaluation {
	kind := "protocol_stream"
	if protocol == modelcheckprotocol.ProtocolOpenAIResponses {
		// Responses 历史别名：仅 SSE 模式语义下保留，供 owner 聚合与窄谓词识别。
		kind = "responses_stream"
	}
	if !result.Success {
		return requestFailureEvaluation(kind, result, expectedModel)
	}
	responseModel, matchedModel, modelMismatch := matchProbeResponseModel(result, expectedModel)
	outputMatches := strings.TrimSpace(result.Output) == ProtocolStreamExpectedOutput
	evidence := probeModelEvidence(result, expectedModel, responseModel, matchedModel, modelMismatch)
	evidence["success"], evidence["expectedOutput"], evidence["outputMatches"] = result.Success, ProtocolStreamExpectedOutput, outputMatches
	status := "failed"
	switch {
	case modelMismatch:
		status = "failed"
	case matchedModel && outputMatches:
		status = "passed"
	case outputMatches || matchedModel:
		// 模型字段缺失但输出匹配，或模型匹配但输出不符固定文本：中性辅助失败。
		status = "warning"
	}
	return withRetryEvidence(Evaluation{Kind: kind, Status: status, Evidence: evidence}, result)
}

// EvaluateStream is retained as the Responses-specific convenience used by
// callers that do not need to select a protocol item type.
func EvaluateStream(result Result, expectedModel string) Evaluation {
	return EvaluateProtocolStream(result, expectedModel, modelcheckprotocol.ProtocolOpenAIResponses)
}

func EvaluateUsage(results []Result) Evaluation {
	for _, result := range results {
		if result.Success && len(result.Usage) > 0 {
			return Evaluation{Kind: "usage_shape", Status: "passed", Evidence: map[string]any{"success": true, "usage": safeUsage(result.Usage)}}
		}
	}
	return Evaluation{Kind: "usage_shape", Status: "skipped", Evidence: map[string]any{"evidenceInsufficient": true, "excludedFromScoring": true}}
}

// requestFailureEvaluation keeps the request-failure convention: skipped with
// request-failure evidence for every transport-boundary failure (HTTP 非 200、
// 200 不完整/超限/模型不可用、terminal 等)。完整读取的 HTTP 200 质量失败按
// 既有剥离规则剥掉 requestFailure/excludedFromScoring/evidenceInsufficient
// 输出 failed：success 保留 true（完整 200 读取成功的事实），requestFailure
// 不置位，下游据此按基础内容门继续而不是判核心传输不可用。
func requestFailureEvaluation(kind string, result Result, expectedModel string) Evaluation {
	evidence := map[string]any{
		"success":              false,
		"requestFailure":       true,
		"excludedFromScoring":  true,
		"evidenceInsufficient": true,
		"expectedModel":        expectedModel,
		"responseModel":        result.ObservedModel,
		"httpStatus":           result.HTTPStatus,
	}
	if result.ErrorMessage != "" {
		evidence["error"] = result.ErrorMessage
	}
	if IsModelUnavailable(result, expectedModel) {
		evidence["modelUnavailable"] = true
		evidence["reason"] = "model_unavailable"
	}
	if result.Terminal || isTerminalProbeFailure(result) {
		evidence["terminalFailure"] = true
	}
	if shouldExposeAttemptDetails(result) {
		evidence["retryAttemptCount"] = result.RetryAttemptCount
		evidence["retryMaxAttempts"] = result.RetryMaxAttempts
		evidence["attemptStatusCodes"] = append([]int(nil), result.AttemptStatusCodes...)
		evidence["retryWaitMilliseconds"] = retryWaitMilliseconds(result.RetryWaitDurations)
		evidence["attempts"] = safeAttemptDetails(result.AttemptDetails)
	}
	// BUG-0292：Incomplete 200 属传输面失败，保持 skipped + 请求失败证据
	// 路径（terminalFailure 由上方 isTerminalProbeFailure 分支附加，进而
	// 触发 summary 的整轮 unavailable 口径），不得剥离后按内容 failed 输出；
	// 本分支仅服务于完整读取 200 的质量失败。200 响应体超过大小上限同样是
	// 传输面失败（设计 §1.2 明确不处罚），不能因为它没有设置 Incomplete 就
	// 落入内容 failed。
	if result.HTTPStatus == http.StatusOK && !result.Incomplete &&
		!IsModelUnavailable(result, expectedModel) && !isResponseLimitFailure(result) {
		delete(evidence, "requestFailure")
		delete(evidence, "excludedFromScoring")
		delete(evidence, "evidenceInsufficient")
		// 完整 HTTP 200 的内容/解析/格式失败：传输读取成功（success=true），
		// 失败属质量面；下游按 status=failed 的基础内容门/硬异常规则继续。
		evidence["success"] = true
		return Evaluation{Kind: kind, Status: "failed", Evidence: evidence}
	}
	return Evaluation{Kind: kind, Status: "skipped", Evidence: evidence}
}

func isResponseLimitFailure(result Result) bool {
	return result.ErrorMessage == "J3b upstream response exceeded limit"
}

func withRetryEvidence(item Evaluation, result Result) Evaluation {
	if shouldExposeAttemptDetails(result) {
		item.Evidence["retryAttemptCount"] = result.RetryAttemptCount
		item.Evidence["retryMaxAttempts"] = result.RetryMaxAttempts
		item.Evidence["attemptStatusCodes"] = append([]int(nil), result.AttemptStatusCodes...)
		item.Evidence["retryWaitMilliseconds"] = retryWaitMilliseconds(result.RetryWaitDurations)
		item.Evidence["attempts"] = safeAttemptDetails(result.AttemptDetails)
	}
	return item
}

// shouldExposeAttemptDetails preserves the historical evidence shape for an
// ordinary single-attempt quality result: attempts[] is the retry timeline, and
// emitting it for every policy-mode attempt would replace the item's evidence
// rendering in the UI. A single phase-budget timeout or an incomplete read is
// still worth exposing because timeoutPhase/semanticResultSeen are the key
// diagnostic evidence for the failure.
func shouldExposeAttemptDetails(result Result) bool {
	return result.RetryAttemptCount > 0 || result.TimeoutPhase != "" || result.Incomplete
}

func retryWaitMilliseconds(waits []time.Duration) []int64 {
	result := make([]int64, 0, len(waits))
	for _, wait := range waits {
		result = append(result, wait.Milliseconds())
	}
	return result
}

func safeAttemptDetails(details []AttemptDetail) []map[string]any {
	result := make([]map[string]any, 0, len(details))
	for _, detail := range details {
		item := map[string]any{"startedAt": detail.StartedAt.UTC().Format(time.RFC3339Nano), "durationMilliseconds": detail.Duration.Milliseconds(), "httpStatus": detail.HTTPStatus, "error": detail.Error, "semanticResultSeen": detail.SemanticResultSeen}
		if detail.TimeoutPhase != "" {
			item["timeoutPhase"] = detail.TimeoutPhase
		}
		result = append(result, item)
	}
	return result
}

func parseJSONObject(output string) map[string]any {
	output = strings.TrimSpace(output)
	var value map[string]any
	if json.Unmarshal([]byte(output), &value) == nil {
		return value
	}
	start, end := strings.Index(output, "{"), strings.LastIndex(output, "}")
	if start >= 0 && end > start && json.Unmarshal([]byte(output[start:end+1]), &value) == nil {
		return value
	}
	return nil
}

func safeUsage(value map[string]any) map[string]any {
	result := make(map[string]any)
	for _, key := range []string{"input_tokens", "output_tokens", "total_tokens", "prompt_tokens", "completion_tokens", "promptTokenCount", "candidatesTokenCount", "totalTokenCount"} {
		if number, ok := value[key].(float64); ok {
			result[key] = number
		}
	}
	return result
}

// matchProbeResponseModel mirrors the configured-mapping contract. A response
// may legitimately echo either the mapped upstream model or the public request
// model when Business explicitly configured that mapping.
func matchProbeResponseModel(result Result, expectedModel string) (responseModel string, matched, mismatch bool) {
	responseModel = strings.TrimSpace(result.ObservedModel)
	if responseModel == "" {
		return responseModel, false, false
	}
	matched = modelMatches(responseModel, expectedModel)
	if !matched && result.ModelMappingApplied && strings.TrimSpace(result.RequestModel) != "" {
		matched = modelMatches(responseModel, result.RequestModel)
	}
	return responseModel, matched, !matched
}

func probeModelEvidence(result Result, expectedModel, responseModel string, matched, mismatch bool) map[string]any {
	evidence := map[string]any{"expectedModel": expectedModel, "responseModel": responseModel, "matchedModel": matched, "modelMismatch": mismatch}
	if result.ModelMappingApplied {
		evidence["modelMappingApplied"] = true
	}
	if requestModel := strings.TrimSpace(result.RequestModel); requestModel != "" {
		evidence["requestModel"] = requestModel
	}
	return evidence
}

func list(value any) []any              { values, _ := value.([]any); return values }
func asRecord(value any) map[string]any { record, _ := value.(map[string]any); return record }
func asText(value any) string           { text, _ := value.(string); return text }
func modelMatches(actual, expected string) bool {
	actual, expected = strings.TrimSpace(actual), strings.TrimSpace(expected)
	if actual == "" || expected == "" {
		return false
	}
	if actual == expected {
		return true
	}
	prefix := expected + "-"
	if !strings.HasPrefix(actual, prefix) {
		return false
	}
	suffix := strings.TrimPrefix(actual, prefix)
	if len(suffix) < 10 || suffix[4] != '-' || suffix[7] != '-' {
		return false
	}
	for index, value := range suffix[:10] {
		if index == 4 || index == 7 {
			continue
		}
		if value < '0' || value > '9' {
			return false
		}
	}
	return len(suffix) == 10 || strings.ContainsRune("._-", rune(suffix[10]))
}
