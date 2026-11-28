// revision 29/30 数据步骤执行器 PG 集成测试（T222-B1；同 migration_test.go
// 的 pgtestkit 形态，外部依赖授权门由 pgtestkit 承担：未授权 SKIP，授权后
// 直连 dev PG 隔离临时库）。覆盖《AI账户能力域向量重排拆分设计》§6 与
// 《AI账户上游接口能力设计》§3 两个 RequiredBeforeStartup 发布阻断步骤的
// 端到端行为（此前仅退役终态/单元面有覆盖，发布历史形状无自动化验证）：
//   - rev29（UpgradeRuleVersionV2/VerifyRuleVersionV2）：历史形状库
//     （m2_finalized + ruleVersion=1、向量/重排声明行落 chat 旧域）→ 执行
//     （记录 1→2 专用通道 + chat→embedding/rerank 重写、实例继承、其余域
//     不动、凭据密文不动）→ 核验通过 → 幂等重跑零重写；
//   - rev29 失败清单：混合声明（vector/rerank 与对话锚同存）阻断不写行、
//     解密失败阻断不写行，修复后同步骤重跑收敛；
//   - rev30（RetireCapabilityDeclarations/VerifyCapabilityDeclarationRetirement）：
//     历史形状库（五域账户凭据仍带 supported_endpoint_modes 键 + 连接行）→
//     执行（键清洗、连接行删除、chat 域与凭据不动、软删除行对称清洗）→
//     核验通过 → 幂等重跑零写入；解密失败 fail-closed 零写入。
package capabilitydomain

import (
	"context"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcrypto"
	capdomain "github.com/huanminabc/juhe-ai/backend-go-platform/capabilitydomain"
)

// v2LegacyRecordJSON 是历史 ruleVersion=1 阶段记录的库内 JSON 字面量（rev28
// 时代存量库的真实记录形态；现行 Run 直接写 2，历史值 1 只能经
// UpgradeRecordRuleVersion 专用通道升级）。
const v2LegacyRecordJSON = `{"stage":"m2_finalized","ruleVersion":1,"updatedAt":"2026-10-01T00:00:00Z"}`

