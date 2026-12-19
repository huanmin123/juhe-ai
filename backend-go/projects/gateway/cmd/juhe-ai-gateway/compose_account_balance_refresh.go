package main

// BUG-0162 第五刀（去跨进程战役）：两个执行端口的进程内化装配。
//
//   - ManualBalanceRefresher：手动余额刷新执行原为 jobs /account-balance/manual
//     HTTP 桥（Node account-balance-handover.ts runAccountBalanceManualViaGo），
//     第四刀删除桥后本端口无生产实现（路由恒 500 / draft 降级快照）。本文件在
//     gateway 进程内装配共享 backend-go-platform/accountbalance 执行核心
//     （owner lease + account lease + snapshot CAS 与 jobs 周期任务共用同一
//     juhe_jobs.account_balance_* 四表；2026-11-01 起手动刷新 owner lease
//     下沉按账户独立 key（ManualOwnerLeaseKeyPrefix），不同账户完全并行，
//     同账户互斥由账户级租约承担，周期全局行保留给 jobs 单批次 writer）。
//   - ModelCatalogRefresher：模型目录刷新在全仓 Go 侧原本无上游 /models 拉取
//     实现（恒 400「获取上游模型目录失败」）。本文件经共享
//     backend-go-platform/upstreamcatalog 直连上游（Node
//     discoverAccountUpstreamModels 的进程内移植，多 Key 池取交集），与本地
//     provider_model_catalog 投影比对后返回
//     {addedModels, recommendedHealthCheckModel}（归档
//     account-model-catalog-refresh.service.ts:44-57 的结果形状）。
//
// 手动余额刷新经共享池使用 juhe_jobs.account_balance_* 租约四表（2026-10-24
// 存储形态收口：SQLite 独立租约库臂与 committed 快照 stats 直写臂删除——
// PG 形态由 jobs 的 account-balance-stats-projection 周期投影承担，gateway
// 不直写，行为零变化）。store 打开/契约校验失败时按 nil 端口降级（路由保持
// 既有 500/降级快照契约）并登记告警。目录刷新无 store 依赖，与余额刷新共用
// 同一装配门（见 wireInProcessBalanceAndCatalogRefresh）。

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/providers"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountbalance"
	capabilitydomain "github.com/huanminabc/juhe-ai/backend-go-platform/capabilitydomain"
	"github.com/huanminabc/juhe-ai/backend-go-platform/proxyresolve"
	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamcatalog"
	sharedupstreamhttp "github.com/huanminabc/juhe-ai/backend-go-platform/upstreamhttp"
)

// manualBalanceInputTTL 对齐归档 Node 桥的 20s 输入窗口
// （account-balance-handover.ts:228 deadline 20s；runner 探测上限 15s + CAS
// 写入余量）。
const manualBalanceInputTTL = 20 * time.Second

// sharedDBPool 把组合根共享业务库句柄适配成 accountbalance.PoolHandle。
// Close 是 no-op：连接池生命周期仍由 gateway pgpool registry 持有
// （composeSystemAPI Acquire 的 handle），store.Close 只做适配器收尾。
type sharedDBPool struct{ db *sql.DB }

func (p sharedDBPool) DB() *sql.DB  { return p.db }
func (p sharedDBPool) Close() error { return nil }

// gatewayManualBalanceRefresher 实现 accounts.ManualBalanceRefresher。
type gatewayManualBalanceRefresher struct {
	db           *sql.DB
	secret       string
	store        *accountbalance.Store
	runner       *accountbalance.Runner
	resolveProxy func(context.Context, string) (proxyresolve.Target, error)
	guard        *sharedupstreamhttp.DialGuard
	now          func() time.Time
}

// gatewayModelCatalogRefresher 实现 accounts.ModelCatalogRefresher。
type gatewayModelCatalogRefresher struct {
	db      *sql.DB
	secret  string
	catalog *providers.Store
	guard   *sharedupstreamhttp.DialGuard
	now     func() time.Time
}

