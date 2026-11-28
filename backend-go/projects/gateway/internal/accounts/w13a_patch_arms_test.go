package accounts

// w13a patch.go 未覆盖臂补齐：Store.Patch 校验臂（名称长度、并发/优先级边界、
// 超级优先/降级互斥、过期时间、时间计划、代理三态、支持模型空集、检查模型/
// 协议、凭据损坏解密、余额身份保持、重复名唯一性、授权实例跟随、候选名阶梯
// 与可用性探测）以及 helper 纯函数直测。HTTP 臂走内核；事务内不可注入的
// 错误臂通过零值 sql.DB（任意查询即失败）与假 queryer 触发（原 pg 方言
// 存储注入随 sqlite 夹具退役）。

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// w13aDisabledRuntimeCleanup records the disabled-arm runtime cleanup calls
// (and can fail them) so the manual status=disabled arm probes the same port
// the background-probe disable arm uses.
type w13aDisabledRuntimeCleanup struct {
	mu    sync.Mutex
	calls []BackgroundProbeRuntimeCleanupInput
	err   error
}

func (c *w13aDisabledRuntimeCleanup) ClearDisabledBackgroundProbeRuntime(_ context.Context, input BackgroundProbeRuntimeCleanupInput) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, input)
	return 0, c.err
}

func (c *w13aDisabledRuntimeCleanup) snapshot() []BackgroundProbeRuntimeCleanupInput {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]BackgroundProbeRuntimeCleanupInput{}, c.calls...)
}

// w13aFakeQueryer 以可插拔探针替换查询：probe 供 QueryRowContext，rows 供
// QueryContext，execFunc 按调用序供 ExecContext；未注入的通道恒报错。
type w13aFakeQueryer struct {
	probe    func() *sql.Row
	rows     func() (*sql.Rows, error)
	execFunc func(n int) (sql.Result, error)
	execN    int
}

func (q *w13aFakeQueryer) QueryContext(context.Context, string, ...any) (*sql.Rows, error) {
	if q.rows != nil {
		return q.rows()
	}
	return nil, errors.New("w13a: 查询不支持")
}

func (q *w13aFakeQueryer) QueryRowContext(context.Context, string, ...any) *sql.Row {
	return q.probe()
}

func (q *w13aFakeQueryer) ExecContext(context.Context, string, ...any) (sql.Result, error) {
	q.execN++
	if q.execFunc != nil {
		return q.execFunc(q.execN)
	}
	return nil, errors.New("w13a: 执行不支持")
}

func TestW13AAccountPatchChangeLabel(t *testing.T) {
	// credentials.* 前缀臂与既有 case 臂直测（该函数是操作日志标签契约）。
	if got := accountPatchChangeLabel("credentials.api_key"); got != "凭据" {
		t.Fatalf("credentials.* 前缀应折叠为凭据：%q", got)
	}
	for field, want := range map[string]string{
		"superPriorityEnabled":    "超级优先",
		"fallbackEnabled":         "降级备用",
		"healthCheckEndpointMode": "检查协议",
	} {
		if got := accountPatchChangeLabel(field); got != want {
			t.Fatalf("field %s：got %q want %q", field, got, want)
		}
	}
}

