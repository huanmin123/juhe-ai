package accounts

// PATCH 收缩支持模型时检查模型引用解除时机的回归（自定义模型与模型映射设计
// §5.4 事务序契约）：Store.Patch 收缩路径在 syncAccountSupportedItems 删除被
// 移除支持项之前，必须先在同一事务内解除 accounts.health_check_supported_model_id
//（置 NULL；守护触发器 accounts_health_check_supported_model_guard 是
// DEFERRABLE INITIALLY DEFERRED，提交时按终态检查，事务内中间态合法），再同步
// 支持项，最后由收缩路三（连接测试账户重派生 / 模型测试账户拒绝）或
// HealthCheckModel 臂（同单显式提交）在事务末尾的 CAS UPDATE 回填新引用。
// 修复前引用的解除只落在事务末尾的 UPDATE accounts SET ...，而复合外键
// accounts_health_check_supported_model_fk 不可延迟（REFERENCES 无
// DEFERRABLE），sync 的 DELETE 瞬间引用仍在 → SQLSTATE 23503 → 生产 PATCH 500。
//
// 夹具沿用 bug0335 入口映射写序回归的 pgtestkit 隔离库 + maintenance 生产
// fresh DDL（bootstrap.EnsurePostgres，外键与守卫触发器真实生效）。三场景：
//   - A 连接测试账户收缩删引用项：修复前 23503，修复后成功且检查模型按最终
//     exact 支持项重派生为幸存项（生产 500 复现）。
//   - B 模型测试账户收缩删引用项：修复前同为 23503 约束错误，修复后为契约
//     409 业务拒绝（检查模型不允许悬空），事务回滚、终态账户行与支持项不变。
//   - C 同单显式提交新检查模型：修复前 23503，修复后成功且引用解析回填到
//     新项（引用解除时机不限未提交新检查模型的场景）。

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

const (
	// patchHcShrinkM1 / patchHcShrinkM2 是被收缩的支持模型名：m1 被移除（且
	// 是检查模型引用项），m2 幸存并被重派生 / 显式提交为检查模型。
	patchHcShrinkM1 = "gpt-hcshrink-m1"
	patchHcShrinkM2 = "gpt-hcshrink-m2"
)

