// 波次 w12c：补齐电路恢复 resolver、余额探测运行态与配置/投影装配分支。
// 全部 SQLite fixture + httptest 上游，进程内确定性。
//
// 不可达/防御守卫登记（无自然触发路径，不做无语义强注入）：
//   - worker_balance_detect.go balanceConfigJSONEqual 的 normalize 错误分支：
//     归一化输入来自已解码 JSON 的字符串/数字，json.Marshal 恒成功。
//   - worker_balance_detect.go EnableDetectedQuery 的配置归一化错误分支：
//     同上，normalizeBalanceConfigJSON 恒成功。
//
// 依赖壁垒登记（本波未达 95% 的主因，非不可达但缺注入点）：
//   - main.go main()（47.9%，历史登记，壁垒已消除）：J1 PostgreSQL 直连
//     输入、model-recovery、J2 account-balance、J3a 三库装配的成功分支彼时
//     要求共享覆盖库存在生产形状的 juhe_business/juhe_jobs schema；2026-10-26
//     起 wgCmdKitDB 在每测试独立库上按生产形状预置该契约面，子进程 e2e
//     已可进入这些分支。fail() 的 os.Exit 路径无进程内注入点（wg TestMain
//     协议场景固定，本波不改既有测试文件），仅能以子进程退出码观察。
//   - main.go jobsHTTPHandler（41.3%）：/account-balance/manual 桥的
//     RunManual 成功/租约冲突/stale 分支需要可运行的 J2 服务存储面。
//   - worker_probe_jobs.go speedFirstProbeFunc（31.8%）：完整分级诊断需要
//     accountprobe 上游协议栈的真实响应（协议行为由 platform 包测试锁定）。
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"

	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/opsjobs"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountbalance"
)

// ---------------------------------------------------------------------------
// 电路恢复 resolver
// ---------------------------------------------------------------------------

func TestW12CCircuitRecoveryResolverArms(t *testing.T) {
	store, handle := w9hProbeStoreFixture(t)
	runtimeKey := wgSeedRecoveryAccount(t, handle)
	resolver := circuitRecoveryTargetResolver{store: store, probe: w9hProbeService(t, store)}
	ctx := context.Background()

	// ctx 已取消 → 错误上抛。
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := resolver.Resolve(cancelled, opsjobs.CircuitState{}); err == nil {
		t.Fatal("取消的 ctx 必须上抛")
	}

	// 非法 runtime key → 未找到。
	if _, found, err := resolver.Resolve(ctx, w12cStateWithRuntimeKey("::bad::")); err != nil || found {
		t.Fatalf("非法 runtime key 必须 found=false: %v %v", found, err)
	}
	// 账户缺失 → 未找到。
	if _, found, err := resolver.Resolve(ctx, w12cStateWithRuntimeKey("acc-w12c-absent")); err != nil || found {
		t.Fatalf("缺失账户必须 found=false: %v %v", found, err)
	}
	// owner 命中：target 携带 dispatch revision 与探针闭包。
	target, found, err := resolver.Resolve(ctx, w12cStateWithRuntimeKey(runtimeKey))
	if err != nil || !found || target.DispatchRevision == "" || target.Probe == nil {
		t.Fatalf("owner 命中: found=%v target=%v err=%v", found, target, err)
	}

	// 时间计划闸门关闭（0）：不解析恢复目标，避免时段外真实上游诊断。
	if _, err := handle.db.Exec(`UPDATE juhe_business.accounts SET availability_schedule_gate = 0 WHERE id = 'acc-rt'`); err != nil {
		t.Fatal(err)
	}
	if target, found, err := resolver.Resolve(ctx, w12cStateWithRuntimeKey(runtimeKey)); err != nil || found || target.Probe != nil {
		t.Fatalf("时段外必须 found=false: found=%v target=%+v err=%v", found, target, err)
	}
	if _, err := handle.db.Exec(`UPDATE juhe_business.accounts SET availability_schedule_gate = 1 WHERE id = 'acc-rt'`); err != nil {
		t.Fatal(err)
	}

	// authorized 身份：group/system 来自 identity（fixture 绑定 g-rt 命中）。
	authorizedKey := "acc-rt:authorized:sys-rt:g-rt:auth-1"
	authorizedTarget, found, err := resolver.Resolve(ctx, w12cStateWithRuntimeKey(authorizedKey))
	if err != nil || !found || authorizedTarget.DispatchRevision != "2" {
		t.Fatalf("authorized 命中: found=%v target=%v err=%v", found, authorizedTarget, err)
	}

	// 探针闭包：ctx 取消 → canceled 分类。
	outcome, err := target.Probe(cancelled)
	if err != nil || outcome.Kind != opsjobs.ProbeOutcomeUnknown || outcome.FailureKind != opsjobs.ProbeFailureCanceled {
		t.Fatalf("取消探针=%+v err=%v", outcome, err)
	}
	// 探针闭包：诊断对不可达上游发起请求 → 传输不完整（connection）分类。
	outcome, err = target.Probe(ctx)
	if err != nil || outcome.Kind != opsjobs.ProbeOutcomeTransportIncomplete || outcome.FailureKind != opsjobs.ProbeFailureConnection {
		t.Fatalf("不可达上游探针=%+v err=%v", outcome, err)
	}
}

