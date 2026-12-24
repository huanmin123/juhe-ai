package connectivityhealth

import (
	"database/sql"
	"strings"
	"testing"
	"time"
)

func hsTimePtr(value time.Time) *time.Time {
	return &value
}

// TestBalanceProbeIntent 锁定余额自动探测意图条件（T260：《AI账户上游余额
// 查询设计》§7 契约在连通性通道的镜像）：账户只剩 API Key 一种形态
// （PLAN-20261130T030430596Z），资格硬条件为「非授权实例、未开启 enabled=0
// 且 config='{}'」，激活/恢复也不豁免；机会条件为首次成功（pre
// last_health_success_at 为空）或激活/恢复场景（restore=true）其一成立，后者
// 豁免「从未成功」判定（对齐标准链 activation_success 语义）。
func TestBalanceProbeIntent(t *testing.T) {
	base := candidate{
		ID:                     "acct-1",
		BalanceQueryEnabled:    0,
		BalanceQueryConfigJSON: "{}",
		NonAuthorizedInstance:  true,
	}
	if !balanceProbeIntent(base, false) {
		t.Fatalf("首次成功的未开启账户必须写探测意图")
	}
	if !balanceProbeIntent(base, true) {
		t.Fatalf("激活场景的首次成功必须写探测意图")
	}
	authorized := base
	authorized.NonAuthorizedInstance = false
	if balanceProbeIntent(authorized, true) {
		t.Fatalf("授权实例不得写探测意图（restore 不得绕过硬条件）")
	}
	enabled := base
	enabled.BalanceQueryEnabled = 1
	if balanceProbeIntent(enabled, true) {
		t.Fatalf("用户已开启的账户不得重复写意图（restore 不得绕过硬条件）")
	}
	configured := base
	configured.BalanceQueryConfigJSON = `{"adapter":"custom"}`
	if balanceProbeIntent(configured, true) {
		t.Fatalf("已有探测配置的账户不得写意图（restore 不得绕过硬条件）")
	}
	emptyConfig := base
	emptyConfig.BalanceQueryConfigJSON = ""
	if !balanceProbeIntent(emptyConfig, false) {
		t.Fatalf("空串配置按空对象口径放行")
	}
	experienced := base
	experienced.LastHealthSuccessAt = sql.NullString{String: "2026-11-29T00:00:00Z", Valid: true}
	if balanceProbeIntent(experienced, false) {
		t.Fatalf("已有成功记录的周期成功不得重复写意图（T110 口径）")
	}
	if !balanceProbeIntent(experienced, true) {
		t.Fatalf("认证失败恢复场景豁免「从未成功」判定，必须写意图")
	}
}

// TestBuildHealthUpdateSchedulesBalanceProbe 锁定意图列写入：成功 + 意图
// 标记时追加 balance_query_next_refresh_at；无标记不追加；失败路径永不写。
func TestBuildHealthUpdateSchedulesBalanceProbe(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	query, params := buildHealthUpdate("acct-1", healthUpdate{
		now: now, nextDue: hsTimePtr(now.Add(24 * time.Hour)), statusCode: 400,
		currentStatus: "active", configRevision: 1, dispatchRevision: 1,
		success:              true,
		scheduleBalanceProbe: true,
	})
	if !strings.Contains(query, "balance_query_next_refresh_at = $11") {
		t.Fatalf("意图列必须在 success 分支追加: %s", query)
	}
	if len(params) != 15 || params[10] != now.Format(time.RFC3339Nano) {
		t.Fatalf("意图值参数应紧跟 last_health_success_at: %#v", params)
	}
	if !strings.Contains(query, "WHERE id = $12") {
		t.Fatalf("CAS guard 序号必须顺延: %s", query)
	}
	plainQuery, plainParams := buildHealthUpdate("acct-2", healthUpdate{
		now: now, nextDue: hsTimePtr(now.Add(24 * time.Hour)), statusCode: 200,
		currentStatus: "active", configRevision: 1, dispatchRevision: 1,
		success: true,
	})
	if strings.Contains(plainQuery, "balance_query_next_refresh_at") {
		t.Fatalf("无意图标记不得追加意图列: %s", plainQuery)
	}
	if len(plainParams) != 14 {
		t.Fatalf("无意图标记参数数不变: %#v", plainParams)
	}
	failQuery, _ := buildHealthUpdate("acct-3", healthUpdate{
		now: now, nextDue: hsTimePtr(now.Add(24 * time.Hour)), statusCode: 401,
		currentStatus: "active", configRevision: 1, dispatchRevision: 1,
		authFailure:          true,
		scheduleBalanceProbe: true,
	})
	if strings.Contains(failQuery, "balance_query_next_refresh_at") {
		t.Fatalf("失败路径永不写意图: %s", failQuery)
	}
	// 「意图 + 恢复」组合（新账户 pending_test 首次成功的常态路径）：意图列
	// 动态追加在 status 之前，status 参数号必须动态顺延为 $12。
	restoreQuery, restoreParams := buildHealthUpdate("acct-4", healthUpdate{
		now: now, nextDue: hsTimePtr(now.Add(24 * time.Hour)), statusCode: 200,
		currentStatus: "pending_test", configRevision: 1, dispatchRevision: 1,
		success:              true,
		restore:              true,
		scheduleBalanceProbe: true,
	})
	if !strings.Contains(restoreQuery, "balance_query_next_refresh_at = $11") {
		t.Fatalf("组合场景意图列必须紧跟 last_health_success_at: %s", restoreQuery)
	}
	if !strings.Contains(restoreQuery, "status = $12") {
		t.Fatalf("组合场景 status 参数号必须动态顺延为 $12: %s", restoreQuery)
	}
	if len(restoreParams) != 16 || restoreParams[11] != "active" {
		t.Fatalf("组合场景参数数与 status 值应正确: %#v", restoreParams)
	}
}

