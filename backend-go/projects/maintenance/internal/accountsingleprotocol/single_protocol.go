// 账户协议单选升级执行器（PLAN-20261201T020000000Z《账户协议单选与协议全名》
// 「数据处理策略」，revision 41 account-single-protocol 步骤的库操作面）。
//
// 2026-12-01 用户裁决（revision 41 原始语义）：一个账户恰好一个协议、不向后
// 兼容做彻底——accounts.protocol_face 全表 NOT NULL，值域为 4 个 chat 协议面
// + 5 个域名面；chat 账户的 account_endpoint_modes 与凭据
// supported_endpoint_modes 影子收窄为所选协议的完整能力集。存量库已于
// 2026-12-01 按该语义执行完毕。
//
// 2026-12-02 revision 42 起 protocol_face 收敛为「测试协议」，账户可在同一
// preset 声明面内保留多个协议面的 mode 并集（多协议支持）。本执行器自此只
// 维护与现行契约一致的终态，Verify 在每次升级 postflight 对全库复核，判据
// 必须覆盖运行时全部合法写法（否则误拦发布，见 BUG-0378）：
//   - protocol_face 非空、属于九值词表且与能力域一致；非实例 chat 行的测试
//     协议必须属于账户连接 mode 派生的支持协议集合。授权实例行例外：实例的
//     protocol_face 与检查形态是开通时的拷贝，按设计不随来源回写；
//   - 连接 mode 全部落在该连接 preset 的 chat 词表内。Apply 只删除词表外
//     mode、补齐测试协议面能力集，不收窄多协议面声明；
//   - 凭据影子 supported_endpoint_modes 落在合法区间：测试协议面能力集 ⊆
//     影子 ⊆ 账户已声明 mode。运行时两种写法都合法——连接整替换链（创建 /
//     克隆 / 导入、protocols 或 testProtocol 编辑 PATCH、通用中转账户仅改
//     Base URL）写「测试协议所属连接的 mode 集」（同族多协议即并集）；不带
//     连接整替换的凭据 / Base URL 变更 PATCH 与批量编辑凭据配置写「测试协议
//     面能力集」（gateway 契约测试 TestCredentialShadowWriteContract 钉住）；
//   - 检查形态属于测试协议面能力集。
//
// 本执行器与 revision 30 五域声明退役执行器（internal/capabilitydomain）同构：
// 凭据解密-改写-加密、Satisfied/Preflight/Apply/Verify 四段式、失败清单
// fail-closed（不猜、不静默跳过），报告只含账户 ID、分类与脱敏原因。边界：
//   - 未清敏账户（含软删除行）需收敛到 NOT NULL 协议面；已清敏行及其
//     尚待清敏的软删除实例缺少连接和凭据，不再参与推导。
//   - 授权实例行（authorization_instance_source_account_id 非空）的 NULL face
//     继承来源账户的协议面；实例没有本地连接行（开通链只写 accounts 行，运行时
//     投影到来源连接），协议能力集按实例自身测试协议在来源当前连接 preset 上
//     解析，不按本地连接解析；来源缺失、来源自身无法推导或来源链成环时进失败
//     清单阻断。
//   - 无 DDL 之外的额外动作：不触碰 config_revision / dispatch_revision /
//     updated_at（停写窗口内无并发写，版本列无增量含义）。
//   - 回滚安全：face 回填、mode 清洗与 SET NOT NULL 均不可回滚（旧二进制把
//     NULL 读作全部面、且不识别五域 face 词表），执行前必须完成可恢复备份。
//   - fresh 库语义（与 cmd 侧 sqlScalar 同口径）：accounts 表不存在（42P01）
//     或 schema 不存在（3F000）按「空库」处理——建表 DDL 即目标形状，数据段
//     空跑、DDL 段跳过，视为已满足；列缺失时先补可空列（NOT NULL 由本步骤
//     在 face 回填后施加）。
package accountsingleprotocol

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcrypto"
	capdomain "github.com/huanminabc/juhe-ai/backend-go-platform/capabilitydomain"
)

const (
	schemaName  = "juhe_business"
	accountsTbl = "accounts"
	// ProtocolFaceConstraint 与 fresh 建表内联列级 CHECK 的 PG 自动名
	// （accounts_protocol_face_check）同文同名——fresh 与迁移库的形状指纹
	// （pg_constraint conname + pg_get_constraintdef）必须一致，不得改名。
	ProtocolFaceConstraint = "accounts_protocol_face_check"
	// shadowModeKey 是凭据信封中的接口能力声明键（与五域退役执行器同名）。
	shadowModeKey = "supported_endpoint_modes"
)

// protocolFaceValues 是 accounts.protocol_face 的九值词表，顺序与 fresh 建表
// 内联 CHECK 逐值一致（PG 保留数组常量顺序，顺序漂移会改变形状指纹）。
var protocolFaceValues = []string{
	contracts.ProtocolFaceChatCompletions,
	contracts.ProtocolFaceResponses,
	contracts.ProtocolFaceMessages,
	contracts.ProtocolFaceGenerateContent,
	contracts.ProtocolFaceVideo,
	contracts.ProtocolFaceAudio,
	contracts.ProtocolFaceImage,
	contracts.ProtocolFaceEmbedding,
	contracts.ProtocolFaceRerank,
}

// 失败清单分类（JSON 报告值）。Detail 只写脱敏原因，不含凭据、密文或连接串。
const (
	failureChatConnectionMissing   capdomain.FailureKind = "chat_connection_missing"
	failureChatConnectionAmbiguous capdomain.FailureKind = "chat_connection_ambiguous"
	failurePresetNotInRegistry     capdomain.FailureKind = "preset_not_in_registry"
	failureProtocolFaceInvalid     capdomain.FailureKind = "protocol_face_invalid"
	failureFaceDomainMismatch      capdomain.FailureKind = "protocol_face_domain_mismatch"
	failureCredentialsDecrypt      capdomain.FailureKind = "credentials_decrypt_failed"
	failureFaceModesEmpty          capdomain.FailureKind = "protocol_face_modes_empty"
	failureCapabilityDomainInvalid capdomain.FailureKind = "capability_domain_invalid"
	failureInstanceSourceMissing   capdomain.FailureKind = "instance_source_missing"
	failureInstanceSourceFailed    capdomain.FailureKind = "instance_source_failed"
	failureInstanceCycle           capdomain.FailureKind = "instance_source_cycle"
	failureInstanceDomainMismatch  capdomain.FailureKind = "instance_domain_mismatch"
)

// Options 是 revision 41 步骤的注入参数。
type Options struct {
	Secret string // 凭据解密密钥（调用方已经 ResolveSecret 归一）
}