// wireInProcessBalanceAndCatalogRefresh 装配两个进程内执行端口。手动余额
// 刷新的租约四表要求由受控数据库流程预置（只读契约校验），契约校验
// （CheckSchema）失败时按 nil 端口降级（路由保持既有 500/降级快照契约）并
// 登记告警，不阻塞组合根（对齐 wireInProcessAccountTestDispatch 的降级先例）；
// store 打开或 runner 创建失败则原样上抛使组合根启动失败。
func wireInProcessBalanceAndCatalogRefresh(composed *composition, cfg runtimeConfig, accountStore *accounts.Store, providerStore *providers.Store) error {
	// 出站防护单源（D-192/D-146）：余额查询与模型目录刷新与 /v1 派发共用
	// 部署级 URLSecurityConfig。此前两个执行器直接使用 SharedClient 且未
	// 携带 guard——strict 模式下（显式关闭私网放行）仍可经“公网域名解析到
	// 内网”完成 SSRF，与《核心功能设计》声明的“出站请求都必须经过 SSRF
	// 防护”不一致。
	urlGuard := sharedupstreamhttp.NewDialGuard(cfg.UpstreamURLSecurity, nil, nil)
	// 模型目录刷新：纯进程内 HTTP + 本地目录投影读。
	accountStore.SetModelCatalogRefresher(&gatewayModelCatalogRefresher{
		db:      composed.db,
		secret:  cfg.Secret,
		catalog: providerStore,
		guard:   urlGuard,
		now:     time.Now,
	})

	store, err := accountbalance.OpenStore(accountbalance.StoreConfig{
		Mode:         accountbalance.StorePostgres,
		PostgresPool: sharedDBPool{db: composed.db},
	})
	if err != nil {
		return fmt.Errorf("open account-balance gateway store: %w", err)
	}
	if err := store.CheckSchema(context.Background()); err != nil {
		// juhe_jobs 契约表缺失/角色不符：nil 端口降级（路由保持 Node 500
		// 契约），保留原始错误便于运维定位。
		slog.Warn("juhe_jobs 余额租约契约校验失败，进程内余额手动刷新不装配（路由保持 500 契约）",
			"event", "account_balance_manual_refresher_tables_missing", "error", err.Error())
		return nil
	}
	runner, err := accountbalance.NewRunner(accountbalance.RunnerConfig{
		Store:           store,
		OwnerID:         newGatewayBalanceOwnerID(),
		OwnerLeaseTTL:   time.Minute,
		AccountLeaseTTL: 30 * time.Second,
		// 手动刷新互斥粒度下沉账户级：owner lease 行按账户独立
		// （prefix+accountID，TTL 即上方 OwnerLeaseTTL 1 分钟），不同账户/不同
		// 用户的手动刷新完全并行；同账户并发（含与 jobs 周期批次同时查同一
		// 账户）由 account_balance_account_leases 互斥，仅该账户 409。周期
		// 全局 owner lease 行保留给 jobs 单批次 writer，手动不再争抢（设计
		// docs/functions/AI账户上游余额查询设计.md §5/§6）。
		ManualOwnerLeaseKeyPrefix: accountbalance.ManualOwnerLeaseKeyPrefix,
		CredentialSecret:          cfg.Secret,
		ProbeTimeout:              15 * time.Second,
		DialGuard:                 urlGuard,
		Now:                       time.Now,
	})
	if err != nil {
		return fmt.Errorf("create account-balance gateway runner: %w", err)
	}
	composed.shutdowns = append(composed.shutdowns, func() { _ = store.Close() })
	accountStore.SetManualBalanceRefresher(&gatewayManualBalanceRefresher{
		db:           composed.db,
		secret:       cfg.Secret,
		store:        store,
		runner:       runner,
		resolveProxy: manualProxyResolver(composed.db, cfg.Secret),
		guard:        urlGuard,
		now:          time.Now,
	})
	return nil
}

// newGatewayBalanceOwnerID 生成进程内唯一的 owner 身份（手动刷新按账户领取
// 独立租约行 account-balance-owner-manual:<accountID>，同账户互斥由该行的
// lease_until 保证；周期批次仍为全局单行。ID 仅用于持有者标识与诊断）。
func newGatewayBalanceOwnerID() string {
	buf := make([]byte, 6)
	_, _ = rand.Read(buf)
	return "gateway-manual-" + hex.EncodeToString(buf)
}