// TestCandidateSQLOnlyConnectionTestAccounts 锁定候选口径：媒体域与向量/
// 重排域全部 + chat 域只声明非对话形态的账户；J1 的对话生成形态不得出现
// 在本通道，本通道也不得再出现图像真实生图形态。
func TestCandidateSQLOnlyConnectionTestAccounts(t *testing.T) {
	if !strings.Contains(connectivityCandidateSQL, "a.capability_domain IN ('video', 'audio', 'image', 'embedding', 'rerank')") {
		t.Fatal("候选 SQL 必须覆盖全部媒体能力域与向量/重排域")
	}
	if !strings.Contains(connectivityCandidateSQL, "AND NOT EXISTS") {
		t.Fatal("chat 域必须排除含对话生成形态的账户")
	}
	if !strings.Contains(connectivityCandidateSQL, "'interactions_sse'") {
		t.Fatal("对话生成形态排除集必须覆盖全部 10 个模型测试形态")
	}
	if !strings.Contains(connectivityCandidateSQL, "AS activity_at") ||
		!strings.Contains(connectivityCandidateSQL, "pg_input_is_valid") ||
		!strings.Contains(connectivityCandidateSQL, "interval '1 hour'") ||
		!strings.Contains(connectivityCandidateSQL, "interval '90 days'") ||
		!strings.Contains(connectivityCandidateSQL, "a.status <> 'active' OR COALESCE(") ||
		!strings.Contains(connectivityCandidateSQL, "a.status NOT IN ('active', 'error') OR NOT ") {
		t.Fatalf("候选 SQL 必须包含活动时间读取与 active/error 过滤: %s", connectivityCandidateSQL)
	}
	if strings.Contains(connectivityCandidateSQL, "images_json") {
		t.Fatal("连接测试通道不得出现图像生图形态")
	}
	if !strings.Contains(connectivityCandidateSQL, "LEFT JOIN juhe_business.accounts source ON source.id = a.authorization_instance_source_account_id AND source.deleted_at IS NULL") ||
		!strings.Contains(connectivityCandidateSQL, "CASE WHEN a.authorization_instance_authorization_id IS NULL THEN a.background_probe_enabled ELSE COALESCE(source.background_probe_enabled, 1) END) = 1") {
		t.Fatal("候选 SQL 必须尊重后台自动探测总开关（授权实例取来源账户值）")
	}
	if !strings.Contains(connectivityCandidateSQL, "a.status IN ('active', 'pending_test', 'error', 'temporary_unavailable', 'rate_limited')") {
		t.Fatal("恢复态必须纳入连通性通道候选（T261：J1 冷却候选形态白名单排除非对话形态，恢复探测归本通道，缺失则恢复态永久滞留）")
	}
	if !strings.Contains(connectivityCandidateSQL, "(a.cooldown_until IS NULL OR a.cooldown_until <= $1)") {
		t.Fatal("恢复态候选必须尊重 J1 冷却栅栏（fence 未到期不打，避免绕过冷却复测节奏）")
	}
	if !strings.Contains(connectivityCandidateSQL, "LIMIT $2") {
		t.Fatal("候选 SQL 必须保持批量上限")
	}
	// 授权实例没有自身连接行（资源事实归来源账户），chat 域的 EXISTS /
	// NOT EXISTS 都必须按资源账户 ID 查连接，否则实例永不入选。
	const resourceConnectionAccount = "c.account_id = CASE WHEN a.authorization_instance_authorization_id IS NULL\n" +
		"            THEN a.id ELSE a.authorization_instance_source_account_id END"
	if got := strings.Count(connectivityCandidateSQL, resourceConnectionAccount); got != 2 {
		t.Fatalf("chat 域 EXISTS/NOT EXISTS 必须各有一次资源账户 CASE 连接归属，got %d:\n%s",
			got, connectivityCandidateSQL)
	}
	if strings.Contains(connectivityCandidateSQL, "c.account_id = a.id") {
		t.Fatal("候选 SQL 不得再用实例自身 id 查连接（授权实例无自身连接行）")
	}
}

