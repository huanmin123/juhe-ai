package accounts

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// 批量创建（AI账户多key退役与批量多账户创建设计 §6）：多 Key 账户退役后，
// 多把 Key 场景由「整批原子创建 N 个单 Key 账户」承接。管理面
// POST /accounts/batch 在单个事务内创建 N 个账户，每个账户复用单创建的全部
// 语义（凭据归一、fingerprint/mask、客户端默认 API Key 预置、pending_test +
// 后台激活检查投递、分组/支持模型等子资源按 payload 共享）；任一失败回滚整
// 批。公开面 my-accounts 不提供批量端点（设计 §3 非目标）。

// AccountBatchCreateLimit 是单次批量创建的账户数上限（设计 §14.2 裁决：20）。
const AccountBatchCreateLimit = 20

// 批量创建结构化错误码（设计 §6）：名称冲突与 Key 校验失败各自携带稳定码，
// 前端按码逐条呈现。
const (
	// AccountBatchNameConflictCode 名称冲突（返回全部冲突名）。
	AccountBatchNameConflictCode = "account_batch_name_conflict"
	// AccountBatchKeyInvalidCode Key 校验失败（逐条错误汇总）。
	AccountBatchKeyInvalidCode = "account_batch_key_invalid"
)

// BatchCreatedAccount 是批量创建响应中的单账户摘要（字段与现有创建响应
// data 对齐：id/status/configRevision，外加 name 供前端展示编号结果）。
type BatchCreatedAccount struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Status         string `json:"status"`
	ConfigRevision int64  `json:"configRevision"`
	// InitialHealthCheckRequired 是提交后首次激活检查的投递条件（与单创建
	// CreateResult 同语义），只用于提交后副作用，不进响应。
	InitialHealthCheckRequired bool `json:"-"`
}

// BatchKeyError 是单把 Key 的结构化校验错误（index 为 0 起序号，message 只
// 表达原因；「第 N 把」序号由前端按 index 渲染，不在文案内重复）。
type BatchKeyError struct {
	Index   int    `json:"index"`
	Message string `json:"message"`
}

// BatchCreateError 是批量创建的结构化校验错误：沿用带码 ValidationError 的
// {code,message} 信封，额外携带机器可读载荷（conflictNames / keyErrors），
// 前端按 code 分支渲染载荷，不解析 Message 文案。
type BatchCreateError struct {
	Code          string
	Message       string
	ConflictNames []string
	KeyErrors     []BatchKeyError
}

func (e *BatchCreateError) Error() string { return e.Message }

// BatchCreateResult 是批量创建的事务后汇总：归属与逐账户摘要（操作日志与
// 响应渲染共用）。
type BatchCreateResult struct {
	OwnerSystemAccountID string
	Accounts             []BatchCreatedAccount
}

// mergeBatchCreateAPIKeys 合并表单 credentials.api_key 与 apiKeys 列表为「待
// 创建 key 列表」（设计 §6）：trim + 保序去重。校验顺序遵循设计 §6：
// 列表长度判定先于逐把校验；长度 1 由调用方引导走单创建（等价普通创建，
// 不加编号）。逐把校验失败按 account_batch_key_invalid 汇总为逐条中文错误。
func mergeBatchCreateAPIKeys(input CreateInput, rawAPIKeys []any) ([]string, error) {
	candidates := make([]string, 0, len(rawAPIKeys)+1)
	if key, ok := input.Credentials["api_key"].(string); ok && strings.TrimSpace(key) != "" {
		candidates = append(candidates, strings.TrimSpace(key))
	}
	for _, item := range rawAPIKeys {
		text, ok := item.(string)
		if !ok {
			return nil, &ValidationError{Code: AccountBatchKeyInvalidCode, Message: "apiKeys 必须是字符串数组"}
		}
		candidates = append(candidates, strings.TrimSpace(text))
	}
	keys := make([]string, 0, len(candidates))
	seen := map[string]bool{}
	for _, key := range candidates {
		if seen[key] {
			continue
		}
		seen[key] = true
		keys = append(keys, key)
	}
	if len(keys) > AccountBatchCreateLimit {
		return nil, &ValidationError{
			Code: AccountBatchKeyInvalidCode,
			Message: fmt.Sprintf("单次批量创建最多 %d 个账户，当前提交 %d 把 Key，请分批提交",
				AccountBatchCreateLimit, len(keys)),
		}
	}
	return keys, nil
}

