package main

// xai-grok-usage-refresh 组合根适配器（AI 账户 Grok 用量快照设计 §4，Go 新增
// 任务族，归档 Node 无对应 scheduled job）：为 vendor_code='xai' 且
// type='oauth' 的账户周期性调用上游用量端点并落快照到 stats 库
// account_usage_snapshots（kind='xai_grok'，source='xai_grok_billing'）。
//   - 每轮全量扫描候选（xai oauth 账户数少，无 Node 式分页游标与候选租约，
//     进程内重叠由调度器 OverlapCoalesce 吸收）；
//   - 凭据经 V1 AES-GCM 封套解密取 access_token（xai oauth 凭据没有 api_key
//     字段，不做 J2 的 hasAtLeastOneAPIKey 过滤）；
//   - 出站走账户绑定代理（socks5→socks5h 远程 DNS），未绑定直连；
//   - 端点纯读、不标注幂等副作用；token 失效不主动换发（归既有凭据轮换
//     体系 oauth-keepalive-token-refresh / openai-oauth-access-token-refresh），
//     只记 failed；
//   - 单账户失败不影响其他账户，一轮内不重试。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/jobsched"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountbalance"
	"github.com/huanminabc/juhe-ai/backend-go-platform/proxyresolve"
	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamhttp"
	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamidentity"
)

const (
	// xaiGrokUsageRefreshInterval 与注册表 xai-grok-usage-refresh 的 interval
	// 对齐（next_refresh_after 推进量；设计 §3/§4：10 分钟足够）。
	xaiGrokUsageRefreshInterval = 10 * time.Minute
	// xaiGrokUsageHTTPTimeout 是单端点请求超时（设计 §4：timeout 60s 覆盖
	// billing+settings 两个端点，单请求 15s 对齐 J2 查询超时）。
	xaiGrokUsageHTTPTimeout = 15 * time.Second
	// xaiGrokUsageMaxBodyBytes 是单响应体读取上限（billing/settings 均为
	// 小 JSON，1 MiB 已远超实测规模，只防异常上游无限流）。
	xaiGrokUsageMaxBodyBytes = 1 << 20
	// xaiGrokUsageConcurrency 是账户间并发上限（设计 §4：≤4）。
	xaiGrokUsageConcurrency = 4
	// xaiGrokErrorMessageLimit 是 last_error_message 的 rune 截断上限。
	xaiGrokErrorMessageLimit = 500
)

// Grok 426 版本门触发器参数（客户端版本自动跟版设计 §8.3 第二期：426 降级
// 为触发器，零解析文案）。
const (
	// grokVersionGateTriggerCooldown 是两次触发版本刷新的最小冷却间隔
	//（≥10 分钟；原子时间戳 CompareAndSwap 去重，防 426 风暴重复刷新）。
	grokVersionGateTriggerCooldown = 10 * time.Minute
	// grokVersionGateTriggerRefreshTimeout 是 426 触发的后台刷新整体上限
	//（对齐注册表 upstream-client-version-refresh 的 Timeout 3min；单源 15s
	// 由 versiontracking.SourceTimeout 另行约束）。
	grokVersionGateTriggerRefreshTimeout = 3 * time.Minute
	// grokVersionGateExcerptLimit 是 426 告警日志响应体摘录的字节上限（原文
	// 有界留痕供人工判读，不解析）。
	grokVersionGateExcerptLimit = 300
)

// xaiGrokSnapshotKind / xaiGrokSnapshotSource 是快照行的 kind/source 固定值
// （maintenance schema 的 kind CHECK 已含 'xai_grok'）。
const (
	xaiGrokSnapshotKind   = "xai_grok"
	xaiGrokSnapshotSource = "xai_grok_billing"
)

// xaiGrokBillingResponse 是 GET <base>/billing?format=credits 的解析形状
// （设计 §2.1 实测样例；字段取舍见 parseXAIGrokBilling）。
type xaiGrokBillingResponse struct {
	Config *xaiGrokBillingConfig `json:"config"`
}

type xaiGrokBillingConfig struct {
	CurrentPeriod      *xaiGrokBillingPeriod `json:"currentPeriod"`
	CreditUsagePercent *float64              `json:"creditUsagePercent"`
	OnDemandUsed       *xaiGrokBillingValue  `json:"onDemandUsed"`
	OnDemandCap        *xaiGrokBillingValue  `json:"onDemandCap"`
	ProductUsage       json.RawMessage       `json:"productUsage"`
	BillingPeriodEnd   string                `json:"billingPeriodEnd"`
}

type xaiGrokBillingPeriod struct {
	Type  string `json:"type"`
	Start string `json:"start"`
	End   string `json:"end"`
}

type xaiGrokBillingValue struct {
	Val float64 `json:"val"`
}

// xaiGrokBillingParsed 是 billing 响应的派生结果（周期 end 已应用
// billingPeriodEnd 回退，on-demand 备用百分比已计算）。
type xaiGrokBillingParsed struct {
	CreditUsedPercent   *float64
	PeriodType          string
	PeriodStart         string
	PeriodEnd           string
	ProductUsageJSON    string
	OnDemandUsedPercent *float64
}