// resolveProxyURLEnvelope 解析草稿有效成员档案的出站代理信封（池草稿临时选定
// 成员的有效成员快照；非直连单代理绑定）。profile 不存在或已停用时显式报错
// （fail closed，不静默回落直连）；空 profileID 返回 (nil, nil)（无绑定直连）。
func resolveProxyURLEnvelope(ctx context.Context, db *sql.DB, secret, memberProfileID string) (*accountbalance.CredentialEnvelope, error) {
	profileID := strings.TrimSpace(memberProfileID)
	if profileID == "" {
		return nil, nil
	}
	table := "juhe_business.proxy_profiles"
	var (
		id, kind, host, username, encryptedPassword sql.NullString
		port                                        sql.NullInt64
		enabled                                     sql.NullBool
	)
	query := `SELECT id, type, host, port, username, password_encrypted, enabled
		FROM ` + table + ` WHERE id = ? LIMIT 1`
	query = strings.Replace(query, "?", "$1", 1)
	err := db.QueryRowContext(ctx, query, profileID).
		Scan(&id, &kind, &host, &port, &username, &encryptedPassword, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("代理不可用（有效成员档案不存在: %s）", profileID)
	}
	if err != nil {
		return nil, err
	}
	if !enabled.Valid || !enabled.Bool {
		return nil, fmt.Errorf("代理不可用（有效成员档案已停用: %s）", profileID)
	}
	proxyKind := kind.String
	if proxyKind == "socks5" {
		proxyKind = "socks5h"
	}
	if proxyKind != "http" && proxyKind != "https" && proxyKind != "socks5" && proxyKind != "socks5h" {
		return nil, fmt.Errorf("不支持的 proxy 类型=%s", proxyKind)
	}
	if strings.TrimSpace(host.String) == "" || port.Int64 < 1 || port.Int64 > 65535 {
		return nil, errors.New("代理地址无效")
	}
	password := ""
	if encryptedPassword.String != "" {
		plain, err := accountbalance.DecryptV1Envelope(secret, encryptedPassword.String)
		if err != nil {
			return nil, err
		}
		var value map[string]any
		if err := json.Unmarshal(plain, &value); err != nil {
			return nil, err
		}
		if text, ok := value["password"].(string); ok {
			password = text
		}
	}
	target := &url.URL{Scheme: proxyKind, Host: fmt.Sprintf("%s:%d", host.String, port.Int64)}
	if username.String != "" {
		target.User = url.UserPassword(username.String, password)
	}
	envelope, err := accountbalance.NewCredentialEnvelope(secret, "proxy_url", map[string]string{"url": target.String()})
	if err != nil {
		return nil, err
	}
	return &envelope, nil
}

// The read-only resolver normally treats invalid profiles as unavailable.
// Keep the original password error separate from a missing lease.
type manualProxyDecrypter struct {
	chainProxyPasswordDecrypter
	err error
}

func (d *manualProxyDecrypter) DecryptProxyPassword(ctx context.Context, encrypted string) (string, error) {
	password, err := d.chainProxyPasswordDecrypter.DecryptProxyPassword(ctx, encrypted)
	d.err = err
	return password, err
}

func manualProxyResolver(db *sql.DB, secret string) func(context.Context, string) (proxyresolve.Target, error) {
	return func(ctx context.Context, id string) (proxyresolve.Target, error) {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
		if err != nil {
			return proxyresolve.Target{}, err
		}
		defer tx.Rollback()
		store, err := proxyresolve.NewPostgresStore(tx)
		if err != nil {
			return proxyresolve.Target{}, err
		}
		decrypter := &manualProxyDecrypter{chainProxyPasswordDecrypter: chainProxyPasswordDecrypter{secret: secret}}
		resolver, err := proxyresolve.New(proxyresolve.Options{Store: store, Decrypter: decrypter})
		if err != nil {
			return proxyresolve.Target{}, err
		}
		targets, err := resolver.ResolveBatch(ctx, []string{id})
		if err != nil {
			return proxyresolve.Target{}, err
		}
		if decrypter.err != nil {
			return proxyresolve.Target{}, decrypter.err
		}
		if err := tx.Commit(); err != nil {
			return proxyresolve.Target{}, err
		}
		return targets[id], nil
	}
}

