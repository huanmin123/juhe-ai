package modelcheckowner

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

// ---- AC-17（设计 §4.1 双形态准入）：三条件、三分支文案、停用/启用豁免 ----

// requireAdmissionRequestError 钉住准入拒绝的 4xx 映射（T405）：手动发起的
// 状态/调度/形态/模型拒绝必须是 RequestError，经 writeOwnerFailure 直达状态
// 与文案，不再映射 500「服务器内部错误」。
func requireAdmissionRequestError(t *testing.T, err error, wantStatus int, wantSubstring string) {
	t.Helper()
	if err == nil {
		t.Fatal("必须有拒绝错误")
	}
	var reqErr *RequestError
	if !errors.As(err, &reqErr) {
		t.Fatalf("必须为 RequestError（T405 4xx 映射）: %v", err)
	}
	if reqErr.StatusCode != wantStatus {
		t.Fatalf("status = %d, want %d", reqErr.StatusCode, wantStatus)
	}
	if wantSubstring != "" && !strings.Contains(reqErr.Message, wantSubstring) {
		t.Fatalf("message %q 必须包含 %q", reqErr.Message, wantSubstring)
	}
}

// TestFixedStreamingAdmissionCredentialMessages 锁定凭据声明门（条件③）的
// 双形态文案：未声明 supported_endpoint_modes、缺派生流式形态与缺派生非流式
// JSON 形态三分支逐字保持（设计 §4.1）。
func TestFixedStreamingAdmissionCredentialMessages(t *testing.T) {
	responses := "responses_sse"
	// 未声明键。
	undeclared := accountCredentialMaterial{Token: "k"}
	err := validateCredentialEndpointMode(responses, "openai_responses", undeclared)
	if err == nil || err.Error() != "模型检测要求同时启用流式（SSE）与非流式（JSON）请求形态：账户凭据未声明 supported_endpoint_modes，无法确认 responses_sse 与 responses_json 可用，请编辑并重新保存该账户凭据以刷新声明后再检测" {
		t.Fatalf("未声明分支文案不符: %v", err)
	}
	requireAdmissionRequestError(t, err, http.StatusUnprocessableEntity, "未声明 supported_endpoint_modes")
	// 已声明但不含派生流式形态。
	jsonOnly := accountCredentialMaterial{Token: "k", EndpointModesPresent: true, SupportedEndpointModes: []string{"responses_json"}}
	err = validateCredentialEndpointMode(responses, "openai_responses", jsonOnly)
	if err == nil || err.Error() != "模型检测要求同时启用流式（SSE）与非流式（JSON）请求形态：当前账户未启用流式（SSE）形态 responses_sse，请编辑并重新保存该账户凭据以刷新声明的请求形态后再检测" {
		t.Fatalf("缺流式分支文案不符: %v", err)
	}
	requireAdmissionRequestError(t, err, http.StatusUnprocessableEntity, "当前账户未启用流式（SSE）形态 responses_sse")
	// 已声明但不含派生非流式 JSON 形态。
	streamOnly := accountCredentialMaterial{Token: "k", EndpointModesPresent: true, SupportedEndpointModes: []string{"responses_sse"}}
	err = validateCredentialEndpointMode(responses, "openai_responses", streamOnly)
	if err == nil || err.Error() != "模型检测要求同时启用流式（SSE）与非流式（JSON）请求形态：当前账户未启用非流式（JSON）形态 responses_json，请编辑并重新保存该账户凭据以刷新声明的请求形态后再检测" {
		t.Fatalf("缺 JSON 分支文案不符: %v", err)
	}
	requireAdmissionRequestError(t, err, http.StatusUnprocessableEntity, "当前账户未启用非流式（JSON）形态 responses_json")
	// 已声明且同时含派生流式与非流式形态 → 放行。
	if err := validateCredentialEndpointMode(responses, "openai_responses", accountCredentialMaterial{Token: "k", EndpointModesPresent: true, SupportedEndpointModes: []string{"responses_json", "responses_sse"}}); err != nil {
		t.Fatalf("已声明双形态必须放行: %v", err)
	}
}

