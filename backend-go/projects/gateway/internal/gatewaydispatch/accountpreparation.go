package gatewaydispatch

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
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

func accountProxyDispatchKey(account AccountCandidate) string {
	if account.ProxyProfileID != nil && *account.ProxyProfileID != "" {
		return "profile:" + *account.ProxyProfileID
	}
	if account.ProxyURL != nil && *account.ProxyURL != "" {
		return "url:" + *account.ProxyURL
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

// SelectAccountApiKeyForDispatch mirrors selectAccountApiKeyForDispatch.
func (e *Engine) SelectAccountApiKeyForDispatch(ctx context.Context, account AccountCandidate, options SelectApiKeyOptions) (AccountCandidate, bool, error) {
	accountID := account.ID
	if account.CredentialSourceAccountID != nil && trimString(*account.CredentialSourceAccountID) != "" {
		accountID = trimString(*account.CredentialSourceAccountID)
	}
	credentials := accountApiKeySelectionCredentials(account)
	apiKeyEntries := accountApiKeyEntries(e.Config.Secret, credentials)
	apiKeyPoolIsolationEnabled := isAccountApiKeyPoolIsolationEnabled(account, apiKeyEntries)
	fixedFingerprint := ""
	if account.SelectedAPIKeyFingerprint != nil {
		fixedFingerprint = trimString(*account.SelectedAPIKeyFingerprint)
	}
	if fixedFingerprint != "" && apiKeyPoolIsolationEnabled {
		if _, excluded := options.ExcludeFingerprints[fixedFingerprint]; excluded && options.AllowExcludedFingerprint != fixedFingerprint {
			return AccountCandidate{}, false, nil
		}
		var fixed *apiKeyEntry
		for index := range apiKeyEntries {
			if apiKeyEntries[index].fingerprint == fixedFingerprint {
				fixed = &apiKeyEntries[index]
				break
			}
		}
		if fixed == nil {
			return AccountCandidate{}, false, nil
		}
		return accountWithSelectedApiKey(account, fixed.key, fixed.fingerprint, newIntPtr(fixed.index),
			account.SelectedAPIKeyTransientGeneration, account.SelectedAPIKeyRecoveryStartedAt), true, nil
	}

	transientStates, err := e.Cache.LoadApiKeyTransientStatesForDispatch(ctx, accountID, apiKeyEntryFingerprints(apiKeyEntries))
	if err != nil {
		return AccountCandidate{}, false, err
	}

	runtimeStates := append(append([]gatewayruntimecache.AccountAPIKeyRuntimeSelectionState{}, account.APIKeyRuntimeStates...), transientStates...)
	selected, err := selectAccountRuntimeApiKeyEntry(ctx, apiKeySelectionInput{
		AccountID:                  accountID,
		credentials:                credentials,
		ExcludeFingerprints:        options.ExcludeFingerprints,
		ContinueAfterFingerprint:   options.ContinueAfterFingerprint,
		PreferredApiKeyFingerprint: options.PreferredApiKeyFingerprint,
		RuntimeStates:              runtimeStates,
		entries:                    apiKeyEntries,
		counter:                    e.keyRotationOf(),
	})
	if err != nil {
		return AccountCandidate{}, false, err
	}
	if selected == nil && apiKeyPoolIsolationEnabled {
		return AccountCandidate{}, false, nil
	}
	if selected == nil {
		return account, true, nil
	}

	var transientGeneration *string
	var recoveryStartedAt *string
	if apiKeyPoolIsolationEnabled {
		for _, state := range runtimeStates {
			if state.Fingerprint == selected.fingerprint {
				if state.Generation != nil {
					transientGeneration = state.Generation
				}
				recoveryStartedAt = state.RecoveryStartedAt
			}
		}
	}
	fingerprintOut := selected.fingerprint
	indexOut := selected.index
	if !apiKeyPoolIsolationEnabled {
		fingerprintOut = ""
		indexOut = 0
	}
	return accountWithSelectedApiKey(account, selected.key, fingerprintOut, &indexOut, transientGeneration, recoveryStartedAt), true, nil
}

// SelectApiKeyOptions mirrors the selection options. PreferredApiKeyFingerprint
// 是账户内 Key 会话黏性的首轮首选指纹（空串 = 无黏性）：仅在健康候选集内匹配，
// 由 dispatchSingleAccount 每调用至多读取一次并只传给首轮选择。
type SelectApiKeyOptions struct {
	ExcludeFingerprints        map[string]struct{}
	ContinueAfterFingerprint   string
	AllowExcludedFingerprint   string
	PreferredApiKeyFingerprint string
}

type apiKeyEntry struct {
	key         string
	fingerprint string
	index       int
	weight      int
}

// accountApiKeyEntries mirrors accountApiKeyEntries（归档 :117-139）：
// api_keys 池优先（空数组也回落单 api_key），Key 去空白、按去空白文本去重
// 并保留原始 index，weight 取 api_key_weights[index]（normalizeApiKeyWeight）。
func accountApiKeyEntries(secret string, credentials map[string]any) []apiKeyEntry {
	var rawKeys []any
	if list, ok := credentials["api_keys"].([]any); ok && len(list) > 0 {
		rawKeys = list
	} else {
		rawKeys = []any{credentials["api_key"]}
	}
	weights, _ := credentials["api_key_weights"].([]any)
	entries := make([]apiKeyEntry, 0, len(rawKeys))
	seen := map[string]bool{}
	for index, value := range rawKeys {
		text, ok := value.(string)
		if !ok {
			continue
		}
		key := strings.TrimSpace(text)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		entries = append(entries, apiKeyEntry{
			key:         key,
			fingerprint: apiKeyFingerprint(secret, key),
			index:       index,
			weight:      normalizeAPIKeyWeight(credentialListValue(weights, index)),
		})
	}
	return entries
}

func apiKeyEntryFingerprints(entries []apiKeyEntry) []string {
	fingerprints := make([]string, 0, len(entries))
	for _, entry := range entries {
		fingerprints = append(fingerprints, entry.fingerprint)
	}
	return fingerprints
}

// apiKeyFingerprint 等价 fingerprintAccountApiKey（归档 :173-175，
// createHmac('sha256', runtimeConfig.secret).update(key).digest('hex')），
// 与 accountkeystates.FingerprintAPIKey 逐字节一致（B-1，BUG-0174：原先误用
// 裸 sha256，dispatch 产出的 SelectedAPIKeyFingerprint 与探活/DB Key 状态池
// 必 miss）。Node createHmac 以空 key 正常计算，secret 未注入（空串）时同样
// 不走空串快捷路径；组合根必须与水合层（chainAccountsSelector.secret）注入
// 同一 JUHE_AI_SECRET。
func apiKeyFingerprint(secret, key string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(key))
	return hex.EncodeToString(mac.Sum(nil))
}

// normalizeAPIKeyWeight mirrors normalizeApiKeyWeight（归档 :235-237）：
// 1..100 的整数保持，其余（含小数）回落 1。
func normalizeAPIKeyWeight(value any) int {
	number, ok := credentialFloatValue(value)
	if !ok {
		return 1
	}
	if number == float64(int64(number)) && number >= 1 && number <= 100 {
		return int(number)
	}
	return 1
}

// credentialFloatValue narrows the JSON-decoded credential numbers
// （等价 accountkeystates.asFloat 的取值面）。
func credentialFloatValue(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case json.Number:
		parsed, err := typed.Float64()
		return parsed, err == nil
	}
	return 0, false
}

