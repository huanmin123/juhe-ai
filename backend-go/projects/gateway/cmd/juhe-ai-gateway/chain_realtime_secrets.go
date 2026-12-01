package main

// M5b realtime ephemeral token 签发端点（Realtime 设计 §2/§4）：
// POST /v1/realtime/client_secrets——API Key 认证沿 preauth（链入口
// PreResolveGatewayRuntime 已完成 Bearer 解析、IP 黑名单与用户请求限流
// 消费），body {"model":"gpt-realtime"}，响应 OpenAI 形态
// {"value":"<token>","expires_at":<unix 秒>}。模型门禁与 WS 面同口径
// （2026-12-01 C284）：须被调用方可见 audio 域账户支持项（exact/prefix）
// 声明，目录只作展示与计价。
//
// GET /v1/realtime WS 升级面（?token= 认证消费）属 chain_realtime.go 的 WS
// 桥接 handler，协议门只放行 client_secrets 精确路径（见
// gatewayopenai/endpoint.go）。
//
// 审计沿媒体任务面短路先例（chain_v1.go serveMediaJobTaskPlane）：绑定
// API Key 身份 + 状态码 Finalize 的最小收尾，不记请求/响应 body（token
// 值不进审计）。

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accountmodel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/realtimetoken"
)

// chainIsRealtimeClientSecretsPath 报告请求路径是否 realtime ephemeral token
// 签发端点（/v1/realtime/client_secrets，v1 前缀可剥；方法无关——非 POST
// 形态在 handler 内按 404 收敛，不落进派发链）。
func chainIsRealtimeClientSecretsPath(req *gatewaypreauth.GatewayRequest) bool {
	if req == nil {
		return false
	}
	path := gatewaypreauth.RequestPathWithoutQuery(req)
	return chainStripGatewayVersionPrefix(path) == "/realtime/client_secrets"
}

// serveRealtimeClientSecrets 处理签发请求（chain_v1 入口短路分支：preauth
// 认证完成、body 管道解析之后，派发预检之前）。签发是网关本地动作（不发起
// 上游账户尝试），按 2026-10-16 审计收录范围收窄不再落审计；链入口 defer 的
// CancelAuditCapture 对未 Finalize 的捕获兜底。
func (c *gatewayChain) serveRealtimeClientSecrets(ctx context.Context, req *gatewaypreauth.GatewayRequest, res *gatewaypreauth.TrackingWriter) {
	if req.MethodUpper() != http.MethodPost {
		// 签发端点唯一形态是 POST；其余方法维持链面 404 JSON 契约。
		writeChainNotFound(res)
		return
	}
	if c.realtimeTokens == nil {
		c.renderRealtimeSecretsError(res, http.StatusServiceUnavailable, "service_unavailable", "realtime token 服务未装配（需要 redis 运行态驱动）", "service_unavailable")
		return
	}
	if req.Runtime == nil || req.Runtime.APIKey == nil {
		c.renderRealtimeSecretsError(res, http.StatusUnauthorized, "invalid_request_error", "缺少网关 API Key 身份", "invalid_api_key")
		return
	}
	apiKey := req.Runtime.APIKey
	model, hasModel := gatewaypreauth.RequestModel(req)
	model = strings.TrimSpace(model)
	if !hasModel || model == "" {
		c.renderRealtimeSecretsError(res, http.StatusBadRequest, "invalid_request_error", "请求体必须携带非空 model 字段（realtime 会话模型）", "invalid_request_body")
		return
	}
	// 请求名本地语法校验（自定义模型与模型映射设计 §8.2）：非法名不进入声明
	// 判定，避免签出不可连接的 token。
	if err := accountmodel.ValidateRequestModelName(model); err != nil {
		c.renderRealtimeSecretsError(res, http.StatusBadRequest, "invalid_request_error",
			fmt.Sprintf("请求模型名非法：%s", model), "invalid_request")
		return
	}
	// 模型门禁（C284）：与 WS 面同一可见声明口径——须被调用方可见 audio 域
	// 账户支持项（exact/prefix）声明；目录不再要求，签发不涉及计价。
	declared, declarationErr := c.realtimeModelDeclared(ctx, apiKey, model)
	if declarationErr != nil {
		c.observability.Logger().Warn("realtime_client_secrets_declaration_check_failed", map[string]any{
			"event": "realtime_client_secrets_declaration_check_failed", "model": model, "error": declarationErr.Error(),
		}, "realtime 声明校验暂不可用")
		c.renderRealtimeSecretsError(res, http.StatusServiceUnavailable, "service_unavailable", "realtime 声明校验暂不可用", "service_unavailable")
		return
	}
	if !declared {
		c.renderRealtimeSecretsError(res, http.StatusNotFound, "invalid_request_error",
			fmt.Sprintf("请求模型不存在或不可用：%s", model), "model_not_found")
		return
	}
	issued, err := c.realtimeTokens.Issue(ctx, apiKey.ID, model)
	if err != nil {
		if errors.Is(err, realtimetoken.ErrInvalidInput) {
			c.renderRealtimeSecretsError(res, http.StatusBadRequest, "invalid_request_error", "请求体必须携带非空 model 字段（realtime 会话模型）", "invalid_request_body")
			return
		}
		// 其余（存储不可用/随机源失败）按 503 显式失败，不静默降级。
		c.renderRealtimeSecretsError(res, http.StatusServiceUnavailable, "service_unavailable", "realtime token 签发失败", "service_unavailable")
		return
	}
	// OpenAI client_secrets 响应形态：{"value","expires_at"}（expires_at 为
	// Unix 秒）。
	c.writeRealtimeSecretsJSON(res, http.StatusOK, map[string]any{
		"value":      issued.Value,
		"expires_at": issued.ExpiresAt,
	})
}

// renderRealtimeSecretsError 渲染 openai 形态错误包（沿媒体任务面错误形态）。
func (c *gatewayChain) renderRealtimeSecretsError(res *gatewaypreauth.TrackingWriter, status int, errorType, message, code string) {
	body := map[string]any{"error": map[string]any{"message": message, "type": errorType, "code": code}}
	c.writeRealtimeSecretsJSON(res, status, body)
}

// writeRealtimeSecretsJSON 写 JSON 响应（沿任务面 kernel.WriteJSON 形态）。
func (c *gatewayChain) writeRealtimeSecretsJSON(res *gatewaypreauth.TrackingWriter, status int, body map[string]any) {
	kernel.WriteJSON(res, status, body)
}
