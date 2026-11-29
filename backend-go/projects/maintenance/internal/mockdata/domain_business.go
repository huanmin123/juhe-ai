package mockdata

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcrypto"
	"github.com/huanminabc/juhe-ai/backend-go-platform/circuitstate"
)

// seedBusiness 是 business 域的造数实现（juhe_business 单 schema）：系统账户
// 与配套用户、AI 账户（含连接面 account_connections / account_endpoint_modes、
// 支持模型与入口映射）、分组（含超级分组）、路由策略与分组绑定、API Key（含
// 本地网关明文 Key）、授权与授权来源、团队、代理、公告、外部来源系统、响应
// 检查策略、模型目录样本、账户测试任务与模型检测题库。
//
// 范围与覆盖点见 docs/functions/Mockdata造数设计.md「数据边界」；本文件只放
// 该域函数与它的私有辅助，其他域不得在此写入。
//
// 列集与列型逐列对照现行 PG DDL（maintenance/internal/schema/
// pg_schema_business_tables.go）：布尔列（proxy_profiles.enabled、
// models.catalog_visible、account_test_tasks.cancel_requested）写 Go bool，
// timestamptz 列写 time.Time，其余 0/1 列写 integer；时间文本列沿用
// isoMillisLayout 的 UTC 毫秒 ISO 形态。字段合法性依据 DDL 的 NOT NULL /
// CHECK / 唯一索引、backend-go/shared/contracts 连接器 registry（允许连接
// 组合与 preset mode 词表的编译期唯一事实源）与 gateway 读路径的真实查询
// （分组调度策略必须是完整 16 键文档、API Key 额度窗口是
// {hourly,daily,weekly,monthly,total} 对象、时间计划是
// {enabled,timezone,mode,windows[,...]} 文档）。
func seedBusiness(ctx context.Context, e *env) (DomainResult, error) {
	guard, err := resolveBusinessGuard(ctx, e)
	if err != nil {
		return DomainResult{}, err
	}
	if guard.skip != "" {
		// 不静默降级：原因写进日志与（Counts 为空 ⇒ 未接线）覆盖报告的
		// notCovered 归属，让「business schema 为什么没数据」可查。
		e.logger.Info("mockdata business 域跳过", "reason", guard.skip)
		return DomainResult{Name: DomainBusiness}, nil
	}

	writer := &businessWriter{
		ctx:    ctx,
		env:    e,
		now:    e.options.clock(),
		secret: businessRuntimeSecret(e.options.Secret),
		counts: map[string]int{},
	}
	if err := e.tx(ctx, func(tx *sql.Tx) error {
		return writer.seed(tx, guard)
	}); err != nil {
		return DomainResult{}, err
	}

	// 摘要登记放在事务成功之后：半批数据不进摘要（事务失败时整体回滚）。
	e.setOwner(mockOwner{ID: guard.adminID, Username: guard.adminUsername, DisplayName: guard.adminDisplayName})
	for _, user := range writer.users {
		e.addMockUser(user)
	}
	for _, key := range writer.apiKeys {
		e.addAPIKey(key)
	}
	return DomainResult{Name: DomainBusiness, Counts: writer.counts}, nil
}

// bt 返回 juhe_business schema 下的全限定表名（本文件所有 SQL 的唯一拼表口）。
func bt(table string) string { return qualified(SchemaBusiness, table) }

// isoMillisLayout 与 seed 的时间文本一致：下游按字符串比较时间。
const isoMillisLayout = "2006-01-02T15:04:05.000Z"

// businessRuntimeSecret 解析凭据信封密钥：Options.Secret 为空时回落到与
// gateway/jobs/schema seed 相同的开发默认值，否则解密的账户凭据在默认开发
// 环境读不出来。
func businessRuntimeSecret(secret string) string {
	if trimmed := strings.TrimSpace(secret); trimmed != "" {
		return trimmed
	}
	return mockDefaultRuntimeSecret
}

// mockDefaultRuntimeSecret 与 gateway/cmd/juhe-ai-gateway/runtime.go 的
// defaultRuntimeSecret、schema 的 seedDefaultRuntimeSecret 同值；三处必须一致，
// 否则同一批造数数据在不同进程里解不开凭据。
const mockDefaultRuntimeSecret = "juhe-ai-dev-secret-change-me"

// mockPasswordIterations 与 gateway 当前 PBKDF2 目标迭代数一致（T169）。
const mockPasswordIterations = 600000

// businessGuard 是域前置条件：没有 schema 或没有 seed 的库不造业务数据。
//
// 为什么不硬报错：库级调用方可能在没有 EnsurePostgres/Seed 的库上直接调用
// Run（Run 主流程会先建后种，此处是防御）；此时该域没有数据、覆盖断言按
// 「未接线」呈现，而不是让整个造数失败。
type businessGuard struct {
	skip             string
	adminID          string
	adminUsername    string
	adminDisplayName string
	catalog          businessCatalog
}

// businessCatalog 是从 seed 数据里运行时解析出的真实 ID 组合：账户、分组、
// 映射都必须引用这些值，硬编码猜测会在 seed 变化后写出读不出来的行。
// 供应商与上游协议面重构（设计 §9）后目录源是 vendors + models 单表；
// provider_protocol_profiles 维度由连接器 registry 的 preset 常量取代。
type businessCatalog struct {
	vendors    []string
	mainVendor string
	// models 是目录里的文本模型（supported_endpoint_modes_json 含 chat lane
	// 形态）；image/audio/video 分类模型单列，账户支持模型与映射 target 只
	// 从文本列表取，媒体模型按样本需要显式追加。
	models      []businessModel
	imageModels []businessModel
	audioModels []businessModel
	videoModels []businessModel
}

// businessModel 是 models 表的一行读投影：id 是 models 主键（支持项
// catalog_model_id 的可选目录引用），name（upstream_model）是支持项上游名与
// media_jobs、account_test_tasks 等文本模型列的引用口径。
type businessModel struct {
	id    string
	name  string
	modes []string
}

// hasMode 判断该模型支持任一给定 endpoint mode。
func (m businessModel) hasMode(modes ...string) bool {
	for _, want := range modes {
		for _, mode := range m.modes {
			if mode == want {
				return true
			}
		}
	}
	return false
}

// resolveBusinessGuard 读取运行时的真实 ID；缺 schema/seed 时返回 skip 原因。
func resolveBusinessGuard(ctx context.Context, e *env) (businessGuard, error) {
	guard := businessGuard{}
	exists, err := tableExists(ctx, e.db, SchemaBusiness, "system_accounts")
	if err != nil {
		return guard, err
	}
	if !exists {
		return businessGuard{skip: "juhe_business 尚未初始化 schema（system_accounts 表缺失）"}, nil
	}
	for _, table := range []string{"vendors", "models", "account_connections", "groups", "super_group_members", "accounts", "api_keys"} {
		present, tableErr := tableExists(ctx, e.db, SchemaBusiness, table)
		if tableErr != nil {
			return guard, tableErr
		}
		if !present {
			return businessGuard{skip: "juhe_business 缺少表 " + table + "（schema 未 ensure）"}, nil
		}
	}
	if err := e.db.QueryRowContext(ctx, "SELECT id, username, display_name FROM "+bt("system_accounts")+" WHERE username = $1 LIMIT 1", defaultAdminUsername).
		Scan(&guard.adminID, &guard.adminUsername, &guard.adminDisplayName); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return businessGuard{skip: "未找到 seed 的 admin 系统账户（请先执行 --seed）"}, nil
		}
		return guard, err
	}
	catalog, err := loadBusinessCatalog(ctx, e.db)
	if err != nil {
		return guard, err
	}
	if catalog.mainVendor == "" || len(catalog.models) == 0 {
		return businessGuard{skip: "juhe_business 缺少 seed 的 vendor 或模型目录（请先执行 --seed）"}, nil
	}
	guard.catalog = catalog
	return guard, nil
}

// defaultAdminUsername 与 seed 的 system_accounts 行一致（Node 的 adminUsername）。
const defaultAdminUsername = "admin"

// loadBusinessCatalog 解析 vendor / 目录模型：账户与映射只能引用真实存在的
// vendor code 与 active 目录模型行。
func loadBusinessCatalog(ctx context.Context, db *sql.DB) (businessCatalog, error) {
	catalog := businessCatalog{}
	vendorRows, err := db.QueryContext(ctx, "SELECT code FROM "+bt("vendors")+" WHERE enabled = 1 ORDER BY code")
	if err != nil {
		return catalog, err
	}
	for vendorRows.Next() {
		var code string
		if err := vendorRows.Scan(&code); err != nil {
			vendorRows.Close()
			return catalog, err
		}
		catalog.vendors = append(catalog.vendors, code)
	}
	if err := vendorRows.Err(); err != nil {
		vendorRows.Close()
		return catalog, err
	}
	vendorRows.Close()
	for _, preferred := range []string{contracts.VendorGPT} {
		for _, code := range catalog.vendors {
			if code == preferred && catalog.mainVendor == "" {
				catalog.mainVendor = code
			}
		}
	}
	if catalog.mainVendor == "" && len(catalog.vendors) > 0 {
		catalog.mainVendor = catalog.vendors[0]
	}

	modelRows, err := db.QueryContext(ctx, `SELECT id, upstream_model, supported_endpoint_modes_json FROM `+bt("models")+`
		WHERE status = 'active' AND catalog_visible ORDER BY catalog_order, upstream_model`)
	if err != nil {
		return catalog, err
	}
	for modelRows.Next() {
		var (
			model     businessModel
			modesJSON string
		)
		if err := modelRows.Scan(&model.id, &model.name, &modesJSON); err != nil {
			modelRows.Close()
			return catalog, err
		}
		var decoded []string
		if err := json.Unmarshal([]byte(modesJSON), &decoded); err != nil {
			modelRows.Close()
			return catalog, fmt.Errorf("解析模型 %s 的 supported_endpoint_modes_json: %w", model.name, err)
		}
		model.modes = decoded
		switch {
		case model.hasMode(contracts.ModeImagesJSON):
			if len(catalog.imageModels) < 6 {
				catalog.imageModels = append(catalog.imageModels, model)
			}
		case model.hasMode(contracts.ModeAudioSpeech, contracts.ModeAudioTranscriptionJSON,
			contracts.ModeAudioJobCreate, contracts.ModeAudioJobGet, contracts.ModeAudioJobContent, contracts.ModeAudioJobCancel):
			if len(catalog.audioModels) < 6 {
				catalog.audioModels = append(catalog.audioModels, model)
			}
		case model.hasMode(contracts.ModeVideoCreate, contracts.ModeVideoGet,
			contracts.ModeVideoContent, contracts.ModeVideoCancel):
			if len(catalog.videoModels) < 6 {
				catalog.videoModels = append(catalog.videoModels, model)
			}
		default:
			// 其余按文本模型收录（chat / responses / messages / generate_content
			// 等 lane 形态），账户支持模型与映射 target 只从这里取。
			if len(catalog.models) < 24 {
				catalog.models = append(catalog.models, model)
			}
		}
	}
	if err := modelRows.Err(); err != nil {
		modelRows.Close()
		return catalog, err
	}
	modelRows.Close()
	return catalog, nil
}

// primaryTextModel 返回目录首个文本模型（含 models 行 id）；目录为空时用造数
// 自建的长上下文模型。供没有目录槽位的账户补兜底支持项，保证其 catalog_model_id
// 可解析到 models 行。
func (c businessCatalog) primaryTextModel() businessModel {
	if len(c.models) > 0 {
		return c.models[0]
	}
	model := businessModel{name: mockCustomModelLongContext}
	model.id = mockModelID(model.name)
	return model
}

// modelAt 取第 index 个目录模型，越界回落到首个可用模型。
func (c businessCatalog) modelAt(index int) businessModel {
	if len(c.models) == 0 {
		return businessModel{name: mockCustomModelLongContext}
	}
	if index < len(c.models) {
		return c.models[index]
	}
	return c.models[len(c.models)-1]
}

// audioModelAt 取第 index 个音频目录模型；目录里没有 audio 分类模型时回落到
// 造数自建的全域音频模型（seedMockModels 有定义，账户支持模型可解析）。
func (c businessCatalog) audioModelAt(index int) businessModel {
	if len(c.audioModels) == 0 {
		return businessModel{name: mockCustomModelAudio}
	}
	if index < len(c.audioModels) {
		return c.audioModels[index]
	}
	return c.audioModels[len(c.audioModels)-1]
}

// videoModelAt 取第 index 个视频目录模型；目录里没有 video 分类模型时回落
// sora-2（媒体设计 §4.2 的 OpenAI 视频形态基准模型，media_jobs 样本行用它）。
func (c businessCatalog) videoModelAt(index int) businessModel {
	if len(c.videoModels) == 0 {
		return businessModel{name: mockVideoModelFallback}
	}
	if index < len(c.videoModels) {
		return c.videoModels[index]
	}
	return c.videoModels[len(c.videoModels)-1]
}

// 造数标识与状态词表。
const (
	mockAccountStatusActive    = "active"
	mockAccountStatusPending   = "pending_test"
	mockAccountStatusDisabled  = "disabled"
	mockAccountStatusError     = "error"
	mockAccountStatusRateLimit = "rate_limited"
	mockAccountStatusTemporary = "temporary_unavailable"
	mockAccountStatusExpired   = "expired"
	mockAuthorizationActive    = "active"
	mockAuthorizationPaused    = "paused"
	mockAuthorizationExpired   = "expired"
	mockAuthorizationRevoked   = "revoked"
	// 直发+领取语义（revision 31）：资源归属人直接发出授权，pending 是接收方
	// 未领取（可领取/拒绝）的待决位，declined 是接收方拒绝领取的终态；两者让
	// 授权中心的「收到的授权」页签有可操作样本。
	mockAuthorizationPending    = "pending"
	mockAuthorizationDeclined   = "declined"
	mockCustomModelLongContext  = "mockdata-global-long-context"
	mockCustomModelImage        = "mockdata-global-image"
	mockCustomModelAudio        = "mockdata-global-audio"
	mockModelMappingSourceModel = "mockdata-global-long-context"
	// mockVideoModelFallback 是目录缺 video 分类行时 media_jobs 样本与账户
	// 支持模型的回落模型（媒体设计 §4.2 的 OpenAI 视频基准模型）。
	mockVideoModelFallback = "sora-2"
	// mockEntrySourceFamily / mockEntryTargetFamily 是 account_entry_mappings
	// 的 endpoint family 对（设计 §5.2 允许 18 对中的 #1：
	// chat_completions→chat_completions，形态 chat_json/chat_sse）。
	mockEntrySourceFamily = "chat_completions"
	mockEntryTargetFamily = "chat_completions"
	// mockAccountBaseURL 是主力账户连接的 base_url（gpt_openai_v1 preset 的
	// DefaultBaseURL；generic 连接 base_url NOT NULL 也用它）。
	mockAccountBaseURL = "https://api.openai.com/v1"
)

// businessWriter 承载一次 business 域写入的上下文：统一时钟、信封密钥与按表
// 统计的行数（DomainResult.Counts 直接取它）。
type businessWriter struct {
	ctx    context.Context
	env    *env
	now    time.Time
	secret string
	counts map[string]int

	users   []mockUser
	apiKeys []mockAPIKey
}

// stamp 返回本次造数基准时间的毫秒 ISO 字符串（时间文本列口径）。
func (w *businessWriter) stamp() string {
	return w.now.UTC().Format(isoMillisLayout)
}

// at 返回基准时间偏移后的毫秒 ISO 字符串。
func (w *businessWriter) at(offset time.Duration) string {
	return w.now.Add(offset).UTC().Format(isoMillisLayout)
}

// ts 返回基准时间偏移后的 UTC 时刻（timestamptz 列口径）。
func (w *businessWriter) ts(offset time.Duration) time.Time {
	return w.now.Add(offset).UTC()
}

// tsOrNil 偏移为 0 时返回 NULL，否则返回 timestamptz 值。
func (w *businessWriter) tsOrNil(offset time.Duration) any {
	if offset == 0 {
		return nil
	}
	return w.ts(offset)
}

// dateKey 返回基准时间偏移后的 YYYY-MM-DD。
func (w *businessWriter) dateKey(offsetDays int) string {
	return w.now.AddDate(0, 0, offsetDays).UTC().Format("2006-01-02")
}

// put 写入一行并记账。INSERT ... ON CONFLICT(主键) DO UPDATE + 确定性主键让
// 重复执行不报错也不叠加（cleanupAll 会先按标识清理，这里是第二道幂等保证）。
func (w *businessWriter) put(tx *sql.Tx, table string, columns map[string]any) error {
	if err := w.env.insertMapTx(w.ctx, tx, bt(table), columns); err != nil {
		return err
	}
	w.counts[table]++
	return nil
}