func TestW13APatchValidationArms(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedAccount(t, "acc-w13a-a", adminID, "w13a-alpha", "active")
	path := "/__aisys__/api/accounts/acc-w13a-a"

	// 名称超过 128 rune（362-364）。
	long := strings.Repeat("名", 129)
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":1,"name":"`+long+`"}`); code != http.StatusBadRequest {
		t.Fatalf("超长名称应 400：%d %v", code, payload)
	}
	// 并发限制 < 1（397-399）。
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":1,"concurrencyLimit":0}`); code != http.StatusBadRequest {
		t.Fatalf("并发限制 0 应 400：%d %v", code, payload)
	}
	// 优先级 < 0（407-409）。
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":1,"priority":-1}`); code != http.StatusBadRequest {
		t.Fatalf("优先级 -1 应 400：%d %v", code, payload)
	}
	// 超级优先 + 降级备用互斥（419-421 / 430-432 两个方向）。
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":1,"superPriorityEnabled":true,"fallbackEnabled":true}`); code != http.StatusBadRequest {
		t.Fatalf("超级优先+降级应 400：%d %v", code, payload)
	}
	// 单开超级优先成功（416-424），随后反向互斥（430-432）；行内已开超级
	// 优先时单开降级按终值互斥拒绝（BUG-0340：双开不得经单字段 PATCH 落库）。
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":1,"superPriorityEnabled":true}`); code != http.StatusOK {
		t.Fatalf("单开超级优先应 200：%d %v", code, payload)
	}
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":2,"fallbackEnabled":true,"superPriorityEnabled":true}`); code != http.StatusBadRequest {
		t.Fatalf("降级+超级优先应 400：%d %v", code, payload)
	}
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":2,"fallbackEnabled":true}`); code != http.StatusBadRequest {
		t.Fatalf("超级优先已开时单开降级应 400：%d %v", code, payload)
	}
	if env.count(t, `SELECT super_priority_enabled + fallback_enabled FROM accounts WHERE id = 'acc-w13a-a'`) != 1 {
		t.Fatal("互斥拒绝后应只保留超级优先")
	}
	// 非法过期时间（450-452）。
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":2,"accountExpiresAt":"not-a-time"}`); code != http.StatusBadRequest {
		t.Fatalf("非法过期时间应 400：%d %v", code, payload)
	}
	// 非法时间计划（465-467 NormalizeSchedule 错误）。
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":2,"availabilitySchedule":"x"}`); code != http.StatusBadRequest {
		t.Fatalf("非法时间计划应 400：%d %v", code, payload)
	}
	// 代理三态：空白（488-490）与不存在的代理（500-502）。
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":2,"proxyProfileId":"   "}`); code != http.StatusBadRequest {
		t.Fatalf("空白代理应 400：%d %v", code, payload)
	}
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":2,"proxyProfileId":"pp-w13a-missing"}`); code != http.StatusBadRequest {
		t.Fatalf("缺失代理应 400：%d %v", code, payload)
	}
	// 检查模型不在支持模型集合（567-569）。
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":2,"healthCheckModel":"gpt-x"}`); code != http.StatusBadRequest {
		t.Fatalf("检查模型越界应 400：%d %v", code, payload)
	}
	// 检查协议非法（577-580）：词表外值 400（§8 三件套同现同省契约先行 400，
	// 单字段词表臂不再单独可达，状态码语义不变）。
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":2,"healthCheckEndpointMode":"bogus"}`); code != http.StatusBadRequest {
		t.Fatalf("非法检查协议应 400：%d %v", code, payload)
	}
	// 三件套同现同省（设计 §8）：单字段提交 400。
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":2,"healthCheckEndpointMode":"responses_json"}`); code != http.StatusBadRequest {
		t.Fatalf("三件套单字段提交应 400：%d %v", code, payload)
	}
	// 合法三件套改选（581-586）：连接行 + 支持模型前置事实落库后，三字段同时
	// 提交并完整改选（preset → enabled 连接行，mode ∈ 连接 modes，model ∈
	// 支持模型且声明该 mode）。
	env.seedAccountConnection(t, "acc-w13a-a", "gpt_openai_v1", "gpt-4o-mini")
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":2,"healthCheckConnectionPresetCode":"gpt_openai_v1","healthCheckEndpointMode":"chat_sse","healthCheckModel":"gpt-4o-mini"}`); code != http.StatusOK {
		t.Fatalf("合法三件套应 200：%d %v", code, payload)
	}
	if env.count(t, `SELECT COUNT(*) FROM accounts LEFT JOIN account_supported_models check_model
		ON check_model.account_id = accounts.id AND check_model.id = accounts.health_check_supported_model_id
		WHERE accounts.id = 'acc-w13a-a'
		AND accounts.health_check_connection_id = (SELECT id FROM account_connections WHERE account_id = 'acc-w13a-a' AND connection_preset_code = 'gpt_openai_v1')
		AND accounts.health_check_endpoint_mode = 'chat_sse' AND check_model.upstream_model = 'gpt-4o-mini'`) != 1 {
		t.Fatal("三件套应完整改选落库")
	}
	// 支持模型变化成功路径（变化臂 + 最终凭据断言入口）。
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":3,"supportedModels":[{"model":"gpt-4o","matchMode":"exact"},{"model":"gpt-4.1","matchMode":"exact"}]}`); code != http.StatusOK {
		t.Fatalf("支持模型更新应 200：%d %v", code, payload)
	}
	if env.count(t, `SELECT COUNT(*) FROM account_supported_models WHERE account_id = 'acc-w13a-a'`) != 2 {
		t.Fatal("支持模型应替换")
	}
	// 分组绑定：空白（1086-1088）与未知分组（assertGroupCanBind ErrNoRows）。
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":4,"groupId":"   "}`); code != http.StatusBadRequest {
		t.Fatalf("空白分组应 400：%d %v", code, payload)
	}
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":4,"groupId":"grp-w13a-missing"}`); code != http.StatusBadRequest {
		t.Fatalf("缺失分组应 400：%d %v", code, payload)
	}
	// 标签超长（1044-1046）。
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":4,"tags":["`+strings.Repeat("签", 41)+`"]}`); code != http.StatusBadRequest {
		t.Fatalf("超长标签应 400：%d %v", code, payload)
	}
	// credentialsPatch null 删键后凭据归一化拒绝（644-646）。
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":4,"credentialsPatch":{"api_key":null}}`); code != http.StatusBadRequest {
		t.Fatalf("删空 api_key 应 400：%d %v", code, payload)
	}
}