func credentialListValue(values []any, index int) any {
	if index >= 0 && index < len(values) {
		return values[index]
	}
	return nil
}

func accountApiKeySelectionCredentials(account AccountCandidate) map[string]any {
	credentials := make(map[string]any, len(account.Credentials)+2)
	for key, value := range account.Credentials {
		credentials[key] = value
	}
	credentials["api_key"] = account.APIKey
	if len(account.APIKeys) > 0 {
		keys := make([]any, len(account.APIKeys))
		for index, key := range account.APIKeys {
			keys[index] = key
		}
		credentials["api_keys"] = keys
	}
	return credentials
}

// isAccountApiKeyPoolIsolationEnabled mirrors isAccountApiKeyPoolIsolationEnabled
// （归档 :141-155）：仅 api_key 类型 + 受支持 provider/protocol + 池内有效
// Key 数 > 1 时按请求隔离所选 Key。entries 由调用方预算（避免重复 HMAC），
// 计数语义等价 accountApiKeyEntries(credentials).length（去空白去重后）。
//
// M-7（BUG-0174）：废弃旧 dispatch 版「gpt vendor + openai 协议 + 含 OAuth」
// 判据；2026-12-01 起六处同源副本（本文件、accounts/patch_runtime_state.go、
// accountkeystates/credentials.go、cmd/juhe-ai-gateway/chain_accounts_secret.go、
// shared/platform/accounttest/proberepo/credentials.go、jobs circuitstore）统一
// 为同一份真实厂商白名单。副本分散在 gateway、shared/platform 与 jobs 三棵
// 独立编译单元（含 jobs 独立依赖面），未抽公共函数，修改时必须同步全部六处。
func isAccountApiKeyPoolIsolationEnabled(account AccountCandidate, entries []apiKeyEntry) bool {
	if !isAccountAPIKeyPoolProviderSupported(account.VendorCode, account.ConnectionDriverCode, account.ProtocolCode, account.ProtocolVersion) {
		return false
	}
	return len(entries) > 1
}