func TestClampConnectivityBudget(t *testing.T) {
	cases := []struct {
		batch, concurrency, wantBatch, wantConcurrency int
	}{
		{50, 512, 50, 512},
		{50, 4, 4, 4},
		{4, 4, 4, 4},
		{512, 512, 512, 512},
		{600, 512, 512, 512},
	}
	for _, test := range cases {
		batch, concurrency := clampConnectivityBudget(test.batch, test.concurrency)
		if batch != test.wantBatch || concurrency != test.wantConcurrency {
			t.Fatalf("clampConnectivityBudget(%d,%d) = (%d,%d), want (%d,%d)",
				test.batch, test.concurrency, batch, concurrency, test.wantBatch, test.wantConcurrency)
		}
	}
	// 默认预算经收敛后的最坏一轮是「全部候选同上游」：同上游并发只有
	// perUpstreamConcurrency，墙钟 = ceil(batch/perUpstream)*probeTimeout，
	// 必须小于 job 调度 15 分钟 timeout（LeaseTTL 同步 15 分钟）；预算余量还
	// 要覆盖每波收尾的 DB 写与状态版本 bump（≤3s/波）。
	effectiveBatch, effectiveConcurrency := clampConnectivityBudget(maxBatchSize, maxConcurrency)
	waves := (effectiveBatch + perUpstreamConcurrency - 1) / perUpstreamConcurrency
	if waves != 9 || effectiveConcurrency != 512 {
		t.Fatalf("上限档应为 512 并发 / 9 波，got (%d, %d 波)", effectiveConcurrency, waves)
	}
	if worst := probeTimeout * time.Duration(waves); worst >= 15*time.Minute {
		t.Fatalf("默认预算最坏耗时 %s 必须小于 job 调度 timeout", worst)
	}
	if worstWithWrite := probeTimeout*time.Duration(waves) + 3*time.Second*time.Duration(waves); worstWithWrite >= 15*time.Minute {
		t.Fatalf("含写库开销的最坏耗时 %s 必须小于 job 调度 15 分钟 timeout", worstWithWrite)
	}
}

// TestUpstreamOrigin 与 TestUpstreamLimiterBucketIsolation 已随实现收敛迁移
// 到共享包 upstreamlimit（2026-11-22）；本通道保留「每轮新建、探测预算外
// 排队」的持有语义，见 runner.go Run 的 limiter 构造注释。

func TestUsesConnectionTest(t *testing.T) {
	cases := []struct {
		domain string
		modes  []string
		want   bool
	}{
		{"image", []string{"images_json"}, true},
		{"audio", []string{"audio_speech"}, true},
		{"video", []string{"video_create", "video_get"}, true},
		// 五域退役修订（AI 账户上游接口能力设计 §5）：五域恒连接测试，不看
		// modes——revision 30 清洗后声明集为空仍按域入选。
		{"image", nil, true},
		{"audio", nil, true},
		{"video", nil, true},
		{"embedding", nil, true},
		{"rerank", nil, true},
		// 五域即使残留旧声明词面也按域判定（不猜 modes）。
		{"video", []string{"chat_json"}, true},
		{"chat", []string{"embeddings_json", "rerank_json"}, true},
		{"chat", []string{"embed_content"}, true},
		{"chat", []string{"count_tokens"}, true},
		{"chat", nil, true},
		{"chat", []string{"chat_json"}, false},
		{"chat", []string{"embeddings_json", "chat_sse"}, false},
		{"chat", []string{"responses_sse"}, false},
		{"chat", []string{"messages_json"}, false},
		{"chat", []string{"generate_content_sse"}, false},
		{"chat", []string{"interactions_json"}, false},
	}
	for _, tc := range cases {
		if got := usesConnectionTest(tc.domain, tc.modes); got != tc.want {
			t.Fatalf("usesConnectionTest(%q, %v) = %v, want %v", tc.domain, tc.modes, got, tc.want)
		}
	}
}