// buildManualInput 把候选行映射成共享执行核心的冻结输入（对齐归档 Node
// prepareAccountBalanceHandoverInput account-balance-handover.ts:220-269 +
// balanceCandidatesFromRows account-balance.repository.ts:938-971：
// InputVersion=dispatch_revision、Provider 缺省 openai、凭据信封直用
// credentials_encrypted 列密文（同 JUHE_AI_SECRET v1 信封）。凭据恒为账户
// 唯一 api_key（多 key 退役 2026-12-10），封套原样直传单 Key 路径；0 Key
// 仍拒绝。
func (r *gatewayManualBalanceRefresher) buildManualInput(ctx context.Context, candidate accounts.BalanceRefreshCandidate) (accountbalance.Input, error) {
	var credentials accounts.Credentials
	if err := accounts.DecryptJSON(r.secret, candidate.CredentialsEnvelope, &credentials); err != nil {
		return accountbalance.Input{}, fmt.Errorf("余额手动刷新候选凭据无法解封: %w", err)
	}
	// 单键门禁（多 key 退役 2026-12-10）：凭据唯一 api_key 有效即原样放行
	// （不拆包）；0 Key 仍拒绝（保留既有错误文案）。
	if len(accounts.EffectiveAccountApiKeys(credentials)) == 0 {
		return accountbalance.Input{}, errors.New("余额手动刷新输入必须包含一个有效的 API Key")
	}
	baseURL := strings.TrimRight(strings.TrimSpace(textFromCredentials(credentials["base_url"])), "/")
	if baseURL == "" {
		return accountbalance.Input{}, errors.New("余额手动刷新缺少 base_url")
	}
	var configMap map[string]any
	if err := json.Unmarshal([]byte(candidate.ConfigJSON), &configMap); err != nil {
		return accountbalance.Input{}, fmt.Errorf("余额手动刷新查询配置无效: %w", err)
	}
	config, err := accountbalance.NormalizeConfig(configMap)
	if err != nil {
		return accountbalance.Input{}, fmt.Errorf("余额手动刷新查询配置无效: %w", err)
	}
	if candidate.ConfigRevision < 1 {
		return accountbalance.Input{}, errors.New("余额手动刷新 configRevision 必须是正整数")
	}
	inputVersion := candidate.DispatchRevision
	if inputVersion < 1 {
		inputVersion = 1
	}
	provider := strings.TrimSpace(candidate.ProviderCode)
	if provider == "" {
		provider = "openai"
	}
	status := strings.TrimSpace(candidate.Status)
	if status == "" {
		status = "active"
	}
	now := r.now().UTC()
	input := accountbalance.Input{
		AccountID:       candidate.ID,
		SystemAccountID: candidate.SystemAccountID,
		InputVersion:    inputVersion,
		ConfigRevision:  candidate.ConfigRevision,
		Provider:        provider,
		Status:          status,
		Schedulable:     candidate.Schedulable,
		BaseURL:         baseURL,
		Config:          config,
		// credentials_encrypted 列即 v1 信封密文，解封后含 api_key 字段
		// （同 jobs buildQueryInput 的直用语义，不重复加密）。
		// CredentialFingerprint / ConfigJSON 原文随候选行携带：执行核据此打
		// 快照 inputDigest（BUG-0286），与 J2 周期路径同源同列。无池绑定账户为
		// 直连；有绑定时在返回前冻结租约和代理信封。
		CredentialFingerprint: candidate.CredentialFingerprint,
		ConfigJSON:            candidate.ConfigJSON,
		APIKey:                accountbalance.CredentialEnvelope{Kind: "api_key", Ciphertext: candidate.CredentialsEnvelope},
		Trigger:               accountbalance.TriggerManual,
		IssuedAt:              now,
		ExpiresAt:             now.Add(manualBalanceInputTTL),
		// 手动刷新没有 due fence（Node business fence 只约束周期恢复）。
		NextRefreshAt: nil,
	}
	poolID := strings.TrimSpace(candidate.SourcePoolID.String)
	if poolID == "" {
		poolID = strings.TrimSpace(candidate.ProxyPoolID.String)
	}
	if poolID != "" {
		if r.resolveProxy == nil {
			return accountbalance.Input{}, errors.New("余额代理解析器未装配")
		}
		target, err := r.resolveProxy(ctx, candidate.ID)
		if err != nil {
			return accountbalance.Input{}, err
		}
		if !target.Available() || target.Kind != proxyresolve.KindPoolMember || target.PoolID != poolID || target.MemberProfileID == "" || target.Generation < 1 {
			return accountbalance.Input{}, accounts.ErrBalanceProxyUnavailable
		}
		envelope, err := accountbalance.NewCredentialEnvelope(r.secret, "proxy_url", map[string]string{"url": target.URL})
		if err != nil {
			return accountbalance.Input{}, err
		}
		input.Proxy = &envelope
		input.ProxyPoolID = target.PoolID
		input.ProxyMemberProfileID = target.MemberProfileID
		input.ProxyLeaseGeneration = target.Generation
	}
	return input, nil
}

