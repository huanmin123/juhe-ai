package gatewaydispatch

import (
	"context"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
)

// Port of runtime/key-model-capability.ts (D-133, BUG-0175): the request-side
// key-model capability resolution the dispatch attempt loop feeds into
// prepareGatewayKeyModelAttempt. The engine previously handed the admission
// service an account-id-only carrier, so every attempt hashed the zero
// capability and the main-probe triple alignment never ran.

// ResolveGatewayKeyModelAttemptCapability mirrors resolveGatewayKeyModelCapability
// (key-model-capability.ts:24-36): nil mirrors the Node undefined, which
// prepareGatewayKeyModelAttempt turns into the `disabled` preparation.
// 多 key 退役（2026-12-10）后 capability 来源收口为账户维度：指纹不再来自
// SelectedAPIKeyFingerprint，capability 身份由凭据来源账户承载（单 key 账户
// 下凭据来源账户即物理凭据身份）。
func ResolveGatewayKeyModelAttemptCapability(req *gatewaypreauth.GatewayRequest, account AccountCandidate) *gatewayaccounteffects.GatewayKeyModelCapability {
	model := strings.TrimSpace(requestModelOrEmpty(req))
	family := GatewayRequestEndpointFamily(req)
	if model == "" || family == "" {
		return nil
	}
	stream := gatewaypreauth.RequestStream(req)
	capability := gatewayKeyModelCapabilityForRoute(account, model, family, stream)
	if capability == nil {
		return nil
	}
	configRevision := int64(0)
	if account.ConfigRevision != nil {
		configRevision = *account.ConfigRevision
	}
	var authorizationID string
	var sourceRevision int64
	if account.AccountAuthorizationID != nil {
		authorizationID = *account.AccountAuthorizationID
	}
	if account.SourceConfigRevision != nil {
		sourceRevision = *account.SourceConfigRevision
	}
	return &gatewayaccounteffects.GatewayKeyModelCapability{
		AccountID:               account.ID,
		BackgroundProbeDisabled: account.BackgroundProbeDisabled,
		ConfigRevision:          configRevision,
		SourceConfigRevision:    sourceRevision,
		AuthorizationID:         authorizationID,
		Capability:              *capability,
		IsMainProbe:             gatewayKeyModelRouteMatchesMainProbe(account, model, family, stream, *capability),
		DisableLegacyJ1:         strings.EqualFold(strings.TrimSpace(account.Status), "active"),
	}
}

// gatewayKeyModelRouteMatchesMainProbe mirrors routeMatchesMainProbe
// (key-model-capability.ts:38-51): the requested route equals the account's
// health-check (main probe) route on model + family + stream and the resolved
// capability reproduces itself.
func gatewayKeyModelRouteMatchesMainProbe(account AccountCandidate, requestedModel string, family string, stream bool, capability gatewayaccounteffects.CapabilityKey) bool {
	// 活跃对话账户的健康来源已经收口到 account_model_health_states 的真实
	// 模型路径。保留 health_check_* 仅用于 pending_test 与旧恢复态，避免
	// 一个兼容字段把 active 多模型账户重新降级成整号 J1 判定。
	if strings.EqualFold(strings.TrimSpace(account.Status), "active") {
		return false
	}
	if requestedModel != strings.TrimSpace(account.HealthCheckModel) {
		return false
	}
	mainFamily, mainStream, ok := gatewayaccounteffects.SourceEndpointMode(account.HealthCheckEndpointMode)
	if !ok || mainFamily != family || mainStream != stream {
		return false
	}
	expected := gatewayKeyModelCapabilityForRoute(account, requestedModel, family, stream)
	return expected != nil &&
		expected.FinalUpstreamModel == capability.FinalUpstreamModel &&
		expected.UpstreamEndpointMode == capability.UpstreamEndpointMode
}