// parseXAIGrokBilling 解析 billing 响应（纯函数）：
//   - 主用量 config.creditUsagePercent，缺失则快照不写该字段（不算失败）；
//   - 周期 config.currentPeriod.{type,start,end}，end 缺失回退
//     config.billingPeriodEnd（设计 §2.1）；
//   - 分产品 config.productUsage 原样存 JSON 文本（缺失/null 不写）；
//   - onDemandUsed/onDemandCap 两者 val 均 >0 时算 used/cap*100 备用百分比。
func parseXAIGrokBilling(body []byte) (*xaiGrokBillingParsed, error) {
	var response xaiGrokBillingResponse
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("billing 响应不是合法 JSON: %w", err)
	}
	if response.Config == nil {
		return nil, errors.New("billing 响应缺少 config 对象")
	}
	config := response.Config
	parsed := &xaiGrokBillingParsed{CreditUsedPercent: config.CreditUsagePercent}
	if config.CurrentPeriod != nil {
		parsed.PeriodType = strings.TrimSpace(config.CurrentPeriod.Type)
		parsed.PeriodStart = strings.TrimSpace(config.CurrentPeriod.Start)
		parsed.PeriodEnd = strings.TrimSpace(config.CurrentPeriod.End)
	}
	if parsed.PeriodEnd == "" {
		parsed.PeriodEnd = strings.TrimSpace(config.BillingPeriodEnd)
	}
	if text := strings.TrimSpace(string(config.ProductUsage)); text != "" && text != "null" {
		parsed.ProductUsageJSON = string(config.ProductUsage)
	}
	if config.OnDemandUsed != nil && config.OnDemandCap != nil &&
		config.OnDemandUsed.Val > 0 && config.OnDemandCap.Val > 0 {
		percent := config.OnDemandUsed.Val / config.OnDemandCap.Val * 100
		parsed.OnDemandUsedPercent = &percent
	}
	return parsed, nil
}

// parseXAIGrokSettingsTier 解析 settings 响应的套餐名字段（设计 §2.2）；
// 缺失或为空返回 ""（快照不写 grok_subscription_tier）。
func parseXAIGrokSettingsTier(body []byte) (string, error) {
	var settings map[string]any
	if err := json.Unmarshal(body, &settings); err != nil {
		return "", fmt.Errorf("settings 响应不是合法 JSON: %w", err)
	}
	tier, _ := settings["subscription_tier_display"].(string)
	return strings.TrimSpace(tier), nil
}

// xaiGrokSnapshotPayload 是 account_usage_snapshots.snapshot_json 的持久化
// 形状（grok_ 前缀对齐 codex_* 惯例，设计 §3）；可选字段 omitempty 不写。
type xaiGrokSnapshotPayload struct {
	GrokCreditUsedPercent   *float64 `json:"grok_credit_used_percent,omitempty"`
	GrokPeriodType          string   `json:"grok_period_type,omitempty"`
	GrokPeriodStart         string   `json:"grok_period_start,omitempty"`
	GrokPeriodEnd           string   `json:"grok_period_end,omitempty"`
	GrokSubscriptionTier    string   `json:"grok_subscription_tier,omitempty"`
	GrokProductUsageJSON    string   `json:"grok_product_usage_json,omitempty"`
	GrokOnDemandUsedPercent *float64 `json:"grok_on_demand_used_percent,omitempty"`
}

// buildXAIGrokSnapshotPayload 组装快照 JSON 载荷（纯函数）；subscriptionTier
// 为空时不写套餐名字段。
func buildXAIGrokSnapshotPayload(billing *xaiGrokBillingParsed, subscriptionTier string) (*xaiGrokSnapshotPayload, error) {
	if billing == nil {
		return nil, errors.New("billing 解析结果为空")
	}
	return &xaiGrokSnapshotPayload{
		GrokCreditUsedPercent:   billing.CreditUsedPercent,
		GrokPeriodType:          billing.PeriodType,
		GrokPeriodStart:         billing.PeriodStart,
		GrokPeriodEnd:           billing.PeriodEnd,
		GrokSubscriptionTier:    subscriptionTier,
		GrokProductUsageJSON:    billing.ProductUsageJSON,
		GrokOnDemandUsedPercent: billing.OnDemandUsedPercent,
	}, nil
}

// truncateXAIGrokErrorMessage 把错误文案 rune 截断到上限（异常上游的响应体
// 片段不撑爆 last_error_message）。
func truncateXAIGrokErrorMessage(text string) string {
	text = strings.TrimSpace(text)
	runes := []rune(text)
	if len(runes) <= xaiGrokErrorMessageLimit {
		return text
	}
	return string(runes[:xaiGrokErrorMessageLimit])
}

