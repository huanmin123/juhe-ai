package accounts

// 账户连接行写入面（供应商与上游协议面重构设计 §2.1/§8，B1 断点批）：
// 创建/克隆/导入汇入的连接集合校验与 account_connections /
// account_endpoint_modes 写入、health-check 三字段事务闭环。解析与校验只读
// backend-go/shared/contracts 的 connector registry（IsAllowedConnectorCombo /
// AllowedModes / URL 契约），不维护第二份允许集合。
//
// 写入序契约（§2.1 复合外键 + 事务闭环）：accounts（health 三字段暂 NULL）→
// account_connections（确定性行 ID，风格对齐 entryMappingRowID）→
// account_endpoint_modes → account_supported_models → account_entry_mappings
// （此时连接行已可解析，修复 mapping_target_unsupported 断点）→ UPDATE
// accounts 补 health 三字段 → 提交前校验三字段非 NULL。

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
	capabilitydomain "github.com/huanminabc/juhe-ai/backend-go-platform/capabilitydomain"
)

// resolvedConnection 是校验后的单行连接事实：registry surface（纯媒体为空串，
// 落 SQL NULL）、校验过的 base_url 与 endpoint modes、显式 enabled，以及账户
// 协议 protocolFace（chat 域 = 所选协议面，五域 = 域名；恒非空，直接落
// accounts.protocol_face）。
type resolvedConnection struct {
	preset       string
	surface      string
	baseURL      string
	modes        []string
	enabled      bool
	protocolFace string
}

// connectorComboSurface 返回 (driver, preset, domain) 在 registry 的协议面
// （纯媒体为空串）；未注册组合 ok=false。
func connectorComboSurface(driver, preset, domain string) (string, bool) {
	for _, combo := range contracts.AllowedConnectorCombos() {
		if combo.Driver == driver && combo.Preset == preset && combo.Domain == domain {
			return combo.Surface, true
		}
	}
	return "", false
}

// resolveProtocolFamily 解析协议族单选：显式值必须是该 driver×domain 的注册
// 组合；空串优先取 vendor 的新建默认连接 preset 的协议族（DeepSeek / GLM /
// Moonshot 的 Anthropic 档在注册顺序中先于 OpenAI 档，不能按字典序猜），
// 默认 preset 不支持该域时再回落该 driver×domain 的首个注册族。
func resolveProtocolFamily(driver, domain, requested string) (string, error) {
	family := strings.ToLower(strings.TrimSpace(requested))
	if family == "" {
		if defaultPreset := contracts.DefaultProtocolProfileForVendor(driver); defaultPreset != "" {
			if defaultFamily, ok := contracts.ProtocolFamilyForPreset(defaultPreset); ok &&
				contracts.IsAllowedProtocolFamily(driver, domain, defaultFamily) {
				return defaultFamily, nil
			}
		}
		families := contracts.ProtocolFamiliesForDriverDomain(driver, domain)
		if len(families) == 0 {
			return "", accountscore.CapabilityDomainUnsupportedError(driver, domain)
		}
		return families[0], nil
	}
	if !contracts.IsAllowedProtocolFamily(driver, domain, family) {
		return "", &ValidationError{Message: "协议无效：" + family}
	}
	return family, nil
}

