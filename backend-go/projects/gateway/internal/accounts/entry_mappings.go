package accounts

// 账户入口映射写路径支撑（自定义模型与模型映射设计 §6，v27 目标形态）：
// account_entry_mappings 只承载「客户端名 + 源协议族 → 支持项 + 目标协议族」
// 的一跳改名。本切片维护映射写入的共享词表与解析原语（唯一可变注册表——矩阵
// 演化只改本处，golden 同步四方）：
//
//  1. 目标连接按账户唯一启用连接解析（连接 ID 永不由客户端提交，§8）；
//  2. 目标支持项按名字在本事务最终支持项集合中解析 target_supported_model_id
//     （supported_models.go）；
//  3. §6.2 10 pair family 矩阵 + 文本族连接 mode 门（五域走 capability_domain
//     门）。
//
// 任一步失败返回 ValidationError（400 族），不静默跳过、不造兼容层。目录身份
// 解析（resolveEntryModelRow）已随目录断言退役拆除（P2b2，目录不是门禁 §3）。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
)

// isProtocolEquivalentEntryMappingFamily 是 §6.2 10 pair 矩阵的协议等价判定：
// 同族改名（六个文本/媒体族 + images/embeddings/rerank 三个独立域），或 Gemini
// stream_generate_content→generate_content 流式归一。2026-11-07 跨协议模型映射
// 退役（responses→chat_completions bridge 删除）后，矩阵内全部 pair 都满足该
// 判定；矩阵外 pair 一律中文 400。运行时投影是
// gatewayopenai.isOpenAIModelMappingRuntimeConversionSupported，两者由
// testdata/entry_mapping_pairs.json golden 断言锁定一致。
func isProtocolEquivalentEntryMappingFamily(source, target string) bool {
	return source == target ||
		(source == "stream_generate_content" && target == "generate_content")
}

// entryMappingPairTargetModes 是账号模型别名允许的 10 个 (source, target) pair
// 及其全部可执行 target mode 形态（写侧 mode 门的输入，自定义模型与模型映射
// 设计 §6.2）。协议等价映射（同族改名 + Gemini stream 归一）之外的方向全部
// 退役，矩阵外的 pair 一律拒绝。2026-11-26 起 images/embeddings/rerank 三个
// 独立域同族改名入矩阵；video/tts/images/embeddings/rerank 属五域——mode 门
// 由 capability_domain 门替代（见 validateEntryMappingFamilyLinkage），
// targetModes 仅作该 pair 可执行形态的文档投影与 golden 对齐。
var entryMappingPairTargetModes = map[string][]string{
	"chat_completions\x00chat_completions": {"chat_json", "chat_sse"},
	// responses→responses 是同族改名映射（Responses 原生上游的客户端模型
	// 别名），不是跨协议 bridge；写侧矩阵曾漏该项导致此类映射保存恒 400
	// （BUG-0342，2026-11-02 修复）。
	"responses\x00responses":                      {"responses_json", "responses_sse"},
	"messages\x00messages":                        {"messages_json", "messages_sse"},
	"generate_content\x00generate_content":        {"generate_content_json"},
	"stream_generate_content\x00generate_content": {"generate_content_sse"},
	// 五域同族改名 pair（mode 门退役，capability_domain 门适用）。
	"video_generation\x00video_generation": {"video_create", "video_get", "video_content", "video_cancel"},
	"tts\x00tts":                           {"audio_speech"},
	"images\x00images":                     {"images_json"},
	"embeddings\x00embeddings":             {"embeddings_json"},
	"rerank\x00rerank":                     {"rerank_json"},
}