// TestUpgradeRuleVersionV2HistoricalShapeEndToEndOnPostgres 覆盖 rev29 主路径：
// 历史形状库（向量/重排声明行按 v1 物化落 chat、阶段记录 ruleVersion=1）→
// 执行（记录升级 + 重写 + 实例继承 + 非涉及域不动 + 凭据不动）→ 核验通过 →
// 幂等重跑零重写。
func TestUpgradeRuleVersionV2HistoricalShapeEndToEndOnPostgres(t *testing.T) {
	db := openMigrationDB(t)
	// 历史形状：v1 推导物化后，embeddings_json/rerank_json 属对话锚集、落
	// chat（DEFAULT），video 行已物化 video；实例行落源 v1 推导域 chat。
	seedFixtures(t, db, []accountFixture{
		{id: "acct-chat", modesJSON: `["chat_json","responses_json"]`},
		{id: "acct-embed", modesJSON: `["embeddings_json"]`},
		{id: "acct-rerank", modesJSON: `["rerank_json"]`},
		{id: "acct-video", modesJSON: `["video_create"]`, domain: "video"},
		{id: "inst-of-embed", sourceID: "acct-embed"},
	})
	if _, err := db.Exec(`INSERT INTO "juhe_business"."global_settings" (key, value_json, updated_at) VALUES ($1, $2, '2026-10-01T00:00:00Z')`,
		capdomain.MigrationSettingKey, v2LegacyRecordJSON); err != nil {
		t.Fatalf("seed legacy ruleVersion=1 record: %v", err)
	}
	ctx := context.Background()

	// 核验前置：历史记录 ruleVersion=1 走严格 ReadRecord 必然拒绝（升级只经
	// Apply 的专用通道），与管线 Satisfied（先查 ruleVersion='2' 记录）一致。
	if _, err := VerifyRuleVersionV2(ctx, db, v2UpgradeOptions()); err == nil {
		t.Fatal("ruleVersion=1 历史记录上 VerifyRuleVersionV2 必须报错（严格读取不接受旧值）")
	}

	// 凭据密文基线：rev29 只改 capability_domain，不得触碰凭据键（键清洗归
	// revision 30）。
	credentialBefore := map[string]string{}
	for _, id := range []string{"acct-embed", "inst-of-embed", "acct-chat"} {
		var sealed string
		if err := db.QueryRow(`SELECT credentials_encrypted FROM "juhe_business"."accounts" WHERE id = $1`, id).Scan(&sealed); err != nil {
			t.Fatalf("read credentials of %s: %v", id, err)
		}
		credentialBefore[id] = sealed
	}

	upgrade, err := UpgradeRuleVersionV2(ctx, db, v2UpgradeOptions())
	if err != nil {
		t.Fatalf("v2 upgrade: %v", err)
	}
	if !upgrade.Ready() {
		t.Fatalf("历史形状 happy path 必须收敛: failures=%+v mixed=%+v", upgrade.Failures, upgrade.MixedDeclarations)
	}
	if !upgrade.RecordUpgraded {
		t.Fatal("ruleVersion 1→2 专用通道必须标记 RecordUpgraded")
	}
	if upgrade.Record == nil || upgrade.Record.RuleVersion != 2 || upgrade.Record.Stage != capdomain.StageM2Finalized {
		t.Fatalf("阶段记录应为 ruleVersion=2 且 m2_finalized: %+v", upgrade.Record)
	}
	if upgrade.AccountsTotal != 5 {
		t.Fatalf("accountsTotal = %d, want 5", upgrade.AccountsTotal)
	}
	// 重写计划：三个直接涉及行（向量、重排、实例继承），其余域不动。
	if upgrade.ReassignedRows != 3 {
		t.Fatalf("reassignedRows = %d, want 3: %+v", upgrade.ReassignedRows, upgrade.Reassigned)
	}
	wantReassigned := map[string]V2Reassignment{
		"acct-embed":    {AccountID: "acct-embed", From: "chat", To: "embedding"},
		"acct-rerank":   {AccountID: "acct-rerank", From: "chat", To: "rerank"},
		"inst-of-embed": {AccountID: "inst-of-embed", From: "chat", To: "embedding"},
	}
	if len(upgrade.Reassigned) != len(wantReassigned) {
		t.Fatalf("reassigned 明细数 = %d, want %d: %+v", len(upgrade.Reassigned), len(wantReassigned), upgrade.Reassigned)
	}
	for _, got := range upgrade.Reassigned {
		want, ok := wantReassigned[got.AccountID]
		if !ok || want != got {
			t.Fatalf("reassigned 明细不符: got %+v", got)
		}
	}
	wantDomains := map[string]string{
		"acct-chat":     "chat",
		"acct-embed":    "embedding",
		"acct-rerank":   "rerank",
		"acct-video":    "video",
		"inst-of-embed": "embedding",
	}
	for id, want := range wantDomains {
		if got := accountDomain(t, db, id); got != want {
			t.Fatalf("account %s domain = %q, want %q", id, got, want)
		}
	}
	for id, before := range credentialBefore {
		var sealed string
		if err := db.QueryRow(`SELECT credentials_encrypted FROM "juhe_business"."accounts" WHERE id = $1`, id).Scan(&sealed); err != nil {
			t.Fatalf("re-read credentials of %s: %v", id, err)
		}
		if sealed != before {
			t.Fatalf("rev29 不得改写凭据：%s 密文变化（键清洗归 revision 30）", id)
		}
	}

	// 核验：记录已升级 + 数据面收敛（pending=0）。
	verify, err := VerifyRuleVersionV2(ctx, db, v2UpgradeOptions())
	if err != nil {
		t.Fatalf("v2 verify: %v", err)
	}
	if !verify.Ready() || verify.PendingRows != 0 {
		t.Fatalf("v2 核验应通过且 pending=0: %+v failures=%+v mixed=%+v", verify, verify.Failures, verify.MixedDeclarations)
	}

	// 幂等重跑：记录已升级跳过升级步、数据面重算后无重写、落库域不变。
	rerun, err := UpgradeRuleVersionV2(ctx, db, v2UpgradeOptions())
	if err != nil {
		t.Fatalf("v2 rerun: %v", err)
	}
	if !rerun.Ready() || rerun.RecordUpgraded || rerun.ReassignedRows != 0 {
		t.Fatalf("幂等重跑应零重写: ready=%v recordUpgraded=%v reassigned=%d", rerun.Ready(), rerun.RecordUpgraded, rerun.ReassignedRows)
	}
	for id, want := range wantDomains {
		if got := accountDomain(t, db, id); got != want {
			t.Fatalf("幂等重跑后 %s domain = %q, want %q", id, got, want)
		}
	}
	record, ok := storedRecord(t, db)
	if !ok || record.RuleVersion != 2 || record.Stage != capdomain.StageM2Finalized {
		t.Fatalf("重跑后阶段记录应保持 ruleVersion=2 m2_finalized: %+v ok=%v", record, ok)
	}
}