// resolveCreateConnection 由 (driver, domain, protocolFamily, protocolFace,
// baseUrl) 派生账户唯一连接：preset 来自 registry 唯一索引；baseUrl 缺省回退
// preset 默认值并走连接域 URL 契约校验。一个账户只有一条上游连接，多 API Key
// 放在凭据 JSON 中。
//
// 协议（2026-12-01 用户裁决：一个账户恰好一个协议，无「全部面」）：
//   - chat 域 protocolFace 提交时先映射协议族（messages→anthropic、
//     generate_content→gemini、chat_completions/responses→openai）再走同一唯一
//     preset 解析；面不在词表、显式 protocolFamily 与面映射结果不一致、该
//     driver×domain 无此协议族、面不属于该 preset 声明面，统一 400「协议无效」；
//   - chat 域 protocolFace 缺省时协议 = 解析后 preset 的首个声明面（多面档案
//     即 Chat Completions，单面档案即该面）——与存量迁移（revision 41）、创建
//     表单默认选中同一规则，账户恒落单面；管理面只被自带前端消费（前端恒显式
//     提交），公开 API 缺省同样取首个声明协议（只提交协议时按协议反推协议
//     族），导入强制必填；
//   - mode 集恒为所选协议的完整能力集（contracts.ProtocolFaceModes：单面档案
//     保留同协议附属能力）；
//   - 五域协议由能力域唯一决定（protocolFace = 域名），入参面只接受空或等于
//     域名；modes 恒空（声明面退役）。
func resolveCreateConnection(domain, driver, protocolFamily, protocolFace, baseURL string) (resolvedConnection, error) {
	family := strings.ToLower(strings.TrimSpace(protocolFamily))
	face := strings.ToLower(strings.TrimSpace(protocolFace))
	if domain == contracts.DomainChat {
		if face != "" {
			faceFamily := contracts.ProtocolFamilyForFace(face)
			if faceFamily == "" || (family != "" && family != faceFamily) {
				return resolvedConnection{}, &ValidationError{Message: "协议无效"}
			}
			// 协议族不存在于该 driver×domain 时没有可校验声明面的 preset，同样按
			// 协议无效拒绝。
			if !contracts.IsAllowedProtocolFamily(driver, domain, faceFamily) {
				return resolvedConnection{}, &ValidationError{Message: "协议无效"}
			}
			family = faceFamily
		}
	} else {
		if face != "" && face != domain {
			return resolvedConnection{}, &ValidationError{Message: "协议无效"}
		}
		face = domain
	}
	family, err := resolveProtocolFamily(driver, domain, family)
	if err != nil {
		return resolvedConnection{}, err
	}
	preset, ok := contracts.PresetForDriverDomainFamily(driver, domain, family)
	if !ok {
		return resolvedConnection{}, &ValidationError{Message: "协议无效：" + family}
	}
	if domain == contracts.DomainChat {
		if face == "" {
			declared := contracts.ProtocolFacesForPresetDomain(preset, domain)
			if len(declared) == 0 {
				return resolvedConnection{}, &ValidationError{Message: "协议无效：" + family}
			}
			face = declared[0].Code
		} else if !contracts.IsDeclaredProtocolFace(preset, face) {
			return resolvedConnection{}, &ValidationError{Message: "协议无效"}
		}
	}
	surface, _ := connectorComboSurface(driver, preset, domain)
	var modes []string
	if !accountscore.EndpointModesDeclarationRetired(domain) {
		// chat 域：所选协议的完整能力集（面决定路由，init 已校验其为该 preset
		// AllowedModes 的子集，不在此维护第二份收窄表）。
		modes = contracts.ProtocolFaceModes(preset, face)
		if len(modes) == 0 {
			return resolvedConnection{}, accountscore.CapabilityDomainUnsupportedError(driver, domain)
		}
	}
	trimmedBaseURL := strings.TrimSpace(baseURL)
	if trimmedBaseURL == "" {
		trimmedBaseURL = strings.TrimSpace(contracts.PresetDefaultBaseURL(preset))
	}
	templates, ok := connectionURLContract(driver, preset, domain)
	if !ok {
		return resolvedConnection{}, &ValidationError{Message: "connection_capability_unsupported: 连接预设 " + preset + " 缺少 registry URL 契约"}
	}
	if err := validateConnectionBaseURL(templates, trimmedBaseURL); err != nil {
		return resolvedConnection{}, err
	}
	return resolvedConnection{preset: preset, surface: surface, baseURL: trimmedBaseURL, modes: modes, enabled: true, protocolFace: face}, nil
}

// accountConnectionFact 是克隆读取的账户唯一连接事实；protocolFace 是源账户
// 的协议列（恒非空：chat 域为所选协议面，五域为域名；克隆载荷缺省 face 时
// 继承）。
type accountConnectionFact struct {
	preset       string
	baseURL      string
	enabled      bool
	protocolFace string
}

// updateAccountConnectionBaseURL 是 PATCH 连接维度唯一可变字段：协议（preset）
// 不可变，只允许改 Base URL；连接行缺失或非唯一即显式失败。
func (s *Store) updateAccountConnectionBaseURL(ctx context.Context, q queryer, accountID, baseURL string, nowISO string) error {
	result, err := q.ExecContext(ctx, s.bind(`UPDATE `+s.table("account_connections")+`
		SET base_url = ?, updated_at = ? WHERE account_id = ?`), strings.TrimSpace(baseURL), nowISO, accountID)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return &ValidationError{Message: fmt.Sprintf("连接行更新失败：账户 %s 连接行数 %d ≠ 1", accountID, affected)}
	}
	return nil
}

// connectionRowID 按 (账户, preset) 生成确定性行 ID（entryMappingRowID 同款
// sha256 截断先例；(account_id, connection_preset_code) 唯一约束保证同键唯一，
// §8：连接 ID 永不由客户端提交）。
func connectionRowID(accountID, preset string) string {
	summary := sha256.Sum256([]byte(accountID + "\x00" + preset))
	return "conn-" + hex.EncodeToString(summary[:12])
}

