package accounts

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountsbalance"
	accountbalance "github.com/huanminabc/juhe-ai/backend-go-platform/accountbalance"
)

// REFACTOR-0005 阶段 B 桥接层：余额与探子子域（accountsbalance）从根包拆出
// 后，门面在这里集中保留类型别名、错误哨兵别名、Store 方法转发与自由函数
// 转发，保证根包内既有引用（m11_routes.go HTTP 面、patch.go/write.go 写路径、
// w9d/w10a/w13a/w13g/w14b/w14l/w2 各波测试）与外部消费文件零改动。
//
// 降级留根（阶段 A 先例）：prepareBalanceDraft/balanceDraftRow（门面路由按
// 字段读取其私有结构，输入全部是门面 write-path helper）、
// findForceActivateSummary（ListPage 深读，经 Deps.FindAccountSummary 注入
// 子域）、m11ScheduleAllowed（schedule.go 门面面，经 Deps.ScheduleGate 注入）、
// hydrateOAuthUsageSnapshots（ListItem 投影循环）与
// StoreBalanceSnapshotCleaner（依赖门面 retryQueue 泛型 + *Store 统计删除面）
// 保留在门面。
//
// 转发每次以 Store 的活字段构造子域 Service（无缓存指针），因此
// "clone := *store; clone.db = ..." 的故障注入克隆语义保持不变。

// ---- 门面别名（子域导出类型） ----

type (
	// BalanceKeySnapshot mirrors AccountBalanceKeySnapshot.
	BalanceKeySnapshot = accountsbalance.BalanceKeySnapshot
	// BalanceDetails mirrors the GET /:id/balance/details projection.
	BalanceDetails = accountsbalance.BalanceDetails
	// BalanceRefreshCandidate mirrors AccountBalanceRefreshCandidate.
	BalanceRefreshCandidate = accountsbalance.BalanceRefreshCandidate
	// BalanceManualRefreshOutcome mirrors the manual refresh outcome tuple.
	BalanceManualRefreshOutcome = accountsbalance.BalanceManualRefreshOutcome
	// ManualBalanceRefresher is the narrow execution port for the live upstream
	// balance paths.
	ManualBalanceRefresher = accountsbalance.ManualBalanceRefresher
	// BalanceDraftProbeInput mirrors the AccountBalanceQueryCandidate shape.
	BalanceDraftProbeInput = accountsbalance.BalanceDraftProbeInput
	// ModelCatalogRefresher is the model-catalog discovery execution port.
	ModelCatalogRefresher = accountsbalance.ModelCatalogRefresher
	// ModelCatalogDiscoveryInput carries the prepared draft account.
	ModelCatalogDiscoveryInput = accountsbalance.ModelCatalogDiscoveryInput
	// BalanceCapabilityInput mirrors AccountBalanceCapabilityInput.
	BalanceCapabilityInput = accountsbalance.BalanceCapabilityInput
	// OAuthUsageWindow mirrors AccountOAuthUsageWindow.
	OAuthUsageWindow = accountsbalance.OAuthUsageWindow
	// OAuthUsageSnapshot mirrors AccountOAuthUsageSnapshot.
	OAuthUsageSnapshot = accountsbalance.OAuthUsageSnapshot
	// AccountBalanceSnapshotPublic mirrors AccountBalanceSnapshot（列表公共
	// 形状，剥 keyBalances；list.go ListItem 余额投影字段）.
	AccountBalanceSnapshotPublic = accountsbalance.AccountBalanceSnapshotPublic
	// BalanceSnapshotCleanupRequest mirrors AccountBalanceSnapshotCleanupRequest.
	BalanceSnapshotCleanupRequest = accountsbalance.BalanceSnapshotCleanupRequest
	// BalanceSnapshotCleaner is the nil-safe post-commit cleanup port.
	BalanceSnapshotCleaner = accountsbalance.BalanceSnapshotCleaner
)

// 根包历史私有名 → 子域类型别名（测试字面量沿用旧名）.
type balanceSnapshotRecord = accountsbalance.BalanceSnapshotRecord

