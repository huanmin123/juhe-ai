package accounts

// 批量编辑收缩支持模型时检查模型引用解除时机的回归（自定义模型与模型映射设计
// §5.4 事务序契约的批量面，BUG-0375 同根因）：accountstransfer.BatchUpdate 的
// apply 循环在 ReplaceAccountSupportedModels（内部 syncAccountSupportedItems
// DELETE 被移除支持项）之前，必须先在同一事务内解除
// accounts.health_check_supported_model_id（置 NULL；守护触发器
// accounts_health_check_supported_model_guard 是 DEFERRABLE INITIALLY DEFERRED，
// 提交时按终态检查，事务内中间态合法），再同步支持项，最后由
// ReplaceAccountHealthCheckModel 按最终集合回填新引用。修复前引用的解除只落在
// 支持项同步之后（batch.go apply 的 ReplaceAccountHealthCheckModel 臂），而复合
// 外键 accounts_health_check_supported_model_fk 不可延迟（REFERENCES 无
// DEFERRABLE），sync 的 DELETE 瞬间引用仍在 → SQLSTATE 23503 → 整批回滚 500。
//
// 夹具沿用 bug0335 入口映射写序回归与 patch_healthcheck_shrink_fk 的 pgtestkit
// 隔离库 + maintenance 生产 fresh DDL（bootstrap.EnsurePostgres，外键与守卫
// 触发器真实生效）。三场景走真实批量入口 Store.BatchUpdate（批量目标 ≥2，
// 两账户同 vendor/域/连接 preset/协议签名以满足 prepare 段单协议一致性）：
//   - A 连接测试账户收缩删引用项：修复前 23503 整批回滚，修复后成功且检查模型
//     按最终 exact 支持项重派生为幸存项（生产 500 复现）。
//   - B 模型测试账户收缩删引用项：prepare 段契约拒绝（检查模型必须属于最终
//     支持模型），整批回滚、终态账户行与支持项不变。
//   - C 只显式改检查模型、不动支持项集合：无支持项 DELETE 风险，成功按名字
//     解析回填（守护场景：引用解除臂不得影响只改检查模型的路径）。
//   - D 收缩删未引用项、保留检查模型引用项：检查模型不变名（healthCheckModelSync
//     为空），引用解除臂不得触发——若误置 NULL 则无回填臂兜底，提交时延迟守卫
//     触发器按悬空引用 23514 拒绝整批（引用解除条件后半句的唯一守卫）。

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

const (
	// batchHcShrinkM1 / batchHcShrinkM2 是被收缩的支持模型名：m1 被移除（且
	// 是检查模型引用项），m2 幸存并被重派生 / 显式提交为检查模型。
	// batchHcShrinkM3 是场景 D 的新增项（m1 保留、m2 被删的对照收缩）。
	batchHcShrinkM1 = "gpt-hcshrink-batch-m1"
	batchHcShrinkM2 = "gpt-hcshrink-batch-m2"
	batchHcShrinkM3 = "gpt-hcshrink-batch-m3"
)