// insertAccountConnections 写 account_connections + account_endpoint_modes
// （§2.1 写入序第二、三步；调用方事务内 accounts 行已存在）。protocol_surface_code
// 纯媒体连接落 SQL NULL（registry surface 空串）。
func insertAccountConnections(ctx context.Context, q queryer, s *Store, accountID string, connections []resolvedConnection, nowISO string) error {
	for _, connection := range connections {
		surface := sql.NullString{}
		if connection.surface != "" {
			surface = sql.NullString{String: connection.surface, Valid: true}
		}
		if _, err := q.ExecContext(ctx, s.bind(`INSERT INTO `+s.table("account_connections")+`
			(id, account_id, connection_preset_code, protocol_surface_code, base_url, enabled, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`),
			connectionRowID(accountID, connection.preset), accountID, connection.preset, surface,
			connection.baseURL, boolInt(connection.enabled), nowISO, nowISO); err != nil {
			return err
		}
		for _, mode := range connection.modes {
			if _, err := q.ExecContext(ctx, s.bind(`INSERT INTO `+s.table("account_endpoint_modes")+`
				(connection_id, endpoint_mode) VALUES (?, ?)`),
				connectionRowID(accountID, connection.preset), mode); err != nil {
				return err
			}
		}
	}
	return nil
}

// loadAccountConnectionFact 读取一个已存在账户的唯一连接事实（克隆综合）与
// 协议列（accounts.protocol_face，恒非空）。源账户没有连接行时返回显式错误
// （不做跨形态兼容层）。
func (s *Store) loadAccountConnectionFact(ctx context.Context, q queryer, accountID string) (accountConnectionFact, error) {
	var fact accountConnectionFact
	var enabled int64
	err := q.QueryRowContext(ctx, s.bind(`SELECT account_connections.connection_preset_code,
			account_connections.base_url, account_connections.enabled, COALESCE(accounts.protocol_face, '')
		FROM `+s.table("account_connections")+` account_connections
		INNER JOIN `+s.table("accounts")+` accounts ON accounts.id = account_connections.account_id
		WHERE account_connections.account_id = ?
		ORDER BY account_connections.connection_preset_code
		LIMIT 1`), accountID).
		Scan(&fact.preset, &fact.baseURL, &enabled, &fact.protocolFace)
	if errors.Is(err, sql.ErrNoRows) {
		return accountConnectionFact{}, &ValidationError{Message: "克隆源账户没有连接行，无法克隆：" + accountID}
	}
	if err != nil {
		return accountConnectionFact{}, err
	}
	fact.enabled = enabled == 1
	return fact, nil
}

// removedConnection 是整替换中待删除的存量连接（删除动作推迟到映射整替换之后
// 终裁，支持 §2.1「同事务改指向其他连接」）。
type removedConnection struct {
	id     string
	preset string
}