// 错误哨兵（子域定义，门面别名保持 errors.Is 身份）.
var (
	errBalanceDetailsDisabled  = accountsbalance.ErrBalanceDetailsDisabled
	errBalanceDetailsForbidden = accountsbalance.ErrBalanceDetailsForbidden
	errBalanceRefreshForbidden = accountsbalance.ErrBalanceRefreshForbidden
)

// 清理 reason 常量（子域定义，门面别名）.
const (
	BalanceSnapshotCleanupReasonConfigurationChanged = accountsbalance.BalanceSnapshotCleanupReasonConfigurationChanged
	BalanceSnapshotCleanupReasonMultipleAPIKeys      = accountsbalance.BalanceSnapshotCleanupReasonMultipleAPIKeys
	BalanceSnapshotCleanupReasonBatchMultipleAPIKeys = accountsbalance.BalanceSnapshotCleanupReasonBatchMultipleAPIKeys
	BalanceSnapshotCleanupReasonBatchIdentityChanged = accountsbalance.BalanceSnapshotCleanupReasonBatchIdentityChanged

	// quotaRecoveryFixedJitterMinutes（原 quota_recovery.go 门面常量，子域
	// 导出后别名；m11_reads.go 展示面沿用旧名）.
	quotaRecoveryFixedJitterMinutes = accountsbalance.QuotaRecoveryFixedJitterMinutes

	// quotaRecoveryMaxPolicyBytes（同上；w14b/w14l 测试引用）.
	quotaRecoveryMaxPolicyBytes = accountsbalance.QuotaRecoveryMaxPolicyBytes
)

// ForceActivateResult mirrors the force-activate outcome the route consumes
// （summary 行是门面 ListItem 深读结果，留在门面定义；子域以
// ForceActivateOutcome{Account any} 跨桥，门面在此还原类型）.
type ForceActivateResult struct {
	Account *ListItem
	Changed bool
}

// ---- StoreBase 适配 + 子域 Service 构造（活字段，无缓存） ----
// storeBaseAdapter 复用 test_subdomain_bridge.go 的实现。

// balanceService builds the subdomain service over this store's live fields.
func (s *Store) balanceService() *accountsbalance.Service {
	return accountsbalance.New(storeBaseAdapter{s}, accountsbalance.Deps{
		// account_usage_snapshots 读写落在 stats 库句柄上（nil 回退共享句柄，
		// PG 同池、juhe_stats schema 全限定）。
		StatsDatabase:                s.statsQueryDB(),
		AuthorizedReadableIDs:        s.authorizedReadableIDs,
		AdvanceBatchDispatchRevision: s.advanceBatchDispatchRevision,
		FindAccountSummary: func(ctx context.Context, accountID, ownerID string) (any, error) {
			item, err := s.findForceActivateSummary(ctx, accountID, ownerID)
			if item == nil {
				return nil, err
			}
			return item, err
		},
		ScheduleGate:      m11ScheduleAllowed,
		ScheduleGateValue: m11ScheduleGateValue,
		// BUG-0286：余额输入身份摘要与 J2 写端同一算法源（shared 执行核）。
		// 读端行带凭据密文列原文：此处解密提取逻辑身份（base_url + 有效
		// Key 全池，与 J2 执行核同一 CredentialBalanceIdentity），解密失败
		// 该账户摘要置空 = 不显示快照（安全方向降级），warn 留痕。
		// 代理池设计 §10.3：proxyProfileID/proxyPoolID/proxyMemberProfileID
		// 是子域按 §5.2 有效目标解析后的三段（池绑定 = 池 ID + 当前租约成员，
		// 实例行按 source 覆盖），本桥只透传。
		BalanceInputDigest: func(providerCode, credentialFingerprint, configJSON, credentialsEnvelope, proxyProfileID, proxyPoolID, proxyMemberProfileID string) string {
			identity, err := s.balanceCredentialIdentity(credentialsEnvelope)
			if err != nil {
				slog.Warn("账户余额输入凭据身份提取失败，该账户余额显示回退待查询",
					"event", "account_balance_credential_identity_failed",
					"error", err)
				return ""
			}
			return accountbalance.BalanceInputDigest(providerCode, credentialFingerprint, configJSON, identity, proxyProfileID, proxyPoolID, proxyMemberProfileID)
		},
		NewDispatchID: func() string {
			return newID("dispatch")
		},
	})
}

