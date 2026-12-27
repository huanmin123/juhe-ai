package modelcheckowner

// w52 定时检查两档间隔与连续不达标处罚（PLAN-20261222T100413130Z，D-052）：
// 计划管理校验文案与 5 下限边界、完成回写选档与连续计数结算、runtime
// 待确认/确认处罚矩阵、健康重试扫描跳过待确认运行与 run-now 计数结算。
// 纯函数用例常跑；PG 用例经 pgtestkit（默认 SKIP，JUHE_AI_TEST_EXTERNAL=1）。

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprobe"
)

// ---- 纯函数：校验文案与边界 ----

func TestW52ScheduleTierValidationMessages(t *testing.T) {
	base := QualityScheduleInput{AccountID: "acct", Model: "m", ActiveIntervalMinutes: 10, IdleIntervalMinutes: 60, PenaltyFailureThreshold: 2, PenaltyThreshold: 70, PenaltyAction: "fallback", RecoveryIntervalMinutes: 10}
	if err := validateSchedule(base); err != nil {
		t.Fatalf("base input must pass: %v", err)
	}
	for name, mutate := range map[string]func(*QualityScheduleInput){
		"active below floor":  func(i *QualityScheduleInput) { i.ActiveIntervalMinutes = 4 },
		"active above ceil":   func(i *QualityScheduleInput) { i.ActiveIntervalMinutes = 10081 },
		"idle below floor":    func(i *QualityScheduleInput) { i.IdleIntervalMinutes = 4 },
		"idle above ceil":     func(i *QualityScheduleInput) { i.IdleIntervalMinutes = 10081 },
		"idle below active":   func(i *QualityScheduleInput) { i.IdleIntervalMinutes = i.ActiveIntervalMinutes - 1 },
		"count zero":          func(i *QualityScheduleInput) { i.PenaltyFailureThreshold = 0 },
		"count above ceiling": func(i *QualityScheduleInput) { i.PenaltyFailureThreshold = 6 },
	} {
		input := base
		mutate(&input)
		err := validateSchedule(input)
		if err == nil {
			t.Fatalf("%s must be rejected", name)
		}
		if !strings.Contains(err.Error(), "整数分钟") && !strings.Contains(err.Error(), "1 到 5 的整数") && !strings.Contains(err.Error(), "不能小于活跃检查间隔") {
			t.Fatalf("%s 拒绝文案不符合契约: %v", name, err)
		}
	}
	// 四条拒绝文案逐字（接口契约 quality-schedules 条目）。
	active := base
	active.ActiveIntervalMinutes = 4
	if err := validateSchedule(active); err == nil || err.Error() != "活跃检查间隔必须是 5 到 10080 的整数分钟" {
		t.Fatalf("活跃间隔文案=%v", err)
	}
	idle := base
	idle.IdleIntervalMinutes = 4
	if err := validateSchedule(idle); err == nil || err.Error() != "空闲检查间隔必须是 5 到 10080 的整数分钟" {
		t.Fatalf("空闲间隔文案=%v", err)
	}
	joint := base
	joint.IdleIntervalMinutes = 9
	if err := validateSchedule(joint); err == nil || err.Error() != "空闲检查间隔不能小于活跃检查间隔" {
		t.Fatalf("联合校验文案=%v", err)
	}
	count := base
	count.PenaltyFailureThreshold = 0
	if err := validateSchedule(count); err == nil || err.Error() != "连续不达标处罚次数必须是 1 到 5 的整数" {
		t.Fatalf("次数文案=%v", err)
	}
	// 边界 5 / 10080 与次数 1 / 5 均合法。
	edge := base
	edge.ActiveIntervalMinutes, edge.IdleIntervalMinutes, edge.PenaltyFailureThreshold = 5, 5, 1
	if err := validateSchedule(edge); err != nil {
		t.Fatalf("下限边界必须合法: %v", err)
	}
	edge2 := base
	edge2.ActiveIntervalMinutes, edge2.IdleIntervalMinutes, edge2.PenaltyFailureThreshold = 10080, 10080, 5
	if err := validateSchedule(edge2); err != nil {
		t.Fatalf("上限边界必须合法: %v", err)
	}
	// PATCH 校验只查已提交字段的范围，文案同契约。
	if err := validateSchedulePatch(QualitySchedulePatch{ExpectedRevision: 1, ActiveIntervalMinutes: ptrInt(4)}); err == nil || err.Error() != "活跃检查间隔必须是 5 到 10080 的整数分钟" {
		t.Fatalf("patch 活跃间隔文案=%v", err)
	}
	if err := validateSchedulePatch(QualitySchedulePatch{ExpectedRevision: 1, IdleIntervalMinutes: ptrInt(10081)}); err == nil || err.Error() != "空闲检查间隔必须是 5 到 10080 的整数分钟" {
		t.Fatalf("patch 空闲间隔文案=%v", err)
	}
	if err := validateSchedulePatch(QualitySchedulePatch{ExpectedRevision: 1, PenaltyFailureThreshold: ptrInt(6)}); err == nil || err.Error() != "连续不达标处罚次数必须是 1 到 5 的整数" {
		t.Fatalf("patch 次数文案=%v", err)
	}
	if err := validateSchedulePatch(QualitySchedulePatch{ExpectedRevision: 1, PenaltyFailureThreshold: ptrInt(2), RecoveryIntervalMinutes: ptrInt(10)}); err != nil {
		t.Fatalf("patch 次数字段单独提交必须合法: %v", err)
	}
}

// ---- 纯函数：连续计数分类 ----

// w52ScheduledResult 构造 completed 结果的判定键集合（runtime 在
// RunResult.Data 写入的四个键 + 恢复门槛所需六键）。
func w52ScheduledResult(status string, thresholdFailure, confirmationPending, hardFailure, unverified bool, score int) RunResult {
	return RunResult{RunID: "run-w52", Status: status, Data: map[string]any{
		"level": "uncertain", "score": score, "message": "", "scoreAvailable": true,
		"scoreComplete": true, "scoreBasis": "composite", "evidenceFormed": true, "trustFormed": true,
		"modelCheckUnverified": unverified, "hardFailure": hardFailure,
		"thresholdFailure": thresholdFailure, "confirmationPending": confirmationPending,
	}}
}

