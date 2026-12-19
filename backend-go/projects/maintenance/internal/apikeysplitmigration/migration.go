// Package apikeysplitmigration 实现「账户多 key 退役」存量拆分迁移内核
// （AI账户多key退役与批量多账户创建设计 §7.2，schema revision 46 批）：
//
//   - Plan（只读盘点，dry-run 与 Apply 前置共用）：扫描 juhe_business.accounts
//     全部行（含软删除行），解密 credentials_encrypted（JUHE_AI_SECRET 信封
//     密钥），按「trim 去重后 api_keys ≥2」识别多 key 账户；编号名冲突预检、
//     授权实例命中统计、key 作用域熔断 incident 统计、子资源继承项计数；
//   - 拆分规则（§7.2）：原账户就地转第 1 把 key（凭证重写删
//     api_keys/api_key_strategy/api_key_weights 三键、名称改 原名-1、
//     credential_fingerprint/credential_mask 按首把重算、config_revision+1、
//     updated_at 刷新）；新建 N-1 个账户（原名-k，k=2..N）继承业务列与子资源
//     （account_supported_models、account_connections + account_endpoint_modes、
//     group_accounts 绑定行、account_entry_mappings 模型改名映射——连接目标
//     重指新账户连接副本，行 ID 按 gateway entryMappingRowID 确定性派生），
//     健康检查连接外键重指新副本；已删除账户仅剥三键不拆不改名；
//   - 名称冲突：编号名与同 system_account_id 未删除账户现有名（lower 比较）
//     及批内编号名互查，冲突账户拆分中止、零落库并在报告列出冲突名；
//   - Apply：单业务库事务（SET LOCAL lock_timeout='2s'）内重新盘点后逐账户
//     写入，任一写入失败整批回滚；中止账户零写入，重跑幂等收敛；
//   - 幂等：凭证无池键（无 api_keys 键）即 no-op；重复执行零写入。
//
// 边界（与设计稿 §7.2 对齐）：
//   - 授权实例账户（authorization_instance_source_account_id 非空）凭据应为
//     开通占位形态，若异常持有池键则按户中止报告，不猜测拆分形态；
//   - 授权来源统计：authorization_instance_source_account_id 引用多 key 账户
//     的实例行跟随原账户（第 1 把 key），拆出的新账户不进入授权实例；
//   - key 作用域熔断 incident（durable 诊断数据，非账务事实）dry-run 统计、
//     --apply 删除（§7.2.6）；
//   - key 级运行态两表随 revision 46 破坏相 DROP，数据不保留；表仍在位时
//     dry-run 附带每账户行数参考标注，表已删除时省略；
//   - 一次性离线迁移，不进入运行时代码（功能开发指导 §5.1 迁移纪律）。
package apikeysplitmigration

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcrypto"
	"github.com/huanminabc/juhe-ai/backend-go-platform/idgen"
)

// 凭证信封键名（AI账户多key退役与批量多账户创建设计 §4）：三键退役，其余键
// 原样保留。
const (
	credentialAPIKeyKey         = "api_key"
	credentialAPIKeysKey        = "api_keys"
	credentialAPIKeyStrategyKey = "api_key_strategy"
	credentialAPIKeyWeightsKey  = "api_key_weights"
)

// 账户动作分类（JSON 报告 reason 值）。
const (
	AbortNameConflict  = "name_conflict"
	AbortDecryptFailed = "credential_decrypt_failed"
	AbortAuthzInstance = "authorization_instance_form"
)

// RollbackNote 是报告固定的回滚口径（设计稿 §7/§13：迁移写入与 rev46 破坏相
// 均不可原地回退，回退 = 恢复停写备份并回退旧镜像）。
const RollbackNote = "回滚 = 恢复停写窗备份并回退旧镜像；拆分写入（原账户重写 + 新建账户）与 rev46 破坏相 DROP 均不可原地回退。"

// AuthzFollowNote 是授权来源处置的固定披露（设计稿 §7.2-4）。
const AuthzFollowNote = "被授权实例引用（authorization_instance_source_account_id）的多 key 账户：授权实例跟随原账户（即第 1 把 key），拆出的新账户不进入授权实例。"

// Options 是 Plan/Apply 的注入参数。
type Options struct {
	// Secret 是凭据信封密钥（JUHE_AI_SECRET）；dry-run 与 Apply 都消费
	// （拆分明细必须解密后按把数分类）。
	Secret string
	// Now 是写入时间戳基准（created_at/updated_at 用迁移时刻）；零值取
	// time.Now()。
	Now time.Time
}

// SplitPlan 是单个多 key 账户的拆分计划/报告条目。
type SplitPlan struct {
	AccountID string `json:"accountId"`
	OwnerID   string `json:"systemAccountId,omitempty"`
	Name      string `json:"name"`
	KeyCount  int    `json:"keyCount"`
	// NewNames 是编号名全集（原名-1 .. 原名-N，含原账户改名目标 -1）。
	NewNames []string `json:"newNames"`
	// Copies 是子资源继承项计数（endpointModes 为连接行携带的 mode 行总数）。
	Copies CopyCounts `json:"copies"`
	// AuthzInstanceIDs 是引用本账户的授权实例账户 id（实例跟随原账户）。
	AuthzInstanceIDs []string `json:"authorizationInstanceIds,omitempty"`
	// KeyRuntimeRows / KeyRuntimeInactive 是 key 级运行态行数参考标注
	// （设计稿 §7.2-5 供参考；运行态表随 revision 46 DROP，表已删除时
	// KeyRuntimeAvailable=false 且两计数省略）。
	KeyRuntimeRows      int  `json:"keyRuntimeRows,omitempty"`
	KeyRuntimeInactive  int  `json:"keyRuntimeInactive,omitempty"`
	KeyRuntimeAvailable bool `json:"keyRuntimeAvailable"`
	Applied             bool `json:"applied"`
}

// StripPlan 是仅剥三键账户（已删除多 key / 未删除单把池键）的报告条目。
type StripPlan struct {
	AccountID string `json:"accountId"`
	OwnerID   string `json:"systemAccountId,omitempty"`
	Name      string `json:"name"`
	Deleted   bool   `json:"deleted"`
	KeyCount  int    `json:"keyCount"`
	Applied   bool   `json:"applied"`
}