// RefreshManual 执行一次冻结手动输入并回读该输入的不可变 outcome
// （Service.RunManual 的进程内等价物，共享核心 accountbalance.Service 的
// outcome 解析语义：复核占锁→proxy_busy、其他 Errors→原样错误、Stale→stale、Skipped→lease_busy）。
func (r *gatewayManualBalanceRefresher) RefreshManual(ctx context.Context, candidate accounts.BalanceRefreshCandidate) (accounts.BalanceManualRefreshOutcome, error) {
	input, err := r.buildManualInput(ctx, candidate)
	if err != nil {
		return accounts.BalanceManualRefreshOutcome{}, err
	}
	report, err := r.runner.RunManual(ctx, input)
	if err != nil {
		return accounts.BalanceManualRefreshOutcome{}, err
	}
	if itemErr, ok := report.Errors[input.AccountID]; ok {
		if errors.Is(itemErr, accountbalance.ErrManualProxyBusy) {
			return accounts.BalanceManualRefreshOutcome{Outcome: "proxy_busy"}, nil
		}
		return accounts.BalanceManualRefreshOutcome{}, itemErr
	}
	if report.Stale > 0 {
		return accounts.BalanceManualRefreshOutcome{Persisted: false, Outcome: "stale"}, nil
	}
	if report.Skipped > 0 || report.Executed == 0 {
		return accounts.BalanceManualRefreshOutcome{Persisted: false, Outcome: "lease_busy"}, nil
	}
	outcome, found, err := r.store.LoadOutcome(ctx, accountbalance.OutcomeIDForInput(input))
	if err != nil {
		return accounts.BalanceManualRefreshOutcome{}, err
	}
	if !found {
		return accounts.BalanceManualRefreshOutcome{}, errors.New("余额手动刷新 outcome 未生成结果")
	}
	snapshot := snapshotToMap(outcome.Snapshot)
	return accounts.BalanceManualRefreshOutcome{Persisted: true, Outcome: "committed", Snapshot: snapshot}, nil
}

// TestDraft 执行非持久化草稿探测（Node testAccountBalanceCandidate 契约：
// 失败也解析成 status=failed 的快照，错误只用于路由渲染失败快照文案）。
// 草稿没有持久账户身份，执行信封使用占位身份并保持 20s 窗口。凭据恒为
// 账户唯一 api_key（多 key 退役 2026-12-10），封套保持既有单 Key 形状原样
// 走单 Key 路径；0 Key 仍拒绝。
func (r *gatewayManualBalanceRefresher) TestDraft(ctx context.Context, input accounts.BalanceDraftProbeInput) (map[string]any, error) {
	apiKeys := accounts.EffectiveAccountApiKeys(input.Credentials)
	if len(apiKeys) == 0 {
		return nil, errors.New("余额查询测试缺少 API Key")
	}
	baseURL := strings.TrimRight(strings.TrimSpace(textFromCredentials(input.Credentials["base_url"])), "/")
	if baseURL == "" {
		return nil, errors.New("余额查询测试缺少 base_url")
	}
	config, err := accountbalance.NormalizeConfig(input.Config)
	if err != nil {
		return nil, fmt.Errorf("余额查询测试配置无效: %w", err)
	}
	accountID := strings.TrimSpace(input.ID)
	if accountID == "" {
		accountID = "draft"
	}
	now := r.now().UTC()
	// 凭据唯一键 api_key（多 key 池封套已随退役删除）：保持既有
	// {"api_key": ...} 封面字节不变。
	keyEnvelope, err := accountbalance.NewCredentialEnvelope(r.secret, "api_key", map[string]any{"api_key": apiKeys[0]})
	if err != nil {
		return nil, err
	}
	probeInput := accountbalance.Input{
		AccountID:       accountID,
		SystemAccountID: "draft",
		InputVersion:    1,
		ConfigRevision:  1,
		Provider:        "openai",
		Status:          "active",
		Schedulable:     true,
		BaseURL:         baseURL,
		Config:          config,
		// 草稿快照不落库（inputDigest 无消费方），透传仅保持输入身份完整。
		// 池草稿的临时选定成员经 draft 有效成员快照进入，执行链据此解析出站
		// 代理（不直接绑定具体档案）。
		APIKey:    keyEnvelope,
		Trigger:   accountbalance.TriggerManual,
		IssuedAt:  now,
		ExpiresAt: now.Add(manualBalanceInputTTL),
	}
	proxy, err := resolveProxyURLEnvelope(ctx, r.db, r.secret, derefText(input.ProxyProfileID))
	if err != nil {
		return nil, err
	}
	probeInput.Proxy = proxy
	// 单键执行入口：输入按账户唯一 api_key 走既有单 Key 查询路径（行为
	// 零变化）。
	result, err := accountbalance.ExecuteAccountBalanceQuery(ctx, probeInput, accountbalance.QueryOptions{
		Secret:    r.secret,
		Now:       r.now,
		DialGuard: r.guard,
	})
	if err != nil {
		return nil, err
	}
	return snapshotToMap(accountbalance.ApplyManualQueryResult(result, r.now().UTC())), nil
}

