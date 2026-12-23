package modelcheckowner

// w11e 小文件错误臂：质量管理 CAS、模型上限、结果游标、健康时区、
// 配置加载、模型映射与证据聚合的剩余分支。

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

func w11eQualityDDL() []string {
	return []string{
		`CREATE TABLE model_quality_policies (system_account_id TEXT PRIMARY KEY,revision INTEGER,manual_enforcement_enabled INTEGER,penalty_threshold INTEGER,penalty_action TEXT,recovery_interval_minutes INTEGER,created_at TEXT,updated_at TEXT,custom_question_ids TEXT)`,
		`CREATE TABLE accounts (id TEXT PRIMARY KEY,system_account_id TEXT,name TEXT,connection_driver_code TEXT,health_check_connection_id TEXT,health_check_endpoint_mode TEXT,credentials_encrypted TEXT,deleted_at TEXT,authorization_instance_authorization_id TEXT,status TEXT NOT NULL DEFAULT 'active',last_used_at TEXT)`,
		`CREATE TABLE account_connections (id TEXT PRIMARY KEY,account_id TEXT,connection_preset_code TEXT,base_url TEXT,enabled INTEGER)`,
		`CREATE TABLE account_supported_models (account_id TEXT,id TEXT,upstream_model TEXT,match_mode TEXT,PRIMARY KEY (account_id, id))`,
		`CREATE TABLE account_entry_mappings (id TEXT PRIMARY KEY,account_id TEXT,source_model TEXT,source_match_mode TEXT,source_endpoint_family TEXT,target_connection_id TEXT,target_supported_model_id TEXT,target_endpoint_family TEXT,enabled INTEGER)`,
		`CREATE TABLE account_quality_enforcements (account_id TEXT PRIMARY KEY,action TEXT,state TEXT,recovery_due_at TEXT)`,
		`CREATE TABLE model_quality_schedules (id TEXT PRIMARY KEY,system_account_id TEXT,account_id TEXT,model TEXT,active_interval_minutes INTEGER,idle_interval_minutes INTEGER,penalty_failure_threshold INTEGER,consecutive_failures INTEGER,penalty_threshold INTEGER,penalty_action TEXT,recovery_interval_minutes INTEGER,enabled INTEGER,revision INTEGER,next_run_at TEXT,lease_owner TEXT,lease_until TEXT,created_at TEXT,updated_at TEXT,last_run_id TEXT,last_run_at TEXT,last_run_status TEXT,custom_question_ids TEXT,UNIQUE(system_account_id,account_id))`,
	}
}

func w11eQualityManager(t *testing.T) (*BusinessQualityManager, *sql.DB) {
	t.Helper()
	db := wbOpenPGDB(t, w11eQualityDDL())
	t.Cleanup(func() { _ = db.Close() })
	manager, err := NewBusinessQualityManager(db)
	if err != nil {
		t.Fatal(err)
	}
	// 凭据解密密钥与业务源同一装配：计划准入需校验账户凭据信封。
	manager.SetCredentialSecret("secret")
	return manager, db
}

func w11eInt(value int) *int          { return &value }
func w11eString(value string) *string { return &value }
func w11eBool(value bool) *bool       { return &value }