// AbortPlan 是拆分中止账户的报告条目（dry-run 与 apply 都零落库）。
type AbortPlan struct {
	AccountID string   `json:"accountId"`
	OwnerID   string   `json:"systemAccountId,omitempty"`
	Name      string   `json:"name"`
	Reason    string   `json:"reason"`
	Detail    string   `json:"detail,omitempty"`
	Conflicts []string `json:"conflictNames,omitempty"`
}

// CopyCounts 是子资源继承项计数。
type CopyCounts struct {
	SupportedModels int `json:"supportedModels"`
	Connections     int `json:"connections"`
	EndpointModes   int `json:"endpointModes"`
	GroupBindings   int `json:"groupBindings"`
	// EntryMappings 是 account_entry_mappings 源账户行数：每个新建账户复制
	// 等量副本（行 ID 按 gateway entryMappingRowID 重派、连接目标重指新账户
	// 连接副本、支持项同 ID 无需重指），与原账户仅 key 不同、模型改名与可用性
	// 判定保持等价。
	EntryMappings int `json:"entryMappings"`
}

// Manifest 是 dry-run 与 apply 共用的报告（--manifest-out 落盘 + stdout 摘要）。
type Manifest struct {
	Mode            string      `json:"mode"` // dry-run | apply
	Database        string      `json:"database"`
	DryRun          bool        `json:"dryRun"`
	AccountsTotal   int         `json:"accountsTotal"`
	AliveMultiKey   int         `json:"aliveMultiKeyAccounts"`
	DeletedMultiKey int         `json:"deletedMultiKeyAccounts"`
	AliveSinglePool int         `json:"aliveSinglePoolAccounts"`
	Splits          []SplitPlan `json:"splits"`
	Strips          []StripPlan `json:"strips"`
	Aborts          []AbortPlan `json:"aborts"`
	// AuthzInstanceHits 是 authorization_instance_source_account_id 引用多 key
	// 账户的实例行总数（§7.2-4 统计义务；明细见各 split 的 authorizationInstanceIds）。
	AuthzInstanceHits int `json:"authorizationInstanceHits"`
	// KeyCircuitIncidents 是 scope_kind='key' 的熔断 incident 行数；apply 时
	// 全部删除（DeletedCircuitIncidents 记实际删除行数）。
	KeyCircuitIncidents     int      `json:"keyCircuitIncidents"`
	DeletedCircuitIncidents int      `json:"deletedCircuitIncidents"`
	Applied                 bool     `json:"applied"`
	Rollback                string   `json:"rollbackNote"`
	Notes                   []string `json:"notes"`
}

// Pending 返回待写入账户数（split + strip；abort 属设计内零写入）。
func (m *Manifest) Pending() int {
	return len(m.Splits) + len(m.Strips)
}

// Plan 只读盘点并返回拆分计划（全程零 DB 写入）。
func Plan(ctx context.Context, db *sql.DB, options Options) (Manifest, error) {
	manifest, _, err := planWith(ctx, db, options)
	return manifest, err
}

