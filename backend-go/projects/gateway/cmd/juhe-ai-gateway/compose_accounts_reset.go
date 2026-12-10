package main

// accounts RuntimeResetEffects composition bridge — the production assembly
// of the runtime-reset port (internal/accounts/runtime_reset_effects.go),
// following the migration wave's runtime-reset port assembly table:
//
//	ClearAccountRuntimeAvailability      → gatewayaccounteffects runtimekeys
//	                                       (GatewayAccountRuntimeClearTarget.ClearKeys)
//	                                       + the K5 runtime-cache invalidation
//	                                       (Node clearGatewayAccountRuntimeAvailabilityAsync)
//	ClearNormalRouteLatencyDegradation   → gatewayproxyhealth.LatencyDegradationService.
//	                                       ClearNormalRouteLatencyDegradationForAccount
//	DispatchAccountHealthCheck           → the request-failure health outbox
//	                                       writer (chain_request_failure_health.go):
//	                                       one account_health_probe_request_outbox
//	                                       row per dispatch, written in-process
//	                                       (jobs J1 Runner drains; Node
//	                                       dispatchAccountHealthCheck,
//	                                       internal-api service); fire-and-forget
//	                                       — a rejected dispatch logs and the
//	                                       reset continues
//
// Key 运行态端口（RevalidateAccountAPIKeyRuntimePool / LoadAPIKeyTransientStates
// / ClearAPIKeyFailureGuard / ClearAPIKeyTransientFailure /
// APIKeyPoolAllUnavailable）已随账户内多 Key 机制退役删除。
//
// The bridge is wired through accounts.Store.SetRuntimeResetEffects after the
// chain runtime services compose; the chain is always assembled since the
// 2026-09-21 JUHE_AI_GATEWAY_CHAIN_ENABLED switch removal, so the port is
// never nil in production.

import (
	"context"
	"log/slog"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaycodex"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproxyhealth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/inval"
	"github.com/huanminabc/juhe-ai/backend-go-platform/safego"
)

// newAccountsRuntimeResetBridge builds the RuntimeResetEffects port over the
// composed runtime collaborators. healthDispatch is the in-process
// probe-request outbox writer (an inert nil-DB writer keeps the dispatch on
// its logged skip contract).
func newAccountsRuntimeResetBridge(composed *composition, services *chainRuntimeServices, healthDispatch *chainProbeRequestOutboxWriter) *accountsRuntimeResetBridge {
	return &accountsRuntimeResetBridge{
		bus:     composed.Bus,
		latency: services.LatencyDegradation,
		health:  healthDispatch,
	}
}

// accountsRuntimeResetBridge implements accounts.RuntimeResetEffects.
type accountsRuntimeResetBridge struct {
	bus     *inval.Bus
	latency *gatewayproxyhealth.LatencyDegradationService
	health  *chainProbeRequestOutboxWriter
}

// ClearAccountRuntimeAvailability mirrors clearGatewayAccountRuntimeAvailabilityAsync
// for the keys the runtime derives. Residual: the Go gateway keeps no
// per-account availability overlay yet (the dispatch suppression / proxy-health
// collaborators are explicitly degraded, chain_dispatch.go), so there is no
// per-key state to probe or delete; the reset drops the shared runtime-cache
// projection through the K5 bus (the same channel every management write uses)
// and reports cleared for every derived runtime key. Once the availability
// overlay lands, this adapter is the single place to add the per-key
// probe/generation-clear loop.
func (b *accountsRuntimeResetBridge) ClearAccountRuntimeAvailability(_ context.Context, input accounts.RuntimeAvailabilityClearInput) (accounts.RuntimeAvailabilityClearResult, error) {
	target := gatewayaccounteffects.GatewayAccountRuntimeClearTarget{
		AccountID:                         input.AccountID,
		PreserveConfiguredPolicyAvoidance: input.PreserveConfiguredPolicyAvoidance,
	}
	if input.AuthorizedBinding != nil {
		target.AuthorizedBinding = &gatewayaccounteffects.AuthorizedBinding{
			SystemAccountID:        input.AuthorizedBinding.SystemAccountID,
			GroupID:                input.AuthorizedBinding.GroupID,
			AccountAuthorizationID: input.AuthorizedBinding.AccountAuthorizationID,
		}
	}
	if !input.IncludeBaseAccountKey {
		include := false
		target.IncludeBaseAccountKey = &include
	}
	keys := target.ClearKeys()
	if len(keys) == 0 {
		return accounts.RuntimeAvailabilityClearResult{}, nil
	}
	if b.bus != nil {
		b.bus.Invalidate(inval.TopicGatewayRuntime, "account_runtime_reset:"+input.AccountID)
	}
	slog.Info("已手动清理账号网关运行态避让", "event", "gateway_account_runtime_availability_cleared", "runtimeKeys", keys)
	return accounts.RuntimeAvailabilityClearResult{Cleared: true}, nil
}