// gatewayKeyModelCapabilityForRoute mirrors capabilityForRoute
// (key-model-capability.ts:53-75): resolve the account model mapping for the
// client model + endpoint family and derive the upstream endpoint mode. 多 key
// 退役后 key 维度收口：capability 以凭据来源账户（credentialSourceAccountId）
// 为凭据身份，不再携带 KeyFingerprint。
func gatewayKeyModelCapabilityForRoute(account AccountCandidate, clientModel string, clientEndpointFamily string, stream bool) *gatewayaccounteffects.CapabilityKey {
	revision := int64(0)
	if account.DispatchRevision != nil {
		revision = *account.DispatchRevision
	}
	// Only the physical credential revision partitions shared model admission.
	// The local revision remains the fence for account-level circuit controls.
	if account.SourceDispatchRevision != nil && account.CredentialSourceAccountID != nil &&
		strings.TrimSpace(*account.CredentialSourceAccountID) != "" {
		revision = *account.SourceDispatchRevision
	}
	if revision < 1 {
		return nil
	}
	mapping := resolveAccountModelMapping(account, clientModel, clientEndpointFamily)
	upstreamFamily := clientEndpointFamily
	if mapping != nil && mapping.UpstreamEndpointFamily != "" {
		upstreamFamily = mapping.UpstreamEndpointFamily
	}
	upstreamEndpointMode := gatewayaccounteffects.EndpointModeForFamily(upstreamFamily, stream)
	if upstreamEndpointMode == "" {
		return nil
	}
	finalUpstreamModel := clientModel
	if mapping != nil && mapping.UpstreamModel != "" {
		finalUpstreamModel = mapping.UpstreamModel
	}
	credentialSourceAccountID := account.ID
	if account.CredentialSourceAccountID != nil && strings.TrimSpace(*account.CredentialSourceAccountID) != "" {
		credentialSourceAccountID = strings.TrimSpace(*account.CredentialSourceAccountID)
	}
	return &gatewayaccounteffects.CapabilityKey{
		CredentialSourceAccountID: credentialSourceAccountID,
		ClientModel:               clientModel,
		ClientEndpointFamily:      clientEndpointFamily,
		FinalUpstreamModel:        finalUpstreamModel,
		UpstreamEndpointMode:      upstreamEndpointMode,
		DispatchRevision:          revision,
	}
}

// gatewayKeyModelRecoveryTarget mirrors the Node recoveryTarget(route)
// (key-model-attempt.ts:230-237，PLAN-20261008T113056000Z 根治阶段登记补缺）：
// account/group/system 三元组取自「请求上下文 + 路由载体」，与 Node
// getRequestContext() 逐字段同源——groupId/systemAccountId 是请求解析出的
// 上下文（Go 侧即 dispatch 循环携带的 GatewayFailureUsageContext，而非
// AccountCandidate.BoundGroupID/SystemAccountID），accountId 取
// route.AccountID（候选账户 ID，Node route.accountId=account.id，不取
// capability 的 credentialSourceAccountId）。任一字段缺失返回 nil，镜像
// Node 的 undefined：recordFailure 对 nil recoveryTarget 跳过登记不报错
// （keymodelmemory.go normalizeRecoveryTarget 三字段非空强制）。纯字段读取，
// 仅三字段齐全时一次小分配；热路径（每请求 Prepare 输入构造）无查询。
func gatewayKeyModelRecoveryTarget(route *gatewayaccounteffects.GatewayKeyModelCapability, usage *gatewaypreauth.GatewayFailureUsageContext) *gatewayaccounteffects.KeyModelRecoveryTarget {
	if route == nil || usage == nil {
		return nil
	}
	groupID := strings.TrimSpace(usage.GroupID)
	systemAccountID := strings.TrimSpace(usage.SystemAccountID)
	accountID := strings.TrimSpace(route.AccountID)
	if groupID == "" || systemAccountID == "" || accountID == "" {
		return nil
	}
	return &gatewayaccounteffects.KeyModelRecoveryTarget{AccountID: accountID, GroupID: groupID, SystemAccountID: systemAccountID}
}

// mergePermitLostSignal mirrors GatewayKeyModelAttempt.transportSignal
// (key-model-attempt.ts `AbortSignal.any([parent, renewalAbort])`): the
// derived signal cancels when the parent request signal cancels or the
// foreground permit is lost. The watcher exits with the parent context, so
// no goroutine outlives the request.
func MergePermitLostSignal(parent context.Context, lost <-chan struct{}) context.Context {
	if lost == nil {
		return parent
	}
	ctx, cancel := context.WithCancel(parent)
	go func() {
		select {
		case <-lost:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx
}

// hotQualityProtocolProfileOf mirrors the protocol profile fallback of
// gatewayAccountProtocolModelScope (the profile id wins; an empty value
// composes protocolCode:protocolVersion).
func hotQualityProtocolProfileOf(account AccountCandidate) string {
	if strings.TrimSpace(account.ProviderProtocolProfileID) != "" {
		return account.ProviderProtocolProfileID
	}
	return account.ProtocolCode + ":" + account.ProtocolVersion
}