// balanceCredentialIdentity 解密账户凭据密文并提取余额逻辑身份（base_url +
// 有效 Key 全池）。与 J2 直读 reader 同源：同一 DecryptJSON 解封、同一
// shared CredentialBalanceIdentity 提取，保证读写两侧摘要输入逐字节一致。
func (s *Store) balanceCredentialIdentity(envelope string) (string, error) {
	if strings.TrimSpace(envelope) == "" {
		return "", errors.New("凭据密文为空")
	}
	var payload map[string]any
	if err := DecryptJSON(s.secret, envelope, &payload); err != nil {
		return "", err
	}
	return accountbalance.CredentialBalanceIdentity(payload), nil
}

// ---- 手动余额刷新 / 模型目录注入口（Store 字段保留，组合根装配不变） ----

// SetManualBalanceRefresher wires the port (composition-root handover).
func (s *Store) SetManualBalanceRefresher(refresher ManualBalanceRefresher) {
	s.balanceRefresher = refresher
}

// BalanceRefresherPort exposes the wired manual balance refresher for the
// composition-root tests (nil when the port was left unwired).
func (s *Store) BalanceRefresherPort() ManualBalanceRefresher { return s.balanceRefresher }

// SetModelCatalogRefresher wires the port (composition-root handover).
func (s *Store) SetModelCatalogRefresher(refresher ModelCatalogRefresher) {
	s.modelCatalogRefresher = refresher
}

// ModelCatalogRefresherPort exposes the wired model catalog refresher for the
// composition-root tests (nil when the port was left unwired).
func (s *Store) ModelCatalogRefresherPort() ModelCatalogRefresher { return s.modelCatalogRefresher }

// ---- Store 方法转发（余额与探子子域） ----

// statsTable qualifies a juhe_stats table (juhe_stats schema-qualified).
func (s *Store) statsTable(name string) string {
	return s.balanceService().StatsTable(name)
}

// balanceAPIKeyFingerprint mirrors accountBalanceApiKeyFingerprint（子域为
// Service 方法，门面保留原 Store 方法形态）.
func (s *Store) balanceAPIKeyFingerprint(value string) string {
	return s.balanceService().BalanceAPIKeyFingerprint(value)
}

func (s *Store) loadBalanceSnapshotRecord(ctx context.Context, accountID string) (*balanceSnapshotRecord, error) {
	return s.balanceService().LoadBalanceSnapshotRecord(ctx, accountID)
}

func (s *Store) loadOpenAICodexUsageSnapshots(ctx context.Context, accountIDs []string) (map[string]*OAuthUsageSnapshot, error) {
	return s.balanceService().LoadOpenAICodexUsageSnapshots(ctx, accountIDs)
}

func (s *Store) loadXAIGrokUsageSnapshots(ctx context.Context, accountIDs []string) (map[string]*OAuthUsageSnapshot, error) {
	return s.balanceService().LoadXAIGrokUsageSnapshots(ctx, accountIDs)
}

func (s *Store) loadAnthropicUsageSnapshots(ctx context.Context, accountIDs []string) (map[string]*OAuthUsageSnapshot, error) {
	return s.balanceService().LoadAnthropicUsageSnapshots(ctx, accountIDs)
}

// loadRelayBalanceSnapshotRecords forwards the kind='relay_balance' batch
// reader（list.go 的余额快照列表叠加用）.
func (s *Store) loadRelayBalanceSnapshotRecords(ctx context.Context, accountIDs []string) (map[string]*balanceSnapshotRecord, error) {
	return s.balanceService().LoadRelayBalanceSnapshotRecords(ctx, accountIDs)
}

func (s *Store) FindBalanceDetails(ctx context.Context, accountID string, access AccessScope) (*BalanceDetails, error) {
	return s.balanceService().FindBalanceDetails(ctx, accountID, access)
}