// Apply 在单个业务库事务内执行迁移：锁超时 → 重新盘点 → 逐账户写入（原账户
// 重写、新账户与子资源落库、剥键、删除 key 作用域 incident）→ 提交。任一
// 写入失败整批回滚；中止账户零写入。返回的报告与错误并列（CLI 据此输出）。
func Apply(ctx context.Context, db *sql.DB, options Options) (Manifest, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Manifest{}, fmt.Errorf("开启迁移事务: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// 停写失效时快速失败：锁等待超过 2s 即中止，避免维护窗口长时间阻塞。
	if _, err := tx.ExecContext(ctx, `SET LOCAL lock_timeout = '2s'`); err != nil {
		return Manifest{}, fmt.Errorf("设置事务锁超时: %w", err)
	}
	manifest, plans, err := planWith(ctx, tx, options)
	if err != nil {
		return Manifest{}, err
	}
	manifest.Mode = "apply"
	manifest.DryRun = false
	nowText := isoMillis(options.now())

	// 第 1 步：多 key 拆分（原账户重写 + 新建 N-1 + 子资源复制）。
	for index := range plans.splits {
		plan := plans.splits[index]
		if err := applySplitAccount(ctx, tx, plan, plans.payloads[plan.AccountID],
			plans.secret, nowText, options.now(), plans.hasLegacyProxy); err != nil {
			return manifest, fmt.Errorf("拆分账户 %s（%s）失败: %w", plan.Name, plan.AccountID, err)
		}
		manifest.Splits[index].Applied = true
	}
	// 第 2 步：剥三键（已删除多 key 账户与单把池键账户）。
	for index := range plans.strips {
		plan := plans.strips[index]
		if err := applyStripAccount(ctx, tx, plan, plans.payloads[plan.AccountID],
			plans.secret, nowText); err != nil {
			return manifest, fmt.Errorf("剥键账户 %s（%s）失败: %w", plan.Name, plan.AccountID, err)
		}
		manifest.Strips[index].Applied = true
	}
	// 第 3 步：删除 key 作用域熔断 incident（§7.2.6）。
	if manifest.KeyCircuitIncidents > 0 {
		result, err := tx.ExecContext(ctx,
			`DELETE FROM juhe_business.account_circuit_incidents WHERE scope_kind = 'key'`)
		if err != nil {
			return manifest, fmt.Errorf("删除 key 作用域熔断 incident 失败: %w", err)
		}
		deleted, err := result.RowsAffected()
		if err != nil {
			return manifest, fmt.Errorf("读取 incident 删除行数失败: %w", err)
		}
		manifest.DeletedCircuitIncidents = int(deleted)
	}
	if err := tx.Commit(); err != nil {
		return manifest, fmt.Errorf("提交迁移事务: %w", err)
	}
	manifest.Applied = true
	for index := range manifest.Splits {
		manifest.Splits[index].Applied = true
	}
	for index := range manifest.Strips {
		manifest.Strips[index].Applied = true
	}
	return manifest, nil
}

// planData 是 Apply 的内存写入计划（planWith 第二返回值）。
type planData struct {
	secret         string
	payloads       map[string]map[string]any
	splits         []SplitPlan
	strips         []StripPlan
	hasLegacyProxy bool
}

// planWith 只读盘点；返回报告与 Apply 所需的内存计划（payloads 保留解密后
// 凭证 map，splits/strips 为写入序）。querier 抽象同时服务 *sql.DB 与 *sql.Tx。
func planWith(ctx context.Context, q querier, options Options) (Manifest, planData, error) {
	secret := strings.TrimSpace(options.Secret)
	if secret == "" {
		return Manifest{}, planData{}, errors.New("缺少凭据信封密钥（--secret 或环境变量 JUHE_AI_SECRET）：拆分盘点必须解密 credentials_encrypted")
	}
	manifest := Manifest{
		Mode:     "dry-run",
		DryRun:   true,
		Splits:   []SplitPlan{},
		Strips:   []StripPlan{},
		Aborts:   []AbortPlan{},
		Notes:    []string{},
		Rollback: RollbackNote,
	}
	if err := q.QueryRowContext(ctx, `SELECT current_database()`).Scan(&manifest.Database); err != nil {
		return Manifest{}, planData{}, fmt.Errorf("读取目标数据库名: %w", err)
	}

	// 全量扫描（含软删除行）：已删除账户凭证含池键时仅剥键（§7.2-3）。
	rows, err := q.QueryContext(ctx, `
		SELECT id, system_account_id, name, credentials_encrypted,
		       deleted_at IS NOT NULL, authorization_instance_source_account_id
		FROM juhe_business.accounts ORDER BY id`)
	if err != nil {
		return Manifest{}, planData{}, fmt.Errorf("扫描 accounts 失败: %w", err)
	}
	defer rows.Close()

	type scannedAccount struct {
		id              string
		ownerID         string
		name            string
		envelope        string
		deleted         bool
		isAuthzInstance bool
	}
	scanned := []scannedAccount{}
	for rows.Next() {
		var account scannedAccount
		var instanceSource sql.NullString
		if err := rows.Scan(&account.id, &account.ownerID, &account.name, &account.envelope,
			&account.deleted, &instanceSource); err != nil {
			return Manifest{}, planData{}, fmt.Errorf("读取 accounts 行失败: %w", err)
		}
		account.isAuthzInstance = instanceSource.Valid && strings.TrimSpace(instanceSource.String) != ""
		scanned = append(scanned, account)
	}
	if err := rows.Err(); err != nil {
		return Manifest{}, planData{}, fmt.Errorf("遍历 accounts 失败: %w", err)
	}
	manifest.AccountsTotal = len(scanned)

	// 逐户解密与初步分类；名称冲突预检在第二轮汇总后统一判定。
	payloads := map[string]map[string]any{}
	decryptFailed := map[string]bool{}
	type candidateSplit struct {
		plan SplitPlan
	}
	var candidateSplits []candidateSplit
	var candidateStrips []StripPlan
	for _, account := range scanned {
		var payload map[string]any
		if err := accountcrypto.DecryptJSON(secret, account.envelope, &payload); err != nil {
			// 解密失败：无法核实是否含池键，按户中止（fail-closed，人工处置
			// 后重跑收敛）。
			decryptFailed[account.id] = true
			manifest.Aborts = append(manifest.Aborts, AbortPlan{
				AccountID: account.id, OwnerID: account.ownerID, Name: account.name,
				Reason: AbortDecryptFailed,
				Detail: "凭据解密失败（" + err.Error() + "）：无法核实是否含池键，按户中止",
			})
			continue
		}
		payloads[account.id] = payload
		keys, hasPool := credentialPoolKeys(payload)
		if !hasPool {
			continue // 无池键：no-op（幂等重跑的收敛态）
		}
		switch {
		case account.isAuthzInstance:
			// 授权实例账户凭据应为开通占位形态；异常持有池键时 fail-closed：
			// 实例没有本地连接/支持项，拆分出的子账户无法满足普通账户不变式
			// （accounts_health_check_supported_model_guard 延迟约束）。
			manifest.Aborts = append(manifest.Aborts, AbortPlan{
				AccountID: account.id, OwnerID: account.ownerID, Name: account.name,
				Reason: AbortAuthzInstance,
				Detail: fmt.Sprintf("授权实例账户持有 %d 把池键：实例拆分会产生无法满足普通账户不变式（连接/支持项/检查模型）的子账户，请人工核实", len(keys)),
			})
		case account.deleted:
			manifest.DeletedMultiKey++
			candidateStrips = append(candidateStrips, StripPlan{
				AccountID: account.id, OwnerID: account.ownerID, Name: account.name,
				Deleted: true, KeyCount: len(keys),
			})
		case len(keys) == 1:
			// 池键去重后仅 1 把：无拆分语义，剥三键即收敛到单 key 契约。
			manifest.AliveSinglePool++
			candidateStrips = append(candidateStrips, StripPlan{
				AccountID: account.id, OwnerID: account.ownerID, Name: account.name,
				KeyCount: len(keys),
			})
		default:
			manifest.AliveMultiKey++
			candidateSplits = append(candidateSplits, candidateSplit{plan: SplitPlan{
				AccountID: account.id, OwnerID: account.ownerID, Name: account.name,
				KeyCount: len(keys), NewNames: numberedNames(account.name, len(keys)),
			}})
		}
	}

	// 授权实例命中统计（§7.2-4）：实例跟随原账户（第 1 把 key），新账户不进入
	// 授权实例。
	if len(candidateSplits) > 0 {
		ids := make([]string, 0, len(candidateSplits))
		for i := range candidateSplits {
			ids = append(ids, candidateSplits[i].plan.AccountID)
		}
		hits, err := scanAuthzInstanceHits(ctx, q, ids)
		if err != nil {
			return Manifest{}, planData{}, err
		}
		manifest.AuthzInstanceHits = len(hits)
		for i := range candidateSplits {
			candidateSplits[i].plan.AuthzInstanceIDs = hits[candidateSplits[i].plan.AccountID]
		}
	}

	// 名称冲突预检（§7.2-2）：编号名与同 owner 未删除账户现有名（lower 比较）
	// 及批内编号名互查。冲突账户整户中止、不预留任何编号名；通过检查的账户
	// 才把编号名计入占用集，保证中止户不误伤后续账户。
	existingNames, err := scanAliveNamesByOwner(ctx, q)
	if err != nil {
		return Manifest{}, planData{}, err
	}
	takenByOwner := map[string]map[string]string{}
	for owner, names := range existingNames {
		taken := map[string]string{}
		for _, name := range names {
			taken[name] = name
		}
		takenByOwner[owner] = taken
	}
	for i := range candidateSplits {
		plan := candidateSplits[i].plan
		ownerTaken := takenByOwner[plan.OwnerID]
		conflicts := []string{}
		for _, target := range plan.NewNames {
			lower := strings.ToLower(target)
			if source, hit := ownerTaken[lower]; hit {
				conflicts = append(conflicts, target+"（现有账户 "+source+"）")
			}
		}
		if len(conflicts) > 0 {
			sort.Strings(conflicts)
			manifest.Aborts = append(manifest.Aborts, AbortPlan{
				AccountID: plan.AccountID, OwnerID: plan.OwnerID, Name: plan.Name,
				Reason:    AbortNameConflict,
				Detail:    "编号名与同系统账户未删除账户现有名或批内编号名冲突：该账户拆分中止，不落任何行",
				Conflicts: conflicts,
			})
			continue
		}
		for _, target := range plan.NewNames {
			ownerTaken[strings.ToLower(target)] = plan.Name
		}
		manifest.Splits = append(manifest.Splits, plan)
	}

	// 子资源继承项计数与 key 运行态参考标注（dry-run 明细义务）。
	for i := range manifest.Splits {
		plan := &manifest.Splits[i]
		counts, err := scanCopyCounts(ctx, q, plan.AccountID)
		if err != nil {
			return Manifest{}, planData{}, err
		}
		plan.Copies = counts
		total, inactive, available, err := scanKeyRuntimeAnnotation(ctx, q, plan.AccountID)
		if err != nil {
			return Manifest{}, planData{}, err
		}
		plan.KeyRuntimeRows = total
		plan.KeyRuntimeInactive = inactive
		plan.KeyRuntimeAvailable = available
	}

	data := planData{secret: secret, payloads: payloads, splits: manifest.Splits}
	for _, plan := range candidateStrips {
		if decryptFailed[plan.AccountID] {
			continue // 解密失败户已进 aborts，零写入
		}
		manifest.Strips = append(manifest.Strips, plan)
		data.strips = append(data.strips, plan)
	}

	// key 作用域熔断 incident 统计（§7.2.6）。
	keyIncidents, err := scanKeyCircuitIncidents(ctx, q)
	if err != nil {
		return Manifest{}, planData{}, err
	}
	manifest.KeyCircuitIncidents = keyIncidents

	if len(manifest.Splits) > 0 {
		data.hasLegacyProxy, err = hasLegacyProxyColumn(ctx, q)
		if err != nil {
			return Manifest{}, planData{}, err
		}
		manifest.Notes = append(manifest.Notes, AuthzFollowNote)
	}
	if len(manifest.Aborts) > 0 {
		manifest.Notes = append(manifest.Notes, "存在中止账户（名称冲突/解密失败/授权实例形态）：对应账户零落库，人工处置后重跑收敛")
	}
	return manifest, data, nil
}

// 仅旧库独立拆分命令需要保留直绑代理，rev51 之后不得再引用已删除的列。
func hasLegacyProxyColumn(ctx context.Context, q querier) (bool, error) {
	var present bool
	err := q.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM pg_catalog.pg_attribute
			 WHERE attrelid = 'juhe_business.accounts'::regclass
			   AND attname = 'proxy_profile_id' AND attnum > 0 AND NOT attisdropped
		)`).Scan(&present)
	if err != nil {
		return false, fmt.Errorf("检查旧库账户代理列失败: %w", err)
	}
	return present, nil
}

// applySplitAccount 在事务内执行单账户拆分写入：原账户就地转首把 key、
// 新建 N-1 账户并复制子资源。任一语句失败由调用方整批回滚。
func applySplitAccount(ctx context.Context, tx *sql.Tx, plan SplitPlan,
	payload map[string]any, secret, nowText string, now time.Time, hasLegacyProxy bool) error {
	source, err := scanAccountForSplit(ctx, tx, plan.AccountID)
	if err != nil {
		return err
	}
	keys, hasPool := credentialPoolKeys(payload)
	if !hasPool || len(keys) < 2 {
		return fmt.Errorf("账户 %s 池键不足 2 把（事务内数据与盘点不一致，停写窗口被并发改写？）", plan.AccountID)
	}

	// 原账户就地转第 1 把 key（§7.2-1）：凭证重写删三键、名称 -1、
	// fingerprint/mask 按首把重算、config_revision+1、updated_at 刷新。
	originalEnvelope, err := accountcrypto.EncryptJSON(secret, rewrittenPayload(payload, keys[0]))
	if err != nil {
		return fmt.Errorf("重加密原账户凭据失败: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE juhe_business.accounts
		   SET credentials_encrypted = $1, name = $2,
		       credential_fingerprint = $3, credential_mask = $4,
		       config_revision = config_revision + 1, updated_at = $5
		 WHERE id = $6`,
		originalEnvelope, plan.NewNames[0],
		credentialFingerprint(keys[0]), maskSecret(keys[0]), nowText, plan.AccountID); err != nil {
		return fmt.Errorf("重写原账户行失败: %w", err)
	}

	// 新建 N-1 个账户（原名-k，k=2..N；§7.2-2）：继承业务列，凭证单 key，
	// created_at 用迁移时刻，运行态/统计/冷却列置默认。
	for keyIndex := 1; keyIndex < len(keys); keyIndex++ {
		key := keys[keyIndex]
		name := plan.NewNames[keyIndex]
		newID := newAccountID(now)
		envelope, err := accountcrypto.EncryptJSON(secret, rewrittenPayload(payload, key))
		if err != nil {
			return fmt.Errorf("加密新账户 %s 凭据失败: %w", name, err)
		}
		if err := copyAccountRow(ctx, tx, source, newID, name, key, envelope, nowText, hasLegacyProxy); err != nil {
			return err
		}
		if err := copyAccountSubresources(ctx, tx, source, newID, nowText); err != nil {
			return err
		}
	}
	return nil
}