// TestUpgradeRuleVersionV2MixedDeclarationBlocksOnPostgres 覆盖 rev29 混合声明
// 失败清单路径：vector/rerank 与对话锚同存的账户进 mixedDeclarations 人工清单、
// 阻断重写且不写任何数据行；修复声明后同步骤重跑收敛。
func TestUpgradeRuleVersionV2MixedDeclarationBlocksOnPostgres(t *testing.T) {
	db := openMigrationDB(t)
	seedFixtures(t, db, []accountFixture{
		{id: "acct-good", modesJSON: `["embeddings_json"]`},
		{id: "acct-mixed", modesJSON: `["chat_json","embeddings_json"]`},
	})
	if _, err := db.Exec(`INSERT INTO "juhe_business"."global_settings" (key, value_json, updated_at) VALUES ($1, $2, '2026-10-01T00:00:00Z')`,
		capdomain.MigrationSettingKey, v2LegacyRecordJSON); err != nil {
		t.Fatalf("seed legacy record: %v", err)
	}
	ctx := context.Background()

	upgrade, err := UpgradeRuleVersionV2(ctx, db, v2UpgradeOptions())
	if err != nil {
		t.Fatalf("v2 upgrade: %v", err)
	}
	if upgrade.Ready() {
		t.Fatalf("混合声明必须阻断收敛: %+v", upgrade)
	}
	if len(upgrade.MixedDeclarations) != 1 || upgrade.MixedDeclarations[0].AccountID != "acct-mixed" ||
		upgrade.MixedDeclarations[0].Kind != capdomain.FailureMixedVectorRerank {
		t.Fatalf("mixedDeclarations = %+v, want 仅 acct-mixed(%s)", upgrade.MixedDeclarations, capdomain.FailureMixedVectorRerank)
	}
	if len(upgrade.Failures) != 0 {
		t.Fatalf("混合声明不是失败清单项: %+v", upgrade.Failures)
	}
	// 全有或全无：混合阻断时直接涉及的好行同样不得写入。
	if got := accountDomain(t, db, "acct-good"); got != "chat" {
		t.Fatalf("混合阻断时不得写任何行：acct-good domain = %q, want chat", got)
	}
	if got := accountDomain(t, db, "acct-mixed"); got != "chat" {
		t.Fatalf("混合行不得被改写：acct-mixed domain = %q, want chat", got)
	}

	// 核验同样不收敛（混合清单非空）。
	verify, err := VerifyRuleVersionV2(ctx, db, v2UpgradeOptions())
	if err != nil {
		t.Fatalf("v2 verify: %v", err)
	}
	if verify.Ready() || len(verify.MixedDeclarations) != 1 {
		t.Fatalf("核验必须携带混合清单且不收敛: %+v", verify)
	}

	// 修复：混合行拆分为纯对话声明 → 同步骤重跑收敛（好行落域、混合行保 chat）。
	if _, err := db.Exec(`UPDATE "juhe_business"."accounts" SET credentials_encrypted = $1 WHERE id = 'acct-mixed'`,
		fixtureCredentials(t, accountFixture{id: "acct-mixed", modesJSON: `["chat_json"]`})); err != nil {
		t.Fatalf("repair mixed declaration: %v", err)
	}
	repaired, err := UpgradeRuleVersionV2(ctx, db, v2UpgradeOptions())
	if err != nil {
		t.Fatalf("v2 upgrade after repair: %v", err)
	}
	if !repaired.Ready() || len(repaired.MixedDeclarations) != 0 {
		t.Fatalf("修复后重跑应收敛: failures=%+v mixed=%+v", repaired.Failures, repaired.MixedDeclarations)
	}
	if got := accountDomain(t, db, "acct-good"); got != "embedding" {
		t.Fatalf("修复重跑后 acct-good domain = %q, want embedding", got)
	}
	if got := accountDomain(t, db, "acct-mixed"); got != "chat" {
		t.Fatalf("纯对话混合行修复后应保 chat，got %q", got)
	}
}