// patchHcShrinkFreshStore 建 pgtestkit 隔离库上的生产 fresh DDL 连接（外键与
// 延迟守卫触发器恒生效，否则回归退化为纯语句序列断言），并落属主行。
func patchHcShrinkFreshStore(t *testing.T) (*Store, *sql.DB, string) {
	t.Helper()
	db := newFreshPGDatabase(t)
	owner := "owner-hcshrink"
	bug0335SeedOwner(t, db, owner)
	store, err := NewStore(db, testSecret, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return store, db, owner
}

// patchHcShrinkSeedAccount 在同一事务内 seed 资源账户全形（延迟守卫触发器按
// 提交终态检查，账户行 + 支持项 + 引用回填同事务提交合法）：vendor gpt +
// driver gpt、chat 域、protocol_face=chat_completions、凭据可解密且声明
// supported_endpoint_modes（chat 域声明非对话形态 → 连接测试口径；声明对话
// 形态 chat_json → 模型测试口径，判定口径见 accountscore.UsesConnectionHealthCheck）、
// 支持项 {m1, m2}（均 exact）、唯一连接（健康检查连接 preset gpt_openai_v1）、
// 检查模型引用 m1。
func patchHcShrinkSeedAccount(t *testing.T, db *sql.DB, accountID, owner, endpointMode string) {
	t.Helper()
	now := "2026-12-03T00:00:00.000Z"
	sealed, err := EncryptJSON(testSecret, Credentials{
		"api_key":                  "sk-" + accountID,
		"supported_endpoint_modes": []string{endpointMode},
	})
	if err != nil {
		t.Fatalf("seed 凭据加密: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO vendors (id, code, name, created_at, updated_at)
		VALUES ($1, 'gpt', 'GPT', $2, $3)`, "ven-"+owner, now, now); err != nil {
		t.Fatalf("seed vendor: %v", err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// health_check_endpoint_mode 是行形状记录值（§5.4：chat 域探针按它构造
	// 检查请求；CHECK 固定 27 值），Patch 行加载按非 NULL string 扫描，seed
	// 必须给合法形态值。
	if _, err := tx.Exec(`INSERT INTO accounts (id, system_account_id, vendor_code, connection_driver_code,
		name, account_type, status, credentials_encrypted, capability_domain, protocol_face,
		health_check_endpoint_mode, created_at, updated_at)
		VALUES ($1, $2, 'gpt', 'gpt', $3, 'api_key', 'active', $4, 'chat', 'chat_completions',
			'chat_json', $5, $6)`,
		accountID, owner, accountID, sealed, now, now); err != nil {
		t.Fatalf("seed account: %v", err)
	}
	if _, err := tx.Exec(`INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, created_at, updated_at)
		VALUES ($1, 'supmdl-hcs-m1', $2, 'exact', $3, $4),
		       ($1, 'supmdl-hcs-m2', $5, 'exact', $3, $4)`,
		accountID, patchHcShrinkM1, now, now, patchHcShrinkM2); err != nil {
		t.Fatalf("seed support items: %v", err)
	}
	if _, err := tx.Exec(`INSERT INTO account_connections (id, account_id, connection_preset_code,
		protocol_surface_code, base_url, enabled, created_at, updated_at)
		VALUES ($1, $2, 'gpt_openai_v1', 'openai_v1', 'https://api.openai.com/v1', 1, $3, $4)`,
		"conn-"+accountID, accountID, now, now); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	if _, err := tx.Exec(`UPDATE accounts SET health_check_supported_model_id = 'supmdl-hcs-m1',
		health_check_connection_id = $2 WHERE id = $1`, accountID, "conn-"+accountID); err != nil {
		t.Fatalf("seed check model backfill: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("seed account tx（延迟守卫触发器终态）: %v", err)
	}
}

// patchHcShrinkSupportedNames 读账户终态支持项名字集合（按名字排序）。
func patchHcShrinkSupportedNames(t *testing.T, db *sql.DB, accountID string) []string {
	t.Helper()
	rows, err := db.Query(`SELECT upstream_model FROM account_supported_models
		WHERE account_id = $1 ORDER BY upstream_model`, accountID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	names := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return names
}

// patchHcShrinkCheckModelName 读账户终态检查模型引用项的名字（支持项 JOIN
// 反解；引用悬空 / NULL 时为空串）。
func patchHcShrinkCheckModelName(t *testing.T, db *sql.DB, accountID string) string {
	t.Helper()
	var name string
	if err := db.QueryRow(`SELECT COALESCE(i.upstream_model, '')
		FROM accounts a
		LEFT JOIN account_supported_models i
			ON i.account_id = a.id AND i.id = a.health_check_supported_model_id
		WHERE a.id = $1`, accountID).Scan(&name); err != nil {
		t.Fatal(err)
	}
	return name
}

// patchHcShrinkConfigRevision 读账户终态 config_revision（CAS 守卫列）。
func patchHcShrinkConfigRevision(t *testing.T, db *sql.DB, accountID string) int64 {
	t.Helper()
	var revision int64
	if err := db.QueryRow(`SELECT config_revision FROM accounts WHERE id = $1`, accountID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	return revision
}

// TestPatchHealthCheckShrinkConnectionTestAccountRederives 是生产 500 的复现
// 场景 A（连接测试账户重派生）：支持项 {m1, m2}，检查模型引用 m1，账户凭据
// 声明 embeddings_json（chat 域非对话形态 → 连接测试口径，不读检查模型），PATCH
// 收缩只留 {m2} 且未提交 healthCheckModel。修复前 sync 的 DELETE 被 23503
// 拦截；修复后成功且检查模型按最终 exact 支持项重派生为 m2。
func TestPatchHealthCheckShrinkConnectionTestAccountRederives(t *testing.T) {
	store, db, owner := patchHcShrinkFreshStore(t)
	ctx := context.Background()
	patchHcShrinkSeedAccount(t, db, "acc-hcshrink-a", owner, "embeddings_json")

	result, err := store.Patch(ctx, "acc-hcshrink-a", PatchInput{
		ExpectedConfigRevision: 1,
		SupportedModelItems:    testExactSupportItems(patchHcShrinkM2),
		SupportedModelsPresent: true,
	}, AccessScope{ViewerID: owner, IsAdmin: true})
	if err != nil {
		t.Fatalf("连接测试账户收缩删引用项应重派生检查模型而非 23503：%v", err)
	}
	if result == nil || result.ID != "acc-hcshrink-a" {
		t.Fatalf("PATCH 应返回目标账户结果：%v", result)
	}
	// 支持项集合收缩为 {m2}。
	if names := patchHcShrinkSupportedNames(t, db, "acc-hcshrink-a"); len(names) != 1 || names[0] != patchHcShrinkM2 {
		t.Fatalf("支持项集合应为 [%s]：%v", patchHcShrinkM2, names)
	}
	// 检查模型引用重派生到幸存项 m2（守卫触发器按提交终态要求资源账户非 NULL）。
	if got := patchHcShrinkCheckModelName(t, db, "acc-hcshrink-a"); got != patchHcShrinkM2 {
		t.Fatalf("检查模型应重派生为 %s：%q", patchHcShrinkM2, got)
	}
	if got := patchHcShrinkConfigRevision(t, db, "acc-hcshrink-a"); got != 2 {
		t.Fatalf("成功 PATCH 应推进 config_revision 到 2：%d", got)
	}
}

// TestPatchHealthCheckShrinkModelTestAccountContractReject 是场景 B（模型测试
// 账户拒绝语义）：账户凭据声明 chat_json（chat 域对话形态 → 模型测试口径），
// 收缩删引用项且未提交新 healthCheckModel、非公开 API 重派生通道。契约行为是
// 409 业务拒绝（检查模型不允许悬空），事务回滚、终态账户行与支持项不变；
// 修复前同路径在 sync DELETE 处以 23503 约束错误失败（500 而非契约拒绝）。
func TestPatchHealthCheckShrinkModelTestAccountContractReject(t *testing.T) {
	store, db, owner := patchHcShrinkFreshStore(t)
	ctx := context.Background()
	patchHcShrinkSeedAccount(t, db, "acc-hcshrink-b", owner, "chat_json")

	_, err := store.Patch(ctx, "acc-hcshrink-b", PatchInput{
		ExpectedConfigRevision: 1,
		SupportedModelItems:    testExactSupportItems(patchHcShrinkM2),
		SupportedModelsPresent: true,
	}, AccessScope{ViewerID: owner, IsAdmin: true})
	var validation *ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("模型测试账户收缩删引用项应为 ValidationError 业务拒绝（检查模型不允许悬空），得到 %T: %v", err, err)
	}
	if !strings.Contains(validation.Message, "检查模型不允许悬空") {
		t.Fatalf("拒绝文案应含「检查模型不允许悬空」：%q", validation.Message)
	}
	// 事务回滚：支持项 {m1, m2}、引用仍指向 m1、config_revision 不变。
	if names := patchHcShrinkSupportedNames(t, db, "acc-hcshrink-b"); len(names) != 2 || names[0] != patchHcShrinkM1 || names[1] != patchHcShrinkM2 {
		t.Fatalf("被拒 PATCH 后支持项应保持 [m1 m2]：%v", names)
	}
	if got := patchHcShrinkCheckModelName(t, db, "acc-hcshrink-b"); got != patchHcShrinkM1 {
		t.Fatalf("被拒 PATCH 后检查模型引用应保持 %s：%q", patchHcShrinkM1, got)
	}
	if got := patchHcShrinkConfigRevision(t, db, "acc-hcshrink-b"); got != 1 {
		t.Fatalf("被拒 PATCH 不应推进 config_revision：%d", got)
	}
}

// TestPatchHealthCheckShrinkExplicitNewCheckModelSamePatch 是场景 C（同单显式
// 提交新检查模型）：收缩 {m1, m2} → {m2} 的同一请求显式提交
// healthCheckModel=m2。引用解除时机不限「未提交新检查模型」——显式提交的
// 新引用同样要到事务末尾 CAS UPDATE 才落库，sync 的 DELETE 之前仍须先解除旧
// 引用。修复前 23503；修复后成功且引用解析回填到 m2。
func TestPatchHealthCheckShrinkExplicitNewCheckModelSamePatch(t *testing.T) {
	store, db, owner := patchHcShrinkFreshStore(t)
	ctx := context.Background()
	patchHcShrinkSeedAccount(t, db, "acc-hcshrink-c", owner, "chat_json")

	newCheckModel := patchHcShrinkM2
	_, err := store.Patch(ctx, "acc-hcshrink-c", PatchInput{
		ExpectedConfigRevision: 1,
		SupportedModelItems:    testExactSupportItems(patchHcShrinkM2),
		SupportedModelsPresent: true,
		HealthCheckModel:       &newCheckModel,
	}, AccessScope{ViewerID: owner, IsAdmin: true})
	if err != nil {
		t.Fatalf("同单显式提交新检查模型的收缩应成功而非 23503：%v", err)
	}
	if names := patchHcShrinkSupportedNames(t, db, "acc-hcshrink-c"); len(names) != 1 || names[0] != patchHcShrinkM2 {
		t.Fatalf("支持项集合应为 [%s]：%v", patchHcShrinkM2, names)
	}
	if got := patchHcShrinkCheckModelName(t, db, "acc-hcshrink-c"); got != patchHcShrinkM2 {
		t.Fatalf("检查模型引用应显式提交回填为 %s：%q", patchHcShrinkM2, got)
	}
	if got := patchHcShrinkConfigRevision(t, db, "acc-hcshrink-c"); got != 2 {
		t.Fatalf("成功 PATCH 应推进 config_revision 到 2：%d", got)
	}
}
