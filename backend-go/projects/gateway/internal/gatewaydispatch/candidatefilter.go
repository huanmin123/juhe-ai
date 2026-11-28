package gatewaydispatch

import (
	"context"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
)

// filterOpenAIGatewayRequestCandidateAccounts, migrated from
// dispatch/candidate-filter.ts.

// CandidateFilterOutput mirrors RequestCandidateFilterResult.
type CandidateFilterOutput struct {
	// Outcome is 'accounts' | 'fallback' | 'completed'.
	Outcome       string
	Accounts      []AccountCandidate
	ModelPriority *gatewayrouting.GatewayAccountModelPriority
	// PreFilterSkipped 是能力 + 模型两层过滤的逐账户跳过明细（最终窗口
	// 之前的过滤层；W1b 续带出，见最终出口组装）。
	PreFilterSkipped []AccountSkip
	// Fallback variant
	Reason  string
	Context any
}

// CandidateFilterArgs mirrors the Node input object.
type CandidateFilterArgs struct {
	Req                                 *gatewaypreauth.GatewayRequest
	AuditCapture                        AuditCapture
	UsageContext                        gatewaypreauth.GatewayFailureUsageContext
	StartedAt                           int64
	RawCandidateAccounts                []AccountCandidate
	ClientStrategy                      gatewaypreauth.ClientStrategyContext
	SystemAccountID                     string
	APIKeyID                            string
	GroupID                             string
	ClientIP                            string
	Endpoint                            string
	BypassModelFilter                   bool
	RequestModelOverride                string
	RouteCoordinator                    gatewayrouting.GatewayRouteCoordinatorOwner
	RecoverUnavailableCandidateAccounts func(ctx context.Context) ([]AccountCandidate, error)
	LoadModelAwareCandidateAccounts     func(ctx context.Context, requestedModel, sourceEndpointFamily string) ([]AccountCandidate, error)
}

// requestCapabilityMismatchMessage mirrors requestCapabilityMismatchMessage.
// model_unsupported 特判（BUG-0261）：driver 能力判定链末段按账户支持模型
// 列表拒绝时（chain_driver.go gatewayRequestCapabilityMismatchReasonFor），
// 泛化协议文案会把模型问题误报成"请求路径或客户端协议"，客户端与排障均
// 无法定位；对齐模型过滤层文案（candfilters.go GatewayModelFilterFailureMessage）
// 带出请求模型。
func requestCapabilityMismatchMessage(reason string, requestedModel string) string {
	if reason == "anthropic_native_group_openai_compatible_request" {
		return "当前 API Key 绑定的是 Anthropic 原生分组，不兼容 Codex / OpenAI 请求路径；请改用 Anthropic /v1/messages 客户端，或绑定支持 OpenAI Responses / Chat Completions 的分组"
	}
	if reason == "model_unsupported" && trimString(requestedModel) != "" {
		return "当前分组无账户支持请求模型：" + trimString(requestedModel)
	}
	if reason == "speech_credentials_missing" {
		return "当前分组内的火山语音账户缺少 speech_token 凭据，无法承接语音请求"
	}
	if reason == "anthropic_native_unsupported" {
		return "请求模型仅由 Anthropic 原生账户承接，请改用 Anthropic /v1/messages 入口（或绑定支持 OpenAI Chat/Responses 的分组）"
	}
	if reason == "gemini_native_unsupported" {
		return "请求模型仅由 Gemini 原生账户承接，请改用 Gemini /v1beta/models/{model}:generateContent 入口（或绑定支持 OpenAI Chat/Responses 的分组）"
	}
	return "当前分组无账户支持请求路径或客户端协议"
}

// shouldReloadModelAwareCandidates mirrors shouldReloadModelAwareCandidates.
func shouldReloadModelAwareCandidates(requestedModel string, filter ModelFilterResult, loader func(ctx context.Context, requestedModel, sourceEndpointFamily string) ([]AccountCandidate, error)) bool {
	return requestedModel != "" && loader != nil &&
		filter.DirectMatchedCount == 0 && filter.MappingMatchedCount == 0
}