// TestUpgradeRuleVersionV2DecryptFailureBlocksOnPostgres 覆盖 rev29 解密失败
// 失败清单路径：坏信封行入失败清单、阻断一切重写；修复凭据后重跑收敛。
func TestUpgradeRuleVersionV2DecryptFailureBlocksOnPostgres(t *testing.T) {
	db := openMigrationDB(t)
	seedFixtures(t, db, []accountFixture{
		{id: "acct-good", modesJSON: `["rerank_json"]`},
		{id: "acct-bad", credentialsRaw: "not-a-v1-envelope"},
	})
	if _, err := db.Exec(`INSERT INTO "juhe_business"."global_settings" (key, value_json, updated_at) VALUES ($1, $2, '2026-10-01T00:00:00Z')`,
		capdomain.MigrationSettingKey, v2LegacyRecordJSON); err != nil {
		t.Fatalf("seed legacy record: %v", err)
	}

	upgrade, err := UpgradeRuleVersionV2(context.Background(), db, v2UpgradeOptions())
	if err != nil {
		t.Fatalf("v2 upgrade: %v", err)
	}
	if upgrade.Ready() {
		t.Fatalf("解密失败必须阻断收敛: %+v", upgrade)
	}
	if len(upgrade.Failures) != 1 || upgrade.Failures[0].AccountID != "acct-bad" ||
		upgrade.Failures[0].Kind != capdomain.FailureCredentialsDecrypt {
		t.Fatalf("failures = %+v, want 仅 acct-bad(%s)", upgrade.Failures, capdomain.FailureCredentialsDecrypt)
	}
	// 阻断时零重写：好行保持 chat。
	if got := accountDomain(t, db, "acct-good"); got != "chat" {
		t.Fatalf("解密失败阻断时不得写任何行：acct-good domain = %q, want chat", got)
	}

	// 修复坏信封 → 重跑收敛。
	if _, err := db.Exec(`UPDATE "juhe_business"."accounts" SET credentials_encrypted = $1 WHERE id = 'acct-bad'`,
		fixtureCredentials(t, accountFixture{id: "acct-bad", modesJSON: `["chat_json"]`})); err != nil {
		t.Fatalf("repair credentials: %v", err)
	}
	repaired, err := UpgradeRuleVersionV2(context.Background(), db, v2UpgradeOptions())
	if err != nil {
		t.Fatalf("v2 upgrade after repair: %v", err)
	}
	if !repaired.Ready() {
		t.Fatalf("修复后重跑应收敛: failures=%+v mixed=%+v", repaired.Failures, repaired.MixedDeclarations)
	}
	if got := accountDomain(t, db, "acct-good"); got != "rerank" {
		t.Fatalf("修复重跑后 acct-good domain = %q, want rerank", got)
	}
}