// TestFixedStreamingAdmissionJSONAccountExecutesStreaming 锁定 JSON 形态账户
// 的派生执行形态：账户健康检查形态 responses_json 仍属 8 标准文本模式
// （条件①），派生流式执行形态恒为 responses_sse（不回退 JSON，AC-17）。
func TestFixedStreamingAdmissionJSONAccountExecutesStreaming(t *testing.T) {
	protocol, profileID, streamingMode, ok := businessCheckStreamingProtocolForDriver("gpt", "gpt_openai_v1", "responses_json")
	if !ok || protocol != "openai_responses" || profileID != "profile_gpt_openai_v1" || streamingMode != "responses_sse" {
		t.Fatalf("JSON 形态派生 = protocol=%q id=%q streaming=%q ok=%v", protocol, profileID, streamingMode, ok)
	}
	// 条件②：派生流式形态不在 preset 词表内必须拒绝（词表校验对象是派生
	// 形态而非账户形态本身）。
	if _, _, _, ok := businessCheckStreamingProtocolForDriver("gemini", "gemini_native_v1beta", "chat_json"); ok {
		t.Fatal("派生 chat_sse 不在 gemini 原生 preset 词表内必须拒绝")
	}
}

// TestFixedStreamingAdmissionRunBuildRequest 覆盖发起运行落点（执行时解析
// 与发起走同一 businessCheckStreamingProtocolForDriver 门）：JSON 形态账户
// 凭据未声明流式形态必须拒绝；凭据刷新声明后放行，且执行形态冻结为流式。
func TestFixedStreamingAdmissionRunBuildRequest(t *testing.T) {
	db := w11eOpenBusinessDB(t)
	envelope := testCredentialEnvelope(t, "secret", `{"api_key":"key-json","supported_endpoint_modes":["responses_json"]}`)
	if _, err := db.Exec(`INSERT INTO groups(id,system_account_id,enabled) VALUES ('group-1','sys-1',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO group_accounts(account_id,system_account_id,group_id,enabled) VALUES ('acct-json','sys-1','group-1', 1)`); err != nil {
		t.Fatal(err)
	}
	// JSON 形态健康检查账户：条件①通过（responses_json 属 8 标准文本模式）。
	if _, err := db.Exec(`INSERT INTO accounts (id,system_account_id,connection_driver_code,account_type,config_revision,dispatch_revision,status,schedulable,health_check_endpoint_mode,health_check_connection_id,credentials_encrypted,name) VALUES ('acct-json','sys-1','gpt','api_key',3,7,'active', 1,'responses_json','conn-acct-json',?,'JSON Account')`, envelope); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-acct-json','acct-json','gpt_openai_v1','https://example.invalid/v1', 1)`); err != nil {
		t.Fatal(err)
	}
	seedMappingSupported(t, db, "acct-json", "gpt-5.6-sol")
	if _, err := db.Exec(`INSERT INTO model_quality_policies(system_account_id,revision,manual_enforcement_enabled,penalty_threshold,penalty_action,recovery_interval_minutes,custom_question_ids) VALUES ('sys-1',4,1,82,'fallback',15,NULL)`); err != nil {
		t.Fatal(err)
	}
	source := w11eNewSource(t, db)
	command := RunCommand{TargetType: "account", TargetID: "acct-json", Model: "gpt-5.6-sol"}
	// 条件③未满足：凭据只声明 responses_json，派生流式形态 responses_sse
	// 未启用 → 三分支文案之「缺流式形态」。
	_, err := source.BuildRequest(context.Background(), "sys-1", command)
	if err == nil || !strings.Contains(err.Error(), "模型检测要求同时启用流式（SSE）与非流式（JSON）请求形态：当前账户未启用流式（SSE）形态 responses_sse") {
		t.Fatalf("JSON 形态凭据未声明流式形态必须拒绝: %v", err)
	}
	requireAdmissionRequestError(t, err, http.StatusUnprocessableEntity, "当前账户未启用流式（SSE）形态 responses_sse")
	// 用户编辑并重新保存凭据（声明补上流式形态）后同一请求放行，执行形态
	// 恒为流式（EndpointMode/UpstreamEndpointMode 均冻结为 responses_sse）。
	refreshed := testCredentialEnvelope(t, "secret", `{"api_key":"key-json","supported_endpoint_modes":["responses_json","responses_sse"]}`)
	if _, err := db.Exec(`UPDATE accounts SET credentials_encrypted=? WHERE id='acct-json'`, refreshed); err != nil {
		t.Fatal(err)
	}
	request, err := source.BuildRequest(context.Background(), "sys-1", command)
	if err != nil {
		t.Fatalf("凭据刷新声明后必须放行: %v", err)
	}
	if request.UpstreamEndpointMode != "responses_sse" || request.UpstreamProtocol != string(modelcheckprotocol.ProtocolOpenAIResponses) || request.UpstreamEndpointFamily != string(modelcheckprotocol.EndpointResponses) {
		t.Fatalf("执行形态必须冻结为流式: upstreamProtocol=%q upstreamMode=%q family=%q", request.UpstreamProtocol, request.UpstreamEndpointMode, request.UpstreamEndpointFamily)
	}
	// T405：状态门拒绝必须 409 + 明确文案（此前裸 error 映射 500「服务器内部错误」）。
	if _, err := db.Exec(`UPDATE accounts SET status='disabled' WHERE id='acct-json'`); err != nil {
		t.Fatal(err)
	}
	_, err = source.BuildRequest(context.Background(), "sys-1", command)
	requireAdmissionRequestError(t, err, http.StatusConflict, "目标账户当前状态不可检测（disabled）")
	if _, err := db.Exec(`UPDATE accounts SET status='active', schedulable=0 WHERE id='acct-json'`); err != nil {
		t.Fatal(err)
	}
	_, err = source.BuildRequest(context.Background(), "sys-1", command)
	requireAdmissionRequestError(t, err, http.StatusConflict, "目标账户当前不可调度")
	if _, err := db.Exec(`UPDATE accounts SET schedulable=1 WHERE id='acct-json'`); err != nil {
		t.Fatal(err)
	}
	// 条件①不满足：媒体形态不是检测目标 → 形态准入文案。
	if _, err := db.Exec(`UPDATE accounts SET health_check_endpoint_mode='images_json' WHERE id='acct-json'`); err != nil {
		t.Fatal(err)
	}
	_, err = source.BuildRequest(context.Background(), "sys-1", command)
	if err == nil || !strings.Contains(err.Error(), "当前账户健康检查请求形态不支持模型检测") {
		t.Fatalf("媒体形态账户必须按形态准入拒绝: %v", err)
	}
	requireAdmissionRequestError(t, err, http.StatusUnprocessableEntity, "当前账户健康检查请求形态不支持模型检测")
}