// decryptXAIGrokCredentials 解密凭据：明文 JSON（测试/未启用凭据封套的本地
// 库）直接接受，否则走 V1 AES-GCM 封套（对齐 balanceDetectRuntime 解密顺序）。
func decryptXAIGrokCredentials(secret, envelope string) (map[string]any, error) {
	var credentials map[string]any
	if err := json.Unmarshal([]byte(envelope), &credentials); err == nil {
		return credentials, nil
	}
	plain, err := accountbalance.DecryptV1Envelope(secret, envelope)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(plain, &credentials); err != nil {
		return nil, err
	}
	return credentials, nil
}

func credentialText(credentials map[string]any, key string) string {
	if value, ok := credentials[key].(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}

// xaiGrokUsageRuntime 承载刷新任务族的业务/统计库句柄与出站语境。
type xaiGrokUsageRuntime struct {
	business *businessDB
	statsDB  *sql.DB
	secret   string
	nowFunc  func() time.Time
	logger   *slog.Logger
	// proxyResolver 是池绑定候选的只读解析器（代理池设计 §5.2/§5.3）：
	// Writer=nil 不补租约；Health=nil（PG pool_health_status 为事实源）。
	// 惰性构造，见 xaiGrokProxyResolveTargets。
	proxyResolver *proxyresolve.Resolver
	// clientFactory 可注入测试客户端工厂；nil 时按账户代理经
	// upstreamhttp.SharedClient 取进程级共享客户端（支持 socks5h）。
	clientFactory func(proxyURL string) (*http.Client, error)
	// dialGuard 是部署级上游 URL 守卫（与 /v1 派发、J2、健康探针共用
	// URLSecurityConfig 语义）：billing/settings 端点的 host 来自账户
	// 凭据 base_url，必须按同一策略校验；注入 clientFactory（测试）时不参与。
	dialGuard *upstreamhttp.DialGuard
	// versionRefreshTrigger 是版本跟版刷新入口（装配期由
	// wireXAIGrokUsageFamily 注入运行期延迟解引用
	// assembly.upstreamClientVersionRefresh 的闭包；字段为 nil 或入口未接线
	// 时 426 触发安全跳过）。
	versionRefreshTrigger func(ctx context.Context) error
	// lastVersionGateTrigger 是上次 426 触发刷新的 UnixNano 原子时间戳
	//（冷却去重；0 = 从未触发）。
	lastVersionGateTrigger atomic.Int64
}

func (r *xaiGrokUsageRuntime) clientFor(proxyURL string) (*http.Client, error) {
	if r.clientFactory != nil {
		return r.clientFactory(proxyURL)
	}
	return upstreamhttp.SharedClient(proxyURL, upstreamhttp.TransportOptions{DialGuard: r.dialGuard})
}

// xaiGrokProxyPasswordDecrypter 用同一 v1 AES-GCM 封套解开
// proxy_profiles.password_encrypted（明文 {"password": "..."}）。
type xaiGrokProxyPasswordDecrypter struct {
	secret string
}

func (d xaiGrokProxyPasswordDecrypter) DecryptProxyPassword(_ context.Context, encrypted string) (string, error) {
	plain, err := accountbalance.DecryptV1Envelope(d.secret, encrypted)
	if err != nil {
		return "", err
	}
	var envelope struct {
		Password *string `json:"password"`
	}
	if err := json.Unmarshal(plain, &envelope); err != nil {
		return "", err
	}
	if envelope.Password == nil {
		return "", errors.New("代理密码缺失")
	}
	return *envelope.Password, nil
}

// xaiGrokProxyResolveTargets 惰性构造只读解析器并批量解析池绑定候选。
// business 句柄缺失（未接 DB 的纯单测运行态）返回错误，不得静默回退直连。
func (r *xaiGrokUsageRuntime) xaiGrokProxyResolveTargets(ctx context.Context, accountIDs []string) (map[string]proxyresolve.Target, error) {
	if r.proxyResolver == nil {
		if r.business == nil || r.business.db == nil {
			return nil, errors.New("Grok 用量代理解析器未初始化（缺业务库句柄）")
		}
		store, err := proxyresolve.NewPostgresStore(r.business.db)
		if err != nil {
			return nil, err
		}
		resolver, err := proxyresolve.New(proxyresolve.Options{
			Store:     store,
			Decrypter: xaiGrokProxyPasswordDecrypter{secret: r.secret},
		})
		if err != nil {
			return nil, err
		}
		r.proxyResolver = resolver
	}
	return r.proxyResolver.ResolveBatch(ctx, accountIDs)
}

// xaiGrokUsageAccount 是候选账户行的窄投影。池列与来源账户列承载有效目标
// 解析（代理池设计 §5.2）：授权实例（source 非空）取 source 池且租约键 =
// source account，实例自身池绑定不参与；普通账户用自身池绑定。
type xaiGrokUsageAccount struct {
	id                   string
	systemAccountID      string
	credentialsEncrypted string
	proxyProfileID       sql.NullString
	proxyPoolID          sql.NullString
	sourceAccountID      sql.NullString
	sourceProxyProfileID sql.NullString
	sourceProxyPoolID    sql.NullString
}

// listCandidates 全量查询活跃 xai oauth 账户（设计 §4：每轮全量处理）。
// status='active'：disabled/expired 账户的 token 多半已失效，刷新只会白耗
// 出站超时并制造失败噪音；账户重新启用后下一轮自动恢复采集。
func (r *xaiGrokUsageRuntime) listCandidates(ctx context.Context) ([]xaiGrokUsageAccount, error) {
	query := fmt.Sprintf(`
      SELECT a.id, a.system_account_id, a.credentials_encrypted, a.proxy_profile_id,
             COALESCE(a.proxy_pool_id, ''), a.authorization_instance_source_account_id,
             COALESCE(source_account.proxy_profile_id, ''),
             COALESCE(source_account.proxy_pool_id, '')
      FROM %s a
      LEFT JOIN %s source_account
        ON source_account.id = a.authorization_instance_source_account_id
       AND source_account.deleted_at IS NULL
      WHERE COALESCE(a.vendor_code, '') = ?
        AND a.account_type = 'oauth'
        AND a.status = 'active'
        AND a.deleted_at IS NULL
      ORDER BY a.id ASC
    `, r.business.table("accounts"), r.business.table("accounts"))
	rows, err := r.business.db.QueryContext(ctx, query, textParam("xai"))
	if err != nil {
		return nil, fmt.Errorf("读取 Grok 用量快照候选失败: %w", err)
	}
	defer rows.Close()
	accounts := []xaiGrokUsageAccount{}
	for rows.Next() {
		var (
			account     xaiGrokUsageAccount
			id, sysID   sql.NullString
			credentials sql.NullString
		)
		if err := rows.Scan(&id, &sysID, &credentials, &account.proxyProfileID,
			&account.proxyPoolID, &account.sourceAccountID,
			&account.sourceProxyProfileID, &account.sourceProxyPoolID); err != nil {
			return nil, err
		}
		account.id = id.String
		account.systemAccountID = sysID.String
		account.credentialsEncrypted = credentials.String
		accounts = append(accounts, account)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return accounts, nil
}

// xaiGrokEffectiveProxyURL 解析候选账户的有效代理出站 URL（代理池设计 §5.2/
// §5.3 只读入口）：池绑定（授权实例按 source 池，租约键 = source account，
// 实例自身池绑定不参与）走共享解析器只读解析当前租约成员；无有效租约/池不可
// 用返回明确错误（该候选按既有 failed 状态机落库并计数，不直连、不用旧成
// 员）。直接代理与无绑定保持既有 xaiGrokProxyRequestURL 语义（空 profileID
// 直连）。
func (r *xaiGrokUsageRuntime) xaiGrokEffectiveProxyURL(ctx context.Context, account xaiGrokUsageAccount) (string, error) {
	binding := proxyresolve.AccountBinding{
		AccountID:           account.id,
		SourceAccountID:     account.sourceAccountID.String,
		ConfiguredProfileID: account.proxyProfileID.String,
		ConfiguredPoolID:    account.proxyPoolID.String,
		SourceProfileID:     account.sourceProxyProfileID.String,
		SourcePoolID:        account.sourceProxyPoolID.String,
	}
	kind, targetID := binding.Effective()
	switch kind {
	case proxyresolve.BindingPool:
		targets, err := r.xaiGrokProxyResolveTargets(ctx, []string{account.id})
		if err != nil {
			return "", err
		}
		target := targets[account.id]
		if target.Available() {
			return target.URL, nil
		}
		return "", fmt.Errorf("Grok 用量候选 %s 的代理池租约不可用（%s）：%s，不直连",
			account.id, target.UnavailableCode, target.UnavailableMessage)
	case proxyresolve.BindingConflict:
		return "", fmt.Errorf("Grok 用量候选 %s 的代理与代理池同时绑定（数据损坏），不直连", account.id)
	case proxyresolve.BindingProfile:
		// 直接代理也按 Effective 的目标 ID 出站：授权实例必须使用 source
		// profile，而不是实例自身残留列（代理池设计 §5.2）。
		return r.xaiGrokProxyRequestURL(ctx, targetID)
	default:
		return r.xaiGrokProxyRequestURL(ctx, "")
	}
}

// xaiGrokProxyRequestURL 照 oauthrefresh.Store.proxyProfileRequestURL
// （branch for branch）把账户绑定的代理档案解析为出站 URL：空 profileID 直连
// （""）；缺失/停用/host 非法/协议不支持/密码解密失败一律报错且不回落直连。
// 原函数是 oauthrefresh 包私有实现，此处照抄保持 jobs cmd 包内聚；密码封套
// 与 balanceDetectRuntime.proxyEnvelope 同一 V1 解密封装（明文 {"password":
// "..."}）。socks5 升级 socks5h（远程 DNS 解析）。
func (r *xaiGrokUsageRuntime) xaiGrokProxyRequestURL(ctx context.Context, proxyProfileID string) (string, error) {
	proxyProfileID = strings.TrimSpace(proxyProfileID)
	if proxyProfileID == "" {
		return "", nil
	}
	var (
		proxyType sql.NullString
		host      sql.NullString
		port      sql.NullInt64
		username  sql.NullString
		password  sql.NullString
		enabled   sql.NullBool
	)
	query := fmt.Sprintf(`SELECT type, host, port, username, password_encrypted, enabled
		FROM %s
		WHERE id = ?
		LIMIT 1`, r.business.table("proxy_profiles"))
	err := r.business.db.QueryRowContext(ctx, query, textParam(proxyProfileID)).Scan(
		&proxyType, &host, &port, &username, &password, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("账户绑定的代理配置不存在：%s", proxyProfileID)
	}
	if err != nil {
		return "", err
	}
	if !enabled.Valid || !enabled.Bool {
		return "", fmt.Errorf("账户绑定的代理配置已停用：%s", proxyProfileID)
	}
	hostText := strings.TrimSpace(host.String)
	portNumber := port.Int64
	if hostText == "" || !port.Valid || portNumber < 1 || portNumber > 65535 {
		return "", fmt.Errorf("账户绑定的代理配置 host/port 无效：%s", proxyProfileID)
	}
	scheme := strings.ToLower(strings.TrimSpace(proxyType.String))
	if scheme == "socks5" {
		scheme = "socks5h"
	}
	if scheme != "http" && scheme != "https" && scheme != "socks5h" {
		return "", fmt.Errorf("账户绑定的代理协议不支持：%s", strings.TrimSpace(proxyType.String))
	}
	parsed := &url.URL{Scheme: scheme, Host: net.JoinHostPort(hostText, strconv.FormatInt(portNumber, 10))}
	if user := strings.TrimSpace(username.String); user != "" {
		if strings.TrimSpace(password.String) == "" {
			return "", fmt.Errorf("账户绑定的代理配置缺少密码：%s", proxyProfileID)
		}
		plain, err := accountbalance.DecryptV1Envelope(r.secret, password.String)
		if err != nil {
			return "", fmt.Errorf("账户绑定的代理密码解密失败：%s", proxyProfileID)
		}
		var fields map[string]any
		if err := json.Unmarshal(plain, &fields); err != nil {
			return "", fmt.Errorf("账户绑定的代理密码解密失败：%s", proxyProfileID)
		}
		plainText, _ := fields["password"].(string)
		if strings.TrimSpace(plainText) == "" {
			return "", fmt.Errorf("账户绑定的代理密码解密失败：%s", proxyProfileID)
		}
		parsed.User = url.UserPassword(user, plainText)
	}
	return parsed.String(), nil
}

// fetchXAIGrokJSON GET 一个上游用量端点（单请求 15s 超时；请求头对齐
// xai-grok-cli 客户端画像，设计 §2.1）。非 2xx 报错并携带状态码与截断的
// 响应体片段；响应体经 ReadBounded 限读。
func (r *xaiGrokUsageRuntime) fetchXAIGrokJSON(ctx context.Context, client *http.Client, accessToken, endpointURL string) ([]byte, error) {
	fetchCtx, cancel := context.WithTimeout(ctx, xaiGrokUsageHTTPTimeout)
	defer cancel()
	// 凭据 base_url 派生的用量端点必须先过部署级 URL 守卫：直连在拨号期
	// 校验实际 socket 对端，代理分支的拨号期守卫只看代理主机，因此这里
	// 对最终目标做同一 ValidateHost（与余额/目录读取同口径：混合解析放行，
	// 全部命中保留段才拒绝）。
	if r.dialGuard != nil {
		parsed, parseErr := url.Parse(endpointURL)
		if parseErr != nil || parsed.Hostname() == "" {
			return nil, errors.New("用量端点地址无效")
		}
		port := parsed.Port()
		if port == "" {
			if parsed.Scheme == "https" {
				port = "443"
			} else {
				port = "80"
			}
		}
		if guardErr := r.dialGuard.ValidateHost(fetchCtx, parsed.Hostname(), port); guardErr != nil {
			var blocked *upstreamhttp.UnsafeResolvedUpstreamURLError
			if errors.As(guardErr, &blocked) {
				return nil, errors.New("用量端点地址不被允许")
			}
			return nil, errors.New("用量端点地址解析失败")
		}
	}
	request, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, endpointURL, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+accessToken)
	request.Header.Set("x-xai-token-auth", "xai-grok-cli")
	// 请求内身份快照（2026-11-06）：UA 与 x-grok-client-version 同一次请求
	// 消费两个身份值，构造处取一次快照用 GrokCLIVersion 两处复用，热刷新
	// 不再拆散两个头（旧实现两条独立 EffectiveGrokCLIVersion() 取值链）。
	grokIdentity := upstreamidentity.NewSnapshot()
	request.Header.Set("User-Agent", "xai-grok-workspace/"+grokIdentity.GrokCLIVersion())
	request.Header.Set("x-grok-client-version", grokIdentity.GrokCLIVersion())
	request.Header.Set("accept", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, err := upstreamhttp.ReadBounded(response.Body, xaiGrokUsageMaxBodyBytes)
	if err != nil {
		return nil, fmt.Errorf("读取上游用量响应失败: %w", err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		if response.StatusCode == http.StatusUpgradeRequired {
			// Grok 上游 426 版本门（设计 §8.3）：记录告警 + 触发版本刷新；
			// 不改变本函数的错误返回与调用方快照落库语义。日志里的
			// grok_cli_version 传入本次请求头消费的快照值，与实际请求头
			// 严格同源（观测时刻读 EffectiveGrokCLIVersion() 会在热刷新
			// 窗口与请求头分叉）。
			r.observeGrokVersionGate426(response.StatusCode, body, grokIdentity.GrokCLIVersion())
		}
		return nil, fmt.Errorf("上游用量端点返回 HTTP %d：%s",
			response.StatusCode, truncateXAIGrokErrorMessage(string(body)))
	}
	return body, nil
}

// observeGrokVersionGate426 记录一次 Grok 上游 426 版本门观测（设计 §8.3，
// 零解析文案）：①结构化告警日志 `grok_version_gate_426_observed`（状态码 +
// ≤300 字节响应体原文摘录 + 本次请求头实际使用的 grokCLI 快照版本）；②经
// 冷却去重后异步触发一次版本跟版刷新——尽力而为：失败仅记日志，不影响
// 调用方错误返回路径；冷却 ≥10 分钟由原子时间戳保证，并发 426 至多触发
// 一次。grokCLIVersion 由调用方从请求内身份快照传入（fetchXAIGrokJSON 的
// NewSnapshot），日志字段与请求头严格同源。
func (r *xaiGrokUsageRuntime) observeGrokVersionGate426(statusCode int, responseBody []byte, grokCLIVersion string) {
	if r.logger != nil {
		r.logger.Warn("Grok 上游返回 HTTP 426 版本门，已按冷却窗口触发版本跟版刷新",
			"event", "grok_version_gate_426_observed",
			"status_code", statusCode,
			"response_excerpt", truncateGrokVersionGateExcerpt(responseBody),
			"grok_cli_version", grokCLIVersion)
	}
	trigger := r.versionRefreshTrigger
	if trigger == nil {
		return
	}
	if !r.claimGrokVersionGateRefresh(r.nowFunc()) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), grokVersionGateTriggerRefreshTimeout)
		defer cancel()
		if err := trigger(ctx); err != nil {
			if r.logger != nil {
				r.logger.Warn("Grok 426 触发的版本跟版刷新失败（尽力而为，不影响原请求错误路径）",
					"event", "grok_version_gate_426_refresh_failed",
					"error", err.Error())
			}
		}
	}()
}

