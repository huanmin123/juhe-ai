package gatewaypreauth

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/gorilla/websocket"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

const (
	responsesRoot     = "/v1/responses"
	responsesCompact  = responsesRoot + "/compact"
	responsesResource = responsesRoot + "/{resource}"

	chatCompletionsRoot     = "/v1/chat/completions"
	chatCompletionsResource = chatCompletionsRoot + "/{resource}"
)

// rejectionFamily 标识本地非 POST 拒绝面覆盖的路径族（T420/T421）：responses
// 与 chat_completions 共用同一条拒绝通道，族决定错误码、文案、WS 例外与观测
// stage；空族表示不拦截（沿用原派发契约）。
type rejectionFamily string

const (
	rejectionFamilyResponses       rejectionFamily = "responses"
	rejectionFamilyChatCompletions rejectionFamily = "chat_completions"
)

// rejectionPath 是单一判定函数的产物：family 空 = 不拦截；path 是脱敏规范
// 路径（根 / compact / 子路径 {resource}）。失败用量、审计、观测与阶段日志
// 只保留它，不带原始资源 ID、query、User-Agent。
type rejectionPath struct {
	family rejectionFamily
	path   string
}

// 只识别规范路径段。Path 不含 query，保留段内转义；根入口可能已由 mux 补上 /v1。
// POST（包括尚未单独建模的子路径）完全沿用原派发契约。方法判定为精确比较
// （Method != "POST"：HEAD/OPTIONS 归非 POST）；路径归一只剥一个尾斜杠、
// 只去一个 /v1 前缀（/v1/responses//、/v1/chat/completions// 归子路径）；
// 大小写敏感；/v1/chat/completions-extra 这类仅文本延伸不命中；query 不参与
// 判定。无版本根形态（适配器补 /v1 后）与 /v1 形态进同一判定。
func rejectionPathFor(req *GatewayRequest) rejectionPath {
	if req == nil || req.HTTP == nil || req.HTTP.Method == http.MethodPost {
		return rejectionPath{}
	}
	path := strings.TrimSuffix(req.Path(), "/")
	if strings.HasPrefix(path, "/v1/") {
		path = strings.TrimPrefix(path, "/v1")
	}
	switch {
	case path == "/responses":
		return rejectionPath{family: rejectionFamilyResponses, path: responsesRoot}
	case path == "/responses/compact":
		return rejectionPath{family: rejectionFamilyResponses, path: responsesCompact}
	case strings.HasPrefix(path, "/responses/"):
		return rejectionPath{family: rejectionFamilyResponses, path: responsesResource}
	case path == "/chat/completions":
		return rejectionPath{family: rejectionFamilyChatCompletions, path: chatCompletionsRoot}
	case strings.HasPrefix(path, "/chat/completions/"):
		return rejectionPath{family: rejectionFamilyChatCompletions, path: chatCompletionsResource}
	default:
		return rejectionPath{}
	}
}

// RequestForObservation 为本地拒绝提供不含请求头、正文、查询串与资源 ID 的视图。
// 保留请求上下文，失败用量仍由同一 HTTP 完成信号驱动。其他请求复用原对象。
func RequestForObservation(req *GatewayRequest) *GatewayRequest {
	if rejection := rejectionPathFor(req); rejection.family != "" {
		return redactedResponsesRequest(req, rejection.path)
	}
	return req
}

func redactedResponsesRequest(req *GatewayRequest, path string) *GatewayRequest {
	r := &http.Request{Method: req.HTTP.Method, URL: &url.URL{Path: path}, RequestURI: path, RemoteAddr: req.HTTP.RemoteAddr}
	return &GatewayRequest{HTTP: r.WithContext(req.HTTP.Context()), ClientIP: req.ClientIP, RemoteAddr: req.RemoteAddr, Observer: req.Observer}
}

func (s *Service) rejectResponsesMethod(rejection rejectionPath, input PreflightInput, failureReq *GatewayRequest, usage GatewayFailureUsageContext, profile string) {
	path := failureReq.PathAndQuery()
	status, code, message := http.StatusMethodNotAllowed, "responses_method_not_allowed", "此 Responses 端点仅支持 HTTP POST 请求"
	stage := "responses.rejected"
	allowPost := true
	switch rejection.family {
	case rejectionFamilyChatCompletions:
		// chat 族无 WS 426 特例：一律按根 405 / 子路径 404。
		stage = "chat_completions.rejected"
		code, message = "chat_completions_method_not_allowed", "此 Chat Completions 端点仅支持 HTTP POST 请求"
		if path == chatCompletionsResource {
			status, code, message = http.StatusNotFound, "chat_completions_resource_unsupported", "网关不支持 Chat Completions 资源取回、轮询或删除"
			allowPost = false
		}
	case rejectionFamilyResponses:
		switch {
		case path == responsesResource:
			status, code, message = http.StatusNotFound, "responses_resource_unsupported", "网关不支持 Responses 资源取回、轮询或删除"
			allowPost = false
		case path == responsesRoot && input.Req.HTTP.Method == http.MethodGet && websocket.IsWebSocketUpgrade(input.Req.HTTP):
			// Codex 将握手阶段的 426 视作 HTTP 回退信号。保持 HTTP 响应，不升级连接。
			status, code, message = http.StatusUpgradeRequired, "responses_websocket_unsupported", "网关不支持 Responses WebSocket，请改用 HTTP POST，流式响应可使用 SSE"
			allowPost = false
		}
	}
	if allowPost {
		input.Res.Header().Set("Allow", http.MethodPost)
		// T420：405 是显式方法契约，先向 kernel 豁免全局 405→404 改写
		//（TrackingWriter → compressionWriter → methodContractWriter 逐层转发；
		// 非 kernel 装配的 writer 为 no-op）。404/426 分支不需要。
		kernel.MarkExplicitMethodContract(input.Res)
	}
	fields := map[string]any{"traceId": input.TraceID, "requestId": input.Req.ObservedRequestID(), "endpoint": usage.Endpoint, "statusCode": status, "errorCode": code}
	switch profile {
	case "codex", "generic_openai", "claude_code", "generic_anthropic", "gemini_cli", "generic_gemini":
		fields["clientProfile"] = profile
	}
	s.Observability.LogRequestStage(stage, fields, "expected_failure", s.StartedAt())
	s.Responses.SendGatewayFailureResponse(FailureResponseInput{
		Req: failureReq, Res: input.Res, AuditCapture: input.AuditCapture,
		UsageContext: usage, StartedAt: input.StartedAt, StatusCode: status,
		ResponsePayload: GatewayErrorPayloadOf(message, "invalid_request_error", code),
		Audit:           FailureAudit{Outcome: AuditOutcomeGatewayFailed, ErrorPhase: "request_validation", ErrorCode: code, ErrorMessage: message},
	})
}