// TestFixedStreamingAdmissionScheduleAndEnabledOnlyExemption 覆盖定时计划
// 两处落点（CreateSchedule/PatchSchedule）与停用/启用豁免：JSON 形态账户
// 凭据未声明流式形态时建计划拒绝；补声明后可建；凭据回退为仅 JSON 后，
// 仅切换 enabled 的 patch 豁免准入照常落库，而字段级 patch（改间隔）仍被
// 准入门拒绝。
func TestFixedStreamingAdmissionScheduleAndEnabledOnlyExemption(t *testing.T) {
	db, err := openPGTestDB(t)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, ddl := range []string{
		`CREATE TABLE model_quality_policies (system_account_id TEXT PRIMARY KEY,revision INTEGER,manual_enforcement_enabled INTEGER,penalty_threshold INTEGER,penalty_action TEXT,recovery_interval_minutes INTEGER,created_at TEXT,updated_at TEXT,custom_question_ids TEXT)`,
		`CREATE TABLE accounts (id TEXT PRIMARY KEY,system_account_id TEXT,name TEXT,connection_driver_code TEXT,health_check_connection_id TEXT,health_check_endpoint_mode TEXT,credentials_encrypted TEXT,deleted_at TEXT,authorization_instance_authorization_id TEXT,status TEXT NOT NULL DEFAULT 'active',last_used_at TEXT)`,
		`CREATE TABLE account_connections (id TEXT PRIMARY KEY,account_id TEXT,connection_preset_code TEXT,protocol_surface_code TEXT,base_url TEXT,enabled INTEGER)`,
		`CREATE TABLE account_supported_models (account_id TEXT,id TEXT,upstream_model TEXT,match_mode TEXT,catalog_model_id TEXT,PRIMARY KEY (account_id, id))`,
		`CREATE TABLE account_entry_mappings (id TEXT PRIMARY KEY,account_id TEXT,source_model TEXT,source_match_mode TEXT,source_endpoint_family TEXT,target_connection_id TEXT,target_supported_model_id TEXT,target_endpoint_family TEXT,enabled INTEGER)`,
		`CREATE TABLE account_quality_enforcements (account_id TEXT PRIMARY KEY,action TEXT,state TEXT,recovery_due_at TEXT)`,
		`CREATE TABLE model_quality_schedules (id TEXT PRIMARY KEY,system_account_id TEXT,account_id TEXT,model TEXT,active_interval_minutes INTEGER,idle_interval_minutes INTEGER,penalty_failure_threshold INTEGER,consecutive_failures INTEGER,penalty_threshold INTEGER,penalty_action TEXT,recovery_interval_minutes INTEGER,enabled INTEGER,revision INTEGER,next_run_at TEXT,lease_owner TEXT,lease_until TEXT,created_at TEXT,updated_at TEXT,last_run_id TEXT,last_run_at TEXT,last_run_status TEXT,custom_question_ids TEXT,UNIQUE(system_account_id,account_id))`,
	} {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	envelope := testCredentialEnvelope(t, "secret", `{"api_key":"key","supported_endpoint_modes":["responses_json"]}`)
	w11eExec(t, db, `INSERT INTO accounts (id,system_account_id,name,connection_driver_code,health_check_connection_id,health_check_endpoint_mode,credentials_encrypted,status) VALUES ('acct','sys','Primary account','gpt','conn-acct','responses_json',?,'active')`, envelope)
	w11eExec(t, db, `INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-acct','acct','gpt_openai_v1','https://quality.invalid/v1', 1)`)
	w11eExec(t, db, `INSERT INTO account_supported_models (account_id,id,upstream_model,match_mode) VALUES ('acct','asm-gpt-5-6-sol','gpt-5.6-sol','exact')`)
	m, err := NewBusinessQualityManager(db)
	if err != nil {
		t.Fatal(err)
	}
	m.SetCredentialSecret("secret")
	ctx := context.Background()
	input := QualityScheduleInput{AccountID: "acct", Model: "gpt-5.6-sol", ActiveIntervalMinutes: 60, IdleIntervalMinutes: 60, PenaltyFailureThreshold: 2, PenaltyThreshold: 70, PenaltyAction: "fallback", RecoveryIntervalMinutes: 10}
	// 条件③未满足：派生流式形态未声明 → 建计划拒绝（双形态文案之「缺流式
	// 形态」）。
	if _, err := m.CreateSchedule(ctx, "sys", input); err == nil || !strings.Contains(err.Error(), "模型检测要求同时启用流式（SSE）与非流式（JSON）请求形态：当前账户未启用流式（SSE）形态 responses_sse") {
		t.Fatalf("凭据未声明流式形态建计划必须拒绝: %v", err)
	}
	// 凭据刷新声明后可建（JSON 形态账户固定以流式执行）。
	refreshed := testCredentialEnvelope(t, "secret", `{"api_key":"key","supported_endpoint_modes":["responses_json","responses_sse"]}`)
	w11eExec(t, db, `UPDATE accounts SET credentials_encrypted=? WHERE id='acct'`, refreshed)
	schedule, err := m.CreateSchedule(ctx, "sys", input)
	if err != nil {
		t.Fatalf("凭据补声明后建计划必须成功: %v", err)
	}
	// 凭据回退为仅 JSON（模拟声明过期）；仅停用计划必须豁免准入照常落库。
	w11eExec(t, db, `UPDATE accounts SET credentials_encrypted=? WHERE id='acct'`, envelope)
	disabled := false
	updated, err := m.PatchSchedule(ctx, "sys", schedule.ID, QualitySchedulePatch{ExpectedRevision: schedule.Revision, Enabled: &disabled})
	if err != nil {
		t.Fatalf("仅停用计划必须豁免流式准入: %v", err)
	}
	if updated.Enabled {
		t.Fatalf("停用 patch 必须生效: %+v", updated)
	}
	// 仅启用计划同样豁免。
	enabled := true
	reEnabled, err := m.PatchSchedule(ctx, "sys", schedule.ID, QualitySchedulePatch{ExpectedRevision: updated.Revision, Enabled: &enabled})
	if err != nil {
		t.Fatalf("仅启用计划必须豁免流式准入: %v", err)
	}
	if !reEnabled.Enabled {
		t.Fatalf("启用 patch 必须生效: %+v", reEnabled)
	}
	// 非 enabled-only patch（改处罚次数阈值）不豁免：凭据仍只声明 JSON → 准入门拒绝。
	count := 3
	if _, err := m.PatchSchedule(ctx, "sys", schedule.ID, QualitySchedulePatch{ExpectedRevision: reEnabled.Revision, PenaltyFailureThreshold: &count}); err == nil || !strings.Contains(err.Error(), "模型检测要求同时启用流式（SSE）与非流式（JSON）请求形态") {
		t.Fatalf("字段级 patch 必须重新过流式准入门: %v", err)
	}
	// 换模型 patch 同样不豁免。
	model := "gpt-5.6-terra"
	if _, err := m.PatchSchedule(ctx, "sys", schedule.ID, QualitySchedulePatch{ExpectedRevision: reEnabled.Revision, Model: &model}); err == nil || !strings.Contains(err.Error(), "模型检测要求同时启用流式（SSE）与非流式（JSON）请求形态") {
		t.Fatalf("换模型 patch 必须重新过流式准入门: %v", err)
	}
}

// ---- AC-16（设计 §4.1）：历史 quick 运行健康重试跳过信任回放 ----

// TestHealthSyncRetrySkipsTrustReplayForHistoricalQuickRuns 钉住
// ensureTrustProjection 的历史档位判别：历史 quick 运行从未写入
// observations/trust report——重试必须跳过信任回放并完成健康同步，否则会
// 以「formed trust without a replayable report」持续失败直至死信；full 运行
// 仍执行回放校验（formed-trust 无报告保持 failed，未声明 formed 照常重试）。
func TestHealthSyncRetrySkipsTrustReplayForHistoricalQuickRuns(t *testing.T) {
	db := newJ3BPGDatabase(t,
		`CREATE TABLE `+j3bTestSchema+`.model_check_runs (id TEXT PRIMARY KEY,status TEXT,account_id TEXT,system_account_id TEXT,provider_code TEXT,model TEXT,profile TEXT,level TEXT,score INTEGER,max_score INTEGER,schedule_id TEXT,policy_snapshot_json TEXT,quality_decision_json TEXT,request_summary_json TEXT,result_summary_json TEXT,finished_at TEXT,quality_health_sync_status TEXT,updated_at TEXT)`,
		j3bSchedulerTasksProdDDL(), j3bHealthHourlyDDL())
	finished := "2026-08-27T10:15:00Z"
	insertRun := func(runID, profile, decision, resultSummary string) {
		if _, err := db.Exec(j3bQ(`INSERT INTO model_check_runs(id,status,account_id,system_account_id,provider_code,model,profile,level,score,max_score,schedule_id,policy_snapshot_json,quality_decision_json,request_summary_json,result_summary_json,finished_at,quality_health_sync_status,updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`),
			runID, "completed", "acct-"+profile, "sys-1", "openai", "gpt-5.6-sol", profile, "unavailable", 100, 100, nil,
			`{"revision":"policy-7","threshold":70,"action":"quality_isolate","recoveryIntervalMinutes":10}`,
			decision,
			`{"configRevision":"3"}`,
			resultSummary,
			finished, "failed", finished); err != nil {
			t.Fatal(err)
		}
	}
	// 历史 quick：决策声明 trustFormed=true 但从未有可回放报告。
	insertRun("run-quick-retry", "quick", `{"evidenceFormed":true,"trustFormed":true,"enforcementAllowed":true,"scoreAvailable":false,"result":"not_triggered"}`, `{"score":100}`)
	// full：同样 formed-trust 无报告 → 必须保持 failed（回放校验不得跳过）。
	insertRun("run-full-retry", "full", `{"evidenceFormed":true,"trustFormed":true,"enforcementAllowed":true,"scoreAvailable":false,"result":"not_triggered"}`, `{"score":100}`)
	// full：未声明 formed trust → 无报告可容忍，照常补写健康事实。
	insertRun("run-full-plain", "full", `{"evidenceFormed":true,"trustFormed":false,"enforcementAllowed":true,"scoreAvailable":false,"result":"not_triggered"}`, `{}`)
	store := &Store{schema: j3bTestSchema, db: db, HealthStatHour: mustHealthStatHourFunc(t, "Asia/Shanghai")}
	enforcement := &countingEnforcement{}
	executor := &HealthSyncRetryExecutor{Projector: &QualityProjector{Store: store, Enforcement: enforcement}}
	// 历史 quick：跳过信任回放 → 重试成功、健康同步 applied、不处罚
	// （unavailable 一律不处罚，AC-07）。
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerHealthRetry, Payload: []byte(`{"runId":"run-quick-retry"}`)}); err != nil {
		t.Fatalf("历史 quick 重试必须跳过信任回放: %v", err)
	}
	var state string
	if err := db.QueryRow(j3bQ(`SELECT quality_health_sync_status FROM model_check_runs WHERE id='run-quick-retry'`)).Scan(&state); err != nil || state != "applied" {
		t.Fatalf("quick retry health sync state=%q err=%v, want applied", state, err)
	}
	if decision := readMergedDecision(t, db, "run-quick-retry"); decision["result"] != "not_triggered" {
		t.Fatalf("quick retry decision=%+v", decision)
	}
	if enforcement.calls != 0 {
		t.Fatalf("unavailable quick 重试不得处罚, calls=%d", enforcement.calls)
	}
	// full + formed-trust 无报告：回放校验保持 failed（skip 只对 quick 生效）。
	err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerHealthRetry, Payload: []byte(`{"runId":"run-full-retry"}`)})
	if err == nil || !strings.Contains(err.Error(), "reports formed trust without a replayable report") {
		t.Fatalf("full formed-trust 无报告必须保持失败: %v", err)
	}
	// full + 未声明 formed trust：照常补写健康事实。
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerHealthRetry, Payload: []byte(`{"runId":"run-full-plain"}`)}); err != nil {
		t.Fatalf("full 未声明 formed trust 重试必须成功: %v", err)
	}
	if err := db.QueryRow(j3bQ(`SELECT quality_health_sync_status FROM model_check_runs WHERE id='run-full-plain'`)).Scan(&state); err != nil || state != "applied" {
		t.Fatalf("full plain retry health sync state=%q err=%v, want applied", state, err)
	}
}