// ClearNormalRouteLatencyDegradation bridges the latency degradation clear.
func (b *accountsRuntimeResetBridge) ClearNormalRouteLatencyDegradation(ctx context.Context, systemAccountID, accountID string) (int64, error) {
	if b.latency == nil {
		return 0, nil
	}
	return b.latency.ClearNormalRouteLatencyDegradationForAccount(ctx, gatewayproxyhealth.ClearNormalRouteLatencyDegradationForAccountInput{
		SystemAccountID: systemAccountID,
		AccountID:       accountID,
	})
}

// DispatchAccountHealthCheck bridges the reset/activation health-check
// dispatch over the in-process probe-request outbox (chain_request_failure_health.go
// → account_health_probe_request_outbox; jobs J1 Runner drains pending rows).
// Fire-and-forget: a rejected dispatch (inert writer, insert failure) logs a
// warning and the reset continues.
func (b *accountsRuntimeResetBridge) DispatchAccountHealthCheck(accountID, reason string) {
	// Node dispatchAccountHealthCheck starts publication asynchronously and
	// returns to the account write/reset path immediately. Keep that boundary:
	// the outbox insert must not add latency to a committed request.
	go func() {
		defer safego.Recover("juheai.compose_accounts_reset.health_dispatch")
		outcome := b.health.EnqueueProbeRequest(context.Background(), accountID, reason, "", nil)
		if outcome.Outcome == gatewaycodex.HealthDispatchRejected {
			slog.Warn("runtime-reset 健康检查派发未受理",
				"event", "account_health_check_dispatch_rejected",
				"accountId", accountID, "reason", reason, "decisionCode", outcome.DecisionCode)
			return
		}
		slog.Info("runtime-reset 健康检查派发已受理",
			"event", "account_health_check_dispatched",
			"accountId", accountID, "reason", reason, "targetRole", outcome.TargetRole)
	}()
}

// chainKeyModelHealthDispatcher adapts the runtime-reset bridge onto the
// gatewayaccounteffects attempt dispatcher port (GatewayKeyModelAttempt.
// SetDispatcher 的生产接线，chain_wiring_w2c.go chainKeyModelAdmission 在每个
// admitted attempt 出口挂载)。The attempt 的 fence 引用是 key-model 前台状态
// store 的栅栏句柄；Node dispatchAccountHealthCheck(accountId, reason) 无
// fence 参数，outbox 派发也不消费它，因此在本边界丢弃（fire-and-forget 语义
// 由上方 DispatchAccountHealthCheck 保持）。bridge.health（probe-request
// outbox writer）在 compose.go chain 启用块内先于本适配器构造，nil-db writer
// 是 inert（dispatch 显式 input_unavailable），无空指针路径。bridge 字段持有
// RuntimeResetEffects 接口（newAccountsRuntimeResetBridge 的返回形态）。
type chainKeyModelHealthDispatcher struct {
	bridge accounts.RuntimeResetEffects
}

func (d chainKeyModelHealthDispatcher) DispatchAccountHealthCheck(accountID string, reason string, _ *gatewayaccounteffects.KeyModelFenceReference) {
	d.bridge.DispatchAccountHealthCheck(accountID, reason)
}

var _ gatewayaccounteffects.AccountHealthCheckDispatcher = chainKeyModelHealthDispatcher{}

// ClearDisabledBackgroundProbeRuntime implements accounts.BackgroundProbeRuntimeCleanup
// over the same runtime collaborators the reset endpoint uses（后台自动探测总
// 开关禁用臂，复审 M1）：circuit 运行态由禁用事务内的 dispatch fence 事件经
// jobs 控制面投影关闭（不在本端口），这里清理其余网关面——latency_degraded
// 速度优先运行态与网关运行时缓存投影失效（原 Key 运行态池重验证已随多 key
// 机制退役删除）。任一面失败即整体报错，由账户侧按 best-effort 留痕（禁用已
// 提交，清理可经运行时重置端点重放）。
func (b *accountsRuntimeResetBridge) ClearDisabledBackgroundProbeRuntime(ctx context.Context, input accounts.BackgroundProbeRuntimeCleanupInput) (int64, error) {
	cleared := int64(0)
	count, err := b.ClearNormalRouteLatencyDegradation(ctx, input.SystemAccountID, input.AccountID)
	if err != nil {
		return cleared, err
	}
	cleared += count
	if _, err := b.ClearAccountRuntimeAvailability(ctx, accounts.RuntimeAvailabilityClearInput{
		AccountID:             input.AccountID,
		IncludeBaseAccountKey: true,
	}); err != nil {
		return cleared, err
	}
	return cleared, nil
}