// claimGrokVersionGateRefresh 以原子时间戳做冷却窗口去重，认领成功返回
// true；冷却期内返回 false（CompareAndSwap 循环保证并发 426 下至多一次
// 认领，两次竞争必有一个失败方）。
func (r *xaiGrokUsageRuntime) claimGrokVersionGateRefresh(now time.Time) bool {
	for {
		last := r.lastVersionGateTrigger.Load()
		if last != 0 && now.UnixNano()-last < int64(grokVersionGateTriggerCooldown) {
			return false
		}
		if r.lastVersionGateTrigger.CompareAndSwap(last, now.UnixNano()) {
			return true
		}
	}
}

// truncateGrokVersionGateExcerpt 把 426 响应体按字节截断到告警摘录上限
// （原文留痕不解析；超限截断不补省略号，保持"≤300 字节"严格成立）。
func truncateGrokVersionGateExcerpt(responseBody []byte) string {
	if len(responseBody) <= grokVersionGateExcerptLimit {
		return string(responseBody)
	}
	return string(responseBody[:grokVersionGateExcerptLimit])
}

// xaiGrokUsageRoundSummary 是一轮刷新的聚合结果。
type xaiGrokUsageRoundSummary struct {
	Scanned int
	OK      int
	Failed  int
}

// runRound 执行一轮全量刷新：查候选 → 并发 ≤4 逐账户刷新 → 聚合。
// 候选查询失败返回错误交调度退避；单账户失败只计数不影响其他账户。
func (r *xaiGrokUsageRuntime) runRound(ctx context.Context) (xaiGrokUsageRoundSummary, error) {
	accounts, err := r.listCandidates(ctx)
	if err != nil {
		return xaiGrokUsageRoundSummary{}, err
	}
	summary := xaiGrokUsageRoundSummary{Scanned: len(accounts)}
	if len(accounts) == 0 {
		return summary, nil
	}
	semaphore := make(chan struct{}, xaiGrokUsageConcurrency)
	var (
		wg sync.WaitGroup
		mu sync.Mutex
	)
	for index := range accounts {
		if ctx.Err() != nil {
			break
		}
		account := accounts[index]
		wg.Add(1)
		semaphore <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-semaphore }()
			ok, refreshErr := r.refreshAccount(ctx, account)
			mu.Lock()
			defer mu.Unlock()
			if ok {
				summary.OK++
				return
			}
			summary.Failed++
			if r.logger != nil {
				r.logger.Warn("Grok OAuth 用量快照刷新失败",
					"event", "xai_grok_usage_refresh_account_failed",
					"account_id", account.id,
					"error", refreshErr)
			}
		}()
	}
	wg.Wait()
	return summary, nil
}