// RefreshDraftModelCatalog 拉取上游模型目录并与本地 provider_model_catalog
// 投影比对（归档 refreshAccountDraftModelCatalogAsync
// account-model-catalog-refresh.service.ts:19-58 的进程内移植；多 Key 池取
// 交集 :60-94，addedModels :129-147，recommendedHealthCheckModel :114-127）。
func (r *gatewayModelCatalogRefresher) RefreshDraftModelCatalog(ctx context.Context, input accounts.ModelCatalogDiscoveryInput) (map[string]any, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(textFromCredentials(input.Credentials["base_url"])), "/")
	if baseURL == "" {
		return nil, errors.New("获取上游模型目录失败：账户缺少 base_url")
	}
	// 通用中转账户的凭据影子 base_url 是站点根（连接行才持有派生版本根），
	// 而上游 /models 必须打在版本根上（OpenAI / Anthropic + /v1，Gemini +
	// /v1beta）；厂商账户凭据影子本来就是版本根，保持原样。
	if isGenericAccountProvider(input.ProviderCode) {
		baseURL = genericDiscoveryBaseURL(baseURL, input.ProtocolCode)
	}
	// OAuth 账户退场后模型目录发现只走 API Key 池。
	apiKeys := accounts.EffectiveAccountApiKeys(input.Credentials)
	if len(apiKeys) == 0 {
		return nil, errors.New("获取上游模型目录失败：账户缺少 API Key")
	}
	proxyURL, err := r.resolveProxyURL(ctx, input.ProxyProfileID)
	if err != nil {
		return nil, err
	}
	catalogs := make([][]string, 0, len(apiKeys))
	for _, key := range apiKeys {
		ids, err := upstreamcatalog.FetchUpstreamModelIDs(ctx, upstreamcatalog.FetchOptions{
			BaseURL:                   baseURL,
			ProtocolCode:              input.ProtocolCode,
			Credential:                key,
			ProviderCode:              input.ProviderCode,
			ProviderProtocolProfileID: input.ProviderProfileID,
			ProxyURL:                  proxyURL,
			DialGuard:                 r.guard,
		})
		if err != nil {
			return nil, err
		}
		catalogs = append(catalogs, ids)
	}
	upstreamIDs := map[string]bool{}
	for _, id := range upstreamcatalog.IntersectModelIDs(catalogs) {
		upstreamIDs[id] = true
	}
	// 本地目录投影（Node listProviderModelCatalogAsync 传 includeUnpriced:
	// true；测试目录投影近似为含未上架模型的全量目录，只取 model +
	// supportedApiProtocols 两列）。通用中转账户没有 vendor 目录窗口：本地
	// 对齐侧取全局目录并按草稿能力域过滤（按名称匹配、域外模型不进入候选；
	// 未知名称因不在目录同样被排除，见计划 §1.5）。
	localModels, testModels, err := r.discoveryCatalogModels(ctx, input)
	if err != nil {
		return nil, err
	}
	result := map[string]any{
		"addedModels": accountModelCatalogAdditions(input.SupportedModels, upstreamIDs, localModels, input.ProviderCode, input.ProtocolCode),
	}
	if recommended := recommendedAccountHealthCheckModel(input.HealthCheckModel, upstreamIDs, testModels, input.ProviderCode, input.ProtocolCode); recommended != "" {
		result["recommendedHealthCheckModel"] = recommended
	}
	return result, nil
}