func TestW52ScheduledFailureCountNextClassification(t *testing.T) {
	// threshold 沿用 payload 冻结的处罚阈值（40..100）；runResultRecoveryEligible
	// 对越界阈值 fail-closed，分类测试用真实边界值 70。
	const threshold, before = 70, 1
	// 待确认的阈值不达标 → increment：计数 = before+1。
	if got := scheduledFailureCountNext(w52ScheduledResult(string(RunCompleted), true, true, false, false, 40), threshold, before); got.class != scheduleCountIncrement || got.next != 2 {
		t.Fatalf("pending want increment/2, got %s/%d", got.class, got.next)
	}
	// 已确认处罚（thresholdFailure 且未待确认）→ reset 0。
	if got := scheduledFailureCountNext(w52ScheduledResult(string(RunCompleted), true, false, false, false, 40), threshold, before); got.class != scheduleCountReset || got.next != 0 {
		t.Fatalf("confirmed want reset/0, got %s/%d", got.class, got.next)
	}
	// 已验证独立硬失败 → reset 0（不走计数，一次即罚后归零）。
	if got := scheduledFailureCountNext(w52ScheduledResult(string(RunCompleted), false, false, true, false, 90), threshold, before); got.class != scheduleCountReset || got.next != 0 {
		t.Fatalf("verified hard failure want reset/0, got %s/%d", got.class, got.next)
	}
	// 有效达标 → reset 0。
	if got := scheduledFailureCountNext(w52ScheduledResult(string(RunCompleted), false, false, false, false, 90), threshold, before); got.class != scheduleCountReset || got.next != 0 {
		t.Fatalf("recovery eligible want reset/0, got %s/%d", got.class, got.next)
	}
	// failed / canceled → unchanged。
	for _, status := range []string{string(RunFailed), string(RunCanceled)} {
		if got := scheduledFailureCountNext(w52ScheduledResult(status, true, true, false, false, 40), threshold, before); got.class != scheduleCountUnchanged || got.next != before {
			t.Fatalf("status %s want unchanged/%d, got %s/%d", status, before, got.class, got.next)
		}
	}
	// 未验证且分数低于阈值 → 不计数也不清零。
	if got := scheduledFailureCountNext(w52ScheduledResult(string(RunCompleted), false, false, false, true, 40), threshold, before); got.class != scheduleCountUnchanged || got.next != before {
		t.Fatalf("unverified low score want unchanged, got %s/%d", got.class, got.next)
	}
	// 未验证且带独立硬失败 → 不计数不清零（不得按硬失败归零）。
	if got := scheduledFailureCountNext(w52ScheduledResult(string(RunCompleted), false, false, true, true, 40), threshold, before); got.class != scheduleCountUnchanged || got.next != before {
		t.Fatalf("unverified hard failure want unchanged, got %s/%d", got.class, got.next)
	}
	// unavailable（不可用）→ unchanged。
	unavailableData := w52ScheduledResult(string(RunCompleted), false, false, false, false, 40).Data.(map[string]any)
	unavailableData["level"] = "unavailable"
	if got := scheduledFailureCountNext(RunResult{RunID: "run-w52", Status: string(RunCompleted), Data: unavailableData}, threshold, before); got.class != scheduleCountUnchanged || got.next != before {
		t.Fatalf("unavailable want unchanged, got %s/%d", got.class, got.next)
	}
	// Data 缺键 → fail-safe unchanged。
	if got := scheduledFailureCountNext(RunResult{RunID: "run-w52", Status: string(RunCompleted)}, threshold, before); got.class != scheduleCountUnchanged || got.next != before {
		t.Fatalf("missing data want unchanged, got %s/%d", got.class, got.next)
	}
	if got := scheduledFailureCountNext(RunResult{RunID: "run-w52", Status: string(RunCompleted), Data: "not-a-map"}, threshold, before); got.class != scheduleCountUnchanged || got.next != before {
		t.Fatalf("non-map data want unchanged, got %s/%d", got.class, got.next)
	}
}

func TestW52ScheduleActiveWindowMinutes(t *testing.T) {
	for activeMinutes, want := range map[int]int{5: 10, 10: 10, 11: 11, 30: 30, 10080: 10080} {
		if got := scheduleActiveWindowMinutes(activeMinutes); got != want {
			t.Fatalf("window(%d)=%d, want %d", activeMinutes, got, want)
		}
	}
}

// ---- PG：计划管理生命周期（校验 / 存量 5 下限边界 / 计数清零） ----

func w52ManagerFixtureDDL() []string {
	return []string{
		`CREATE TABLE model_quality_policies (system_account_id TEXT PRIMARY KEY,revision INTEGER,manual_enforcement_enabled INTEGER,penalty_threshold INTEGER,penalty_action TEXT,recovery_interval_minutes INTEGER,created_at TEXT,updated_at TEXT,custom_question_ids TEXT)`,
		`CREATE TABLE accounts (id TEXT PRIMARY KEY,system_account_id TEXT,name TEXT,connection_driver_code TEXT,health_check_connection_id TEXT,health_check_endpoint_mode TEXT,credentials_encrypted TEXT,last_used_at TEXT,deleted_at TEXT,authorization_instance_authorization_id TEXT,status TEXT NOT NULL DEFAULT 'active')`,
		`CREATE TABLE account_connections (id TEXT PRIMARY KEY,account_id TEXT,connection_preset_code TEXT,protocol_surface_code TEXT,base_url TEXT,enabled INTEGER)`,
		`CREATE TABLE account_supported_models (account_id TEXT,id TEXT,upstream_model TEXT,match_mode TEXT,catalog_model_id TEXT,PRIMARY KEY (account_id, id))`,
		`CREATE TABLE account_entry_mappings (id TEXT PRIMARY KEY,account_id TEXT,source_model TEXT,source_match_mode TEXT,source_endpoint_family TEXT,target_connection_id TEXT,target_supported_model_id TEXT,target_endpoint_family TEXT,enabled INTEGER)`,
		`CREATE TABLE account_quality_enforcements (account_id TEXT PRIMARY KEY,action TEXT,state TEXT,recovery_due_at TEXT)`,
		`CREATE TABLE model_quality_schedules (id TEXT PRIMARY KEY,system_account_id TEXT,account_id TEXT,model TEXT,active_interval_minutes INTEGER,idle_interval_minutes INTEGER,penalty_failure_threshold INTEGER,consecutive_failures INTEGER,penalty_threshold INTEGER,penalty_action TEXT,recovery_interval_minutes INTEGER,enabled INTEGER,revision INTEGER,next_run_at TEXT,lease_owner TEXT,lease_until TEXT,last_run_id TEXT,last_run_at TEXT,last_run_status TEXT,created_at TEXT,updated_at TEXT,custom_question_ids TEXT,UNIQUE(system_account_id,account_id))`,
	}
}