func (s *Store) FindBalanceManualRefreshCandidate(ctx context.Context, accountID string) (*BalanceRefreshCandidate, error) {
	return s.balanceService().FindBalanceManualRefreshCandidate(ctx, accountID)
}

func (s *Store) ForceActivatePending(ctx context.Context, accountID string, access AccessScope) (*ForceActivateResult, error) {
	outcome, err := s.balanceService().ForceActivatePending(ctx, accountID, access)
	if outcome == nil || err != nil {
		return nil, err
	}
	account, _ := outcome.Account.(*ListItem)
	return &ForceActivateResult{Account: account, Changed: outcome.Changed}, nil
}

// ---- 门面留根：findForceActivateSummary / m11ScheduleAllowed ----

// findForceActivateSummary re-reads the sanitized account summary
// (Node findAccountSummaryAsync with the owner access).
func (s *Store) findForceActivateSummary(ctx context.Context, accountID, ownerID string) (*ListItem, error) {
	result, err := s.ListPage(ctx, AccessScope{ViewerID: ownerID}, ListOptions{IDs: []string{accountID}, Page: 1, PageSize: 1})
	if err != nil {
		return nil, err
	}
	if len(result.Items) == 0 {
		return nil, nil
	}
	return &result.Items[0], nil
}

// scheduleAllows evaluates the availability schedule at the given instant; a
// blank schedule stays always-allowed (Node
// isAccountAvailabilityScheduleAllowed with a null schedule).
func m11ScheduleAllowed(scheduleJSON string, now time.Time) bool {
	trimmed := strings.TrimSpace(scheduleJSON)
	if trimmed == "" {
		return true
	}
	schedule, err := ParseScheduleJSON(trimmed)
	if err != nil || schedule == nil {
		return true
	}
	if override, ok := ScheduleStatus(schedule, now); ok {
		return override == "active"
	}
	return true
}

// m11ScheduleGateValue 是 schedule JSON 文本形态的闸门派生值（设计 §3.1）：
// 空/不可解析 → NULL（闸门恒开），否则 1（时段内）/ 0（时段外）。写面
// （force-activate 等）用它落 accounts.availability_schedule_gate。
func m11ScheduleGateValue(scheduleJSON string, now time.Time) sql.NullInt64 {
	trimmed := strings.TrimSpace(scheduleJSON)
	if trimmed == "" {
		return sql.NullInt64{}
	}
	schedule, err := ParseScheduleJSON(trimmed)
	if err != nil || schedule == nil {
		return sql.NullInt64{}
	}
	return ScheduleGateValue(schedule, now)
}

// ---- 门面留根：prepareBalanceDraft（路由侧草稿准备） ----

// draftProtocolProfile 是 profile 行删除后草稿链的协议上下文投影（vendor 语义
// 推导，protocol_context.go）：m11 刷新面消费 id / protocolCode 两键。
type draftProtocolProfile struct {
	id           string
	protocolCode string
}

// balanceDraftRow is the draft-test account projection (the strict body
// account plus the group/owner resolution).
type balanceDraftRow struct {
	groupID          string
	groupName        string
	ownerID          string
	accountType      string
	providerCode     string
	providerProfile  *draftProtocolProfile
	credentials      Credentials
	proxyProfileID   *string
	supportedModels  []string
	healthCheckModel string
	healthCheckMode  string
}