// Report 是 revision 41 步骤 Apply 的 JSON 报告（Verify 复用失败清单与扫描
// 计数，Pending* 字段仅 Verify 语义使用）。
type Report struct {
	Driver                     string              `json:"driver"`
	ScannedAccounts            int                 `json:"scannedAccounts"`
	FacesBackfilled            int                 `json:"facesBackfilled"`
	InstanceInherited          int                 `json:"instanceInherited"`
	ModeRowsDeleted            int64               `json:"modeRowsDeleted"`  // 删除的 preset 词表外 mode 行
	ModeRowsInserted           int64               `json:"modeRowsInserted"` // 补齐的测试协议面能力集 mode 行
	CredentialShadowsRewritten int64               `json:"credentialShadowsRewritten"`
	HealthCheckModesMoved      int64               `json:"healthCheckModesMoved"`
	ConstraintRebuilt          bool                `json:"constraintRebuilt"`
	NotNullSet                 bool                `json:"notNullSet"`
	Failures                   []capdomain.Failure `json:"failures"`
	PendingNullFaces           int                 `json:"pendingNullFaces,omitempty"`
	PendingUnsupportedFaces    int                 `json:"pendingUnsupportedFaces,omitempty"`
	PendingModeMismatches      int                 `json:"pendingModeMismatches,omitempty"` // 残留词表外 mode 的连接数
	PendingCredentialShadows   int                 `json:"pendingCredentialShadows,omitempty"`
	PendingHealthCheckModes    int                 `json:"pendingHealthCheckModes,omitempty"`
}

// Ready 报告后置条件：失败清单清零且五项复核计数为 0（Apply 语义下 pending
// 恒为 0，等价于失败清单清零）。
func (r Report) Ready() bool {
	return len(r.Failures) == 0 && r.PendingNullFaces == 0 && r.PendingUnsupportedFaces == 0 &&
		r.PendingModeMismatches == 0 && r.PendingCredentialShadows == 0 && r.PendingHealthCheckModes == 0
}

// queryer 是 *sql.DB（只读 Preflight/Verify）与 *sql.Tx（单事务 Apply）的
// 公共查询面。
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

type connectionState struct {
	id      string
	preset  string
	modes   []string // 落库 endpoint mode（connection_id, endpoint_mode 序）
	inVocab []string // 落在 preset chat 词表内的 mode
	foreign []string // 落在词表外的 mode：Apply 删除、Verify 阻断
}

// accountState 是扫描阶段的一行内存投影。
type accountState struct {
	id             string
	domain         string
	face           sql.NullString
	instanceSource sql.NullString
	credentialsRaw string
	healthConnID   sql.NullString
	healthMode     sql.NullString
	connections    []connectionState

	// 凭据解密结果（仅 chat 域非空信封）。
	credentials map[string]any
	shadow      any // 凭据 supported_endpoint_modes 键原值（存在时）
	hasShadow   bool

	// 解析结果。
	targetFace     string   // 测试协议（五域行 = 域名）
	preset         string   // chat 行解析出的 preset（授权实例取来源）
	presetConnID   string   // 非实例 chat 行的 preset 连接（补齐 mode 的落点）
	targetModes    []string // 测试协议面能力集（检查形态判据、影子下界；实例行无从解析时为空）
	fullModes      []string // 账户（实例取来源）全部连接的词表内 mode 并集（影子上界）
	supportedFaces []string // 由 fullModes 派生的支持协议集合
	resolved       bool
	resolveFailure *capdomain.Failure
}

type planSnapshot struct {
	tablePresent bool
	accounts     []*accountState
	byID         map[string]*accountState
}

// isUndefinedRelationOrSchema 判定 PG 42P01（表/关系不存在）与 3F000
// （schema 不存在），fresh 库语义见包注释（与 cmd 侧 upgrade_steps 同口径，
// internal 包不得反向 import cmd，故此处独立实现）。
func isUndefinedRelationOrSchema(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000")
}

// isEmptyCredentialsEnvelope 报告凭据是否为空信封：历史授权实例行可能落
// `{}` 或空串，表示自身不持有凭据（使用源账户凭据），不是解密损坏。
func isEmptyCredentialsEnvelope(raw string) bool {
	switch strings.TrimSpace(raw) {
	case "", "{}", "null":
		return true
	}
	return false
}

// quoteIdentifier 引用 SQL 标识符（约束名来自 pg_constraint，转义双引号）。
func quoteIdentifier(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

// relationPresent 判定 juhe_business.accounts 是否存在（schema 缺席返回 false）。
func relationPresent(ctx context.Context, q queryer) (bool, error) {
	var present bool
	if err := q.QueryRowContext(ctx,
		`SELECT to_regclass('juhe_business.accounts') IS NOT NULL`).Scan(&present); err != nil {
		return false, fmt.Errorf("探测 accounts 表失败: %w", err)
	}
	return present, nil
}

// tableColumnPresent 判定列是否存在；返回列可空性（列缺席时 notNull=false）。
func tableColumnPresent(ctx context.Context, q queryer, table, column string) (present, notNull bool, err error) {
	var nullable string
	err = q.QueryRowContext(ctx,
		`SELECT is_nullable FROM information_schema.columns
		 WHERE table_schema = 'juhe_business' AND table_name = $1 AND column_name = $2`,
		table, column).Scan(&nullable)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("探测 %s.%s 列失败: %w", table, column, err)
	}
	return true, nullable == "NO", nil
}

// protocolFaceColumns 读取 accounts 表现有列形状（protocol_face 与
// capability_domain 在极旧库里可能缺席；capability_domain 缺席按 chat 默认值
// 投影，protocol_face 缺席按 NULL 投影）。
func protocolFaceColumns(ctx context.Context, q queryer, tablePresent bool) (facePresent, faceNotNull, domainPresent bool, err error) {
	if !tablePresent {
		return false, false, false, nil
	}
	facePresent, faceNotNull, err = tableColumnPresent(ctx, q, accountsTbl, "protocol_face")
	if err != nil {
		return false, false, false, err
	}
	domainPresent, _, err = tableColumnPresent(ctx, q, accountsTbl, "capability_domain")
	if err != nil {
		return false, false, false, err
	}
	return facePresent, faceNotNull, domainPresent, nil
}