// TestValidateCredentialEndpointModeDualModeAllProtocols 覆盖四协议双形态准入：
// 未声明、缺流式、缺非流式三个拒绝分支均为 422 中文 RequestError，双形态
// 声明齐备时放行；结构异常（传入非流式形态或跨协议形态）同样 422 拒绝。
func TestValidateCredentialEndpointModeDualModeAllProtocols(t *testing.T) {
	tests := []struct {
		name       string
		protocol   modelcheckprotocol.Protocol
		streamMode string
		jsonMode   string
	}{
		{"responses", modelcheckprotocol.ProtocolOpenAIResponses, modelcheckprotocol.EndpointModeResponsesSSE, modelcheckprotocol.EndpointModeResponsesJSON},
		{"chat", modelcheckprotocol.ProtocolOpenAIChat, modelcheckprotocol.EndpointModeChatSSE, modelcheckprotocol.EndpointModeChatJSON},
		{"anthropic", modelcheckprotocol.ProtocolAnthropic, modelcheckprotocol.EndpointModeMessagesSSE, modelcheckprotocol.EndpointModeMessagesJSON},
		{"gemini", modelcheckprotocol.ProtocolGeminiNative, modelcheckprotocol.EndpointModeGenerateContentSSE, modelcheckprotocol.EndpointModeGenerateContentJSON},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			undeclared := accountCredentialMaterial{Token: "k"}
			err := validateCredentialEndpointMode(test.streamMode, test.protocol, undeclared)
			requireAdmissionRequestError(t, err, http.StatusUnprocessableEntity, "未声明 supported_endpoint_modes")
			if !strings.Contains(err.Error(), test.streamMode) || !strings.Contains(err.Error(), test.jsonMode) {
				t.Fatalf("未声明分支必须同时列出双形态: %v", err)
			}

			streamOnly := accountCredentialMaterial{Token: "k", EndpointModesPresent: true, SupportedEndpointModes: []string{test.streamMode}}
			err = validateCredentialEndpointMode(test.streamMode, test.protocol, streamOnly)
			requireAdmissionRequestError(t, err, http.StatusUnprocessableEntity, "当前账户未启用非流式（JSON）形态 "+test.jsonMode)

			jsonOnly := accountCredentialMaterial{Token: "k", EndpointModesPresent: true, SupportedEndpointModes: []string{test.jsonMode}}
			err = validateCredentialEndpointMode(test.streamMode, test.protocol, jsonOnly)
			requireAdmissionRequestError(t, err, http.StatusUnprocessableEntity, "当前账户未启用流式（SSE）形态 "+test.streamMode)

			both := accountCredentialMaterial{Token: "k", EndpointModesPresent: true, SupportedEndpointModes: []string{test.streamMode, test.jsonMode}}
			if err := validateCredentialEndpointMode(test.streamMode, test.protocol, both); err != nil {
				t.Fatalf("双形态声明齐备必须放行: %v", err)
			}

			// 结构复检：传入非流式形态或跨协议流式形态不是合法基准执行形态。
			err = validateCredentialEndpointMode(test.jsonMode, test.protocol, both)
			requireAdmissionRequestError(t, err, http.StatusUnprocessableEntity, "不是有效的流式执行形态")
			other := modelcheckprotocol.ProtocolOpenAIChat
			if test.protocol == other {
				other = modelcheckprotocol.ProtocolOpenAIResponses
			}
			wrongMode := modelcheckprotocol.EndpointModeForProtocol(other, true)
			err = validateCredentialEndpointMode(wrongMode, test.protocol, both)
			requireAdmissionRequestError(t, err, http.StatusUnprocessableEntity, "不是有效的流式执行形态")
		})
	}
}