// TestRetireCapabilityDeclarationsHistoricalShapeEndToEndOnPostgres 覆盖 rev30
// 主路径：历史形状库（五域账户凭据仍带 supported_endpoint_modes 键 + 连接行，
// 含软删除行）→ 执行（键清洗、连接行删除、chat 域对称不动）→ 核验通过 →
// 幂等重跑零写入。
func TestRetireCapabilityDeclarationsHistoricalShapeEndToEndOnPostgres(t *testing.T) {
	db := openMigrationDB(t)
	seedFixtures(t, db, []accountFixture{
		{id: "acct-embedding", modesJSON: `["embeddings_json"]`, domain: "embedding"},
		{id: "acct-rerank", modesJSON: `["rerank_json"]`, domain: "rerank"},
		{id: "acct-image", modesJSON: `["images_json"]`, domain: "image"},
		{id: "acct-video-del", modesJSON: `["video_create"]`, domain: "video", deleted: true},
		{id: "acct-chat", modesJSON: `["chat_json"]`},
	})
	for _, connection := range []struct{ id, accountID, mode string }{
		{"conn-embedding", "acct-embedding", "embeddings_json"},
		{"conn-video-del", "acct-video-del", "video_create"},
		{"conn-chat", "acct-chat", "chat_json"},
	} {
		if _, err := db.Exec(`INSERT INTO "juhe_business"."account_connections"
			(id, account_id, connection_preset_code, base_url, created_at, updated_at)
			VALUES ($1, $2, 'preset', 'https://upstream.example', '2026-10-01T00:00:00Z', '2026-10-01T00:00:00Z')`,
			connection.id, connection.accountID); err != nil {
			t.Fatalf("seed connection %s: %v", connection.id, err)
		}
		if _, err := db.Exec(`INSERT INTO "juhe_business"."account_endpoint_modes" (connection_id, endpoint_mode) VALUES ($1, $2)`,
			connection.id, connection.mode); err != nil {
			t.Fatalf("seed endpoint mode %s: %v", connection.id, err)
		}
	}
	ctx := context.Background()
	options := DeclarationRetirementOptions{Secret: testSecret}

	// 核验前置：四个五域账户仍带键、两条五域连接行残留。
	before, err := VerifyCapabilityDeclarationRetirement(ctx, db, options)
	if err != nil {
		t.Fatalf("verify before retirement: %v", err)
	}
	if before.Ready() || before.PendingCredentialKeys != 4 || before.PendingConnectionRows != 2 {
		t.Fatalf("前置核验应不收敛且 pending=4/2: %+v", before)
	}

	apply, err := RetireCapabilityDeclarations(ctx, db, options)
	if err != nil {
		t.Fatalf("retire: %v", err)
	}
	if !apply.Ready() {
		t.Fatalf("retire 应收敛: failures=%+v", apply.Failures)
	}
	if apply.ScannedAccounts != 4 || apply.CredentialKeysRemoved != 4 || apply.ConnectionRowsDeleted != 2 {
		t.Fatalf("retire 计数不符: scanned=%d keys=%d rows=%d, want 4/4/2",
			apply.ScannedAccounts, apply.CredentialKeysRemoved, apply.ConnectionRowsDeleted)
	}
	// 五域账户（含软删除行）凭据无键、其余键保留；chat 账户凭据与连接行不动。
	storedModesByAccount := func(id string) (map[string]any, bool) {
		t.Helper()
		var sealed string
		if err := db.QueryRow(`SELECT credentials_encrypted FROM "juhe_business"."accounts" WHERE id = $1`, id).Scan(&sealed); err != nil {
			t.Fatalf("read credentials of %s: %v", id, err)
		}
		credentials := map[string]any{}
		if err := accountcrypto.DecryptJSON(testSecret, sealed, &credentials); err != nil {
			t.Fatalf("decrypt credentials of %s: %v", id, err)
		}
		_, hasKey := credentials["supported_endpoint_modes"]
		return credentials, hasKey
	}
	for _, id := range []string{"acct-embedding", "acct-rerank", "acct-image", "acct-video-del"} {
		credentials, hasKey := storedModesByAccount(id)
		if hasKey {
			t.Fatalf("五域账户 %s 凭据应无 supported_endpoint_modes 键", id)
		}
		if credentials["api_key"] != "sk-"+id {
			t.Fatalf("清洗不得触碰其余凭据键：%s api_key = %v", id, credentials["api_key"])
		}
	}
	if _, hasKey := storedModesByAccount("acct-chat"); !hasKey {
		t.Fatal("chat 域账户声明面保留：凭据键不得被清洗")
	}
	var chatModeRows int
	if err := db.QueryRow(`SELECT count(*) FROM "juhe_business"."account_endpoint_modes" em
		JOIN "juhe_business"."account_connections" ac ON ac.id = em.connection_id
		JOIN "juhe_business"."accounts" a ON a.id = ac.account_id
		WHERE a.capability_domain IN ('image','audio','video','embedding','rerank')`).Scan(&chatModeRows); err != nil {
		t.Fatalf("count retired connection modes: %v", err)
	}
	if chatModeRows != 0 {
		t.Fatalf("五域账户连接行应清零，got %d", chatModeRows)
	}
	var chatConnMode string
	if err := db.QueryRow(`SELECT em.endpoint_mode FROM "juhe_business"."account_endpoint_modes" em
		JOIN "juhe_business"."account_connections" ac ON ac.id = em.connection_id
		WHERE ac.account_id = 'acct-chat'`).Scan(&chatConnMode); err != nil {
		t.Fatalf("read chat connection mode: %v", err)
	}
	if chatConnMode != "chat_json" {
		t.Fatalf("chat 连接行应保留原 mode，got %q", chatConnMode)
	}

	// 核验后置：pending 全零。
	after, err := VerifyCapabilityDeclarationRetirement(ctx, db, options)
	if err != nil {
		t.Fatalf("verify after retirement: %v", err)
	}
	if !after.Ready() || after.PendingCredentialKeys != 0 || after.PendingConnectionRows != 0 {
		t.Fatalf("后置核验应通过: %+v", after)
	}

	// 幂等重跑：键不存在即跳过、连接行已删即 0 行，同一终态。
	rerun, err := RetireCapabilityDeclarations(ctx, db, options)
	if err != nil {
		t.Fatalf("retire rerun: %v", err)
	}
	if !rerun.Ready() || rerun.CredentialKeysRemoved != 0 || rerun.ConnectionRowsDeleted != 0 || rerun.ScannedAccounts != 4 {
		t.Fatalf("幂等重跑应零写入: ready=%v keys=%d rows=%d scanned=%d",
			rerun.Ready(), rerun.CredentialKeysRemoved, rerun.ConnectionRowsDeleted, rerun.ScannedAccounts)
	}
}

