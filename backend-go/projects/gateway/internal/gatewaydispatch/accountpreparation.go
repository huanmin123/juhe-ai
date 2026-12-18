package gatewaydispatch

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	// 历史清理消费面（清理 hook 读取、已处理标记检查、清理选项类型）经
	// 包内桥别名文件承载（调度内核通用化批次 3b：审计门五文件该叶子包
	// 前缀模式清零）；适配器错误已改经 UpstreamAdapterContractError 接口
	// 消费，不再引用具名错误类型。
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch/gatewayupstream"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
)

// Account preparation, migrated from dispatch/account-preparation.ts.

// ProxyDispatchFailure 是请求级代理记忆的类型化值（T332）。Reason 只用于
// proxy:skipped 的诊断展示；可恢复判定只看 Kind（连接级可恢复，握手/隧道/
// 配置不可恢复），不得再比较展示文案。配置类失败（档案缺失/停用/解密失败/
// 池不可分配）使用 Kind=None，保持终态。
type ProxyDispatchFailure struct {
	Reason string
	Kind   ProxyFailureKind
	Scope  ProxyFailureScope
}

// Recoverable 报告该失败是否允许在整池可恢复等待/链面强制重入后撤销记忆。
func (f ProxyDispatchFailure) Recoverable() bool {
	return f.Kind == ProxyFailureConnect
}

// SkipAccountForFailedProxyDispatch mirrors skipAccountForFailedProxyDispatch.
// targetHosts 是驱动为本候选规划的实际出站 host（可能多个）；只在目标级记忆
// 存在时由调用方解析，nil 时回落账户 BaseURL host。
func (e *Engine) SkipAccountForFailedProxyDispatch(
	failedProxyDispatchKeys map[string]ProxyDispatchFailure,
	account AccountCandidate,
	targetHosts []string,
) (*UpstreamAttempt, ProxyDispatchFailure) {
	skippedProxyFailure, ok := failedProxyDispatchFailure(failedProxyDispatchKeys, account, targetHosts)
	if !ok {
		return nil, ProxyDispatchFailure{}
	}

	message := "账户绑定的代理已在本次调度中失败，跳过重复尝试：" + skippedProxyFailure.Reason
	return &UpstreamAttempt{
		AccountID:                 account.ID,
		AccountName:               account.Name,
		ProviderCode:              account.VendorCode,
		ProviderProtocolProfileID: account.ProviderProtocolProfileID,
		ProtocolCode:              account.ProtocolCode,
		ProtocolVersion:           account.ProtocolVersion,
		UpstreamURL:               "proxy:skipped",
		Message:                   message,
		ErrorCode:                 "proxy_link_failed",
	}, skippedProxyFailure
}

func failedProxyDispatchFailure(
	failedProxyDispatchKeys map[string]ProxyDispatchFailure,
	account AccountCandidate,
	targetHosts []string,
) (ProxyDispatchFailure, bool) {
	key := accountProxyDispatchKey(account)
	if key == "" || len(failedProxyDispatchKeys) == 0 {
		return ProxyDispatchFailure{}, false
	}
	if failure, ok := failedProxyDispatchKeys[key]; ok {
		return failure, true
	}
	if len(targetHosts) == 0 {
		targetHosts = []string{accountProxyDispatchTargetHost(account)}
	}
	for _, targetHost := range targetHosts {
		if targetHost == "" {
			continue
		}
		if failure, ok := failedProxyDispatchKeys[proxyDispatchTargetKey(key, targetHost)]; ok {
			return failure, true
		}
	}
	return ProxyDispatchFailure{}, false
}