func w52SeedCheckableAccount(t *testing.T, db *sql.DB, id, systemID, lastUsedAt string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO accounts (id,system_account_id,name,connection_driver_code,health_check_connection_id,health_check_endpoint_mode,credentials_encrypted,last_used_at,status) VALUES (?,?,?,?,?,?,?,?, 'active')`, id, systemID, id, "gpt", "conn-"+id, "responses_json", testCredentialEnvelope(t, "secret", `{"api_key":"key","supported_endpoint_modes":["responses_json","responses_sse"]}`), lastUsedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES (?,?,?,'https://quality.invalid/v1',1)`, "conn-"+id, id, "gpt_openai_v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO account_supported_models (account_id,id,upstream_model,match_mode) VALUES (?,?,'gpt-5.6-sol','exact')`, id, "asm-"+id); err != nil {
		t.Fatal(err)
	}
}

func TestW52QualityManagerTieredScheduleLifecycle(t *testing.T) {
	db, err := openPGTestDB(t)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, ddl := range w52ManagerFixtureDDL() {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	w52SeedCheckableAccount(t, db, "acct", "sys", "")
	w52SeedCheckableAccount(t, db, "acct-active", "sys", time.Now().UTC().Add(-5*time.Minute).Format(time.RFC3339Nano))
	m, err := NewBusinessQualityManager(db)
	if err != nil {
		t.Fatal(err)
	}
	m.SetCredentialSecret("secret")
	ctx := context.Background()
	input := func(accountID string, active, idle, count int) QualityScheduleInput {
		return QualityScheduleInput{AccountID: accountID, Model: "gpt-5.6-sol", ActiveIntervalMinutes: active, IdleIntervalMinutes: idle, PenaltyFailureThreshold: count, PenaltyThreshold: 70, PenaltyAction: "fallback", RecoveryIntervalMinutes: 10}
	}
	// 四条拒绝文案经 CreateSchedule 逐字透出。
	if _, err := m.CreateSchedule(ctx, "sys", input("acct", 4, 60, 2)); err == nil || err.Error() != "活跃检查间隔必须是 5 到 10080 的整数分钟" {
		t.Fatalf("create active message=%v", err)
	}
	if _, err := m.CreateSchedule(ctx, "sys", input("acct", 60, 4, 2)); err == nil || err.Error() != "空闲检查间隔必须是 5 到 10080 的整数分钟" {
		t.Fatalf("create idle message=%v", err)
	}
	if _, err := m.CreateSchedule(ctx, "sys", input("acct", 60, 10, 2)); err == nil || err.Error() != "空闲检查间隔不能小于活跃检查间隔" {
		t.Fatalf("create joint message=%v", err)
	}
	if _, err := m.CreateSchedule(ctx, "sys", input("acct", 10, 60, 6)); err == nil || err.Error() != "连续不达标处罚次数必须是 1 到 5 的整数" {
		t.Fatalf("create count message=%v", err)
	}
	// 创建成功：空闲账户首次排期取空闲间隔；活跃账户取活跃间隔；计数 0。
	created, err := m.CreateSchedule(ctx, "sys", input("acct", 10, 60, 2))
	if err != nil {
		t.Fatal(err)
	}
	if created.ActiveIntervalMinutes != 10 || created.IdleIntervalMinutes != 60 || created.PenaltyFailureThreshold != 2 || created.ConsecutiveFailures != 0 {
		t.Fatalf("created view=%+v", created)
	}
	var nextRunAt string
	if err := db.QueryRow(`SELECT next_run_at FROM model_quality_schedules WHERE id=?`, created.ID).Scan(&nextRunAt); err != nil {
		t.Fatal(err)
	}
	if want := time.Now().UTC().Add(60 * time.Minute); absTimeDiff(nextRunAt, want) > 2*time.Minute {
		t.Fatalf("idle account first schedule next_run_at=%s, want ~%s", nextRunAt, want.Format(time.RFC3339Nano))
	}
	createdActive, err := m.CreateSchedule(ctx, "sys", input("acct-active", 10, 60, 2))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT next_run_at FROM model_quality_schedules WHERE id=?`, createdActive.ID).Scan(&nextRunAt); err != nil {
		t.Fatal(err)
	}
	if want := time.Now().UTC().Add(10 * time.Minute); absTimeDiff(nextRunAt, want) > 2*time.Minute {
		t.Fatalf("active account first schedule next_run_at=%s, want ~%s", nextRunAt, want.Format(time.RFC3339Nano))
	}
	// 存量计划（升级回填后原间隔不足 5 的行已抬到 5，两档下限即 5）的
	// PATCH 边界：仅启停成功且间隔不变；提交间隔 < 5 被拒；只提交空闲档时
	// 联合校验通过。
	if _, err := db.Exec(`INSERT INTO model_quality_schedules (id,system_account_id,account_id,model,active_interval_minutes,idle_interval_minutes,penalty_failure_threshold,consecutive_failures,penalty_threshold,penalty_action,recovery_interval_minutes,enabled,revision,next_run_at,created_at,updated_at) VALUES ('mqs-legacy','sys','acct-legacy','gpt-5.6-sol',5,5,2,0,70,'fallback',10,1,1,?,?,'')`, time.Now().UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	w52SeedCheckableAccount(t, db, "acct-legacy", "sys", "")
	disabled := false
	legacyPatched, err := m.PatchSchedule(ctx, "sys", "mqs-legacy", QualitySchedulePatch{ExpectedRevision: 1, Enabled: &disabled})
	if err != nil || legacyPatched.ActiveIntervalMinutes != 5 || legacyPatched.IdleIntervalMinutes != 5 || legacyPatched.ConsecutiveFailures != 0 {
		t.Fatalf("legacy enable-only patch=%+v err=%v", legacyPatched, err)
	}
	below := 2
	if _, err := m.PatchSchedule(ctx, "sys", "mqs-legacy", QualitySchedulePatch{ExpectedRevision: legacyPatched.Revision, ActiveIntervalMinutes: &below}); err == nil || err.Error() != "活跃检查间隔必须是 5 到 10080 的整数分钟" {
		t.Fatalf("legacy interval<5 patch=%v", err)
	}
	idleOnly := 8
	legacyIdle, err := m.PatchSchedule(ctx, "sys", "mqs-legacy", QualitySchedulePatch{ExpectedRevision: legacyPatched.Revision, IdleIntervalMinutes: &idleOnly})
	if err != nil || legacyIdle.IdleIntervalMinutes != 8 || legacyIdle.ActiveIntervalMinutes != 5 {
		t.Fatalf("legacy idle-only patch=%+v err=%v", legacyIdle, err)
	}
	// 任意实际写入的保存清零计数；同值 PATCH 零写入不清零。
	if _, err := db.Exec(`UPDATE model_quality_schedules SET consecutive_failures=3, revision=5, enabled=1 WHERE id=?`, created.ID); err != nil {
		t.Fatal(err)
	}
	resetView, err := m.PatchSchedule(ctx, "sys", created.ID, QualitySchedulePatch{ExpectedRevision: 5, Enabled: &disabled})
	if err != nil || resetView.ConsecutiveFailures != 0 || resetView.Revision != 6 {
		t.Fatalf("save must clear counter: view=%+v err=%v", resetView, err)
	}
	if _, err := db.Exec(`UPDATE model_quality_schedules SET consecutive_failures=4, revision=7, enabled=1 WHERE id=?`, created.ID); err != nil {
		t.Fatal(err)
	}
	enabled := true
	if _, err := m.PatchSchedule(ctx, "sys", created.ID, QualitySchedulePatch{ExpectedRevision: 7, Enabled: &enabled}); err != nil {
		t.Fatal(err)
	}
	var counter int
	var revision int
	if err := db.QueryRow(`SELECT consecutive_failures, revision FROM model_quality_schedules WHERE id=?`, created.ID).Scan(&counter, &revision); err != nil {
		t.Fatal(err)
	}
	if counter != 4 || revision != 7 {
		t.Fatalf("same-value patch must not write: counter=%d revision=%d", counter, revision)
	}
	// PATCH 单档联合校验（合并当前值后）：当前 10/60，只提交 idle=5 被拒；
	// idle=60 同值与 idle=90 单独提交均放行。
	if _, err := m.PatchSchedule(ctx, "sys", created.ID, QualitySchedulePatch{ExpectedRevision: 7, IdleIntervalMinutes: ptrInt(5)}); err == nil || err.Error() != "空闲检查间隔不能小于活跃检查间隔" {
		t.Fatalf("patch joint message=%v", err)
	}
	widened := 90
	patchedWide, err := m.PatchSchedule(ctx, "sys", created.ID, QualitySchedulePatch{ExpectedRevision: 7, IdleIntervalMinutes: &widened})
	if err != nil || patchedWide.IdleIntervalMinutes != 90 || patchedWide.ActiveIntervalMinutes != 10 {
		t.Fatalf("idle-only widen=%+v err=%v", patchedWide, err)
	}
}

// absTimeDiff 解析 RFC3339Nano 时间串并返回与 want 的绝对差；解析失败返回大值。
func absTimeDiff(text string, want time.Time) time.Duration {
	parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(text))
	if err != nil {
		return time.Hour
	}
	d := parsed.Sub(want)
	if d < 0 {
		d = -d
	}
	return d
}

// ---- PG：完成回写选档与连续计数（completeScheduledAt 单语句 UPDATE） ----

func w52SchedulerFixtureDDL() []string {
	return []string{
		`CREATE TABLE juhe_business.accounts (id TEXT PRIMARY KEY,connection_driver_code TEXT,config_revision INTEGER,dispatch_revision INTEGER,deleted_at TEXT,authorization_instance_authorization_id TEXT,authorization_instance_source_account_id TEXT,status TEXT,health_check_endpoint_mode TEXT,background_probe_enabled INTEGER,last_used_at TEXT)`,
		`CREATE TABLE juhe_business.model_quality_schedules (id TEXT PRIMARY KEY,revision INTEGER,system_account_id TEXT,account_id TEXT,model TEXT,active_interval_minutes INTEGER,idle_interval_minutes INTEGER,penalty_failure_threshold INTEGER,consecutive_failures INTEGER,penalty_threshold INTEGER,penalty_action TEXT,recovery_interval_minutes INTEGER,enabled INTEGER,next_run_at TEXT,lease_owner TEXT,lease_until TEXT,last_run_id TEXT,last_run_at TEXT,last_run_status TEXT,updated_at TEXT,custom_question_ids TEXT)`,
	}
}

func w52SeedClaimedSchedule(t *testing.T, db *sql.DB, id, accountID string, lastUsedAt any, activeMinutes, idleMinutes, count, before, revision int, now time.Time) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO juhe_business.accounts (id,connection_driver_code,config_revision,dispatch_revision,deleted_at,authorization_instance_authorization_id,status,background_probe_enabled,last_used_at) VALUES (?,'gpt',4,1,NULL,NULL,'active',1,?)`, accountID, lastUsedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO juhe_business.model_quality_schedules (id,revision,system_account_id,account_id,model,active_interval_minutes,idle_interval_minutes,penalty_failure_threshold,consecutive_failures,penalty_threshold,penalty_action,recovery_interval_minutes,enabled,next_run_at,lease_owner,lease_until,updated_at) VALUES (?,?,'sys',?,'gpt-5.6-sol',?,?,?,?,70,'fallback',15,1,?,?,?,'')`,
		id, revision, accountID, activeMinutes, idleMinutes, count, before, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "gateway-1#claim-w52", now.Add(6*time.Minute).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
}

func w52CompletePayload(id string, revision, activeMinutes, idleMinutes, count, before int) ScheduledPayload {
	return ScheduledPayload{SystemAccountID: "sys", ActorSystemAccountID: "sys", TargetType: "account", TargetID: "acct-" + id, Model: "gpt-5.6-sol", ProviderCode: "gpt", Threshold: 70, PenaltyAction: "fallback", ConfigRevision: "4", DispatchRevision: 1, SourceConfigRevision: "4", SourceDispatchRevision: 1, PolicyRevision: strconv.Itoa(revision), IdentityKey: "sys:acct:" + id, ScheduleID: id, OwnerID: "gateway-1#claim-w52", ScheduleRevision: revision, ActiveIntervalMinutes: activeMinutes, IdleIntervalMinutes: idleMinutes, PenaltyFailureThreshold: count, ConsecutiveFailuresBefore: before, LeaseSeconds: 360}
}

func TestW52CompleteScheduledTierSelectionAndCount(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	pending := w52ScheduledResult(string(RunCompleted), true, true, false, false, 40)
	confirmed := w52ScheduledResult(string(RunCompleted), true, false, false, false, 40)
	passed := w52ScheduledResult(string(RunCompleted), false, false, false, false, 90)
	unverifiedHard := w52ScheduledResult(string(RunCompleted), false, false, true, true, 40)
	unverifiedHardData := unverifiedHard.Data.(map[string]any)
	unverifiedHardData["level"] = "suspicious"
	unverifiedHard = RunResult{RunID: unverifiedHard.RunID, Status: unverifiedHard.Status, Data: unverifiedHardData}
	neverVerified := w52ScheduledResult(string(RunCompleted), false, false, false, true, 40)
	cases := []struct {
		name        string
		lastUsedAgo time.Duration // 负值表示 NULL
		active      int
		idle        int
		before      int
		result      RunResult
		wantNext    time.Time
		wantCount   int
	}{
		{"pending forces active tier even when idle", -time.Minute, 10, 60, 0, pending, now.Add(10 * time.Minute), 1},
		{"active account uses active tier", 5 * time.Minute, 10, 60, 2, confirmed, now.Add(10 * time.Minute), 0},
		{"idle account uses idle tier", 30 * time.Minute, 10, 60, 0, confirmed, now.Add(60 * time.Minute), 0},
		{"window scales with active interval", 20 * time.Minute, 30, 60, 0, confirmed, now.Add(30 * time.Minute), 0},
		{"short window falls back to idle", 20 * time.Minute, 10, 60, 0, confirmed, now.Add(60 * time.Minute), 0},
		{"null last_used_at uses idle tier", -time.Minute, 10, 60, 0, confirmed, now.Add(60 * time.Minute), 0},
		{"equal tiers behave the same", -time.Minute, 15, 15, 0, confirmed, now.Add(15 * time.Minute), 0},
		{"recovery eligible resets counter", 5 * time.Minute, 10, 60, 3, passed, now.Add(10 * time.Minute), 0},
		{"unchanged keeps counter", -time.Minute, 10, 60, 3, w52ScheduledResult(string(RunFailed), true, true, false, false, 40), now.Add(60 * time.Minute), 3},
		{"unverified hard failure neither counts nor clears", -time.Minute, 10, 60, 2, unverifiedHard, now.Add(60 * time.Minute), 2},
		{"unverified low score keeps counter", -time.Minute, 10, 60, 2, neverVerified, now.Add(60 * time.Minute), 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, err := openPGTestDB(t)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			for _, ddl := range w52SchedulerFixtureDDL() {
				if _, err := db.Exec(ddl); err != nil {
					t.Fatal(err)
				}
			}
			var lastUsed any
			if tc.lastUsedAgo > 0 {
				lastUsed = now.Add(-tc.lastUsedAgo).Format(time.RFC3339Nano)
			}
			w52SeedClaimedSchedule(t, db, "sch", "acct-"+tc.name, lastUsed, tc.active, tc.idle, 2, tc.before, 1, now)
			source := &BusinessSchedulerSource{Business: db, OwnerID: "gateway-1"}
			payload := w52CompletePayload("sch", 1, tc.active, tc.idle, 2, tc.before)
			if err := source.completeScheduledAt(context.Background(), payload, tc.result, now); err != nil {
				t.Fatalf("complete: %v", err)
			}
			var next string
			var count int
			if err := db.QueryRow(`SELECT next_run_at, consecutive_failures FROM juhe_business.model_quality_schedules WHERE id='sch'`).Scan(&next, &count); err != nil {
				t.Fatal(err)
			}
			if absTimeDiff(next, tc.wantNext) > time.Second {
				t.Fatalf("next_run_at=%s, want %s", next, tc.wantNext.Format(time.RFC3339Nano))
			}
			if count != tc.wantCount {
				t.Fatalf("consecutive_failures=%d, want %d", count, tc.wantCount)
			}
			var lease sql.NullString
			if err := db.QueryRow(`SELECT lease_owner FROM juhe_business.model_quality_schedules WHERE id='sch'`).Scan(&lease); err != nil || lease.Valid {
				t.Fatalf("lease must be cleared on completion: lease=%v err=%v", lease, err)
			}
		})
	}
	t.Run("stale revision rejects completion write", func(t *testing.T) {
		db, err := openPGTestDB(t)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for _, ddl := range w52SchedulerFixtureDDL() {
			if _, err := db.Exec(ddl); err != nil {
				t.Fatal(err)
			}
		}
		w52SeedClaimedSchedule(t, db, "sch", "acct-stale", nil, 10, 60, 2, 1, 1, now)
		if _, err := db.Exec(`UPDATE juhe_business.model_quality_schedules SET revision=2 WHERE id='sch'`); err != nil {
			t.Fatal(err)
		}
		source := &BusinessSchedulerSource{Business: db, OwnerID: "gateway-1"}
		payload := w52CompletePayload("sch", 1, 10, 60, 2, 1)
		if err := source.completeScheduledAt(context.Background(), payload, confirmed, now); err == nil || !strings.Contains(err.Error(), "stale") {
			t.Fatalf("stale completion must be rejected: %v", err)
		}
		var count int
		if err := db.QueryRow(`SELECT consecutive_failures FROM juhe_business.model_quality_schedules WHERE id='sch'`).Scan(&count); err != nil || count != 1 {
			t.Fatalf("stale completion must not write counter: count=%d err=%v", count, err)
		}
	})
}

// TestW52MinInterval5PlanClaimCompleteCycle 验证下限间隔 5 分钟的存量计划
// （升级回填后两档下限即 5）完整生命周期：claim 领取 → 执行 → 完成回写
// 成功，pending 结果按活跃档排期 next_run_at。
func TestW52MinInterval5PlanClaimCompleteCycle(t *testing.T) {
	db, err := openPGTestDB(t)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, ddl := range w52SchedulerFixtureDDL() {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	w52SeedClaimedSchedule(t, db, "sch-legacy", "acct-legacy", nil, 5, 5, 2, 0, 1, now)
	// 释放 claim 预置租约，改由真实 claim 领取。
	if _, err := db.Exec(`UPDATE juhe_business.model_quality_schedules SET lease_owner=NULL, lease_until=NULL WHERE id='sch-legacy'`); err != nil {
		t.Fatal(err)
	}
	source := &BusinessSchedulerSource{Business: db, Store: &Store{}, OwnerID: "gateway-1", Lease: 6 * time.Minute}
	tasks, err := source.Claim(context.Background(), SchedulerScheduled, now, 5)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("claim=%d err=%v", len(tasks), err)
	}
	var payload ScheduledPayload
	if err := json.Unmarshal(tasks[0].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.ActiveIntervalMinutes != 5 || payload.IdleIntervalMinutes != 5 || payload.PenaltyFailureThreshold != 2 || payload.ConsecutiveFailuresBefore != 0 {
		t.Fatalf("legacy payload=%+v（升级回填后两档下限 5，守卫不得拒绝）", payload)
	}
	pending := w52ScheduledResult(string(RunCompleted), true, true, false, false, 40)
	if err := source.CompleteScheduled(context.Background(), payload, pending); err != nil {
		t.Fatalf("legacy complete: %v", err)
	}
	var count int
	var next string
	if err := db.QueryRow(`SELECT consecutive_failures, next_run_at FROM juhe_business.model_quality_schedules WHERE id='sch-legacy'`).Scan(&count, &next); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("legacy counter=%d, want 1（待确认计数回写）", count)
	}
	if absTimeDiff(next, now.Add(5*time.Minute)) > 2*time.Minute {
		t.Fatalf("legacy next_run_at=%s, want ~%s", next, now.Add(5*time.Minute).Format(time.RFC3339Nano))
	}
}

// ---- PG：runtime 待确认 / 确认处罚矩阵 ----

func TestW52RuntimeConfirmationPendingThenConfirmed(t *testing.T) {
	// 题库唯一质量分：两题均判失败 → 综合分 0 < 70，构成真实阈值不达标。
	questions := []modelcheckprobe.QuizQuestion{
		{ID: "q1", Title: "题一", Question: "QUESTION-ONE：1+1=?", ReferenceAnswer: "2"},
		{ID: "q2", Title: "题二", Question: "QUESTION-TWO：天空颜色", ReferenceAnswer: "蓝色"},
	}
	runtime, store := qbQuizRuntimeFixtureWithHandler(t, questions, rev49ContractProbeHandler)
	defer store.Close()
	store.HealthStatHour = mustHealthStatHourFunc(t, "UTC")
	enforcement := &countingEnforcement{}
	runtime.Projector = &QualityProjector{Store: store, Enforcement: enforcement}
	request := func(before int) RunRequest {
		return RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", ProviderCode: "gpt", Threshold: 70, TriggerKind: "scheduled", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", CustomQuestionIds: []string{"q1", "q2"}, PenaltyFailureThreshold: 2, ConsecutiveFailuresBefore: before}
	}
	readDecision := func(t *testing.T, runID string) map[string]any {
		t.Helper()
		var raw string
		if err := store.db.QueryRow(j3bQ(`SELECT quality_decision_json FROM model_check_runs WHERE id=?`), runID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		fields := map[string]any{}
		if err := json.Unmarshal([]byte(raw), &fields); err != nil {
			t.Fatal(err)
		}
		return fields
	}
	// 第一次不达标：待确认——不处罚、不写健康事实、计数记 1。
	result, err := runtime.Run(context.Background(), request(0))
	if err != nil || result.Status != string(RunCompleted) {
		t.Fatalf("first run=%+v err=%v", result, err)
	}
	data, _ := result.Data.(map[string]any)
	if data["thresholdFailure"] != true || data["confirmationPending"] != true {
		t.Fatalf("first run data=%v", data)
	}
	if got, ok := data["consecutiveFailures"].(int); !ok || got != 1 {
		t.Fatalf("first run consecutiveFailures=%v, want 1", data["consecutiveFailures"])
	}
	fields := readDecision(t, result.RunID)
	if fields["triggered"] != false || fields["result"] != "not_triggered" || fields["confirmationPending"] != true || fields["consecutiveFailures"] != float64(1) || fields["penaltyFailureThreshold"] != float64(2) {
		t.Fatalf("pending decision=%+v", fields)
	}
	if message, _ := fields["message"].(string); !strings.Contains(message, "连续第 1/2 次不达标") || !strings.Contains(message, "未触发处罚") {
		t.Fatalf("pending message=%q", message)
	}
	var facts int
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM account_quality_health_hourly`)).Scan(&facts); err != nil || facts != 0 {
		t.Fatalf("pending run must not write health facts: facts=%d err=%v", facts, err)
	}
	if enforcement.calls != 0 {
		t.Fatalf("pending run must not enforce: calls=%d", enforcement.calls)
	}
	var snapshot string
	if err := store.db.QueryRow(j3bQ(`SELECT policy_snapshot_json FROM model_check_runs WHERE id=?`), result.RunID).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	snap := map[string]any{}
	if err := json.Unmarshal([]byte(snapshot), &snap); err != nil {
		t.Fatal(err)
	}
	if snap["penaltyFailureThreshold"] != float64(2) || snap["consecutiveFailuresBefore"] != float64(0) {
		t.Fatalf("policy snapshot=%+v", snap)
	}
	// 第二次不达标（before=1）：凑够 2 次 → 确认处罚并写质量失败小时事实。
	result2, err := runtime.Run(context.Background(), request(1))
	if err != nil || result2.Status != string(RunCompleted) {
		t.Fatalf("second run=%+v err=%v", result2, err)
	}
	data2, _ := result2.Data.(map[string]any)
	if data2["thresholdFailure"] != true || data2["confirmationPending"] != false {
		t.Fatalf("second run data=%v", data2)
	}
	fields2 := readDecision(t, result2.RunID)
	if fields2["triggered"] != true || fields2["confirmationPending"] != false || fields2["consecutiveFailures"] != float64(2) || fields2["result"] != "applied" {
		t.Fatalf("confirmed decision=%+v", fields2)
	}
	if enforcement.calls != 1 {
		t.Fatalf("confirmed run must enforce once: calls=%d", enforcement.calls)
	}
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM account_quality_health_hourly`)).Scan(&facts); err != nil || facts != 1 {
		t.Fatalf("confirmed run must write health fact: facts=%d err=%v", facts, err)
	}
	// 阈值 1 等价旧行为：一次不达标即处罚（before=0, N=1）。
	result3, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", ProviderCode: "gpt", Threshold: 70, TriggerKind: "scheduled", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", CustomQuestionIds: []string{"q1", "q2"}, PenaltyFailureThreshold: 1, ConsecutiveFailuresBefore: 0})
	if err != nil || result3.Status != string(RunCompleted) {
		t.Fatalf("threshold-1 run=%+v err=%v", result3, err)
	}
	fields3 := readDecision(t, result3.RunID)
	if fields3["triggered"] != true || fields3["confirmationPending"] != false || fields3["consecutiveFailures"] != float64(1) || fields3["result"] != "applied" {
		t.Fatalf("threshold-1 decision=%+v", fields3)
	}
	if enforcement.calls != 2 {
		t.Fatalf("threshold-1 run must enforce: calls=%d", enforcement.calls)
	}
	// 手工检测行为不变：一次即罚，决策连续计数键保持 null（契约 int|null）。
	manual := request(0)
	manual.TriggerKind = "manual"
	manual.ManualEnforcementEnabled = true
	manual.OwnPhysicalAccount = true
	manual.PenaltyFailureThreshold = 0
	manual.ConsecutiveFailuresBefore = 0
	result4, err := runtime.Run(context.Background(), manual)
	if err != nil || result4.Status != string(RunCompleted) {
		t.Fatalf("manual run=%+v err=%v", result4, err)
	}
	fields4 := readDecision(t, result4.RunID)
	if fields4["triggered"] != true || fields4["confirmationPending"] != false || fields4["result"] != "applied" {
		t.Fatalf("manual decision=%+v", fields4)
	}
	if v, ok := fields4["consecutiveFailures"]; !ok || v != nil {
		t.Fatalf("manual decision consecutiveFailures=%v, want null", fields4["consecutiveFailures"])
	}
	if v, ok := fields4["penaltyFailureThreshold"]; !ok || v != nil {
		t.Fatalf("manual decision penaltyFailureThreshold=%v, want null", fields4["penaltyFailureThreshold"])
	}
}

func TestW52RuntimeVerifiedHardFailurePenalizesOnce(t *testing.T) {
	// 已验证独立硬失败不走计数：N=5、before=0 仍一次即罚，决策计数归 0。
	questions := []modelcheckprobe.QuizQuestion{
		{ID: "q1", Title: "题一", Question: "QUESTION-ONE：1+1=?", ReferenceAnswer: "2"},
	}
	// 响应 model 恒为未声明的其他模型 → undeclared_mismatch 硬失败。
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		text := "OK-MODEL-CHECK"
		if strings.Contains(string(body), "Reference answer:") {
			_, _ = w.Write([]byte(`{"model":"other-model","output_text":"{\"verdict\":\"fail\",\"reason\":\"答案与参考不符\"}","usage":{"total_tokens":2}}`))
			return
		}
		if strings.Contains(string(body), "STREAM-OK") {
			text = "STREAM-OK"
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"other-model","output_text":"` + text + `","usage":{"total_tokens":2}}`))
	})
	runtime, store := qbQuizRuntimeFixtureWithHandler(t, questions, handler)
	defer store.Close()
	store.HealthStatHour = mustHealthStatHourFunc(t, "UTC")
	enforcement := &countingEnforcement{}
	runtime.Projector = &QualityProjector{Store: store, Enforcement: enforcement}
	result, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", ProviderCode: "gpt", Threshold: 70, TriggerKind: "scheduled", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", CustomQuestionIds: []string{"q1"}, PenaltyFailureThreshold: 5, ConsecutiveFailuresBefore: 0})
	if err != nil || result.Status != string(RunCompleted) {
		t.Fatalf("hard failure run=%+v err=%v", result, err)
	}
	var raw string
	if err := store.db.QueryRow(j3bQ(`SELECT quality_decision_json FROM model_check_runs WHERE id=?`), result.RunID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	fields := map[string]any{}
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatal(err)
	}
	if fields["triggered"] != true || fields["hardFailure"] != true || fields["confirmationPending"] != false || fields["consecutiveFailures"] != float64(0) {
		t.Fatalf("hard failure decision=%+v", fields)
	}
	if enforcement.calls != 1 {
		t.Fatalf("hard failure must enforce once: calls=%d", enforcement.calls)
	}
}