func TestBuildHealthUpdateSuccessRestoresPendingTest(t *testing.T) {
	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	update := healthUpdate{
		now:              now,
		nextDue:          hsTimePtr(now.Add(24 * time.Hour)),
		statusCode:       200,
		failureCount:     0,
		currentStatus:    "pending_test",
		configRevision:   7,
		dispatchRevision: 3,
		success:          true,
		restore:          true,
	}
	query, params := buildHealthUpdate("acct-1", update)
	if !strings.Contains(query, "last_health_success_at = $10") {
		t.Fatalf("成功必须写最后成功时间: %s", query)
	}
	if !strings.Contains(query, "status = $11") || !strings.Contains(query, "schedulable = 1") {
		t.Fatalf("待测试账户成功必须恢复 active/schedulable: %s", query)
	}
	if strings.Contains(query, "cooldown_until = $") {
		t.Fatalf("成功恢复不得写冷却时间: %s", query)
	}
	if len(params) != 15 {
		t.Fatalf("params len = %d, want 15: %#v", len(params), params)
	}
	if params[10] != "active" {
		t.Fatalf("status param = %#v, want active", params[10])
	}
	if params[11] != "acct-1" || params[12] != "pending_test" ||
		params[13] != int64(7) || params[14] != int64(3) {
		t.Fatalf("CAS 参数错误: %#v", params[11:])
	}
	if !strings.Contains(query, "AND status = $13") ||
		!strings.Contains(query, "config_revision = $14") ||
		!strings.Contains(query, "dispatch_revision = $15") {
		t.Fatalf("CAS guard 占位符错误: %s", query)
	}
}

func TestBuildHealthUpdateSuccessWithoutRestoreKeepsStatus(t *testing.T) {
	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	query, params := buildHealthUpdate("acct-2", healthUpdate{
		now: now, nextDue: hsTimePtr(now.Add(24 * time.Hour)), statusCode: 200,
		currentStatus: "active", configRevision: 1, dispatchRevision: 1,
		success: true,
	})
	if setsContain(query, "status = $") || setsContain(query, "schedulable =") {
		t.Fatalf("已 active 账户成功探测不得重写调度状态: %s", query)
	}
	if len(params) != 14 || params[10] != "acct-2" {
		// base 9 + last_health_success_at 1 = 10，再加 4 个 CAS 参数。
		t.Fatalf("params = %#v", params)
	}
}

// TestBuildHealthUpdateRestoresRecoveryStateClearsRetestWindow 锁定恢复态
// （T261）恢复成功语义：恢复 active / 可调度之外，还必须同步清 J1 冷却复测
// 观察窗残留（失败计数、观察起点、generation、最近复测时间与状态码），
// 避免页面展示陈旧失败计数与日后 fence 混入旧 generation。参数号验证覆盖
// 「意图 + 恢复 + 观察窗清理」全组合的动态顺延。
func TestBuildHealthUpdateRestoresRecoveryStateClearsRetestWindow(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	query, params := buildHealthUpdate("acct-9", healthUpdate{
		now: now, nextDue: hsTimePtr(now.Add(24 * time.Hour)), statusCode: 200,
		currentStatus: "temporary_unavailable", configRevision: 4, dispatchRevision: 2,
		success:              true,
		restore:              true,
		scheduleBalanceProbe: true,
	})
	for _, cleared := range []string{
		"cooldown_retest_failure_count = 0",
		"cooldown_retest_observation_started_at = NULL",
		"cooldown_retest_generation = NULL",
		"cooldown_retest_last_at = NULL",
		"cooldown_retest_last_status_code = NULL",
	} {
		if !strings.Contains(query, cleared) {
			t.Fatalf("恢复态恢复成功必须清观察窗残留（%s）: %s", cleared, query)
		}
	}
	// base 9 + last_health_success_at + 意图 + status = 12，CAS 4 个 = 16。
	if len(params) != 16 {
		t.Fatalf("params len = %d, want 16: %#v", len(params), params)
	}
	if !strings.Contains(query, "balance_query_next_refresh_at = $11") ||
		!strings.Contains(query, "status = $12") {
		t.Fatalf("意图与 status 参数号必须动态顺延: %s", query)
	}
	if params[10] != now.Format(time.RFC3339Nano) || params[11] != "active" {
		t.Fatalf("意图值与 status 参数错位: %#v", params[10:12])
	}
}