// batchHcShrinkFreshStore 建 pgtestkit 隔离库上的生产 fresh DDL 连接（外键与
// 延迟守卫触发器恒生效，否则回归退化为纯语句序列断言），并落属主行。
func batchHcShrinkFreshStore(t *testing.T) (*Store, *sql.DB, string) {
	t.Helper()
	db := newFreshPGDatabase(t)
	owner := "owner-hcshrink-batch"
	bug0335SeedOwner(t, db, owner)
	store, err := NewStore(db, testSecret, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return store, db, owner
}

// batchHcShrinkSeedVendor 落共享 vendor 行（fresh DDL vendors.code 全局唯一，
// 批量 ≥2 目标共享同一 providerCode=gpt 签名，只能插一条）。
func batchHcShrinkSeedVendor(t *testing.T, db *sql.DB, owner string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO vendors (id, code, name, created_at, updated_at)
		VALUES ($1, 'gpt', 'GPT', $2, $3)`, "ven-"+owner, "2026-12-03T00:00:00.000Z", "2026-12-03T00:00:00.000Z"); err != nil {
		t.Fatalf("seed vendor: %v", err)
	}
}

// batchHcShrinkSeedAccount 在同一事务内 seed 资源账户全形（延迟守卫触发器按
// 提交终态检查，账户行 + 支持项 + 引用回填同事务提交合法）：vendor gpt +
// driver gpt、chat 域、protocol_face=chat_completions、凭据可解密且声明
// supported_endpoint_modes（chat 域声明非对话形态 → 连接测试口径；声明对话
// 形态 chat_json → 模型测试口径，判定口径见 accountscore.UsesConnectionHealthCheck）、
// 支持项 {m1, m2}（均 exact）、唯一连接（健康检查连接 preset gpt_openai_v1）、
// 检查模型引用 m1。
func batchHcShrinkSeedAccount(t *testing.T, db *sql.DB, accountID, owner, endpointMode string) {
	t.Helper()
	now := "2026-12-03T00:00:00.000Z"
	sealed, err := EncryptJSON(testSecret, Credentials{
		"api_key":                  "sk-" + accountID,
		"supported_endpoint_modes": []string{endpointMode},
	})
	if err != nil {
		t.Fatalf("seed 凭据加密: %v", err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// health_check_endpoint_mode 是行形状记录值（§5.4：chat 域探针按它构造
	// 检查请求；CHECK 固定 27 值），批量行加载按非 NULL string 扫描，seed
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
		VALUES ($1, 'supmdl-hcsb-m1', $2, 'exact', $3, $4),
		       ($1, 'supmdl-hcsb-m2', $5, 'exact', $3, $4)`,
		accountID, batchHcShrinkM1, now, now, batchHcShrinkM2); err != nil {
		t.Fatalf("seed support items: %v", err)
	}
	if _, err := tx.Exec(`INSERT INTO account_connections (id, account_id, connection_preset_code,
		protocol_surface_code, base_url, enabled, created_at, updated_at)
		VALUES ($1, $2, 'gpt_openai_v1', 'openai_v1', 'https://api.openai.com/v1', 1, $3, $4)`,
		"conn-"+accountID, accountID, now, now); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	if _, err := tx.Exec(`UPDATE accounts SET health_check_supported_model_id = 'supmdl-hcsb-m1',
		health_check_connection_id = $2 WHERE id = $1`, accountID, "conn-"+accountID); err != nil {
		t.Fatalf("seed check model backfill: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("seed account tx（延迟守卫触发器终态）: %v", err)
	}
}

// batchHcShrinkTargets 读两账户终态 config_revision 构造批量目标（CAS 守卫值
// 以库内实际值为准，不假设 fresh DDL 默认值）。
func batchHcShrinkTargets(t *testing.T, db *sql.DB, first, second string) []BatchUpdateTarget {
	t.Helper()
	revision := func(id string) int64 {
		var revision int64
		if err := db.QueryRow(`SELECT config_revision FROM accounts WHERE id = $1`, id).Scan(&revision); err != nil {
			t.Fatal(err)
		}
		return revision
	}
	return []BatchUpdateTarget{
		{AccountID: first, ConfigRevision: revision(first)},
		{AccountID: second, ConfigRevision: revision(second)},
	}
}

// batchHcShrinkSupportedNames 读账户终态支持项名字集合（按名字排序）。
func batchHcShrinkSupportedNames(t *testing.T, db *sql.DB, accountID string) []string {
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

// batchHcShrinkCheckModelName 读账户终态检查模型引用项的名字（支持项 JOIN
// 反解；引用悬空 / NULL 时为空串）。
func batchHcShrinkCheckModelName(t *testing.T, db *sql.DB, accountID string) string {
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

// batchHcShrinkConfigRevision 读账户终态 config_revision（CAS 守卫列）。
func batchHcShrinkConfigRevision(t *testing.T, db *sql.DB, accountID string) int64 {
	t.Helper()
	var revision int64
	if err := db.QueryRow(`SELECT config_revision FROM accounts WHERE id = $1`, accountID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	return revision
}

// TestBatchHealthCheckShrinkConnectionTestAccountRederives 是生产 500 的复现
// 场景 A（连接测试账户重派生）：两账户支持项 {m1, m2}，检查模型引用 m1，凭据
// 声明 embeddings_json（chat 域非对话形态 → 连接测试口径，不读检查模型），批量
// 收缩只留 {m2} 且未提交 healthCheckModel。修复前 apply 段 sync 的 DELETE 被
// 不可延迟复合外键 23503 拦截、整批回滚；修复后引用解除先于 DELETE，成功且
// 检查模型按最终 exact 支持项重派生为 m2（prepare 段重派生语义不变）。
func TestBatchHealthCheckShrinkConnectionTestAccountRederives(t *testing.T) {
	store, db, owner := batchHcShrinkFreshStore(t)
	ctx := context.Background()
	batchHcShrinkSeedVendor(t, db, owner)
	batchHcShrinkSeedAccount(t, db, "acc-hcsb-a1", owner, "embeddings_json")
	batchHcShrinkSeedAccount(t, db, "acc-hcsb-a2", owner, "embeddings_json")
	targets := batchHcShrinkTargets(t, db, "acc-hcsb-a1", "acc-hcsb-a2")

	result, err := store.BatchUpdate(ctx, BatchUpdateInput{
		Targets: targets,
		Updates: map[string]BatchUpdateField{
			"supportedModels": {Enabled: true, Value: []any{
				map[string]any{"model": batchHcShrinkM2, "matchMode": "exact"},
			}},
		},
	}, AccessScope{ViewerID: owner, IsAdmin: true})
	if err != nil {
		t.Fatalf("连接测试账户批量收缩删引用项应重派生检查模型而非 23503：%v", err)
	}
	if result == nil || len(result.Items) != 2 {
		t.Fatalf("批量应返回两个账户结果：%v", result)
	}
	for _, item := range result.Items {
		// changedFields 披露不变：supportedModels 变化连带 healthCheckModel 重派生。
		if len(item.ChangedFields) != 2 || item.ChangedFields[0] != "healthCheckModel" || item.ChangedFields[1] != "supportedModels" {
			t.Fatalf("账户 %s 的 changedFields 应为 [healthCheckModel supportedModels]：%v", item.ID, item.ChangedFields)
		}
		// CAS 推进披露不变：条目 configRevision = expected + 1（与终态列一致）。
		if item.ConfigRevision != 2 {
			t.Fatalf("账户 %s 的条目 configRevision 应推进到 2：%d", item.ID, item.ConfigRevision)
		}
	}
	// 顶层聚合披露不变：两账户的 changedFields 并集（字典序去重）。
	if len(result.ChangedFields) != 2 || result.ChangedFields[0] != "healthCheckModel" || result.ChangedFields[1] != "supportedModels" {
		t.Fatalf("批量顶层 changedFields 应为 [healthCheckModel supportedModels]：%v", result.ChangedFields)
	}
	for _, id := range []string{"acc-hcsb-a1", "acc-hcsb-a2"} {
		// 支持项集合收缩为 {m2}。
		if names := batchHcShrinkSupportedNames(t, db, id); len(names) != 1 || names[0] != batchHcShrinkM2 {
			t.Fatalf("%s 支持项集合应为 [%s]：%v", id, batchHcShrinkM2, names)
		}
		// 检查模型引用重派生到幸存项 m2（守卫触发器按提交终态要求资源账户非 NULL）。
		if got := batchHcShrinkCheckModelName(t, db, id); got != batchHcShrinkM2 {
			t.Fatalf("%s 检查模型应重派生为 %s：%q", id, batchHcShrinkM2, got)
		}
		if got := batchHcShrinkConfigRevision(t, db, id); got != 2 {
			t.Fatalf("%s 成功批量应推进 config_revision 到 2：%d", id, got)
		}
	}
}

// TestBatchHealthCheckShrinkModelTestAccountContractReject 是场景 B（模型测试
// 账户拒绝语义）：两账户凭据声明 chat_json（chat 域对话形态 → 模型测试口径），
// 批量收缩删引用项且未提交新 healthCheckModel。prepare 段在应用前按
// 「检查模型必须属于最终支持模型」契约拒绝整批，事务回滚、终态账户行与支持项
// 不变；拒绝必须落在 prepare 语义层（400 ValidationError），而不是 apply 段
// 23503 约束错误（500）。
func TestBatchHealthCheckShrinkModelTestAccountContractReject(t *testing.T) {
	store, db, owner := batchHcShrinkFreshStore(t)
	ctx := context.Background()
	batchHcShrinkSeedVendor(t, db, owner)
	batchHcShrinkSeedAccount(t, db, "acc-hcsb-b1", owner, "chat_json")
	batchHcShrinkSeedAccount(t, db, "acc-hcsb-b2", owner, "chat_json")
	targets := batchHcShrinkTargets(t, db, "acc-hcsb-b1", "acc-hcsb-b2")

	_, err := store.BatchUpdate(ctx, BatchUpdateInput{
		Targets: targets,
		Updates: map[string]BatchUpdateField{
			"supportedModels": {Enabled: true, Value: []any{
				map[string]any{"model": batchHcShrinkM2, "matchMode": "exact"},
			}},
		},
	}, AccessScope{ViewerID: owner, IsAdmin: true})
	var validation *ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("模型测试账户批量收缩删引用项应为 ValidationError 业务拒绝（检查模型必须属于最终支持模型），得到 %T: %v", err, err)
	}
	if !strings.Contains(validation.Message, "检查模型必须属于最终支持模型") {
		t.Fatalf("拒绝文案应含「检查模型必须属于最终支持模型」：%q", validation.Message)
	}
	// 事务回滚：两账户支持项 {m1, m2}、引用仍指向 m1、config_revision 不变。
	for _, id := range []string{"acc-hcsb-b1", "acc-hcsb-b2"} {
		if names := batchHcShrinkSupportedNames(t, db, id); len(names) != 2 || names[0] != batchHcShrinkM1 || names[1] != batchHcShrinkM2 {
			t.Fatalf("%s 被拒批量后支持项应保持 [m1 m2]：%v", id, names)
		}
		if got := batchHcShrinkCheckModelName(t, db, id); got != batchHcShrinkM1 {
			t.Fatalf("%s 被拒批量后检查模型引用应保持 %s：%q", id, batchHcShrinkM1, got)
		}
		if got := batchHcShrinkConfigRevision(t, db, id); got != 1 {
			t.Fatalf("%s 被拒批量不应推进 config_revision：%d", id, got)
		}
	}
}

// TestBatchHealthCheckExplicitCheckModelOnlyNoShrink 是场景 C（只显式改检查
// 模型、不动支持项集合）：批量只提交 healthCheckModel=m2（在当前集合 {m1, m2}
// 内），不提交 supportedModels。无支持项 DELETE，引用解除臂不应触发也不应破坏
// 该路径；成功按名字解析回填，支持项集合不变。
func TestBatchHealthCheckExplicitCheckModelOnlyNoShrink(t *testing.T) {
	store, db, owner := batchHcShrinkFreshStore(t)
	ctx := context.Background()
	batchHcShrinkSeedVendor(t, db, owner)
	batchHcShrinkSeedAccount(t, db, "acc-hcsb-c1", owner, "chat_json")
	batchHcShrinkSeedAccount(t, db, "acc-hcsb-c2", owner, "chat_json")
	targets := batchHcShrinkTargets(t, db, "acc-hcsb-c1", "acc-hcsb-c2")

	result, err := store.BatchUpdate(ctx, BatchUpdateInput{
		Targets: targets,
		Updates: map[string]BatchUpdateField{
			"healthCheckModel": {Enabled: true, Value: batchHcShrinkM2},
		},
	}, AccessScope{ViewerID: owner, IsAdmin: true})
	if err != nil {
		t.Fatalf("批量只显式改检查模型应成功回填：%v", err)
	}
	if result == nil || len(result.Items) != 2 {
		t.Fatalf("批量应返回两个账户结果：%v", result)
	}
	for _, id := range []string{"acc-hcsb-c1", "acc-hcsb-c2"} {
		// 支持项集合保持 {m1, m2}。
		if names := batchHcShrinkSupportedNames(t, db, id); len(names) != 2 || names[0] != batchHcShrinkM1 || names[1] != batchHcShrinkM2 {
			t.Fatalf("%s 支持项集合应保持 [m1 m2]：%v", id, names)
		}
		// 检查模型引用显式提交回填到 m2。
		if got := batchHcShrinkCheckModelName(t, db, id); got != batchHcShrinkM2 {
			t.Fatalf("%s 检查模型引用应显式提交回填为 %s：%q", id, batchHcShrinkM2, got)
		}
		if got := batchHcShrinkConfigRevision(t, db, id); got != 2 {
			t.Fatalf("%s 成功批量应推进 config_revision 到 2：%d", id, got)
		}
	}
}

// TestBatchHealthCheckShrinkKeepsReferencedItem 是场景 D（收缩删未引用项、
// 保留检查模型引用项的对照守卫）：连接测试口径账户支持项 {m1, m2}，检查模型
// 引用 m1，批量收缩为 {m1, m3}（m1 保留、m2 被删）。检查模型 m1 仍在最终集合
// 内 → prepare 段不重派生也不拒绝（healthCheckModelSync 为空），apply 段引用
// 解除臂必须不触发（guard 后半句为假）：m1 未被 DELETE，无 23503 风险；若
// guard 只判 supportedModelItems 非空而误置 NULL，ReplaceAccountHealthCheckModel
// 不会执行、引用悬空，提交时延迟守卫触发器按 23514 拒绝整批。断言成功终态：
// 支持项 {m1, m3}、引用名字不变、changedFields 只含 supportedModels。
func TestBatchHealthCheckShrinkKeepsReferencedItem(t *testing.T) {
	store, db, owner := batchHcShrinkFreshStore(t)
	ctx := context.Background()
	batchHcShrinkSeedVendor(t, db, owner)
	batchHcShrinkSeedAccount(t, db, "acc-hcsb-d1", owner, "embeddings_json")
	batchHcShrinkSeedAccount(t, db, "acc-hcsb-d2", owner, "embeddings_json")
	targets := batchHcShrinkTargets(t, db, "acc-hcsb-d1", "acc-hcsb-d2")

	result, err := store.BatchUpdate(ctx, BatchUpdateInput{
		Targets: targets,
		Updates: map[string]BatchUpdateField{
			"supportedModels": {Enabled: true, Value: []any{
				map[string]any{"model": batchHcShrinkM1, "matchMode": "exact"},
				map[string]any{"model": batchHcShrinkM3, "matchMode": "exact"},
			}},
		},
	}, AccessScope{ViewerID: owner, IsAdmin: true})
	if err != nil {
		t.Fatalf("收缩删未引用项应成功且不动检查模型引用：%v", err)
	}
	if result == nil || len(result.Items) != 2 {
		t.Fatalf("批量应返回两个账户结果：%v", result)
	}
	for _, item := range result.Items {
		// 检查模型未变名：changedFields 只含 supportedModels。
		if len(item.ChangedFields) != 1 || item.ChangedFields[0] != "supportedModels" {
			t.Fatalf("账户 %s 的 changedFields 应只含 [supportedModels]：%v", item.ID, item.ChangedFields)
		}
		if item.ConfigRevision != 2 {
			t.Fatalf("账户 %s 的条目 configRevision 应推进到 2：%d", item.ID, item.ConfigRevision)
		}
	}
	if len(result.ChangedFields) != 1 || result.ChangedFields[0] != "supportedModels" {
		t.Fatalf("批量顶层 changedFields 应只含 [supportedModels]：%v", result.ChangedFields)
	}
	for _, id := range []string{"acc-hcsb-d1", "acc-hcsb-d2"} {
		// 支持项集合收缩为 {m1, m3}（m2 被删、m3 新增）。
		names := batchHcShrinkSupportedNames(t, db, id)
		if len(names) != 2 || names[0] != batchHcShrinkM1 || names[1] != batchHcShrinkM3 {
			t.Fatalf("%s 支持项集合应为 [m1 m3]：%v", id, names)
		}
		// 检查模型引用名字不变（未被解除也未被回填）。
		if got := batchHcShrinkCheckModelName(t, db, id); got != batchHcShrinkM1 {
			t.Fatalf("%s 检查模型引用应保持 %s：%q", id, batchHcShrinkM1, got)
		}
		if got := batchHcShrinkConfigRevision(t, db, id); got != 2 {
			t.Fatalf("%s 成功批量应推进 config_revision 到 2：%d", id, got)
		}
	}
}