// prepareBalanceDraft mirrors prepareAccountDraftTestSnapshotAsync for the
// balance probe: the group/owner contract checks plus the credentials
// normalization. Errors carry the Node 400 copy. profile 行已随目标 schema
// 退役（§9.3），协议上下文自 revision 38（§9.11，T253 过渡入参收口）起由
// 入参 connectionPresetCode 按 registry 唯一推导（protocolContextForPreset）：
// 旧过渡入参 providerProtocolProfileId 严格拒绝（与 /accounts/test-draft 同
// 口径，契约矩阵 §余额测试草稿行）；两键皆缺回落 vendor 语义默认（表单级
// 必填约束保证正常链路恒带 preset）；provider 归属校验为 vendors 表存在性
// （enabled，§2.1）。
func (s *Store) prepareBalanceDraft(ctx context.Context, accountInput map[string]any, access AccessScope) (*balanceDraftRow, error) {
	groupID := strings.TrimSpace(textString(accountInput["groupId"]))
	providerCode := strings.TrimSpace(textString(accountInput["providerCode"]))
	accountType := strings.TrimSpace(textString(accountInput["type"]))
	if groupID == "" || providerCode == "" || accountType == "" {
		return nil, &ValidationError{Message: "账户分组无效"}
	}
	if legacyProfileID := strings.TrimSpace(textString(accountInput["providerProtocolProfileId"])); legacyProfileID != "" {
		return nil, &ValidationError{Message: "草稿链不再接受 providerProtocolProfileId 入参，请改用 connectionPresetCode"}
	}
	if err := s.assertVendorEnabled(ctx, s.db, providerCode); err != nil {
		return nil, err
	}
	group, err := s.groupOwnerReference(ctx, s.db, groupID)
	if err != nil {
		return nil, err
	}
	if group == nil {
		return nil, &ValidationError{Message: "账户分组无效"}
	}
	owner := group.systemAccountID
	if owner == "" {
		owner = access.EffectiveViewerID()
	}
	if owner == "" {
		return nil, &ValidationError{Message: "账户分组缺少归属用户，无法测试"}
	}
	credentialsInput, _ := accountInput["credentials"].(map[string]any)
	if credentialsInput == nil {
		credentialsInput = map[string]any{}
	}
	// draftAccountCredentials: the oauth draft falls back to the vendor 默认
	// preset 的 registry default_base_url（§1.1 default_base_url 表，问题 B
	// 修复：anthropic/xai 等 OAuth 草稿得到各自上游根，不再是恒 OpenAI 官方
	// 根；profile 行的 baseURL 列已随表退役）；generic 语义退 legacy OpenAI
	// 官方根。
	if accountType == "oauth" && textString(credentialsInput["base_url"]) == "" {
		baseURL := vendorDefaultBaseURL(providerCode)
		if baseURL == "" {
			baseURL = "https://api.openai.com/v1"
		}
		credentialsInput["base_url"] = baseURL
	}
	protocol, protocolErr := draftProtocolContextFromInput(providerCode, strings.TrimSpace(textString(accountInput["connectionPresetCode"])))
	if protocolErr != nil {
		return nil, protocolErr
	}
	credentials, err := NormalizeAccountCredentialsForWrite(accountType, Credentials(credentialsInput), &EndpointModeDefaultContext{
		ProviderCode:              providerCode,
		AccountType:               accountType,
		ProviderProtocolProfileID: protocol.profileID,
		ProtocolCode:              protocol.protocolCode,
		ProtocolVersion:           protocol.protocolVersion,
	})
	if err != nil {
		return nil, err
	}
	row := &balanceDraftRow{
		groupID:          groupID,
		groupName:        group.name.String,
		ownerID:          owner,
		accountType:      accountType,
		providerCode:     providerCode,
		providerProfile:  &draftProtocolProfile{id: protocol.profileID, protocolCode: protocol.protocolCode},
		credentials:      credentials,
		healthCheckModel: textString(accountInput["healthCheckModel"]),
		healthCheckMode:  textString(accountInput["healthCheckEndpointMode"]),
	}
	if list, ok := accountInput["supportedModels"].([]any); ok {
		for _, item := range list {
			if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
				row.supportedModels = append(row.supportedModels, strings.TrimSpace(text))
			}
		}
	}
	if text, ok := accountInput["proxyProfileId"].(string); ok && strings.TrimSpace(text) != "" {
		row.proxyProfileID = &text
	}
	return row, nil
}

// ---- 门面留根：hydrateOAuthUsageSnapshots（ListItem 投影循环） ----