// hasTargetScopedProxyFailure 报告该代理键是否已有目标级记忆。目标级 host 的
// 读侧解析需要驱动重新规划出站 URL，只有确实存在目标级记忆时才值得付出该
// 成本（正常请求路径不增加规划调用）。
func hasTargetScopedProxyFailure(failedProxyDispatchKeys map[string]ProxyDispatchFailure, proxyKey string) bool {
	if proxyKey == "" {
		return false
	}
	prefix := proxyKey + proxyDispatchTargetKeySeparator
	for key := range failedProxyDispatchKeys {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// failedProxyDispatchKeysMax bounds the request-scoped proxy memory. The map is
// written only on confirmed proxy-link failures; a request has at most 64 real
// upstream attempts, so this cap is defensive and never truncates normal traffic.
const failedProxyDispatchKeysMax = 256

const proxyDispatchTargetKeySeparator = "|target:"

func proxyDispatchTargetKey(proxyKey, targetHost string) string {
	return proxyKey + proxyDispatchTargetKeySeparator + targetHost
}

// proxyDispatchTargetHostFromRawURL normalizes the host used by target-scoped
// tunnel memory. The read side resolves the driver's planned outbound URLs and
// the write side uses the actually attempted upstream URL; both therefore agree
// even when a protocol builder rewrites the service host (volcengine speech).
func proxyDispatchTargetHostFromRawURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed == nil || parsed.Host == "" {
		return ""
	}
	return strings.ToLower(parsed.Host)
}

func accountProxyDispatchTargetHost(account AccountCandidate) string {
	return proxyDispatchTargetHostFromRawURL(account.BaseURL)
}

// proxyDispatchTargetHostsFor resolves the driver's planned outbound hosts for
// one candidate. Target-scoped memory is keyed by the host actually dialed
// (attemptoutcomes.go uses the attempted upstream URL), so the read side must
// use the same plan instead of AccountCandidate.BaseURL: protocol builders can
// rewrite the service host (volcengine speech/ASR always use
// openspeech.bytedance.com regardless of the account's ark base_url).
//
// The planning call is pure but not free (adapter URL/body planning), so callers
// invoke it only when target-scoped memory already exists for this proxy key.
func (e *Engine) proxyDispatchTargetHostsFor(
	ctx context.Context,
	req *gatewaypreauth.GatewayRequest,
	account AccountCandidate,
) ([]string, bool) {
	if e == nil || e.Driver == nil || req == nil {
		return nil, false
	}
	urls, err := e.Driver.BuildGatewayUpstreamURLsForAccount(ctx, account, req)
	if err != nil {
		return nil, false
	}
	hosts := make([]string, 0, len(urls))
	seen := make(map[string]struct{}, len(urls))
	for _, raw := range urls {
		host := proxyDispatchTargetHostFromRawURL(raw)
		if host == "" {
			continue
		}
		if _, exists := seen[host]; exists {
			continue
		}
		seen[host] = struct{}{}
		hosts = append(hosts, host)
	}
	if len(hosts) == 0 {
		return nil, false
	}
	return hosts, true
}

func rememberProxyDispatchFailure(
	failedProxyDispatchKeys map[string]ProxyDispatchFailure,
	account AccountCandidate,
	failure ProxyDispatchFailure,
	targetHost string,
) {
	if failedProxyDispatchKeys == nil {
		return
	}
	key := accountProxyDispatchKey(account)
	if key == "" {
		return
	}
	if failure.Scope == ProxyFailureScopeTarget {
		if targetHost == "" {
			// Without a target host the failure cannot be narrowed; keep the
			// conservative proxy-wide exclusion instead of dropping the memory.
			failure.Scope = ProxyFailureScopeProxy
		} else {
			key = proxyDispatchTargetKey(key, strings.ToLower(targetHost))
		}
	}
	if _, exists := failedProxyDispatchKeys[key]; !exists && len(failedProxyDispatchKeys) >= failedProxyDispatchKeysMax {
		return
	}
	failedProxyDispatchKeys[key] = failure
}

// FailedProxyDispatchReason exposes the proxy-wide + target-scoped lookup for
// callers outside the engine.
func FailedProxyDispatchReason(failedProxyDispatchKeys map[string]ProxyDispatchFailure, account AccountCandidate) string {
	failure, _ := failedProxyDispatchFailure(failedProxyDispatchKeys, account, nil)
	return failure.Reason
}

// RememberFailedProxyForDispatch records a proxy-link failure for callers
// outside the engine. Target-scoped failures use AccountCandidate.BaseURL as
// the target host (realtime candidates dial that host directly).
func RememberFailedProxyForDispatch(
	failedProxyDispatchKeys map[string]ProxyDispatchFailure,
	account AccountCandidate,
	kind ProxyFailureKind,
	scope ProxyFailureScope,
) {
	targetHost := ""
	if scope == ProxyFailureScopeTarget {
		targetHost = accountProxyDispatchTargetHost(account)
	}
	rememberProxyDispatchFailure(failedProxyDispatchKeys, account, ProxyDispatchFailure{
		Reason: ProxyFailureDispatchReason(kind, scope),
		Kind:   kind,
		Scope:  scope,
	}, targetHost)
}

// ClearRecoverableProxyDispatchFailures exposes the connect-only revocation
// used by the dispatch loop's recoverable-wait rescan. Chain-level forced
// re-entry is the same rescan boundary: the proxy host may be reachable again,
// while handshake/tunnel/config memory stays terminal for the request.
func ClearRecoverableProxyDispatchFailures(failedProxyDispatchKeys map[string]ProxyDispatchFailure) {
	clearRecoverableProxyDispatchFailures(failedProxyDispatchKeys)
}

// clearRecoverableProxyDispatchFailures 在整池可恢复等待后的重扫中只撤销
// 连接级代理记忆：代理主机可能在请求墙钟内恢复，允许重新解析/拨号；TLS/
// SOCKS5 握手失败与 CONNECT 隧道拒绝是请求内已确认的终态，必须在本请求
// 后续重扫中继续以 proxy:skipped 跳过，不能被整表清空重新触发。
func clearRecoverableProxyDispatchFailures(failedProxyDispatchKeys map[string]ProxyDispatchFailure) {
	for key, failure := range failedProxyDispatchKeys {
		if failure.Recoverable() {
			delete(failedProxyDispatchKeys, key)
		}
	}
}

// accountProxyDispatchKey keys request-scoped proxy memory by the effective
// proxy member profile id (pool-bound accounts); unbound direct candidates
// have no proxy memory key.
func accountProxyDispatchKey(account AccountCandidate) string {
	if account.ProxyProfileID != nil && *account.ProxyProfileID != "" {
		return "profile:" + *account.ProxyProfileID
	}
	return ""
}

// throwIfRequestAborted mirrors throwIfRequestAborted.
func throwIfRequestAborted(signal context.Context) error {
	if signal != nil && signal.Err() != nil {
		return &UpstreamRequestAbortedError{Message: "请求已取消"}
	}
	return nil
}

// shouldRecordAbortedUpstreamAttempt mirrors shouldRecordAbortedUpstreamAttempt.
func shouldRecordAbortedUpstreamAttempt(err error) bool {
	var aborted *UpstreamRequestAbortedError
	return errors.As(err, &aborted) && aborted.UpstreamRequestStarted
}

// HandleUnavailableProxyProfile mirrors handleUnavailableProxyProfile.
//
// 原实现中的账户状态突变分支（ApplyErrorHandlingWithCacheInvalidation /
// SuppressLocally / RecordFailureForPrecheck / 顺带其内的
// ProxyHealth.RecordFailureAsync）已删除：它们全部受
// engine.AccountState != nil 守卫，生产组合根按设计不装配该端口
// （普通请求不写 precheck/运行态，Node 侧本就未接线），分支从未执行。
// 见 PLAN-20260918T142845703Z W6 与 PLAN-20260919T000723744Z。
func (e *Engine) HandleUnavailableProxyProfile(
	ctx context.Context,
	req *gatewaypreauth.GatewayRequest,
	usageContext gatewaypreauth.GatewayFailureUsageContext,
	account AccountCandidate,
	settings gatewayruntimecache.GatewaySettings,
	failedProxyDispatchKeys map[string]ProxyDispatchFailure,
	auditCapture AuditCapture,
	auditAttemptIndex int,
) (*UpstreamAttempt, error) {
	if account.ProxyProfileUnavailable == nil || !*account.ProxyProfileUnavailable {
		return nil, nil
	}

	attemptStartedAt := gatewayupstream.NowMs()
	message := "账户绑定的代理不可用"
	if account.ProxyProfileErrorMessage != nil && *account.ProxyProfileErrorMessage != "" {
		message = *account.ProxyProfileErrorMessage
	}
	lastAttempt := &UpstreamAttempt{
		AccountID:                 account.ID,
		AccountName:               account.Name,
		ProviderCode:              account.VendorCode,
		ProviderProtocolProfileID: account.ProviderProtocolProfileID,
		ProtocolCode:              account.ProtocolCode,
		ProtocolVersion:           account.ProtocolVersion,
		UpstreamURL:               "proxy:configured",
		Message:                   message,
	}
	if e.Usage != nil {
		if err := e.Usage.RecordFailedUpstreamAttempt(ctx, req, usageContext, account, FailedAttemptRecord{
			UpstreamURL:  "proxy:configured",
			StartedAt:    attemptStartedAt,
			ErrorMessage: message,
			// 代理准备失败（缺失/停用/解密失败/池不可分配）与代理链路建立
			// 失败同属代理侧事实，不是账户上游/依赖可用性证据；显式归因
			// proxy_link，避免默认回落 account_dependency 进入质量负样本。
			FailureAttribution: gatewayusage.FailureAttributionProxyLink,
		}); err != nil {
			return nil, err
		}
	}
	if !auditCapture.Nil() {
		auditCapture.RecordFailedDispatchAttempt(FailedDispatchAttemptInput{
			Account:                   account,
			AttemptIndex:              auditAttemptIndex,
			UpstreamURL:               "proxy:configured",
			Method:                    req.MethodUpper(),
			StartedAtMs:               attemptStartedAt,
			ErrorPhase:                "dispatch",
			ErrorCode:                 "proxy_unavailable",
			ErrorMessage:              message,
			RequestForModelAccounting: req,
		})
	}
	// 账户状态突变分支已删（见函数注释）：生产组合根未装配
	// engine.AccountState，原分支受 nil 守卫从未执行。
	// 配置类失败没有可重试的代理链路阶段，按 Kind=None 写入终态记忆；Reason
	// 保留服务端生成的具体消息用于诊断。
	rememberProxyDispatchFailure(failedProxyDispatchKeys, account, ProxyDispatchFailure{
		Reason: message,
		Kind:   ProxyFailureNone,
		Scope:  ProxyFailureScopeProxy,
	}, "")
	return lastAttempt, nil
}

// PrepareUpstreamAccount mirrors prepareUpstreamAccount.
func (e *Engine) PrepareUpstreamAccount(ctx context.Context, account AccountCandidate) (AccountCandidate, error) {
	return e.Driver.PrepareGatewayUpstreamAccount(ctx, account)
}

// BuildPreparedUpstreamRequestParts mirrors buildPreparedUpstreamRequestParts.
// 2026-11-07 跨协议 Responses→Chat 桥退役：原 e.CodexBridge 的
// PrepareContextForAccount（桥恢复历史物化）与 BridgeGuidanceError →
// agent_guidance 的错误提升随桥删除；准备链只剩历史清理与 driver 组装。
func (e *Engine) BuildPreparedUpstreamRequestParts(
	ctx context.Context,
	req *gatewaypreauth.GatewayRequest,
	account AccountCandidate,
	usageContext gatewaypreauth.GatewayFailureUsageContext,
	requestClientCompatibility string,
) (PreparedRequestParts, error) {
	// 历史准备策略在准备链入口由纯函数计算一次（调度内核通用化批次 3b，
	// HistoryPrepPolicyForRequest）；计算位置在 driver 组装之前，
	// endpoint family 为请求行纯函数。
	historyPrepPolicy := HistoryPrepPolicyForRequest(account, requestClientCompatibility, GatewayRequestEndpointFamily(req))
	if historyPrepPolicy.Front == HistoryPrepStageSanitizeInline {
		e.sanitizeCodexResponsesHistoryForAccount(req, account, historyPrepPolicy)
	}
	parts, err := e.Driver.BuildGatewayUpstreamRequestParts(ctx, req, account, UsageIdentity{
		SystemAccountID: usageContext.SystemAccountID,
		APIKeyID:        usageContext.APIKeyID,
		GroupID:         usageContext.GroupID,
	}, requestClientCompatibility)
	if err != nil {
		return PreparedRequestParts{}, e.wrapCodexPreparationError(ctx, req, usageContext, account, err)
	}
	body := e.SanitizePreparedCodexResponsesHistoryForAccount(account, parts.Body, historyPrepPolicy)
	metadata := PreparedUpstreamBodyMetadata(req, body)
	parts.Body = body
	parts.EffectiveServiceTier = "default"
	if metadata != nil && metadata.ServiceTier != nil {
		parts.EffectiveServiceTier = *metadata.ServiceTier
	}
	if metadata != nil {
		parts.EffectiveReasoningEffort = derefStringPtr(metadata.ReasoningEffort)
	}
	return parts, nil
}

// wrapCodexPreparationError mirrors the upstream adapter contract error branch
// (UpstreamAdapterContractError) of buildPreparedUpstreamRequestParts's catch.
func (e *Engine) wrapCodexPreparationError(
	ctx context.Context,
	req *gatewaypreauth.GatewayRequest,
	usageContext gatewaypreauth.GatewayFailureUsageContext,
	account AccountCandidate,
	err error,
) error {
	var adapterErr UpstreamAdapterContractError
	if !errors.As(err, &adapterErr) {
		return err
	}
	responseBody := map[string]any{
		"error": map[string]any{
			"message": adapterErr.AdapterMessage(),
			"type":    adapterErr.AdapterErrorType(),
			"code":    adapterErr.AdapterErrorCode(),
		},
	}
	serialized, marshalErr := json.Marshal(responseBody)
	if marshalErr != nil {
		serialized = []byte("{}")
	}
	upstreamURL := "gateway:local-validation"
	if e.Usage != nil {
		_ = e.Usage.RecordFailedUpstreamAttempt(ctx, req, usageContext, account, FailedAttemptRecord{
			UpstreamURL:   upstreamURL,
			StartedAt:     gatewayupstream.NowMs(),
			StatusCode:    adapterErr.AdapterStatusCode(),
			HasStatusCode: true,
			BodyText:      string(serialized),
			ErrorMessage:  adapterErr.AdapterMessage(),
		})
	}
	return err
}

// sanitizeCodexResponsesHistoryForAccount 是历史准备策略的 Front 阶段执行体
// （sanitize_inline）：仅由 BuildPreparedUpstreamRequestParts 在
// policy.Front == sanitize_inline 时调用，阶段判定（compat/endpoint family/
// 账户形态）由 HistoryPrepPolicyForRequest 承载，本函数只执行清理动作。
func (e *Engine) sanitizeCodexResponsesHistoryForAccount(
	req *gatewaypreauth.GatewayRequest,
	account AccountCandidate,
	policy HistoryPrepPolicy,
) {
	if policy.Front != HistoryPrepStageSanitizeInline {
		return
	}
	body, ok := gatewaybodyJSONObject(req)
	if !ok {
		return
	}
	items, ok := body["input"].([]any)
	if !ok {
		return
	}
	result, ok := sanitizeCodexHistoryHookIfSet(items, SanitizeCodexHistoryOptions{
		Store:                  false,
		TargetScopeKey:         "account:" + account.ID,
		TargetPersistenceScope: "none",
	})
	if !ok {
		return
	}
	if !result.Changed {
		return
	}
	updated := make(map[string]any, len(body))
	for key, value := range body {
		updated[key] = value
	}
	updated["input"] = result.Items
	gatewayReplaceJSONBody(req, updated)
}

// SanitizePreparedCodexResponsesHistoryForAccount mirrors
// sanitizePreparedCodexResponsesHistoryForAccount；历史准备策略的 Post 阶段
// 执行体（sanitize），阶段判定与已处理标记去重由 policy 承载。
func (e *Engine) SanitizePreparedCodexResponsesHistoryForAccount(
	account AccountCandidate,
	body []byte,
	policy HistoryPrepPolicy,
) []byte {
	if body == nil {
		return nil
	}
	if policy.Post != HistoryPrepStageSanitize {
		return body
	}
	if policy.SkipIfProcessed && IsGatewayCodexHistorySanitized(body) {
		return body
	}
	parsed, ok := decodeJSONObject(body)
	if !ok {
		return body
	}
	items, ok := parsed["input"].([]any)
	if !ok {
		return body
	}
	result, ok := sanitizeCodexHistoryHookIfSet(items, SanitizeCodexHistoryOptions{
		Store:                  false,
		TargetScopeKey:         "account:" + account.ID,
		TargetPersistenceScope: "none",
	})
	if !ok {
		return body
	}
	if !result.Changed {
		return body
	}
	sanitized := make(map[string]any, len(parsed))
	for key, value := range parsed {
		sanitized[key] = value
	}
	sanitized["input"] = result.Items
	return SerializeGatewayJSONObject(sanitized)
}

func gatewayReplaceJSONBody(req *gatewaypreauth.GatewayRequest, body map[string]any) {
	if req == nil || req.Body == nil {
		return
	}
	req.Body.Body = body
}

func derefStringPtr(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}