func w12cStateWithRuntimeKey(runtimeKey string) opsjobs.CircuitState {
	return opsjobs.CircuitState{
		Scope: opsjobs.CircuitScope{Kind: opsjobs.CircuitScopeAccount, AccountRuntimeKey: runtimeKey},
	}
}

// ---------------------------------------------------------------------------
// speedFirstCandidateSource 的时间与可用性透传
// ---------------------------------------------------------------------------

func TestW12CSpeedFirstCandidateSourceExpiryArms(t *testing.T) {
	store, handle := w9hProbeStoreFixture(t)
	runtimeKey := wgSeedRecoveryAccount(t, handle)
	source := speedFirstCandidateSource{store: store}
	ctx := context.Background()

	// 合法 RFC3339 到期时间 → ExpiresAtMS 解析。
	if _, err := handle.db.Exec(`UPDATE juhe_business.accounts SET account_expires_at = '2030-01-01T00:00:00Z' WHERE id = 'acc-rt'`); err != nil {
		t.Fatal(err)
	}
	summary, err := source.FindAccountForTest(ctx, "acc-rt", runtimeKey)
	if err != nil || summary == nil || summary.ExpiresAtMS == nil || *summary.ExpiresAtMS <= 0 {
		t.Fatalf("到期解析: %+v %v", summary, err)
	}
	// 非法时间戳经 proberepo panic 防线之外的错误通道不可达（w9h 已锁定
	// panic 行为）；这里补充 effective availability 透传。
	if _, err := handle.db.Exec(`UPDATE juhe_business.accounts SET account_expires_at = '2030-01-01T00:00:00Z', status = 'active', schedulable = 1 WHERE id = 'acc-rt'`); err != nil {
		t.Fatal(err)
	}
	summary, err = source.FindAccountForTest(ctx, "acc-rt", runtimeKey)
	if err != nil || summary == nil || summary.Status != "active" {
		t.Fatalf("透传: %+v %v", summary, err)
	}
	// 时间计划闸门透传：0 表示时段外，SpeedFirstProbeRunner 据此 Defer 不探针。
	if _, err := handle.db.Exec(`UPDATE juhe_business.accounts SET availability_schedule_gate = 0 WHERE id = 'acc-rt'`); err != nil {
		t.Fatal(err)
	}
	summary, err = source.FindAccountForTest(ctx, "acc-rt", runtimeKey)
	if err != nil || summary == nil || summary.AvailabilityScheduleGate == nil || *summary.AvailabilityScheduleGate != 0 {
		t.Fatalf("闸门关闭透传: %+v %v", summary, err)
	}
	if _, err := handle.db.Exec(`UPDATE juhe_business.accounts SET availability_schedule_gate = 1 WHERE id = 'acc-rt'`); err != nil {
		t.Fatal(err)
	}
	summary, err = source.FindAccountForTest(ctx, "acc-rt", runtimeKey)
	if err != nil || summary == nil || summary.AvailabilityScheduleGate == nil || *summary.AvailabilityScheduleGate != 1 {
		t.Fatalf("闸门开放透传: %+v %v", summary, err)
	}
}

// ---------------------------------------------------------------------------
// 余额探测运行态补充
// ---------------------------------------------------------------------------

