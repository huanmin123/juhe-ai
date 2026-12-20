package mockdata

// business 域内容的 PG 集成断言：与覆盖断言和页面数据来源对齐的关键状态样本
// （账户状态、路由模式、授权状态、账户级凭据规则样本、模型 scope/status、
// 题库、媒体任务状态分布、授权实例）。

import (
	"context"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcrypto"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

func TestSeedResponseInspectionPolicies(t *testing.T) {
	db := pgtestkit.NewTestDatabase(t).DB
	ctx := context.Background()
	if _, err := schema.EnsurePostgres(ctx, db); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	writer := businessWriter{ctx: ctx, now: time.Now(), env: &env{db: db, pkCache: map[string][]string{}}, counts: map[string]int{}}
	if err := writer.seedResponseInspectionPolicies(tx); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM "+bt("response_inspection_policies")+" WHERE protocol_code='openai' AND scope_type='protocol' AND provider_code IS NULL").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("expected three protocol policies, got %d", n)
	}
}

func TestBusinessDomainContent(t *testing.T) {
	dsn := pgtestkit.NewTestDatabase(t).DSN
	report := runMockdataForTest(t, dsn, time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC), "")
	_ = report

	env, err := newEnv(Options{DSN: dsn, Days: 1, DailyRequests: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = env.Close() }()
	ctx := context.Background()
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := env.db.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	b := qualified(SchemaBusiness, "accounts")
	// 账户状态两极：active 与不可调度状态族各有样本。
	if n := count("SELECT COUNT(*) FROM " + b + " WHERE status = 'active'"); n < 1 {
		t.Fatal("缺 active 账户样本")
	}
	if n := count("SELECT COUNT(*) FROM " + b + " WHERE status IN ('disabled','pending_test','error','rate_limited','temporary_unavailable','expired')"); n < 1 {
		t.Fatal("缺不可调度状态账户样本")
	}
	// 布尔列与 0/1 列的列型正确落库（capability_domain 四值）。
	if n := count("SELECT COUNT(*) FROM " + b + " WHERE capability_domain = 'video'"); n < 1 {
		t.Fatal("缺 video capability 样本（acc_media）")
	}
	// revision 41 协议单选终态：账号行 protocol_face 恒为九值之一、非空且与
	// capability_domain 一致（chat 行 4 个协议面、五域行 = 域名）；授权实例
	// 继承来源账户的协议面。
	if n := count(`SELECT COUNT(*) FROM ` + b + ` WHERE protocol_face IS NULL
		OR protocol_face NOT IN ('chat_completions','responses','messages','generate_content','video','audio','image','embedding','rerank')
		OR (capability_domain = 'chat' AND protocol_face NOT IN ('chat_completions','responses','messages','generate_content'))
		OR (capability_domain <> 'chat' AND protocol_face <> capability_domain)`); n != 0 {
		t.Fatalf("mock 账户 protocol_face 非空性/九值/域一致性不符: %d", n)
	}
	if n := count(`SELECT COUNT(*) FROM ` + b + ` inst
		JOIN ` + b + ` src ON src.id = inst.authorization_instance_source_account_id
		WHERE inst.protocol_face <> src.protocol_face`); n != 0 {
		t.Fatalf("授权实例 protocol_face 未继承来源账户: %d", n)
	}
	// v27 检查模型是支持项引用：未软删资源账户必须带检查模型且落在本账户支持项
	// 集合内；授权实例不持有支持项、检查模型为 NULL（与延迟约束触发器一致）。
	support := qualified(SchemaBusiness, "account_supported_models")
	if n := count(`SELECT COUNT(*) FROM ` + b + ` a
		WHERE a.deleted_at IS NULL AND a.authorization_instance_authorization_id IS NULL
		  AND (a.health_check_supported_model_id IS NULL OR NOT EXISTS (
		    SELECT 1 FROM ` + support + ` s WHERE s.account_id = a.id AND s.id = a.health_check_supported_model_id))`); n != 0 {
		t.Fatalf("资源账户检查模型未引用本账户支持项: %d", n)
	}
	if n := count(`SELECT COUNT(*) FROM ` + b + ` a
		WHERE a.authorization_instance_authorization_id IS NOT NULL
		  AND (a.health_check_supported_model_id IS NOT NULL OR EXISTS (
		    SELECT 1 FROM ` + support + ` s WHERE s.account_id = a.id))`); n != 0 {
		t.Fatalf("授权实例不应持有支持项或检查模型: %d", n)
	}
	if n := count(`SELECT COUNT(*) FROM ` + support + ` WHERE match_mode <> 'exact'`); n != 0 {
		t.Fatalf("mockdata 支持项应为 exact: %d", n)
	}
	// 五域退役（AI账户上游接口能力设计 §3.2，revision 30 清洗终态）：五域账户
	// 连接行不写 account_endpoint_modes，chat 域账户维持声明行——造数后
	// upgrade 清洗步骤无可清洗行。
	if n := count(`SELECT COUNT(*) FROM ` + qualified(SchemaBusiness, "account_endpoint_modes") + ` em
		JOIN ` + qualified(SchemaBusiness, "account_connections") + ` ac ON ac.id = em.connection_id
		JOIN ` + b + ` a ON a.id = ac.account_id
		WHERE a.capability_domain <> 'chat'`); n != 0 {
		t.Fatalf("五域账户不应有 endpoint mode 连接行: %d", n)
	}
	if n := count(`SELECT COUNT(*) FROM ` + qualified(SchemaBusiness, "account_endpoint_modes") + ` em
		JOIN ` + qualified(SchemaBusiness, "account_connections") + ` ac ON ac.id = em.connection_id
		JOIN ` + b + ` a ON a.id = ac.account_id
		WHERE a.capability_domain = 'chat'`); n < 1 {
		t.Fatal("chat 域账户应维持 endpoint mode 声明行样本")
	}
	if n := count("SELECT COUNT(*) FROM " + b + " WHERE capability_domain <> 'chat' AND (health_check_endpoint_mode IS NULL OR health_check_endpoint_mode = '')"); n != 0 {
		t.Fatalf("五域账户健康检查形态应落域常量记录值: %d", n)
	}
	// 路由模式三种 + 分组绑定。
	if n := count("SELECT COUNT(DISTINCT mode) FROM " + qualified(SchemaBusiness, "route_strategies")); n < 3 {
		t.Fatalf("路由模式分布 %d < 3", n)
	}
	// 授权状态两极 + 团队授权来源。
	if n := count("SELECT COUNT(*) FROM " + qualified(SchemaBusiness, "resource_authorizations") + " WHERE status = 'active'"); n < 1 {
		t.Fatal("缺 active 授权样本")
	}
	if n := count("SELECT COUNT(*) FROM " + qualified(SchemaBusiness, "resource_authorizations") + " WHERE effective_source_type = 'team'"); n < 1 {
		t.Fatal("缺团队授权样本")
	}
	// 账户级规则样本：ruleSamples 账户（余额自动关闭账户）的凭据信封携带
	// error_handling_rules（限流冷却 + 临时停调）与 response_inspection_rules
	//（输出污染切号）——revision 46 多 key 退役后两键仍是账户级能力
	//（gateway error_policy / gatewayresponse inspection 消费）。
	var ruleEnvelope string
	if err := env.db.QueryRowContext(ctx, "SELECT credentials_encrypted FROM "+b+" WHERE id = $1",
		CleanupIDPrefix+"acc_multikey").Scan(&ruleEnvelope); err != nil {
		t.Fatal(err)
	}
	var rulePayload map[string]any
	if err := accountcrypto.DecryptJSON(mockDefaultRuntimeSecret, ruleEnvelope, &rulePayload); err != nil {
		t.Fatalf("解密规则样本账户凭据: %v", err)
	}
	errorRules, ok := rulePayload["error_handling_rules"].([]any)
	if !ok || len(errorRules) < 2 {
		t.Fatalf("缺账户级错误处理规则样本: %v", rulePayload["error_handling_rules"])
	}
	inspectionRules, ok := rulePayload["response_inspection_rules"].([]any)
	if !ok || len(inspectionRules) < 1 {
		t.Fatalf("缺账户级响应检查规则样本: %v", rulePayload["response_inspection_rules"])
	}
	firstErrorRule, _ := errorRules[0].(map[string]any)
	if firstErrorRule["action"] != "rate_limited" {
		t.Fatalf("错误处理规则样本形态不符: %v", firstErrorRule)
	}
	firstInspectionRule, _ := inspectionRules[0].(map[string]any)
	if firstInspectionRule["action"] != "retry_next_account" {
		t.Fatalf("响应检查规则样本形态不符: %v", firstInspectionRule)
	}
	// 模型目录：global scope 承载 draft/disabled 状态样本（personal 已退役）。
	if n := count("SELECT COUNT(*) FROM " + qualified(SchemaBusiness, "models") + " WHERE scope = 'global'"); n < 1 {
		t.Fatal("缺 global 模型样本")
	}
	if n := count("SELECT COUNT(DISTINCT status) FROM " + qualified(SchemaBusiness, "models")); n < 2 {
		t.Fatalf("模型状态分布 %d < 2", n)
	}
	// 题库三态。
	if n := count("SELECT COUNT(*) FROM " + qualified(SchemaBusiness, "model_check_question_bank") + " WHERE status = 'approved'"); n < 1 {
		t.Fatal("缺 approved 题目")
	}
	if n := count("SELECT COUNT(*) FROM " + qualified(SchemaBusiness, "model_check_question_bank") + " WHERE status = 'rejected'"); n < 1 {
		t.Fatal("缺 rejected 题目")
	}
	// media_jobs：video 六状态、音频三 kind、owner 列与 Key 同源。
	if n := count("SELECT COUNT(DISTINCT status) FROM " + qualified(SchemaBusiness, "media_jobs") + " WHERE kind = 'video'"); n < 4 {
		t.Fatalf("video 状态分布 %d < 4", n)
	}
	if n := count("SELECT COUNT(*) FROM " + qualified(SchemaBusiness, "media_jobs") + " WHERE kind IN ('audio_speech','audio_transcription')"); n < 3 {
		t.Fatalf("音频任务样本 %d < 3", n)
	}
	if n := count("SELECT COUNT(*) FROM " + qualified(SchemaBusiness, "media_jobs") + " WHERE owner_system_account_id = ''"); n != 0 {
		t.Fatalf("media_jobs owner 列存在空串: %d", n)
	}
	// 授权实例：实例账户引用真实默认分组（sys_admin grantee 也必须有实例）。
	if n := count("SELECT COUNT(*) FROM " + b + " WHERE authorization_instance_source_account_id IS NOT NULL"); n < 1 {
		t.Fatal("缺授权实例账户")
	}
	if n := count(`SELECT COUNT(*) FROM ` + b + ` i
		LEFT JOIN ` + qualified(SchemaBusiness, "group_accounts") + ` ga ON ga.account_id = i.id
		WHERE i.authorization_instance_source_account_id IS NOT NULL AND ga.group_id IS NULL`); n != 0 {
		t.Fatalf("实例账户缺默认分组绑定: %d", n)
	}
	if n := count(`SELECT COUNT(*) FROM ` + b + ` i
		JOIN ` + qualified(SchemaBusiness, "group_accounts") + ` ga ON ga.account_id = i.id
		JOIN ` + qualified(SchemaBusiness, "groups") + ` g ON g.id = ga.group_id
		WHERE i.authorization_instance_source_account_id IS NOT NULL AND g.system_account_id <> i.system_account_id`); n != 0 {
		t.Fatalf("实例账户分组不属于被授权人: %d", n)
	}
	// 账户测试任务三态 + 会话链接。
	if n := count("SELECT COUNT(*) FROM " + qualified(SchemaBusiness, "account_test_tasks")); n < 3 {
		t.Fatalf("账户测试任务样本 %d < 3", n)
	}
	if n := count("SELECT COUNT(*) FROM " + qualified(SchemaBusiness, "account_test_session_tasks")); n < 3 {
		t.Fatalf("测试会话链接样本 %d < 3", n)
	}
	// 触发器联动：system_accounts 插入应生成查看者健康行（PG 触发器链验证）。
	if n := count("SELECT COUNT(*) FROM " + qualified(SchemaBusiness, "account_list_availability_projection_viewer_health")); n < 1 {
		t.Fatal("缺查看者健康触发器行")
	}
	// 摘要与库内数据一致：main Key 的明文哈希能对上 key_hash。
	if n := count("SELECT COUNT(*) FROM "+qualified(SchemaBusiness, "api_keys")+" WHERE id = $1 AND key_hash = $2",
		CleanupIDPrefix+"key_main", secretHash("sk-"+CleanupTracePrefix+"main-"+repeatK(24))); n != 1 {
		t.Fatal("main Key 的 key_hash 与摘要明文不一致")
	}
}

// repeatK 生成 n 个 'k'（main Key 明文的尾段）。
func repeatK(n int) string {
	out := make([]byte, n)
	for i := range out {
		out[i] = 'k'
	}
	return string(out)
}