// refreshAccount 刷新单账户：任何失败先落 failed 状态机再原样返回错误
// （ok=false）；成功落 ok 快照（ok=true）。快照写入自身失败按账户失败上报。
func (r *xaiGrokUsageRuntime) refreshAccount(ctx context.Context, account xaiGrokUsageAccount) (bool, error) {
	payload, refreshErr := r.attemptAccount(ctx, account)
	if refreshErr == nil {
		if upsertErr := r.upsertSuccess(ctx, account, payload); upsertErr != nil {
			return false, upsertErr
		}
		return true, nil
	}
	if upsertErr := r.upsertFailure(ctx, account, truncateXAIGrokErrorMessage(refreshErr.Error())); upsertErr != nil {
		return false, fmt.Errorf("%v（快照失败状态写入也失败: %w）", refreshErr, upsertErr)
	}
	return false, refreshErr
}

// attemptAccount 取凭据 → 代理解析 → billing + settings → 解析为快照载荷。
func (r *xaiGrokUsageRuntime) attemptAccount(ctx context.Context, account xaiGrokUsageAccount) (*xaiGrokSnapshotPayload, error) {
	credentials, err := decryptXAIGrokCredentials(r.secret, account.credentialsEncrypted)
	if err != nil {
		return nil, fmt.Errorf("凭据解密失败: %w", err)
	}
	accessToken := credentialText(credentials, "access_token")
	if accessToken == "" {
		return nil, errors.New("凭据缺少 access_token")
	}
	baseURL := strings.TrimRight(credentialText(credentials, "base_url"), "/")
	if baseURL == "" {
		return nil, errors.New("凭据缺少 base_url")
	}
	proxyURL, err := r.xaiGrokEffectiveProxyURL(ctx, account)
	if err != nil {
		return nil, err
	}
	client, err := r.clientFor(proxyURL)
	if err != nil {
		return nil, err
	}
	billingBody, err := r.fetchXAIGrokJSON(ctx, client, accessToken, baseURL+"/billing?format=credits")
	if err != nil {
		return nil, fmt.Errorf("billing 查询失败: %w", err)
	}
	billing, err := parseXAIGrokBilling(billingBody)
	if err != nil {
		return nil, err
	}
	// settings 只取套餐名展示字段（设计 §2.2）：获取/解析失败不推翻 billing
	// 快照，按缺失处理（不写 grok_subscription_tier），warn 留痕。
	subscriptionTier := ""
	settingsBody, settingsErr := r.fetchXAIGrokJSON(ctx, client, accessToken, baseURL+"/settings")
	if settingsErr != nil {
		r.warnSettingsUnavailable(account, settingsErr)
	} else {
		subscriptionTier, err = parseXAIGrokSettingsTier(settingsBody)
		if err != nil {
			r.warnSettingsUnavailable(account, err)
			subscriptionTier = ""
		}
	}
	return buildXAIGrokSnapshotPayload(billing, subscriptionTier)
}