// TestRecoveryStateFailureKeepsStateMachineAndRetriesFast 锁定恢复态失败语义
// （T261）：temporary_unavailable / rate_limited 的状态机归 J1 冷却体系，
// 401/403 在恢复态不降级为 authFailure（不写 error、不按 24h 顺延），统一走
// 瞬态 5 分钟复测节奏。
func TestRecoveryStateFailureKeepsStateMachineAndRetriesFast(t *testing.T) {
	if !isRecoveryCandidateStatus("temporary_unavailable") || !isRecoveryCandidateStatus("rate_limited") {
		t.Fatal("恢复态判定必须覆盖 temporary_unavailable 与 rate_limited")
	}
	if isRecoveryCandidateStatus("active") || isRecoveryCandidateStatus("pending_test") || isRecoveryCandidateStatus("error") {
		t.Fatal("非恢复态不得误判为恢复态")
	}
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	schedule := healthSchedule{Interval: 24 * time.Hour}
	retried, stopped := nextHealthCheckAt(now, schedule, nil, false, false)
	if stopped || retried == nil || retried.Sub(now) > 5*time.Minute {
		t.Fatalf("恢复态失败（含 401/403 降权后）必须按瞬态 5 分钟节奏复测，got %v stopped=%v", retried, stopped)
	}
	authDemoted, stopped := nextHealthCheckAt(now, schedule, nil, false, true)
	if stopped || authDemoted == nil || authDemoted.Sub(now) <= 5*time.Minute {
		t.Fatalf("active 态认证失败应保持认证失败节奏（对照组）: %v stopped=%v", authDemoted, stopped)
	}
}

// TestBuildHealthUpdateAuthFailureNeverPasses 锁定 401/403 语义：写 error、
// 不可调度、不写冷却，错误码固定为 connectivity_auth_failed 以支持后续
// 成功探测恢复。
func TestBuildHealthUpdateAuthFailureNeverPasses(t *testing.T) {
	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	query, params := buildHealthUpdate("acct-3", healthUpdate{
		now: now, nextDue: hsTimePtr(now.Add(24 * time.Hour)), statusCode: 401,
		errorCode: "invalid_api_key", errorMessage: "密钥无效",
		currentStatus: "active", configRevision: 2, dispatchRevision: 5,
		authFailure: true,
	})
	if !strings.Contains(query, "status = $10") || !strings.Contains(query, "schedulable = 0") {
		t.Fatalf("认证失败必须落 error 且不可调度: %s", query)
	}
	if !strings.Contains(query, "cooldown_until = NULL") {
		t.Fatalf("认证失败不得写冷却: %s", query)
	}
	if !strings.Contains(query, "last_error_code = $11") {
		t.Fatalf("认证失败必须写稳定错误码: %s", query)
	}
	if strings.Contains(query, "last_health_success_at =") {
		t.Fatalf("认证失败不得写成功时间: %s", query)
	}
	if len(params) != 17 {
		t.Fatalf("params len = %d, want 17: %#v", len(params), params)
	}
	if params[9] != "error" || params[10] != "connectivity_auth_failed" || params[11] != "密钥无效" {
		t.Fatalf("认证失败状态/错误码参数错误: %#v", params[9:12])
	}
	if params[12] != "acct-3" || params[13] != "active" ||
		params[14] != int64(2) || params[15] != int64(5) {
		t.Fatalf("CAS 参数错误: %#v", params[12:])
	}
	if params[16] != now {
		t.Fatalf("并发成功守卫开始时间 = %#v, want %v", params[16], now)
	}
	if !strings.Contains(query, "pg_input_is_valid(last_health_success_at, 'timestamptz')") {
		t.Fatalf("非成功写入必须带安全成功时间守卫: %s", query)
	}
}