// assertBatchCreateAPIKeys 逐把校验待创建 Key（设计 §6 校验顺序第 2 步）：
// 非空与字节长度复用单 Key 凭证校验规则；任一失败整批拒绝，错误按序号逐条
// 汇总（account_batch_key_invalid，KeyErrors 携带 0 起序号与原因）。
func assertBatchCreateAPIKeys(keys []string) error {
	keyErrors := []BatchKeyError{}
	messages := []string{}
	for index, key := range keys {
		if key == "" {
			keyErrors = append(keyErrors, BatchKeyError{Index: index, Message: "API Key 不能为空"})
			messages = append(messages, fmt.Sprintf("第 %d 个 API Key 不能为空", index+1))
			continue
		}
		if err := assertCredentialTextByteLength(key, "API Key", accountCredentialSecretMaxBytes); err != nil {
			keyErrors = append(keyErrors, BatchKeyError{Index: index, Message: err.Error()})
			messages = append(messages, fmt.Sprintf("第 %d 个 %s", index+1, err.Error()))
		}
	}
	if len(keyErrors) > 0 {
		return &BatchCreateError{
			Code:      AccountBatchKeyInvalidCode,
			Message:   strings.Join(messages, "；"),
			KeyErrors: keyErrors,
		}
	}
	return nil
}

// batchCreateNumberedNames 生成编号名（设计 §14.3 裁决：`<基础名>-N`，半角
// 连字符 + 十进制序号，从 1 起）：基础名超长时按名称长度上限截断后再编号，
// 截断保留编号后缀完整（总长 ≤ maxAccountNameLength 个字符，与 PATCH 名称
// 校验同口径）。
func batchCreateNumberedNames(base string, count int) []string {
	names := make([]string, 0, count)
	baseRunes := []rune(base)
	for index := 1; index <= count; index++ {
		suffix := "-" + strconv.Itoa(index)
		suffixRunes := []rune(suffix)
		name := base + suffix
		if len(baseRunes)+len(suffixRunes) > maxAccountNameLength {
			keep := maxAccountNameLength - len(suffixRunes)
			if keep > len(baseRunes) {
				keep = len(baseRunes)
			}
			if keep < 0 {
				keep = 0
			}
			name = string(baseRunes[:keep]) + suffix
		}
		names = append(names, name)
	}
	return names
}

