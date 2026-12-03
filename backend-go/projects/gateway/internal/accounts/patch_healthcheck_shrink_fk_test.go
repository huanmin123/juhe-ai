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
// fresh DDL（bootstrap.EnsurePostgres，外键与守卫触发器真实生效）。场景：
//   - A 连接测试账户收缩删引用项：修复前 23503，修复后成功且检查模型按最终
//     exact 支持项重派生为幸存项（生产 500 复现）。
//   - B 模型测试账户收缩删引用项：修复前同为 23503 约束错误，修复后为契约
//     409 业务拒绝（检查模型不允许悬空），事务回滚、终态账户行与支持项不变。
//   - C 同单显式提交新检查模型：修复前 23503，修复后成功且引用解析回填到
//     新项（引用解除时机不限未提交新检查模型的场景）。
//   - D 公开 API 更新面（HealthCheckRederiveOnShrink，§11.5）模型测试账户收缩
//     删引用项：按 registry 默认 exact ∩ 最终集合重派生（名单命中优先于首个
//     exact），交集为空回退首个 exact 项（T292 复审 S1 补强一）。
//   - E 收缩 + 协议整替换同单：协议臂经 finalizeAccountHealthCheckTrio 按测试
//     协议连接回填健康三字段，检查模型保持收缩臂派生的幸存项（T292 复审 S1
//     补强二）。
//   - F 对照用例：收缩未删检查模型引用项，引用与名字不变、无 healthCheckModel
//     变更披露（T292 复审 S1 补强四）。
//   - 场景 A / C 另补 result.Changes 披露断言（supportedModels + healthCheckModel，
//     T292 复审 S1 补强三）。

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const (
	// patchHcShrinkM1 / patchHcShrinkM2 是被收缩的支持模型名：m1 被移除（且
	// 是检查模型引用项），m2 幸存并被重派生 / 显式提交为检查模型。
	patchHcShrinkM1 = "gpt-hcshrink-m1"
	patchHcShrinkM2 = "gpt-hcshrink-m2"
	// patchHcShrinkM3 是 T292 补强用例追加的第三支持项：收缩后幸存，用于区分
	// 「registry 默认名单命中」与「首个 exact 回退」两条派生路径。
	patchHcShrinkM3 = "gpt-hcshrink-m3"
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

// patchHcShrinkSeedExtraAccount 与 patchHcShrinkSeedAccount 同形 seed 同一隔离库
// 内的第二个及之后账户（vendor 行已由首个账户落库，这里跳过 vendors 插入）。
func patchHcShrinkSeedExtraAccount(t *testing.T, db *sql.DB, accountID, owner, endpointMode string) {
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
	if _, err := tx.Exec(`INSERT INTO accounts (id, system_account_id, vendor_code, connection_driver_code,
		name, account_type, status, credentials_encrypted, capability_domain, protocol_face,
		health_check_endpoint_mode, created_at, updated_at)
		VALUES ($1, $2, 'gpt', 'gpt', $3, 'api_key', 'active', $4, 'chat', 'chat_completions',
			'chat_json', $5, $6)`,
		accountID, owner, accountID, sealed, now, now); err != nil {
		t.Fatalf("seed extra account: %v", err)
	}
	if _, err := tx.Exec(`INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, created_at, updated_at)
		VALUES ($1, 'supmdl-hcs-m1', $2, 'exact', $3, $4),
		       ($1, 'supmdl-hcs-m2', $5, 'exact', $3, $4)`,
		accountID, patchHcShrinkM1, now, now, patchHcShrinkM2); err != nil {
		t.Fatalf("seed extra support items: %v", err)
	}
	if _, err := tx.Exec(`INSERT INTO account_connections (id, account_id, connection_preset_code,
		protocol_surface_code, base_url, enabled, created_at, updated_at)
		VALUES ($1, $2, 'gpt_openai_v1', 'openai_v1', 'https://api.openai.com/v1', 1, $3, $4)`,
		"conn-"+accountID, accountID, now, now); err != nil {
		t.Fatalf("seed extra connection: %v", err)
	}
	if _, err := tx.Exec(`UPDATE accounts SET health_check_supported_model_id = 'supmdl-hcs-m1',
		health_check_connection_id = $2 WHERE id = $1`, accountID, "conn-"+accountID); err != nil {
		t.Fatalf("seed extra check model backfill: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("seed extra account tx（延迟守卫触发器终态）: %v", err)
	}
}

// patchHcShrinkSeedSupportItem 追加一个 exact 支持项（T292 补强用例的多项收缩
// 形状需要第三个模型）。
func patchHcShrinkSeedSupportItem(t *testing.T, db *sql.DB, accountID, itemID, modelName string) {
	t.Helper()
	now := "2026-12-03T00:00:00.000Z"
	if _, err := db.Exec(`INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, created_at, updated_at)
		VALUES ($1, $2, $3, 'exact', $4, $5)`, accountID, itemID, modelName, now, now); err != nil {
		t.Fatalf("seed extra support item: %v", err)
	}
}

// patchHcShrinkHealthTrio 读账户终态健康三字段与测试协议（连接 id / 检查形态 /
// protocol_face）。
func patchHcShrinkHealthTrio(t *testing.T, db *sql.DB, accountID string) (connectionID, endpointMode, protocolFace string) {
	t.Helper()
	if err := db.QueryRow(`SELECT health_check_connection_id, health_check_endpoint_mode, protocol_face
		FROM accounts WHERE id = $1`, accountID).Scan(&connectionID, &endpointMode, &protocolFace); err != nil {
		t.Fatal(err)
	}
	return connectionID, endpointMode, protocolFace
}

// patchHcShrinkConnectionModes 读连接已启用 mode 集合（ASCII 升序）。
func patchHcShrinkConnectionModes(t *testing.T, db *sql.DB, connectionID string) []string {
	t.Helper()
	rows, err := db.Query(`SELECT endpoint_mode FROM account_endpoint_modes
		WHERE connection_id = $1 ORDER BY endpoint_mode`, connectionID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	modes := []string{}
	for rows.Next() {
		var mode string
		if err := rows.Scan(&mode); err != nil {
			t.Fatal(err)
		}
		modes = append(modes, mode)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return modes
}

// patchHcShrinkChangeByField 取 result.Changes 中指定字段的变更记录（缺失即
// Fatal，守卫 addChange 披露序列不被静默吞掉）。
func patchHcShrinkChangeByField(t *testing.T, changes []PatchChange, field string) PatchChange {
	t.Helper()
	for _, change := range changes {
		if change.Field == field {
			return change
		}
	}
	t.Fatalf("Changes 应含 %s 变更记录：%v", field, changes)
	return PatchChange{}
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
	// T292 复审 S1 补强三：变更披露应含 supportedModels（收缩前集合 → 收缩后
	// 集合，Before 按库内名字序）与 healthCheckModel（m1 → 重派生 m2）。
	supportedChange := patchHcShrinkChangeByField(t, result.Changes, "supportedModels")
	if !reflect.DeepEqual(supportedChange.Before, []string{patchHcShrinkM1, patchHcShrinkM2}) ||
		!reflect.DeepEqual(supportedChange.After, []string{patchHcShrinkM2}) {
		t.Fatalf("supportedModels 变更披露应为 [m1 m2] → [m2]：%v → %v", supportedChange.Before, supportedChange.After)
	}
	modelChange := patchHcShrinkChangeByField(t, result.Changes, "healthCheckModel")
	if modelChange.Before != patchHcShrinkM1 || modelChange.After != patchHcShrinkM2 {
		t.Fatalf("healthCheckModel 变更披露应为 m1 → m2：%v → %v", modelChange.Before, modelChange.After)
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
	result, err := store.Patch(ctx, "acc-hcshrink-c", PatchInput{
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
	// T292 复审 S1 补强三：显式提交臂同样披露 supportedModels 与 healthCheckModel
	// 变更（Before 按库内名字序）。
	supportedChange := patchHcShrinkChangeByField(t, result.Changes, "supportedModels")
	if !reflect.DeepEqual(supportedChange.Before, []string{patchHcShrinkM1, patchHcShrinkM2}) ||
		!reflect.DeepEqual(supportedChange.After, []string{patchHcShrinkM2}) {
		t.Fatalf("supportedModels 变更披露应为 [m1 m2] → [m2]：%v → %v", supportedChange.Before, supportedChange.After)
	}
	modelChange := patchHcShrinkChangeByField(t, result.Changes, "healthCheckModel")
	if modelChange.Before != patchHcShrinkM1 || modelChange.After != patchHcShrinkM2 {
		t.Fatalf("healthCheckModel 变更披露应为 m1 → m2：%v → %v", modelChange.Before, modelChange.After)
	}
}

// TestPatchHealthCheckShrinkAipublicRederiveRegistryDefault 是场景 D（公开 API
// 更新面 HealthCheckRederiveOnShrink 臂，T292 复审 S1 补强一）：模型测试账户
// （凭据声明 chat_json）收缩删引用项时，管理面语义是 409 拒绝（场景 B），公开
// API 更新面则重派生——优先取 HealthCheckRegistryDefaultModels（调用方按 vendor
// × domain 传入的 registry 默认 exact 名单）与最终集合 exact 项的交集按名单顺序
// 首个命中（pickRegistryDefaultExactModel），交集为空退首个 exact 项。两个账户
// 分别覆盖「名单命中 m3（区别于首个 exact 项 m2，证明名单生效）」与「交集为空
// 回退首个 exact」。
func TestPatchHealthCheckShrinkAipublicRederiveRegistryDefault(t *testing.T) {
	store, db, owner := patchHcShrinkFreshStore(t)
	ctx := context.Background()
	patchHcShrinkSeedAccount(t, db, "acc-hcshrink-aip1", owner, "chat_json")
	patchHcShrinkSeedExtraAccount(t, db, "acc-hcshrink-aip2", owner, "chat_json")
	patchHcShrinkSeedSupportItem(t, db, "acc-hcshrink-aip1", "supmdl-hcs-aip1-m3", patchHcShrinkM3)
	patchHcShrinkSeedSupportItem(t, db, "acc-hcshrink-aip2", "supmdl-hcs-aip2-m3", patchHcShrinkM3)

	// 名单 [m3, 集合外名字, m2]：首个命中 m3，证明重派生吃 registry 名单顺序
	// 而非首个 exact 项（next 序首项是 m2）。
	registryDefaults := []string{patchHcShrinkM3, "gpt-registry-default-absent", patchHcShrinkM2}
	result, err := store.Patch(ctx, "acc-hcshrink-aip1", PatchInput{
		ExpectedConfigRevision:           1,
		SupportedModelItems:              testExactSupportItems(patchHcShrinkM2, patchHcShrinkM3),
		SupportedModelsPresent:           true,
		HealthCheckRederiveOnShrink:      true,
		HealthCheckRegistryDefaultModels: registryDefaults,
	}, AccessScope{ViewerID: owner, IsAdmin: true})
	if err != nil {
		t.Fatalf("aipublic 更新面收缩删引用项应按 registry 默认重派生而非拒绝：%v", err)
	}
	if names := patchHcShrinkSupportedNames(t, db, "acc-hcshrink-aip1"); len(names) != 2 || names[0] != patchHcShrinkM2 || names[1] != patchHcShrinkM3 {
		t.Fatalf("支持项集合应为 [m2 m3]：%v", names)
	}
	if got := patchHcShrinkCheckModelName(t, db, "acc-hcshrink-aip1"); got != patchHcShrinkM3 {
		t.Fatalf("检查模型应按 registry 默认名单重派生为 %s：%q", patchHcShrinkM3, got)
	}
	if got := patchHcShrinkConfigRevision(t, db, "acc-hcshrink-aip1"); got != 2 {
		t.Fatalf("成功 PATCH 应推进 config_revision 到 2：%d", got)
	}
	// 变更披露：supportedModels（[m1 m2 m3] → [m2 m3]，Before 按库内名字序）与
	// healthCheckModel（m1 → m3）。
	supportedChange := patchHcShrinkChangeByField(t, result.Changes, "supportedModels")
	if !reflect.DeepEqual(supportedChange.Before, []string{patchHcShrinkM1, patchHcShrinkM2, patchHcShrinkM3}) ||
		!reflect.DeepEqual(supportedChange.After, []string{patchHcShrinkM2, patchHcShrinkM3}) {
		t.Fatalf("supportedModels 变更披露应为 [m1 m2 m3] → [m2 m3]：%v → %v", supportedChange.Before, supportedChange.After)
	}
	modelChange := patchHcShrinkChangeByField(t, result.Changes, "healthCheckModel")
	if modelChange.Before != patchHcShrinkM1 || modelChange.After != patchHcShrinkM3 {
		t.Fatalf("healthCheckModel 变更披露应为 m1 → m3：%v → %v", modelChange.Before, modelChange.After)
	}

	// 交集为空回退首个 exact 项：名单不含最终集合任何 exact 名 → next 序首项 m2。
	if _, err := store.Patch(ctx, "acc-hcshrink-aip2", PatchInput{
		ExpectedConfigRevision:           1,
		SupportedModelItems:              testExactSupportItems(patchHcShrinkM2, patchHcShrinkM3),
		SupportedModelsPresent:           true,
		HealthCheckRederiveOnShrink:      true,
		HealthCheckRegistryDefaultModels: []string{"gpt-registry-default-absent-only"},
	}, AccessScope{ViewerID: owner, IsAdmin: true}); err != nil {
		t.Fatalf("registry 名单与最终集合无交集时应回退首个 exact 项：%v", err)
	}
	if got := patchHcShrinkCheckModelName(t, db, "acc-hcshrink-aip2"); got != patchHcShrinkM2 {
		t.Fatalf("交集为空时检查模型应回退首个 exact 项 %s：%q", patchHcShrinkM2, got)
	}
}

// TestPatchHealthCheckShrinkWithProtocolReplacementSamePatch 是场景 E（收缩 +
// 协议整替换同单，T292 复审 S1 补强二）：PATCH 同单提交 supportedModels（收缩
// 删检查模型引用项）与 protocols/testProtocol（协议整替换路径）。支持项臂先
// 解除引用并按最终 exact 项重派生检查模型（连接测试账户），协议臂经
// finalizeAccountHealthCheckTrio 按测试协议连接回填健康三字段（preset / 形态 /
// 模型），检查模型仍指向收缩臂派生的幸存项。
func TestPatchHealthCheckShrinkWithProtocolReplacementSamePatch(t *testing.T) {
	store, db, owner := patchHcShrinkFreshStore(t)
	ctx := context.Background()
	patchHcShrinkSeedAccount(t, db, "acc-hcshrink-proto", owner, "embeddings_json")

	testProtocol := "responses"
	result, err := store.Patch(ctx, "acc-hcshrink-proto", PatchInput{
		ExpectedConfigRevision: 1,
		SupportedModelItems:    testExactSupportItems(patchHcShrinkM2),
		SupportedModelsPresent: true,
		ProtocolsPresent:       true,
		Protocols:              []string{"chat_completions", "responses"},
		TestProtocol:           &testProtocol,
	}, AccessScope{ViewerID: owner, IsAdmin: true})
	if err != nil {
		t.Fatalf("收缩 + 协议整替换同单应成功：%v", err)
	}
	if names := patchHcShrinkSupportedNames(t, db, "acc-hcshrink-proto"); len(names) != 1 || names[0] != patchHcShrinkM2 {
		t.Fatalf("支持项集合应为 [%s]：%v", patchHcShrinkM2, names)
	}
	// 检查模型回填：收缩臂重派生的幸存项 m2 经 finalizeAccountHealthCheckTrio
	// 落到测试协议连接上，健康三字段完整且指向同一连接（preset 未变，连接行
	// db id 保留）。
	if got := patchHcShrinkCheckModelName(t, db, "acc-hcshrink-proto"); got != patchHcShrinkM2 {
		t.Fatalf("检查模型应回填为收缩臂派生的 %s：%q", patchHcShrinkM2, got)
	}
	connectionID, endpointMode, protocolFace := patchHcShrinkHealthTrio(t, db, "acc-hcshrink-proto")
	if connectionID != "conn-acc-hcshrink-proto" || endpointMode != "responses_sse" || protocolFace != "responses" {
		t.Fatalf("健康三字段应回填为（同连接 id, responses_sse, responses）：%q %q %q", connectionID, endpointMode, protocolFace)
	}
	// 测试协议连接的 mode 集合应覆盖两个协议面的能力集（chat + responses 各
	// json/sse）。
	modes := patchHcShrinkConnectionModes(t, db, connectionID)
	if !reflect.DeepEqual(modes, []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}) {
		t.Fatalf("协议整替换后连接 modes 应为 [chat_json chat_sse responses_json responses_sse]：%v", modes)
	}
	if got := patchHcShrinkConfigRevision(t, db, "acc-hcshrink-proto"); got != 2 {
		t.Fatalf("成功 PATCH 应推进 config_revision 到 2：%d", got)
	}
	// 变更披露：supportedModels、healthCheckModel（收缩臂）与 testProtocol（协议臂）。
	supportedChange := patchHcShrinkChangeByField(t, result.Changes, "supportedModels")
	if !reflect.DeepEqual(supportedChange.Before, []string{patchHcShrinkM1, patchHcShrinkM2}) ||
		!reflect.DeepEqual(supportedChange.After, []string{patchHcShrinkM2}) {
		t.Fatalf("supportedModels 变更披露应为 [m1 m2] → [m2]：%v → %v", supportedChange.Before, supportedChange.After)
	}
	modelChange := patchHcShrinkChangeByField(t, result.Changes, "healthCheckModel")
	if modelChange.Before != patchHcShrinkM1 || modelChange.After != patchHcShrinkM2 {
		t.Fatalf("healthCheckModel 变更披露应为 m1 → m2：%v → %v", modelChange.Before, modelChange.After)
	}
	testChange := patchHcShrinkChangeByField(t, result.Changes, "testProtocol")
	if testChange.Before != "chat_completions" || testChange.After != "responses" {
		t.Fatalf("testProtocol 变更披露应为 chat_completions → responses：%v → %v", testChange.Before, testChange.After)
	}
}

// TestPatchHealthCheckShrinkKeepsUnreferencedCheckModelRef 是场景 F（对照用例，
// T292 复审 S1 补强四）：收缩支持模型但保留检查模型引用项——引用未删时不触发
// 收缩路三（重派生 / 拒绝），检查模型引用保持原项（名字不变），且不产生
// healthCheckModel 变更披露。
func TestPatchHealthCheckShrinkKeepsUnreferencedCheckModelRef(t *testing.T) {
	store, db, owner := patchHcShrinkFreshStore(t)
	ctx := context.Background()
	patchHcShrinkSeedAccount(t, db, "acc-hcshrink-keep", owner, "embeddings_json")

	result, err := store.Patch(ctx, "acc-hcshrink-keep", PatchInput{
		ExpectedConfigRevision: 1,
		SupportedModelItems:    testExactSupportItems(patchHcShrinkM1),
		SupportedModelsPresent: true,
	}, AccessScope{ViewerID: owner, IsAdmin: true})
	if err != nil {
		t.Fatalf("收缩未删检查模型引用项应成功：%v", err)
	}
	if names := patchHcShrinkSupportedNames(t, db, "acc-hcshrink-keep"); len(names) != 1 || names[0] != patchHcShrinkM1 {
		t.Fatalf("支持项集合应为 [%s]：%v", patchHcShrinkM1, names)
	}
	if got := patchHcShrinkCheckModelName(t, db, "acc-hcshrink-keep"); got != patchHcShrinkM1 {
		t.Fatalf("检查模型引用应保持 %s 不变：%q", patchHcShrinkM1, got)
	}
	if got := patchHcShrinkConfigRevision(t, db, "acc-hcshrink-keep"); got != 2 {
		t.Fatalf("成功 PATCH 应推进 config_revision 到 2：%d", got)
	}
	// 披露只含 supportedModels，不含 healthCheckModel（引用未动无变更）。
	patchHcShrinkChangeByField(t, result.Changes, "supportedModels")
	for _, change := range result.Changes {
		if change.Field == "healthCheckModel" {
			t.Fatalf("引用未动不应产生 healthCheckModel 变更披露：%v", result.Changes)
		}
	}
}