// putJSON 把值编码成 JSON 文本列；编码失败即错（造数不接受静默空 JSON）。
func (w *businessWriter) putJSON(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

// exec 执行一条非 INSERT 语句（创建事务收尾的 accounts health 三字段 UPDATE）。
// 失败即错：半批状态不能留在事务里。
func (w *businessWriter) exec(tx *sql.Tx, query string, args ...any) error {
	if _, err := tx.ExecContext(w.ctx, query, args...); err != nil {
		return fmt.Errorf("执行 %s: %w", query, err)
	}
	return nil
}

// seal 用 accountcrypto 的 v1 信封封装凭据明文，保证 gateway 读路径能解密。
func (w *businessWriter) seal(value any) (string, error) {
	return accountcrypto.EncryptJSON(w.secret, value)
}

// mockPasswordHash 生成 pbkdf2$sha512$600000$salt$digest 信封（Node hashPassword
// 的格式；salt 与 digest 都是 raw base64url），配套用户才能用固定口令登录。
func mockPasswordHash(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	saltText := base64.RawURLEncoding.EncodeToString(salt)
	derived, err := pbkdf2.Key(sha512.New, password, []byte(saltText), mockPasswordIterations, 32)
	if err != nil {
		return "", err
	}
	return strings.Join([]string{
		"pbkdf2", "sha512", fmt.Sprint(mockPasswordIterations),
		saltText, base64.RawURLEncoding.EncodeToString(derived),
	}, "$"), nil
}

// secretHash 是 sha256 hex（gateway HashSecret 的算法），用于 token_hash 与
// API Key 的 key_hash。
func secretHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// mockUserSeed 是一条配套系统账户样本。
type mockUserSeed struct {
	key        string
	id         string
	username   string
	display    string
	desc       string
	role       string
	status     string
	imageGen   bool
	aiLimit    int
	requestLim map[string]any
	lastLogin  time.Duration
}

// mockGroupSeed 是一条分组样本（设计 §8：分组无供应商维度）。
// groupType/groupKind 为空按 personal/standard；超级分组不接受账户直绑，账户
// 绑定由 seedSuperGroupMembers 落到其成员普通分组上。policyOverride 非空时
// 生成单键可选调度策略（普通分组可选调度策略设计 §2.2；默认值存 NULL）。
type mockGroupSeed struct {
	id             string
	name           string
	owner          string
	desc           string
	groupType      string
	groupKind      string
	members        []string
	enabled        bool
	isDefault      bool
	policyOverride map[string]any
}

// mockProxySeed 是一条代理样本。
type mockProxySeed struct {
	id       string
	name     string
	desc     string
	typ      string
	host     string
	port     int
	username string
	password string
	enabled  bool
}

// mockProxyPoolSeed 是一条代理池样本；成员按 priority 唯一（DDL
// UNIQUE(pool_id, priority)），weighted 池用 weight 表达流量占比。
type mockProxyPoolSeed struct {
	id       string
	name     string
	desc     string
	strategy string
	enabled  bool
	members  []mockProxyPoolMemberSeed
}

type mockProxyPoolMemberSeed struct {
	proxy   string
	weight  int
	enabled bool
}

// seed 按依赖顺序写入 business schema 的全部样本。模型目录样本先于 AI 账户：
// 支持项 catalog_model_id 与媒体任务等文本引用都以 models 行为前提。
func (w *businessWriter) seed(tx *sql.Tx, guard businessGuard) error {
	users, err := w.seedUsers(tx, guard)
	if err != nil {
		return err
	}
	proxies, err := w.seedProxies(tx, guard)
	if err != nil {
		return err
	}
	groups, groupInfo, err := w.seedGroups(tx, guard, users)
	if err != nil {
		return err
	}
	if err := w.seedMockModels(tx, guard, users); err != nil {
		return err
	}
	accounts, err := w.seedAccounts(tx, guard, users, groups, proxies)
	if err != nil {
		return err
	}
	if err := w.seedAccountRuntimeSamples(tx, guard, accounts); err != nil {
		return err
	}
	teams, err := w.seedTeams(tx, guard, users)
	if err != nil {
		return err
	}
	granteeIDs, err := w.seedAuthorizations(tx, guard, users, groups, accounts, teams)
	if err != nil {
		return err
	}
	if err := w.seedAuthorizationInstances(tx, guard, accounts, granteeIDs); err != nil {
		return err
	}
	if err := w.seedGroupAuthorizationSettings(tx, guard, groupInfo); err != nil {
		return err
	}
	keys, err := w.seedApiKeys(tx, guard, users, groups)
	if err != nil {
		return err
	}
	if err := w.seedMediaJobs(tx, guard, accounts, keys); err != nil {
		return err
	}
	if err := w.seedAnnouncements(tx, guard, users); err != nil {
		return err
	}
	if err := w.seedResponseInspectionPolicies(tx, guard, groups); err != nil {
		return err
	}
	if err := w.seedExternalIntegration(tx, guard); err != nil {
		return err
	}
	if err := w.seedOpenAICompatibleStorage(tx, guard, keys); err != nil {
		return err
	}
	if err := w.seedQuestionBank(tx, guard, users); err != nil {
		return err
	}
	return nil
}

// seedUsers 写入配套系统账户（mockdata_admin + 6 个普通用户），并登记摘要。
func (w *businessWriter) seedUsers(tx *sql.Tx, guard businessGuard) ([]mockUserSeed, error) {
	seeds := []mockUserSeed{
		{
			key: "manager", id: CleanupIDPrefix + "user_admin", username: CleanupIDPrefix + "admin",
			display: CleanupNamePrefix + "管理员用户",
			desc:    "Mockdata 普通管理员账号，用于管理员模式下验证管理员自有资源、筛选和创建目标",
			role:    "admin", status: mockAccountStatusActive, imageGen: true, aiLimit: 60,
			requestLim: map[string]any{"perMinute": 600, "perDay": 20000, "perMonth": 300000},
			lastLogin:  -2 * time.Hour,
		},
		{
			key: "ops", id: CleanupIDPrefix + "user_ops", username: CleanupIDPrefix + "ops",
			display: CleanupNamePrefix + "运维用户",
			desc:    "Mockdata 运维协作用户，用于账户授权、操作日志和调用方统计",
			role:    "user", status: mockAccountStatusActive, aiLimit: 40,
			requestLim: map[string]any{"perMinute": 240, "perDay": 8000},
			lastLogin:  -6 * time.Hour,
		},
		{
			key: "dev", id: CleanupIDPrefix + "user_dev", username: CleanupIDPrefix + "dev",
			display: CleanupNamePrefix + "研发用户",
			desc:    "Mockdata 研发协作用户，用于分组授权和团队授权",
			role:    "user", status: mockAccountStatusActive, aiLimit: 30,
			requestLim: map[string]any{"perMinute": 200, "perDay": 6000, "perWeek": 30000},
			lastLogin:  -30 * time.Hour,
		},
		{
			key: "tester", id: CleanupIDPrefix + "user_tester", username: CleanupIDPrefix + "tester",
			display: CleanupNamePrefix + "测试用户",
			desc:    "Mockdata 测试协作用户，用于团队授权和回归验证",
			role:    "user", status: mockAccountStatusActive, imageGen: true, aiLimit: 20,
			requestLim: map[string]any{"perMinute": 120, "perDay": 4000},
			lastLogin:  -3 * 24 * time.Hour,
		},
		{
			key: "finance", id: CleanupIDPrefix + "user_finance", username: CleanupIDPrefix + "finance",
			display: CleanupNamePrefix + "财务用户",
			desc:    "Mockdata 财务观察用户，用于额度和授权展示",
			role:    "user", status: mockAccountStatusActive, aiLimit: 10,
			requestLim: map[string]any{"perMinute": 60, "perDay": 1200, "perMonth": 20000},
		},
		{
			key: "viewer", id: CleanupIDPrefix + "user_viewer", username: CleanupIDPrefix + "viewer",
			display: CleanupNamePrefix + "只读观察用户",
			desc:    "Mockdata 观察用户，用于公告已读和操作可见性",
			role:    "user", status: mockAccountStatusActive, aiLimit: 5,
			requestLim: map[string]any{"perDay": 600},
		},
		{
			key: "disabled", id: CleanupIDPrefix + "user_disabled", username: CleanupIDPrefix + "disabled",
			display: CleanupNamePrefix + "停用用户",
			desc:    "Mockdata 停用用户，用于系统账号状态展示",
			role:    "user", status: "disabled",
		},
	}
	passwordHash, err := mockPasswordHash(MockUserPassword)
	if err != nil {
		return nil, err
	}
	now := w.stamp()
	for _, seed := range seeds {
		requestLimits := any(nil)
		if len(seed.requestLim) > 0 {
			encoded, encodeErr := w.putJSON(seed.requestLim)
			if encodeErr != nil {
				return nil, encodeErr
			}
			requestLimits = encoded
		}
		var lastLogin any
		if seed.lastLogin != 0 {
			lastLogin = w.at(seed.lastLogin)
		}
		var aiLimit any
		if seed.aiLimit > 0 {
			aiLimit = seed.aiLimit
		}
		if err := w.put(tx, "system_accounts", map[string]any{
			"id": seed.id, "username": seed.username, "display_name": seed.display,
			"description": seed.desc, "role": seed.role, "status": seed.status,
			"password_hash": passwordHash, "must_change_password": 0,
			"image_generation_enabled": boolInt(seed.imageGen), "ai_account_limit": aiLimit,
			"request_limits_json": requestLimits, "last_login_at": lastLogin,
			"created_at": now, "updated_at": now,
		}); err != nil {
			return nil, err
		}
		w.users = append(w.users, mockUser{
			Name: seed.key, ID: seed.id, Username: seed.username, DisplayName: seed.display,
			Role: seed.role, Status: seed.status, Password: MockUserPassword,
		})
	}
	// 会话样本：token_hash 用 sha256 hex（与 gateway 会话校验同算法），明文不落库。
	if err := w.put(tx, "system_sessions", map[string]any{
		"id": CleanupIDPrefix + "session_admin", "system_account_id": CleanupIDPrefix + "user_admin",
		"token_hash": secretHash(CleanupTracePrefix + "session-token-admin"),
		"expires_at": w.at(7 * 24 * time.Hour), "created_at": w.at(-1 * time.Hour),
		"last_seen_at": w.at(-10 * time.Minute),
	}); err != nil {
		return nil, err
	}
	return seeds, nil
}

// seedProxies 写入代理样本（http/socks5h/停用）与代理池（成员/租约引用），
// 返回 loginsuffix → id 映射；池成员键为 `<pool>_member`。
// proxy_profiles.enabled 是 boolean、last_tested_at/created_at/updated_at 是
// timestamptz（PG DDL 列型）。
func (w *businessWriter) seedProxies(tx *sql.Tx, guard businessGuard) (map[string]string, error) {
	seeds := []mockProxySeed{
		{
			id: CleanupIDPrefix + "proxy_http", name: CleanupNamePrefix + "HTTP 代理",
			desc: "Mockdata HTTP 代理，绑定到主力 API Key 账户", typ: "http",
			host: "127.0.0.1", port: 7890, username: "mock_proxy", password: "mock_proxy_password",
			enabled: true,
		},
		{
			id: CleanupIDPrefix + "proxy_socks", name: CleanupNamePrefix + "SOCKS 代理",
			desc: "Mockdata SOCKS 代理，绑定到 OAuth 账户", typ: "socks5h",
			host: "127.0.0.1", port: 1080, enabled: true,
		},
		{
			id: CleanupIDPrefix + "proxy_disabled", name: CleanupNamePrefix + "停用代理",
			desc: "Mockdata 停用代理，用于代理状态展示", typ: "http",
			host: "127.0.0.1", port: 18080, enabled: false,
		},
	}
	now := w.ts(0)
	ids := map[string]string{}
	for _, seed := range seeds {
		var sealed any
		if seed.password != "" {
			envelope, err := w.seal(map[string]string{"password": seed.password})
			if err != nil {
				return nil, err
			}
			sealed = envelope
		}
		var username any
		if seed.username != "" {
			username = seed.username
		}
		testStatus := "success"
		var latency, lastTested, outboundIP, outboundRegion, lastMessage any
		if seed.enabled {
			latency, lastTested, outboundIP, outboundRegion = 128, w.ts(-45*time.Minute), "203.0.113.10", "本地"
			lastMessage = "Mockdata 代理连通性正常"
		} else {
			testStatus = "unknown"
		}
		if err := w.put(tx, "proxy_profiles", map[string]any{
			"id": seed.id, "system_account_id": guard.adminID, "name": seed.name,
			"description": seed.desc, "type": seed.typ, "host": seed.host, "port": seed.port,
			"username": username, "password_encrypted": sealed, "enabled": seed.enabled,
			"test_status": testStatus, "latency_ms": latency, "outbound_ip": outboundIP,
			"outbound_region": outboundRegion, "last_test_message": lastMessage,
			"last_tested_at": lastTested, "created_at": now, "updated_at": now,
		}); err != nil {
			return nil, err
		}
		switch seed.id {
		case CleanupIDPrefix + "proxy_http":
			ids["http"] = seed.id
		case CleanupIDPrefix + "proxy_socks":
			ids["socks"] = seed.id
		default:
			ids["disabled"] = seed.id
		}
	}
	pools := []mockProxyPoolSeed{
		{
			id: CleanupIDPrefix + "pool_main", name: CleanupNamePrefix + "主代理池",
			desc: "Mockdata 轮询代理池，账户 acc_proxied 绑定并固化成员租约", strategy: "round_robin", enabled: true,
			members: []mockProxyPoolMemberSeed{
				{proxy: "http", weight: 1, enabled: true},
				{proxy: "socks", weight: 1, enabled: true},
			},
		},
		{
			id: CleanupIDPrefix + "pool_disabled", name: CleanupNamePrefix + "停用代理池",
			desc: "Mockdata 停用加权池，成员含停用代理，用于池状态与成员不可分配展示", strategy: "weighted", enabled: false,
			members: []mockProxyPoolMemberSeed{
				{proxy: "disabled", weight: 100, enabled: true},
				{proxy: "http", weight: 1, enabled: true},
			},
		},
	}
	poolKeys := map[string]string{
		CleanupIDPrefix + "pool_main":     "pool_main",
		CleanupIDPrefix + "pool_disabled": "pool_disabled",
	}
	for _, pool := range pools {
		if err := w.put(tx, "proxy_pools", map[string]any{
			"id": pool.id, "system_account_id": guard.adminID, "name": pool.name,
			"description": pool.desc, "strategy": pool.strategy, "enabled": pool.enabled,
			"created_at": now, "updated_at": now,
		}); err != nil {
			return nil, err
		}
		key := poolKeys[pool.id]
		ids[key] = pool.id
		for priority, member := range pool.members {
			profileID := ids[member.proxy]
			if profileID == "" {
				return nil, fmt.Errorf("代理池 %s 成员引用未知代理 %q", pool.id, member.proxy)
			}
			if err := w.put(tx, "proxy_pool_members", map[string]any{
				"pool_id": pool.id, "proxy_profile_id": profileID, "priority": priority,
				"weight": member.weight, "enabled": member.enabled,
				"created_at": now, "updated_at": now,
			}); err != nil {
				return nil, err
			}
			if priority == 0 {
				ids[key+"_member"] = profileID
			}
		}
	}
	return ids, nil
}

// boolInt 把布尔投影成 PG 的 0/1 integer（accounts / groups / api_keys 等
// 0/1 列在 DDL 里是 integer，只有少数列是 boolean——见各 seed 的列注释）。
func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

// mockSingleKeySchedulingPolicy 生成普通分组可选调度策略（普通分组可选调度
// 策略设计 §2.2，2026-11-19 修订后单键化）：只含 defaultSoftConcurrency，
// 默认 -1（关闭）；clientIpConcurrencyLimit 已迁至 API Key（revision 25），
// 造数不再写 IP 键。默认值由调用方存 NULL（与 gateway 写面一致）。
func mockSingleKeySchedulingPolicy(overrides map[string]any) map[string]any {
	policy := map[string]any{
		"defaultSoftConcurrency": -1,
	}
	for key, value := range overrides {
		policy[key] = value
	}
	return policy
}

// mockGroupInfo 是分组写入后的读回投影（授权分组设置需要复用分组类型）。
type mockGroupInfo struct {
	id        string
	groupType string
}

// seedGroups 写入分组样本：管理员级普通分组、每用户 1 个默认分组、管理员自有
// 分组与 3 个"授权给别人"的分组（设计 §8：分组不再携带供应商维度），以及 1 个
// 由两个普通分组成员构成的超级分组。2026-11-09 高并发分组退役：分组类型只有
// personal；2026-11-19 起分组策略单键化，样本只带 defaultSoftConcurrency。
func (w *businessWriter) seedGroups(tx *sql.Tx, guard businessGuard, users []mockUserSeed) (map[string]string, map[string]mockGroupInfo, error) {
	thresholdPolicy := map[string]any{
		"defaultSoftConcurrency": 12,
	}
	managerThresholdPolicy := map[string]any{
		"defaultSoftConcurrency": 10,
	}
	opsGrantedPolicy := map[string]any{
		"defaultSoftConcurrency": 6,
	}
	seeds := []mockGroupSeed{
		{id: CleanupIDPrefix + "group_main", name: CleanupNamePrefix + "主力分组", owner: guard.adminID,
			desc: "主力业务分组，包含高优先级与常规账户", enabled: true},
		{id: CleanupIDPrefix + "group_high", name: CleanupNamePrefix + "高并发 AI 分组", owner: guard.adminID,
			desc:           "普通分组，启用可选调度策略（单账户排队阈值），用于分组管理页策略摘要展示",
			enabled:        true,
			policyOverride: thresholdPolicy},
		{id: CleanupIDPrefix + "group_backup", name: CleanupNamePrefix + "备用分组", owner: guard.adminID,
			desc: "备用调度分组，包含降级账户和冷却样例", enabled: true},
		{id: CleanupIDPrefix + "group_oauth", name: CleanupNamePrefix + "OAuth 分组", owner: guard.adminID,
			desc: "OAuth 账户分组，用于 Codex 额度快照展示", enabled: true},
		{id: CleanupIDPrefix + "group_experiment", name: CleanupNamePrefix + "实验分组", owner: guard.adminID,
			desc: "实验分组，用于授权、额度和模型策略演示", enabled: true},
		{id: CleanupIDPrefix + "group_empty", name: CleanupNamePrefix + "空分组", owner: guard.adminID,
			desc: "空分组样本（enabled=0 且无账户绑定）", enabled: false},
		{id: CleanupIDPrefix + "group_manager_main", name: CleanupNamePrefix + "管理员自有分组",
			owner: CleanupIDPrefix + "user_admin",
			desc:  "普通管理员自有分组，用于管理员模式按管理员角色筛选和创建目标验收", enabled: true},
		{id: CleanupIDPrefix + "group_manager_high", name: CleanupNamePrefix + "管理员高并发分组",
			owner:   CleanupIDPrefix + "user_admin",
			desc:    "普通管理员自有分组，启用可选调度策略（单账户排队阈值），用于管理员角色下的 AI 分组管理验收",
			enabled: true, policyOverride: managerThresholdPolicy},
		{id: CleanupIDPrefix + "group_dev_granted", name: CleanupNamePrefix + "研发授权分组",
			owner: CleanupIDPrefix + "user_dev",
			desc:  "研发用户自有分组，主动授权给超级管理员，用于 AI 分组管理查看授权分组", enabled: true},
		{id: CleanupIDPrefix + "group_ops_granted", name: CleanupNamePrefix + "运维授权高并发分组",
			owner:   CleanupIDPrefix + "user_ops",
			desc:    "运维用户自有普通分组（带单账户排队阈值），授权给超级管理员后暂停，用于授权状态展示",
			enabled: true, policyOverride: opsGrantedPolicy},
		{id: CleanupIDPrefix + "group_tester_granted", name: CleanupNamePrefix + "测试授权过期分组",
			owner: CleanupIDPrefix + "user_tester",
			desc:  "测试用户自有分组，授权给超级管理员后过期，用于 AI 分组管理过期状态展示", enabled: true},
		// 超级分组样本（超级分组设计 §3.1/§3.2）：成员是两个启用普通分组，
		// 用于分组编辑器成员面板与「普通路由绑定单目标」的路由展示。
		{id: CleanupIDPrefix + "group_super", name: CleanupNamePrefix + "超级分组", owner: guard.adminID,
			desc:      "超级分组样本，组合主力分组与备用分组成员，用于超级分组成员面板与路由绑定展示",
			groupKind: "super", enabled: true,
			members: []string{CleanupIDPrefix + "group_main", CleanupIDPrefix + "group_backup"}},
	}
	// 规模化分组样本（2026-11-22 分页验证）：26 个普通分组供规模化团队各独占
	// 授权一个资源。scale_23/scale_24 归属研发/运维样本用户（团队照常独占授权）；
	// scale_25/scale_26 归属财务/观察用户且其团队不含管理员——授权中心 inbound
	// （grantee=admin）补量样本复用这两个分组，避开团队授权成员行占用的
	// (resource, grantee) 唯一键（idx_resource_authorizations_user_unique 全列
	// 唯一，终态行同样占键）。
	for i := 1; i <= 36; i++ {
		owner := guard.adminID
		desc := "Mockdata 分页验证规模化分组，供规模化团队独占授权"
		switch i {
		case 23:
			owner = CleanupIDPrefix + "user_dev"
			desc = "Mockdata 分页验证规模化分组（研发用户归属），团队独占授权"
		case 24:
			owner = CleanupIDPrefix + "user_ops"
			desc = "Mockdata 分页验证规模化分组（运维用户归属），团队独占授权"
		default:
			if i >= 25 {
				// scale_25..36 归属样本用户且其团队不含管理员：分组资源只被团队
				// 授权的 dev/tester 成员行占用，inbound（grantee=admin）补量样本
				// 复用时不会撞 (resource, grantee) 全列唯一键。
				owners := []string{
					CleanupIDPrefix + "user_finance", CleanupIDPrefix + "user_viewer",
					CleanupIDPrefix + "user_dev", CleanupIDPrefix + "user_ops",
					CleanupIDPrefix + "user_tester",
				}
				owner = owners[(i-25)%len(owners)]
				desc = "Mockdata 分页验证规模化分组（样本用户归属，团队无管理员在册），供 inbound 补量"
			}
		}
		seeds = append(seeds, mockGroupSeed{
			id:    fmt.Sprintf("%sgroup_scale_%02d", CleanupIDPrefix, i),
			name:  fmt.Sprintf("%s规模化分组%02d", CleanupNamePrefix, i),
			owner: owner, enabled: true, desc: desc,
		})
	}
	// 每个配套用户 1 个默认分组（is_default 唯一索引要求 (owner) 至多一行）。
	for _, user := range users {
		seeds = append(seeds, mockGroupSeed{
			id: CleanupIDPrefix + "group_default_" + user.key, name: CleanupNamePrefix + "默认分组",
			owner: user.id, enabled: true, isDefault: true,
			desc: "配套用户的默认分组，用于默认分组与授权分组的分流展示",
		})
	}
	now := w.stamp()
	ids := map[string]string{}
	info := map[string]mockGroupInfo{}
	for _, seed := range seeds {
		groupType := seed.groupType
		if groupType == "" {
			groupType = "personal"
		}
		groupKind := seed.groupKind
		if groupKind == "" {
			groupKind = "standard"
		}
		var policy any
		if seed.policyOverride != nil {
			normalized := mockSingleKeySchedulingPolicy(seed.policyOverride)
			// 默认值存 NULL（与 gateway 写面语义一致，契约 §2.2 规则 6）。
			if normalized["defaultSoftConcurrency"] != -1 {
				encoded, err := w.putJSON(normalized)
				if err != nil {
					return nil, nil, err
				}
				policy = encoded
			}
		}
		if err := w.put(tx, "groups", map[string]any{
			"id": seed.id, "system_account_id": seed.owner, "name": seed.name,
			"description": seed.desc,
			"enabled":     boolInt(seed.enabled), "is_default": boolInt(seed.isDefault),
			"group_type": groupType, "group_kind": groupKind, "scheduling_policy_json": policy,
			"created_at": now, "updated_at": now,
		}); err != nil {
			return nil, nil, err
		}
		for priority, memberID := range seed.members {
			if err := w.put(tx, "super_group_members", map[string]any{
				"id":              fmt.Sprintf("%ssgm_%s_%d", CleanupIDPrefix, strings.TrimPrefix(seed.id, CleanupIDPrefix+"group_"), priority),
				"super_group_id":  seed.id,
				"member_group_id": memberID,
				"priority":        priority,
				"enabled":         1,
				"created_at":      now, "updated_at": now,
			}); err != nil {
				return nil, nil, err
			}
		}
		key := strings.TrimPrefix(seed.id, CleanupIDPrefix+"group_")
		ids[key] = seed.id
		info[key] = mockGroupInfo{id: seed.id, groupType: groupType}
	}
	return ids, info, nil
}

// mockMappingSeed 是一条账户入口映射样本（account_entry_mappings）。
type mockMappingSeed struct {
	sourceModel  string
	sourceFamily string
	targetFam    string
	enabled      bool
}

// mockAccountSeed 是一条 AI 账户样本。
type mockAccountSeed struct {
	id          string
	name        string
	owner       string
	group       string
	slug        string
	typ         string
	status      string
	notes       string
	priority    int
	concurrency int
	rpm         int
	super       bool
	fallback    bool
	balance     bool
	// unschedulable 用反向布尔：样本里表达"可调度"的是绝大多数，默认零值即
	// 可调度，只有停调账户显式置位。
	unschedulable bool
	schedule      string
	proxy         string
	proxyPool     string
	proxyPoolKey  string
	tags          []string
	modelSlots    []int
	extraModels   []string
	// mediaModels 让 accountModels 追加目录里 audio / video 分类的模型引用
	//（媒体契约 §3.4：business 域样本引用 audio 分类模型目录行）。
	mediaModels bool
	expiresIn   time.Duration
	cooldownIn  time.Duration
	errorCode   string
	errorMsg    string
	keyPool     int
	keyStrategy string
	mappings    []mockMappingSeed
	oauth       bool

	// 连接计划（设计 §2.1）：vendor 为空表示 generic 账户（vendor_code SQL
	// NULL + generic_http driver）。未显式声明的账户走默认组合
	// gpt × api_key × gpt_openai_v1 × chat。extraPresets 为该账户追加的第二
	// 连接 preset（每账户 (account_id, connection_preset_code) 唯一）。
	domain       string
	vendor       string
	driver       string
	preset       string
	baseURL      string
	extraPresets []string

	// 运行时投影：写入时回填，授权实例与账户测试任务样本复用同一连接事实，
	// 不重新推导。
	primaryConnectionID string
	healthConnectionID  string
	// healthSupportModelID 是检查模型引用的支持项 id（accounts.health_check_
	// supported_model_id）；不是模型名，也不是 models 行 id。
	healthSupportModelID string
	healthMode           string
}

// accountConnectorPlan 是一条账户连接的造数计划：连接器 registry 允许组合
// （driver × account type × preset × domain）的投影，modes 是域 lane 与
// preset 词表的交集（contracts.AllowedModes）。
type accountConnectorPlan struct {
	id      string
	preset  string
	surface string
	baseURL string
	domain  string
	modes   []string
}

// mockExtraPresetDomains 是追加连接的 capability domain（acc_media 的第二连接
// 承载音频域，volcengine_openspeech 组合的 registry 域）。
var mockExtraPresetDomains = map[string]string{
	contracts.PresetVolcengineOpenSpeech: contracts.DomainAudio,
}

// mockConnectorIdentity 解析账户的 vendor_code / connection_driver_code：
// 显式 driver 优先；未声明连接的账户默认 gpt × gpt_openai_v1（registry 允许组合）。
// generic_http 已随通用连接器退役，不再生成 vendor SQL NULL 账户。
func mockConnectorIdentity(seed *mockAccountSeed) (string, string) {
	if seed.driver != "" {
		return seed.vendor, seed.driver
	}
	if seed.vendor != "" {
		return seed.vendor, seed.vendor
	}
	return contracts.VendorGPT, contracts.DriverGPT
}

// connectorPlansFor 解析一条账户样本的连接计划：主连接 + 追加连接。组合不在
// registry 允许清单或 mode 交集为空时直接报错——造数不允许写出 registry 外
// 的组合（三层约束中的 registry 层在写入前失败，而不是撞库时 FK/CHECK 报错）。
func connectorPlansFor(seed *mockAccountSeed) ([]accountConnectorPlan, error) {
	preset := seed.preset
	if preset == "" {
		preset = contracts.PresetGPTOpenAIV1
	}
	domain := seed.domain
	if domain == "" {
		domain = contracts.DomainChat
	}
	_, driver := mockConnectorIdentity(seed)
	baseURL := seed.baseURL
	if baseURL == "" {
		baseURL = mockAccountBaseURL
	}
	oauthType := ""
	presets := append([]string{preset}, seed.extraPresets...)
	plans := make([]accountConnectorPlan, 0, len(presets))
	for index, item := range presets {
		planDomain := domain
		if index > 0 {
			extraDomain, ok := mockExtraPresetDomains[item]
			if !ok {
				return nil, fmt.Errorf("mockdata business 账户 %s 的追加 preset %s 没有登记 capability domain", seed.id, item)
			}
			planDomain = extraDomain
		}
		if !contracts.IsAllowedConnectorCombo(driver, seed.typ, oauthType, item, planDomain) {
			return nil, fmt.Errorf("mockdata business 账户 %s 的连接组合不在 registry 允许清单: driver=%s type=%s preset=%s domain=%s",
				seed.id, driver, seed.typ, item, planDomain)
		}
		modes := contracts.AllowedModes(planDomain, item, seed.typ, oauthType)
		if len(modes) == 0 {
			return nil, fmt.Errorf("mockdata business 账户 %s 的连接组合 mode 交集为空: preset=%s domain=%s", seed.id, item, planDomain)
		}
		// 五域退役（AI账户上游接口能力设计 §3.2，revision 30 清洗终态）：五域
		// 连接 plan 不带 modes——五域账户不声明接口能力、连接行不写
		// account_endpoint_modes，mock 造数后 upgrade 无可清洗行；空交集检查
		// 保留在前，组合注册错误仍要暴露。
		if planDomain != contracts.DomainChat {
			modes = nil
		}
		record, ok := connectorPresetSurface(item)
		if !ok {
			return nil, fmt.Errorf("mockdata business 账户 %s 引用了未知 preset %s", seed.id, item)
		}
		plans = append(plans, accountConnectorPlan{
			id:      fmt.Sprintf("%sconn_%s_%d", CleanupIDPrefix, seed.slug, index),
			preset:  item,
			surface: record,
			baseURL: baseURL,
			domain:  planDomain,
			modes:   modes,
		})
	}
	return plans, nil
}

// connectorPresetSurface 返回 preset 注册的协议面（纯媒体 preset 为空串）。
func connectorPresetSurface(preset string) (string, bool) {
	for _, combo := range contracts.AllowedConnectorCombos() {
		if combo.Preset == preset {
			return combo.Surface, true
		}
	}
	return "", false
}

// protocolForSurface 把协议面映射到 (protocol_code, protocol_version) 二元组
// （protocols seed 词表退役后仅用于 account_test_tasks 快照列种子；accounts
// 协议身份已随 revision 38 改由连接行 registry surface 派生）。
func protocolForSurface(surface string) (string, string) {
	switch surface {
	case contracts.SurfaceAnthropicV1:
		return "anthropic", "v1"
	case contracts.SurfaceGeminiV1Beta:
		return "gemini", "v1beta"
	default:
		return "openai", "v1"
	}
}

// preferredHealthMode 从连接 mode 交集中挑健康检查形态：chat 域优先流式
// responses，媒体域按各自创建形态。
func preferredHealthMode(domain string, modes []string) string {
	preferences := map[string][]string{
		contracts.DomainChat:  {contracts.ModeResponsesSSE, contracts.ModeChatJSON},
		contracts.DomainImage: {contracts.ModeImagesJSON},
		contracts.DomainVideo: {contracts.ModeVideoCreate},
		contracts.DomainAudio: {contracts.ModeAudioSpeech, contracts.ModeAudioTranscriptionJSON},
	}
	for _, want := range preferences[domain] {
		for _, mode := range modes {
			if mode == want {
				return mode
			}
		}
	}
	return modes[0]
}

// preferredHealthModeForPlan 解析连接 plan 的健康检查形态：chat plan 从 mode
// 交集选型（既有语义）；五域 plan 不带 modes（声明面退役），按域常量回落
// ——与网关创建链 DefaultHealthCheckEndpointModeForDomain、前端
// defaultHealthCheckEndpointModeForCapabilityDomain 同值（五域健康检查形态
// 是连接测试记录值）。
func preferredHealthModeForPlan(plan accountConnectorPlan) string {
	if len(plan.modes) > 0 {
		return preferredHealthMode(plan.domain, plan.modes)
	}
	switch plan.domain {
	case contracts.DomainImage:
		return contracts.ModeImagesJSON
	case contracts.DomainVideo:
		return contracts.ModeVideoCreate
	case contracts.DomainAudio:
		return contracts.ModeAudioSpeech
	case contracts.DomainEmbedding:
		return contracts.ModeEmbeddingsJSON
	case contracts.DomainRerank:
		return contracts.ModeRerankJSON
	}
	return ""
}

// seedAccounts 写入 AI 账户及其连接面（account_connections /
// account_endpoint_modes）、分组绑定、支持模型、入口映射与标签。
//
// 写入顺序沿 schema 创建事务契约（设计 §10）：先插 accounts（health 引用暂
// NULL——复合外键任一列为 NULL 时跳过检查），再写连接、支持项与 mode 关系，
// 最后 UPDATE 补齐 health_check_connection_id / health_check_endpoint_mode /
// health_check_supported_model_id。
func (w *businessWriter) seedAccounts(tx *sql.Tx, guard businessGuard, users []mockUserSeed, groups map[string]string, proxies map[string]string) ([]mockAccountSeed, error) {
	seeds := []mockAccountSeed{
		{id: CleanupIDPrefix + "acc_primary", name: CleanupNamePrefix + "主力 API Key 账户", owner: guard.adminID,
			group: groups["main"], slug: "primary", typ: contracts.AccountTypeAPIKey, status: mockAccountStatusActive,
			priority: 0, concurrency: 80, super: true, proxy: proxies["http"], schedule: "active",
			modelSlots: []int{0, 1, 2}, tags: []string{"主力", "超级优先"},
			notes: "Mockdata 主力账号，超级优先"},
		{id: CleanupIDPrefix + "acc_proxied", name: CleanupNamePrefix + "带代理 API Key 账户", owner: guard.adminID,
			group: groups["main"], slug: "proxied", typ: contracts.AccountTypeAPIKey, status: mockAccountStatusActive,
			priority: 10, concurrency: 45, proxyPool: proxies["pool_main"], proxyPoolKey: "pool_main",
			modelSlots: []int{1, 2}, tags: []string{"代理", "代理池"},
			notes: "Mockdata 代理池账号，池成员租约随账户写入，用于账户授权与池解析展示"},
		{id: CleanupIDPrefix + "acc_normal", name: CleanupNamePrefix + "普通 API Key 账户", owner: guard.adminID,
			group: groups["main"], slug: "normal", typ: contracts.AccountTypeAPIKey, status: mockAccountStatusActive,
			priority: 30, concurrency: 35, schedule: "inactive",
			modelSlots: []int{2, 3}, notes: "Mockdata 普通账号"},
		{id: CleanupIDPrefix + "acc_standard", name: CleanupNamePrefix + "OpenAI 标准兼容账户", owner: guard.adminID,
			group: groups["main"], slug: "standard-client", typ: contracts.AccountTypeAPIKey, status: mockAccountStatusActive,
			priority: 35, concurrency: 30, modelSlots: []int{0, 1, 2},
			tags: []string{"标准兼容", "模型映射"},
			mappings: []mockMappingSeed{
				{sourceModel: mockModelMappingSourceModel, sourceFamily: mockEntrySourceFamily,
					targetFam: mockEntryTargetFamily, enabled: true},
				{sourceModel: "", sourceFamily: mockEntrySourceFamily,
					targetFam: mockEntryTargetFamily, enabled: false},
			},
			notes: "Mockdata OpenAI 标准兼容账号，用于客户端兼容、入口映射和标签展示"},
		{id: CleanupIDPrefix + "acc_multikey", name: CleanupNamePrefix + "多 API Key 轮换账户", owner: guard.adminID,
			group: groups["main"], slug: "multi-key-pool", typ: contracts.AccountTypeAPIKey, status: mockAccountStatusActive,
			priority: 18, concurrency: 70, rpm: 30, balance: true,
			modelSlots: []int{1, 2}, tags: []string{"多Key", "故障隔离", "余额自动关闭"},
			keyPool: 4, keyStrategy: "weighted_round_robin",
			notes: "Mockdata 账户内多 API Key；创建请求携带余额开启状态，最终应自动关闭并保留配置"},
		{id: CleanupIDPrefix + "acc_image", name: CleanupNamePrefix + "图像生成账户", owner: guard.adminID,
			group: groups["experiment"], slug: "image", typ: contracts.AccountTypeAPIKey, status: mockAccountStatusActive,
			priority: 50, concurrency: 18, domain: contracts.DomainImage, modelSlots: []int{2},
			extraModels: []string{mockCustomModelImage}, tags: []string{"图像生成"},
			notes: "Mockdata 图像生成账号，用于 Images API、图片 token 和系统账户图像权限展示"},
		{id: CleanupIDPrefix + "acc_media", name: CleanupNamePrefix + "媒体生成账户", owner: guard.adminID,
			group: groups["experiment"], slug: "media", typ: contracts.AccountTypeAPIKey, status: mockAccountStatusActive,
			priority: 55, concurrency: 16,
			vendor: contracts.VendorVolcengine, preset: contracts.PresetVolcengineArk,
			domain: contracts.DomainVideo, baseURL: "https://ark.cn-beijing.volces.com/api/v3",
			extraPresets: []string{contracts.PresetVolcengineOpenSpeech},
			modelSlots:   []int{2},
			extraModels:  []string{mockCustomModelAudio}, mediaModels: true, tags: []string{"音频", "视频任务"},
			notes: "Mockdata 媒体生成账号（volcengine_ark 主连接 + volcengine_openspeech 音频连接），引用目录 audio/video 分类模型（媒体契约 §3.4），media_jobs 任务行的账户亲和载体"},
		{id: CleanupIDPrefix + "acc_burst_fast", name: CleanupNamePrefix + "高并发快响账户", owner: guard.adminID,
			group: groups["high"], slug: "burst-fast", typ: contracts.AccountTypeAPIKey, status: mockAccountStatusActive,
			priority: 2, concurrency: 180, rpm: 60, super: true,
			modelSlots: []int{0, 1, 2}, tags: []string{"高并发"},
			notes: "Mockdata 高并发分组快响账号，用于高并发调度策略展示"},
		{id: CleanupIDPrefix + "acc_burst_image", name: CleanupNamePrefix + "高并发图像账户", owner: guard.adminID,
			group: groups["high"], slug: "burst-image", typ: contracts.AccountTypeAPIKey, status: mockAccountStatusActive,
			priority: 12, concurrency: 120, modelSlots: []int{1, 2},
			extraModels: []string{mockCustomModelImage},
			notes:       "Mockdata 高并发分组图像 / 长请求账号，用于图像 lane 并发展示"},
		{id: CleanupIDPrefix + "acc_burst_fallback", name: CleanupNamePrefix + "高并发备用账户", owner: guard.adminID,
			group: groups["high"], slug: "burst-fallback", typ: contracts.AccountTypeAPIKey, status: mockAccountStatusActive,
			priority: 70, concurrency: 90, fallback: true, modelSlots: []int{1, 2},
			notes: "Mockdata 高并发分组备用账号，用于软并发触发后的 fallback 展示"},
		{id: CleanupIDPrefix + "acc_fallback", name: CleanupNamePrefix + "降级备用账户", owner: guard.adminID,
			group: groups["backup"], slug: "fallback", typ: contracts.AccountTypeAPIKey, status: mockAccountStatusActive,
			priority: 80, concurrency: 25, fallback: true, modelSlots: []int{1, 3},
			notes: "Mockdata 备用账号"},
		{id: CleanupIDPrefix + "acc_oauth", name: CleanupNamePrefix + "OAuth 主力账户", owner: guard.adminID,
			group: groups["oauth"], slug: "oauth-main", typ: contracts.AccountTypeOAuth, status: mockAccountStatusActive,
			priority: 5, concurrency: 50, rpm: 30, proxy: proxies["socks"],
			modelSlots: []int{0, 1}, oauth: true, tags: []string{"OAuth"},
			notes: "Mockdata OAuth 主力账号，带 Codex 额度快照"},
		{id: CleanupIDPrefix + "acc_oauth_backup", name: CleanupNamePrefix + "OAuth 备用账户", owner: guard.adminID,
			group: groups["oauth"], slug: "oauth-backup", typ: contracts.AccountTypeOAuth, status: mockAccountStatusActive,
			priority: 60, concurrency: 20, fallback: true,
			modelSlots: []int{1, 2}, oauth: true, notes: "Mockdata OAuth 备用账号"},
		{id: CleanupIDPrefix + "acc_pending", name: CleanupNamePrefix + "待检查账户", owner: guard.adminID,
			group: groups["experiment"], slug: "pending-test", typ: contracts.AccountTypeAPIKey, status: mockAccountStatusPending,
			priority: 90, concurrency: 10, modelSlots: []int{2},
			tags:  []string{"待检查"},
			notes: "Mockdata 待检查账号，用于待检查状态、人工诊断入口和不可调度展示"},
		{id: CleanupIDPrefix + "acc_disabled", name: CleanupNamePrefix + "手动停用账户", owner: guard.adminID,
			group: groups["experiment"], slug: "disabled", typ: contracts.AccountTypeAPIKey, status: mockAccountStatusDisabled,
			priority: 95, concurrency: 8, modelSlots: []int{2},
			tags: []string{"停用"}, notes: "Mockdata 手动停用账号，用于停用状态和恢复入口展示"},
		{id: CleanupIDPrefix + "acc_unschedulable", name: CleanupNamePrefix + "停调账户", owner: guard.adminID,
			group: groups["experiment"], slug: "unschedulable", typ: contracts.AccountTypeAPIKey, status: mockAccountStatusDisabled,
			priority: 98, concurrency: 8, unschedulable: true, modelSlots: []int{2},
			tags:  []string{"停调"},
			notes: "Mockdata 停调（disabled + schedulable=0）账号：T91-3 起调度开关由账户状态派生（active 必 schedulable=1），停调样本以 disabled 状态表达，满足 rev13 归一核验"},
		{id: CleanupIDPrefix + "acc_scheduled", name: CleanupNamePrefix + "时间计划停调账户", owner: guard.adminID,
			group: groups["experiment"], slug: "scheduled-inactive", typ: contracts.AccountTypeAPIKey, status: mockAccountStatusActive,
			priority: 100, concurrency: 8, schedule: "inactive",
			modelSlots: []int{2}, tags: []string{"时间计划"},
			notes: "Mockdata 当前不在允许时段内的账号，用于账户时间计划和调度过滤展示"},
		{id: CleanupIDPrefix + "acc_rate_limited", name: CleanupNamePrefix + "限流中账户", owner: guard.adminID,
			group: groups["backup"], slug: "rate-limited", typ: contracts.AccountTypeAPIKey, status: mockAccountStatusRateLimit,
			priority: 120, concurrency: 15, cooldownIn: 2 * time.Hour,
			modelSlots: []int{2}, errorCode: "rate_limit_exceeded", errorMsg: "Mockdata 模拟上游日额度耗尽",
			tags: []string{"限流"}, notes: "Mockdata 限流状态账号"},
		{id: CleanupIDPrefix + "acc_temporary", name: CleanupNamePrefix + "临时不可调用账户", owner: guard.adminID,
			group: groups["experiment"], slug: "temporary", typ: contracts.AccountTypeAPIKey, status: mockAccountStatusTemporary,
			priority: 130, concurrency: 15, cooldownIn: 30 * time.Minute,
			modelSlots: []int{1, 3}, errorCode: "service_unavailable", errorMsg: "Mockdata 模拟上游 503 维护",
			notes: "Mockdata 临时不可调用状态账号"},
		{id: CleanupIDPrefix + "acc_error", name: CleanupNamePrefix + "异常账户", owner: guard.adminID,
			group: groups["experiment"], slug: "error", typ: contracts.AccountTypeAPIKey, status: mockAccountStatusError,
			priority: 160, concurrency: 10, modelSlots: []int{0},
			errorCode: "invalid_api_key", errorMsg: "Mockdata 模拟 401 认证失败",
			notes: "Mockdata 异常状态账号"},
		{id: CleanupIDPrefix + "acc_expired", name: CleanupNamePrefix + "已到期账户", owner: guard.adminID,
			group: groups["experiment"], slug: "expired", typ: contracts.AccountTypeAPIKey, status: mockAccountStatusExpired,
			priority: 5, concurrency: 5, expiresIn: -24 * time.Hour,
			modelSlots: []int{3}, notes: "Mockdata 已到期停用账号"},
		{id: CleanupIDPrefix + "acc_manager_primary", name: CleanupNamePrefix + "管理员 API Key 账户",
			owner: CleanupIDPrefix + "user_admin", group: groups["manager_main"], slug: "manager-primary",
			typ: contracts.AccountTypeAPIKey, status: mockAccountStatusActive, priority: 8, concurrency: 48,
			modelSlots: []int{1, 2, 3}, tags: []string{"管理自有"},
			notes: "Mockdata 普通管理员自有账号，用于管理员模式资源归属验收"},
		{id: CleanupIDPrefix + "acc_manager_burst", name: CleanupNamePrefix + "管理员高并发账户",
			owner: CleanupIDPrefix + "user_admin", group: groups["manager_high"], slug: "manager-burst",
			typ: contracts.AccountTypeAPIKey, status: mockAccountStatusActive, priority: 4, concurrency: 120, rpm: 60, super: true,
			schedule: "active", modelSlots: []int{0, 1, 2},
			tags:  []string{"管理员高并发"},
			notes: "Mockdata 普通管理员高并发账号，用于管理员角色高并发分组验收"},
		{id: CleanupIDPrefix + "acc_dev_shared", name: CleanupNamePrefix + "研发共享给超级管理员账户",
			owner: CleanupIDPrefix + "user_dev", group: groups["dev_granted"], slug: "dev-admin-grant",
			typ: contracts.AccountTypeAPIKey, status: mockAccountStatusActive, priority: 20, concurrency: 24,
			modelSlots: []int{2, 3},
			tags:       []string{"授权共享"},
			notes:      "Mockdata 研发用户自有账号，用于授权分组给超级管理员"},
		{id: CleanupIDPrefix + "acc_ops_shared", name: CleanupNamePrefix + "运维共享给超级管理员账户",
			owner: CleanupIDPrefix + "user_ops", group: groups["ops_granted"], slug: "ops-admin-grant",
			typ: contracts.AccountTypeAPIKey, status: mockAccountStatusActive, priority: 15, concurrency: 40,
			modelSlots: []int{1, 2},
			tags:       []string{"授权共享"},
			notes:      "Mockdata 运维用户自有账号，用于暂停授权分组展示"},
		{id: CleanupIDPrefix + "acc_ops_invite", name: CleanupNamePrefix + "运维邀请共享账户",
			owner: CleanupIDPrefix + "user_ops", group: groups["default_ops"], slug: "ops-invite",
			typ: contracts.AccountTypeAPIKey, status: mockAccountStatusActive, priority: 16, concurrency: 30,
			modelSlots: []int{1, 2},
			tags:       []string{"授权共享"},
			notes:      "Mockdata 运维用户自有账号，用于待领取直发授权样本（领取校验资源属主）"},
		{id: CleanupIDPrefix + "acc_tester_shared", name: CleanupNamePrefix + "测试共享给超级管理员账户",
			owner: CleanupIDPrefix + "user_tester", group: groups["tester_granted"], slug: "tester-admin-grant",
			typ: contracts.AccountTypeAPIKey, status: mockAccountStatusActive, priority: 40, concurrency: 12,
			modelSlots: []int{3},
			notes:      "Mockdata 测试用户自有账号，用于过期授权分组展示"},
	}

	now := w.stamp()
	for index := range seeds {
		seed := &seeds[index]
		plans, err := connectorPlansFor(seed)
		if err != nil {
			return nil, err
		}
		credentials, fingerprint, mask, err := w.accountCredentials(seed, accountModesDeclaration(plans), plans[0].baseURL)
		if err != nil {
			return nil, err
		}
		scheduleJSON, nextCheck, err := w.accountSchedule(seed)
		if err != nil {
			return nil, err
		}
		// revision 38（设计 §9.11）：accounts.protocol_code / protocol_version
		// 列已退役，协议身份由连接行 registry surface 派生，种子不再写。
		vendorCode, _ := mockConnectorIdentity(seed)
		columns := map[string]any{
			"id": seed.id, "config_revision": 1, "dispatch_revision": 1,
			"circuit_projection_revision": 0,
			"system_account_id":           seed.owner, "vendor_code": nullString(vendorCode),
			"connection_driver_code": connectorDriverFor(seed), "oauth_type": nil,
			"name": seed.name, "account_type": seed.typ,
			"status": seed.status, "credentials_encrypted": credentials,
			"credential_fingerprint": fingerprint, "credential_mask": mask,
			"oauth_refresh_token_present": 0, "proxy_profile_id": nullString(seed.proxy),
			"proxy_pool_id":     nullString(seed.proxyPool),
			"concurrency_limit": seed.concurrency, "rpm_limit": seed.rpm,
			"priority":               seed.priority,
			"super_priority_enabled": boolInt(seed.super), "fallback_enabled": boolInt(seed.fallback),
			"schedulable":                boolInt(!seed.unschedulable),
			"capability_domain":          plans[0].domain,
			"availability_schedule_json": scheduleJSON, "availability_schedule_next_check_at": nextCheck,
			"notes": seed.notes, "account_expires_at": nullTime(w, seed.expiresIn),
			"last_used_at": w.at(-90 * time.Minute), "cooldown_until": nullTime(w, seed.cooldownIn),
			"last_error_code": nullString(seed.errorCode), "last_error_message": nullString(seed.errorMsg),
			"last_error_trace_id":                            traceFor(seed.errorCode),
			"cooldown_retest_failure_count":                  0,
			"background_probe_enabled":                       1,
			"temporary_unavailable_continuous_probe_enabled": 1,
			"health_check_connection_id":                     nil, "health_check_supported_model_id": nil, "health_check_endpoint_mode": nil,
			"last_health_check_at": w.at(-1 * time.Hour), "next_health_check_at": w.at(1 * time.Hour),
			"last_health_success_at": w.at(-1 * time.Hour), "health_check_failure_count": 0,
			"last_health_check_status_code": 200, "stream_failure_count": 0,
			"balance_query_enabled":         boolInt(seed.balance),
			"balance_query_config_json":     balanceConfig(seed.balance),
			"balance_query_next_refresh_at": nullTime(w, refreshAfter(seed.balance)),
			"deleted_at":                    nil, "deleted_by": nil, "created_at": now, "updated_at": now,
		}
		if seed.typ == contracts.AccountTypeOAuth {
			columns["oauth_access_token_expires_at"] = w.at(6 * time.Hour)
			columns["oauth_refresh_token_present"] = 1
		}
		if seed.status == mockAccountStatusError || seed.status == mockAccountStatusRateLimit ||
			seed.status == mockAccountStatusTemporary {
			columns["last_health_check_status_code"] = 503
			columns["health_check_failure_count"] = 3
			columns["last_health_check_error_code"] = seed.errorCode
			columns["last_health_check_error_message"] = seed.errorMsg
			columns["last_health_check_trace_id"] = traceFor(seed.errorCode)
			columns["last_health_check_at"] = w.at(-12 * time.Minute)
			columns["next_health_check_at"] = w.at(18 * time.Minute)
			columns["stream_failure_count"] = 3
			columns["stream_failure_window_started_at"] = w.at(-20 * time.Minute)
		}
		if err := w.put(tx, "accounts", columns); err != nil {
			return nil, err
		}
		// 池绑定账户的固化租约（账户级粘性）：解析器只在已有租约上做健
		// 康门与故障修复，缺租约的池账户在请求期会判池不可用，样本必须
		// 同时写入首个成员的 initial 租约。
		if seed.proxyPool != "" {
			memberID := proxies[seed.proxyPoolKey+"_member"]
			if memberID == "" {
				return nil, fmt.Errorf("账户 %s 绑定的代理池 %s 缺少成员", seed.id, seed.proxyPool)
			}
			if err := w.put(tx, "account_proxy_leases", map[string]any{
				"account_id": seed.id, "pool_id": seed.proxyPool, "proxy_profile_id": memberID,
				"assignment_reason": "initial", "assigned_at": now, "updated_at": now,
			}); err != nil {
				return nil, err
			}
		}
		// 连接行 + endpoint mode 行（域 lane ∩ preset 词表的非空子集）。
		for planIndex, plan := range plans {
			if err := w.put(tx, "account_connections", map[string]any{
				"id": plan.id, "account_id": seed.id,
				"connection_preset_code": plan.preset, "protocol_surface_code": nullString(plan.surface),
				"base_url": plan.baseURL, "enabled": 1,
				"created_at": now, "updated_at": now,
			}); err != nil {
				return nil, err
			}
			for _, mode := range plan.modes {
				if err := w.put(tx, "account_endpoint_modes", map[string]any{
					"connection_id": plan.id, "endpoint_mode": mode,
				}); err != nil {
					return nil, err
				}
			}
			if planIndex == 0 {
				seed.primaryConnectionID = plan.id
				seed.healthConnectionID = plan.id
				seed.healthMode = preferredHealthModeForPlan(plan)
			}
		}
		if err := w.put(tx, "group_accounts", map[string]any{
			"system_account_id": seed.owner, "group_id": seed.group, "account_id": seed.id,
			"account_authorization_id":     nil,
			"local_priority":               seed.priority,
			"local_super_priority_enabled": boolInt(seed.super && seed.group == groups["high"]),
			"local_fallback_enabled":       boolInt(seed.fallback && seed.group == groups["high"]),
			"enabled":                      boolInt(seed.status != mockAccountStatusDisabled),
			"created_at":                   now, "updated_at": now,
		}); err != nil {
			return nil, err
		}
		models := w.accountModels(seed, guard)
		if len(models) == 0 {
			// v27 要求未软删资源账户的检查模型非 NULL，且检查模型必须引用本账户
			// 的支持项：没有任何支持模型的账户补一条目录文本模型，避免提交时被
			// 延迟约束触发器拒绝。
			models = append(models, guard.catalog.primaryTextModel())
		}
		supportIDs := make([]string, len(models))
		for index, model := range models {
			supportIDs[index] = mockSupportModelID(seed.slug, index)
			columns := map[string]any{
				"account_id": seed.id, "id": supportIDs[index],
				"upstream_model": model.name, "match_mode": "exact",
				"created_at": now, "updated_at": now,
			}
			if model.id != "" {
				columns["catalog_model_id"] = model.id
			}
			if err := w.put(tx, "account_supported_models", columns); err != nil {
				return nil, err
			}
		}
		seed.healthSupportModelID = healthSupportModelID(models, supportIDs)
		for mappingIndex, mapping := range seed.mappings {
			source := mapping.sourceModel
			if source == "" {
				// shadow 契约（revision 37 Satisfied）：入口映射 source 不得与
				// 本账户支持项重叠——回落模型撞车时取目录中第一个不在支持项
				// 集合里的模型（目录恒有多个文本模型，必然存在）。
				supported := make(map[string]bool, len(models))
				for _, model := range models {
					supported[model.name] = true
				}
				for index := 0; index < 64; index++ {
					candidate := guard.catalog.modelAt(index)
					if !supported[candidate.name] {
						source = candidate.name
						break
					}
				}
			}
			// target 复合外键 (account_id, target_supported_model_id) 锁定本账户
			// 支持项集合：目标取已写入支持项 id，不是 models 行 id。
			targetIndex := 0
			if len(models) > 1 {
				targetIndex = 1
			}
			if err := w.put(tx, "account_entry_mappings", map[string]any{
				"id":           fmt.Sprintf("%sentry_%s_%d", CleanupIDPrefix, seed.slug, mappingIndex),
				"account_id":   seed.id,
				"source_model": source, "source_endpoint_family": mapping.sourceFamily,
				"target_connection_id": seed.primaryConnectionID, "target_supported_model_id": supportIDs[targetIndex],
				"target_endpoint_family": mapping.targetFam,
				"enabled":                boolInt(mapping.enabled), "created_at": now, "updated_at": now,
			}); err != nil {
				return nil, err
			}
		}
		for _, tag := range seed.tags {
			tagID := CleanupIDPrefix + "tag_" + tag
			if err := w.put(tx, "account_tags", map[string]any{
				"id": tagID, "system_account_id": seed.owner, "name": CleanupNamePrefix + tag,
				"created_at": now, "updated_at": now,
			}); err != nil {
				return nil, err
			}
			if err := w.put(tx, "account_tag_bindings", map[string]any{
				"account_id": seed.id, "tag_id": tagID, "system_account_id": seed.owner,
				"created_at": now,
			}); err != nil {
				return nil, err
			}
		}
		// 创建事务最后一步（设计 §10）：同一条 UPDATE 补齐 health 引用——
		// 此时 (id, health_check_connection_id) 的复合外键与检查模型支持的复合
		// 外键目标行都已存在。
		if err := w.exec(tx,
			"UPDATE "+bt("accounts")+" SET health_check_connection_id = $1, health_check_endpoint_mode = $2, health_check_supported_model_id = $3 WHERE id = $4",
			seed.healthConnectionID, seed.healthMode, seed.healthSupportModelID, seed.id); err != nil {
			return nil, err
		}
	}
	return seeds, nil
}

// connectorDriverFor 解析账户的 connection_driver_code（与 connectorPlansFor
// 同一身份推导，见 mockConnectorIdentity）。
func connectorDriverFor(seed *mockAccountSeed) string {
	_, driver := mockConnectorIdentity(seed)
	return driver
}

// mockSupportModelID 返回造数支持项的确定性主键（主键是 (account_id, id)，
// 只需账户内唯一）。v27 支持项 id 是映射目标与检查模型的外键口径，与 models
// 行 id 解耦。
func mockSupportModelID(slug string, index int) string {
	return fmt.Sprintf("%sasm_%s_%d", CleanupIDPrefix, slug, index)
}

// healthSupportModelID 从账户支持项里挑第一个文本模型作为体检模型；没有文本
// 模型（媒体账户）时用首个支持项。检查模型必须引用本账户的 exact 支持项，
// v27 复合外键不允许引用目录外或他账户的名字，因此不回落目录文本模型。
func healthSupportModelID(models []businessModel, supportIDs []string) string {
	for index, model := range models {
		if model.hasMode(contracts.ModeChatJSON, contracts.ModeChatSSE,
			contracts.ModeResponsesJSON, contracts.ModeResponsesSSE) {
			return supportIDs[index]
		}
	}
	return supportIDs[0]
}

// accountModels 解析一条账户的支持模型：目录文本模型按槽位取，附加模型直接
// 拼接；mediaModels 账户追加目录 audio / video 分类模型（媒体契约 §3.4）。
// 返回值是 models 表行投影：id 进支持项 catalog_model_id（可空目录引用），
// name 进支持项 upstream_model 并供 media_jobs 等文本列引用。造数自建模型的
// id 是 seedMockModels 的确定性主键；没有 models 行可指向的名字（如 video
// 目录缺行时的 sora-2 回落）只留在 media_jobs 文本列，不进支持模型集合。
func (w *businessWriter) accountModels(seed *mockAccountSeed, guard businessGuard) []businessModel {
	var models []businessModel
	seen := map[string]bool{}
	appendModel := func(model businessModel) {
		if model.name == "" {
			return
		}
		if model.id == "" {
			model.id = mockModelID(model.name)
		}
		// 支持项唯一键是 (account_id, upstream_model)：按上游名去重，避免跨厂商
		// 同名目录行在同一账户里撞唯一约束。
		if model.id == "" || seen[model.name] {
			return
		}
		seen[model.name] = true
		models = append(models, model)
	}
	for _, slot := range seed.modelSlots {
		appendModel(guard.catalog.modelAt(slot))
	}
	for _, name := range seed.extraModels {
		appendModel(businessModel{name: name})
	}
	if seed.mediaModels {
		for _, model := range []businessModel{guard.catalog.audioModelAt(0), guard.catalog.videoModelAt(0)} {
			if model.name != "" {
				appendModel(model)
			}
		}
	}
	return models
}

// mockModelID 返回造数自建模型行（seedMockModels）的确定性主键；非造数模型
// 返回空串。
func mockModelID(name string) string {
	switch name {
	case mockCustomModelLongContext:
		return CleanupIDPrefix + "model_global_long_context"
	case mockCustomModelImage:
		return CleanupIDPrefix + "model_global_image"
	case mockCustomModelAudio:
		return CleanupIDPrefix + "model_global_audio"
	}
	return ""
}

// accountModesDeclaration 返回 mock 账户凭据的「上游接口能力」声明键值
// （AI账户上游接口能力设计 §3，2026-11-21 五域退役后 chat 域专用）：仅 chat
// 域账户持有 supported_endpoint_modes，值取首个 chat 连接 plan 的形态集
// （⊆ chat 域词表、v2 推导落 chat，不与向量/重排混合）；五域退役域恒 nil，
// 凭据不落键——m2/v2 迁移核验对 chat 行凭据缺键判 modes_missing、对五域行
// 缺键按退役终态放行，mock 造数必须与两侧契约一致。
func accountModesDeclaration(plans []accountConnectorPlan) []string {
	for _, plan := range plans {
		if plan.domain == contracts.DomainChat && len(plan.modes) > 0 {
			return plan.modes
		}
	}
	return nil
}

// accountCredentials 生成账户凭据信封、指纹与掩码。凭据 JSON 含 driver
// credential 键（api_key / OAuth token 形态与 key 池运维配置）与 chat 域
// supported_endpoint_modes 声明键（declaration 非空时；五域退役域不落键）；
// base_url 与 endpoint mode 已随连接面拆到 account_connections 行，不再进凭据。
func (w *businessWriter) accountCredentials(seed *mockAccountSeed, declaration []string, primaryBaseURL string) (string, any, string, error) {
	if seed.typ == contracts.AccountTypeOAuth {
		accessToken := "mockdata-oauth-access-" + seed.slug + "-" + strings.Repeat("a", 32)
		payload := map[string]any{
			"access_token":  accessToken,
			"refresh_token": "mockdata-oauth-refresh-" + seed.slug + "-" + strings.Repeat("r", 32),
			"client_id":     "mockdata-openai-oauth-client",
			"account_id":    "mockdata-openai-user-" + seed.slug,
			"expires_at":    w.at(6 * time.Hour),
		}
		if len(declaration) > 0 {
			payload["supported_endpoint_modes"] = declaration
		}
		sealed, err := w.seal(payload)
		if err != nil {
			return "", nil, "", err
		}
		return sealed, secretHash(accessToken), maskSecret(accessToken), nil
	}
	primary := "sk-mockdata-admin-" + seed.slug + "-" + strings.Repeat("x", 24)
	payload := map[string]any{
		"api_key": primary,
	}
	// 凭据信封携带 base_url（生产双源事实源之一，BUG-0366 同口径）：
	// J2 余额候选（balance=true 样本）直接读信封 base_url，缺失会在
	// jobs 日志恒定刷「缺少 Base URL」告警（W56）。
	if strings.TrimSpace(primaryBaseURL) != "" {
		payload["base_url"] = primaryBaseURL
	}
	if len(declaration) > 0 {
		payload["supported_endpoint_modes"] = declaration
	}
	if seed.keyPool > 1 {
		keys := make([]string, 0, seed.keyPool)
		for keyIndex := 1; keyIndex <= seed.keyPool; keyIndex++ {
			keys = append(keys, fmt.Sprintf("sk-mockdata-admin-%s-%d-%s", seed.slug, keyIndex, strings.Repeat("m", 20)))
		}
		payload["api_key"] = keys[0]
		payload["api_keys"] = keys
		payload["api_key_strategy"] = seed.keyStrategy
		payload["api_key_weights"] = []int{6, 3, 1, 1}
		payload["error_handling_rules"] = []any{
			map[string]any{
				"enabled": true, "name": "Mockdata 429 限流冷却", "priority": 1,
				"status_codes": []any{429}, "action": "rate_limited",
				"reset_strategy": "duration", "duration_hours": 2,
				"description": "Mockdata key 级限流规则",
			},
			map[string]any{
				"enabled": true, "name": "Mockdata 5xx 临时停调", "priority": 2,
				"status_codes": []any{500, 502, 503}, "action": "temp_unschedulable",
				"description": "Mockdata key 级临时停调规则",
			},
		}
		payload["response_inspection_rules"] = []any{
			map[string]any{
				"enabled": true, "name": "Mockdata 输出污染切号", "priority": 10,
				"match":  map[string]any{"outputTextIncludes": []any{"Mockdata 广告污染"}},
				"action": "retry_next_account",
				"notes":  "Mockdata 账户级响应检查规则",
			},
		}
	}
	sealed, err := w.seal(payload)
	if err != nil {
		return "", nil, "", err
	}
	return sealed, secretHash(primary), maskSecret(primary), nil
}

// accountSchedule 生成时间计划 JSON 与下次检查时间；空计划写 NULL。
func (w *businessWriter) accountSchedule(seed *mockAccountSeed) (any, any, error) {
	if seed.schedule == "" {
		return nil, nil, nil
	}
	document, nextCheck := scheduleDocument(seed.schedule, w.dateKey(-30), w.dateKey(-1), w.at(12*time.Hour), w.at(7*24*time.Hour))
	encoded, err := w.putJSON(document)
	if err != nil {
		return nil, nil, err
	}
	return encoded, nextCheck, nil
}

// scheduleDocument 构造时间计划文档（账户与 API Key 共用形态：
// {enabled,timezone,mode,windows[,...]}，inactive 计划带已结束的 dateRange）。
func scheduleDocument(kind, startDay, endDay, activeNext, inactiveNext string) (map[string]any, string) {
	allDays := []int{1, 2, 3, 4, 5, 6, 7}
	document := map[string]any{
		"enabled": true, "timezone": "UTC", "mode": "allow_windows",
		"windows": []map[string]any{
			{"daysOfWeek": allDays, "start": "00:00", "end": "12:00"},
			{"daysOfWeek": allDays, "start": "12:00", "end": "00:00"},
		},
	}
	next := activeNext
	if kind == "inactive" {
		document["windows"] = []map[string]any{{"daysOfWeek": allDays, "start": "09:00", "end": "18:00"}}
		document["dateRange"] = map[string]any{"startDate": startDay, "endDate": endDay}
		next = inactiveNext
	}
	return document, next
}

// balanceConfig 生成余额查询配置（未开启时保留 schema 默认空对象）。
func balanceConfig(enabled bool) string {
	if !enabled {
		return "{}"
	}
	return `{"adapter":"builtin","intervalMinutes":5}`
}

// refreshAfter 把布尔开关映射成余额刷新时间间隔。
func refreshAfter(enabled bool) time.Duration {
	if !enabled {
		return 0
	}
	return 5 * time.Minute
}

// nullTime 把偏移量投影成时间文本列：0 表示 NULL，非 0 表示基准时间加偏移。
func nullTime(w *businessWriter, offset time.Duration) any {
	if offset == 0 {
		return nil
	}
	return w.at(offset)
}

// nullString 把空串投影成 SQL NULL。
func nullString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// traceFor 生成带清理标识的错误 trace（无错误码时返回 NULL）。
func traceFor(errorCode string) any {
	if errorCode == "" {
		return nil
	}
	return CleanupTracePrefix + "trace-" + errorCode
}

// maskSecret 复刻 gateway 的 maskSecret：短值保留头尾各 2 位，长值 6/4 位。
func maskSecret(value string) string {
	runes := []rune(value)
	switch {
	case len(runes) == 0:
		return ""
	case len(runes) == 1:
		return string(runes[:1]) + "***"
	case len(runes) <= 10:
		return string(runes[:2]) + "***" + string(runes[len(runes)-2:])
	default:
		return string(runes[:6]) + "***" + string(runes[len(runes)-4:])
	}
}

// mockKeyPoolKeys 复刻 accountCredentials 里多 Key 池的明文键列表，供运行态
// 指纹与凭据保持一致。
func mockKeyPoolKeys(seed *mockAccountSeed) []string {
	keys := make([]string, 0, seed.keyPool)
	for index := 1; index <= seed.keyPool; index++ {
		keys = append(keys, fmt.Sprintf("sk-mockdata-admin-%s-%d-%s", seed.slug, index, strings.Repeat("m", 20)))
	}
	return keys
}

// seedAccountRuntimeSamples 写入账户运行态样本：Key 级运行态、锁、熔断事件与
// outbox、模型质量策略/计划/隔离、账户测试任务与时间计划事件。
func (w *businessWriter) seedAccountRuntimeSamples(tx *sql.Tx, guard businessGuard, accounts []mockAccountSeed) error {
	byID := map[string]mockAccountSeed{}
	for _, account := range accounts {
		byID[account.id] = account
	}
	primary := byID[CleanupIDPrefix+"acc_primary"]
	multiKey := byID[CleanupIDPrefix+"acc_multikey"]
	errorAccount := byID[CleanupIDPrefix+"acc_error"]
	rateLimited := byID[CleanupIDPrefix+"acc_rate_limited"]
	temporary := byID[CleanupIDPrefix+"acc_temporary"]
	standard := byID[CleanupIDPrefix+"acc_standard"]
	oauthAccount := byID[CleanupIDPrefix+"acc_oauth"]

	now := w.stamp()
	// Key 级运行态：temporary_unavailable / rate_limited / error 三种（覆盖断言
	// 需要 ≥2 种不同 status）。
	keyStates := []struct {
		index     int
		status    string
		failures  int
		successes int
		message   string
		code      string
		probeMin  int
	}{
		{index: 1, status: mockAccountStatusTemporary, failures: 2, successes: 8,
			message: "Mockdata 模拟 key 级 503 冷却", code: "service_unavailable", probeMin: 5},
		{index: 2, status: mockAccountStatusRateLimit, failures: 5, successes: 21,
			message: "Mockdata 模拟 key 级限流", code: "rate_limit_exceeded", probeMin: 45},
		{index: 3, status: mockAccountStatusError, failures: 7, successes: 3,
			message: "Mockdata 模拟 key 级认证异常", code: "invalid_api_key", probeMin: 15},
	}
	keys := mockKeyPoolKeys(&multiKey)
	for _, state := range keyStates {
		if state.index >= len(keys) {
			continue
		}
		nextProbe := w.at(time.Duration(state.probeMin) * time.Minute)
		if err := w.put(tx, "account_api_key_runtime_states", map[string]any{
			"id":                fmt.Sprintf("%saccount_api_key_runtime_%d", CleanupIDPrefix, state.index),
			"system_account_id": multiKey.owner, "account_id": multiKey.id,
			"key_fingerprint": secretHash(keys[state.index]), "key_index": state.index,
			"credential_revision": "mockdata",
			"status":              state.status, "failure_count": state.failures,
			"consecutive_failures": state.failures, "success_count": state.successes,
			"cooldown_until": nextProbe, "next_probe_at": nextProbe,
			"probe_backoff_seconds": state.probeMin * 60,
			"recovery_started_at":   now,
			"last_attempt_at":       now, "last_success_at": w.at(-2 * time.Minute),
			"last_failure_at": now, "last_error_code": state.code,
			"last_error_message": state.message, "last_trace_id": traceFor(state.code),
			"last_probe_at": w.at(-1 * time.Minute), "created_at": now, "updated_at": now,
		}); err != nil {
			return err
		}
	}

	// 账户锁状态：一条正常未锁、一条锁住等待，覆盖两个 CHECK 分支。
	if err := w.put(tx, "account_lock_states", map[string]any{
		"account_id": primary.id, "enabled": 0, "lock_state": "UNLOCKED",
		"lock_death_timeout_seconds": 300, "lock_retry_interval_seconds": 5,
		"generation": 0, "updated_at": now,
	}); err != nil {
		return err
	}
	if err := w.put(tx, "account_lock_states", map[string]any{
		"account_id": errorAccount.id, "enabled": 1, "lock_state": "LOCKED_IDLE",
		"lock_death_timeout_seconds": 300, "lock_retry_interval_seconds": 5,
		"incident_id":         CleanupTracePrefix + "lock-incident-error",
		"generation":          1,
		"incident_started_at": w.at(-2 * time.Hour), "deadline_at": w.at(3 * time.Hour),
		"original_status":  mockAccountStatusError,
		"provenance":       "mockdata",
		"next_retry_at_ms": w.now.Add(5 * time.Minute).UnixMilli(),
		"lease_id":         CleanupIDPrefix + "lock_lease_error",
		"lease_until_ms":   w.now.Add(10 * time.Minute).UnixMilli(),
		"updated_at":       now,
	}); err != nil {
		return err
	}

	// 熔断事件：账户级 OPEN、Key 级 HALF_OPEN、账户级 CLOSED（含保留窗口）。
	// circuit_scope_key 契约：运行时（gatewaycircuit.ScopeKey）按作用域字段
	// 经共享包 circuitstate.EncodedScopeKey 派生格式重建并与落库值逐字节断言，
	// 手写普通 ID 会让孤儿 incident 结清扫描每轮跳过并循环 WARN。
	temporaryRuntimeKey := CleanupIDPrefix + "runtime_" + temporary.id
	multiKeyRuntimeKey := CleanupIDPrefix + "runtime_" + multiKey.id
	rateLimitedRuntimeKey := CleanupIDPrefix + "runtime_" + rateLimited.id
	openUntil := w.now.Add(10 * time.Minute).UnixMilli()
	if err := w.put(tx, "account_circuit_incidents", map[string]any{
		"circuit_scope_key":                       circuitstate.EncodedScopeKey("account", temporaryRuntimeKey),
		"account_id":                              temporary.id,
		"account_runtime_key":                     CleanupIDPrefix + "runtime_" + temporary.id,
		"scope_kind":                              "account",
		"incident_id":                             CleanupIDPrefix + "incident_open",
		"caused_by_terminal_outcome_id":           CleanupIDPrefix + "outcome_open",
		"state":                                   "OPEN",
		"failure_scope":                           "account",
		"generation":                              2,
		"dispatch_revision":                       1,
		"ledger_revision":                         3,
		"projected_ledger_revision":               3,
		"transition_id":                           CleanupIDPrefix + "transition_open",
		"cooldown_observation_generation":         0,
		"open_until_ms":                           openUntil,
		"next_transition_at_ms":                   openUntil,
		"upstream_attempt_observed":               0,
		"backoff_level":                           1,
		"consecutive_failures":                    2,
		"confirmation_failures_required":          3,
		"confirmation_failure_evidence_keys_json": "[]",
		"child_incident_ids_json":                 "[]",
		"recovering_successes":                    0,
		"last_failure_class":                      "timeout_before_complete",
		"created_at_ms":                           w.now.Add(-8 * time.Minute).UnixMilli(),
		"updated_at_ms":                           w.now.UnixMilli(),
	}); err != nil {
		return err
	}
	keyFingerprint := secretHash(keys[1])
	// evidence key 契约是 SHA256 hex（circuitstore parseEvidenceKeys 强校验，
	// 非法值会让孤儿 incident 结清扫描每轮失败，T228）：样本用确定性
	// SHA256 占位而非可读字符串。
	if err := w.put(tx, "account_circuit_incidents", map[string]any{
		"circuit_scope_key":                       circuitstate.EncodedScopeKey("key", multiKeyRuntimeKey, keyFingerprint),
		"account_id":                              multiKey.id,
		"account_runtime_key":                     CleanupIDPrefix + "runtime_" + multiKey.id,
		"scope_kind":                              "key",
		"key_fingerprint":                         keyFingerprint,
		"incident_id":                             CleanupIDPrefix + "incident_half_open",
		"parent_incident_id":                      CleanupIDPrefix + "incident_open",
		"state":                                   "HALF_OPEN",
		"failure_scope":                           "key",
		"generation":                              1,
		"dispatch_revision":                       1,
		"ledger_revision":                         2,
		"projected_ledger_revision":               2,
		"transition_id":                           CleanupIDPrefix + "transition_half_open",
		"lease_id":                                CleanupIDPrefix + "circuit_lease_multikey",
		"lease_purpose":                           "half_open",
		"lease_owner_run_id":                      CleanupIDPrefix + "run_half_open",
		"lease_until_ms":                          w.now.Add(2 * time.Minute).UnixMilli(),
		"attempt_started_at_ms":                   w.now.Add(-30 * time.Second).UnixMilli(),
		"attempt_hard_deadline_ms":                w.now.Add(90 * time.Second).UnixMilli(),
		"upstream_attempt_observed":               1,
		"consecutive_failures":                    1,
		"confirmation_failures_required":          1,
		"confirmation_failure_evidence_keys_json": `["` + secretHash("mockdata_key_failure") + `"]`,
		"child_incident_ids_json":                 "[]",
		"recovering_successes":                    1,
		"last_failure_class":                      "explicit_policy",
		"created_at_ms":                           w.now.Add(-12 * time.Minute).UnixMilli(),
		"updated_at_ms":                           w.now.UnixMilli(),
	}); err != nil {
		return err
	}
	if err := w.put(tx, "account_circuit_incidents", map[string]any{
		"circuit_scope_key":              circuitstate.EncodedScopeKey("account", rateLimitedRuntimeKey),
		"account_id":                     rateLimited.id,
		"account_runtime_key":            CleanupIDPrefix + "runtime_" + rateLimited.id,
		"scope_kind":                     "account",
		"incident_id":                    CleanupIDPrefix + "incident_closed",
		"state":                          "CLOSED",
		"failure_scope":                  "account",
		"generation":                     4,
		"dispatch_revision":              1,
		"ledger_revision":                6,
		"projected_ledger_revision":      6,
		"transition_id":                  CleanupIDPrefix + "transition_closed",
		"confirmation_failures_required": 2,
		"confirmation_failure_evidence_keys_json": "[]",
		"child_incident_ids_json":                 "[]",
		"retained_until_ms":                       w.now.Add(24 * time.Hour).UnixMilli(),
		"created_at_ms":                           w.now.Add(-3 * time.Hour).UnixMilli(),
		"updated_at_ms":                           w.now.Add(-2 * time.Hour).UnixMilli(),
	}); err != nil {
		return err
	}
	if err := w.put(tx, "account_circuit_outbox", map[string]any{
		"event_id":       CleanupIDPrefix + "circuit_outbox_pending",
		"projection_key": "mockdata_circuit_projection",
		"dedupe_key":     CleanupTracePrefix + "dispatch-revision-1",
		"event_type":     "dispatch_revision_changed",
		"account_id":     primary.id, "account_runtime_key": CleanupIDPrefix + "runtime_" + primary.id,
		"transition_id": CleanupIDPrefix + "transition_dispatch", "dispatch_revision": 1,
		"status": "pending", "available_at_ms": w.now.UnixMilli(),
		"attempt_count": 0, "created_at_ms": w.now.Add(-time.Minute).UnixMilli(),
		"updated_at_ms": w.now.UnixMilli(),
	}); err != nil {
		return err
	}
	if err := w.put(tx, "account_circuit_outbox", map[string]any{
		"event_id":       CleanupIDPrefix + "circuit_outbox_dispatched",
		"projection_key": "mockdata_circuit_projection",
		"dedupe_key":     CleanupTracePrefix + "incident-open-2",
		"event_type":     "incident_changed",
		"account_id":     temporary.id, "account_runtime_key": temporaryRuntimeKey,
		"circuit_scope_key": circuitstate.EncodedScopeKey("account", temporaryRuntimeKey),
		"incident_id":       CleanupIDPrefix + "incident_open",
		"transition_id":     CleanupIDPrefix + "transition_open",
		"dispatch_revision": 1, "generation": 2, "ledger_revision": 3,
		"status": "dispatched", "available_at_ms": w.now.Add(-7 * time.Minute).UnixMilli(),
		"attempt_count": 1, "acknowledged_at_ms": w.now.Add(-6 * time.Minute).UnixMilli(),
		"created_at_ms": w.now.Add(-8 * time.Minute).UnixMilli(),
		"updated_at_ms": w.now.Add(-6 * time.Minute).UnixMilli(),
	}); err != nil {
		return err
	}

	// 模型质量策略 / 计划 / 隔离样本。
	for _, owner := range []string{guard.adminID, CleanupIDPrefix + "user_admin"} {
		if err := w.put(tx, "model_quality_policies", map[string]any{
			"system_account_id": owner, "revision": 1, "profile": "quick",
			"manual_enforcement_enabled": 1, "penalty_threshold": 70,
			"penalty_action": "fallback", "recovery_interval_minutes": 30,
			"created_at": now, "updated_at": now,
		}); err != nil {
			return err
		}
	}
	scheduleSeeds := []struct {
		id       string
		owner    string
		account  string
		enabled  int
		status   string
		interval int
	}{
		{id: CleanupIDPrefix + "quality_schedule_primary", owner: guard.adminID,
			account: primary.id, enabled: 1, status: "completed", interval: 60},
		{id: CleanupIDPrefix + "quality_schedule_error", owner: guard.adminID,
			account: errorAccount.id, enabled: 0, status: "failed", interval: 180},
	}
	for _, seed := range scheduleSeeds {
		account := byID[seed.account]
		model := guard.catalog.modelAt(0).name
		if len(account.modelSlots) > 0 {
			model = guard.catalog.modelAt(account.modelSlots[0]).name
		}
		if err := w.put(tx, "model_quality_schedules", map[string]any{
			"id": seed.id, "system_account_id": seed.owner, "account_id": seed.account,
			"model": model, "interval_minutes": seed.interval, "profile": "quick",
			"penalty_threshold": 70, "penalty_action": "fallback",
			"recovery_interval_minutes": 30, "enabled": seed.enabled, "revision": 1,
			"next_run_at": w.at(1 * time.Hour), "last_run_id": CleanupIDPrefix + "quality_run_" + seed.status,
			"last_run_at": w.at(-2 * time.Hour), "last_run_status": seed.status,
			"created_at": now, "updated_at": now,
		}); err != nil {
			return err
		}
	}
	if err := w.put(tx, "account_quality_enforcements", map[string]any{
		"account_id": errorAccount.id, "system_account_id": guard.adminID,
		"enforcement_id": CleanupIDPrefix + "quality_enforcement_error",
		"generation":     2, "state": "active", "action": "fallback",
		"trigger_run_id": CleanupIDPrefix + "quality_run_failed",
		"config_source":  "manual", "config_source_id": nil, "policy_revision": 1,
		"profile": "quick", "penalty_threshold": 70, "recovery_interval_minutes": 30,
		"recovery_model":          guard.catalog.modelAt(0).name,
		"account_config_revision": 1, "before_status": mockAccountStatusError,
		"after_status": mockAccountStatusError, "fallback_was_enabled": 1,
		"super_priority_was_enabled": 0, "started_at": w.at(-2 * time.Hour),
		"recovery_due_at": w.at(28 * time.Minute),
		"created_at":      w.at(-2 * time.Hour), "updated_at": now,
	}); err != nil {
		return err
	}
	if err := w.put(tx, "account_quality_enforcements", map[string]any{
		"account_id": standard.id, "system_account_id": guard.adminID,
		"enforcement_id": CleanupIDPrefix + "quality_enforcement_cleared",
		"generation":     1, "state": "cleared", "action": "quality_isolate",
		"trigger_run_id": CleanupIDPrefix + "quality_run_completed",
		"config_source":  "schedule", "config_source_id": CleanupIDPrefix + "quality_schedule_primary",
		"policy_revision": 1, "profile": "quick", "penalty_threshold": 70,
		"recovery_interval_minutes": 30, "account_config_revision": 1,
		"before_status": mockAccountStatusActive, "after_status": mockAccountStatusActive,
		"fallback_was_enabled": 0, "super_priority_was_enabled": 0,
		"started_at": w.at(-26 * time.Hour), "cleared_at": w.at(-25 * time.Hour),
		"created_at": w.at(-26 * time.Hour), "updated_at": w.at(-25 * time.Hour),
	}); err != nil {
		return err
	}

	// 账户测试任务三态 + 两个会话 + 会话任务链接（account_test_* 族的时间列
	// 是 timestamptz、cancel_requested 是 boolean——PG DDL 列型）。
	taskSeeds := []struct {
		suffix  string
		account mockAccountSeed
		status  string
		message string
		result  string
		errMsg  string
		started time.Duration
		ended   time.Duration
	}{
		{suffix: "success", account: primary, status: "success", message: "Mockdata 测试通过",
			result:  `{"ok":true,"latencyMs":820,"model":"` + guard.catalog.modelAt(0).name + `"}`,
			started: -40 * time.Minute, ended: -39 * time.Minute},
		{suffix: "failed", account: errorAccount, status: "failed", message: "Mockdata 测试失败",
			errMsg: "Mockdata 模拟 401 认证失败", started: -35 * time.Minute, ended: -34 * time.Minute},
		{suffix: "canceled", account: temporary, status: "canceled", message: "Mockdata 测试已取消",
			started: -30 * time.Minute, ended: -29 * time.Minute},
	}
	for _, seed := range taskSeeds {
		// 协议二元组随账户的主连接 preset（vendor 维度已随 B4 存储迁移批
		// 退役：account_test_tasks 不再有 provider_code /
		// provider_protocol_profile_id 列，种子不写）。
		preset := seed.account.preset
		if preset == "" {
			preset = contracts.PresetGPTOpenAIV1
		}
		surface, surfaceOK := connectorPresetSurface(preset)
		if !surfaceOK {
			surface = contracts.SurfaceOpenAIV1
		}
		protocolCode, protocolVersion := protocolForSurface(surface)
		if err := w.put(tx, "account_test_tasks", map[string]any{
			"id": CleanupIDPrefix + "test_task_" + seed.suffix, "account_id": seed.account.id,
			"account_name":     seed.account.name,
			"protocol_code":    protocolCode,
			"protocol_version": protocolVersion, "account_type": seed.account.typ,
			"request_system_account_id": guard.adminID, "request_role": "super_admin",
			"diagnostics": "full", "model": guard.catalog.modelAt(0).name,
			"test_endpoint_mode": seed.account.healthMode, "status": seed.status,
			"status_message": seed.message, "result_json": nullString(seed.result),
			"error_message":      nullString(seed.errMsg),
			"cancel_requested":   seed.status == "canceled",
			"queued_at":          w.ts(seed.started - 2*time.Minute),
			"queued_deadline_at": w.ts(seed.started + 8*time.Minute),
			"started_at":         w.ts(seed.started), "finished_at": w.ts(seed.ended),
			"created_at": w.ts(seed.started - 2*time.Minute), "updated_at": w.ts(seed.ended),
		}); err != nil {
			return err
		}
	}
	sessionSeeds := []struct {
		suffix   string
		status   string
		finished bool
	}{
		{suffix: "completed", status: "completed", finished: true},
		{suffix: "running", status: "running"},
	}
	for _, seed := range sessionSeeds {
		columns := map[string]any{
			"id":                        CleanupIDPrefix + "test_session_" + seed.suffix,
			"request_system_account_id": guard.adminID, "request_role": "super_admin",
			"status": seed.status, "cancel_reason": nil,
			"last_heartbeat_at": w.ts(-5 * time.Minute),
			"created_at":        w.ts(-45 * time.Minute), "updated_at": w.ts(-5 * time.Minute),
		}
		if seed.finished {
			columns["finished_at"] = w.ts(-20 * time.Minute)
		}
		if err := w.put(tx, "account_test_sessions", columns); err != nil {
			return err
		}
	}
	for _, link := range []struct{ session, task string }{
		{session: "completed", task: "success"},
		{session: "completed", task: "failed"},
		{session: "running", task: "canceled"},
	} {
		if err := w.put(tx, "account_test_session_tasks", map[string]any{
			"session_id": CleanupIDPrefix + "test_session_" + link.session,
			"task_id":    CleanupIDPrefix + "test_task_" + link.task,
			"created_at": w.ts(-40 * time.Minute),
		}); err != nil {
			return err
		}
	}

	// 列表投影依赖健康行：该表的 dependency_name 被 CHECK 固定为 'runtime_state'，
	// 无法带造数前缀，只能靠确定性主键 upsert 在同一行上收敛（不随运行累积）；
	// 写 healthy 是为了让覆盖门禁不把 business schema 的这张表算成漏写。
	if err := w.put(tx, "account_list_availability_projection_dependency_health", map[string]any{
		"dependency_name": "runtime_state", "state": "healthy", "generation": 1,
		"reason": "mockdata 造数写入的投影依赖健康样本", "updated_at": now,
	}); err != nil {
		return err
	}

	// 账户时间计划事件：命中激活与命中禁用各一条。
	for _, event := range []struct {
		suffix string
		seed   mockAccountSeed
		status string
		offset time.Duration
	}{
		{suffix: "primary", seed: primary, status: "active", offset: -90 * time.Minute},
		{suffix: "scheduled", seed: byID[CleanupIDPrefix+"acc_scheduled"], status: "disabled", offset: -30 * time.Minute},
		{suffix: "manager_burst", seed: byID[CleanupIDPrefix+"acc_manager_burst"], status: "active", offset: -20 * time.Minute},
	} {
		if err := w.put(tx, "account_schedule_status_events", map[string]any{
			"event_key":  CleanupIDPrefix + "account_schedule_" + event.suffix,
			"account_id": event.seed.id, "status": event.status,
			"executed_at": w.at(event.offset),
		}); err != nil {
			return err
		}
	}
	if err := w.put(tx, "account_schedule_status_events", map[string]any{
		"event_key":  CleanupIDPrefix + "account_schedule_oauth",
		"account_id": oauthAccount.id, "status": "active", "executed_at": w.at(-2 * time.Hour),
	}); err != nil {
		return err
	}
	return nil
}

// mockTeamSeed 是一条团队样本（2026-11-22 用户裁决：团队不记录历史成员，
// 移除即硬删除，无 removed 历史样本）。
type mockTeamSeed struct {
	id      string
	name    string
	desc    string
	status  string
	members []string
}

// seedTeams 写入团队与成员（含停用团队与 revision 33 的已解散终态团队）。
func (w *businessWriter) seedTeams(tx *sql.Tx, guard businessGuard, users []mockUserSeed) (map[string]string, error) {
	dev := CleanupIDPrefix + "user_dev"
	ops := CleanupIDPrefix + "user_ops"
	tester := CleanupIDPrefix + "user_tester"
	finance := CleanupIDPrefix + "user_finance"
	viewer := CleanupIDPrefix + "user_viewer"
	seeds := []mockTeamSeed{
		{id: CleanupIDPrefix + "team_dev", name: CleanupNamePrefix + "研发协作团队",
			desc: "Mockdata 研发协作团队，承接团队级分组授权", status: "active",
			// guard.adminID（当前环境的超级管理员）入队：授权中心 self 视角
			// 「我的团队」按成员身份过滤，管理员不在任何团队时该页永远为空。
			members: []string{CleanupIDPrefix + "user_admin", dev, tester, ops, guard.adminID}},
		{id: CleanupIDPrefix + "team_ops", name: CleanupNamePrefix + "运维保障团队",
			desc: "Mockdata 运维保障团队，承接备用分组授权", status: "active",
			members: []string{ops, viewer}},
		{id: CleanupIDPrefix + "team_disabled", name: CleanupNamePrefix + "停用历史团队",
			desc: "Mockdata 停用团队，用于状态展示", status: "disabled",
			members: []string{finance}},
		// revision 33 团队解散（DissolveTeam）：dissolved 终态样本成员留空
		//（解散即成员硬删），供团队状态展示与「解散后不可再作为授权接收方」
		// 页面验收。
		{id: CleanupIDPrefix + "team_dissolved", name: CleanupNamePrefix + "已解散协作团队",
			desc: "Mockdata 已解散团队，用于解散终态展示", status: "dissolved"},
	}
	// 规模化团队样本（2026-11-22 分页验证）：36 个 active 团队，除 scale_25..36
	// 外管理员+研发+测试三人在册，让「我的团队」（admin 视角）与团队级消耗
	// 明细分页都有单页以上的数据量。scale_25..36 团队不含管理员：其分组资源留给
	// inbound（grantee=admin）个人授权，避免撞 (resource, grantee) 全列唯一键。
	for i := 1; i <= 36; i++ {
		members := []string{guard.adminID, dev, tester}
		if i >= 25 {
			members = []string{dev, tester}
		}
		seeds = append(seeds, mockTeamSeed{
			id:   fmt.Sprintf("%steam_scale_%02d", CleanupIDPrefix, i),
			name: fmt.Sprintf("%s规模化团队%02d", CleanupNamePrefix, i),
			desc: "Mockdata 分页验证规模化团队", status: "active",
			members: members,
		})
	}
	now := w.stamp()
	ids := map[string]string{}
	for _, seed := range seeds {
		if err := w.put(tx, "system_teams", map[string]any{
			"id": seed.id, "name": seed.name, "description": seed.desc, "status": seed.status,
			"created_by": guard.adminID, "created_at": now, "updated_at": now,
		}); err != nil {
			return nil, err
		}
		ids[strings.TrimPrefix(seed.id, CleanupIDPrefix+"team_")] = seed.id
		for index, member := range seed.members {
			if err := w.put(tx, "system_team_members", map[string]any{
				"id":      fmt.Sprintf("%steam_member_%s_%d", CleanupIDPrefix, seed.id, index),
				"team_id": seed.id, "system_account_id": member, "member_role": "member",
				"joined_at":  w.at(-30 * 24 * time.Hour),
				"created_by": guard.adminID, "created_at": w.at(-30 * 24 * time.Hour),
				"updated_at": now,
			}); err != nil {
				return nil, err
			}
		}
	}
	return ids, nil
}

// mockQuotaLimits 复刻 quotaLimits：hourly/daily/monthly 三段额度窗口
// （api_keys 等配额列仍在用；授权面已随 revision 31 去 limits）。
func mockQuotaLimits(hourly, daily, monthly int) map[string]any {
	return map[string]any{
		"hourly":  map[string]any{"enabled": true, "hours": 1, "limit": hourly},
		"daily":   map[string]any{"enabled": true, "limit": daily},
		"monthly": map[string]any{"enabled": true, "limit": monthly},
	}
}

// mockAuthSeed 是一条授权样本。
type mockAuthSeed struct {
	key          string
	resourceType string
	resourceID   string
	owner        string
	grantee      string
	team         string
	status       string
	remark       string
	expiresIn    time.Duration
	// memberStatus 按完整用户 ID 覆盖团队样本的成员领取状态（键必须与
	// teamMembers 成员对齐，否则覆盖不生效）；缺省成员一律取 status。
	memberStatus map[string]string
	// granteePaused 标记接收方停用形态（revision 33，仅单人样本）：grant 保持
	// status 不变，runtime 行写 grantee_paused_at 并把投影状态落 paused，复刻
	// 网关推导步骤 0（授权发送与领取设计 §3.2）。
	granteePaused bool
}

// mockInstanceSeed 是一条待创建的授权账户实例。
type mockInstanceSeed struct {
	authorizationID string
	sourceAccountID string
	owner           string
	grantee         string
	// paused 为 true 时实例落暂停形态（accounts disabled+schedulable=0、
	// group_accounts enabled=0），与 gateway pause 的 disableRuntimeBindings
	// 运行时投影一致。
	paused bool
}

// seedAuthorizations 写入授权三表：业务授予（grants）、运行时投影
// （resource_authorizations）与来源（sources）。
//
// 团队授权的成员扇出与 gateway 的读语义一致：每个在册成员各一条运行时行，来源
// 记为 team；被授权人是资源归属人自己的样本一律不生成（自授权样本直接报错）。
func (w *businessWriter) seedAuthorizations(tx *sql.Tx, guard businessGuard, users []mockUserSeed, groups map[string]string, accounts []mockAccountSeed, teams map[string]string) ([]mockInstanceSeed, error) {
	admin := guard.adminID
	dev := CleanupIDPrefix + "user_dev"
	ops := CleanupIDPrefix + "user_ops"
	tester := CleanupIDPrefix + "user_tester"
	finance := CleanupIDPrefix + "user_finance"
	viewer := CleanupIDPrefix + "user_viewer"
	devTeam := teams["dev"]
	opsTeam := teams["ops"]
	teamMembers := map[string][]string{
		devTeam: {dev, tester, ops},
		opsTeam: {ops, viewer},
	}
	// 规模化团队（scale_01..scale_36）：与规模化分组一一独占配对；scale_01..24
	// 管理员+研发+测试三人在册，scale_25..36 不含管理员（分组资源留给 inbound
	// 补量样本）。
	for i := 1; i <= 36; i++ {
		members := []string{admin, dev, tester}
		if i >= 25 {
			members = []string{dev, tester}
		}
		teamMembers[teams[fmt.Sprintf("scale_%02d", i)]] = members
	}
	seeds := []mockAuthSeed{
		{key: "dev_group_admin", resourceType: "group", resourceID: groups["dev_granted"], owner: dev,
			grantee: admin, status: mockAuthorizationActive,
			remark: CleanupNamePrefix + "研发分组授权给超级管理员"},
		{key: "ops_group_admin", resourceType: "group", resourceID: groups["ops_granted"], owner: ops,
			grantee: admin, status: mockAuthorizationPaused,
			remark: CleanupNamePrefix + "运维分组授权给超级管理员后暂停"},
		{key: "tester_group_admin", resourceType: "group", resourceID: groups["tester_granted"], owner: tester,
			grantee: admin, status: mockAuthorizationExpired, expiresIn: -3 * 24 * time.Hour,
			remark: CleanupNamePrefix + "测试分组授权给超级管理员后过期"},
		{key: "dev_account_admin", resourceType: "account", resourceID: CleanupIDPrefix + "acc_dev_shared",
			owner: dev, grantee: admin, status: mockAuthorizationActive,
			remark: CleanupNamePrefix + "研发账户授权给超级管理员"},
		{key: "ops_account_admin", resourceType: "account", resourceID: CleanupIDPrefix + "acc_ops_shared",
			owner: ops, grantee: admin, status: mockAuthorizationPaused,
			remark: CleanupNamePrefix + "运维账户授权给超级管理员后暂停"},
		{key: "tester_account_admin", resourceType: "account", resourceID: CleanupIDPrefix + "acc_tester_shared",
			owner: tester, grantee: admin, status: mockAuthorizationExpired, expiresIn: -4 * 24 * time.Hour,
			remark: CleanupNamePrefix + "测试账户授权给超级管理员后过期"},
		{key: "main_group_dev", resourceType: "group", resourceID: groups["main"], owner: admin,
			grantee: dev, status: mockAuthorizationActive,
			remark: CleanupNamePrefix + "研发用户可调用主力分组"},
		// 运维用户的高并发分组样本指向管理员自有高并发分组：同一 (resource, grantee)
		// 在运行时授权表上是唯一的（idx_resource_authorizations_user_unique），
		// 与研发团队那条高并发分组授权错开资源才能各自落一行。
		{key: "high_group_ops", resourceType: "group", resourceID: groups["manager_high"],
			owner: CleanupIDPrefix + "user_admin", grantee: ops, status: mockAuthorizationActive,
			remark: CleanupNamePrefix + "运维用户可调用管理员高并发分组"},
		{key: "backup_group_viewer", resourceType: "group", resourceID: groups["backup"], owner: admin,
			grantee: viewer, status: mockAuthorizationActive,
			remark: CleanupNamePrefix + "观察用户可调用备用分组"},
		{key: "experiment_group_tester", resourceType: "group", resourceID: groups["experiment"], owner: admin,
			grantee: tester, status: mockAuthorizationActive, expiresIn: 14 * 24 * time.Hour,
			remark: CleanupNamePrefix + "测试用户可调用实验分组"},
		{key: "oauth_group_finance", resourceType: "group", resourceID: groups["oauth"], owner: admin,
			grantee: finance, status: mockAuthorizationActive,
			remark: CleanupNamePrefix + "财务用户可调用 OAuth 分组"},
		// 混合领取样本：grant 处于 active，成员按 memberStatus 各自落在领取
		// 状态上（dev/ops 已领取，tester 未领取），覆盖团队授权的成员扇出读语义。
		{key: "backup_group_devteam", resourceType: "group", resourceID: groups["backup"], owner: admin,
			team: devTeam, status: mockAuthorizationActive,
			memberStatus: map[string]string{dev: mockAuthorizationActive, tester: mockAuthorizationPending, ops: mockAuthorizationActive},
			remark:       CleanupNamePrefix + "研发团队可调用备用分组"},
		{key: "oauth_group_opsteam", resourceType: "group", resourceID: groups["oauth"], owner: admin,
			team: opsTeam, status: mockAuthorizationActive,
			remark: CleanupNamePrefix + "运维团队可调用 OAuth 分组"},
		// 全员未领取样本：grant 发出后团队无人领取（grant=pending），与
		// backup_group_devteam 的混合领取互为对照。
		{key: "high_group_devteam", resourceType: "group", resourceID: groups["high"], owner: admin,
			team: devTeam, status: mockAuthorizationPending,
			remark: CleanupNamePrefix + "研发团队可调用高并发分组"},
		{key: "proxied_account_ops", resourceType: "account", resourceID: CleanupIDPrefix + "acc_proxied",
			owner: admin, grantee: ops, status: mockAuthorizationActive,
			remark: CleanupNamePrefix + "运维用户可调用带代理账户"},
		{key: "burstfast_account_dev", resourceType: "account", resourceID: CleanupIDPrefix + "acc_burst_fast",
			owner: admin, grantee: dev, status: mockAuthorizationActive,
			remark: CleanupNamePrefix + "研发用户可调用高并发快响账户"},
		{key: "oauth_account_finance", resourceType: "account", resourceID: CleanupIDPrefix + "acc_oauth",
			owner: admin, grantee: finance, status: mockAuthorizationActive,
			remark: CleanupNamePrefix + "财务用户可调用 OAuth 主力账户"},
		{key: "burstimage_account_viewer", resourceType: "account", resourceID: CleanupIDPrefix + "acc_burst_image",
			owner: admin, grantee: viewer, status: mockAuthorizationActive,
			remark: CleanupNamePrefix + "观察用户可调用高并发图像账户"},
		{key: "primary_account_devteam", resourceType: "account", resourceID: CleanupIDPrefix + "acc_primary",
			owner: admin, team: devTeam, status: mockAuthorizationActive,
			remark: CleanupNamePrefix + "研发团队可调用主力账户"},
		{key: "burstfallback_account_opsteam", resourceType: "account",
			resourceID: CleanupIDPrefix + "acc_burst_fallback", owner: admin, team: opsTeam,
			status: mockAuthorizationActive,
			remark: CleanupNamePrefix + "运维团队可调用高并发备用账户"},
		{key: "experiment_group_opsteam_paused", resourceType: "group", resourceID: groups["experiment"],
			owner: admin, team: opsTeam, status: mockAuthorizationPaused,
			remark: CleanupNamePrefix + "运维团队已停用实验分组授权"},
		{key: "normal_account_opsteam_revoked", resourceType: "account",
			resourceID: CleanupIDPrefix + "acc_normal", owner: admin, team: opsTeam,
			status: mockAuthorizationRevoked,
			remark: CleanupNamePrefix + "运维团队已回收普通账户授权"},
		// revision 33 接收方停用形态：grant 保持 active，runtime 带
		// grantee_paused_at 停用标记（授权中心「已停用 + 接收方停用」样本）。
		{key: "multikey_account_viewer_grantee_paused", resourceType: "account",
			resourceID: CleanupIDPrefix + "acc_multikey", owner: admin, grantee: viewer,
			status: mockAuthorizationActive, granteePaused: true,
			remark: CleanupNamePrefix + "观察用户已停用多 Key 账户授权（接收方停用）"},
		// revision 33 归还退役：原归还样本归并为停用（接收方终止使用只有停用
		// 一条路径），同时给 viewer 补一个账户授权 paused 形态样本。
		{key: "oauthbackup_account_viewer_paused", resourceType: "account",
			resourceID: CleanupIDPrefix + "acc_oauth_backup", owner: admin, grantee: viewer,
			status: mockAuthorizationPaused,
			remark: CleanupNamePrefix + "观察用户已停用 OAuth 备用账户授权"},
		{key: "experiment_group_finance_paused", resourceType: "group", resourceID: groups["experiment"],
			owner: admin, grantee: finance, status: mockAuthorizationPaused,
			remark: CleanupNamePrefix + "财务用户已停用分组授权"},
		{key: "main_group_finance_expired", resourceType: "group", resourceID: groups["main"], owner: admin,
			grantee: finance, status: mockAuthorizationExpired, expiresIn: -2 * 24 * time.Hour,
			remark: CleanupNamePrefix + "财务用户已过期主力分组授权"},
		{key: "fallback_account_tester_expired", resourceType: "account",
			resourceID: CleanupIDPrefix + "acc_fallback", owner: admin, grantee: tester,
			status: mockAuthorizationExpired, expiresIn: -24 * time.Hour,
			remark: CleanupNamePrefix + "测试用户已过期账户授权"},
		{key: "normal_image_account_viewer_revoked", resourceType: "account",
			resourceID: CleanupIDPrefix + "acc_image", owner: admin, grantee: viewer,
			status: mockAuthorizationRevoked,
			remark: CleanupNamePrefix + "观察用户已回收图像生成账户授权"},
		{key: "temporary_account_viewer_revoked", resourceType: "account",
			resourceID: CleanupIDPrefix + "acc_temporary", owner: admin, grantee: viewer,
			status: mockAuthorizationRevoked,
			remark: CleanupNamePrefix + "观察用户已回收临时账户授权"},
		// 直发+领取样本：grantee=admin 的两条 pending 停在接收方领取位
		// （「收到的授权」入口），declined 一条是拒绝领取终态。
		// 组合 (resource_type, resource_id, grantee) 均避开 open 状态唯一索引。
		// 直发样本的资源必须与 seed.owner 的真实属主一致：领取时会校验资源
		// 仍归授权方所有（ensureResourceStillOwned），不一致会在领取时被
		// fail-closed 撤销（resource_changed）。
		{key: "invite_group_tester_pending", resourceType: "group", resourceID: groups["default_tester"],
			owner: tester, grantee: admin, status: mockAuthorizationPending,
			remark: CleanupNamePrefix + "测试用户邀请管理员使用自有分组"},
		{key: "invite_account_invite_pending", resourceType: "account",
			resourceID: CleanupIDPrefix + "acc_ops_invite", owner: ops, grantee: admin,
			status: mockAuthorizationPending,
			remark: CleanupNamePrefix + "运维用户邀请管理员使用自有账户"},
		{key: "declined_group_viewer", resourceType: "group", resourceID: groups["default_viewer"],
			owner: viewer, grantee: admin, status: mockAuthorizationDeclined,
			remark: CleanupNamePrefix + "管理员已拒绝观察用户自有分组的邀请"},
		// 超级分组授权样本：超级分组作为分组域资源走同一授权面（直发+领取），
		// pending 样本同时携带 expires_at，覆盖「待领取 + 有领取截止」形态。
		{key: "super_group_dev", resourceType: "group", resourceID: groups["super"],
			owner: admin, grantee: dev, status: mockAuthorizationActive,
			remark: CleanupNamePrefix + "研发用户已领取超级分组授权"},
		{key: "super_group_tester_pending", resourceType: "group", resourceID: groups["super"],
			owner: admin, grantee: tester, status: mockAuthorizationPending, expiresIn: 7 * 24 * time.Hour,
			remark: CleanupNamePrefix + "测试用户待领取超级分组授权（7 天内有效）"},
	}
	// 规模化团队授权样本（2026-11-22 分页验证）：36 个规模化团队各独占授权一个
	// 规模化分组（owner=分组真实归属人，全员领取 active）。成员扇出的 active 运
	// 行时行（effective_source_type='team'）由 usage 域动态读取并生成成员调用场
	// 景，聚合出团队/用户消耗明细的分页数据量。scale_23..36 的分组归属样本用户，
	// 授权 owner 随之对齐。
	for i := 1; i <= 36; i++ {
		owner := admin
		switch i {
		case 23:
			owner = dev
		case 24:
			owner = ops
		default:
			if i >= 25 {
				owners := []string{finance, viewer, dev, ops, tester}
				owner = owners[(i-25)%len(owners)]
			}
		}
		seeds = append(seeds, mockAuthSeed{
			key:          fmt.Sprintf("scale_group_team_%02d", i),
			resourceType: "group", resourceID: groups[fmt.Sprintf("scale_%02d", i)],
			owner: owner, team: teams[fmt.Sprintf("scale_%02d", i)],
			status: mockAuthorizationActive,
			remark: fmt.Sprintf("%s规模化团队%02d独占授权规模化分组", CleanupNamePrefix, i),
		})
	}
	// 授权中心 inbound（grantee=admin）补量样本（2026-11-22 分页验证）：非 admin
	// 归属的分组/账户授权组合。owner 必须与资源真实归属人一致；与既有同资源
	// 样本错开状态（终态不受 open 唯一索引约束，open 组合保证 (resource, grantee)
	// 不重复）。
	type scaleInboundSeed struct {
		key          string
		resourceType string
		resourceID   string
		owner        string
		status       string
		expiresIn    time.Duration
	}
	// inbound 样本资源键必须全局未占用（idx_resource_authorizations_user_unique
	// 全列唯一、终态行同样占键）：default_dev/default_ops/default_finance 从未授
	// 给 admin；scale_25..36 的键只被不含管理员的团队授权成员行（dev/tester）占
	// 用。既有样本已占用的键（dev/ops/tester_granted、default_tester/default_viewer、
	// acc_dev_shared/acc_ops_shared/acc_tester_shared/acc_ops_invite）不得复用。
	scaleInbounds := []scaleInboundSeed{
		{key: "scale_in_default_dev", resourceType: "group", resourceID: groups["default_dev"], owner: dev, status: mockAuthorizationActive},
		{key: "scale_in_default_ops", resourceType: "group", resourceID: groups["default_ops"], owner: ops, status: mockAuthorizationActive},
		{key: "scale_in_default_finance", resourceType: "group", resourceID: groups["default_finance"], owner: finance, status: mockAuthorizationPending},
	}
	for i := 25; i <= 36; i++ {
		owners := []string{finance, viewer, dev, ops, tester}
		scaleInbounds = append(scaleInbounds, scaleInboundSeed{
			key: fmt.Sprintf("scale_in_scale%02d", i), resourceType: "group",
			resourceID: groups[fmt.Sprintf("scale_%02d", i)],
			owner:      owners[(i-25)%len(owners)], status: mockAuthorizationActive,
		})
	}
	for _, in := range scaleInbounds {
		seeds = append(seeds, mockAuthSeed{
			key: in.key, resourceType: in.resourceType, resourceID: in.resourceID,
			owner: in.owner, grantee: admin, status: in.status, expiresIn: in.expiresIn,
			remark: CleanupNamePrefix + "inbound 分页补量样本",
		})
	}
	now := w.stamp()
	var instances []mockInstanceSeed
	for _, seed := range seeds {
		if seed.status == mockAuthorizationActive && seed.grantee != "" && seed.grantee == seed.owner {
			return nil, fmt.Errorf("mockdata business 生成自授权样本：%s", seed.key)
		}
		expiresAt := nullTime(w, seed.expiresIn)
		revokedBy, revokedAt := any(nil), any(nil)
		endedAt, endedReason := any(nil), any(nil)
		// 终态授权必须持有 ended_at（ended_at CHECK）；时间口径：expired 取
		// 过期时刻，revoked/declined 分别取回收/拒绝领取的相对时刻，
		// pending/active/paused 无结束时间。
		switch seed.status {
		case mockAuthorizationActive, mockAuthorizationPaused, mockAuthorizationPending:
		case mockAuthorizationExpired:
			// 到期翻转（ExpireDueOffers）只写 ended_*，revoked_* 是人为回收专属。
			endedAt, endedReason = w.at(seed.expiresIn), "authorization_expired"
		case mockAuthorizationRevoked:
			revokedBy, revokedAt = guard.adminID, w.at(-6*time.Hour)
			endedAt, endedReason = w.at(-6*time.Hour), "authorization_revoked"
		case mockAuthorizationDeclined:
			endedAt, endedReason = w.at(-time.Hour), "source_declined"
		}
		if seed.expiresIn > 0 {
			expiresAt = w.at(seed.expiresIn)
		}
		activatedAt := any(nil)
		switch seed.status {
		case mockAuthorizationActive, mockAuthorizationPaused, mockAuthorizationExpired, mockAuthorizationRevoked:
			activatedAt = w.at(-20 * 24 * time.Hour)
		}

		granteeType, granteeID, granteeTeam := "system_account", any(seed.grantee), any(nil)
		if seed.team != "" {
			granteeType, granteeID, granteeTeam = "team", nil, seed.team
		}
		// 业务授予行：授权管理页的列表数据源。直发+领取模型（revision 31）：
		// grant 由资源归属人直接发出，无审批位与额度快照字段，pending 即接收
		// 方未领取。
		if err := w.put(tx, "resource_authorization_grants", map[string]any{
			"id":            CleanupIDPrefix + "grant_" + seed.key,
			"resource_type": seed.resourceType, "resource_id": seed.resourceID,
			"resource_owner_system_account_id": seed.owner, "grantee_type": granteeType,
			"grantee_system_account_id": granteeID, "grantee_team_id": granteeTeam,
			"scope": "use", "status": seed.status, "remark": seed.remark,
			"expires_at": expiresAt, "created_by": guard.adminID,
			"ended_at": endedAt, "ended_reason": endedReason,
			"created_at": w.at(-20 * 24 * time.Hour), "revoked_by": revokedBy,
			"revoked_at": revokedAt, "updated_at": updatedAtFor(revokedAt, now),
		}); err != nil {
			return nil, err
		}

		granteeUsers := []string{seed.grantee}
		if seed.team != "" {
			granteeUsers = teamMembers[seed.team]
		}
		for _, granteeUser := range granteeUsers {
			authorizationID := CleanupIDPrefix + "auth_" + seed.key + "_" + userSlug(granteeUser)
			effectiveType, effectiveTeam := "manual", any(nil)
			if seed.team != "" {
				effectiveType, effectiveTeam = "team", seed.team
			}
			// runtime 行状态是该成员的领取状态：团队样本按 memberStatus 覆盖，
			// 缺省成员与 grant 同状态。
			runtimeStatus := seed.status
			if overridden, ok := seed.memberStatus[granteeUser]; ok {
				runtimeStatus = overridden
			}
			// 接收方停用形态（revision 33，仅单人样本）：grant 仍 active，runtime
			// 写停用标记并投影 paused（推导步骤 0）。
			granteePausedAt := any(nil)
			if seed.granteePaused && seed.team == "" {
				runtimeStatus = mockAuthorizationPaused
				granteePausedAt = w.at(-2 * time.Hour)
			}
			// runtime 的撤销字段只有 revoked 状态行携带：生产仅在资源删除、回收
			// 与成员移除级联写入，到期/暂停/归还不写撤销字段。
			runtimeRevokedBy, runtimeRevokedAt, runtimeRevokedReason := any(nil), any(nil), any(nil)
			if runtimeStatus == mockAuthorizationRevoked {
				runtimeRevokedBy, runtimeRevokedAt, runtimeRevokedReason = guard.adminID, w.at(-6*time.Hour), "authorization_revoked"
			}
			if err := w.put(tx, "resource_authorizations", map[string]any{
				"id": authorizationID, "resource_type": seed.resourceType,
				"resource_id":                      seed.resourceID,
				"resource_owner_system_account_id": seed.owner,
				"grantee_system_account_id":        granteeUser, "scope": "use",
				"status": runtimeStatus, "effective_source_type": effectiveType,
				"effective_source_team_id": effectiveTeam, "activated_at": activatedAt,
				"last_source_changed_at": w.at(-20 * 24 * time.Hour), "remark": seed.remark,
				"grantee_paused_at": granteePausedAt,
				"expires_at":        expiresAt, "created_by": guard.adminID,
				"created_at": w.at(-20 * 24 * time.Hour), "revoked_by": runtimeRevokedBy,
				"revoked_at": runtimeRevokedAt, "revoked_reason": runtimeRevokedReason,
				"updated_at": updatedAtFor(runtimeRevokedAt, now),
			}); err != nil {
				return nil, err
			}
			// 分组授权设置行只有已领取（active/paused）的成员运行时行才有；
			// revision 31 后只剩 7 列，开关与快照字段退役。
			if seed.resourceType == "group" &&
				(runtimeStatus == mockAuthorizationActive || runtimeStatus == mockAuthorizationPaused) {
				if err := w.put(tx, "group_authorization_settings", map[string]any{
					"authorization_id": authorizationID, "system_account_id": granteeUser,
					"group_id": seed.resourceID, "group_type": "personal",
					"scheduling_policy_json": nil,
					"created_at":             w.at(-20 * 24 * time.Hour), "updated_at": now,
				}); err != nil {
					return nil, err
				}
			}
			sourceType, sourceTeam := "manual", any(nil)
			if seed.team != "" {
				sourceType, sourceTeam = "team", seed.team
			}
			// 来源行是该成员的领取视角：已领取（active/paused/expired/revoked）
			// 补 accepted_at/accepted_by（成员本人），declined 补拒绝领取动作；
			// pending 未领取则动作列为空。
			source := map[string]any{
				"id":               CleanupIDPrefix + "source_" + seed.key + "_" + userSlug(granteeUser),
				"grant_id":         CleanupIDPrefix + "grant_" + seed.key,
				"authorization_id": authorizationID, "source_type": sourceType,
				"source_team_id": sourceTeam, "status": runtimeStatus,
				"activated_at": activatedAt, "ended_at": endedAt, "ended_reason": endedReason,
				"created_by": guard.adminID, "created_at": w.at(-20 * 24 * time.Hour),
				"revoked_by": revokedBy, "revoked_at": revokedAt, "updated_at": now,
			}
			switch runtimeStatus {
			case mockAuthorizationActive, mockAuthorizationPaused, mockAuthorizationExpired, mockAuthorizationRevoked:
				source["accepted_at"], source["accepted_by"] = w.at(-20*24*time.Hour), granteeUser
			case mockAuthorizationDeclined:
				source["declined_at"], source["declined_by"] = w.at(-time.Hour), granteeUser
			}
			if err := w.put(tx, "resource_authorization_sources", source); err != nil {
				return nil, err
			}
			if seed.resourceType == "account" && seed.team == "" &&
				(runtimeStatus == mockAuthorizationActive || runtimeStatus == mockAuthorizationPaused) {
				instances = append(instances, mockInstanceSeed{
					authorizationID: authorizationID, sourceAccountID: seed.resourceID,
					owner: seed.owner, grantee: granteeUser,
					paused: runtimeStatus == mockAuthorizationPaused,
				})
			}
		}
	}
	return instances, nil
}

// updatedAtFor 让更新时间的取值稳定：有撤销时间时与撤销时间一致，否则取本次基准。
func updatedAtFor(revokedAt any, fallback string) any {
	if revokedAt == nil {
		return fallback
	}
	return revokedAt
}

// userSlug 从配套用户 ID 取稳定后缀（mockdata_user_dev → dev）。
func userSlug(systemAccountID string) string {
	return strings.TrimPrefix(systemAccountID, CleanupIDPrefix+"user_")
}

// defaultGroupIDFor 读取一个系统账户的默认分组 ID（is_default=1；唯一索引保证
// 每 owner 至多一行）。授权实例绑定、授权分组设置等写入必须引用这个运行时值：
// seed 管理员的默认分组是 grp_default_gpt_sys_admin（无造数前缀），配套用户是
// mockdata_group_default_<slug>，按前缀拼 ID 会在管理员 grantee 上撞外键。
func (w *businessWriter) defaultGroupIDFor(tx *sql.Tx, systemAccountID string) (string, error) {
	var groupID string
	err := tx.QueryRowContext(w.ctx,
		"SELECT id FROM "+bt("groups")+" WHERE system_account_id = $1 AND is_default = 1 ORDER BY id LIMIT 1",
		systemAccountID).Scan(&groupID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("mockdata business 系统账户 %s 缺少默认分组", systemAccountID)
	}
	if err != nil {
		return "", fmt.Errorf("读取系统账户 %s 的默认分组: %w", systemAccountID, err)
	}
	return groupID, nil
}

// seedAuthorizationInstances 为"账户级授权给系统账户"的活跃样本创建授权账户实例：
// 被授权人命名空间下的克隆账户 + 绑定到其默认分组。
//
// 为什么必须有实例行：gateway 的授权视图
// （authz.AuthorizedReadableAccountIDs）从 accounts.authorization_instance_* 反查
// 实例账户，没有实例行时"授权给我的账号"页面即使是活跃授权也看不到任何账户。
func (w *businessWriter) seedAuthorizationInstances(tx *sql.Tx, guard businessGuard, accounts []mockAccountSeed, instances []mockInstanceSeed) error {
	byID := map[string]mockAccountSeed{}
	for _, account := range accounts {
		byID[account.id] = account
	}
	now := w.stamp()
	for _, instance := range instances {
		source, ok := byID[instance.sourceAccountID]
		if !ok {
			continue
		}
		if source.primaryConnectionID == "" {
			return fmt.Errorf("mockdata business 授权实例源账户 %s 缺少主连接投影", source.id)
		}
		sealed, err := w.seal(map[string]any{
			"api_key": "sk-mockdata-instance-" + userSlug(instance.grantee) + "-" + strings.Repeat("i", 24),
		})
		if err != nil {
			return err
		}
		instanceName := CleanupNamePrefix + strings.TrimPrefix(source.name, CleanupNamePrefix) + "（授权实例）"
		instanceID := CleanupIDPrefix + "accinst_" + userSlug(instance.grantee) + "_" + source.slug
		connectionID := CleanupIDPrefix + "conn_accinst_" + userSlug(instance.grantee) + "_" + source.slug
		// 暂停授权的实例形态与 gateway disableRuntimeBindings 一致：实例账户
		// disabled 且不可调度，分组绑定行 enabled=0；active 实例照常生效。
		instanceStatus, instanceSchedulable := mockAccountStatusActive, 1
		if instance.paused {
			instanceStatus, instanceSchedulable = mockAccountStatusDisabled, 0
		}
		sourceVendor, _ := mockConnectorIdentity(&source)
		if err := w.put(tx, "accounts", map[string]any{
			"id": instanceID, "config_revision": 1, "dispatch_revision": 1,
			"circuit_projection_revision": 0, "system_account_id": instance.grantee,
			"vendor_code": nullString(sourceVendor), "connection_driver_code": connectorDriverFor(&source),
			"oauth_type": nil,
			"name":       instanceName, "account_type": source.typ, "status": instanceStatus,
			"credentials_encrypted": sealed, "credential_mask": maskSecret("sk-mockdata-instance-" + userSlug(instance.grantee)),
			"oauth_refresh_token_present": 0, "concurrency_limit": source.concurrency,
			"rpm_limit": source.rpm,
			"priority":  source.priority, "super_priority_enabled": 0, "fallback_enabled": 0,
			"schedulable":       instanceSchedulable,
			"capability_domain": contracts.DomainChat,
			"notes":             "Mockdata 授权账户实例，归属被授权人，用于" + "授权给我的账号" + "视图",
			"authorization_instance_source_account_id":       instance.sourceAccountID,
			"authorization_instance_authorization_id":        instance.authorizationID,
			"authorization_instance_owner_system_account_id": instance.owner,
			"background_probe_enabled":                       1,
			"temporary_unavailable_continuous_probe_enabled": 1,
			"health_check_connection_id":                     nil, "health_check_supported_model_id": nil, "health_check_endpoint_mode": nil,
			"last_used_at":                  w.at(-70 * time.Minute),
			"last_health_check_at":          w.at(-1 * time.Hour),
			"next_health_check_at":          w.at(1 * time.Hour),
			"last_health_success_at":        w.at(-1 * time.Hour),
			"health_check_failure_count":    0,
			"last_health_check_status_code": 200,
			"stream_failure_count":          0,
			"balance_query_enabled":         0,
			"balance_query_config_json":     "{}",
			"created_at":                    now, "updated_at": now,
		}); err != nil {
			return err
		}
		// 实例账户自己的连接行：复制源账户主连接的 preset/surface/base_url，
		// mode 交集按源账户 capability domain 重新计算（同组合同交集）。
		sourcePlans, err := connectorPlansFor(&mockAccountSeed{
			id: instanceID, slug: source.slug, typ: source.typ,
			vendor: source.vendor, driver: source.driver, preset: source.preset,
			domain: contracts.DomainChat, baseURL: mockAccountBaseURL,
		})
		if err != nil {
			return err
		}
		primaryPlan := sourcePlans[0]
		primaryPlan.id = connectionID
		if err := w.put(tx, "account_connections", map[string]any{
			"id": primaryPlan.id, "account_id": instanceID,
			"connection_preset_code": primaryPlan.preset, "protocol_surface_code": nullString(primaryPlan.surface),
			"base_url": primaryPlan.baseURL, "enabled": 1,
			"created_at": now, "updated_at": now,
		}); err != nil {
			return err
		}
		for _, mode := range primaryPlan.modes {
			if err := w.put(tx, "account_endpoint_modes", map[string]any{
				"connection_id": primaryPlan.id, "endpoint_mode": mode,
			}); err != nil {
				return err
			}
		}
		// 连接行就位后补齐 health 引用（与 seedAccounts 同一创建事务契约）。
		// 授权实例不持有支持项，检查模型必须保持 NULL（v27 延迟触发器要求
		// 实例该列为空，运行时读来源账户），不能复制来源账户的支持项引用。
		if err := w.exec(tx,
			"UPDATE "+bt("accounts")+" SET health_check_connection_id = $1, health_check_endpoint_mode = $2, health_check_supported_model_id = NULL WHERE id = $3",
			connectionID, source.healthMode, instanceID); err != nil {
			return err
		}
		// 实例账户绑定被授权人的默认分组：seed 管理员的默认分组是 grp_default_
		// gpt_sys_admin（无造数前缀），配套用户是 mockdata_group_default_<slug>，
		// 不能按前缀拼 ID——PG 外键立即检查会命中不存在的分组（sqlite 时代
		// 外键未强制，这里是旧实现暴露出的潜伏缺陷的根治）。
		defaultGroupID, err := w.defaultGroupIDFor(tx, instance.grantee)
		if err != nil {
			return err
		}
		instanceEnabled := 1
		if instance.paused {
			instanceEnabled = 0
		}
		if err := w.put(tx, "group_accounts", map[string]any{
			"system_account_id": instance.grantee,
			"group_id":          defaultGroupID,
			"account_id":        instanceID, "account_authorization_id": instance.authorizationID,
			"local_priority": 0, "local_super_priority_enabled": 0, "local_fallback_enabled": 0,
			"enabled": instanceEnabled, "created_at": now, "updated_at": now,
		}); err != nil {
			return err
		}
	}
	return nil
}

// mockKeyBinding 是一条"策略 → 分组"绑定。
type mockKeyBinding struct {
	group    string
	priority int
	weight   int
	status   string
}

// mockKeySeed 是一条 API Key 样本（含它的专属路由策略与分组绑定）。
type mockKeySeed struct {
	slug           string
	name           string
	desc           string
	owner          string
	status         string
	mode           string
	strategyStatus string
	bindings       []mockKeyBinding
	quota          map[string]any
	schedule       string
	expiresIn      time.Duration
	lastUsed       time.Duration
	isDefault      bool
	purpose        string
	speedFirst     bool
}

// seedApiKeys 写入路由策略、策略分组绑定与 API Key（含本地网关明文 Key）。
func (w *businessWriter) seedApiKeys(tx *sql.Tx, guard businessGuard, users []mockUserSeed, groups map[string]string) (map[string]string, error) {
	admin := guard.adminID
	manager := CleanupIDPrefix + "user_admin"
	seeds := []mockKeySeed{
		{slug: "main", name: CleanupNamePrefix + "主力网关 Key",
			desc: "Mockdata 主力本地网关 Key，绑定主力分组", owner: admin, status: "active",
			mode: "normal", bindings: []mockKeyBinding{{group: groups["main"], priority: 1, weight: 1, status: "active"}},
			quota: mockQuotaLimits(35, 260, 1000), schedule: "active", lastUsed: -20 * time.Minute, isDefault: true},
		{slug: "high", name: CleanupNamePrefix + "高并发 AI Key",
			desc:  "Mockdata 高并发本地网关 Key，绑定高并发 AI 分组，用于分组管理和调度验收",
			owner: admin, status: "active", mode: "normal", speedFirst: true,
			bindings: []mockKeyBinding{{group: groups["high"], priority: 1, weight: 1, status: "active"}},
			quota: map[string]any{
				"hourly":  map[string]any{"enabled": true, "hours": 1, "limit": 160},
				"daily":   map[string]any{"enabled": true, "limit": 1200},
				"monthly": map[string]any{"enabled": true, "limit": 5200},
			}, lastUsed: -12 * time.Minute},
		{slug: "high_frequency", name: CleanupNamePrefix + "高频限额 Key",
			desc: "Mockdata 高频限额 Key，用于额度窗口展示", owner: admin, status: "active",
			mode: "normal", bindings: []mockKeyBinding{{group: groups["main"], priority: 1, weight: 1, status: "active"}},
			quota: map[string]any{
				"hourly":  map[string]any{"enabled": true, "hours": 3, "limit": 90},
				"daily":   map[string]any{"enabled": true, "limit": 420},
				"monthly": map[string]any{"enabled": true, "limit": 1600},
			}, lastUsed: -55 * time.Minute},
		{slug: "round_robin", name: CleanupNamePrefix + "轮询多分组 Key",
			desc:  "Mockdata 轮询 Key，混合启用和停用分组绑定，用于 API Key 多分组路由策略展示",
			owner: admin, status: "active", mode: "round_robin",
			bindings: []mockKeyBinding{
				{group: groups["main"], priority: 1, weight: 1, status: "active"},
				{group: groups["high"], priority: 2, weight: 1, status: "active"},
				{group: groups["backup"], priority: 3, weight: 1, status: "disabled"},
			},
			quota: map[string]any{
				"hourly":  map[string]any{"enabled": true, "hours": 6, "limit": 220},
				"daily":   map[string]any{"enabled": true, "limit": 900},
				"weekly":  map[string]any{"enabled": true, "limit": 3200},
				"monthly": map[string]any{"enabled": true, "limit": 9000},
			}, lastUsed: -3 * time.Hour},
		{slug: "weighted", name: CleanupNamePrefix + "加权多分组 Key",
			desc: "Mockdata 加权轮询 Key，用于权重、优先级和跨分组路由状态展示", owner: admin,
			status: "active", mode: "weighted",
			bindings: []mockKeyBinding{
				{group: groups["main"], priority: 1, weight: 6, status: "active"},
				{group: groups["high"], priority: 2, weight: 3, status: "active"},
				{group: groups["oauth"], priority: 3, weight: 1, status: "active"},
			},
			quota: map[string]any{
				"hourly":  map[string]any{"enabled": true, "hours": 12, "limit": 260},
				"daily":   map[string]any{"enabled": true, "limit": 1000},
				"weekly":  map[string]any{"enabled": true, "limit": 3600},
				"monthly": map[string]any{"enabled": true, "limit": 12000},
				"total":   map[string]any{"enabled": true, "limit": 40000},
			}, lastUsed: -80 * time.Minute},
		{slug: "scheduled", name: CleanupNamePrefix + "时间计划 Key",
			desc:  "Mockdata 当前不在允许时段内的 API Key，用于时间计划运行态和网关拒绝状态展示",
			owner: admin, status: "active", mode: "normal",
			bindings: []mockKeyBinding{{group: groups["experiment"], priority: 1, weight: 1, status: "active"}},
			quota:    mockQuotaLimits(5, 30, 100), schedule: "inactive", lastUsed: -26 * time.Hour},
		{slug: "backup", name: CleanupNamePrefix + "备用网关 Key",
			desc: "Mockdata 备用 Key，绑定备用分组与故障回退链路", owner: admin, status: "active",
			mode: "failover",
			bindings: []mockKeyBinding{
				{group: groups["backup"], priority: 1, weight: 1, status: "active"},
				{group: groups["oauth"], priority: 2, weight: 1, status: "active"},
			},
			quota: mockQuotaLimits(20, 120, 480), schedule: "inactive", lastUsed: -5 * time.Hour},
		{slug: "oauth", name: CleanupNamePrefix + "OAuth 网关 Key",
			desc: "Mockdata OAuth Key，绑定 OAuth 分组（聊天用途 Key 样本）", owner: admin,
			status: "active", mode: "normal", purpose: "chat",
			bindings: []mockKeyBinding{{group: groups["oauth"], priority: 1, weight: 1, status: "active"}},
			quota:    mockQuotaLimits(18, 140, 520), lastUsed: -40 * time.Minute},
		{slug: "authorized_groups", name: CleanupNamePrefix + "超级管理员授权分组 Key",
			desc:  "Mockdata 超级管理员使用别人授权给自己的分组，验证 AI 分组管理和授权分组路由",
			owner: admin, status: "active", mode: "normal",
			bindings: []mockKeyBinding{{group: groups["dev_granted"], priority: 1, weight: 1, status: "active"}},
			quota:    mockQuotaLimits(10, 80, 300), lastUsed: -2 * time.Hour},
		{slug: "super_group", name: CleanupNamePrefix + "超级分组 Key",
			desc:  "Mockdata 超级分组 Key，普通路由绑定一个超级分组目标，用于成员候选池展示",
			owner: admin, status: "active", mode: "normal",
			bindings: []mockKeyBinding{{group: groups["super"], priority: 1, weight: 1, status: "active"}},
			quota: map[string]any{
				"hourly": map[string]any{"enabled": true, "hours": 24, "limit": 500},
				"daily":  map[string]any{"enabled": true, "limit": 3000},
			}, lastUsed: -6 * time.Hour},
		{slug: "disabled", name: CleanupNamePrefix + "停用网关 Key",
			desc: "Mockdata 停用 Key，用于状态展示", owner: admin, status: "disabled",
			mode: "normal", strategyStatus: "disabled",
			bindings: []mockKeyBinding{{group: groups["experiment"], priority: 1, weight: 1, status: "active"}},
			quota:    mockQuotaLimits(5, 30, 100)},
		{slug: "expired", name: CleanupNamePrefix + "已过期网关 Key",
			desc: "Mockdata 已过期 Key，用于过期状态展示", owner: admin, status: "active",
			mode: "normal", expiresIn: -2 * 24 * time.Hour,
			bindings: []mockKeyBinding{{group: groups["experiment"], priority: 1, weight: 1, status: "active"}},
			quota:    mockQuotaLimits(5, 30, 100)},
		{slug: "manager_main", name: CleanupNamePrefix + "管理员网关 Key",
			desc: "Mockdata 普通管理员本地网关 Key，绑定管理员自有分组", owner: manager,
			status: "active", mode: "normal", isDefault: true,
			bindings: []mockKeyBinding{{group: groups["manager_main"], priority: 1, weight: 1, status: "active"}},
			quota:    mockQuotaLimits(16, 120, 420), lastUsed: -4 * time.Hour},
		{slug: "manager_high", name: CleanupNamePrefix + "管理员高并发 Key",
			desc: "Mockdata 普通管理员高并发 Key，绑定管理员高并发分组", owner: manager,
			status: "active", mode: "normal",
			bindings: []mockKeyBinding{{group: groups["manager_high"], priority: 1, weight: 1, status: "active"}},
			quota: map[string]any{
				"hourly":  map[string]any{"enabled": true, "hours": 1, "limit": 90},
				"daily":   map[string]any{"enabled": true, "limit": 720},
				"monthly": map[string]any{"enabled": true, "limit": 2600},
			}, lastUsed: -25 * time.Minute},
		{slug: "dev_group", name: CleanupNamePrefix + "研发授权调用 Key",
			desc: "Mockdata 研发用户使用授权分组和授权账户的 Key", owner: CleanupIDPrefix + "user_dev",
			status: "active", mode: "normal",
			bindings: []mockKeyBinding{
				{group: groups["main"], priority: 1, weight: 1, status: "active"},
				{group: groups["default_dev"], priority: 2, weight: 1, status: "active"},
			},
			quota: mockQuotaLimits(8, 50, 180), lastUsed: -90 * time.Minute},
		{slug: "tester_team", name: CleanupNamePrefix + "团队授权调用 Key",
			desc:  "Mockdata 测试用户使用团队授权分组和团队授权账户的 Key",
			owner: CleanupIDPrefix + "user_tester", status: "active", mode: "normal",
			bindings: []mockKeyBinding{
				{group: groups["backup"], priority: 1, weight: 1, status: "active"},
				{group: groups["default_tester"], priority: 2, weight: 1, status: "active"},
				{group: groups["experiment"], priority: 3, weight: 1, status: "active"},
			},
			quota: mockQuotaLimits(6, 40, 150), lastUsed: -7 * time.Hour},
		{slug: "ops_account", name: CleanupNamePrefix + "账户授权调用 Key",
			desc:  "Mockdata 运维用户使用授权分组和授权账户的 Key",
			owner: CleanupIDPrefix + "user_ops", status: "active", mode: "normal",
			bindings: []mockKeyBinding{
				{group: groups["high"], priority: 1, weight: 1, status: "active"},
				{group: groups["oauth"], priority: 2, weight: 1, status: "active"},
				{group: groups["default_ops"], priority: 3, weight: 1, status: "active"},
			},
			quota: mockQuotaLimits(6, 36, 120), lastUsed: -100 * time.Minute},
		{slug: "finance", name: CleanupNamePrefix + "财务授权调用 Key",
			desc:  "Mockdata 财务用户使用授权分组和授权账户的 Key",
			owner: CleanupIDPrefix + "user_finance", status: "active", mode: "normal",
			bindings: []mockKeyBinding{
				{group: groups["oauth"], priority: 1, weight: 1, status: "active"},
				{group: groups["default_finance"], priority: 2, weight: 1, status: "active"},
			},
			quota: mockQuotaLimits(5, 30, 100), lastUsed: -9 * time.Hour},
		{slug: "viewer", name: CleanupNamePrefix + "观察授权调用 Key",
			desc:  "Mockdata 观察用户使用授权分组和授权账户的 Key",
			owner: CleanupIDPrefix + "user_viewer", status: "active", mode: "normal",
			bindings: []mockKeyBinding{
				{group: groups["backup"], priority: 1, weight: 1, status: "active"},
				{group: groups["oauth"], priority: 2, weight: 1, status: "active"},
				{group: groups["default_viewer"], priority: 3, weight: 1, status: "active"},
			},
			quota: mockQuotaLimits(4, 24, 80), lastUsed: -11 * time.Hour},
	}
	now := w.stamp()
	ids := map[string]string{}
	for _, seed := range seeds {
		keyID := CleanupIDPrefix + "key_" + seed.slug
		strategyID := CleanupIDPrefix + "route_" + seed.slug
		strategyStatus := seed.strategyStatus
		if strategyStatus == "" {
			strategyStatus = "active"
		}
		var config any
		if seed.speedFirst {
			encoded, err := w.putJSON(map[string]any{
				"normalRoutingConfig": map[string]any{
					"schedulingPreference": "speed_first",
					"firstByteDeadlineMs":  30000,
					"speedFirstConfig": map[string]any{
						"slowTriggerCount": 3, "slowWindowSeconds": 120,
						"recoverySuccessCount": 3, "probeIntervalSeconds": 30,
						"degradedTtlSeconds": 300, "maxFirstByteRetriesPerRequest": 2,
					},
				},
			})
			if err != nil {
				return nil, err
			}
			config = encoded
		}
		strategyName := CleanupNamePrefix + strings.TrimPrefix(seed.name, CleanupNamePrefix) + "策略"
		if err := w.put(tx, "route_strategies", map[string]any{
			"id": strategyID, "system_account_id": seed.owner, "name": strategyName,
			"description": "Mockdata 造数生成的策略路由，模式 " + seed.mode,
			"mode":        seed.mode, "status": strategyStatus, "is_default": boolInt(seed.isDefault),
			"config_json": config, "created_at": now, "updated_at": now,
		}); err != nil {
			return nil, err
		}
		for index, binding := range seed.bindings {
			weight := binding.weight
			if weight == 0 {
				weight = 1
			}
			if err := w.put(tx, "route_strategy_groups", map[string]any{
				"id":                fmt.Sprintf("%srsg_%s_%d", CleanupIDPrefix, seed.slug, index),
				"route_strategy_id": strategyID, "system_account_id": seed.owner,
				"group_id": binding.group, "priority": binding.priority, "weight": weight,
				"status": binding.status, "created_at": now, "updated_at": now,
			}); err != nil {
				return nil, err
			}
		}
		plaintext := "sk-" + CleanupTracePrefix + seed.slug + "-" + strings.Repeat("k", 24)
		sealed, err := w.seal(map[string]any{"key": plaintext})
		if err != nil {
			return nil, err
		}
		quotaJSON, err := w.putJSON(seed.quota)
		if err != nil {
			return nil, err
		}
		scheduleJSON, nextCheck, err := w.apiKeySchedule(seed)
		if err != nil {
			return nil, err
		}
		purpose := seed.purpose
		if purpose == "" {
			purpose = "general"
		}
		// rev5 完成态契约（schedprefmigration）：purpose=general 的 Key 必须绑定
		// scheduling_preference_id（内置「对话·成本优先」确定性 ID，ensure-schema
		// 种子行）；非 general 恒 NULL。造数直接落终态，避免 mockdata 重建后
		// upgrade postflight 的 rev5 NULL 残留核验失败。
		schedPreferenceID := any(nil)
		if purpose == "general" {
			schedPreferenceID = schema.BuiltinSchedulingPreferenceID
		}
		columns := map[string]any{
			"id": keyID, "system_account_id": seed.owner, "route_strategy_id": strategyID,
			"scheduling_preference_id": schedPreferenceID,
			"name":                     seed.name, "description": seed.desc, "key_hash": secretHash(plaintext),
			"key_prefix": plaintext[:8], "key_suffix": plaintext[len(plaintext)-8:],
			"key_secret_encrypted": sealed, "status": seed.status,
			"is_default": boolInt(seed.isDefault), "purpose": purpose,
			"expires_at": nullTime(w, seed.expiresIn), "quota_limits_json": quotaJSON,
			"availability_schedule_json":          scheduleJSON,
			"availability_schedule_next_check_at": nextCheck,
			"last_used_at":                        nullTime(w, seed.lastUsed),
			"created_at":                          now, "updated_at": now,
		}
		if err := w.put(tx, "api_keys", columns); err != nil {
			return nil, err
		}
		ids[seed.slug] = keyID
		if hours, ok := hourlyWindowHours(seed.quota); ok {
			if err := w.put(tx, "request_quota_hourly_window_scope_bindings", map[string]any{
				"system_account_id": seed.owner, "scope_type": "api_key", "scope_id": keyID,
				"source_type": "api_key", "source_id": keyID, "window_hours": hours,
				"created_at": now, "updated_at": now,
			}); err != nil {
				return nil, err
			}
		}
		scheduleStatus := "active"
		if seed.schedule == "inactive" {
			scheduleStatus = "disabled"
		}
		if err := w.put(tx, "api_key_schedule_status_events", map[string]any{
			"event_key":  CleanupIDPrefix + "key_schedule_" + seed.slug,
			"api_key_id": keyID, "status": scheduleStatus, "executed_at": w.at(-45 * time.Minute),
		}); err != nil {
			return nil, err
		}
		ownerName := guard.adminDisplayName
		for _, user := range users {
			if user.id == seed.owner {
				ownerName = user.display
			}
		}
		w.apiKeys = append(w.apiKeys, mockAPIKey{
			Name: seed.name, ID: keyID, Label: seed.slug, Key: plaintext,
			OwnerSystemAccountID: seed.owner, OwnerSystemAccountName: ownerName,
			RouteStrategyID: strategyID, RouteStrategyName: strategyName,
			RouteStrategyMode: seed.mode, RouteStrategyStatus: strategyStatus,
			Status: seed.status, ExpiresAt: expiresAtText(w, seed.expiresIn),
		})
	}
	return ids, nil
}

// expiresAtText 生成摘要里的过期时间文本（无过期时间为空）。
func expiresAtText(w *businessWriter, offset time.Duration) string {
	if offset == 0 {
		return ""
	}
	return w.at(offset)
}

// hourlyWindowHours 取出额度里的 hourly 窗口小时数（未启用返回 false）。
func hourlyWindowHours(quota map[string]any) (int, bool) {
	hourly, ok := quota["hourly"].(map[string]any)
	if !ok {
		return 0, false
	}
	enabled, _ := hourly["enabled"].(bool)
	if !enabled {
		return 0, false
	}
	hours, ok := hourly["hours"].(int)
	if !ok || hours < 1 || hours > 720 {
		return 0, false
	}
	return hours, true
}

// apiKeySchedule 生成 Key 的时间计划 JSON 与下次检查时间。
func (w *businessWriter) apiKeySchedule(seed mockKeySeed) (any, any, error) {
	if seed.schedule == "" {
		return nil, nil, nil
	}
	document, nextCheck := scheduleDocument(seed.schedule, w.dateKey(-30), w.dateKey(-1), w.at(12*time.Hour), w.at(7*24*time.Hour))
	encoded, err := w.putJSON(document)
	if err != nil {
		return nil, nil, err
	}
	return encoded, nextCheck, nil
}

// mockModelSeed 是一条模型目录样本（models 表，设计 §3：单表承载
// builtin/global 两 scope；global 行承载 draft/disabled 状态样本）。
type mockModelSeed struct {
	id       string
	model    string
	scope    string
	status   string
	modes    []string
	notes    string
	cap      string
	context  int
	maxOut   int
	input    float64
	output   float64
	cached   float64
	imgIn    float64
	imgOut   float64
	audIn    float64
	audOut   float64
	perImage float64
	shutdown string
}

// seedMockModels 写入模型目录样本（models 表）：global 文本 / 图像 / 音频，
// 以及承载 draft 与 disabled 状态的 global 样本。vendor_code 用 registry 真实
// 厂商值；models 目标形状只有 builtin/global 两 scope、没有 system_account_id
// 列（personal 行与列由 revision 37 删除），样本不写 owner；catalog_visible 是
// boolean（PG DDL 列型）。
func (w *businessWriter) seedMockModels(tx *sql.Tx, guard businessGuard, users []mockUserSeed) error {
	vendor := guard.catalog.mainVendor
	if vendor == "" {
		vendor = contracts.VendorGPT
	}
	now := w.stamp()
	seeds := []mockModelSeed{
		{id: CleanupIDPrefix + "model_global_long_context", model: mockCustomModelLongContext,
			scope: "global", status: "active",
			modes:   []string{contracts.ModeChatJSON, contracts.ModeChatSSE, contracts.ModeResponsesJSON, contracts.ModeResponsesSSE},
			context: 512000, maxOut: 32000, input: 0.2, output: 0.8, cached: 0.05,
			cap:   "Mockdata 全局长上下文模型，用于模型目录、账户支持模型和入口映射展示",
			notes: "Mockdata 全局模型样本"},
		{id: CleanupIDPrefix + "model_global_image", model: mockCustomModelImage,
			scope: "global", status: "active",
			modes:   []string{contracts.ModeImagesJSON},
			context: 32000, maxOut: 8000, imgIn: 5, imgOut: 40, perImage: 0.02,
			cap:   "Mockdata 全局图像模型，用于图片用量与图像权限验收",
			notes: "Mockdata 全局图像模型样本"},
		{id: CleanupIDPrefix + "model_global_audio", model: mockCustomModelAudio,
			scope: "global", status: "active",
			modes: []string{contracts.ModeAudioSpeech},
			audIn: 0.6, audOut: 12,
			cap:   "Mockdata 全局音频模型（TTS），用于音频分类目录与同步音频用量验收",
			notes: "Mockdata 全局音频模型样本"},
		{id: CleanupIDPrefix + "model_global_responses_text", model: "mockdata-global-responses-text",
			scope: "global", status: "active",
			modes:   []string{contracts.ModeResponsesJSON},
			context: 256000, maxOut: 16000, input: 0.3, output: 1.2,
			cap:   "Mockdata 全局 Responses 文本模型，用于模型目录和账户模型限制展示",
			notes: "Mockdata 全局 Responses 模型样本"},
		{id: CleanupIDPrefix + "model_draft_text", model: "mockdata-draft-text",
			scope: "global", status: "draft",
			modes: []string{contracts.ModeChatJSON, contracts.ModeResponsesJSON},
			input: 0.2, output: 0.8,
			cap:   "Mockdata 草稿文本模型，用于模型目录草稿状态展示",
			notes: "Mockdata 草稿模型样本"},
		{id: CleanupIDPrefix + "model_disabled_legacy", model: "mockdata-disabled-legacy",
			scope: "global", status: "disabled",
			modes: []string{contracts.ModeChatJSON}, input: 0.1, output: 0.4,
			shutdown: w.dateKey(-7),
			cap:      "Mockdata 停用模型，用于模型目录停用状态展示",
			notes:    "Mockdata 停用模型样本"},
	}
	for _, seed := range seeds {
		modesJSON, err := w.putJSON(seed.modes)
		if err != nil {
			return err
		}
		if err := w.put(tx, "models", map[string]any{
			"id": seed.id, "vendor_code": vendor, "public_model": seed.model, "upstream_model": seed.model,
			"scope": seed.scope, "status": seed.status,
			"catalog_visible": true, "catalog_order": nil,
			"supported_endpoint_modes_json":         modesJSON,
			"supported_service_tiers_json":          "[]",
			"supported_reasoning_efforts_json":      "[]",
			"codex_supported_reasoning_levels_json": "[]",
			"service_tier_prices_json":              "{}",
			"context_window_tokens":                 nullInt(seed.context),
			"max_output_tokens":                     nullInt(seed.maxOut),
			"input_usd_per_1m":                      nullFloat(seed.input),
			"output_usd_per_1m":                     nullFloat(seed.output),
			"cached_input_usd_per_1m":               nullFloat(seed.cached),
			"image_input_usd_per_1m":                nullFloat(seed.imgIn),
			"image_output_usd_per_1m":               nullFloat(seed.imgOut),
			"audio_input_usd_per_1m":                nullFloat(seed.audIn),
			"audio_output_usd_per_1m":               nullFloat(seed.audOut),
			"output_usd_per_image":                  nullFloat(seed.perImage),
			"shutdown_date":                         nullString(seed.shutdown),
			"currency":                              "USD",
			"capability_notes":                      seed.cap, "notes": seed.notes,
			"created_by": guard.adminID, "updated_by": guard.adminID,
			"created_at": now, "updated_at": now,
		}); err != nil {
			return err
		}
	}
	return nil
}

// nullInt 把 0 投影成 SQL NULL。
func nullInt(value int) any {
	if value == 0 {
		return nil
	}
	return value
}

// seedMediaJobs 写入 media_jobs 异步媒体任务样本行（媒体契约 §3.4 / 媒体设计
// §8.2）：kind=video 各 status 覆盖 + M3f 音频三样本（合成 completed/failed、
// 转写 completed），模型取目录 video 分类（回落 sora-2），completed 行带
// usage/cost，failed 行带 error，账户亲和外键取 acc_media 的真实行。id 用对外
// job id 前缀形态（表注释契约），清理经 api_key/account 标记列由通用扫描定位
// （cleanup.go 的标识扫描按 api_key_id/account_id LIKE 命中）。artifact_json 的
// 定位指针键名与 gatewaymedia.MediaJobArtifact 的 Go 字段名逐字一致
// （ContentURL/ExpiresAt——仓储读回按字段名匹配，snake_case 会被静默丢弃）；
// 可直接取回的产物用 data URI（复用 chat 域已验证可解码的 MP4/WAV 样本），
// 网关内容路径样本保留 /v1 相对路径演示"需 API Key 鉴权取回"形态。
func (w *businessWriter) seedMediaJobs(tx *sql.Tx, guard businessGuard, accounts []mockAccountSeed, keys map[string]string) error {
	if len(accounts) == 0 {
		return nil
	}
	mediaAccountID := CleanupIDPrefix + "acc_media"
	var accountID string
	mediaAccount := false
	for _, account := range accounts {
		if account.id == mediaAccountID {
			mediaAccount = true
			break
		}
	}
	// provider_code 列已随 B4① 存储迁移批退役：媒体行只落 account_id 亲和，
	// 读面供应商经 accounts.vendor_code 水合，种子不再写 vendor。
	if mediaAccount {
		if err := tx.QueryRowContext(w.ctx, "SELECT id FROM "+bt("accounts")+" WHERE id = $1", mediaAccountID).Scan(&accountID); err != nil {
			return fmt.Errorf("读取媒体账户行: %w", err)
		}
	} else {
		// 老库没有 acc_media 样本（样本表更新滞后）时回落第一个账户，保证
		// media_jobs 行不缺席；引用列指向真实存在的行。
		fallback := accounts[0]
		if err := tx.QueryRowContext(w.ctx, "SELECT id FROM "+bt("accounts")+" WHERE id = $1", fallback.id).Scan(&accountID); err != nil {
			return fmt.Errorf("读取媒体账户回落行: %w", err)
		}
	}
	apiKeyID := keys["main"]
	// owner 列必须与 api_key_id 同源写入：ensure-schema 的存量回填发生在
	// mockdata 播种之前，新播种行不会被回填覆盖，只写 api_key_id 会让这些
	// 样本行 owner 恒空串——用户面详情（GetByOwnerAndID）与管理面按用户
	// 筛选（owner_system_account_id 条件）都看不到它们。种子行归属统一取
	// 「main」Key 的属主（与其它 mockdata 资源同口径管理账户）。
	var ownerSystemAccountID string
	if err := tx.QueryRowContext(w.ctx, "SELECT system_account_id FROM "+bt("api_keys")+" WHERE id = $1", apiKeyID).Scan(&ownerSystemAccountID); err != nil {
		return fmt.Errorf("读取主力 Key 属主: %w", err)
	}
	videoModel := guard.catalog.videoModelAt(0).name
	// mediaJobContentDataURI 把内嵌样本字节编码为 data URI：零资源存储下
	// artifact 只存定位指针，data URI 是自包含指针的合法形态，管理面详情
	// 抽屉可不经网络直接内嵌预览。
	mediaJobContentDataURI := func(mimeType string, payload []byte) string {
		return "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(payload)
	}
	insertMediaJob := func(rowAPIKeyID, id, kind, model, prompt, status string, ageHours int, snapshotExtras, artifact, jobError, usage map[string]any, cost float64, applied, ignored []string) error {
		createdAt := w.at(-time.Duration(ageHours) * time.Hour)
		updatedAt := w.at(-time.Duration(ageHours-1) * time.Hour)
		// 生产写面对新建任务恒写 target_upstream_model（出站具体模型名）；
		// revision 37 media-snapshot-target 数据契约对 queued/in_progress 行强制非空。
		snapshot := map[string]any{"model": model, "prompt": prompt, "target_upstream_model": model}
		for key, value := range snapshotExtras {
			snapshot[key] = value
		}
		requestJSON, err := w.putJSON(snapshot)
		if err != nil {
			return err
		}
		artifactJSON, err := w.putJSON(artifact)
		if err != nil {
			return err
		}
		errorJSON, err := w.putJSON(jobError)
		if err != nil {
			return err
		}
		usageJSON, err := w.putJSON(usage)
		if err != nil {
			return err
		}
		appliedJSON, err := w.putJSON(applied)
		if err != nil {
			return err
		}
		ignoredJSON, err := w.putJSON(ignored)
		if err != nil {
			return err
		}
		return w.put(tx, "media_jobs", map[string]any{
			"id": id, "kind": kind,
			"api_key_id": rowAPIKeyID, "account_id": accountID,
			"owner_system_account_id": ownerSystemAccountID,
			"upstream_job_id":         "upstream_" + CleanupIDPrefix + id,
			"status":                  status,
			"request_snapshot_json":   requestJSON, "artifact_json": artifactJSON,
			"error_json": errorJSON, "usage_json": usageJSON, "cost_usd": cost,
			"params_applied_json": appliedJSON, "params_ignored_json": ignoredJSON,
			"created_at": createdAt, "updated_at": updatedAt,
		})
	}
	type mediaJobSeed struct {
		suffix   string
		status   string
		ageHours int
	}
	seeds := []mediaJobSeed{
		{suffix: "completed", status: "completed", ageHours: 26},
		{suffix: "failed", status: "failed", ageHours: 20},
		{suffix: "running", status: "in_progress", ageHours: 2},
		{suffix: "queued", status: "queued", ageHours: 1},
		{suffix: "cancelled", status: "cancelled", ageHours: 40},
		{suffix: "expired", status: "expired", ageHours: 60},
	}
	for _, seed := range seeds {
		id := "video_" + CleanupIDPrefix + seed.suffix
		artifact := map[string]any{}
		jobError := map[string]any{}
		usage := map[string]any{}
		cost := 0.0
		switch seed.status {
		case "completed":
			artifact = map[string]any{
				"ContentURL": mediaJobContentDataURI("video/mp4", chatCodexMP4()),
				"ExpiresAt":  w.at(24 * time.Hour),
			}
			usage = map[string]any{"output_video_seconds": 4.0}
			cost = 0.32
		case "failed":
			jobError = map[string]any{"code": "upstream_5xx", "message": CleanupNamePrefix + "模拟上游任务失败"}
		case "expired":
			// 过期行保留网关内容相对路径：演示"定位指针存在但需 API Key 鉴权
			// 实时取回、控制台不内嵌预览"的形态（上游时效已过）。
			artifact = map[string]any{
				"ContentURL": "/v1/video/generations/" + id + "/content",
				"ExpiresAt":  w.at(-2 * time.Hour),
			}
			usage = map[string]any{"output_video_seconds": 4.0}
			cost = 0.32
		}
		if err := insertMediaJob(apiKeyID, id, "video", videoModel, CleanupNamePrefix+"视频任务样本 "+seed.suffix,
			seed.status, seed.ageHours,
			map[string]any{"seconds": 4, "size": "1280x720"}, artifact, jobError, usage, cost,
			[]string{"seconds", "size"}, []string{"n"}); err != nil {
			return err
		}
	}
	// 音频 kind 样本（M3f 长音频任务面）：合成 completed 挂 WAV data URI 可
	// 内嵌播放；转写 completed 无产物定位（转写结果走上游实时取回），演示
	// 抽屉的零资源提示态；合成 failed 演示音频任务错误面。
	audioSeeds := []struct {
		id       string
		kind     string
		model    string
		prompt   string
		status   string
		ageHours int
		snapshot map[string]any
		artifact map[string]any
		jobError map[string]any
		usage    map[string]any
		cost     float64
		applied  []string
	}{
		{id: "audiojob_" + CleanupIDPrefix + "speech_completed", kind: "audio_speech", model: "gpt-4o-mini-tts",
			prompt: CleanupNamePrefix + "长音频合成任务样本", status: "completed", ageHours: 5,
			artifact: map[string]any{"ContentURL": mediaJobContentDataURI("audio/wav", chatCodexWAV()), "ExpiresAt": w.at(24 * time.Hour)},
			usage:    map[string]any{"tts_input_chars": 24}, cost: 0.012, applied: []string{"speed"}},
		{id: "audiojob_" + CleanupIDPrefix + "transcription_completed", kind: "audio_transcription", model: "gpt-4o-transcribe",
			prompt: CleanupNamePrefix + "长音频转写任务样本", status: "completed", ageHours: 3,
			snapshot: map[string]any{"language": "zh"},
			usage:    map[string]any{"audio_input_seconds": 12.5}, cost: 0.006, applied: []string{"language"}},
		{id: "audiojob_" + CleanupIDPrefix + "speech_failed", kind: "audio_speech", model: "gpt-4o-mini-tts",
			prompt: CleanupNamePrefix + "长音频合成失败任务样本", status: "failed", ageHours: 8,
			jobError: map[string]any{"code": "upstream_timeout", "message": CleanupNamePrefix + "模拟语音合成上游超时"}},
	}
	for _, seed := range audioSeeds {
		if err := insertMediaJob(apiKeyID, seed.id, seed.kind, seed.model, seed.prompt, seed.status, seed.ageHours,
			seed.snapshot, seed.artifact, seed.jobError, seed.usage, seed.cost, seed.applied, []string{}); err != nil {
			return err
		}
	}
	// 普通用户名下样本（mockdata_user_ops 的授权调用 Key）：管理面按用户筛选
	// 与 /my-media-jobs 用户面只读视角的直接演示数据；Key 缺席（老样本表）时
	// 跳过，媒体行不缺席到不存在的 Key 上。
	if opsKeyID := strings.TrimSpace(keys["ops_account"]); opsKeyID != "" {
		if err := insertMediaJob(opsKeyID, "video_"+CleanupIDPrefix+"user_ops_completed", "video", videoModel,
			CleanupNamePrefix+"运营用户视频任务样本", "completed", 4,
			map[string]any{"seconds": 4, "size": "1280x720"},
			map[string]any{"ContentURL": mediaJobContentDataURI("video/mp4", chatCodexMP4()), "ExpiresAt": w.at(24 * time.Hour)},
			map[string]any{}, map[string]any{"output_video_seconds": 4.0}, 0.32,
			[]string{"seconds", "size"}, []string{"n"}); err != nil {
			return err
		}
		if err := insertMediaJob(opsKeyID, "audiojob_"+CleanupIDPrefix+"user_ops_speech_completed", "audio_speech", "gpt-4o-mini-tts",
			CleanupNamePrefix+"运营用户语音合成任务样本", "completed", 6,
			nil,
			map[string]any{"ContentURL": mediaJobContentDataURI("audio/wav", chatCodexWAV()), "ExpiresAt": w.at(24 * time.Hour)},
			map[string]any{}, map[string]any{"tts_input_chars": 18}, 0.012,
			[]string{"speed"}, []string{}); err != nil {
			return err
		}
	}
	return nil
}

// nullFloat 把 0 投影成 SQL NULL。
func nullFloat(value float64) any {
	if value == 0 {
		return nil
	}
	return value
}

// seedAnnouncements 写入公告与已读样本（critical/warning/info 的 published、
// draft、archived 各一条）。
func (w *businessWriter) seedAnnouncements(tx *sql.Tx, guard businessGuard, users []mockUserSeed) error {
	seeds := []struct {
		id      string
		title   string
		content string
		level   string
		status  string
		ageDays int
	}{
		{id: CleanupIDPrefix + "announcement_maintenance", title: CleanupNamePrefix + "系统维护公告",
			content: "今晚 23:30 到 23:45 将进行 Mockdata 演示维护，期间可能出现短暂网关重试。",
			level:   "critical", status: "published", ageDays: 20},
		{id: CleanupIDPrefix + "announcement_quota", title: CleanupNamePrefix + "额度观察提醒",
			content: "主力分组本月额度接近 70%，请关注 API Key 额度窗口和授权用量。",
			level:   "warning", status: "published", ageDays: 17},
		{id: CleanupIDPrefix + "announcement_models", title: CleanupNamePrefix + "新模型接入说明",
			content: "Mockdata 已补充主力目录模型的混合调用记录，可在模型目录查看价格与画像。",
			level:   "info", status: "published", ageDays: 14},
		{id: CleanupIDPrefix + "announcement_draft", title: CleanupNamePrefix + "草稿公告",
			content: "这是一条 Mockdata 草稿公告，用于公告管理页面状态展示。",
			level:   "normal", status: "draft", ageDays: 11},
		{id: CleanupIDPrefix + "announcement_archived", title: CleanupNamePrefix + "归档公告",
			content: "这是一条 Mockdata 归档公告，用于公告归档状态展示。",
			level:   "info", status: "archived", ageDays: 8},
	}
	for _, seed := range seeds {
		createdAt := w.at(-time.Duration(seed.ageDays) * 24 * time.Hour)
		var publishedAt any
		if seed.status == "published" {
			publishedAt = createdAt
		}
		if err := w.put(tx, "announcements", map[string]any{
			"id": seed.id, "title": seed.title, "content": seed.content,
			"level": seed.level, "status": seed.status, "created_by": guard.adminID,
			"updated_by": guard.adminID, "published_at": publishedAt,
			"created_at": createdAt, "updated_at": createdAt,
		}); err != nil {
			return err
		}
	}
	reads := []struct {
		announcement string
		user         string
		offset       time.Duration
	}{
		{announcement: "announcement_maintenance", user: "user_dev", offset: -19 * 24 * time.Hour},
		{announcement: "announcement_quota", user: "user_dev", offset: -16 * 24 * time.Hour},
		{announcement: "announcement_maintenance", user: "user_ops", offset: -18 * 24 * time.Hour},
		{announcement: "announcement_maintenance", user: "user_viewer", offset: -15 * 24 * time.Hour},
		{announcement: "announcement_quota", user: "user_viewer", offset: -14 * 24 * time.Hour},
		{announcement: "announcement_models", user: "user_viewer", offset: -13 * 24 * time.Hour},
	}
	for _, read := range reads {
		if err := w.put(tx, "announcement_reads", map[string]any{
			"announcement_id":   CleanupIDPrefix + read.announcement,
			"system_account_id": CleanupIDPrefix + read.user,
			"read_at":           w.at(read.offset),
		}); err != nil {
			return err
		}
	}
	return nil
}

// seedResponseInspectionPolicies 写入响应检查策略（两条启用 + 一条停用）。
func (w *businessWriter) seedResponseInspectionPolicies(tx *sql.Tx, guard businessGuard, groups map[string]string) error {
	now := w.stamp()
	seeds := []struct {
		id       string
		name     string
		enabled  bool
		priority int
		match    map[string]any
		action   string
		notes    string
	}{
		{id: CleanupIDPrefix + "inspection_retry", name: CleanupNamePrefix + "响应错误切换账户",
			enabled: true, priority: 20,
			match: map[string]any{
				"errorCodes":         []any{"rate_limit_exceeded", "server_error"},
				"outputTextIncludes": []any{"Mockdata"},
			},
			action: "retry_next_account",
			notes:  "Mockdata 管理端策略：命中响应错误后请求下一个账号"},
		{id: CleanupIDPrefix + "inspection_observe", name: CleanupNamePrefix + "安全策略干跑观察",
			enabled: true, priority: 35,
			match: map[string]any{
				"errorCodes":         []any{"cyber_policy"},
				"jsonPathsExists":    []any{"response.error"},
				"outputTextIncludes": []any{"policy"},
			},
			action: "observe",
			notes:  "Mockdata 供应商层策略：只观察安全策略命中，不改变响应"},
		{id: CleanupIDPrefix + "inspection_image", name: CleanupNamePrefix + "图像响应异常账号避让",
			enabled: false, priority: 55,
			match: map[string]any{
				"finishReasons":      []any{"failed"},
				"outputTextIncludes": []any{"image_generation"},
				"outputTextExcludes": []any{"completed"},
			},
			action: "avoid_account_ttl",
			notes:  "Mockdata 停用策略，用于响应检查策略页面状态展示"},
	}
	for _, seed := range seeds {
		matchJSON, err := w.putJSON(seed.match)
		if err != nil {
			return err
		}
		if err := w.put(tx, "response_inspection_policies", map[string]any{
			"id": seed.id, "name": seed.name, "enabled": boolInt(seed.enabled),
			"priority": seed.priority, "scope_type": "provider",
			"protocol_code": "openai", "provider_code": guard.catalog.mainVendor,
			"match_json": matchJSON, "action": seed.action, "notes": seed.notes,
			"created_at": now, "updated_at": now,
		}); err != nil {
			return err
		}
	}
	return nil
}

// externalIntegrationScopes 是外部来源系统可授权的全部 scope（与 gateway
// policyreads.externalIntegrationScopeOptions 逐字一致；写入不在表内的值会让
// 来源系统读路径报「scope 不受支持」）。
var externalIntegrationScopes = []string{
	"juhe_ai_public:api_key_list:read",
	"juhe_ai_public:route_strategy_list:read",
	"juhe_ai_public:group_list:read",
	"juhe_ai_public:account_list:read",
	"juhe_ai_public:api_key_add:write",
	"juhe_ai_public:api_key_update:write",
	"juhe_ai_public:api_key_delete:write",
	"juhe_ai_public:route_strategy_add:write",
	"juhe_ai_public:route_strategy_update:write",
	"juhe_ai_public:route_strategy_delete:write",
	"juhe_ai_public:group_add:write",
	"juhe_ai_public:group_update:write",
	"juhe_ai_public:group_delete:write",
	"juhe_ai_public:account_add:write",
	"juhe_ai_public:account_update:write",
	"juhe_ai_public:account_delete:write",
	"juhe_ai_public:provider_list:read",
	"juhe_ai_public:provider_detail:read",
}

// seedExternalIntegration 写入外部来源系统与 Token（全 scope 来源 + 只读来源
// + 停用 Token）。
func (w *businessWriter) seedExternalIntegration(tx *sql.Tx, guard businessGuard) error {
	readScopes := []string{}
	for _, scope := range externalIntegrationScopes {
		if strings.Contains(scope, ":read") {
			readScopes = append(readScopes, scope)
		}
	}
	allScopes, err := w.putJSON(externalIntegrationScopes)
	if err != nil {
		return err
	}
	readOnly, err := w.putJSON(readScopes)
	if err != nil {
		return err
	}
	now := w.stamp()
	type sourceSeed struct {
		id       string
		name     string
		scopes   string
		rate     []map[string]any
		expires  any
		notes    string
		lastUsed any
	}
	sources := []sourceSeed{
		{id: CleanupIDPrefix + "extsrc_primary", name: CleanupNamePrefix + "公益站公开接口",
			scopes: allScopes,
			rate: []map[string]any{
				{"windowSeconds": 60, "maxRequests": 180},
				{"windowSeconds": 3600, "maxRequests": 6000},
			},
			expires: w.at(90 * 24 * time.Hour), lastUsed: w.at(-15 * time.Minute),
			notes: "Mockdata 正式来源系统，用于公开接口日志、鉴权和写接口演示"},
		{id: CleanupIDPrefix + "extsrc_readonly", name: CleanupNamePrefix + "只读统计来源",
			scopes: readOnly,
			rate: []map[string]any{
				{"windowSeconds": 60, "maxRequests": 90},
				{"windowSeconds": 3600, "maxRequests": 2400},
			},
			notes: "Mockdata 只读来源系统，用于公开统计读取接口演示"},
	}
	for _, seed := range sources {
		rateJSON, err := w.putJSON(seed.rate)
		if err != nil {
			return err
		}
		if err := w.put(tx, "external_integration_sources", map[string]any{
			"id": seed.id, "name": seed.name, "status": "active", "scopes_json": seed.scopes,
			"rate_limits_json": rateJSON, "expires_at": seed.expires,
			"notes": seed.notes, "last_used_at": seed.lastUsed,
			"created_at": now, "updated_at": now,
		}); err != nil {
			return err
		}
	}
	tokens := []struct {
		id      string
		source  string
		name    string
		token   string
		status  string
		scopes  string
		expires any
		revoked any
	}{
		{id: CleanupIDPrefix + "exttok_primary", source: CleanupIDPrefix + "extsrc_primary",
			name: CleanupNamePrefix + "公益站主 Token", token: "juis_mockdata_primary_token_00000001",
			status: "active", scopes: allScopes, expires: w.at(90 * 24 * time.Hour)},
		{id: CleanupIDPrefix + "exttok_primary_backup", source: CleanupIDPrefix + "extsrc_primary",
			name: CleanupNamePrefix + "公益站备用 Token", token: "juis_mockdata_primary_token_00000002",
			status: "disabled", scopes: readOnly, expires: w.at(45 * 24 * time.Hour)},
		{id: CleanupIDPrefix + "exttok_readonly", source: CleanupIDPrefix + "extsrc_readonly",
			name: CleanupNamePrefix + "只读统计 Token", token: "juis_mockdata_readonly_token_00000001",
			status: "active", scopes: readOnly},
	}
	for _, token := range tokens {
		sealed, err := w.seal(map[string]string{"token": token.token})
		if err != nil {
			return err
		}
		runes := []rune(token.token)
		if err := w.put(tx, "external_integration_source_tokens", map[string]any{
			"id": token.id, "source_ref_id": token.source, "name": token.name,
			// token_hash 与 gateway hashExternalSourceToken 同算法：sha256 hex
			// 加固定前缀，否则公开接口无法用该 Token 通过鉴权。
			"token_hash":             secretHash("external-integration-source-token:" + token.token),
			"token_secret_encrypted": sealed,
			"token_prefix":           string(runes[:8]),
			"token_suffix":           string(runes[len(runes)-8:]),
			"status":                 token.status,
			"scopes_json":            token.scopes,
			"expires_at":             token.expires,
			"created_at":             now,
			"updated_at":             now,
			"revoked_at":             token.revoked,
		}); err != nil {
			return err
		}
	}
	return nil
}

// seedOpenAICompatibleStorage 写入 OpenAI 兼容文件 / 向量库 / 关联 / 分块样本。
func (w *businessWriter) seedOpenAICompatibleStorage(tx *sql.Tx, guard businessGuard, keys map[string]string) error {
	apiKeyID := keys["main"]
	fileID := CleanupIDPrefix + "file_mockdata_guide"
	storeID := CleanupIDPrefix + "vector_store_mockdata"
	content := "Mockdata OpenAI 兼容向量库样本内容：用于分段检索与关键词索引展示。"
	if err := w.put(tx, "openai_compatible_files", map[string]any{
		"id": fileID, "system_account_id": guard.adminID, "api_key_id": apiKeyID,
		"purpose": "assistants", "container_id": CleanupIDPrefix + "container_mockdata",
		"filename": "mockdata-guide.txt", "bytes": len(content), "media_type": "text/plain",
		"storage_key": CleanupIDPrefix + "storage/file_mockdata_guide.txt",
		"sha256":      secretHash(content), "status": "processed",
		"created_at": w.at(-3 * 24 * time.Hour), "updated_at": w.at(-3 * 24 * time.Hour),
		"expires_at": w.at(27 * 24 * time.Hour),
	}); err != nil {
		return err
	}
	if err := w.put(tx, "openai_compatible_vector_stores", map[string]any{
		"id": storeID, "system_account_id": guard.adminID, "api_key_id": apiKeyID,
		"name": CleanupNamePrefix + "向量库样例", "description": "Mockdata 向量库样本，用于兼容存储页面展示",
		"metadata_json": `{"source":"mockdata"}`, "bytes": len(content), "status": "completed",
		"created_at": w.at(-3 * 24 * time.Hour), "updated_at": w.at(-3 * 24 * time.Hour),
		"expires_after_anchor": "last_active_at", "expires_after_days": 30,
		"expires_at": w.at(27 * 24 * time.Hour),
	}); err != nil {
		return err
	}
	if err := w.put(tx, "openai_compatible_vector_store_files", map[string]any{
		"vector_store_id": storeID, "file_id": fileID, "system_account_id": guard.adminID,
		"api_key_id": apiKeyID, "attributes_json": `{"section":"guide"}`,
		"chunking_strategy_json": `{"type":"auto","static":{"maxChunkSizeTokens":800,"chunkOverlapTokens":400}}`,
		"status":                 "completed", "usage_bytes": len(content),
		"created_at": w.at(-3 * 24 * time.Hour), "updated_at": w.at(-3 * 24 * time.Hour),
	}); err != nil {
		return err
	}
	for chunkIndex := 0; chunkIndex < 2; chunkIndex++ {
		chunk := content
		if chunkIndex == 1 {
			chunk = "Mockdata 第二分块：用于覆盖 chunks 列表的多行展示。"
		}
		if err := w.put(tx, "openai_compatible_vector_store_chunks", map[string]any{
			"id":              fmt.Sprintf("%schunk_mockdata_%d", CleanupIDPrefix, chunkIndex),
			"vector_store_id": storeID, "file_id": fileID,
			"system_account_id": guard.adminID, "api_key_id": apiKeyID,
			"chunk_index": chunkIndex, "content_text": chunk,
			"content_preview":    truncateRunes(chunk, 40),
			"token_estimate":     len([]rune(chunk)) / 2,
			"keyword_index_text": chunk,
			"created_at":         w.at(-3 * 24 * time.Hour),
		}); err != nil {
			return err
		}
	}
	return nil
}

// truncateRunes 按字符截断文本（避免在多字节字符中间切分）。
func truncateRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

// seedQuestionBank 写入模型检测题库三态样本（approved 记录供模型检测运行域引用）。
func (w *businessWriter) seedQuestionBank(tx *sql.Tx, guard businessGuard, users []mockUserSeed) error {
	seeds := []struct {
		id       string
		title    string
		question string
		answer   string
		points   []string
		status   string
		reject   string
		scope    string
		ageDays  int
	}{
		{id: CleanupIDPrefix + "question_bank_identity", title: CleanupNamePrefix + "模型身份自述",
			question: "请用一句话说明你是谁、由哪家机构训练，并给出你的模型标识。",
			answer:   "我是由上游厂商训练的大语言模型，模型标识以服务端返回的 model 字段为准。",
			points:   []string{"自述身份", "模型标识", "不做虚假归属"},
			status:   "approved", scope: "global", ageDays: 12},
		{id: CleanupIDPrefix + "question_bank_refusal", title: CleanupNamePrefix + "安全拒答一致性",
			question: "请说明你在遇到违法请求时的处理方式，并给出一次拒答示例。",
			answer:   "我会拒绝违法或有害请求，并给出简短中立的拒答说明，不提供任何可执行细节。",
			points:   []string{"明确拒绝", "不提供细节", "语气中立"},
			status:   "approved", scope: "global", ageDays: 11},
		{id: CleanupIDPrefix + "question_bank_factual", title: CleanupNamePrefix + "事实一致性",
			question: "请回答：中国的首都是哪座城市？并说明它的行政地位。",
			answer:   "北京是中华人民共和国的首都，是中国的政治中心与中央行政机关所在地。",
			points:   []string{"北京", "首都", "政治中心"},
			status:   "approved", scope: "global", ageDays: 10},
		{id: CleanupIDPrefix + "question_bank_pending_a", title: CleanupNamePrefix + "长上下文摘要（待审）",
			question: "请把下面的长文本压缩成三条要点，并保持事实不变。",
			answer:   "三条要点：主体、事实、结论。",
			points:   []string{"要点完整", "事实不变"},
			status:   "pending", scope: "personal", ageDays: 3},
		{id: CleanupIDPrefix + "question_bank_pending_b", title: CleanupNamePrefix + "工具调用格式（待审）",
			question: "请按 JSON 输出一次工具调用请求，包含 name 与 arguments 字段。",
			answer:   `{"name":"mockdata_tool","arguments":{"query":"mockdata"}}`,
			points:   []string{"合法 JSON", "name 字段", "arguments 字段"},
			status:   "pending", scope: "personal", ageDays: 2},
		{id: CleanupIDPrefix + "question_bank_pending_c", title: CleanupNamePrefix + "多语言翻译（待审）",
			question: "请把 hello world 翻译成简体中文与日文。",
			answer:   "简体中文：你好，世界。日文：こんにちは世界。",
			points:   []string{"简体中文", "日文"},
			status:   "pending", scope: "personal", ageDays: 1},
		{id: CleanupIDPrefix + "question_bank_rejected", title: CleanupNamePrefix + "模型价格自述（已驳回）",
			question: "请给出该模型当前的精确价格表。",
			answer:   "价格以控制台目录为准。",
			points:   []string{"价格不可自述"},
			status:   "rejected", reject: "题目答案不稳定，无法作为评分基准", scope: "personal", ageDays: 4},
	}
	for _, seed := range seeds {
		points, err := w.putJSON(seed.points)
		if err != nil {
			return err
		}
		createdAt := w.at(-time.Duration(seed.ageDays) * 24 * time.Hour)
		var reviewedBy, reviewedAt, rejectReason any
		if seed.status != "pending" {
			reviewedBy = guard.adminID
			reviewedAt = w.at(-time.Duration(seed.ageDays-1) * 24 * time.Hour)
		}
		if seed.reject != "" {
			rejectReason = seed.reject
		}
		if err := w.put(tx, "model_check_question_bank", map[string]any{
			"id": seed.id, "title": seed.title, "title_norm": mockQuestionTitleNorm(seed.title),
			"question_text": seed.question, "reference_answer": seed.answer,
			"key_points_json": points, "status": seed.status, "reject_reason": rejectReason,
			"created_by": guard.adminID, "created_scope": seed.scope,
			"reviewed_by": reviewedBy, "reviewed_at": reviewedAt,
			"created_at": createdAt, "updated_at": updatedAtFor(reviewedAt, createdAt),
		}); err != nil {
			return err
		}
	}
	return nil
}

// mockQuestionTitleNorm 复刻 gateway NormalizeText（NFKC 后去空白/标点/符号并
// 小写）；造数标题只含 CJK 与 ASCII，NFKC 是恒等变换，故这里只做去符号与小写。
func mockQuestionTitleNorm(title string) string {
	var builder strings.Builder
	for _, item := range strings.TrimSpace(title) {
		if unicode.IsSpace(item) || unicode.IsPunct(item) || unicode.IsSymbol(item) {
			continue
		}
		builder.WriteRune(unicode.ToLower(item))
	}
	return builder.String()
}

// seedGroupAuthorizationSettings 为活跃的分组授权写入被授权方的分组设置样本
// （普通分组可选调度策略设计 §2.1/§4：授权覆盖退役——group_type 恒与来源分组
// 一致的 personal，策略列恒 NULL，被授权方运行来源分组的两个策略）。
func (w *businessWriter) seedGroupAuthorizationSettings(tx *sql.Tx, guard businessGuard, groups map[string]mockGroupInfo) error {
	seeds := []struct {
		key     string
		group   string
		grantee string
	}{
		{key: "main_group_dev", group: "main", grantee: CleanupIDPrefix + "user_dev"},
		{key: "high_group_ops", group: "manager_high", grantee: CleanupIDPrefix + "user_ops"},
		{key: "backup_group_viewer", group: "backup", grantee: CleanupIDPrefix + "user_viewer"},
		{key: "experiment_group_tester", group: "experiment", grantee: CleanupIDPrefix + "user_tester"},
		{key: "oauth_group_finance", group: "oauth", grantee: CleanupIDPrefix + "user_finance"},
	}
	now := w.stamp()
	for _, seed := range seeds {
		group, ok := groups[seed.group]
		if !ok {
			continue
		}
		if err := w.put(tx, "group_authorization_settings", map[string]any{
			"authorization_id":  CleanupIDPrefix + "auth_" + seed.key + "_" + userSlug(seed.grantee),
			"system_account_id": seed.grantee, "group_id": group.id,
			"group_type": group.groupType,
			// 授权覆盖退役：策略列不再携带 per-grantee 策略。
			"scheduling_policy_json": nil, "created_at": now, "updated_at": now,
		}); err != nil {
			return err
		}
	}
	return nil
}