func (r *xaiGrokUsageRuntime) warnSettingsUnavailable(account xaiGrokUsageAccount, err error) {
	if r.logger == nil {
		return
	}
	r.logger.Warn("Grok OAuth settings 查询不可用，快照不写套餐名",
		"event", "xai_grok_usage_settings_unavailable",
		"account_id", account.id,
		"error", err)
}

// upsertSuccess 写入 ok 快照：snapshot_json/refresh_status/last_success_at
// 全量替换并清空 last_error_message；ON CONFLICT 不更新 created_at。
func (r *xaiGrokUsageRuntime) upsertSuccess(ctx context.Context, account xaiGrokUsageAccount, payload *xaiGrokSnapshotPayload) error {
	serialized, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	now := r.nowFunc().UTC()
	upsert := fmt.Sprintf(`
    INSERT INTO %s (
      system_account_id, account_id, kind, source, snapshot_json, refresh_status,
      last_attempt_at, last_success_at, next_refresh_after, last_error_message, updated_at, created_at
    ) VALUES (?, ?, '%s', '%s', ?, 'ok', ?, ?, ?, NULL, ?, ?)
    ON CONFLICT(system_account_id, account_id, kind) DO UPDATE SET
      source = excluded.source,
      snapshot_json = excluded.snapshot_json,
      refresh_status = excluded.refresh_status,
      last_attempt_at = excluded.last_attempt_at,
      last_success_at = excluded.last_success_at,
      next_refresh_after = excluded.next_refresh_after,
      last_error_message = excluded.last_error_message,
      updated_at = excluded.updated_at
  `, statsTable("account_usage_snapshots"), xaiGrokSnapshotKind, xaiGrokSnapshotSource)
	_, err = r.statsDB.ExecContext(ctx, upsert,
		textParam(account.systemAccountID), textParam(account.id), textParam(string(serialized)),
		timeParam(now), timeParam(now), timeParam(now.Add(xaiGrokUsageRefreshInterval)),
		timeParam(now), timeParam(now))
	if err != nil {
		return fmt.Errorf("写入 Grok 用量快照失败: %w", err)
	}
	return nil
}