// 代理列按源行原值复制，包含 NULL。投影和目标共用同一份固定列清单。
func splitAccountInsertSQL(hasLegacyProxy bool) string {
	proxyColumns := "proxy_pool_id"
	if hasLegacyProxy {
		proxyColumns += ", proxy_profile_id"
	}
	// 继承矩阵（任务 2.c，以 shared/contracts/business_schema.go accounts 列
	// 清单为准逐列核对）：业务配置列逐列继承（status/schedulable/探针与恢复
	// 开关/余额配置/并发与 RPM/优先级/时间计划与闸门/备注/到期/
	// capability_domain/protocol_face/连接驱动/代理池引用/检查形态）；
	// id/created_at/updated_at 用迁移时刻；last_used_at/健康统计列/错误统计列/
	// 冷却列/运行态 revision 列（dispatch_revision、circuit_projection_revision、
	// availability_schedule_next_check_at、balance_query_next_refresh_at）置
	// 默认；authorization_instance_* 置 NULL（新账户不进入授权实例）；
	// deleted_at/deleted_by 置 NULL；account_type/oauth_* 为 bootstrap 形状列
	// 不引用（DB 默认值兜底，rev39 后存量库无此列，引用会 42703）。
	return `
		INSERT INTO juhe_business.accounts (
		  id, system_account_id, connection_driver_code, name, status,
		  credentials_encrypted, credential_fingerprint, credential_mask,
		  ` + proxyColumns + `,
		  concurrency_limit, rpm_limit, priority, super_priority_enabled, fallback_enabled,
		  schedulable, availability_schedule_json, availability_schedule_gate,
		  notes, account_expires_at,
		  background_probe_enabled, temporary_unavailable_continuous_probe_enabled,
		  expedited_recovery_enabled, capability_domain, protocol_face,
		  health_check_endpoint_mode,
		  balance_query_enabled, balance_query_config_json,
		  created_at, updated_at
		) SELECT
		  $1, $2, $3, $4, $5,
		  $6, $7, $8,
		  ` + proxyColumns + `,
		  $10, $11, $12, $13, $14,
		  $15, $16, $17,
		  $18, $19,
		  $20, $21,
		  $22, $23, $24,
		  $25,
		  $26, $27,
		  $28, $28
		FROM juhe_business.accounts WHERE id = $9`
}