// ---- PG：健康重试扫描跳过待确认运行 ----

func TestW52ListHealthSyncRetriesSkipsConfirmationPending(t *testing.T) {
	// confirmationPending=true 的待确认运行与 modelCheckUnverified 同口径
	// 跳过（设计 §7.3）：这是防止待确认不达标经 ProjectTrust 失败重试绕过
	// 连续确认的唯一防线。
	db := newJ3BPGDatabase(t, j3bRetryRunsFixtureDDL(), j3bSchedulerTasksProdDDL())
	defer db.Close()
	finished := "2026-08-27T10:15:00Z"
	if _, err := db.Exec(j3bQ(`INSERT INTO model_check_runs VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`),
		"run-pending", "completed", "acct-pending", "sys-pending", "openai", "gpt-5.6", "full", "failure", 20, 100, nil,
		`{"revision":"policy-pending","threshold":70,"action":"quality_isolate","recoveryIntervalMinutes":10}`,
		`{"evidenceFormed":true,"trustFormed":true,"confirmationPending":true,"penaltyFailureThreshold":2,"consecutiveFailures":1}`,
		`{"configRevision":"3"}`, finished, "failed", finished); err != nil {
		t.Fatal(err)
	}
	store := &Store{db: db, schema: j3bTestSchema, HealthStatHour: mustHealthStatHourFunc(t, "Asia/Shanghai")}
	retries, err := store.ListHealthSyncRetries(context.Background(), 10)
	if err != nil || len(retries) != 0 {
		t.Fatalf("pending run must be skipped: retries=%#v err=%v", retries, err)
	}
	var state string
	if err := db.QueryRow(j3bQ(`SELECT quality_health_sync_status FROM model_check_runs WHERE id='run-pending'`)).Scan(&state); err != nil || state != "failed" {
		t.Fatalf("pending run state=%q err=%v, want durable failed (rotateSkipped)", state, err)
	}
	// 缺键按 false 兼容旧行：同一行去掉标记后恢复可重试。
	if _, err := db.Exec(j3bQ(`UPDATE model_check_runs SET quality_decision_json=? WHERE id='run-pending'`), `{"evidenceFormed":true,"trustFormed":true}`); err != nil {
		t.Fatal(err)
	}
	retries, err = store.ListHealthSyncRetries(context.Background(), 10)
	if err != nil || len(retries) != 1 || retries[0].RunID != "run-pending" {
		t.Fatalf("legacy row without marker must retry: retries=%#v err=%v", retries, err)
	}
}