// discoveryCatalogModels resolves the local catalog rows the upstream list is
// matched against. 厂商账户保持 vendor 窗口；通用中转账户没有厂商归属，
// 本地侧取全局目录并按草稿能力域过滤，能力域缺省 chat（与表单默认一致）。
func (r *gatewayModelCatalogRefresher) discoveryCatalogModels(ctx context.Context, input accounts.ModelCatalogDiscoveryInput) ([]providers.ModelCatalogItem, []providers.ModelCatalogItem, error) {
	if !isGenericAccountProvider(input.ProviderCode) {
		localModels, err := r.catalog.ListProviderModelsForRequest(ctx, input.ProviderCode, false, true)
		if err != nil {
			return nil, nil, err
		}
		testModels, err := r.catalog.ListProviderModelsForRequest(ctx, input.ProviderCode, true, true)
		if err != nil {
			return nil, nil, err
		}
		return localModels, testModels, nil
	}
	localModels, err := r.catalog.ListGlobalCatalogModelsForRequest(ctx, false, true)
	if err != nil {
		return nil, nil, err
	}
	testModels, err := r.catalog.ListGlobalCatalogModelsForRequest(ctx, true, true)
	if err != nil {
		return nil, nil, err
	}
	domain := accountCapabilityDomain(input.CapabilityDomain)
	return filterCatalogModelsByDomain(localModels, domain), filterCatalogModelsByDomain(testModels, domain), nil
}

// isGenericAccountProvider reports whether the account identity is the
// provider-agnostic 通用中转 connector.
func isGenericAccountProvider(providerCode string) bool {
	return strings.EqualFold(strings.TrimSpace(providerCode), "generic")
}

// genericDiscoveryBaseURL derives the version root for 通用中转 upstream model
// discovery: OpenAI / Anthropic surfaces serve /models under /v1, Gemini native
// under /v1beta. The draft's credential base_url is the user-facing site root
// (a trailing version segment is normalized away first), mirroring the write
// path's connection derivation.
func genericDiscoveryBaseURL(siteRoot, protocolCode string) string {
	root := strings.TrimRight(strings.TrimSpace(siteRoot), "/")
	for _, suffix := range []string{"/v1beta", "/v1"} {
		if strings.HasSuffix(root, suffix) {
			root = strings.TrimSuffix(root, suffix)
			break
		}
	}
	if strings.EqualFold(strings.TrimSpace(protocolCode), "gemini") {
		return root + "/v1beta"
	}
	return root + "/v1"
}

// accountCapabilityDomain normalizes the draft domain; unknown/empty values
// fall back to chat (the pre-2026-12-02 draft always rode the chat lane).
func accountCapabilityDomain(value string) capabilitydomain.Domain {
	domain := capabilitydomain.Domain(strings.ToLower(strings.TrimSpace(value)))
	if domain.Valid() {
		return domain
	}
	return capabilitydomain.DomainChat
}

// filterCatalogModelsByDomain keeps catalog rows whose derived legacy mode
// belongs to the domain lane. Rows without a mode cannot prove their domain
// and are dropped (计划 §1.5：目录无法判定域的名称不自动加入).
func filterCatalogModelsByDomain(items []providers.ModelCatalogItem, domain capabilitydomain.Domain) []providers.ModelCatalogItem {
	allowed := domainCatalogModes(domain)
	filtered := make([]providers.ModelCatalogItem, 0, len(items))
	for _, item := range items {
		if item.Mode == nil || !allowed[*item.Mode] {
			continue
		}
		filtered = append(filtered, item)
	}
	return filtered
}

// domainCatalogModes maps a capability domain to the legacy catalog mode
// values it owns (mirror of 前端 DOMAIN_MODEL_MODES).
func domainCatalogModes(domain capabilitydomain.Domain) map[string]bool {
	switch domain {
	case capabilitydomain.DomainChat:
		return map[string]bool{"chat": true, "responses": true}
	case capabilitydomain.DomainEmbedding:
		return map[string]bool{"embedding": true}
	case capabilitydomain.DomainRerank:
		return map[string]bool{"rerank": true}
	case capabilitydomain.DomainVideo:
		return map[string]bool{"video": true}
	case capabilitydomain.DomainAudio:
		return map[string]bool{"audio": true}
	case capabilitydomain.DomainImage:
		return map[string]bool{"image_generation": true}
	}
	return map[string]bool{"chat": true, "responses": true}
}

// resolveProxyURL 解出草稿有效成员代理串（无绑定直连返回 ""，有效成员缺失/
// 不可用按错误上抛，路由渲染 400「获取上游模型目录失败」契约）。
func (r *gatewayModelCatalogRefresher) resolveProxyURL(ctx context.Context, proxyProfileID *string) (string, error) {
	envelope, err := resolveProxyURLEnvelope(ctx, r.db, r.secret, derefText(proxyProfileID))
	if err != nil || envelope == nil {
		return "", err
	}
	plain, err := accountbalance.DecryptV1Envelope(r.secret, envelope.Ciphertext)
	if err != nil {
		return "", err
	}
	var payload struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(plain, &payload); err != nil {
		return "", err
	}
	return payload.URL, nil
}