func TestW11EQualityManagerPolicyArms(t *testing.T) {
	if _, err := NewBusinessQualityManager(nil); err == nil || !strings.Contains(err.Error(), "database is required") {
		t.Fatalf("nil 数据库必须拒绝: %v", err)
	}
	manager, db := w11eQualityManager(t)
	if _, err := manager.Policy(context.Background(), "  "); err == nil || !strings.Contains(err.Error(), "system account is required") {
		t.Fatalf("空系统账户必须拒绝: %v", err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := manager.Policy(canceled, "sys-1"); err == nil {
		t.Fatal("canceled 查询必须失败")
	}
	if _, err := db.Exec(`INSERT INTO model_quality_policies VALUES ('sys-1',3,1,82,'fallback',15,'2026-09-16T10:00:00Z','2026-09-16T10:00:00Z',NULL)`); err != nil {
		t.Fatal(err)
	}
	view, err := manager.Policy(context.Background(), "sys-1")
	if err != nil || view.Revision != 3 || !view.ManualEnforcementEnabled {
		t.Fatalf("策略读取=%+v err=%v", view, err)
	}
	// 非法 patch。
	if _, err := manager.PatchPolicy(context.Background(), "sys-1", QualityPolicyPatch{ExpectedRevision: -1}); err == nil || !strings.Contains(err.Error(), "revision 无效") {
		t.Fatalf("非法 revision 必须拒绝: %v", err)
	}
	if _, err := manager.PatchPolicy(context.Background(), "sys-1", QualityPolicyPatch{ExpectedRevision: 3}); err == nil || !strings.Contains(err.Error(), "没有变化") {
		t.Fatalf("空 patch 必须拒绝: %v", err)
	}
	if _, err := manager.PatchPolicy(canceled, "sys-1", QualityPolicyPatch{ExpectedRevision: 3, PenaltyThreshold: w11eInt(90)}); err == nil {
		t.Fatal("canceled 事务必须失败")
	}
	// revision 失配。
	if _, err := manager.PatchPolicy(context.Background(), "sys-1", QualityPolicyPatch{ExpectedRevision: 2, PenaltyThreshold: w11eInt(90)}); err == nil || !strings.Contains(err.Error(), "已被其他操作修改") {
		t.Fatalf("revision 失配必须拒绝: %v", err)
	}
	// 字段更新：每个字段独立应用。
	updated, err := manager.PatchPolicy(context.Background(), "sys-1", QualityPolicyPatch{ExpectedRevision: 3, ManualEnforcementEnabled: w11eBool(false), PenaltyThreshold: w11eInt(90), PenaltyAction: w11eString("disable"), RecoveryIntervalMinutes: w11eInt(30)})
	if err != nil || updated.Revision != 4 || updated.ManualEnforcementEnabled || updated.PenaltyThreshold != 90 || updated.PenaltyAction != "disable" || updated.RecoveryIntervalMinutes != 30 {
		t.Fatalf("全字段更新=%+v err=%v", updated, err)
	}
	// 无变化 patch 直接提交。
	same, err := manager.PatchPolicy(context.Background(), "sys-1", QualityPolicyPatch{ExpectedRevision: 4, PenaltyThreshold: w11eInt(90)})
	if err != nil || same.Revision != 4 {
		t.Fatalf("无变化 patch=%+v err=%v", same, err)
	}
	// 策略行不存在时从默认值插入。
	inserted, err := manager.PatchPolicy(context.Background(), "sys-2", QualityPolicyPatch{ExpectedRevision: 0, PenaltyThreshold: w11eInt(75)})
	if err != nil || inserted.Revision != 1 || inserted.PenaltyThreshold != 75 {
		t.Fatalf("默认插入=%+v err=%v", inserted, err)
	}
	// 无变化且行不存在 → policyTx ErrNoRows 分支提交默认视图。
	empty, err := manager.PatchPolicy(context.Background(), "sys-3", QualityPolicyPatch{ExpectedRevision: 0, PenaltyThreshold: w11eInt(70)})
	if err != nil || empty.Revision != 0 || empty.PenaltyThreshold != 70 {
		t.Fatalf("默认视图=%+v err=%v", empty, err)
	}
}

func TestW11EQualityManagerScheduleArms(t *testing.T) {
	manager, db := w11eQualityManager(t)
	ctx := context.Background()
	w11eExec(t, db, `INSERT INTO accounts (id,system_account_id,name,connection_driver_code,health_check_connection_id,health_check_endpoint_mode,credentials_encrypted,deleted_at,status) VALUES ('acct-1','sys-1','Account','gpt','conn-acct-1','responses_sse',?,NULL,'active')`, testCredentialEnvelope(t, "secret", `{"api_key":"key","supported_endpoint_modes":["responses_sse","responses_json"]}`))
	w11eExec(t, db, `INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-acct-1','acct-1','gpt_openai_v1','https://w11e.invalid/v1',1)`)
	w11eExec(t, db, `INSERT INTO account_supported_models (account_id,id,upstream_model,match_mode) VALUES ('acct-1','asm-gpt-5-6-sol','gpt-5.6-sol','exact')`)
	// 非法输入。
	if _, err := manager.CreateSchedule(ctx, "sys-1", QualityScheduleInput{AccountID: " ", Model: "m", ActiveIntervalMinutes: 10, IdleIntervalMinutes: 10, PenaltyFailureThreshold: 2, PenaltyThreshold: 70, PenaltyAction: "fallback", RecoveryIntervalMinutes: 10}); err == nil || !strings.Contains(err.Error(), "不能为空") {
		t.Fatalf("空账户必须拒绝: %v", err)
	}
	if _, err := manager.CreateSchedule(ctx, "sys-1", QualityScheduleInput{AccountID: "acct-1", Model: "gpt-5.6-sol", ActiveIntervalMinutes: 0, IdleIntervalMinutes: 10, PenaltyFailureThreshold: 2, PenaltyThreshold: 70, PenaltyAction: "fallback", RecoveryIntervalMinutes: 10}); err == nil || !strings.Contains(err.Error(), "间隔") {
		t.Fatalf("非法间隔必须拒绝: %v", err)
	}
	// 账户不存在。
	if _, err := manager.CreateSchedule(ctx, "sys-1", QualityScheduleInput{AccountID: "w11e-missing", Model: "gpt-5.6-sol", ActiveIntervalMinutes: 10, IdleIntervalMinutes: 10, PenaltyFailureThreshold: 2, PenaltyThreshold: 70, PenaltyAction: "fallback", RecoveryIntervalMinutes: 10}); err == nil || !strings.Contains(err.Error(), "账户不存在") {
		t.Fatalf("缺账户必须拒绝: %v", err)
	}
	// 模型不受支持：exact-only 准入下报“不可用”。
	if _, err := manager.CreateSchedule(ctx, "sys-1", QualityScheduleInput{AccountID: "acct-1", Model: "w11e-model", ActiveIntervalMinutes: 10, IdleIntervalMinutes: 10, PenaltyFailureThreshold: 2, PenaltyThreshold: 70, PenaltyAction: "fallback", RecoveryIntervalMinutes: 10}); err == nil || !strings.Contains(err.Error(), "不可用") {
		t.Fatalf("不支持模型必须拒绝: %v", err)
	}
	created, err := manager.CreateSchedule(ctx, "sys-1", QualityScheduleInput{AccountID: "acct-1", Model: "gpt-5.6-sol", ActiveIntervalMinutes: 30, IdleIntervalMinutes: 30, PenaltyFailureThreshold: 2, PenaltyThreshold: 70, PenaltyAction: "fallback", RecoveryIntervalMinutes: 10})
	if err != nil || created.ID == "" {
		t.Fatalf("创建计划=%+v err=%v", created, err)
	}
	// 同账户重复。
	if _, err := manager.CreateSchedule(ctx, "sys-1", QualityScheduleInput{AccountID: "acct-1", Model: "gpt-5.6-sol", ActiveIntervalMinutes: 30, IdleIntervalMinutes: 30, PenaltyFailureThreshold: 2, PenaltyThreshold: 70, PenaltyAction: "fallback", RecoveryIntervalMinutes: 10}); err == nil || !strings.Contains(err.Error(), "已存在") {
		t.Fatalf("重复计划必须拒绝: %v", err)
	}
	// 列表与分页边界。
	list, err := manager.ListSchedules(ctx, "sys-1", 0, 0)
	if err != nil || list.Total != 1 || list.Page != 1 || list.PageSize != 50 || list.HasMore {
		t.Fatalf("列表=%+v err=%v", list, err)
	}
	// 补充 last_run 字段与 enforcement 联接。
	if _, err := db.Exec(`UPDATE model_quality_schedules SET last_run_id='run-1',last_run_at='2026-09-16T09:00:00Z',last_run_status='completed' WHERE account_id='acct-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO account_quality_enforcements VALUES ('acct-1','fallback','active','2026-09-16T12:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	list, err = manager.ListSchedules(ctx, "sys-1", 1, 1)
	if err != nil || len(list.Items) != 1 {
		t.Fatalf("联接列表=%+v err=%v", list, err)
	}
	item := list.Items[0]
	if item.LastRunID == nil || *item.LastRunID != "run-1" || item.LastRunAt == nil || item.LastRunStatus == nil || item.CurrentEnforcementAction != "fallback" || item.CurrentEnforcementRecoveryDueAt != "2026-09-16T12:00:00Z" || item.AccountName != "Account" || item.ProviderCode != "gpt" {
		t.Fatalf("联接字段=%+v", item)
	}
	// patch 校验。
	if _, err := manager.PatchSchedule(ctx, "sys-1", item.ID, QualitySchedulePatch{ExpectedRevision: 0}); err == nil || !strings.Contains(err.Error(), "revision 无效") {
		t.Fatalf("非法 patch revision 必须拒绝: %v", err)
	}
	if _, err := manager.PatchSchedule(ctx, "sys-1", item.ID, QualitySchedulePatch{ExpectedRevision: 1}); err == nil || !strings.Contains(err.Error(), "没有变化") {
		t.Fatalf("空 patch 必须拒绝: %v", err)
	}
	if _, err := manager.PatchSchedule(ctx, "sys-1", item.ID, QualitySchedulePatch{ExpectedRevision: 1, Model: w11eString(" ")}); err == nil || !strings.Contains(err.Error(), "模型不能为空") {
		t.Fatalf("空模型必须拒绝: %v", err)
	}
	if _, err := manager.PatchSchedule(ctx, "sys-1", item.ID, QualitySchedulePatch{ExpectedRevision: 1, ActiveIntervalMinutes: w11eInt(0)}); err == nil || !strings.Contains(err.Error(), "间隔") {
		t.Fatalf("非法间隔必须拒绝: %v", err)
	}
	// revision 失配与不存在。
	if _, err := manager.PatchSchedule(ctx, "sys-1", item.ID, QualitySchedulePatch{ExpectedRevision: 9, PenaltyThreshold: w11eInt(80)}); err == nil || !strings.Contains(err.Error(), "已变化") {
		t.Fatalf("revision 失配必须拒绝: %v", err)
	}
	if _, err := manager.PatchSchedule(ctx, "sys-1", "w11e-missing", QualitySchedulePatch{ExpectedRevision: 1, PenaltyThreshold: w11eInt(80)}); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("缺计划必须拒绝: %v", err)
	}
	// 字段级更新 + 无变化短路（先放开 terra 模型）。
	w11eExec(t, db, `INSERT INTO account_supported_models (account_id,id,upstream_model,match_mode) VALUES ('acct-1','asm-gpt-5-6-terra','gpt-5.6-terra','exact')`)
	patched, err := manager.PatchSchedule(ctx, "sys-1", item.ID, QualitySchedulePatch{ExpectedRevision: 1, Model: w11eString("gpt-5.6-terra"), ActiveIntervalMinutes: w11eInt(45), IdleIntervalMinutes: w11eInt(45), PenaltyFailureThreshold: w11eInt(2), PenaltyThreshold: w11eInt(80), PenaltyAction: w11eString("disable"), RecoveryIntervalMinutes: w11eInt(20), Enabled: w11eBool(false)})
	if err != nil || patched.Revision != 2 || patched.Model != "gpt-5.6-terra" || patched.ActiveIntervalMinutes != 45 || patched.IdleIntervalMinutes != 45 || patched.PenaltyThreshold != 80 || patched.PenaltyAction != "disable" || patched.RecoveryIntervalMinutes != 20 || patched.Enabled {
		t.Fatalf("计划更新=%+v err=%v", patched, err)
	}
	unchanged, err := manager.PatchSchedule(ctx, "sys-1", item.ID, QualitySchedulePatch{ExpectedRevision: 2, PenaltyThreshold: w11eInt(80)})
	if err != nil || unchanged.Revision != 2 {
		t.Fatalf("无变化 patch=%+v err=%v", unchanged, err)
	}
	// 更新到不受支持模型：exact-only 准入下报“不可用”。
	if _, err := manager.PatchSchedule(ctx, "sys-1", item.ID, QualitySchedulePatch{ExpectedRevision: 2, Model: w11eString("w11e-unsupported")}); err == nil || !strings.Contains(err.Error(), "不可用") {
		t.Fatalf("不支持模型更新必须拒绝: %v", err)
	}
	// 删除与不存在删除。
	deleted, err := manager.DeleteSchedule(ctx, "sys-1", item.ID)
	if err != nil || !deleted {
		t.Fatalf("删除=%t err=%v", deleted, err)
	}
	deleted, err = manager.DeleteSchedule(ctx, "sys-1", item.ID)
	if err != nil || deleted {
		t.Fatalf("重复删除=%t err=%v", deleted, err)
	}
	// 表缺失时的查询错误。
	if _, err := db.Exec(`DROP TABLE model_quality_schedules`); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.ListSchedules(ctx, "sys-1", 1, 10); err == nil {
		t.Fatal("表缺失列表必须失败")
	}
}

func TestW11EOutcomeCursorAndHealthTimeArms(t *testing.T) {
	var nilStore *Store
	if _, err := nilStore.ListCommittedOutcomes(context.Background(), OutcomeCursor{}, 10); err == nil || !strings.Contains(err.Error(), "invalid") {
		t.Fatalf("nil store 必须拒绝: %v", err)
	}
	store := newRuntimeTestStore(t)
	defer store.Close()
	if _, err := store.ListCommittedOutcomes(context.Background(), OutcomeCursor{}, 0); err == nil || !strings.Contains(err.Error(), "invalid") {
		t.Fatalf("非法 limit 必须拒绝: %v", err)
	}
	if _, err := store.ListCommittedOutcomes(context.Background(), OutcomeCursor{OutcomeID: "x"}, 10); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("不完整游标必须拒绝: %v", err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.ListCommittedOutcomes(canceled, OutcomeCursor{}, 10); err == nil {
		t.Fatal("canceled 查询必须失败")
	}
	// 健康时区。
	if _, err := LoadBusinessHealthStatHour(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "not initialized") {
		t.Fatalf("nil 数据库必须拒绝: %v", err)
	}
	db := wbOpenPGDB(t, []string{`CREATE TABLE system_settings (system_account_id TEXT,key TEXT,value_json TEXT,updated_at TEXT)`})
	defer db.Close()
	if _, err := LoadBusinessHealthStatHour(context.Background(), db); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("缺设置必须拒绝: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO system_settings VALUES ('sys_admin','usageStatsTimezone','not-json','2026-09-16T10:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBusinessHealthStatHour(context.Background(), db); err == nil || !strings.Contains(err.Error(), "parse") {
		t.Fatalf("非法 JSON 必须拒绝: %v", err)
	}
	if _, err := db.Exec(`UPDATE system_settings SET value_json='"Asia/Shanghai"' WHERE key='usageStatsTimezone'`); err != nil {
		t.Fatal(err)
	}
	formatter, err := LoadBusinessHealthStatHour(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	hour, err := formatter(time.Date(2026, 9, 16, 3, 30, 0, 0, time.UTC))
	if err != nil || hour != "2026-09-16T11" {
		t.Fatalf("上海时区小时=%q err=%v", hour, err)
	}
	if _, err := NewHealthStatHourFunc("  "); err == nil || !strings.Contains(err.Error(), "required") {
		t.Fatalf("空时区必须拒绝: %v", err)
	}
	if _, err := NewHealthStatHourFunc("Not/AZone"); err == nil || !strings.Contains(err.Error(), "invalid") {
		t.Fatalf("非法时区必须拒绝: %v", err)
	}
	valid, err := NewHealthStatHourFunc("UTC")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := valid(time.Time{}); err == nil || !strings.Contains(err.Error(), "required") {
		t.Fatalf("零值时间必须拒绝: %v", err)
	}
	unconfigured := &Store{}
	if _, err := unconfigured.formatHealthStatHour(time.Now()); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("未配置时区必须拒绝: %v", err)
	}
	if validNodeHealthStatHour("2026-09-16T10") != true || validNodeHealthStatHour("2026-9-16T10") || validNodeHealthStatHour("garbage") {
		t.Fatal("Node 健康小时键校验错误")
	}
}

func TestW11ELoadConfigArms(t *testing.T) {
	// 2026-10-24 存储形态收口：JUHE_AI_J3B_STORE env 读取删除（恒 postgres）；
	// 空 env 缺连接串必须 fail-fast 且指名 env。
	_, err := LoadConfig(func(string) string { return "" })
	if err == nil || !strings.Contains(err.Error(), "JUHE_AI_POSTGRES_URL") {
		t.Fatalf("空 env 必须 fail-fast 指名 JUHE_AI_POSTGRES_URL: %v", err)
	}
	getenv := func(overrides map[string]string) func(string) string {
		return func(key string) string {
			if value, ok := overrides[key]; ok {
				return value
			}
			return ""
		}
	}
	// 2026-09-20 零配置自动认领：owner 固定 gateway、instance 有默认、
	// PG URL 唯一直连主库；旧的 owner / 业务库覆盖变量不再参与加载。
	if cfg, err := LoadConfig(getenv(map[string]string{
		"JUHE_AI_POSTGRES_URL": "postgres://w11e.invalid/main",
		"JUHE_AI_J3B_OWNER":    "jobs",
	})); err != nil || cfg.Owner != "gateway" {
		t.Fatalf("owner 覆盖必须被忽略: cfg=%+v err=%v", cfg, err)
	}
	zero := map[string]string{"JUHE_AI_POSTGRES_URL": "postgres://w11e.invalid/main"}
	cfg, err := LoadConfig(getenv(zero))
	if err != nil || !cfg.AutoClaimed {
		t.Fatalf("零配置 postgres 必须自动认领: cfg=%+v err=%v", cfg, err)
	}
	if cfg.PostgresURL != "postgres://w11e.invalid/main" || cfg.BusinessPostgresURL != "postgres://w11e.invalid/main" {
		t.Fatalf("postgres URL 统一=%+v", cfg)
	}
}

func TestW11EModelMappingAndEvidenceArms(t *testing.T) {
	db := wbOpenPGDB(t, []string{
		`CREATE TABLE account_supported_models (account_id TEXT,id TEXT,upstream_model TEXT,match_mode TEXT,PRIMARY KEY (account_id, id))`,
		`CREATE TABLE account_entry_mappings (id TEXT PRIMARY KEY,account_id TEXT,source_model TEXT,source_match_mode TEXT,source_endpoint_family TEXT,target_connection_id TEXT,target_supported_model_id TEXT,target_endpoint_family TEXT,enabled INTEGER)`,
	})
	defer db.Close()
	// db nil 或未声明模型（无支持项、无映射）时返回空解析（fail closed）。
	if resolution, err := resolveConfiguredUpstreamModelMapping(context.Background(), nil, "acct", modelcheckprotocol.ProtocolOpenAIResponses, "gpt-5.6-sol"); err != nil || resolution.UpstreamModel != "" {
		t.Fatalf("nil db 解析=%+v err=%v", resolution, err)
	}
	if resolution, err := resolveConfiguredUpstreamModelMapping(context.Background(), db, "acct", modelcheckprotocol.ProtocolOpenAIResponses, "w11e-unsupported"); err != nil || resolution.UpstreamModel != "" {
		t.Fatalf("不支持模型解析=%+v err=%v", resolution, err)
	}
	// 映射行缺 target_endpoint_family：accountmodel 行准入拒绝该行（族对校验
	// 失败），解析收敛为未命中，不再产生独立错误。
	w11eExec(t, db, `INSERT INTO account_supported_models (account_id,id,upstream_model,match_mode) VALUES ('acct-1','asm-gpt-5-6-sol','gpt-5.6-sol','exact')`)
	w11eExec(t, db, `INSERT INTO account_entry_mappings (id,account_id,source_model,source_match_mode,source_endpoint_family,target_connection_id,target_supported_model_id,target_endpoint_family,enabled) VALUES ('map-missing','acct-1','gpt-5.6-alias','exact','responses','conn-x','asm-gpt-5-6-sol','',1)`)
	if resolution, err := resolveConfiguredUpstreamModelMapping(context.Background(), db, "acct-1", modelcheckprotocol.ProtocolOpenAIResponses, "gpt-5.6-alias"); err != nil || resolution.UpstreamModel != "" {
		t.Fatalf("缺 family 的映射行必须按不可准入跳过: resolution=%+v err=%v", resolution, err)
	}
	// 映射查询表缺失。
	if _, err := db.Exec(`DROP TABLE account_entry_mappings`); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveConfiguredUpstreamModelMapping(context.Background(), db, "acct-1", modelcheckprotocol.ProtocolOpenAIResponses, "gpt-5.6-sol"); err == nil || !strings.Contains(err.Error(), "model mapping") {
		t.Fatalf("表缺失必须失败: %v", err)
	}
}

// TestW11EEvidenceAggregateArms 是纯函数证据聚合边臂，独立于 PG 夹具，确保
// 无 PG 授权时也会实际执行（原断言被困在 PG 门控函数内，长期 SKIP）。
func TestW11EEvidenceAggregateArms(t *testing.T) {
	// 单档必需族聚合：退役族（stability/sampling_statistics）不进聚合，
	// 只携带退役族与一个必需族回执时其余必需族全部缺失。
	items := []map[string]any{
		{"kind": "behavior_probe", "status": "passed", "evidence": map[string]any{}},
		{"kind": "stability", "status": "skipped", "evidence": map[string]any{"partial": true}},
		{"kind": "sampling_statistics", "status": "passed", "evidence": map[string]any{"evidenceInsufficient": true}},
	}
	aggregate := AggregateEvidence(items)
	if aggregate.Formed || len(aggregate.Partial) != 0 || len(aggregate.Invalid) != 0 || len(aggregate.Missing) != len(RequiredEvidenceFamilies())-1 {
		t.Fatalf("聚合=%+v", aggregate)
	}
	// 必需族携带不完整回执（requestFailure）时进 Invalid 并破坏 Formed。
	items = append(items, map[string]any{"kind": "protocol_basic", "status": "passed", "evidence": map[string]any{"requestFailure": true}})
	aggregate = AggregateEvidence(items)
	if aggregate.Formed || len(aggregate.Invalid) != 1 || aggregate.Invalid[0] != "protocol_basic" {
		t.Fatalf("必需族不完整回执=%+v", aggregate)
	}
	if evidenceIncomplete(map[string]any{"requestFailure": true}) != true {
		t.Fatal("requestFailure 必须判为不完整")
	}
	if evidenceIncomplete(map[string]any{"evidenceInsufficient": true}) != true {
		t.Fatal("evidenceInsufficient 必须判为不完整")
	}
	if evidenceIncomplete(map[string]any{"excludedFromScoring": true}) != true {
		t.Fatal("excludedFromScoring 必须判为不完整")
	}
	if evidenceIncomplete("not-a-map") {
		t.Fatal("非 map 不得判为不完整")
	}
	if evidenceIncomplete(map[string]any{}) {
		t.Fatal("空 map 不得判为不完整")
	}
}