// hydrateOAuthUsageSnapshots mirrors the accountSummariesFromRows hydration
// (account-summary.repository.ts:1452 + :1575): gpt-provider oauth rows carry
// the Codex usage snapshot of the fact (credential-source) account id and
// xai-provider oauth rows carry the Grok billing usage snapshot (AI账户Grok
// 用量快照设计 §5) and anthropic-provider oauth rows carry the Claude
// unified-rate-limit usage snapshot (§8.3); everything else stays undefined.
func (s *Store) hydrateOAuthUsageSnapshots(ctx context.Context, items []ListItem) error {
	// 快照 kind 按 provider 注入：gpt → openai_codex，xai → xai_grok，
	// anthropic → anthropic_claude（AI账户Grok用量快照设计 §8.3）。
	snapshotKind := func(item ListItem) string {
		if item.Type != "oauth" {
			return ""
		}
		if isGptVendorCodeToken(item.ProviderCode) {
			return "openai_codex"
		}
		if item.ProviderCode == "xai" {
			return "xai_grok"
		}
		if item.ProviderCode == "anthropic" {
			return "anthropic_claude"
		}
		return ""
	}
	factIDOf := func(item ListItem) string {
		if item.AuthorizationInstanceSourceAccountID != nil && *item.AuthorizationInstanceSourceAccountID != "" {
			return *item.AuthorizationInstanceSourceAccountID
		}
		return item.ID
	}
	codexIDs := []string{}
	grokIDs := []string{}
	claudeIDs := []string{}
	seen := map[string]bool{}
	for _, item := range items {
		kind := snapshotKind(item)
		if kind == "" {
			continue
		}
		factID := factIDOf(item)
		if seen[kind+"\x00"+factID] {
			continue
		}
		seen[kind+"\x00"+factID] = true
		switch kind {
		case "openai_codex":
			codexIDs = append(codexIDs, factID)
		case "xai_grok":
			grokIDs = append(grokIDs, factID)
		default:
			claudeIDs = append(claudeIDs, factID)
		}
	}
	if len(codexIDs) == 0 && len(grokIDs) == 0 && len(claudeIDs) == 0 {
		return nil
	}
	codexSnapshots := map[string]*OAuthUsageSnapshot{}
	if len(codexIDs) > 0 {
		snapshots, err := s.loadOpenAICodexUsageSnapshots(ctx, codexIDs)
		if err != nil {
			return err
		}
		codexSnapshots = snapshots
	}
	grokSnapshots := map[string]*OAuthUsageSnapshot{}
	if len(grokIDs) > 0 {
		snapshots, err := s.loadXAIGrokUsageSnapshots(ctx, grokIDs)
		if err != nil {
			return err
		}
		grokSnapshots = snapshots
	}
	claudeSnapshots := map[string]*OAuthUsageSnapshot{}
	if len(claudeIDs) > 0 {
		snapshots, err := s.loadAnthropicUsageSnapshots(ctx, claudeIDs)
		if err != nil {
			return err
		}
		claudeSnapshots = snapshots
	}
	for index := range items {
		kind := snapshotKind(items[index])
		if kind == "" {
			continue
		}
		factID := factIDOf(items[index])
		switch kind {
		case "openai_codex":
			if snapshot, ok := codexSnapshots[factID]; ok {
				items[index].OAuthUsage = snapshot
			}
		case "xai_grok":
			if snapshot, ok := grokSnapshots[factID]; ok {
				items[index].OAuthUsage = snapshot
			}
		default:
			if snapshot, ok := claudeSnapshots[factID]; ok {
				items[index].OAuthUsage = snapshot
			}
		}
	}
	return nil
}

// ---- 自由函数转发（配置归一、快照投影与配额恢复策略，根包测试沿用旧名） ----

func NormalizeAccountBalanceConfig(input any) (map[string]any, error) {
	return accountsbalance.NormalizeAccountBalanceConfig(input)
}

func EffectiveAccountApiKeys(credentials Credentials) []string {
	return accountsbalance.EffectiveAccountApiKeys(credentials)
}

func EffectiveAccountApiKeyCount(credentials Credentials) int {
	return accountsbalance.EffectiveAccountApiKeyCount(credentials)
}

func ValidateAccountBalanceCapability(account BalanceCapabilityInput, enabled bool) (bool, error) {
	return accountsbalance.ValidateAccountBalanceCapability(account, enabled)
}