// providerModelSupportsProtocolProfile 移植归档
// account-model-normalization.ts:93-119（Go 协议档案没有 endpointFamilies
// 扩展，走默认 family 分支）。
func providerModelSupportsProtocolProfile(modelProtocols []string, providerCode, protocolCode string) bool {
	if len(modelProtocols) == 0 {
		return true
	}
	if isGenericAccountProvider(providerCode) {
		// 通用中转账户没有单一厂商协议档案：候选已由能力域过滤，账户支持
		// 协议集合由多条连接共同承载，不能再用测试协议收窄目录候选。
		return true
	}
	if strings.ToLower(strings.TrimSpace(providerCode)) == "gpt" {
		return true
	}
	profileProtocols := defaultProtocolFamilies(protocolCode)
	if len(profileProtocols) == 0 {
		return false
	}
	for _, protocol := range modelProtocols {
		if profileProtocols[protocol] {
			return true
		}
	}
	return false
}

// defaultProtocolFamilies 对齐归档 provider-protocol.ts:29-38 的 family 常量
// 与 account-model-normalization.ts:104-117 的默认集合。
func defaultProtocolFamilies(protocolCode string) map[string]bool {
	switch strings.ToLower(strings.TrimSpace(protocolCode)) {
	case "openai":
		return map[string]bool{"chat_completions": true, "responses": true}
	case "anthropic":
		return map[string]bool{"messages": true}
	case "gemini":
		return map[string]bool{
			"generate_content": true, "stream_generate_content": true,
			"count_tokens": true, "embed_content": true, "interactions": true,
		}
	default:
		return map[string]bool{}
	}
}

// accountModelCatalogAdditions 移植归档 accountModelCatalogAdditions
// （account-model-catalog-refresh.service.ts:129-147）。
func accountModelCatalogAdditions(supportedModels []string, upstreamIDs map[string]bool, localModels []providers.ModelCatalogItem, providerCode, protocolCode string) []string {
	selected := map[string]bool{}
	for _, model := range supportedModels {
		trimmed := strings.TrimSpace(model)
		if trimmed != "" {
			selected[trimmed] = true
		}
	}
	additions := []string{}
	seen := map[string]bool{}
	for _, item := range localModels {
		model := strings.TrimSpace(item.Model)
		if model == "" || seen[model] {
			continue
		}
		seen[model] = true
		if !providerModelSupportsProtocolProfile(item.SupportedAPIProtocols, providerCode, protocolCode) {
			continue
		}
		if !upstreamIDs[model] || selected[model] {
			continue
		}
		additions = append(additions, model)
	}
	return additions
}

// recommendedAccountHealthCheckModel 移植归档
// recommendedAccountHealthCheckModel（account-model-catalog-refresh.service.ts
// :114-127）：已配置模型在候选中则保持不变，否则取第一个候选，无候选返回空。
func recommendedAccountHealthCheckModel(configuredHealthCheckModel string, upstreamIDs map[string]bool, testModels []providers.ModelCatalogItem, providerCode, protocolCode string) string {
	candidates := []string{}
	for _, item := range testModels {
		model := strings.TrimSpace(item.Model)
		if model == "" || !upstreamIDs[model] {
			continue
		}
		if !providerModelSupportsProtocolProfile(item.SupportedAPIProtocols, providerCode, protocolCode) {
			continue
		}
		candidates = append(candidates, model)
	}
	configured := strings.TrimSpace(configuredHealthCheckModel)
	for _, candidate := range candidates {
		if candidate == configured {
			return configured
		}
	}
	if len(candidates) > 0 {
		return candidates[0]
	}
	return ""
}

// snapshotToMap 把余额快照投成 JSON map。accountbalance.Snapshot 全字段为
// string 底层类型 / int（types.go:46-58），json.Marshal 及其产物 Unmarshal 进
// map[string]any 恒成功，无 error 路径。
func snapshotToMap(snapshot accountbalance.Snapshot) map[string]any {
	encoded, _ := json.Marshal(snapshot)
	var payload map[string]any
	_ = json.Unmarshal(encoded, &payload)
	return payload
}

func textFromCredentials(value any) string {
	text, _ := value.(string)
	return text
}

func derefText(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