func TestBuildHealthUpdateTransientKeepsStatus(t *testing.T) {
	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	query, params := buildHealthUpdate("acct-4", healthUpdate{
		now: now, nextDue: hsTimePtr(now.Add(5 * time.Minute)), errorCode: "connectivity_upstream_unavailable",
		currentStatus: "active", configRevision: 1, dispatchRevision: 1, transient: true,
	})
	if setsContain(query, "status = $") || setsContain(query, "schedulable =") ||
		setsContain(query, "cooldown_until") {
		t.Fatalf("网络/5xx 只记录健康事实，不得改调度状态: %s", query)
	}
	if params[3] != "connectivity_upstream_unavailable" {
		t.Fatalf("健康事实错误码未写入: %#v", params[3])
	}
	if len(params) != 14 || params[9] != "acct-4" || params[10] != "active" {
		t.Fatalf("CAS 参数错误: %#v", params)
	}
}

// TestBuildHealthUpdateMissingProbeSpecAdvancesDue 锁定无探测规格的退避事实：
// 必须写 last_health_check_at/next_health_check_at 与稳定错误码，避免
// pending_test 每 tick 被重新选中。
func TestBuildHealthUpdateStoppedSuccessWritesNullNext(t *testing.T) {
	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	query, params := buildHealthUpdate("acct-stopped", healthUpdate{
		now: now, nextDue: nil, statusCode: 200,
		currentStatus: "active", configRevision: 1, dispatchRevision: 1,
		success: true,
	})
	if !strings.Contains(query, "next_health_check_at = $2") || params[1] != nil {
		t.Fatalf("停止成功必须写 NULL next: %s params=%#v", query, params)
	}
	if strings.Contains(query, "pg_input_is_valid") || len(params) != 14 {
		t.Fatalf("成功写入不得附加非成功并发守卫: %s len=%d", query, len(params))
	}
}

func TestBuildHealthUpdateFailureGuardUsesProbeStart(t *testing.T) {
	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	started := now.Add(-10 * time.Second)
	query, params := buildHealthUpdate("acct-guard", healthUpdate{
		now: now, probeStartedAt: started, nextDue: hsTimePtr(now.Add(5 * time.Minute)),
		errorCode:     "connectivity_probe_failed",
		currentStatus: "active", configRevision: 1, dispatchRevision: 1, transient: true,
	})
	if !strings.Contains(query, "pg_input_is_valid(last_health_success_at, 'timestamptz')") ||
		!strings.Contains(query, "<= $14::timestamptz") {
		t.Fatalf("非成功写入必须带安全成功时间守卫: %s", query)
	}
	if len(params) != 14 || params[13] != started {
		t.Fatalf("守卫参数应为探测开始时间: %#v", params)
	}
}

func TestBuildHealthUpdateMissingProbeSpecAdvancesDue(t *testing.T) {
	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	query, params := buildHealthUpdate("acct-missing-spec", healthUpdate{
		now: now, nextDue: hsTimePtr(now.Add(5 * time.Minute)),
		errorCode: "connectivity_probe_spec_missing", errorMessage: "账户没有可用于连接测试的请求形态",
		currentStatus: "pending_test", configRevision: 1, dispatchRevision: 1, transient: true,
	})
	if !strings.Contains(query, "last_health_check_at = $1") || !strings.Contains(query, "next_health_check_at = $2") {
		t.Fatalf("无规格必须推进健康检查时间: %s", query)
	}
	if params[3] != "connectivity_probe_spec_missing" {
		t.Fatalf("错误码 = %#v", params[3])
	}
	if setsContain(query, "status = $") {
		t.Fatalf("无规格不得改调度状态: %s", query)
	}
}

