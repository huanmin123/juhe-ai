package gatewaypreauth

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/gorilla/websocket"
)

const (
	responsesRoot     = "/v1/responses"
	responsesCompact  = responsesRoot + "/compact"
	responsesResource = responsesRoot + "/{resource}"
)

// 只识别规范路径段。Path 不含 query，保留段内转义；根入口可能已由 mux 补上 /v1。
// POST（包括尚未单独建模的子路径）完全沿用原派发契约。
func responsesRejectionPath(req *GatewayRequest) string {
	if req == nil || req.HTTP == nil || req.HTTP.Method == http.MethodPost {
		return ""
	}
	path := strings.TrimSuffix(req.Path(), "/")
	if strings.HasPrefix(path, "/v1/") {
		path = strings.TrimPrefix(path, "/v1")
	}
	switch {
	case path == "/responses":
		return responsesRoot
	case path == "/responses/compact":
		return responsesCompact
	case strings.HasPrefix(path, "/responses/"):
		return responsesResource
	default:
		return ""
	}
}

// RequestForObservation 为本地拒绝提供不含请求头、正文、查询串与资源 ID 的视图。
// 保留请求上下文，失败用量仍由同一 HTTP 完成信号驱动。其他请求复用原对象。
func RequestForObservation(req *GatewayRequest) *GatewayRequest {
	if path := responsesRejectionPath(req); path != "" {
		return redactedResponsesRequest(req, path)
	}
	return req
}

func redactedResponsesRequest(req *GatewayRequest, path string) *GatewayRequest {
	r := &http.Request{Method: req.HTTP.Method, URL: &url.URL{Path: path}, RequestURI: path, RemoteAddr: req.HTTP.RemoteAddr}
	return &GatewayRequest{HTTP: r.WithContext(req.HTTP.Context()), ClientIP: req.ClientIP, RemoteAddr: req.RemoteAddr}
}

func (s *Service) rejectResponsesMethod(input PreflightInput, failureReq *GatewayRequest, usage GatewayFailureUsageContext, profile string) {
	path := failureReq.PathAndQuery()
	status, code, message := http.StatusMethodNotAllowed, "responses_method_not_allowed", "此 Responses 端点仅支持 HTTP POST 请求"
	switch {
	case path == responsesResource:
		status, code, message = http.StatusNotFound, "responses_resource_unsupported", "网关不支持 Responses 资源取回、轮询或删除"
	case path == responsesRoot && input.Req.HTTP.Method == http.MethodGet && websocket.IsWebSocketUpgrade(input.Req.HTTP):
		// Codex 将握手阶段的 426 视作 HTTP 回退信号。保持 HTTP 响应，不升级连接。
		status, code, message = http.StatusUpgradeRequired, "responses_websocket_unsupported", "网关不支持 Responses WebSocket，请改用 HTTP POST，流式响应可使用 SSE"
	default:
		input.Res.Header().Set("Allow", http.MethodPost)
	}
	fields := map[string]any{"traceId": input.TraceID, "endpoint": usage.Endpoint, "statusCode": status, "errorCode": code}
	switch profile {
	case "codex", "generic_openai", "claude_code", "generic_anthropic", "gemini_cli", "generic_gemini":
		fields["clientProfile"] = profile
	}
	s.Observability.LogRequestStage("responses.rejected", fields, "expected_failure", s.StartedAt())
	s.Responses.SendGatewayFailureResponse(FailureResponseInput{
		Req: failureReq, Res: input.Res, AuditCapture: input.AuditCapture,
		UsageContext: usage, StartedAt: input.StartedAt, StatusCode: status,
		ResponsePayload: GatewayErrorPayloadOf(message, "invalid_request_error", code),
		Audit:           FailureAudit{Outcome: AuditOutcomeGatewayFailed, ErrorPhase: "request_validation", ErrorCode: code, ErrorMessage: message},
	})
}