func normalizeBalanceCustomConfig(value any, present bool) (map[string]any, error) {
	return accountsbalance.NormalizeBalanceCustomConfig(value, present)
}

func normalizedBalanceBaseURL(value any) string {
	return accountsbalance.NormalizedBalanceBaseURL(value)
}

func canonicalBalanceConfigJSON(config map[string]any) (string, error) {
	return accountsbalance.CanonicalBalanceConfigJSON(config)
}

func balanceSnapshotTimestampMs(value string) (int64, bool) {
	return accountsbalance.BalanceSnapshotTimestampMs(value)
}

func balanceSnapshotMatchesConfiguration(record *balanceSnapshotRecord, currentDigest string) bool {
	return accountsbalance.BalanceSnapshotMatchesConfiguration(record, currentDigest)
}

func balanceSnapshotPublicFromSnapshot(snapshot map[string]any) *AccountBalanceSnapshotPublic {
	return accountsbalance.BalanceSnapshotPublicFromSnapshot(snapshot)
}

func maskBalanceAPIKey(value string) string {
	return accountsbalance.MaskBalanceAPIKey(value)
}

func normalizeQuotaRecoveryPolicy(value any) (map[string]any, error) {
	return accountsbalance.NormalizeQuotaRecoveryPolicy(value)
}

func normalizeQuotaRecoverySchedule(value any) (map[string]any, error) {
	return accountsbalance.NormalizeQuotaRecoverySchedule(value)
}

func validQuotaRecoveryTimezone(name string) bool {
	return accountsbalance.ValidQuotaRecoveryTimezone(name)
}

func quotaRecoveryIntegerInRange(value any, min, max int, label string) (float64, error) {
	return accountsbalance.QuotaRecoveryIntegerInRange(value, min, max, label)
}

func jsonEncodeLength(value any) int {
	return accountsbalance.JSONEncodeLength(value)
}

func requiredRFC3339Instant(value, label string) (string, error) {
	return accountsbalance.RequiredRFC3339Instant(value, label)
}

func rfc3339InstantMilliseconds(value string) (int64, error) {
	return accountsbalance.RFC3339InstantMilliseconds(value)
}

func numberFromSnapshot(value any) (*float64, bool) {
	return accountsbalance.NumberFromSnapshot(value)
}

func optionalSnapshotString(value any) string {
	return accountsbalance.OptionalSnapshotString(value)
}

func oauthUsageSnapshotFromRow(source, snapshotJSON, refreshStatus, lastAttemptAt, lastSuccessAt, nextRefreshAfter, lastErrorMessage, updatedAt string) (*OAuthUsageSnapshot, error) {
	return accountsbalance.OAuthUsageSnapshotFromRow(source, snapshotJSON, refreshStatus, lastAttemptAt, lastSuccessAt, nextRefreshAfter, lastErrorMessage, updatedAt)
}

func xaiGrokUsageSnapshotFromRow(source, snapshotJSON, refreshStatus, lastAttemptAt, lastSuccessAt, nextRefreshAfter, lastErrorMessage, updatedAt string) (*OAuthUsageSnapshot, error) {
	return accountsbalance.XAIGrokUsageSnapshotFromRow(source, snapshotJSON, refreshStatus, lastAttemptAt, lastSuccessAt, nextRefreshAfter, lastErrorMessage, updatedAt)
}

func anthropicUsageSnapshotFromRow(source, snapshotJSON, refreshStatus, lastAttemptAt, lastSuccessAt, nextRefreshAfter, lastErrorMessage, updatedAt string) (*OAuthUsageSnapshot, error) {
	return accountsbalance.AnthropicUsageSnapshotFromRow(source, snapshotJSON, refreshStatus, lastAttemptAt, lastSuccessAt, nextRefreshAfter, lastErrorMessage, updatedAt)
}

func oauthUsageWindowFromSnapshot(snapshot map[string]any, window, updatedAt string) (*OAuthUsageWindow, error) {
	return accountsbalance.OAuthUsageWindowFromSnapshot(snapshot, window, updatedAt)
}