func TestNextHealthCheckAt(t *testing.T) {
	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	schedule := healthSchedule{Interval: 24 * time.Hour}
	got, stopped := nextHealthCheckAt(now, schedule, nil, true, false)
	if stopped || got == nil {
		t.Fatalf("成功探测不得停止: %v %v", got, stopped)
	}
	if delta := got.Sub(now.Add(24 * time.Hour)); delta < 0 || delta > time.Hour {
		t.Fatalf("成功探测间隔偏移必须落在 [0,1h]: %v", delta)
	}
	transient, stopped := nextHealthCheckAt(now, schedule, nil, false, false)
	if stopped || transient == nil || !transient.Equal(now.Add(transientRetryDelay)) {
		t.Fatalf("瞬态失败复测 = %v stopped=%v, want %v", transient, stopped, now.Add(transientRetryDelay))
	}
	auth, stopped := nextHealthCheckAt(now, schedule, nil, false, true)
	if stopped || auth == nil {
		t.Fatalf("认证失败不得停止: %v %v", auth, stopped)
	}
	if delta := auth.Sub(now.Add(24 * time.Hour)); delta < -time.Hour || delta > time.Hour {
		t.Fatalf("认证失败必须使用全局 ±Window 偏移: %v", delta)
	}
	// 旧 accountHealthCheckJitterMinutes 设置不再被读取或影响认证失败。
	if strings.Contains(connectivityScheduleQuery, "accountHealthCheckJitterMinutes") ||
		!strings.Contains(connectivityScheduleQuery, "accountHealthCheckIntervalHours") {
		t.Fatalf("schedule 查询不得再读取旧 jitter 设置: %s", connectivityScheduleQuery)
	}
	// 基础间隔 1h：3 天前活跃落入 2h 档，成功偏移落在 [0,30m]。
	oldActivity := now.Add(-3 * 24 * time.Hour)
	tiered, stopped := nextHealthCheckAt(now, healthSchedule{Interval: time.Hour}, &oldActivity, true, false)
	if stopped || tiered == nil {
		t.Fatalf("活跃度档位不得停止: %v %v", tiered, stopped)
	}
	if delta := tiered.Sub(now.Add(2 * time.Hour)); delta < 0 || delta > 30*time.Minute {
		t.Fatalf("3 天不活跃成功间隔应为 2h + [0,30m]: %v", delta)
	}
	// 超过 90 天活动：成功返回无下一次计划。
	over := now.Add(-90*24*time.Hour - time.Second)
	stoppedNext, stopped := nextHealthCheckAt(now, healthSchedule{Interval: time.Hour}, &over, true, false)
	if !stopped || stoppedNext != nil {
		t.Fatalf("超过 90 天成功应停止主动探测: %v %v", stoppedNext, stopped)
	}
}

func TestNextFailureState(t *testing.T) {
	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	count, startedAt := nextFailureState(candidate{FailureCount: 2}, now, true)
	if count != 0 || startedAt != nil {
		t.Fatalf("成功必须清零失败状态: %d %#v", count, startedAt)
	}
	count, startedAt = nextFailureState(candidate{FailureCount: 2}, now, false)
	if count != 3 {
		t.Fatalf("失败计数 = %d, want 3", count)
	}
	if text, ok := startedAt.(string); !ok || text != now.Format(time.RFC3339Nano) {
		t.Fatalf("首次失败起始时间 = %#v", startedAt)
	}
	count, startedAt = nextFailureState(candidate{
		FailureCount:     4,
		FailureStartedAt: sql.NullString{String: "2026-11-20T10:00:00Z", Valid: true},
	}, now, false)
	if count != 5 {
		t.Fatalf("失败计数 = %d, want 5", count)
	}
	if text, ok := startedAt.(string); !ok || text != "2026-11-20T10:00:00Z" {
		t.Fatalf("既有失败起始时间必须保留: %#v", startedAt)
	}
}

func TestBoundedMessage(t *testing.T) {
	if got := boundedMessage("  短消息  "); got != "短消息" {
		t.Fatalf("boundedMessage = %q", got)
	}
	long := strings.Repeat("汉", 1005)
	got := boundedMessage(long)
	if len([]rune(got)) != 1001 || !strings.HasSuffix(got, "…") {
		t.Fatalf("超长消息必须按 rune 截断: %d", len([]rune(got)))
	}
}

func TestIsConnectivityAuthError(t *testing.T) {
	if !isConnectivityAuthError(" connectivity_auth_failed ") {
		t.Fatal("连接认证失败码必须可识别")
	}
	if isConnectivityAuthError("invalid_api_key") {
		t.Fatal("其他错误码不得视为连接认证失败")
	}
}

// setsContain 只在 UPDATE ... SET 段内检查，避免把 CAS guard 的
// `AND status = $n` 误判为状态写入。
func setsContain(query, fragment string) bool {
	index := strings.Index(query, " WHERE ")
	if index < 0 {
		return false
	}
	return strings.Contains(query[:index], fragment)
}