// 健康检查连接/支持项外键在子资源复制后回填，与 gateway 创建事务同序。
func copyAccountRow(ctx context.Context, tx *sql.Tx, source splitSourceRow,
	newID, name, key, envelope, nowText string, hasLegacyProxy bool) error {
	result, err := tx.ExecContext(ctx, splitAccountInsertSQL(hasLegacyProxy),
		newID, source.systemAccountID, source.connectionDriverCode, name, source.status,
		envelope, credentialFingerprint(key), maskSecret(key),
		source.id,
		source.concurrencyLimit, source.rpmLimit, source.priority,
		source.superPriorityEnabled, source.fallbackEnabled,
		source.schedulable, nullText(source.availabilityScheduleJSON), nullInt(source.availabilityScheduleGate),
		nullText(source.notes), nullText(source.accountExpiresAt),
		source.backgroundProbeEnabled, source.temporaryUnavailableContinuousProbeEnabled,
		source.expeditedRecoveryEnabled, source.capabilityDomain, source.protocolFace,
		nullText(source.healthCheckEndpointMode),
		source.balanceQueryEnabled, source.balanceQueryConfigJSON,
		nowText,
	)
	if err != nil {
		return fmt.Errorf("插入新账户行失败: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("读取拆分账户写入行数失败: %w", err)
	}
	if count != 1 {
		return fmt.Errorf("源账户 %s 拆分写入 %d 行，期望 1 行", source.id, count)
	}
	return nil
}

// copyAccountSubresources 复制子资源（§7.2-2）：account_connections（新账户
// 自己的副本，行 ID 按 gateway 确定性派生规则重算）+ account_endpoint_modes、
// account_supported_models（复合主键同 id 副本）、account_entry_mappings（行
// ID 按 gateway entryMappingRowID 重派、连接目标重指新副本）、group_accounts
// 绑定行；最后回填健康检查连接/支持项外键到新副本（gateway 创建事务同序）。
func copyAccountSubresources(ctx context.Context, tx *sql.Tx, source splitSourceRow,
	newID, nowText string) error {
	connectionRows, err := tx.QueryContext(ctx, `
		SELECT id, connection_preset_code, protocol_surface_code, base_url, enabled
		FROM juhe_business.account_connections WHERE account_id = $1 ORDER BY id`, source.id)
	if err != nil {
		return fmt.Errorf("读取源账户连接行失败: %w", err)
	}
	type connectionCopy struct {
		id      string
		preset  string
		surface sql.NullString
		baseURL string
		enabled int
	}
	connections := []connectionCopy{}
	for connectionRows.Next() {
		var row connectionCopy
		if err := connectionRows.Scan(&row.id, &row.preset, &row.surface, &row.baseURL, &row.enabled); err != nil {
			_ = connectionRows.Close()
			return fmt.Errorf("读取连接行失败: %w", err)
		}
		connections = append(connections, row)
	}
	if err := connectionRows.Err(); err != nil {
		_ = connectionRows.Close()
		return fmt.Errorf("遍历连接行失败: %w", err)
	}
	_ = connectionRows.Close()

	newHealthConnectionID := any(nil)
	// 连接行副本重指映射：entry mapping 的复合外键
	// (account_id, target_connection_id) 把目标锁在本账户连接集合内，复制时
	// 必须重指新账户的连接副本行。
	connectionRemap := map[string]string{}
	for _, connection := range connections {
		newConnectionID := connectionRowID(newID, connection.preset)
		connectionRemap[connection.id] = newConnectionID
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO juhe_business.account_connections
			  (id, account_id, connection_preset_code, protocol_surface_code, base_url, enabled, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $7)`,
			newConnectionID, newID, connection.preset, connection.surface, connection.baseURL,
			connection.enabled, nowText); err != nil {
			return fmt.Errorf("复制连接行 %s 失败: %w", connection.id, err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO juhe_business.account_endpoint_modes (connection_id, endpoint_mode)
			SELECT $1, endpoint_mode FROM juhe_business.account_endpoint_modes
			 WHERE connection_id = $2`,
			newConnectionID, connection.id); err != nil {
			return fmt.Errorf("复制连接 %s 的 endpoint_modes 失败: %w", connection.id, err)
		}
		if source.healthCheckConnectionID.Valid && source.healthCheckConnectionID.String == connection.id {
			newHealthConnectionID = newConnectionID
		}
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO juhe_business.account_supported_models
		  (account_id, id, upstream_model, match_mode, catalog_model_id, created_at, updated_at)
		SELECT $1, id, upstream_model, match_mode, catalog_model_id, $2, $2
		FROM juhe_business.account_supported_models WHERE account_id = $3`,
		newID, nowText, source.id); err != nil {
		return fmt.Errorf("复制账户支持模型失败: %w", err)
	}

	// account_entry_mappings 副本（新账户 = 原账户完整等价体，模型改名映射随
	// 账户继承）：行 ID 按 gateway entryMappingRowID 确定性派生（与
	// (account_id, source_model, source_endpoint_family) 自然键同构）；连接目标
	// 重指新账户连接副本（复合外键锁定本账户集合），支持项副本同 ID 无需重指；
	// source_model/source_match_mode/source_endpoint_family/target_endpoint_family/
	// enabled 原样保持。
	entryRows, err := tx.QueryContext(ctx, `
		SELECT source_model, source_match_mode, source_endpoint_family,
		       target_connection_id, target_supported_model_id, target_endpoint_family, enabled
		FROM juhe_business.account_entry_mappings WHERE account_id = $1 ORDER BY id`, source.id)
	if err != nil {
		return fmt.Errorf("读取源账户 entry mappings 失败: %w", err)
	}
	type entryCopy struct {
		sourceModel            string
		sourceMatchMode        string
		sourceEndpointFamily   string
		targetConnectionID     string
		targetSupportedModelID string
		targetEndpointFamily   string
		enabled                int
	}
	entries := []entryCopy{}
	for entryRows.Next() {
		var entry entryCopy
		if err := entryRows.Scan(&entry.sourceModel, &entry.sourceMatchMode, &entry.sourceEndpointFamily,
			&entry.targetConnectionID, &entry.targetSupportedModelID, &entry.targetEndpointFamily,
			&entry.enabled); err != nil {
			_ = entryRows.Close()
			return fmt.Errorf("读取 entry mapping 行失败: %w", err)
		}
		entries = append(entries, entry)
	}
	if err := entryRows.Err(); err != nil {
		_ = entryRows.Close()
		return fmt.Errorf("遍历 entry mapping 行失败: %w", err)
	}
	_ = entryRows.Close()
	for _, entry := range entries {
		newTargetConnectionID, ok := connectionRemap[entry.targetConnectionID]
		if !ok {
			return fmt.Errorf("entry mapping 连接目标 %s 不在源账户连接集合内（外键已保证该不变式，事务内数据被并发改写？）",
				entry.targetConnectionID)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO juhe_business.account_entry_mappings
			  (id, account_id, source_model, source_match_mode, source_endpoint_family,
			   target_connection_id, target_supported_model_id, target_endpoint_family,
			   enabled, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $10)`,
			entryMappingRowID(newID, entry.sourceModel, entry.sourceEndpointFamily),
			newID, entry.sourceModel, entry.sourceMatchMode, entry.sourceEndpointFamily,
			newTargetConnectionID, entry.targetSupportedModelID, entry.targetEndpointFamily,
			entry.enabled, nowText); err != nil {
			return fmt.Errorf("复制 entry mapping（%s）失败: %w", entry.sourceModel, err)
		}
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO juhe_business.group_accounts
		  (system_account_id, group_id, account_id, account_authorization_id,
		   local_priority, local_super_priority_enabled, local_fallback_enabled,
		   enabled, created_at, updated_at)
		SELECT system_account_id, group_id, $1, account_authorization_id,
		       local_priority, local_super_priority_enabled, local_fallback_enabled,
		       enabled, $2, $2
		FROM juhe_business.group_accounts WHERE account_id = $3`,
		newID, nowText, source.id); err != nil {
		return fmt.Errorf("复制分组绑定行失败: %w", err)
	}

	// 健康检查外键重指（任务 2.d）：源账户检查模型在位（普通账户不变式）时
	// 回填——连接指向新副本（源连接 id 未命中副本时保持 NULL，复合外键含
	// NULL 部分不强制）、支持项指向 (newID, 同 id) 副本；源账户检查模型为
	// NULL（授权实例形态，已在盘点层按户中止）时不回填。
	if source.healthCheckSupportedModelID.Valid {
		if _, err := tx.ExecContext(ctx, `
			UPDATE juhe_business.accounts
			   SET health_check_connection_id = $1, health_check_supported_model_id = $2
			 WHERE id = $3`,
			newHealthConnectionID, source.healthCheckSupportedModelID.String, newID); err != nil {
			return fmt.Errorf("回填新账户健康检查外键失败: %w", err)
		}
	}
	return nil
}

// applyStripAccount 在事务内剥除三键（§7.2-3：已删除账户不拆不改名；未删除
// 单把池键账户同规则收敛到单 key 契约）。默认只改 credentials_encrypted；
// 剥键后 api_key 缺失/为空时以首把池键补齐（契约必填）并重算指纹/掩码。
func applyStripAccount(ctx context.Context, tx *sql.Tx, plan StripPlan,
	payload map[string]any, secret, nowText string) error {
	keys, hasPool := credentialPoolKeys(payload)
	if !hasPool {
		return fmt.Errorf("账户 %s 无池键（事务内数据与盘点不一致，停写窗口被并发改写？）", plan.AccountID)
	}
	rewritten := rewrittenPayload(payload, "")
	if blankString(rewritten[credentialAPIKeyKey]) {
		rewritten[credentialAPIKeyKey] = keys[0]
		envelope, err := accountcrypto.EncryptJSON(secret, rewritten)
		if err != nil {
			return fmt.Errorf("重加密账户 %s 凭据失败: %w", plan.AccountID, err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE juhe_business.accounts
			   SET credentials_encrypted = $1, credential_fingerprint = $2,
			       credential_mask = $3, config_revision = config_revision + 1,
			       updated_at = $4
			 WHERE id = $5`,
			envelope, credentialFingerprint(keys[0]), maskSecret(keys[0]), nowText, plan.AccountID); err != nil {
			return fmt.Errorf("剥键并补齐 api_key 失败: %w", err)
		}
		return nil
	}
	envelope, err := accountcrypto.EncryptJSON(secret, rewritten)
	if err != nil {
		return fmt.Errorf("重加密账户 %s 凭据失败: %w", plan.AccountID, err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE juhe_business.accounts SET credentials_encrypted = $1 WHERE id = $2`,
		envelope, plan.AccountID); err != nil {
		return fmt.Errorf("剥键更新凭据失败: %w", err)
	}
	return nil
}

// ---------- 扫描与统计 ----------

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// splitSourceRow 是 Apply 阶段重读的源账户继承列投影。
type splitSourceRow struct {
	id                                         string
	systemAccountID                            string
	connectionDriverCode                       string
	status                                     string
	concurrencyLimit                           int
	rpmLimit                                   int
	priority                                   int
	superPriorityEnabled                       int
	fallbackEnabled                            int
	schedulable                                int
	availabilityScheduleJSON                   sql.NullString
	availabilityScheduleGate                   sql.NullInt64
	notes                                      sql.NullString
	accountExpiresAt                           sql.NullString
	backgroundProbeEnabled                     int
	temporaryUnavailableContinuousProbeEnabled int
	expeditedRecoveryEnabled                   int
	capabilityDomain                           string
	protocolFace                               string
	healthCheckConnectionID                    sql.NullString
	healthCheckSupportedModelID                sql.NullString
	healthCheckEndpointMode                    sql.NullString
	balanceQueryEnabled                        int
	balanceQueryConfigJSON                     string
}

// scanAccountForSplit 在 Apply 事务内重读源账户继承列（与盘点同事务，杜绝
// 停写窗外的并发漂移）。
func scanAccountForSplit(ctx context.Context, q querier, accountID string) (splitSourceRow, error) {
	var source splitSourceRow
	err := q.QueryRowContext(ctx, `
		SELECT id, system_account_id, connection_driver_code, status,
		       concurrency_limit, rpm_limit, priority, super_priority_enabled, fallback_enabled,
		       schedulable, availability_schedule_json, availability_schedule_gate,
		       notes, account_expires_at,
		       background_probe_enabled, temporary_unavailable_continuous_probe_enabled,
		       expedited_recovery_enabled, capability_domain, protocol_face,
		       health_check_connection_id, health_check_supported_model_id, health_check_endpoint_mode,
		       balance_query_enabled, balance_query_config_json
		FROM juhe_business.accounts WHERE id = $1`, accountID).Scan(
		&source.id, &source.systemAccountID, &source.connectionDriverCode, &source.status,
		&source.concurrencyLimit, &source.rpmLimit, &source.priority, &source.superPriorityEnabled,
		&source.fallbackEnabled,
		&source.schedulable, &source.availabilityScheduleJSON, &source.availabilityScheduleGate,
		&source.notes, &source.accountExpiresAt,
		&source.backgroundProbeEnabled, &source.temporaryUnavailableContinuousProbeEnabled,
		&source.expeditedRecoveryEnabled, &source.capabilityDomain, &source.protocolFace,
		&source.healthCheckConnectionID, &source.healthCheckSupportedModelID, &source.healthCheckEndpointMode,
		&source.balanceQueryEnabled, &source.balanceQueryConfigJSON)
	if err != nil {
		return splitSourceRow{}, fmt.Errorf("重读账户 %s 失败: %w", accountID, err)
	}
	return source, nil
}

// scanAliveNamesByOwner 返回全部未删除账户名（lower 化），按 owner 分组。
func scanAliveNamesByOwner(ctx context.Context, q querier) (map[string][]string, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT system_account_id, lower(name) FROM juhe_business.accounts
		 WHERE deleted_at IS NULL ORDER BY system_account_id, lower(name), id`)
	if err != nil {
		return nil, fmt.Errorf("扫描账户名失败: %w", err)
	}
	defer rows.Close()
	names := map[string][]string{}
	for rows.Next() {
		var ownerID, name string
		if err := rows.Scan(&ownerID, &name); err != nil {
			return nil, fmt.Errorf("读取账户名失败: %w", err)
		}
		names[ownerID] = append(names[ownerID], name)
	}
	return names, rows.Err()
}