// ---- PG：run-now 计数结算与暂停计划 next_run_at ----

func TestW52RunNowSettlementCountAndPausedNextRunAt(t *testing.T) {
	db, err := openPGTestDB(t)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, ddl := range w52SchedulerFixtureDDL() {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	// 已启用计划：increment 结算按活跃间隔推进并回写计数。run-now 完成回写
	// 现按本次领取的 claim token + 未过期租约围栏并在同语句清空租约，两行
	// 夹具都保留 w52SeedClaimedSchedule 形态的租约供围栏命中。
	w52SeedClaimedSchedule(t, db, "sch-now", "acct-now", nil, 10, 60, 2, 0, 1, now)
	if _, err := db.Exec(`INSERT INTO juhe_business.model_quality_schedules (id,revision,system_account_id,account_id,model,active_interval_minutes,idle_interval_minutes,penalty_failure_threshold,consecutive_failures,penalty_threshold,penalty_action,recovery_interval_minutes,enabled,next_run_at,updated_at) VALUES ('sch-paused',1,'sys','acct-paused','gpt-5.6-sol',10,60,2,3,70,'fallback',15,0,?,'')`, now.Add(-time.Hour).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE juhe_business.model_quality_schedules SET lease_owner='gateway-1#claim-w52', lease_until=? WHERE id='sch-paused'`, now.Add(6*time.Minute).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO juhe_business.accounts (id,connection_driver_code,config_revision,dispatch_revision,deleted_at,status,background_probe_enabled) VALUES ('acct-paused','gpt',4,1,NULL,'active',1)`); err != nil {
		t.Fatal(err)
	}
	source := &BusinessSchedulerSource{Business: db, OwnerID: "gateway-1"}
	pausedNext := now.Add(-time.Hour).Format(time.RFC3339Nano)
	if err := source.CompleteRunNow(context.Background(), "sch-now", 1, true, 10, 60, ScheduleRunNowSettlement{Class: scheduleCountIncrement, Next: 1}, "run-9", "completed", now, "gateway-1#claim-w52"); err != nil {
		t.Fatal(err)
	}
	var next string
	var count int
	if err := db.QueryRow(`SELECT next_run_at, consecutive_failures FROM juhe_business.model_quality_schedules WHERE id='sch-now'`).Scan(&next, &count); err != nil {
		t.Fatal(err)
	}
	if absTimeDiff(next, now.Add(10*time.Minute)) > time.Second || count != 1 {
		t.Fatalf("enabled run-now next=%s count=%d, want ~%s/1", next, count, now.Add(10*time.Minute).Format(time.RFC3339Nano))
	}
	// 已暂停计划：不改 next_run_at，但回写计数。
	if err := source.CompleteRunNow(context.Background(), "sch-paused", 1, false, 10, 60, ScheduleRunNowSettlement{Class: scheduleCountReset, Next: 0}, "run-10", "completed", now, "gateway-1#claim-w52"); err != nil {
		t.Fatal(err)
	}
	var pausedStatus string
	if err := db.QueryRow(`SELECT next_run_at, consecutive_failures, last_run_status FROM juhe_business.model_quality_schedules WHERE id='sch-paused'`).Scan(&next, &count, &pausedStatus); err != nil {
		t.Fatal(err)
	}
	if next != pausedNext {
		t.Fatalf("paused run-now next_run_at=%s must stay %s", next, pausedNext)
	}
	if count != 0 || pausedStatus != "completed" {
		t.Fatalf("paused run-now count=%d status=%q", count, pausedStatus)
	}
	// revision 漂移按围栏拒绝（哨兵 ErrRunNowCompletionFenced，消息含 stale）。
	if err := source.CompleteRunNow(context.Background(), "sch-now", 99, true, 10, 60, ScheduleRunNowSettlement{Class: scheduleCountUnchanged, Next: 0}, "run-9", "completed", now, "gateway-1#claim-w52"); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("stale run-now completion=%v", err)
	}
	// 计数分类非法值拒绝。
	if err := source.CompleteRunNow(context.Background(), "sch-now", 1, true, 10, 60, ScheduleRunNowSettlement{Class: "explode", Next: 0}, "run-9", "completed", now, "gateway-1#claim-w52"); err == nil || !strings.Contains(err.Error(), "count class") {
		t.Fatalf("invalid count class=%v", err)
	}
}