// TestRetireCapabilityDeclarationsDecryptFailureBlocksOnPostgres 覆盖 rev30
// 解密失败 fail-closed 路径：失败清单非空时不写任何行（其余五域账户的键与
// 连接行原样保留）；修复后重跑收敛。
func TestRetireCapabilityDeclarationsDecryptFailureBlocksOnPostgres(t *testing.T) {
	db := openMigrationDB(t)
	seedFixtures(t, db, []accountFixture{
		{id: "acct-embed-good", modesJSON: `["embeddings_json"]`, domain: "embedding"},
		{id: "acct-embed-bad", credentialsRaw: "not-a-v1-envelope", domain: "embedding"},
	})
	if _, err := db.Exec(`INSERT INTO "juhe_business"."account_connections"
		(id, account_id, connection_preset_code, base_url, created_at, updated_at)
		VALUES ('conn-embed-good', 'acct-embed-good', 'preset', 'https://upstream.example', '2026-10-01T00:00:00Z', '2026-10-01T00:00:00Z')`); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO "juhe_business"."account_endpoint_modes" (connection_id, endpoint_mode) VALUES ('conn-embed-good', 'embeddings_json')`); err != nil {
		t.Fatalf("seed endpoint mode: %v", err)
	}

	apply, err := RetireCapabilityDeclarations(context.Background(), db, DeclarationRetirementOptions{Secret: testSecret})
	if err != nil {
		t.Fatalf("retire: %v", err)
	}
	if apply.Ready() {
		t.Fatalf("解密失败必须阻断: %+v", apply)
	}
	if len(apply.Failures) != 1 || apply.Failures[0].AccountID != "acct-embed-bad" ||
		apply.Failures[0].Kind != capdomain.FailureCredentialsDecrypt {
		t.Fatalf("failures = %+v, want 仅 acct-embed-bad(%s)", apply.Failures, capdomain.FailureCredentialsDecrypt)
	}
	// fail-closed：好行的键与连接行原样保留（零写入）。
	var sealed string
	if err := db.QueryRow(`SELECT credentials_encrypted FROM "juhe_business"."accounts" WHERE id = 'acct-embed-good'`).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	credentials := map[string]any{}
	if err := accountcrypto.DecryptJSON(testSecret, sealed, &credentials); err != nil {
		t.Fatal(err)
	}
	if _, hasKey := credentials["supported_endpoint_modes"]; !hasKey {
		t.Fatal("失败清单非空时好行凭据键不得被清洗")
	}
	var modeRows int
	if err := db.QueryRow(`SELECT count(*) FROM "juhe_business"."account_endpoint_modes" WHERE connection_id = 'conn-embed-good'`).Scan(&modeRows); err != nil {
		t.Fatal(err)
	}
	if modeRows != 1 {
		t.Fatalf("失败清单非空时连接行不得删除，got %d", modeRows)
	}

	// 修复坏信封 → 重跑收敛：首次阻断零写入，重跑时两行的键都在（好行 +
	// 修复行），一并清洗并删除好行连接行。
	if _, err := db.Exec(`UPDATE "juhe_business"."accounts" SET credentials_encrypted = $1 WHERE id = 'acct-embed-bad'`,
		fixtureCredentials(t, accountFixture{id: "acct-embed-bad", modesJSON: `["embeddings_json"]`})); err != nil {
		t.Fatalf("repair credentials: %v", err)
	}
	repaired, err := RetireCapabilityDeclarations(context.Background(), db, DeclarationRetirementOptions{Secret: testSecret})
	if err != nil {
		t.Fatalf("retire after repair: %v", err)
	}
	if !repaired.Ready() || repaired.CredentialKeysRemoved != 2 || repaired.ConnectionRowsDeleted != 1 {
		t.Fatalf("修复后重跑应收敛: ready=%v keys=%d rows=%d", repaired.Ready(), repaired.CredentialKeysRemoved, repaired.ConnectionRowsDeleted)
	}
}