func TestW12CBalanceConfigHelpers(t *testing.T) {
	// balanceConfigJSONEqual：损坏 JSON / 非 object / 归一化等价。
	if balanceConfigJSONEqual("not-json", "{}") {
		t.Fatal("损坏 JSON 必须不等")
	}
	if balanceConfigJSONEqual(`[1,2]`, "{}") {
		t.Fatal("非 object 必须不等")
	}
	normalized, err := normalizeBalanceConfigJSON("builtin", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if !balanceConfigJSONEqual(`{"adapter":"builtin"}`, normalized) {
		t.Fatal("缺省 intervalMinutes 应归一为 5")
	}
	// parseBalanceInstant。
	if _, err := parseBalanceInstant("not-a-time"); err == nil {
		t.Fatal("非法时间必须拒绝")
	}
	// decryptCredentials：明文 JSON 单 api_key / 空白键 / 信封解密。
	runtime, _, _ := wgNewBalanceRuntime(t, "", false)
	if credentials, ok := runtime.decryptCredentials(`{"api_key":"sk-a"}`); !ok || credentials["api_key"] != "sk-a" {
		t.Fatalf("明文 JSON 单 api_key 应可用: %v %v", credentials, ok)
	}
	if _, ok := runtime.decryptCredentials(`{"api_keys":["sk-a"]}`); ok {
		t.Fatal("api_keys 池键必须被忽略")
	}
	if _, ok := runtime.decryptCredentials(`{"api_key": "   "}`); ok {
		t.Fatal("空白 api_key 必须拒绝")
	}
	if _, ok := runtime.decryptCredentials(`{}`); ok {
		t.Fatal("无键凭据必须拒绝")
	}
	credentials, err := json.Marshal(map[string]any{"api_key": "sk-w12c"})
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := accountbalance.EncryptV1Envelope(wgBalanceSecret, credentials)
	if err != nil {
		t.Fatal(err)
	}
	if decrypted, ok := runtime.decryptCredentials(envelope); !ok || decrypted["api_key"] != "sk-w12c" {
		t.Fatalf("v1 信封解密: %v %v", decrypted, ok)
	}
	if _, ok := runtime.decryptCredentials("v1:not-a-valid-envelope"); ok {
		t.Fatal("非法信封必须拒绝")
	}
	// cachedCredentials：缓存命中与回源。
	runtime.detected.Store("credentials:cached", map[string]any{"api_key": "sk-cached"})
	if got := runtime.cachedCredentials("cached", `{"api_key":"sk-x"}`); got["api_key"] != "sk-cached" {
		t.Fatalf("缓存应优先: %v", got)
	}
	if got := runtime.cachedCredentials("missing", envelope); got == nil || got["api_key"] != "sk-w12c" {
		t.Fatalf("回源解密: %v", got)
	}
	if got := runtime.cachedCredentials("bad", `{}`); got != nil {
		t.Fatalf("不可解密应返回 nil: %v", got)
	}
	// proxyEnvelope。
	if _, err := runtime.proxyEnvelope("p1", "ftp", "127.0.0.1", 1080, "", ""); err == nil {
		t.Fatal("不支持的 proxy 类型必须拒绝")
	}
	if _, err := runtime.proxyEnvelope("p1", "http", "", 8080, "", ""); err == nil {
		t.Fatal("空 host 必须拒绝")
	}
	if _, err := runtime.proxyEnvelope("p1", "http", "127.0.0.1", 0, "", ""); err == nil {
		t.Fatal("非法端口必须拒绝")
	}
	if _, err := runtime.proxyEnvelope("p1", "http", "127.0.0.1", 8080, "user", "v1:broken"); err == nil {
		t.Fatal("密码解密失败必须暴露")
	}
	withUser, err := runtime.proxyEnvelope("p1", "socks5", "127.0.0.1", 1080, "user", "")
	if err != nil || withUser == nil {
		t.Fatalf("socks5h 代理信封: %v %v", withUser, err)
	}
	anonymous, err := runtime.proxyEnvelope("p1", "https", "127.0.0.1", 8443, "", "")
	if err != nil || anonymous == nil {
		t.Fatalf("匿名 https 代理信封: %v %v", anonymous, err)
	}
}

func TestW12COpenBusinessDBArms(t *testing.T) {
	// PG 缺 URL → acquirePool fail-fast（sqlite 臂已随 sqlite 形态退役删除）。
	pgAssembly := newWorkerAssembly(workerConfig{}, slog.Default())
	defer pgAssembly.closeStores()
	if _, err := openBusinessDB(pgAssembly, "w12c-pg-missing"); err == nil {
		t.Fatal("PG 缺 URL 必须报错")
	}
}

func TestW12CProbeSettingsSourceFallback(t *testing.T) {
	// PG 唯一形态：读模型走独立 PG 测试库的 juhe_business.system_settings
	//（原 SQLite 文件库夹具随 sqlite 形态退役删除）。
	db := pgtestkit.New(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.Exec(`CREATE SCHEMA IF NOT EXISTS juhe_business;
CREATE TABLE juhe_business.system_settings (
	system_account_id TEXT NOT NULL, key TEXT NOT NULL, value_json TEXT,
	PRIMARY KEY (system_account_id, key))`)
		return err
	})
	assembly := newWorkerAssembly(workerConfig{}, slog.Default())
	defer assembly.closeStores()
	settings := assembly.probeSettingsSource(&businessDB{db: db})
	// 未知键 → DefaultNumber 未收录 → 回落 min。
	if got := settings("w12c-unknown-key", 7, 100); got != 7 {
		t.Fatalf("未知键应回落 min: %d", got)
	}
	// 非法值 → Number 错误 → DefaultNumber 命中 → 默认值。
	if _, err := db.Exec(`INSERT INTO juhe_business.system_settings VALUES ('sys_admin', 'accountQualityWindowMinutes', '"abc"')`); err != nil {
		t.Fatal(err)
	}
	if got := settings("accountQualityWindowMinutes", 1, 1440); got != 10 {
		t.Fatalf("非法值应回落默认 10: %d", got)
	}
}