// validateEntryMappingFamilyLinkage 校验一条映射的 family pair 与目标连接能力
// （自定义模型与模型映射设计 §6.2）：矩阵外 pair 拒绝；文本族
// （chat_completions/responses/messages/generate_content/stream_generate_content）
// 要求目标连接启用目标 family 对应的至少一个可执行 endpoint mode；五域族
// （video_generation/tts/images/embeddings/rerank）不做 mode 门，改由调用方
// 校验账户 capability_domain 等于目标 family 对应域。
//
// 失败文案一律中文：kernel localize 对不含 CJK 的 400 文案会改写为状态默认
// 「请求参数无效」，英文原文从响应侧不可见（BUG-0337 已定的可归因口径）。
func validateEntryMappingFamilyLinkage(sourceFamily, targetFamily string, connectionModes []string) error {
	pairModes, ok := entryMappingPairTargetModes[sourceFamily+"\x00"+targetFamily]
	if !ok {
		// 矩阵外 pair 与协议矩阵门（assertAccountModelMappingProtocolAllowed）
		// 共用同一可归因文案：中文 + 点名两端族，过 kernel localize 直达用户。
		return &ValidationError{Message: unsupportedProtocolConversionMessage(sourceFamily, targetFamily)}
	}
	// 五域族：账户不持有 endpoint mode 声明（2026-11-21 五域退役），mode 门
	// 退役；能力域一致性由调用方 validateAndResolveModelMappings 校验。
	if isMediaMappingFamilySource(sourceFamily) {
		return nil
	}
	connectionSet := entryModeSet(connectionModes)
	for _, mode := range pairModes {
		if connectionSet[mode] {
			return nil
		}
	}
	return &ValidationError{Message: fmt.Sprintf("账号模型别名目标协议 %s 没有可执行的上游形态：目标连接未启用 %s 中任何形态，请先在连接 endpointModes 中启用",
		accountModelMappingEndpointFamilyLabel(targetFamily), strings.Join(pairModes, "/"))}
}

func entryModeSet(values []string) map[string]bool {
	set := make(map[string]bool, len(values))
	for _, value := range values {
		set[value] = true
	}
	return set
}

// resolveEntryConnectionID 按 (账户, preset) 解析 enabled 连接行（§8：preset
// 是账户内自然键）。未知或停用的显式 preset 按显式 400 拒绝；缺省（空）preset
// 回退为该账户唯一的启用连接——B1 断点批前全部连接行的 preset 均为空串，空
// preset 恰好隐式命中（单连接隐式默认的历史行为）；B1 后连接行都携带真实
// preset，隐式命中断裂为恒错。前端账户编辑对话框不暴露连接维度（单连接隐式
// UI），空 preset 回退恢复该 UX；账户有多个启用连接时无法无歧义默认，按映射
// 目标解析失败拒绝并列出候选（中文文案过 localize 直达用户）。
func (s *Store) resolveEntryConnectionID(ctx context.Context, q queryer, accountID, preset string) (string, error) {
	preset = strings.TrimSpace(preset)
	if preset == "" {
		rows, err := q.QueryContext(ctx, s.bind(`SELECT id, COALESCE(connection_preset_code,'') FROM `+s.table("account_connections")+`
			WHERE account_id = ? AND enabled = 1 ORDER BY connection_preset_code, id`), accountID)
		if err != nil {
			return "", err
		}
		defer rows.Close()
		type enabledConnection struct {
			ID     string
			Preset string
		}
		connections := []enabledConnection{}
		for rows.Next() {
			var connection enabledConnection
			if err := rows.Scan(&connection.ID, &connection.Preset); err != nil {
				return "", err
			}
			connections = append(connections, connection)
		}
		if err := rows.Err(); err != nil {
			return "", err
		}
		switch len(connections) {
		case 1:
			return connections[0].ID, nil
		case 0:
			return "", &ValidationError{Message: "账号模型别名未配置上游连接：账户没有启用的上游连接，无法解析映射目标连接"}
		default:
			candidates := make([]string, 0, len(connections))
			for _, connection := range connections {
				candidates = append(candidates, connection.Preset)
			}
			return "", &ValidationError{Message: "账号模型别名必须指向账户唯一的启用连接：账户当前有多个启用的上游连接（候选：" + strings.Join(candidates, "、") + "），请只保留一个启用连接后再保存映射"}
		}
	}
	var connectionID string
	err := q.QueryRowContext(ctx, s.bind(`SELECT id FROM `+s.table("account_connections")+`
		WHERE account_id = ? AND connection_preset_code = ? AND enabled = 1`), accountID, preset).Scan(&connectionID)
	if err != nil {
		return "", &ValidationError{Message: fmt.Sprintf("上游连接预设 %q 不存在或未启用，请检查账号连接配置", preset)}
	}
	return connectionID, nil
}