// beginAccountConnectionsReplacement 是 §8 整替换的第一阶段（先于映射写入）：
// 保留仍存在 preset 的 DB id（base_url/enabled/modes 差异就地更新）、新 preset
// 服务端生成 id、登记待删除 preset（不执行删除）。禁用连接时引用它的 enabled
// 映射在同一事务内禁用（§5.1，disabled mapping 保留）。返回（待删除集合，
// 是否存在实际变化）。
func (s *Store) beginAccountConnectionsReplacement(ctx context.Context, q queryer, accountID string, resolved []resolvedConnection, nowISO string) ([]removedConnection, bool, error) {
	type existingRow struct {
		id      string
		baseURL string
		enabled int64
	}
	existingRows, err := q.QueryContext(ctx, s.bind(`SELECT id, connection_preset_code, base_url, enabled
		FROM `+s.table("account_connections")+` WHERE account_id = ? ORDER BY id`), accountID)
	if err != nil {
		return nil, false, err
	}
	existing := map[string]existingRow{}
	for existingRows.Next() {
		var row existingRow
		var preset string
		if err := existingRows.Scan(&row.id, &preset, &row.baseURL, &row.enabled); err != nil {
			existingRows.Close()
			return nil, false, err
		}
		existing[preset] = row
	}
	if err := existingRows.Err(); err != nil {
		return nil, false, err
	}
	existingRows.Close()
	// 现有 modes（按 connection id）。
	modeRows, err := q.QueryContext(ctx, s.bind(`SELECT account_endpoint_modes.connection_id, account_endpoint_modes.endpoint_mode
		FROM `+s.table("account_endpoint_modes")+` account_endpoint_modes
		INNER JOIN `+s.table("account_connections")+` account_connections
			ON account_connections.id = account_endpoint_modes.connection_id
		WHERE account_connections.account_id = ?`), accountID)
	if err != nil {
		return nil, false, err
	}
	modesByConnection := map[string]map[string]bool{}
	for modeRows.Next() {
		var connectionID, mode string
		if err := modeRows.Scan(&connectionID, &mode); err != nil {
			modeRows.Close()
			return nil, false, err
		}
		if modesByConnection[connectionID] == nil {
			modesByConnection[connectionID] = map[string]bool{}
		}
		modesByConnection[connectionID][mode] = true
	}
	if err := modeRows.Err(); err != nil {
		return nil, false, err
	}
	modeRows.Close()

	changed := false
	incoming := map[string]bool{}
	removed := []removedConnection{}
	for _, connection := range resolved {
		incoming[connection.preset] = true
		row, ok := existing[connection.preset]
		if !ok {
			if err := insertAccountConnections(ctx, q, s, accountID, []resolvedConnection{connection}, nowISO); err != nil {
				return nil, false, err
			}
			changed = true
			continue
		}
		nextModes := map[string]bool{}
		for _, mode := range connection.modes {
			nextModes[mode] = true
		}
		sameModes := len(nextModes) == len(modesByConnection[row.id])
		if sameModes {
			for mode := range nextModes {
				if !modesByConnection[row.id][mode] {
					sameModes = false
					break
				}
			}
		}
		nextEnabled := int64(boolInt(connection.enabled))
		if connection.baseURL != row.baseURL || nextEnabled != row.enabled || !sameModes {
			if _, err := q.ExecContext(ctx, s.bind(`UPDATE `+s.table("account_connections")+`
				SET base_url = ?, enabled = ?, updated_at = ? WHERE id = ?`),
				connection.baseURL, nextEnabled, nowISO, row.id); err != nil {
				return nil, false, err
			}
			changed = true
		}
		if !sameModes {
			if _, err := q.ExecContext(ctx, s.bind(`DELETE FROM `+s.table("account_endpoint_modes")+` WHERE connection_id = ?`), row.id); err != nil {
				return nil, false, err
			}
			for _, mode := range connection.modes {
				if _, err := q.ExecContext(ctx, s.bind(`INSERT INTO `+s.table("account_endpoint_modes")+`
					(connection_id, endpoint_mode) VALUES (?, ?)`), row.id, mode); err != nil {
					return nil, false, err
				}
			}
		}
		// §5.1：禁用连接时引用它的 enabled 映射同事务禁用（disabled 保留）。
		if row.enabled == 1 && nextEnabled == 0 {
			if _, err := q.ExecContext(ctx, s.bind(`UPDATE `+s.table("account_entry_mappings")+`
				SET enabled = 0, updated_at = ? WHERE target_connection_id = ? AND enabled = 1`), nowISO, row.id); err != nil {
				return nil, false, err
			}
		}
	}
	for preset, row := range existing {
		if !incoming[preset] {
			removed = append(removed, removedConnection{id: row.id, preset: preset})
		}
	}
	return removed, changed, nil
}

// finishAccountConnectionsReplacement 是 §8 整替换的第二阶段（映射整替换之后）：
// 待删除连接若仍被入口映射引用（enabled/disabled 均算，§2.1 RESTRICT）返回
// connection_mapping_conflict；仍被 health-check 引用且载荷未把它改选到其他
// preset 时返回 health_check_connection_conflict；否则删除（modes 随
// ON DELETE CASCADE）。
func (s *Store) finishAccountConnectionsReplacement(ctx context.Context, q queryer, accountID string, removed []removedConnection, healthKeepPreset string) error {
	for _, row := range removed {
		var mappingCount int64
		if err := q.QueryRowContext(ctx, s.bind(`SELECT COUNT(*) FROM `+s.table("account_entry_mappings")+`
			WHERE target_connection_id = ?`), row.id).Scan(&mappingCount); err != nil {
			return err
		}
		if mappingCount > 0 {
			return &ValidationError{Message: fmt.Sprintf("connection_mapping_conflict: 连接预设 %s 仍被 %d 条入口映射引用，必须先删除或改指向其他连接", row.preset, mappingCount)}
		}
		var healthReferences int64
		if err := q.QueryRowContext(ctx, s.bind(`SELECT COUNT(*) FROM `+s.table("accounts")+`
			WHERE id = ? AND health_check_connection_id = ?`), accountID, row.id).Scan(&healthReferences); err != nil {
			return err
		}
		if healthReferences > 0 && row.preset != healthKeepPreset {
			return &ValidationError{Message: fmt.Sprintf("health_check_connection_conflict: 连接预设 %s 仍是健康检查连接，必须先改选完整三字段", row.preset)}
		}
		if _, err := q.ExecContext(ctx, s.bind(`DELETE FROM `+s.table("account_connections")+` WHERE id = ?`), row.id); err != nil {
			return err
		}
	}
	return nil
}