// TestW52RetiredIntervalMinutesRejectedByStrictDecode 钉住旧字段退役（设计
// §2.3、接口契约）：intervalMinutes 已从计划创建与修改请求体删除，严格解码
// 下仅携带该键即「请求体无效」；只带三个新字段的请求体正常解码。
func TestW52RetiredIntervalMinutesRejectedByStrictDecode(t *testing.T) {
	const newFields = `"accountId":"acct","model":"gpt-5.6-sol","activeIntervalMinutes":10,"idleIntervalMinutes":60,"penaltyFailureThreshold":2,"penaltyThreshold":70,"penaltyAction":"fallback","recoveryIntervalMinutes":10`
	var create QualityScheduleInput
	if err := decodeOwnerJSON(httptest.NewRequest(http.MethodPost, "/model-check/quality/schedules", strings.NewReader(`{`+newFields+`,"intervalMinutes":60}`)), 1<<20, &create); err == nil || err.Error() != "请求体无效" {
		t.Fatalf("retired intervalMinutes on schedule create must be rejected: %v", err)
	}
	var patch QualitySchedulePatch
	if err := decodeOwnerJSON(httptest.NewRequest(http.MethodPatch, "/model-check/quality/schedules/s1", strings.NewReader(`{"expectedRevision":1,"activeIntervalMinutes":5,"intervalMinutes":60}`)), 1<<20, &patch); err == nil || err.Error() != "请求体无效" {
		t.Fatalf("retired intervalMinutes on schedule patch must be rejected: %v", err)
	}
	var legal QualityScheduleInput
	if err := decodeOwnerJSON(httptest.NewRequest(http.MethodPost, "/model-check/quality/schedules", strings.NewReader(`{`+newFields+`}`)), 1<<20, &legal); err != nil {
		t.Fatalf("legal schedule create must decode: %v", err)
	}
	if legal.ActiveIntervalMinutes != 10 || legal.IdleIntervalMinutes != 60 || legal.PenaltyFailureThreshold != 2 {
		t.Fatalf("legal schedule create decoded=%+v", legal)
	}
}