// scanAuthzInstanceHits 返回 source_account_id 命中候选拆分账户的实例行
// （source 账户 id -> 实例账户 id 列表，升序）。
func scanAuthzInstanceHits(ctx context.Context, q querier, splitIDs []string) (map[string][]string, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT authorization_instance_source_account_id, id
		FROM juhe_business.accounts
		 WHERE authorization_instance_source_account_id = ANY($1)
		 ORDER BY authorization_instance_source_account_id, id`, splitIDs)
	if err != nil {
		return nil, fmt.Errorf("扫描授权实例来源命中失败: %w", err)
	}
	defer rows.Close()
	hits := map[string][]string{}
	for rows.Next() {
		var sourceID, instanceID string
		if err := rows.Scan(&sourceID, &instanceID); err != nil {
			return nil, fmt.Errorf("读取授权实例来源行失败: %w", err)
		}
		hits[sourceID] = append(hits[sourceID], instanceID)
	}
	return hits, rows.Err()
}

// scanCopyCounts 统计单账户子资源行数（dry-run 继承项计数）。
func scanCopyCounts(ctx context.Context, q querier, accountID string) (CopyCounts, error) {
	counts := CopyCounts{}
	queries := []struct {
		field *int
		query string
	}{
		{&counts.SupportedModels, `SELECT count(*) FROM juhe_business.account_supported_models WHERE account_id = $1`},
		{&counts.Connections, `SELECT count(*) FROM juhe_business.account_connections WHERE account_id = $1`},
		{&counts.EndpointModes, `SELECT count(*) FROM juhe_business.account_endpoint_modes em
		   JOIN juhe_business.account_connections c ON c.id = em.connection_id WHERE c.account_id = $1`},
		{&counts.GroupBindings, `SELECT count(*) FROM juhe_business.group_accounts WHERE account_id = $1`},
		{&counts.EntryMappings, `SELECT count(*) FROM juhe_business.account_entry_mappings WHERE account_id = $1`},
	}
	for _, item := range queries {
		if err := q.QueryRowContext(ctx, item.query, accountID).Scan(item.field); err != nil {
			return CopyCounts{}, fmt.Errorf("统计账户 %s 子资源失败: %w", accountID, err)
		}
	}
	return counts, nil
}

// scanKeyRuntimeAnnotation 读取 key 级运行态行数参考标注；表已随 revision 46
// 破坏相删除时返回 available=false（标注省略）。
func scanKeyRuntimeAnnotation(ctx context.Context, q querier, accountID string) (int, int, bool, error) {
	var present sql.NullString
	if err := q.QueryRowContext(ctx,
		`SELECT to_regclass('juhe_business.account_api_key_runtime_states')::text`).Scan(&present); err != nil {
		return 0, 0, false, fmt.Errorf("探测 key 运行态表存在性失败: %w", err)
	}
	if !present.Valid {
		return 0, 0, false, nil
	}
	var total, inactive int
	if err := q.QueryRowContext(ctx, `
		SELECT count(*), count(*) FILTER (WHERE status <> 'active')
		FROM juhe_business.account_api_key_runtime_states WHERE account_id = $1`,
		accountID).Scan(&total, &inactive); err != nil {
		return 0, 0, false, fmt.Errorf("统计账户 %s key 运行态失败: %w", accountID, err)
	}
	return total, inactive, true, nil
}

// scanKeyCircuitIncidents 统计 key 作用域熔断 incident 行数（§7.2.6）。
func scanKeyCircuitIncidents(ctx context.Context, q querier) (int, error) {
	var count int
	if err := q.QueryRowContext(ctx,
		`SELECT count(*) FROM juhe_business.account_circuit_incidents WHERE scope_kind = 'key'`).Scan(&count); err != nil {
		return 0, fmt.Errorf("统计 key 作用域熔断 incident 失败: %w", err)
	}
	return count, nil
}

// ---------- 纯函数（凭据/命名/派生口径） ----------

// credentialPoolKeys 解析凭证信封的 api_keys 池：trim → 去重（保序）→ 过滤
// 空串。hasPool=false 表示信封无池键（幂等 no-op 收敛态）。
func credentialPoolKeys(payload map[string]any) ([]string, bool) {
	raw, ok := payload[credentialAPIKeysKey]
	if !ok || raw == nil {
		return nil, false
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, false
	}
	seen := map[string]struct{}{}
	keys := []string{}
	for _, item := range list {
		text, _ := item.(string)
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		if _, duplicate := seen[text]; duplicate {
			continue
		}
		seen[text] = struct{}{}
		keys = append(keys, text)
	}
	if len(keys) == 0 {
		return nil, false
	}
	return keys, true
}

// rewrittenPayload 复制凭证 map 并删除退役三键；apiKey 非空时写为唯一上游
// 凭据（原账户转首把 / 新账户取对应把），其余键原样保留（§4 收口契约）。
func rewrittenPayload(payload map[string]any, apiKey string) map[string]any {
	rewritten := make(map[string]any, len(payload))
	for k, v := range payload {
		if k == credentialAPIKeysKey || k == credentialAPIKeyStrategyKey || k == credentialAPIKeyWeightsKey {
			continue
		}
		rewritten[k] = v
	}
	if apiKey != "" {
		rewritten[credentialAPIKeyKey] = apiKey
	}
	return rewritten
}

// numberedNames 生成编号名全集：原名-1 .. 原名-N（半角连字符 + 十进制序号，
// 设计稿 §14-3 裁决格式）。
func numberedNames(name string, count int) []string {
	names := make([]string, 0, count)
	for index := 1; index <= count; index++ {
		names = append(names, name+"-"+strconv.Itoa(index))
	}
	return names
}

// credentialFingerprint 复刻 gateway 账户凭据指纹口径
// （backend-go/projects/gateway/internal/accounts/write.go:184-186
// accountCredentialFingerprint）：sha256(source) hex 小写。
func credentialFingerprint(source string) string {
	sum := sha256.Sum256([]byte(source))
	return hex.EncodeToString(sum[:])
}

// maskSecret 逐字节复刻 gateway 的 MaskSecret
// （backend-go/projects/gateway/internal/accounts/crypto.go:49-61）：短值保留
// 头尾各 2 位、长值 6/4 位切分，单字符值保留头 1 位（Node slice(-2) 语义）。
// 三项目禁止 import，一次性迁移命令内复刻实现并注明来源。
func maskSecret(value string) string {
	if len(value) == 0 {
		return ""
	}
	runes := []rune(value)
	switch {
	case len(runes) == 1:
		return string(runes[:1]) + "***"
	case len(runes) <= 10:
		return string(runes[:2]) + "***" + string(runes[len(runes)-2:])
	default:
		return string(runes[:6]) + "***" + string(runes[len(runes)-4:])
	}
}

// connectionRowID 复刻 gateway 连接行确定性 ID 派生
// （backend-go/projects/gateway/internal/accounts/connections.go:534-537）：
// "conn-" + sha256(accountID + "\\x00" + preset) 前 12 字节 hex。新账户连接
// 副本用同一派生规则，使后续运行时写链（同账户同 preset）对齐同一行 ID。
func connectionRowID(accountID, preset string) string {
	summary := sha256.Sum256([]byte(accountID + "\x00" + preset))
	return "conn-" + hex.EncodeToString(summary[:12])
}

// entryMappingRowID 复刻 gateway 模型映射行确定性 ID 派生
// （backend-go/projects/gateway/internal/accounts/entry_mappings.go:247-249）：
// "entmap-" + sha256(accountID + "\x00" + sourceModel + "\x00" + sourceFamily)
// 前 12 字节 hex。派生输入与 (account_id, source_model, source_endpoint_family)
// 自然键同构，同账户内无碰撞；新账户映射副本用新账户 ID 派生。
func entryMappingRowID(accountID, sourceModel, sourceFamily string) string {
	summary := sha256.Sum256([]byte(accountID + "\x00" + sourceModel + "\x00" + sourceFamily))
	return "entmap-" + hex.EncodeToString(summary[:12])
}

// newAccountID 复刻 gateway 账户 ID 生成（crypto.go:67-69 newID("acc")）：
// "acc_{UnixMilli}_{8 hex}"。
func newAccountID(now time.Time) string {
	return "acc_" + strconv.FormatInt(now.UnixMilli(), 10) + "_" + idgen.RandomHex(4)[:8]
}

// isoMillis 复刻 gateway 账户时间戳口径
// （backend-go/projects/gateway/internal/accounts/store.go:210-212 →
// shared/platform/openaicompatcore.IsoMillis）：UTC 毫秒精度 RFC3339。
func isoMillis(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// nullText / nullInt 把可选列投影为 INSERT 参数。
func nullText(value sql.NullString) any {
	if value.Valid {
		return value.String
	}
	return nil
}

func nullInt(value sql.NullInt64) any {
	if value.Valid {
		return value.Int64
	}
	return nil
}

// blankString 报告凭证 api_key 是否缺失/空白。
func blankString(value any) bool {
	text, _ := value.(string)
	return strings.TrimSpace(text) == ""
}

func (o Options) now() time.Time {
	if o.Now.IsZero() {
		return time.Now()
	}
	return o.Now
}