// mappingTargetProtocolFamily 把模型映射目标端点族映射为连接协议族：
// chat_completions / responses → openai，messages → anthropic，
// generate_content / stream_generate_content → gemini；五域媒体族恒走账户唯一
// 的 OpenAI 兼容连接（返回空串，调用方按「任一启用连接」解析）。
func mappingTargetProtocolFamily(family string) string {
	switch family {
	case mappingFamilyChatCompletions, mappingFamilyResponses:
		return contracts.ProtocolFamilyOpenAI
	case mappingFamilyMessages:
		return contracts.ProtocolFamilyAnthropic
	case mappingFamilyGenerateContent, mappingFamilyStreamGenerateContent:
		return contracts.ProtocolFamilyGemini
	default:
		return ""
	}
}

// resolveEntryConnectionIDForMappingFamily 按映射目标协议族解析账户连接：
// 通用中转多协议账户每族一条连接，映射必须指向与目标族一致的连接；五域
// （family 空串）取任一启用连接。找不到返回显式 400，不做隐式回落。
func (s *Store) resolveEntryConnectionIDForMappingFamily(ctx context.Context, q queryer, accountID, family string) (string, error) {
	rows, err := q.QueryContext(ctx, s.bind(`SELECT id, COALESCE(connection_preset_code,'') FROM `+s.table("account_connections")+`
		WHERE account_id = ? AND enabled = 1 ORDER BY id`), accountID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	type enabledConnection struct {
		id     string
		preset string
	}
	connections := []enabledConnection{}
	for rows.Next() {
		var connection enabledConnection
		if err := rows.Scan(&connection.id, &connection.preset); err != nil {
			return "", err
		}
		connections = append(connections, connection)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	desired := mappingTargetProtocolFamily(family)
	if desired == "" {
		if len(connections) == 1 {
			return connections[0].id, nil
		}
		if len(connections) == 0 {
			return "", &ValidationError{Message: "账号模型别名未配置上游连接：账户没有启用的上游连接，无法解析映射目标连接"}
		}
		return "", &ValidationError{Message: "账号模型别名必须指向账户唯一的启用连接：账户当前有多个启用的上游连接，请只保留一个启用连接后再保存映射"}
	}
	for _, connection := range connections {
		if family, ok := contracts.ProtocolFamilyForPreset(connection.preset); ok && family == desired {
			return connection.id, nil
		}
	}
	return "", &ValidationError{Message: fmt.Sprintf("账号模型别名目标协议 %s 没有匹配的上游连接：请先为该协议族启用连接",
		accountModelMappingEndpointFamilyLabel(family))}
}

// entryConnectionEndpointModes 读目标连接的 account_endpoint_modes 实际集合
// （§5.3 联动校验的连接侧输入）。
func (s *Store) entryConnectionEndpointModes(ctx context.Context, q queryer, connectionID string) ([]string, error) {
	rows, err := q.QueryContext(ctx, s.bind(`SELECT endpoint_mode FROM `+s.table("account_endpoint_modes")+` WHERE connection_id = ? ORDER BY endpoint_mode`), connectionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var modes []string
	for rows.Next() {
		var mode string
		if err := rows.Scan(&mode); err != nil {
			return nil, err
		}
		modes = append(modes, mode)
	}
	return modes, rows.Err()
}

// entryModelEndpointModes 已随 v27 写路径重构删除（自定义模型与模型映射设计
// §5/§6）：支持项不再携带目录模型 modes，映射/检查模型的 mode 门改由目标连接
// endpoint modes 单边承载。

// resolveEntryMappingTargets 已随 v27 支持项/映射写路径重构删除（自定义模型与
// 模型映射设计 §6，2026-11-26）：映射 target 改按本账户最终支持项名字解析
// target_supported_model_id（supported_models.go validateAndResolveModelMappings
// + syncAccountEntryMappings），family mode 门改为连接侧单边（五域走
// capability_domain 门）。

// entryMappingRowID 按 (账户, source_model, source_endpoint_family) 生成确定性
// 行 ID（与 account_tags 同款 sha256 截断先例；UNIQUE 约束保证同键唯一）。
func entryMappingRowID(accountID, sourceModel, sourceFamily string) string {
	summary := sha256.Sum256([]byte(accountID + "\x00" + sourceModel + "\x00" + sourceFamily))
	return "entmap-" + hex.EncodeToString(summary[:12])
}