// loadSnapshot 只读扫描账户与连接行；清敏完成的软删除行不再携带连接。
// 旧库未有清敏标记时仍扫描全部账户（含软删除行）。列缺席时以常量投影
// （protocol_face NULL / capability_domain 'chat'）；表缺席返回空快照。
func loadSnapshot(ctx context.Context, q queryer) (*planSnapshot, error) {
	snapshot := &planSnapshot{byID: map[string]*accountState{}}
	present, err := relationPresent(ctx, q)
	if err != nil {
		return nil, err
	}
	snapshot.tablePresent = present
	if !present {
		return snapshot, nil
	}
	facePresent, _, domainPresent, err := protocolFaceColumns(ctx, q, present)
	if err != nil {
		return nil, err
	}
	faceExpr := "protocol_face"
	if !facePresent {
		faceExpr = "NULL::text"
	}
	domainExpr := "capability_domain"
	if !domainPresent {
		domainExpr = "'chat'::text"
	}
	clearedPresent, _, err := tableColumnPresent(ctx, q, accountsTbl, "deleted_data_cleared_at")
	if err != nil {
		return nil, err
	}
	filter := ""
	if clearedPresent {
		// 来源已清敏的已删实例只有历史身份，不再有可推导的连接。
		// 活跃实例和真正缺失来源仍参与原有的严格核验。
		filter = ` WHERE (deleted_at IS NULL OR deleted_data_cleared_at IS NULL)
 AND NOT (deleted_at IS NOT NULL AND EXISTS (
   SELECT 1 FROM juhe_business.accounts redacted_source
   WHERE redacted_source.id = accounts.authorization_instance_source_account_id
     AND redacted_source.deleted_at IS NOT NULL
     AND redacted_source.deleted_data_cleared_at IS NOT NULL))`
	}
	rows, err := q.QueryContext(ctx,
		`SELECT id, `+domainExpr+`, `+faceExpr+`, authorization_instance_source_account_id,
		        credentials_encrypted, health_check_connection_id, health_check_endpoint_mode
		   FROM juhe_business.accounts`+filter+`
		  ORDER BY id`)
	if err != nil {
		if isUndefinedRelationOrSchema(err) {
			return snapshot, nil
		}
		return nil, fmt.Errorf("扫描 accounts 失败: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		item := &accountState{}
		if err := rows.Scan(&item.id, &item.domain, &item.face, &item.instanceSource,
			&item.credentialsRaw, &item.healthConnID, &item.healthMode); err != nil {
			return nil, fmt.Errorf("读取 accounts 扫描行失败: %w", err)
		}
		snapshot.accounts = append(snapshot.accounts, item)
		snapshot.byID[item.id] = item
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历 accounts 失败: %w", err)
	}
	rows.Close()

	connections, err := q.QueryContext(ctx,
		`SELECT id, account_id, connection_preset_code FROM juhe_business.account_connections
		  ORDER BY account_id, id`)
	if err != nil {
		if isUndefinedRelationOrSchema(err) {
			return snapshot, nil
		}
		return nil, fmt.Errorf("扫描 account_connections 失败: %w", err)
	}
	defer connections.Close()
	for connections.Next() {
		var connectionID, accountID, preset string
		if err := connections.Scan(&connectionID, &accountID, &preset); err != nil {
			return nil, fmt.Errorf("读取 account_connections 扫描行失败: %w", err)
		}
		if account := snapshot.byID[accountID]; account != nil {
			account.connections = append(account.connections, connectionState{id: connectionID, preset: preset})
		}
	}
	if err := connections.Err(); err != nil {
		return nil, fmt.Errorf("遍历 account_connections 失败: %w", err)
	}
	connections.Close()

	// revision 42 起 protocol_face 只是测试协议，账户可声明多个协议面；支持
	// 协议集合、词表外 mode 与凭据影子区间判据都需要每条连接的 mode 集。fresh
	// 库表缺席按空集处理（数据段空跑）。
	modeRows, err := q.QueryContext(ctx,
		`SELECT connection_id, endpoint_mode FROM juhe_business.account_endpoint_modes
		  ORDER BY connection_id, endpoint_mode`)
	if err != nil {
		if isUndefinedRelationOrSchema(err) {
			return snapshot, nil
		}
		return nil, fmt.Errorf("扫描 account_endpoint_modes 失败: %w", err)
	}
	defer modeRows.Close()
	modesByConnection := map[string][]string{}
	for modeRows.Next() {
		var connectionID, mode string
		if err := modeRows.Scan(&connectionID, &mode); err != nil {
			return nil, fmt.Errorf("读取 account_endpoint_modes 扫描行失败: %w", err)
		}
		modesByConnection[connectionID] = append(modesByConnection[connectionID], mode)
	}
	if err := modeRows.Err(); err != nil {
		return nil, fmt.Errorf("遍历 account_endpoint_modes 失败: %w", err)
	}
	for _, account := range snapshot.accounts {
		for index := range account.connections {
			account.connections[index].modes = modesByConnection[account.connections[index].id]
		}
	}
	return snapshot, nil
}

// isFiveDomain 判定 capability_domain 是否为五个非 chat 域。
func isFiveDomain(domain string) bool {
	switch domain {
	case contracts.DomainVideo, contracts.DomainAudio, contracts.DomainImage,
		contracts.DomainEmbedding, contracts.DomainRerank:
		return true
	}
	return false
}

// resolvePreset 解析 chat 账户的连接 preset：单连接直接取值；多连接用
// health_check_connection_id 消歧；否则 fail-closed。
func (s *planSnapshot) resolvePreset(account *accountState) (preset, connectionID string, failure *capdomain.Failure) {
	if len(account.connections) == 0 {
		return "", "", &capdomain.Failure{
			AccountID: account.id, Kind: failureChatConnectionMissing,
			Detail: "chat 账户没有 account_connections 行，无法推导协议面与 mode 能力集",
		}
	}
	if len(account.connections) == 1 {
		return account.connections[0].preset, account.connections[0].id, nil
	}
	if account.healthConnID.Valid {
		for _, connection := range account.connections {
			if connection.id == account.healthConnID.String {
				return connection.preset, connection.id, nil
			}
		}
	}
	return "", "", &capdomain.Failure{
		AccountID: account.id, Kind: failureChatConnectionAmbiguous,
		Detail: fmt.Sprintf("chat 账户有 %d 条连接且 health_check_connection_id 无法消歧", len(account.connections)),
	}
}

// targetFaceFor 推导账户终态协议面（含授权实例来源链递归与成环检测）：
//   - 非空 face 保持（校验词表与域一致性）；
//   - 授权实例行继承来源账户的协议面；
//   - chat 行 NULL face 取账户已声明 mode 支持的协议中按 preset 声明顺序的
//     首个（不改动账户已声明的协议集合；连接尚无词表内 mode 时回落 preset
//     首个声明面，由 Apply 补齐其能力集）；
//   - 五域行落 capability_domain（域名 = 面 code）。
//
// chat 行的支持协议取自 prepare 先行完成的 mode 词表拆分（词表外 mode 不参与
// 协议面归属）。
func (s *planSnapshot) targetFaceFor(account *accountState, visiting map[string]bool) (string, *capdomain.Failure) {
	if visiting[account.id] {
		return "", &capdomain.Failure{
			AccountID: account.id, Kind: failureInstanceCycle,
			Detail: "授权实例来源链成环",
		}
	}
	if account.face.Valid {
		face := account.face.String
		if !contracts.IsProtocolFace(face) {
			return "", &capdomain.Failure{
				AccountID: account.id, Kind: failureProtocolFaceInvalid,
				Detail: fmt.Sprintf("protocol_face %q 不在九个合法值内", face),
			}
		}
		if account.domain == contracts.DomainChat {
			if contracts.ProtocolFaceDomain(face) != contracts.DomainChat {
				return "", &capdomain.Failure{
					AccountID: account.id, Kind: failureFaceDomainMismatch,
					Detail: fmt.Sprintf("chat 账户 protocol_face %q 不是 chat 协议面", face),
				}
			}
			return face, nil
		}
		if !isFiveDomain(account.domain) {
			return "", &capdomain.Failure{
				AccountID: account.id, Kind: failureCapabilityDomainInvalid,
				Detail: fmt.Sprintf("capability_domain %q 不是 chat/五域合法值", account.domain),
			}
		}
		// 五域行由 Apply 收敛为 domain（历史脏值静默归一，不阻断）。
		return account.domain, nil
	}
	if account.instanceSource.Valid {
		visiting[account.id] = true
		defer delete(visiting, account.id)
		source := s.byID[account.instanceSource.String]
		if source == nil {
			return "", &capdomain.Failure{
				AccountID: account.id, Kind: failureInstanceSourceMissing,
				Detail: fmt.Sprintf("授权实例来源账户 %s 不存在（含硬删除）", account.instanceSource.String),
			}
		}
		face, failure := s.targetFaceFor(source, visiting)
		if failure != nil {
			return "", &capdomain.Failure{
				AccountID: account.id, Kind: failureInstanceSourceFailed,
				Detail: fmt.Sprintf("来源账户 %s 无法推导协议面（%s）", source.id, failure.Kind),
			}
		}
		if contracts.ProtocolFaceDomain(face) != account.domain {
			return "", &capdomain.Failure{
				AccountID: account.id, Kind: failureInstanceDomainMismatch,
				Detail: fmt.Sprintf("来源协议面 %q 与实例 capability_domain %q 不一致", face, account.domain),
			}
		}
		return face, nil
	}
	if account.domain == contracts.DomainChat {
		preset, _, failure := s.resolvePreset(account)
		if failure != nil {
			return "", failure
		}
		faces := contracts.ProtocolFacesForPresetDomain(preset, contracts.DomainChat)
		if len(faces) == 0 {
			return "", &capdomain.Failure{
				AccountID: account.id, Kind: failurePresetNotInRegistry,
				Detail: fmt.Sprintf("连接 preset %q 不在 registry chat 面声明表", preset),
			}
		}
		supported := map[string]bool{}
		for _, connection := range account.connections {
			for _, face := range contracts.ProtocolFacesForPresetModes(connection.preset, connection.inVocab) {
				supported[face] = true
			}
		}
		for _, face := range faces {
			if supported[face.Code] {
				return face.Code, nil
			}
		}
		return faces[0].Code, nil
	}
	if isFiveDomain(account.domain) {
		return account.domain, nil
	}
	return "", &capdomain.Failure{
		AccountID: account.id, Kind: failureCapabilityDomainInvalid,
		Detail: fmt.Sprintf("capability_domain %q 不是 chat/五域合法值", account.domain),
	}
}

// prepare 逐账户解析目标协议面、chat 行的 preset/能力集与凭据影子。失败
// 写入 account.resolveFailure（每个账户只记一条，根因优先）。授权实例行经
// resolve 递归解析来源账户，与扫描的 id 顺序无关。
func (s *planSnapshot) prepare(secret string) []capdomain.Failure {
	// 支持协议由词表内 mode 派生：先对全部 chat 行的连接做一次词表拆分，使
	// targetFaceFor 经授权实例链递归到来源时也能读到来源的拆分结果。
	for _, account := range s.accounts {
		if account.domain == contracts.DomainChat {
			s.classifyConnectionModes(account)
		}
	}
	failures := []capdomain.Failure{}
	for _, account := range s.accounts {
		if failure := s.resolve(account, secret, map[string]bool{}); failure != nil {
			failures = append(failures, *failure)
		}
	}
	sortFailures(failures)
	return failures
}

// resolve 解析单个账户并记忆结果（已解析返回 nil，已失败返回既有失败，
// 授权实例递归解析来源时每个账户只归因一次）。visiting 是当前授权实例
// 来源链上的账户 id 集（成环检测，与 targetFaceFor 共用）。
func (s *planSnapshot) resolve(account *accountState, secret string, visiting map[string]bool) *capdomain.Failure {
	if account.resolveFailure != nil {
		return account.resolveFailure
	}
	if account.resolved {
		return nil
	}
	if visiting[account.id] {
		failure := &capdomain.Failure{
			AccountID: account.id, Kind: failureInstanceCycle,
			Detail: "授权实例来源链成环",
		}
		account.resolveFailure = failure
		return failure
	}
	face, failure := s.targetFaceFor(account, visiting)
	if failure != nil {
		account.resolveFailure = failure
		return failure
	}
	account.targetFace = face
	if account.domain != contracts.DomainChat {
		// 五域行不声明连接 mode，也不改写凭据（revision 30 终态）。
		account.resolved = true
		return nil
	}
	if account.instanceSource.Valid {
		if failure := s.resolveInstance(account, secret, visiting); failure != nil {
			return failure
		}
	} else {
		preset, connectionID, presetFailure := s.resolvePreset(account)
		if presetFailure != nil {
			account.resolveFailure = presetFailure
			return presetFailure
		}
		account.preset = preset
		account.presetConnID = connectionID
		faces := contracts.ProtocolFacesForPresetDomain(preset, contracts.DomainChat)
		if len(faces) == 0 {
			failure := &capdomain.Failure{
				AccountID: account.id, Kind: failurePresetNotInRegistry,
				Detail: fmt.Sprintf("连接 preset %q 不在 registry chat 面声明表", preset),
			}
			account.resolveFailure = failure
			return failure
		}
		modes := contracts.ProtocolFaceModes(preset, face)
		if len(modes) == 0 {
			failure := &capdomain.Failure{
				AccountID: account.id, Kind: failureFaceModesEmpty,
				Detail: fmt.Sprintf("preset %q × face %q 的完整能力集为空", preset, face),
			}
			account.resolveFailure = failure
			return failure
		}
		account.targetModes = modes
		deriveProtocolSets(account)
	}
	if isEmptyCredentialsEnvelope(account.credentialsRaw) {
		account.resolved = true
		return nil
	}
	var payload map[string]any
	if err := accountcrypto.DecryptJSON(secret, account.credentialsRaw, &payload); err != nil {
		failure := &capdomain.Failure{
			AccountID: account.id, Kind: failureCredentialsDecrypt,
			Detail: "credentials_encrypted 不是合法 v1 信封或解密失败",
		}
		account.resolveFailure = failure
		return failure
	}
	account.credentials = payload
	account.shadow, account.hasShadow = payload[shadowModeKey]
	account.resolved = true
	return nil
}

// classifyConnectionModes 把账户每条连接的落库 mode 按该连接 preset 的 chat 词表
// 拆分：词表内进 inVocab（参与支持协议派生），词表外记入 foreign（Apply 删除、
// Verify 阻断）。revision 42 起连接 mode 集可以是多个协议面能力集的并集，词表
// 内的多协议面声明一律保留，不要求等于测试协议面的能力集。
func (s *planSnapshot) classifyConnectionModes(account *accountState) {
	for index := range account.connections {
		connection := &account.connections[index]
		connection.inVocab = nil
		connection.foreign = nil
		allowed := map[string]bool{}
		for _, mode := range contracts.AllowedModes(contracts.DomainChat, connection.preset) {
			allowed[mode] = true
		}
		for _, mode := range connection.modes {
			if allowed[mode] {
				connection.inVocab = append(connection.inVocab, mode)
			} else {
				connection.foreign = append(connection.foreign, mode)
			}
		}
	}
}

// deriveProtocolSets 由账户全部连接的词表内 mode 派生 mode 并集与支持协议集合
// （某个协议面只要有一个 mode 落在连接声明内即视为支持，与运行时读面同源）。
func deriveProtocolSets(account *accountState) {
	modeSet := map[string]bool{}
	faceSet := map[string]bool{}
	for _, connection := range account.connections {
		for _, mode := range connection.inVocab {
			modeSet[mode] = true
		}
		for _, face := range contracts.ProtocolFacesForPresetModes(connection.preset, connection.inVocab) {
			faceSet[face] = true
		}
	}
	account.fullModes = sortedSetItems(modeSet)
	account.supportedFaces = sortedSetItems(faceSet)
}

func sortedSetItems(set map[string]bool) []string {
	items := make([]string, 0, len(set))
	for item := range set {
		items = append(items, item)
	}
	sort.Strings(items)
	return items
}

// resolveInstance 解析 chat 域授权实例行。实例是来源账户的投影行：开通链
// （authz instance_provision）只 INSERT accounts 行——凭据占位 {}、没有本地
// 连接、health_check_connection_id 为空——运行时按来源连接与来源 mode 集入选
// （accounthealth 候选 SQL / accountidentity.EffectiveAccountIDSQL），因此实例
// 不解析本地连接。
//
// 实例的 protocol_face 与检查形态是开通时拷贝来源的快照，按设计不随来源回写
// （供应商与上游协议面重构设计 §2.3「读取」）：来源事后增删协议或更换测试协议
// 后，实例测试协议可以合法地不在来源当前支持协议集合内，不据此阻断。能力集按
// 实例自身测试协议在来源当前连接 preset 上解析；来源已无连接声明该协议时无从
// 解析，targetModes 留空，实例行的检查形态与影子不作判据。
func (s *planSnapshot) resolveInstance(account *accountState, secret string, visiting map[string]bool) *capdomain.Failure {
	source := s.byID[account.instanceSource.String]
	if source == nil {
		failure := &capdomain.Failure{
			AccountID: account.id, Kind: failureInstanceSourceMissing,
			Detail: fmt.Sprintf("授权实例来源账户 %s 不存在（含硬删除）", account.instanceSource.String),
		}
		account.resolveFailure = failure
		return failure
	}
	visiting[account.id] = true
	defer delete(visiting, account.id)
	if failure := s.resolve(source, secret, visiting); failure != nil {
		if account.resolveFailure == nil {
			account.resolveFailure = &capdomain.Failure{
				AccountID: account.id, Kind: failureInstanceSourceFailed,
				Detail: fmt.Sprintf("来源账户 %s 无法解析协议能力集（%s）", source.id, failure.Kind),
			}
		}
		return account.resolveFailure
	}
	account.preset = source.preset
	account.fullModes = slices.Clone(source.fullModes)
	account.supportedFaces = slices.Clone(source.supportedFaces)
	for _, connection := range source.connections {
		if contracts.IsDeclaredProtocolFace(connection.preset, account.targetFace) {
			account.preset = connection.preset
			account.targetModes = contracts.ProtocolFaceModes(connection.preset, account.targetFace)
			break
		}
	}
	return nil
}

// sortFailures 稳定排序失败清单（账户 ID → 分类），保证报告可回放。
func sortFailures(failures []capdomain.Failure) {
	sort.Slice(failures, func(i, j int) bool {
		if failures[i].AccountID != failures[j].AccountID {
			return failures[i].AccountID < failures[j].AccountID
		}
		return failures[i].Kind < failures[j].Kind
	})
}

// formatFailures 把失败清单拼成脱敏错误文案（账户 ID + 分类 + 原因），最多
// 展开前 20 项，其余以总数表达。
func formatFailures(stage string, failures []capdomain.Failure) error {
	const maxExpanded = 20
	parts := make([]string, 0, maxExpanded+1)
	for index, failure := range failures {
		if index >= maxExpanded {
			parts = append(parts, fmt.Sprintf("…其余 %d 项见报告", len(failures)-maxExpanded))
			break
		}
		parts = append(parts, failure.Error())
	}
	return fmt.Errorf("%s 失败清单 %d 项（零写入，修复后重跑）: %s", stage, len(failures), strings.Join(parts, "；"))
}

// protocolFaceConstraintInfo 是一条引用 protocol_face 列的 CHECK 约束。
type protocolFaceConstraintInfo struct {
	name string
	def  string
}

// protocolFaceChecks 读取 accounts 上引用 protocol_face 列的全部 CHECK 约束
// （按 pg_constraint + conkey 定位，异名/同名都覆盖）。
func protocolFaceChecks(ctx context.Context, q queryer) ([]protocolFaceConstraintInfo, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT DISTINCT c.conname, pg_get_constraintdef(c.oid)
		   FROM pg_constraint AS c
		   JOIN pg_class AS relation ON relation.oid = c.conrelid
		   JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
		   JOIN pg_attribute AS attribute
		     ON attribute.attrelid = c.conrelid AND attribute.attnum = ANY (c.conkey)
		  WHERE namespace.nspname = 'juhe_business'
		    AND relation.relname = 'accounts'
		    AND c.contype = 'c'
		    AND attribute.attname = 'protocol_face'
		  ORDER BY c.conname`)
	if err != nil {
		if isUndefinedRelationOrSchema(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("读取 accounts protocol_face CHECK 失败: %w", err)
	}
	defer rows.Close()
	checks := []protocolFaceConstraintInfo{}
	for rows.Next() {
		var check protocolFaceConstraintInfo
		if err := rows.Scan(&check.name, &check.def); err != nil {
			return nil, fmt.Errorf("读取 accounts protocol_face CHECK 行失败: %w", err)
		}
		checks = append(checks, check)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历 accounts protocol_face CHECK 失败: %w", err)
	}
	return checks, nil
}

// quotedConstraintValues 提取约束定义里的单引号字面量（PG 反解析值形如
// 'chat_completions'::text）；用于与九值词表逐值比对（拒绝顺序漂移与多余值）。
var quotedConstraintValues = regexp.MustCompile(`'([a-z_]+)'`)

func constraintFaceValues(def string) []string {
	matches := quotedConstraintValues.FindAllStringSubmatch(def, -1)
	values := make([]string, 0, len(matches))
	for _, match := range matches {
		values = append(values, match[1])
	}
	return values
}

// protocolFaceChecksConverged 判定约束形状已收敛：恰好一条具名约束且定义值
// 序列与九值词表逐值一致（fresh 与迁移库 pg_get_constraintdef 同文）。
func protocolFaceChecksConverged(checks []protocolFaceConstraintInfo) bool {
	if len(checks) != 1 || checks[0].name != ProtocolFaceConstraint {
		return false
	}
	return slices.Equal(constraintFaceValues(checks[0].def), protocolFaceValues)
}

// structuralProblems 返回结构终态偏差清单（空切片即达成）；Satisfied 与
// Verify 共用本函数，确保两处判据不漂移。表缺席（fresh 空库）视为达成。
func structuralProblems(ctx context.Context, q queryer) ([]string, error) {
	problems := []string{}
	present, err := relationPresent(ctx, q)
	if err != nil {
		return nil, err
	}
	if !present {
		return problems, nil
	}
	facePresent, faceNotNull, _, err := protocolFaceColumns(ctx, q, present)
	if err != nil {
		return nil, err
	}
	if !facePresent {
		return []string{"accounts.protocol_face 列缺失"}, nil
	}
	if !faceNotNull {
		problems = append(problems, "accounts.protocol_face 可空（NOT NULL 未施加）")
	}
	checks, err := protocolFaceChecks(ctx, q)
	if err != nil {
		return nil, err
	}
	if !protocolFaceChecksConverged(checks) {
		names := make([]string, 0, len(checks))
		for _, check := range checks {
			names = append(names, check.name)
		}
		problems = append(problems, fmt.Sprintf("accounts protocol_face CHECK 未收敛为 %s（现值: %s）",
			ProtocolFaceConstraint, strings.Join(names, ", ")))
	}
	var nullFaces int
	if err := q.QueryRowContext(ctx,
		`SELECT count(*) FROM juhe_business.accounts WHERE protocol_face IS NULL`).Scan(&nullFaces); err != nil {
		if isUndefinedRelationOrSchema(err) {
			return problems, nil
		}
		return nil, fmt.Errorf("统计 accounts.protocol_face NULL 行失败: %w", err)
	}
	if nullFaces > 0 {
		problems = append(problems, fmt.Sprintf("accounts 仍有 %d 行 protocol_face IS NULL", nullFaces))
	}
	return problems, nil
}

// Satisfied 判定终态是否已达成（ImplVersion 2 起与 Verify 同判据，升级兼容
// 与迁移账本设计 §7.4）：结构判据 + 逐账户 face/mode/凭据影子/检查形态复核
// 全部通过才视为满足——结构短路 adopt 会把影子漂移库错误收编（T301 生产
// 取证），漂移库须重跑 Apply 自愈。fresh 空库表缺席视为满足（建表即目标
// 形状）。
func Satisfied(ctx context.Context, db *sql.DB, options Options) (bool, error) {
	problems, failures, err := verifyFindings(ctx, db, options)
	if err != nil {
		return false, err
	}
	return len(problems) == 0 && len(failures) == 0, nil
}

// Preflight 只读硬校验（零写入，fail-closed）：未完成清敏的账户必须能
// 推导出合法协议面，chat 行凭据信封可解密且面能力集非空。任一失败返回错误，
// 管线在 MarkRunning 之前中止。
func Preflight(ctx context.Context, db *sql.DB, options Options) error {
	snapshot, err := loadSnapshot(ctx, db)
	if err != nil {
		return err
	}
	if !snapshot.tablePresent {
		return nil
	}
	failures := snapshot.prepare(options.Secret)
	if len(failures) > 0 {
		return formatFailures("revision 41 账户协议单选预检未通过", failures)
	}
	return nil
}

// shadowModes 把凭据影子值解码为字符串列表（JSON 解码落 []any）。
func shadowModes(value any) ([]string, bool) {
	switch typed := value.(type) {
	case []any:
		modes := make([]string, 0, len(typed))
		for _, item := range typed {
			text, ok := item.(string)
			if !ok {
				return nil, false
			}
			modes = append(modes, text)
		}
		return modes, true
	case []string:
		return slices.Clone(typed), true
	default:
		return nil, false
	}
}

// shadowWithinEnvelope 判定凭据影子是否落在合法区间（集合语义，不计顺序与
// 重复）：可解码为非空字符串列表，且 required ⊆ 影子 ⊆ declared。运行时两种
// 写法——测试协议所属连接的 mode 集、测试协议面能力集——都满足该区间；影子
// 缺少测试协议面的 mode（与测试协议不一致）或声明了账户未声明的 mode 即越界。
func shadowWithinEnvelope(value any, required, declared []string) bool {
	modes, ok := shadowModes(value)
	if !ok || len(modes) == 0 {
		return false
	}
	declaredSet := make(map[string]bool, len(declared))
	for _, mode := range declared {
		declaredSet[mode] = true
	}
	shadowSet := make(map[string]bool, len(modes))
	for _, mode := range modes {
		if !declaredSet[mode] {
			return false
		}
		shadowSet[mode] = true
	}
	for _, mode := range required {
		if !shadowSet[mode] {
			return false
		}
	}
	return true
}

// declaredModes 返回影子上界：账户（实例取来源）连接已声明的词表内 mode，
// 加上测试协议面能力集——Apply 补齐缺失的测试协议 mode 后，影子以补齐结果
// 为准判定。
func declaredModes(account *accountState) []string {
	declared := make([]string, 0, len(account.fullModes)+len(account.targetModes))
	declared = append(declared, account.fullModes...)
	declared = append(declared, account.targetModes...)
	return declared
}

// deleteForeignModes 删除账户连接上落在 preset chat 词表外的 mode 行；词表内
// 的多协议面声明原样保留（revision 42 起账户可声明多个协议面，不收窄）。
func deleteForeignModes(ctx context.Context, tx *sql.Tx, account *accountState) (int64, error) {
	var deleted int64
	for _, connection := range account.connections {
		if len(connection.foreign) == 0 {
			continue
		}
		placeholders := make([]string, len(connection.foreign))
		args := make([]any, 0, len(connection.foreign)+1)
		args = append(args, connection.id)
		for index, mode := range connection.foreign {
			placeholders[index] = fmt.Sprintf("$%d", index+2)
			args = append(args, mode)
		}
		result, err := tx.ExecContext(ctx,
			`DELETE FROM juhe_business.account_endpoint_modes
			  WHERE connection_id = $1 AND endpoint_mode IN (`+strings.Join(placeholders, ", ")+`)`, args...)
		if err != nil {
			return deleted, fmt.Errorf("删除连接 %s 词表外 endpoint mode 失败: %w", connection.id, err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return deleted, fmt.Errorf("读取 endpoint mode 删除行数失败: %w", err)
		}
		deleted += affected
	}
	return deleted, nil
}

// insertMissingModes 在解析出的 preset 连接上补齐测试协议面能力集缺失的
// mode 行（ON CONFLICT DO NOTHING 保证幂等；只增不删）。
func insertMissingModes(ctx context.Context, tx *sql.Tx, connectionID string, targetModes []string) (int64, error) {
	if connectionID == "" || len(targetModes) == 0 {
		return 0, nil
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT endpoint_mode FROM juhe_business.account_endpoint_modes WHERE connection_id = $1`, connectionID)
	if err != nil {
		if isUndefinedRelationOrSchema(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("读取连接 %s 的 endpoint mode 失败: %w", connectionID, err)
	}
	existing := map[string]bool{}
	for rows.Next() {
		var mode string
		if err := rows.Scan(&mode); err != nil {
			rows.Close()
			return 0, fmt.Errorf("读取连接 %s 的 endpoint mode 行失败: %w", connectionID, err)
		}
		existing[mode] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("遍历连接 %s 的 endpoint mode 失败: %w", connectionID, err)
	}
	rows.Close()
	var inserted int64
	for _, mode := range targetModes {
		if existing[mode] {
			continue
		}
		result, err := tx.ExecContext(ctx,
			`INSERT INTO juhe_business.account_endpoint_modes (connection_id, endpoint_mode)
			 VALUES ($1, $2) ON CONFLICT DO NOTHING`, connectionID, mode)
		if err != nil {
			return inserted, fmt.Errorf("补齐连接 %s 的 endpoint mode %s 失败: %w", connectionID, mode, err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return inserted, fmt.Errorf("读取 endpoint mode 插入行数失败: %w", err)
		}
		inserted += affected
	}
	return inserted, nil
}

// Apply 在单事务内完成 revision 41 全部数据与结构收敛，任一失败整体回滚：
//  1. 列缺失时补可空列；旧 CHECK（含四面历史约束）先于回填删除；
//  2. face 回填（授权实例继承来源；chat NULL 取已声明 mode 支持的首个声明
//     协议；五域落域名）；
//  3. chat 行 mode 词表清洗（只删词表外 mode）+ 补齐测试协议面能力集 +
//     越界凭据影子改写 + 检查形态回落（授权实例行没有本地连接，不做 mode
//     写入）；
//  4. 重建九值具名约束并 SET NOT NULL。
//
// 重复执行收敛于同一终态（已一致的行零写入）。返回报告计数。
//
// 已执行过本步骤的库不会重跑 Apply（账本 applied 且 ImplVersion 未提升）；
// 即使重跑，本实现也只做加法式修复与词表清洗，不会删除账户已声明的多协议
// 面 mode——2026-12-01 原始实现的「mode 收窄」已于 revision 42 多协议支持后
// 退役，禁止恢复。
func Apply(ctx context.Context, db *sql.DB, options Options) (Report, error) {
	report := Report{Driver: "postgres", Failures: []capdomain.Failure{}}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return report, err
	}
	defer func() { _ = tx.Rollback() }()

	present, err := relationPresent(ctx, tx)
	if err != nil {
		return report, err
	}
	if !present {
		// fresh 空库：建表 DDL 即目标形状，本步骤空跑。
		if err := tx.Commit(); err != nil {
			return report, err
		}
		return report, nil
	}
	facePresent, _, _, err := protocolFaceColumns(ctx, tx, present)
	if err != nil {
		return report, err
	}
	if !facePresent {
		if _, err := tx.ExecContext(ctx,
			`ALTER TABLE juhe_business.accounts ADD COLUMN IF NOT EXISTS protocol_face text`); err != nil {
			return report, fmt.Errorf("补 accounts.protocol_face 列失败: %w", err)
		}
	}

	snapshot, err := loadSnapshot(ctx, tx)
	if err != nil {
		return report, err
	}
	failures := snapshot.prepare(options.Secret)
	report.ScannedAccounts = len(snapshot.accounts)
	if len(failures) > 0 {
		report.Failures = failures
		return report, formatFailures("revision 41 账户协议单选 Apply 未执行", failures)
	}

	// (1) 旧 CHECK 先于 face 回填删除：pre-41 库的四面 CHECK 只允许 chat
	// 词表，五域行回填域名（video/audio/...）必须先解除旧值域。已收敛为
	// 九值具名约束的库不删除、不重建（重复执行零 DDL 写入）。
	checks, err := protocolFaceChecks(ctx, tx)
	if err != nil {
		return report, err
	}
	checksConverged := protocolFaceChecksConverged(checks)
	if !checksConverged {
		for _, check := range checks {
			if _, err := tx.ExecContext(ctx,
				`ALTER TABLE juhe_business.accounts DROP CONSTRAINT IF EXISTS `+quoteIdentifier(check.name)); err != nil {
				return report, fmt.Errorf("DROP 旧 protocol_face CHECK %s 失败: %w", check.name, err)
			}
		}
	}

	// (2) face 回填：NULL → 目标面（授权实例继承来源协议）；五域行历史脏值
	// 归一为域名。已一致的行零写入。
	for _, account := range snapshot.accounts {
		current := ""
		if account.face.Valid {
			current = account.face.String
		}
		if current == account.targetFace {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE juhe_business.accounts SET protocol_face = $1 WHERE id = $2`,
			account.targetFace, account.id); err != nil {
			return report, fmt.Errorf("回填账户 %s 的 protocol_face 失败: %w", account.id, err)
		}
		report.FacesBackfilled++
		if account.instanceSource.Valid {
			report.InstanceInherited++
		}
	}

	// (3)-(5) chat 行：mode 词表清洗与测试协议能力集补齐、越界凭据影子改写、
	// 检查形态回落。词表内的多协议面声明原样保留。授权实例行没有本地连接
	// （运行时投影到来源连接），不做 mode 写入；其实例测试协议在来源当前连接
	// 上无从解析时，检查形态与影子亦不作收敛。
	for _, account := range snapshot.accounts {
		if account.domain != contracts.DomainChat {
			continue
		}
		if !account.instanceSource.Valid {
			deleted, err := deleteForeignModes(ctx, tx, account)
			if err != nil {
				return report, err
			}
			report.ModeRowsDeleted += deleted
			inserted, err := insertMissingModes(ctx, tx, account.presetConnID, account.targetModes)
			if err != nil {
				return report, err
			}
			report.ModeRowsInserted += inserted
		}

		if len(account.targetModes) > 0 && account.hasShadow &&
			!shadowWithinEnvelope(account.shadow, account.targetModes, declaredModes(account)) {
			account.credentials[shadowModeKey] = slices.Clone(account.targetModes)
			sealed, err := accountcrypto.EncryptJSON(options.Secret, account.credentials)
			if err != nil {
				return report, fmt.Errorf("重加密账户 %s 的凭据影子失败: %w", account.id, err)
			}
			if _, err := tx.ExecContext(ctx,
				`UPDATE juhe_business.accounts SET credentials_encrypted = $1 WHERE id = $2`,
				sealed, account.id); err != nil {
				return report, fmt.Errorf("回写账户 %s 的凭据影子失败: %w", account.id, err)
			}
			report.CredentialShadowsRewritten++
		}

		if len(account.targetModes) > 0 && account.healthMode.Valid && account.healthMode.String != "" &&
			!slices.Contains(account.targetModes, account.healthMode.String) {
			sseMode := contracts.ProtocolFaceSSEMode(account.targetFace)
			if sseMode == "" {
				return report, fmt.Errorf("账户 %s 的协议面 %q 没有 SSE 检查形态", account.id, account.targetFace)
			}
			if _, err := tx.ExecContext(ctx,
				`UPDATE juhe_business.accounts SET health_check_endpoint_mode = $1 WHERE id = $2`,
				sseMode, account.id); err != nil {
				return report, fmt.Errorf("回写账户 %s 的检查形态失败: %w", account.id, err)
			}
			report.HealthCheckModesMoved++
		}
	}

	// (6) DDL：重建九值具名约束并 SET NOT NULL。旧 CHECK 已在数据段之前
	// 删除；已收敛的库零写入（重复执行 detail 计数全 0）。
	//
	// accounts 上的检查模型守卫是 DEFERRABLE INITIALLY DEFERRED 约束触发器，
	// 本事务的账户 UPDATE 会排入待触发事件；PostgreSQL 拒绝在存在 pending
	// trigger events 的表上做 ALTER TABLE（55006）。先把本事务的延后约束
	// 全部提前求值（违规即整体回滚），再由本段做结构收敛。
	if _, err := tx.ExecContext(ctx, `SET CONSTRAINTS ALL IMMEDIATE`); err != nil {
		return report, fmt.Errorf("提前求值延后约束失败: %w", err)
	}
	if !checksConverged {
		quotedValues := make([]string, len(protocolFaceValues))
		for index, value := range protocolFaceValues {
			quotedValues[index] = "'" + strings.ReplaceAll(value, "'", "''") + "'"
		}
		if _, err := tx.ExecContext(ctx,
			`ALTER TABLE juhe_business.accounts ADD CONSTRAINT `+ProtocolFaceConstraint+
				` CHECK (protocol_face IN (`+strings.Join(quotedValues, ", ")+`))`); err != nil {
			return report, fmt.Errorf("重建 %s 失败: %w", ProtocolFaceConstraint, err)
		}
		report.ConstraintRebuilt = true
	}
	_, faceNotNull, _, err := protocolFaceColumns(ctx, tx, true)
	if err != nil {
		return report, err
	}
	if !faceNotNull {
		if _, err := tx.ExecContext(ctx,
			`ALTER TABLE juhe_business.accounts ALTER COLUMN protocol_face SET NOT NULL`); err != nil {
			return report, fmt.Errorf("accounts.protocol_face SET NOT NULL 失败: %w", err)
		}
		report.NotNullSet = true
	}

	if err := tx.Commit(); err != nil {
		return report, err
	}
	return report, nil
}

// Verify 在 Satisfied 结构判据为真后做数据复核（零写入）。revision 42 起
// protocol_face 是测试协议，账户可声明多个协议面。逐账户校验：face 等于推导
// 终态（九值且与 domain 一致）；非实例 chat 行的连接 mode 全部在 preset 词表
// 内、测试协议属于账户连接派生的支持协议集合；凭据影子落在
// 「测试协议面能力集 ⊆ 影子 ⊆ 已声明 mode」区间；检查形态属于测试协议面能力
// 集。授权实例行不要求测试协议仍属于来源当前支持协议集合（开通时拷贝、按
// 设计不随来源回写），能力集按实例自身测试协议在来源当前连接 preset 上解析，
// 无从解析时跳过检查形态与影子判据。
//
// 判据必须是运行时合法写法的上界：本函数在每次升级 postflight 对全库复核，
// 任何对合法运行时状态的误判都会把发布拦在 gateway/jobs 已停写的中间态。
// verifyFindings 复核终态并归集偏差：problems 为结构/逐账户偏差摘要，
// failures 为推导失败清单，err 仅承载基础设施错误（读取失败等）。Verify 与
// Satisfied 同源消费本函数，保证 adopt 判据与 postflight 核验一致。
func verifyFindings(ctx context.Context, db *sql.DB, options Options) ([]string, []capdomain.Failure, error) {
	problems, err := structuralProblems(ctx, db)
	if err != nil {
		return nil, nil, err
	}
	if len(problems) > 0 {
		return problems, nil, nil
	}
	snapshot, err := loadSnapshot(ctx, db)
	if err != nil {
		return nil, nil, err
	}
	if !snapshot.tablePresent {
		return nil, nil, nil
	}
	failures := snapshot.prepare(options.Secret)
	report := Report{Failures: failures}
	problems = []string{}
	for _, account := range snapshot.accounts {
		if account.resolveFailure != nil {
			continue // 已在失败清单归因
		}
		current := ""
		if account.face.Valid {
			current = account.face.String
		}
		if current != account.targetFace {
			report.PendingNullFaces++
			problems = append(problems, fmt.Sprintf("账户 %s protocol_face = %q, want %q", account.id, current, account.targetFace))
			continue
		}
		if account.domain != contracts.DomainChat {
			continue
		}
		if !account.instanceSource.Valid {
			for _, connection := range account.connections {
				if len(connection.foreign) > 0 {
					report.PendingModeMismatches++
					problems = append(problems, fmt.Sprintf("账户 %s 连接 %s 残留 preset %q 词表外的 endpoint mode %v",
						account.id, connection.id, connection.preset, connection.foreign))
				}
			}
			if !slices.Contains(account.supportedFaces, account.targetFace) {
				report.PendingUnsupportedFaces++
				problems = append(problems, fmt.Sprintf("账户 %s 测试协议 %q 不在支持协议集合 %v 内",
					account.id, account.targetFace, account.supportedFaces))
				continue
			}
		}
		if len(account.targetModes) == 0 {
			continue // 实例测试协议在来源当前连接上无从解析：检查形态与影子不作判据
		}
		if account.hasShadow && !shadowWithinEnvelope(account.shadow, account.targetModes, declaredModes(account)) {
			report.PendingCredentialShadows++
			problems = append(problems, fmt.Sprintf("账户 %s 凭据 supported_endpoint_modes 影子 %v 越界（须满足测试协议面能力集 ⊆ 影子 ⊆ 已声明 mode）",
				account.id, account.shadow))
		}
		if account.healthMode.Valid && account.healthMode.String != "" &&
			!slices.Contains(account.targetModes, account.healthMode.String) {
			report.PendingHealthCheckModes++
			problems = append(problems, fmt.Sprintf("账户 %s 检查形态 %q 不属于测试协议面能力集", account.id, account.healthMode.String))
		}
	}
	return problems, failures, nil
}

// Verify 复核终态：结构 + 逐账户复核未通过时报可归因偏差（零写入，postflight
// 与 Satisfied 同判据）。
func Verify(ctx context.Context, db *sql.DB, options Options) error {
	problems, failures, err := verifyFindings(ctx, db, options)
	if err != nil {
		return err
	}
	if len(failures) > 0 {
		return formatFailures("revision 41 账户协议单选核验未通过", failures)
	}
	if len(problems) > 0 {
		const maxExpanded = 20
		total := len(problems)
		if total > maxExpanded {
			problems = append(problems[:maxExpanded], fmt.Sprintf("…其余 %d 项", total-maxExpanded))
		}
		return fmt.Errorf("revision 41 账户协议单选核验未通过（失败 %d 项）：%s", total, strings.Join(problems, "；"))
	}
	return nil
}