func TestW13APatchCorruptedCredentialsArms(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedAccount(t, "acc-w13a-bad", adminID, "w13a-bad", "active")
	env.exec(t, `UPDATE accounts SET credentials_encrypted = 'w13a-not-sealed' WHERE id = 'acc-w13a-bad'`)
	path := "/__aisys__/api/accounts/acc-w13a-bad"

	// 凭据输入触发的解密失败（623-625）。
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":1,"credentials":{"base_url":"https://x"}}`); code != http.StatusInternalServerError {
		t.Fatalf("损坏凭据应 500：%d %v", code, payload)
	}
	// 支持模型路径的最终凭据解密失败（698-700 → 708-710 resolveFinalCredentials）。
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":1,"supportedModels":[{"model":"gpt-4o","matchMode":"exact"}]}`); code != http.StatusInternalServerError {
		t.Fatalf("最终凭据解密失败应 500：%d %v", code, payload)
	}
	// 余额开关在无凭据输入时的解密失败（954-956）。
	if code, payload := env.do(t, http.MethodPatch, path,
		`{"expectedConfigRevision":1,"balanceQueryEnabled":false}`); code != http.StatusInternalServerError {
		t.Fatalf("余额路径解密失败应 500：%d %v", code, payload)
	}
}

func TestW13APatchBalanceIdentityPreserved(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedAccount(t, "acc-w13a-bal", adminID, "w13a-bal", "active")
	config := `{"adapter":"builtin","preferredBuiltinAdapter":"newapi"}`

	// 首次开启：身份变化，next_refresh 提前到当下（1029）。
	if code, payload := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/acc-w13a-bal",
		`{"expectedConfigRevision":1,"balanceQueryEnabled":true,"balanceQueryConfig":`+config+`}`); code != http.StatusOK {
		t.Fatalf("开启余额查询应 200：%d %v", code, payload)
	}
	first := env.queryCell(t, `SELECT balance_query_next_refresh_at FROM accounts WHERE id = 'acc-w13a-bal'`)
	if first == "" {
		t.Fatal("开启后应写入 next_refresh")
	}
	// 同配置同开关：身份未变，保留既有 next_refresh（1030-1032）。
	if code, payload := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/acc-w13a-bal",
		`{"expectedConfigRevision":2,"balanceQueryEnabled":true,"balanceQueryConfig":`+config+`}`); code != http.StatusOK {
		t.Fatalf("同配置余额更新应 200：%d %v", code, payload)
	}
	if got := env.queryCell(t, `SELECT balance_query_next_refresh_at FROM accounts WHERE id = 'acc-w13a-bal'`); got != first {
		t.Fatalf("身份未变应保留 next_refresh：%q vs %q", got, first)
	}
	// 配置变化：身份变化，next_refresh 再次提前（同配置更新未递增版本，仍为 2）。
	if code, payload := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/acc-w13a-bal",
		`{"expectedConfigRevision":2,"balanceQueryConfig":{"adapter":"builtin","preferredBuiltinAdapter":"litellm"}}`); code != http.StatusOK {
		t.Fatalf("配置变化应 200：%d %v", code, payload)
	}
	if got := env.queryCell(t, `SELECT balance_query_next_refresh_at FROM accounts WHERE id = 'acc-w13a-bal'`); got < first {
		t.Fatalf("身份变化应刷新 next_refresh（ISO 字典序不早于旧值）：%q vs %q", got, first)
	}
}