// finalizeAccountHealthCheckTrio 解析并落 health-check 三字段（§2.1 写入序
// 收尾 + 自定义模型与模型映射设计 §5.4 事务序第三步）：preset 必须解析到本账户
// 一行 enabled 连接（health_check_connection_conflict 语义）；检查模型名字必须
// 解析到本账户 match_mode=exact 支持项（复合外键引用目标），mode 必须在该连接
// 已启用 mode 内；同一 UPDATE 写入三字段并在提交前读回校验非 NULL（§9 事务级
// 校验硬规则）。connectionTest=true 时检查字段仅为记录值（连接测试不调用模型），
// 跳过「检查形态是真实对话生成形态」的约束，其余归属校验保持。
// 五域声明面退役（2026-11-21 五域退役设计 §3/§5）：五域连接行无 modes，
// 「检查形态属于连接已启用 mode」的成员校验按域跳过——检查形态按域默认落值
// （DefaultHealthCheckEndpointModeForDomain），只是记录值。
func (s *Store) finalizeAccountHealthCheckTrio(ctx context.Context, q queryer, accountID, preset, mode, checkModel string, connectionTest bool, capabilityDomain string) error {
	var connectionID string
	err := q.QueryRowContext(ctx, s.bind(`SELECT id FROM `+s.table("account_connections")+`
		WHERE account_id = ? AND connection_preset_code = ? AND enabled = 1`), accountID, preset).Scan(&connectionID)
	if err != nil {
		return &ValidationError{Message: fmt.Sprintf("health_check_connection_conflict: connection preset %q resolves to no enabled account connection", preset)}
	}
	checkModelID, err := s.resolveHealthCheckSupportModelID(ctx, q, accountID, checkModel)
	if err != nil {
		return err
	}
	if !accountscore.EndpointModesDeclarationRetired(capabilityDomain) {
		connectionModes, err := s.entryConnectionEndpointModes(ctx, q, connectionID)
		if err != nil {
			return err
		}
		if !entryModeSet(connectionModes)[mode] {
			return &ValidationError{Message: fmt.Sprintf("health_check_connection_conflict: 检查形态 %s 不在该连接已启用 mode 内", mode)}
		}
	}
	// 模型测试账户的检查形态必须是真实对话生成形态（设计 §“测试方式分层”）：
	// 否则 J1 不会按该形态派发，连通性通道又因账户含生成形态而排除，形成
	// 两条自动检查通道都不选的账户。
	if err := validateModelTestHealthEndpointMode(mode, connectionTest); err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, s.bind(`UPDATE `+s.table("accounts")+` SET
		health_check_connection_id = ?, health_check_endpoint_mode = ?, health_check_supported_model_id = ?
		WHERE id = ?`), connectionID, mode, checkModelID, accountID); err != nil {
		return err
	}
	// 提交前事务级校验（§9 硬规则）：三字段必须全部非 NULL/非空。
	var writtenConnectionID, writtenMode, writtenModel sql.NullString
	if err := q.QueryRowContext(ctx, s.bind(`SELECT health_check_connection_id, health_check_endpoint_mode, health_check_supported_model_id
		FROM `+s.table("accounts")+` WHERE id = ?`), accountID).Scan(&writtenConnectionID, &writtenMode, &writtenModel); err != nil {
		return err
	}
	if !writtenConnectionID.Valid || strings.TrimSpace(writtenConnectionID.String) == "" ||
		!writtenMode.Valid || strings.TrimSpace(writtenMode.String) == "" ||
		!writtenModel.Valid || strings.TrimSpace(writtenModel.String) == "" {
		return &ValidationError{Message: "health_check_connection_conflict: 健康检查三字段未完整落库"}
	}
	return nil
}

// validateModelTestHealthEndpointMode 约束模型测试账户的检查形态必须属于
// 10 个真实对话生成形态（设计 §“测试方式分层”）；连接测试账户的检查形态
// 只是记录值，不受此约束。
func validateModelTestHealthEndpointMode(mode string, connectionTest bool) error {
	if connectionTest || capabilitydomain.IsModelTestEndpointMode(mode) {
		return nil
	}
	return &ValidationError{Message: fmt.Sprintf("health_check_connection_conflict: 模型测试账户检查形态 %s 必须是真实对话生成形态", mode)}
}