// assertBatchCreateNamesUnique 校验编号名唯一性（设计 §6 校验顺序第 4 步）：
// 与同 system_account_id 未删除账户名 lower 比对（与
// idx_accounts_owner_name_unique_lower 索引同口径）+ 批内互查；冲突返回全部
// 冲突名（account_batch_name_conflict），整批拒绝不落任何行。
func (s *Store) assertBatchCreateNamesUnique(ctx context.Context, q accountscore.Queryer, systemAccountID string, names []string) error {
	// 批内互查：lower 相同即冲突（批内编号名不可能重复，防的是基础名与
	// 截断后前缀碰撞的退化输入）。
	lowerSeen := map[string]bool{}
	for _, name := range names {
		lower := strings.ToLower(name)
		if lowerSeen[lower] {
			return &BatchCreateError{
				Code:          AccountBatchNameConflictCode,
				Message:       "批量创建的账户名称重复：" + name,
				ConflictNames: []string{name},
			}
		}
		lowerSeen[lower] = true
	}
	placeholders := make([]string, 0, len(names))
	args := []any{systemAccountID}
	for _, name := range names {
		placeholders = append(placeholders, "?")
		args = append(args, strings.ToLower(name))
	}
	statement := s.bind(`SELECT lower(name) FROM ` + s.table("accounts") + `
		WHERE system_account_id = ? AND deleted_at IS NULL AND lower(name) IN (` +
		strings.Join(placeholders, ", ") + `)`)
	rows, err := q.QueryContext(ctx, statement, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	conflicts := []string{}
	for rows.Next() {
		var lower string
		if err := rows.Scan(&lower); err != nil {
			return err
		}
		for _, name := range names {
			if strings.ToLower(name) == lower {
				conflicts = append(conflicts, name)
				break
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(conflicts) > 0 {
		return &BatchCreateError{
			Code:          AccountBatchNameConflictCode,
			Message:       "批量创建的账户名称与现有账户冲突：" + strings.Join(conflicts, "、"),
			ConflictNames: conflicts,
		}
	}
	return nil
}

// batchOwnerForCreate 解析批量创建的归属 system_account_id（镜像 createInTx
// 的归属解析：显式分组由 admin 切换归属，否则 access owner）。组无效（不存在
// /越权）时保持 access owner 参与预校验，最终语义由 createInTx 的分组校验
// 承载（400 账户分组无效）。
func (s *Store) batchOwnerForCreate(ctx context.Context, tx accountscore.Queryer, input CreateInput, access AccessScope) (string, error) {
	systemAccountID, err := access.OwnerID()
	if err != nil {
		return "", err
	}
	if input.GroupID != nil {
		explicitGroupID := strings.TrimSpace(*input.GroupID)
		if explicitGroupID != "" {
			explicitGroup, err := s.groupOwnerReference(ctx, tx, explicitGroupID)
			if err != nil {
				return "", err
			}
			if explicitGroup != nil && access.CanAccessAll() {
				systemAccountID = explicitGroup.systemAccountID
			}
		}
	}
	return systemAccountID, nil
}

// CreateBatch 在单事务内创建 N 个单 Key 账户（设计 §6）：预校验（逐把 Key
// 校验 + 编号名唯一性）→ 逐账户 createInTx（复用单创建全部语义，编号名 +
// 单 Key 载荷）→ 任一失败整批回滚。提交后与单创建同序执行缓存失效与首次
// 激活检查投递。
func (s *Store) CreateBatch(ctx context.Context, input CreateInput, apiKeys []string, access AccessScope) (*BatchCreateResult, error) {
	ctx = ensureCtx(ctx)
	result, err := retryAccountWriteTx(func() (*BatchCreateResult, error) {
		return s.createBatchInTransaction(ctx, input, apiKeys, access)
	})
	if err != nil {
		return nil, err
	}
	// Post-commit tail：与单创建 finishCreateSideEffects 对齐（lookup 逐账户
	// + 分组统计脏标记 + 网关运行时失效），再按 InitialHealthCheckRequired
	// 投递首次激活检查（reason='activation'，与单创建同由提交后调用方投递）。
	for index := range result.Accounts {
		created := result.Accounts[index]
		s.finishCreateSideEffects(ctx, &CreateResult{
			ID:                   created.ID,
			Status:               created.Status,
			ConfigRevision:       created.ConfigRevision,
			OwnerSystemAccountID: result.OwnerSystemAccountID,
			Name:                 created.Name,
		})
		if created.InitialHealthCheckRequired {
			if effects := s.runtimeResetEffectsOrNil(); effects != nil {
				effects.DispatchAccountHealthCheck(created.ID, "activation")
			}
		}
	}
	return result, nil
}

// createBatchInTransaction 是批量创建的单事务体（retryAccountWriteTx 重试
// 环内执行）：归属解析 → 名称预校验 → 逐账户 createInTx。预校验与全部写入
// 同一事务，保证「任一失败整批回滚，无部分成功形态」。
func (s *Store) createBatchInTransaction(ctx context.Context, input CreateInput, apiKeys []string, access AccessScope) (*BatchCreateResult, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	now := s.now()
	nowISO := isoMillis(now)

	if err := assertBatchCreateAPIKeys(apiKeys); err != nil {
		return nil, err
	}
	names := batchCreateNumberedNames(strings.TrimSpace(input.Name), len(apiKeys))
	ownerID, err := s.batchOwnerForCreate(ctx, tx, input, access)
	if err != nil {
		return nil, err
	}
	if err := s.assertBatchCreateNamesUnique(ctx, tx, ownerID, names); err != nil {
		return nil, err
	}

	result := &BatchCreateResult{OwnerSystemAccountID: ownerID, Accounts: make([]BatchCreatedAccount, 0, len(apiKeys))}
	for index, apiKey := range apiKeys {
		// 每个账户 = 同一 payload + 编号名 + 各自唯一 api_key（设计 §5.1.4：
		// 除 api_key 外共享全部表单配置）。Credentials 是 map（引用语义），
		// 逐账户浅拷贝后只改 api_key，避免污染后续账户载荷。
		itemInput := input
		itemInput.Name = names[index]
		credentials := Credentials{}
		for key, value := range input.Credentials {
			credentials[key] = value
		}
		credentials["api_key"] = apiKey
		itemInput.Credentials = credentials
		created, err := s.createInTx(ctx, tx, itemInput, access, now, nowISO)
		if err != nil {
			// 任一账户失败整批回滚（事务 defer Rollback 兜底），错误原样透出
			// （校验/约束/限额错误经 writeError 渲染为既有 400/409 语义）。
			return nil, err
		}
		result.Accounts = append(result.Accounts, BatchCreatedAccount{
			ID:                         created.ID,
			Name:                       created.Name,
			Status:                     created.Status,
			ConfigRevision:             created.ConfigRevision,
			InitialHealthCheckRequired: created.InitialHealthCheckRequired,
		})
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}