func TestW13APatchDuplicateNameError(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedAccount(t, "acc-w13a-d1", adminID, "w13a-dup-one", "active")
	env.seedAccount(t, "acc-w13a-d2", adminID, "w13a-dup-two", "active")

	// 重命名为同 owner 下已有名称 → 唯一索引冲突 → duplicateAccountNameError（1154-1157，409 冲突）。
	if code, payload := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/acc-w13a-d1",
		`{"expectedConfigRevision":1,"name":"w13a-dup-two"}`); code != http.StatusConflict {
		t.Fatalf("重名应 409：%d %v", code, payload)
	}
}

func TestW13APatchRenameAuthorizationInstanceFollow(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedAccount(t, "acc-w13a-src", adminID, "w13a-src", "active")
	// 实例 1：授权 ID 为空 → 跳过（1344-1345）。
	// 实例 2：属于其他 owner 且名称已等于目标名 → 继续跳过（1351-1352）。
	// 实例 3：名称不同 → 跟随唯一性阶梯改名（1354-1361）。
	env.seedAccount(t, "acc-w13a-i1", adminID, "w13a-i1-old", "active")
	// v27 守卫触发器：authorization_id 非 NULL（含空串）按实例分类，检查模型
	// 引用必须为 NULL（夹具无外键，种子引用清空）。
	env.exec(t, `UPDATE accounts SET authorization_instance_source_account_id = 'acc-w13a-src',
		authorization_instance_authorization_id = '',
		health_check_supported_model_id = NULL WHERE id = 'acc-w13a-i1'`)
	env.seedAccount(t, "acc-w13a-i2", "w13a-other-owner", "w13a-newname", "active")
	env.exec(t, `UPDATE accounts SET authorization_instance_source_account_id = 'acc-w13a-src',
		authorization_instance_authorization_id = 'authz-w13a-2',
		health_check_supported_model_id = NULL WHERE id = 'acc-w13a-i2'`)
	env.seedAccount(t, "acc-w13a-i3", adminID, "w13a-i3-old", "active")
	env.exec(t, `UPDATE accounts SET authorization_instance_source_account_id = 'acc-w13a-src',
		authorization_instance_authorization_id = 'authz-w13a-3',
		health_check_supported_model_id = NULL WHERE id = 'acc-w13a-i3'`)

	if code, payload := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/acc-w13a-src",
		`{"expectedConfigRevision":1,"name":"w13a-newname"}`); code != http.StatusOK {
		t.Fatalf("重命名应 200：%d %v", code, payload)
	}
	if env.count(t, `SELECT COUNT(*) FROM accounts WHERE id = 'acc-w13a-i1' AND name = 'w13a-i1-old'`) != 1 {
		t.Fatal("空授权 ID 实例不应改名")
	}
	if env.count(t, `SELECT COUNT(*) FROM accounts WHERE id = 'acc-w13a-i2' AND name = 'w13a-newname'`) != 1 {
		t.Fatal("同名实例不应重复改名")
	}
	// 实例 3：候选一被源账户新名占用 → 阶梯落到候选二 `w13a-newname-` + shortID。
	if got := env.queryCell(t, `SELECT name FROM accounts WHERE id = 'acc-w13a-i3'`); got != "w13a-newname-authz-" {
		t.Fatalf("实例 3 应跟随阶梯命名：%q", got)
	}
}