// upsertFailure 写入 failed 状态机（设计 §4：任何失败 refresh_status='failed'
// +last_error_message，两种情况都写 last_attempt_at/next_refresh_after/
// updated_at）。已有行不触碰 snapshot_json/last_success_at/source——保留最近
// 一次成功 payload 供前端展示；无历史行（首次即失败）落 '{}' 占位
// （snapshot_json 列 NOT NULL，不能写 NULL）。
func (r *xaiGrokUsageRuntime) upsertFailure(ctx context.Context, account xaiGrokUsageAccount, errorMessage string) error {
	now := r.nowFunc().UTC()
	upsert := fmt.Sprintf(`
    INSERT INTO %s (
      system_account_id, account_id, kind, source, snapshot_json, refresh_status,
      last_attempt_at, last_success_at, next_refresh_after, last_error_message, updated_at, created_at
    ) VALUES (?, ?, '%s', '%s', '{}', 'failed', ?, NULL, ?, ?, ?, ?)
    ON CONFLICT(system_account_id, account_id, kind) DO UPDATE SET
      refresh_status = excluded.refresh_status,
      last_attempt_at = excluded.last_attempt_at,
      next_refresh_after = excluded.next_refresh_after,
      last_error_message = excluded.last_error_message,
      updated_at = excluded.updated_at
  `, statsTable("account_usage_snapshots"), xaiGrokSnapshotKind, xaiGrokSnapshotSource)
	_, err := r.statsDB.ExecContext(ctx, upsert,
		textParam(account.systemAccountID), textParam(account.id),
		timeParam(now), timeParam(now.Add(xaiGrokUsageRefreshInterval)),
		textParam(errorMessage), timeParam(now), timeParam(now))
	if err != nil {
		return fmt.Errorf("写入 Grok 用量快照失败状态失败: %w", err)
	}
	return nil
}