// FilterOpenAIGatewayRequestCandidateAccounts mirrors
// filterOpenAIGatewayRequestCandidateAccounts.
func (p *CandidatePipeline) FilterOpenAIGatewayRequestCandidateAccounts(ctx context.Context, input CandidateFilterArgs) (CandidateFilterOutput, error) {
	requestedModel := trimString(input.RequestModelOverride)
	if requestedModel == "" {
		if model, ok := gatewaypreauth.RequestModel(input.Req); ok {
			requestedModel = model
		}
	}
	sourceEndpointFamily := GatewayRequestEndpointFamily(input.Req)
	rawCandidateAccounts := input.RawCandidateAccounts
	if len(rawCandidateAccounts) == 0 && requestedModel != "" && input.LoadModelAwareCandidateAccounts != nil {
		loaded, err := input.LoadModelAwareCandidateAccounts(ctx, requestedModel, sourceEndpointFamily)
		if err != nil {
			return CandidateFilterOutput{}, err
		}
		if loaded != nil {
			rawCandidateAccounts = loaded
		}
	}
	if len(rawCandidateAccounts) == 0 {
		fallback, err := input.RouteCoordinator.RequestFallback(ctx, "no_candidate_accounts")
		if err != nil {
			return CandidateFilterOutput{}, err
		}
		if fallback.Attempted {
			return CandidateFilterOutput{Outcome: gatewaypreauth.CandidateOutcomeFallback, Reason: "no_candidate_accounts", Context: fallback.Context}, nil
		}
		if input.RecoverUnavailableCandidateAccounts != nil {
			recovered, err := input.RecoverUnavailableCandidateAccounts(ctx)
			if err != nil {
				return CandidateFilterOutput{}, err
			}
			if recovered != nil {
				rawCandidateAccounts = recovered
			}
		}
	}

	capabilityFilter := FilterGatewayAccountsByRequestCapability(
		input.Req, rawCandidateAccounts, p.engine.Driver,
		input.ClientStrategy.RequestClientCompatibility, "",
	)
	if capabilityFilter.SkippedCount > 0 {
		// W1b：逐账户跳过明细带出（加法键；截断保护见
		// AccountSkipsAuditMetadata）。
		skippedDetail, skippedTruncated := AccountSkipsAuditMetadata(capabilityFilter.Skipped)
		input.AuditCapture.AddGatewayMetadata("account_request_capability_filter", map[string]any{
			"skippedCount":               capabilityFilter.SkippedCount,
			"remainingCount":             len(capabilityFilter.Accounts),
			"reason":                     capabilityFilter.Reason,
			"requestClientCompatibility": input.ClientStrategy.RequestClientCompatibility,
			"skipped":                    skippedDetail,
			"skippedTruncated":           skippedTruncated,
		})
	}
	if len(rawCandidateAccounts) > 0 && len(capabilityFilter.Accounts) == 0 {
		reason := capabilityFilter.Reason
		if reason == "" {
			reason = "request_capability_mismatch"
		}
		fallback, err := input.RouteCoordinator.RequestFallback(ctx, reason)
		if err != nil {
			return CandidateFilterOutput{}, err
		}
		if fallback.Attempted {
			return CandidateFilterOutput{Outcome: gatewaypreauth.CandidateOutcomeFallback, Reason: reason, Context: fallback.Context}, nil
		}
		// 声明可见性（§8）：路由解析已按独立快照判定请求名是否有可见声明，
		// 无声明在进入派发前已 404。此处全拒只可能是可见声明的候选被能力/
		// 协议/mode 硬过滤（或本路径绕过 normal 路由的内部调度），按 503
		// model_target_group_unavailable 归类；不得再用当前候选集反推 404——
		// 候选集不含 cooldown/时间计划/schedulable 被过滤的可见账户。
		message := requestCapabilityMismatchMessage(reason, requestedModel)
		statusCode := 503
		errorType := "service_unavailable"
		// 语音凭据缺失是账户配置缺位（确定性）；原生协议不匹配（仅
		// Anthropic/Gemini 账户承接的模型走了 OpenAI Chat 入口）是客户端
		// 协议选择错误——两者都回 400 invalid_request_error，不退化成可
		// 重试 503（2026-11-06 C8 裁决）。
		switch reason {
		case "speech_credentials_missing", "anthropic_native_unsupported", "gemini_native_unsupported":
			statusCode = 400
			errorType = "invalid_request_error"
		}
		if err := input.RouteCoordinator.CompleteFailure(ctx, gatewayrouting.GatewayRouteFinalFailure{
			StatusCode: statusCode,
			Message:    message,
			ErrorType:  errorType,
			ErrorCode:  reason,
			ErrorPhase: "dispatch",
		}); err != nil {
			return CandidateFilterOutput{}, err
		}
		return CandidateFilterOutput{Outcome: gatewaypreauth.CandidateOutcomeCompleted}, nil
	}

	var modelFilter ModelFilterResult
	if input.BypassModelFilter {
		modelFilter = BypassGatewayModelFilter(capabilityFilter.Accounts, sourceEndpointFamily)
	} else {
		modelFilter = FilterGatewayAccountsByRequestedModel(capabilityFilter.Accounts, requestedModel, sourceEndpointFamily)
	}
	if shouldReloadModelAwareCandidates(requestedModel, modelFilter, input.LoadModelAwareCandidateAccounts) {
		modelAwareRawAccounts, err := input.LoadModelAwareCandidateAccounts(ctx, requestedModel, sourceEndpointFamily)
		if err != nil {
			return CandidateFilterOutput{}, err
		}
		if len(modelAwareRawAccounts) > 0 {
			modelAwareCapabilityFilter := FilterGatewayAccountsByRequestCapability(
				input.Req, modelAwareRawAccounts, p.engine.Driver,
				input.ClientStrategy.RequestClientCompatibility, "",
			)
			modelAwareModelFilter := FilterGatewayAccountsByRequestedModel(modelAwareCapabilityFilter.Accounts, requestedModel, sourceEndpointFamily)
			if modelAwareModelFilter.DirectMatchedCount > 0 ||
				modelAwareModelFilter.MappingMatchedCount > 0 ||
				(len(modelFilter.Accounts) == 0 && len(modelAwareModelFilter.Accounts) > 0) {
				capabilityFilter = modelAwareCapabilityFilter
				modelFilter = modelAwareModelFilter
				requestedModelAttribute := any(modelAwareModelFilter.RequestedModel)
				if requestedModelAttribute == "" {
					requestedModelAttribute = nil
				}
				familyAttribute := any(modelAwareModelFilter.SourceEndpointFamily)
				if familyAttribute == "" {
					familyAttribute = nil
				}
				reasonAttribute := any(modelAwareModelFilter.Reason)
				if reasonAttribute == "" {
					reasonAttribute = nil
				}
				input.AuditCapture.AddGatewayMetadata("account_model_candidate_window", map[string]any{
					"requestedModel":              requestedModelAttribute,
					"sourceEndpointFamily":        familyAttribute,
					"directMatchedCount":          modelAwareModelFilter.DirectMatchedCount,
					"mappingMatchedCount":         modelAwareModelFilter.MappingMatchedCount,
					"invalidModelConstraintCount": modelAwareModelFilter.InvalidModelConstraintCount,
					"remainingCount":              len(modelAwareModelFilter.Accounts),
				})
			}
		}
	}
	// SwitchTarget（切号冻结目标）：切号触发的候选窗口（组回退 preflight、
	// 模型感知 reload 重载结果）在产出前按冻结目标后置过滤；初始 preflight
	// 尚无账户完成构造（无冻结目标），此处惰性不参与（设计文档 §4）。
	if gate := SwitchTargetGateFromContext(ctx); gate != nil && gate.Frozen() {
		modelFilter.Accounts = gate.FilterAccounts(modelFilter.Accounts)
		if gate.Unresolved() && gate.MarkUnresolvedDiagnosed() {
			input.AuditCapture.AddGatewayMetadata("switch_target_unresolved", map[string]any{
				"reason":          "frozen_switch_target_unresolvable",
				"sourceAccountId": SwitchTargetGateSourceOf(gate),
				"stage":           "candidate_filter",
			})
		}
	}
	if modelFilter.SkippedCount > 0 || modelFilter.MappingMatchedCount > 0 {
		requestedModelAttribute := any(modelFilter.RequestedModel)
		if requestedModelAttribute == "" {
			requestedModelAttribute = nil
		}
		familyAttribute := any(modelFilter.SourceEndpointFamily)
		if familyAttribute == "" {
			familyAttribute = nil
		}
		reasonAttribute := any(modelFilter.Reason)
		if reasonAttribute == "" {
			reasonAttribute = nil
		}
		modelFilterMetadata := map[string]any{
			"requestedModel":              requestedModelAttribute,
			"sourceEndpointFamily":        familyAttribute,
			"skippedCount":                modelFilter.SkippedCount,
			"limitedAccountCount":         modelFilter.LimitedAccountCount,
			"invalidModelConstraintCount": modelFilter.InvalidModelConstraintCount,
			"directMatchedCount":          modelFilter.DirectMatchedCount,
			"mappingMatchedCount":         modelFilter.MappingMatchedCount,
			"remainingCount":              len(modelFilter.Accounts),
			"reason":                      reasonAttribute,
		}
		// W1b：逐账户跳过明细带出（reason 为 ModelSkipReason* 三分支稳定
		// 常量；加法键，截断保护见 AccountSkipsAuditMetadata）。
		if len(modelFilter.Skipped) > 0 {
			skippedDetail, skippedTruncated := AccountSkipsAuditMetadata(modelFilter.Skipped)
			modelFilterMetadata["skipped"] = skippedDetail
			modelFilterMetadata["skippedTruncated"] = skippedTruncated
		}
		input.AuditCapture.AddGatewayMetadata("account_model_filter", modelFilterMetadata)
	}
	if len(capabilityFilter.Accounts) > 0 && len(modelFilter.Accounts) == 0 {
		reason := modelFilter.Reason
		if reason == "" {
			reason = "unsupported_model"
		}
		fallback, err := input.RouteCoordinator.RequestFallback(ctx, reason)
		if err != nil {
			return CandidateFilterOutput{}, err
		}
		if fallback.Attempted {
			return CandidateFilterOutput{Outcome: gatewaypreauth.CandidateOutcomeFallback, Reason: reason, Context: fallback.Context}, nil
		}
		message := GatewayModelFilterFailureMessage(modelFilter)
		if err := input.RouteCoordinator.CompleteFailure(ctx, gatewayrouting.GatewayRouteFinalFailure{
			// §8：可见声明存在但候选被模型过滤耗尽 → 503
			// model_target_group_unavailable。404 model_not_found 由路由解析的
			// 声明可见性快照独占，派发层没有完整可见性总体，不得反推。
			StatusCode: 503,
			Message:    message,
			ErrorType:  "service_unavailable",
			ErrorCode:  gatewayrouting.FailCodeModelTargetGroupUnavailable,
			ErrorPhase: "dispatch",
		}); err != nil {
			return CandidateFilterOutput{}, err
		}
		return CandidateFilterOutput{Outcome: gatewaypreauth.CandidateOutcomeCompleted}, nil
	}

	return CandidateFilterOutput{
		Outcome:       gatewaypreauth.CandidateOutcomeAccounts,
		Accounts:      modelFilter.Accounts,
		ModelPriority: modelFilter.ModelPriority,
		// W1b 续：能力 + 模型两层过滤的逐账户跳过明细随出口带出（reload
		// 分支覆盖 capabilityFilter/modelFilter 后此处取最终值），经端口透
		// 传给决策摘要；只读投影，不改变过滤行为。
		PreFilterSkipped: append(append([]AccountSkip{}, capabilityFilter.Skipped...), modelFilter.Skipped...),
	}, nil
}