func TestW13AUniqueAuthorizedInstanceNameLadder(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedAccount(t, "acc-w13a-n1", adminID, "w13a-base", "active")
	env.seedAccount(t, "acc-w13a-n2", adminID, "w13a-base-auth", "active")

	// 候选名两级都被占用 → 阶梯 -2（1399-1407）。
	got, err := env.store.uniqueAuthorizedInstanceName(context.Background(), env.db, "w13a-base",
		adminID, "authz_auth", "acc-w13a-other")
	if err != nil {
		t.Fatalf("阶梯命名失败：%v", err)
	}
	if got != "w13a-base-auth-2" {
		t.Fatalf("应落到阶梯第二级：%q", got)
	}
	// 空白来源名回退 授权账户（1373-1375）；shortID 为空回退授权 ID（1383-1387）。
	got, err = env.store.uniqueAuthorizedInstanceName(context.Background(), env.db, "  ",
		adminID, "", "acc-w13a-other")
	if err != nil || got != "授权账户" {
		t.Fatalf("空来源名应回退授权账户：%q %v", got, err)
	}
}

func TestW13AUniqueAuthorizedInstanceNameTimestampFallback(t *testing.T) {
	env := newTestEnv(t)
	// 行探测恒命中（SELECT 1），999 个阶梯候选全部不可用 → 时间戳兜底（1409）。
	fake := &w13aFakeQueryer{probe: func() *sql.Row { return env.db.QueryRow("SELECT 1") }}
	got, err := env.store.uniqueAuthorizedInstanceName(context.Background(), fake,
		"w13a-taken", "owner", "authz_w13a", "acc-self")
	if err != nil {
		t.Fatalf("时间戳兜底失败：%v", err)
	}
	if !strings.HasPrefix(got, "w13a-taken-w13a-") {
		t.Fatalf("应返回时间戳兜底名：%q", got)
	}
}

func TestW13AAuthorizedInstanceNameAvailableArms(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedAccount(t, "acc-w13a-av", adminID, "w13a-av", "active")

	// 名称被占用（1426 return false）。
	available, err := env.store.authorizedInstanceNameAvailable(context.Background(), env.db,
		adminID, "w13a-av", "acc-other")
	if err != nil || available {
		t.Fatalf("占用名应不可用：%v %v", available, err)
	}
	// 查询错误（1423-1425）。
	fake := &w13aFakeQueryer{probe: func() *sql.Row { return env.db.QueryRow("SELECT nope FROM missing_table") }}
	if _, err := env.store.authorizedInstanceNameAvailable(context.Background(), fake,
		adminID, "w13a-av", "acc-other"); err == nil {
		t.Fatal("探测查询错误应上抛")
	}
}