// wireXAIGrokUsageFamily 装配 xai-grok-usage-refresh。任一依赖缺失→登记
// disabled 并说明（不阻塞其他 job）。
func (a *workerAssembly) wireXAIGrokUsageFamily(ctx context.Context) error {
	name := "xai-grok-usage-refresh"
	if a.config.Secret == "" {
		a.registerDisabledJob(name, "缺 JUHE_AI_SECRET（凭据封套解密不可用）")
		return nil
	}
	business, err := openBusinessDB(a, "xai-grok-usage-business")
	if err != nil {
		return err
	}
	statsDB := business.db
	if err := ensureAccountUsageSnapshotsTable(ctx, statsDB); err != nil {
		a.registerDisabledJob(name, "统计库快照表校验失败："+err.Error())
		_ = business.close()
		return nil
	}
	// 出站防护（D-192/D-146）：与 /v1 派发、J2、健康探针共用部署级
	// URLSecurityConfig 语义。非法配置 fail-closed（禁用该任务并保留原始
	// 错误），不静默放行。
	usageSecurity, securityErr := upstreamhttp.URLSecurityConfigFromEnv(os.Getenv)
	if securityErr != nil {
		a.registerDisabledJob(name, "上游 URL 安全配置无效："+securityErr.Error())
		_ = business.close()
		return nil
	}
	runtime := &xaiGrokUsageRuntime{
		business:  business,
		statsDB:   statsDB,
		secret:    a.config.Secret,
		dialGuard: upstreamhttp.NewDialGuard(usageSecurity, nil, nil),
		nowFunc:   func() time.Time { return time.Now().UTC() },
		logger:    a.logger,
	}
	// Grok 426 版本门触发器（设计 §8.3 第二期）：注入运行期延迟解引用
	// upstreamClientVersionRefresh 的闭包——本家族先于 wireVersionTrackingFamily
	// 装配，刷新入口在运行期才非 nil；入口未接线（登记 disabled）时闭包返回
	// nil，触发安全跳过。
	runtime.versionRefreshTrigger = func(taskCtx context.Context) error {
		refresh := a.upstreamClientVersionRefresh
		if refresh == nil {
			return nil
		}
		return refresh(taskCtx)
	}
	a.addCloser(business.close)
	a.scheduleWiredJob(name, func(taskCtx context.Context, _ jobsched.TaskContext) (jobsched.TaskResult, error) {
		summary, runErr := runtime.runRound(taskCtx)
		if runErr != nil {
			return jobsched.TaskResult{}, runErr
		}
		a.logger.Info("Grok OAuth 用量快照刷新完成",
			"event", "xai_grok_usage_refresh_completed",
			"scanned", summary.Scanned,
			"ok", summary.OK,
			"failed", summary.Failed)
		return jobsched.TaskResult{}, nil
	})
	return nil
}