// isAccountAPIKeyPoolProviderSupported mirrors
// isAccountAPIKeyPoolProviderSupported（归档 :157-171）：七家真实厂商
// （gpt、xai、deepseek、glm、gemini、anthropic、moonshot）供应商，或
// anthropic 协议 profile（protocolCode=anthropic 且 protocolVersion=v1）。
// generic_http 连接器与 openai 兼容供应商码已退场，不再按连接器或空 vendor
// 放行。六处副本必须保持同一白名单。
func isAccountAPIKeyPoolProviderSupported(providerCode, connectionDriverCode, protocolCode, protocolVersion string) bool {
	_ = connectionDriverCode
	if normalizeProviderToken(providerCode) == "generic" {
		// 通用中转账户不自动启用厂商专属 Key 池能力（计划 §6.4）。
		return false
	}
	switch normalizeProviderToken(providerCode) {
	case "gpt", "xai", "deepseek", "glm", "gemini", "anthropic", "moonshot":
		return true
	}
	return normalizeProviderToken(protocolCode) == "anthropic" &&
		normalizeProviderToken(protocolVersion) == "v1"
}

func accountWithSelectedApiKey(
	account AccountCandidate,
	apiKey string,
	selectedAPIKeyFingerprint string,
	selectedAPIKeyIndex *int,
	selectedAPIKeyTransientGeneration *string,
	selectedAPIKeyRecoveryStartedAt *string,
) AccountCandidate {
	account.APIKey = apiKey
	if selectedAPIKeyFingerprint != "" {
		account.SelectedAPIKeyFingerprint = &selectedAPIKeyFingerprint
	} else {
		account.SelectedAPIKeyFingerprint = nil
	}
	account.SelectedAPIKeyIndex = selectedAPIKeyIndex
	account.SelectedAPIKeyTransientGeneration = selectedAPIKeyTransientGeneration
	account.SelectedAPIKeyRecoveryStartedAt = selectedAPIKeyRecoveryStartedAt
	credentials := make(map[string]any, len(account.Credentials)+1)
	for key, value := range account.Credentials {
		credentials[key] = value
	}
	credentials["api_key"] = apiKey
	account.Credentials = credentials
	return account
}

// apiKeySelectionInput mirrors selectAccountRuntimeApiKeyEntry's input.
type apiKeySelectionInput struct {
	AccountID                string
	credentials              map[string]any
	ExcludeFingerprints      map[string]struct{}
	ContinueAfterFingerprint string
	// PreferredApiKeyFingerprint 是账户内 Key 会话黏性的首选指纹（空串 = 无黏性）：
	// 仅在健康候选集内匹配，命中即直选，优先于单候选直选 / continuation / 策略。
	PreferredApiKeyFingerprint string
	RuntimeStates              []gatewayruntimecache.AccountAPIKeyRuntimeSelectionState
	entries                    []apiKeyEntry
	counter                    APIKeyRotationCounter
}

type selectedApiKeyEntry struct {
	key         string
	fingerprint string
	index       int
}

func cooldownUntilActive(cooldownUntil string) bool {
	parsed := parseIsoDate(cooldownUntil)
	if parsed == nil {
		return false
	}
	return parsed.UnixMilli() > gatewayupstream.NowMs()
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

func newIntPtr(value int) *int { return &value }