func TestW13APatchStoreErrorArms(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedAccount(t, "acc-w13a-err", adminID, "w13a-err", "active")

	// PG 臂 Patch 真实执行（原「PG 方言在 sqlite 缺 juhe_business 前缀 →
	// 行扫描错误」注入随 sqlite 夹具退役；错误传播由下方关闭库臂承接）。
	pgStore, err := NewStore(env.db, testSecret, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	notes := "w13a-pg-arm"
	if _, err := pgStore.Patch(context.Background(), "acc-w13a-err", PatchInput{
		ExpectedConfigRevision: 1, Notes: &notes,
	}, AccessScope{ViewerID: adminID, IsAdmin: true}); err != nil {
		t.Fatalf("PG 臂 Patch 应真实执行成功：%v", err)
	}

	// 非管理员访问他人账户：行已被 owner 过滤，返回 nil, nil（ErrNoRows 臂）。
	result, err := env.store.Patch(context.Background(), "acc-w13a-err", PatchInput{ExpectedConfigRevision: 1},
		AccessScope{ViewerID: "w13a-stranger"})
	if err != nil || result != nil {
		t.Fatalf("越权访问应返回 nil：%v %v", result, err)
	}

	// 支持模型仅空白 → 归一化后空集 → assertSupportedModelsRequired（540-542）。
	if _, err := env.store.Patch(context.Background(), "acc-w13a-err", PatchInput{
		ExpectedConfigRevision: 1, SupportedModelItems: testExactSupportItems("  "), SupportedModelsPresent: true,
	}, AccessScope{ViewerID: adminID, IsAdmin: true}); err == nil {
		t.Fatal("空支持模型应拒绝")
	}

	// BeginTx 失败（164-166）：关闭数据库后的存储（放在用例末尾）。
	if err := env.db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Patch(context.Background(), "acc-w13a-err", PatchInput{ExpectedConfigRevision: 1}, AccessScope{ViewerID: adminID, IsAdmin: true}); err == nil {
		t.Fatal("关闭库后 Patch 应报错")
	}
}

func TestW13APatchHelperArms(t *testing.T) {
	env := newTestEnv(t)
	now := time.Date(2026, 9, 17, 8, 0, 0, 0, time.UTC)
	nowISO := now.Format(time.RFC3339Nano)

	// scheduleNextCheckArg 无计划 → !ok（1433）。
	if arg := scheduleNextCheckArg(nil, now); arg.Valid {
		t.Fatalf("nil 计划应返回 NULL：%v", arg)
	}
	// parseStoredBalanceConfig：null 解析为空 map → nil（1524-1526）。
	if parsed, err := parseStoredBalanceConfig("null"); err != nil || parsed != nil {
		t.Fatalf("null 应返回 nil：%v %v", parsed, err)
	}
	// credentialValueJSONText 不可序列化值（1565-1567）。
	if got := credentialValueJSONText(make(chan int)); got != "unmarshalable" {
		t.Fatalf("不可序列化值应返回占位文本：%q", got)
	}
	// loadEnabledGroupBindingID：无绑定 → ""（1626-1628）；查询错误臂（1629-1631）
	// 以零值 sql.DB 注入（任意查询即失败；原「PG 方言在 sqlite 缺前缀」注入
	// 随 sqlite 夹具退役）。
	got, err := env.store.loadEnabledGroupBindingID(context.Background(), env.db, "acc-w13a-none", "owner")
	if err != nil || got != "" {
		t.Fatalf("无绑定应返回空：%q %v", got, err)
	}
	pgStore, err := NewStore(env.db, testSecret, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	brokenDB, err := sql.Open("pgx", "host=127.0.0.1 port=1 sslmode=disable connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	_ = brokenDB.Close() // 已关闭池：任意查询即返回 sql: database is closed
	if _, err := pgStore.loadEnabledGroupBindingID(context.Background(), brokenDB, "acc", "owner"); err == nil {
		t.Fatal("绑定查询错误应上抛")
	}
	// assertGroupCanBind：PG 锁后缀臂（1641-1643）与查询错误（1650-1652）。
	if err := pgStore.assertGroupCanBind(context.Background(), brokenDB, "grp", "owner"); err == nil {
		t.Fatal("分组断言查询错误应上抛")
	}
	// replaceGroupBinding：PG 方言 DELETE 失败（1665-1667）。
	if err := pgStore.replaceGroupBinding(context.Background(), brokenDB, "acc", "owner",
		sql.NullString{}, "grp", 0, false, false, nowISO); err == nil {
		t.Fatal("替换绑定查询错误应上抛")
	}
	// propagateProbeSwitchToAuthorizationInstances：PG 后缀（1241-1243）+ 查询错误（1248-1250）。
	// syncAuthorizationInstanceNames：查询错误臂（1320-1322）。两者收
	// *sql.Tx，走真实事务；授权链表先删使查询在事务内报错（原「PG 方言在
	// sqlite 缺前缀」注入随 sqlite 夹具退役）。
	// propagateProbeSwitch 先读源账户行（存在才进实例扇出），孤儿 ID 会在
	// 触及被删表前按无实例早退——先落一行存在的账户（v27 守卫触发器：资源
	// 行必须携带检查模型引用，用 seedAccount 的资源形态种子）。
	env.seedAccount(t, "acc-w13a-prop", "owner-w13a-prop", "w13a-prop", "active")
	// 实例行（authorization_instance_source_account_id 指向源账户、授权引用
	// 非空）让同步链走到被删的授权链表。v27 守卫触发器：实例检查模型引用
	// 必须为 NULL。
	if _, err := env.db.Exec(`INSERT INTO accounts (id, system_account_id, vendor_code, connection_driver_code,
		protocol_code, protocol_version, name, type, status, credentials_encrypted,
		authorization_instance_source_account_id, authorization_instance_authorization_id, created_at, updated_at)
		VALUES ('acc-w13a-prop-inst', 'owner-w13a-prop', 'gpt', 'gpt', 'openai', 'v1', 'w13a-prop-inst', 'api_key',
		'active', 'sealed', 'acc-w13a-prop', 'ra-w13a-dropped', '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z')`); err != nil {
		t.Fatal(err)
	}
	tx, err := env.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	// PG 臂传播真实执行（原「PG 方言在 sqlite 缺前缀必失败」注入随 sqlite
	// 夹具退役；该 helper 只读写 accounts 表，删表注入对其不可达，错误传播
	// 由 syncAuthorizationInstanceNames 臂与 brokenDB 臂承接）。
	if err := pgStore.propagateProbeSwitchToAuthorizationInstances(context.Background(), tx,
		"acc-w13a-prop", 0, false, "", now, nowISO); err != nil {
		t.Fatalf("PG 臂传播应真实执行成功：%v", err)
	}
	changed, err := pgStore.syncAuthorizationInstanceNames(context.Background(), tx,
		"acc-w13a-prop", "w13a-renamed", nowISO)
	if err != nil {
		t.Fatalf("PG 臂实例同步应真实执行成功：%v", err)
	}
	if len(changed) != 1 || changed[0] != "acc-w13a-prop-inst" {
		t.Fatalf("实例同步应跟随源账户新名：%v", changed)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	// loadAccountModelMappings：查询错误（1468-1470）与扫描错误（1477-1479）。
	if _, err := env.store.loadAccountModelMappings(context.Background(), &w13aFakeQueryer{
		probe: func() *sql.Row { return env.db.QueryRow("SELECT 1") },
	}, "acc"); err == nil {
		t.Fatal("查询错误应上抛")
	}
	if _, err := env.store.loadAccountModelMappings(context.Background(), &w13aFakeQueryer{
		rows: func() (*sql.Rows, error) { return env.db.Query("SELECT 1 AS one") },
	}, "acc"); err == nil {
		t.Fatal("扫描错误应上抛")
	}
	// replaceGroupBinding：INSERT 失败臂（1682-1684）——DELETE 成功后 INSERT 报错。
	if err := env.store.replaceGroupBinding(context.Background(), &w13aFakeQueryer{
		execFunc: func(n int) (sql.Result, error) {
			if n == 1 {
				return driver.RowsAffected(1), nil
			}
			return nil, errors.New("w13a: 插入失败")
		},
	}, "acc", "owner", sql.NullString{}, "grp", 0, false, false, nowISO); err == nil {
		t.Fatal("INSERT 失败应上抛")
	}
	// uniqueAuthorizedInstanceName：候选探测中途失败（1392-1394）。
	midFail := &w13aFakeQueryer{probe: func() *sql.Row {
		return env.db.QueryRow("SELECT nope FROM missing_table")
	}}
	if _, err := env.store.uniqueAuthorizedInstanceName(context.Background(), midFail,
		"w13a-x", "owner", "authz", "acc"); err == nil {
		t.Fatal("候选探测失败应上抛")
	}
	probes := 0
	ladderFail := &w13aFakeQueryer{probe: func() *sql.Row {
		probes++
		if probes <= 2 {
			return env.db.QueryRow("SELECT 1")
		}
		return env.db.QueryRow("SELECT nope FROM missing_table")
	}}
	if _, err := env.store.uniqueAuthorizedInstanceName(context.Background(), ladderFail,
		"w13a-y", "owner", "authz", "acc"); err == nil {
		t.Fatal("阶梯探测失败应上抛")
	}
	// 授权 ID 以 _ 结尾且超长 → shortID 截断臂（1385-1387）；候选一可用则直接返回。
	got, err = env.store.uniqueAuthorizedInstanceName(context.Background(), env.db,
		"w13a-cut", "owner-unused", "abcdefg_", "acc")
	if err != nil || got != "w13a-cut" {
		t.Fatalf("候选一可用应直接返回：%q %v", got, err)
	}
}

// TestPatchManualDisableReleasesLockAndQualityEnforcement 钉住 B1-2a：人工
// PATCH status=disabled 与后台探测关闭臂同口径结束锁死（显式 UNLOCKED 终态、
// generation 递增）、清理 active 质量隔离行，并在提交后经既有运行态清理端口
// 处理 Key 运行态；active 账户的普通编辑不得触碰锁/enforcement。
func TestPatchManualDisableReleasesLockAndQualityEnforcement(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	seedIsolation := func(accountID string) {
		t.Helper()
		env.seedEngagedLock(t, accountID, 300)
		env.exec(t, `INSERT INTO account_quality_enforcements (account_id, system_account_id,
			enforcement_id, generation, state, updated_at)
			VALUES (?, ?, ?, 0, 'active', '2026-09-01T00:00:00.000Z')`,
			accountID, adminID, "enf-b12-"+accountID)
	}
	cleanup := &w13aDisabledRuntimeCleanup{}
	env.store.SetBackgroundProbeRuntimeCleanup(cleanup)

	// ENGAGED 锁死 + active 质量隔离的账户：PATCH disabled 后两项均结束。
	env.seedAccount(t, "acc-b12-disable", adminID, "b12-disable", "active")
	seedIsolation("acc-b12-disable")
	code, payload := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/acc-b12-disable",
		`{"expectedConfigRevision":1,"status":"disabled"}`)
	if code != http.StatusOK {
		t.Fatalf("停用 PATCH：%d %v", code, payload)
	}
	if env.count(t, `SELECT COUNT(*) FROM accounts WHERE id = 'acc-b12-disable' AND status = 'disabled'`) != 1 {
		t.Fatal("账户应停用")
	}
	if env.count(t, `SELECT COUNT(*) FROM account_lock_states WHERE account_id = 'acc-b12-disable'
		AND enabled = 0 AND lock_state = 'UNLOCKED' AND generation = 4
		AND incident_id IS NULL AND lease_id IS NULL AND deadline_at IS NULL`) != 1 {
		t.Fatal("人工停用必须把锁死落到显式 UNLOCKED 终态并递增 generation")
	}
	if env.count(t, `SELECT COUNT(*) FROM account_quality_enforcements WHERE account_id = 'acc-b12-disable'
		AND state = 'cleared' AND cleared_at IS NOT NULL AND recovery_due_at IS NULL`) != 1 {
		t.Fatal("人工停用必须清理 active 质量隔离行")
	}
	calls := cleanup.snapshot()
	if len(calls) != 1 || calls[0].AccountID != "acc-b12-disable" ||
		calls[0].SystemAccountID != adminID || calls[0].ExpectedConfigRevision != 2 {
		t.Fatalf("停用应调用运行态清理端口一次并按新 revision：%+v", calls)
	}

	// 已停用的账户重复提交 disabled（同值）：清理幂等，不重复递增 generation。
	code, payload = env.do(t, http.MethodPatch, "/__aisys__/api/accounts/acc-b12-disable",
		`{"expectedConfigRevision":2,"status":"disabled","notes":"再次停用"}`)
	if code != http.StatusOK {
		t.Fatalf("重复停用 PATCH：%d %v", code, payload)
	}
	if env.count(t, `SELECT COUNT(*) FROM account_lock_states WHERE account_id = 'acc-b12-disable' AND generation = 4`) != 1 {
		t.Fatal("已 UNLOCKED 的锁行不得被重复递增")
	}
	cleanupCallsBeforeActive := len(cleanup.snapshot())

	// active 账户的普通编辑：锁与 enforcement 保持原状，清理端口不触发。
	env.seedAccount(t, "acc-b12-active", adminID, "b12-active", "active")
	seedIsolation("acc-b12-active")
	code, payload = env.do(t, http.MethodPatch, "/__aisys__/api/accounts/acc-b12-active",
		`{"expectedConfigRevision":1,"name":"b12-active-renamed"}`)
	if code != http.StatusOK {
		t.Fatalf("active 编辑 PATCH：%d %v", code, payload)
	}
	if env.count(t, `SELECT COUNT(*) FROM account_lock_states WHERE account_id = 'acc-b12-active'
		AND enabled = 1 AND lock_state = 'ENGAGED' AND generation = 3`) != 1 {
		t.Fatal("active 账户编辑不得触碰锁死行")
	}
	if env.count(t, `SELECT COUNT(*) FROM account_quality_enforcements WHERE account_id = 'acc-b12-active'
		AND state = 'active'`) != 1 {
		t.Fatal("active 账户编辑不得清理质量隔离行")
	}
	if len(cleanup.snapshot()) != cleanupCallsBeforeActive {
		t.Fatalf("active 账户编辑不得触发运行态清理：%+v", cleanup.snapshot())
	}
}
