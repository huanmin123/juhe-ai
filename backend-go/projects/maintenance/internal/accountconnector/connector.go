// Package accountconnector 承载 revision 37 账户连接器/自由模型名迁移
// （PLAN-20261125T134956381Z §5.3、自定义模型与模型映射设计 §13）。
//
// 职责三分：
//
//   - DryRun：只读扫描旧形状（account_supported_models(model_id)、
//     account_entry_mappings(target_model_id)、accounts.health_check_model），
//     产出差异清单与 JSON manifest 模板；连续两次运行结果一致（稳定排序 +
//     稳定哈希，哈希只覆盖阻塞型差异键）。
//   - Apply：单事务九步（八步交换 + 存量形状收敛，计划 §5.3 步骤内固定顺序），未决策的阻塞差异
//     返回错误且零写入；`_next` 表只建列形状，RENAME 后以显式名建
//     PK/UNIQUE/CHECK/索引/外键，保证 PostgresActualShapeDigest 等于 fresh。
//   - Verify：同源校验最终形状（fresh 库直接通过，Satisfied 复用同一谓词）。
//
// 本包不改 P2/P3 的调度/可见性/计价消费逻辑。
package accountconnector

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Revision 是本迁移占用的升级步骤 revision（与 contracts.SchemaRevision 同源）。
const Revision int64 = 37

// ManifestVersion 是 manifest JSON 的结构版本。
const ManifestVersion = 1

// manifest 动作词表（设计 §13.1：action 只允许这七个）。
const (
	ActionDiscard        = "discard"
	ActionMapTo          = "map_to"
	ActionSetPrefix      = "set_prefix"
	ActionAddExactAnchor = "add_exact_anchor"
	ActionKeepExisting   = "keep_existing"
	ActionReplaceTarget  = "replace_target"
	ActionBlock          = "block"
)

// 差异类别（machine-readable kind）。
const (
	// KindSupportName：旧支持项名字非法（空/超限/星号/白名单外/`..`）。
	// 可决策：map_to / set_prefix / discard。
	KindSupportName = "support-name"
	// KindPublicMap：public≠upstream 生成的映射行源名（旧公开名）非法。
	// 可决策：map_to / discard。
	KindPublicMap = "public-map"
	// KindEntryMap：旧映射行无法按原样迁移（目标无法解析/源名非法/遮蔽支持项/
	// family pair 不在允许矩阵）。可决策：map_to（仅源名类问题）/ discard。
	KindEntryMap = "entry-map"
	// KindNKConflict：迁移生成/迁移保留的映射与既有映射撞自然键且目标不同。
	// 可决策：keep_existing / replace_target。
	KindNKConflict = "nk-conflict"
	// KindEmptySupport：非软删资源账户支持集合为空或没有 exact 锚点。
	// 可决策：add_exact_anchor。
	KindEmptySupport = "empty-support"
	// KindSupportLimit：单账户支持项数超 64 上限（目标态写边界），无动作，
	// 窗口前人工收缩。
	KindSupportLimit = "support-limit"
	// KindHealthCheck：检查模型文本无法解析到该账户合并后的支持项
	//（缺失/多义/不在支持集合）。无直接动作：经 support-name 的 map_to 重名
	// 或窗口前修正账户后重跑 dry-run。
	KindHealthCheck = "health-check"
	// KindMediaSnapshot：非终态媒体任务快照缺 target_upstream_model（JSON 键）且
	// request_snapshot_json.model 为空。无动作，窗口前人工处置任务终态。
	KindMediaSnapshot = "media-snapshot"
	// KindPersonalRow：无任何账户引用的 models.scope='personal' 行（信息型，
	// contract 相无条件删除；discard 仅作留痕决策）。
	KindPersonalRow = "personal-row"
	// KindIdentityCollision：models 在新身份三元组 (vendor, scope∈{builtin,
	// global}, upstream_model) 下仍有同名多行（旧四元组索引允许）。无动作，
	// 窗口前人工收敛为 1 行，否则步骤 7 重建索引原样失败。
	KindIdentityCollision = "models-identity"
	// KindSkippedFamily：连接不支持对应 family，public≠upstream 映射行跳过
	//（信息型，设计 §5.2：跳过并计数，不阻塞）。
	KindSkippedFamily = "skipped-family"
	// KindDisabledCatalog：支持项引用的目录行已停用（信息型：支持项照常迁移）。
	KindDisabledCatalog = "disabled-catalog"
	// KindAuthorizedSupport：授权实例名下存在旧支持项残留（信息型：不复制，
	// 旧表随 contract 删除）。
	KindAuthorizedSupport = "authorized-support"
)

// 问题码（DiffItem.Problem，对 KindEntryMap / KindSupportName 细分）。
const (
	ProblemEmpty            = "empty"
	ProblemTooLong          = "too-long"
	ProblemIllegalStar      = "illegal-star"
	ProblemIllegalChars     = "illegal-chars"
	ProblemPathSegment      = "path-segment"
	ProblemTargetUnresolved = "target-unresolved"
	ProblemShadowsSupport   = "shadows-support"
	ProblemFamilyPair       = "family-pair"
)

// Report 是一次只读扫描的完整差异报告。
type Report struct {
	// DiffHash 是阻塞型差异键清单规范化 JSON 的 sha256（"sha256:..."）。
	// 信息型差异只计数，不参与哈希（设计 §13.3）。
	DiffHash string `json:"diffHash"`
	// Items 是全部差异（阻塞 + 信息），按 (AccountID, Key) 稳定排序。
	Items []DiffItem `json:"items"`
	// Counts 是扫描侧行数事实（旧行数、合并后支持项数、生成映射数等）。
	Counts map[string]int `json:"counts"`
}

// DiffItem 是一条差异记录；Key 是 manifest 寻址键（全报告唯一、内容稳定）。
type DiffItem struct {
	Key       string `json:"key"`
	AccountID string `json:"accountId"`
	Kind      string `json:"kind"`
	Problem   string `json:"problem,omitempty"`
	OldKey    string `json:"oldKey,omitempty"`
	Blocking  bool   `json:"blocking"`
	Detail    string `json:"detail,omitempty"`
}

// ManifestItem 是一条人工决策。
type ManifestItem struct {
	AccountID string `json:"accountId"`
	OldKey    string `json:"oldKey"`
	Action    string `json:"action"`
	Target    string `json:"target,omitempty"`
}

// Manifest 是停写窗口输入的人工确认清单（设计 §13.1）。DiffHash 必须与
// DryRun 复算结果一致，否则步骤 Preflight/Apply 拒绝执行且零写入。
type Manifest struct {
	Version        int            `json:"version"`
	SchemaRevision int64          `json:"schemaRevision"`
	DiffHash       string         `json:"diffHash"`
	Items          []ManifestItem `json:"items"`
}

// BlockManifest 返回以 block 占位全部阻塞差异的 manifest 模板（dry-run 输出）：
// 逐项 {accountId, oldKey, action:"block"}，操作者就地改写 action/target。
func blockManifest(report Report) Manifest {
	manifest := Manifest{Version: ManifestVersion, SchemaRevision: Revision, DiffHash: report.DiffHash}
	for _, item := range report.Items {
		if !item.Blocking {
			continue
		}
		manifest.Items = append(manifest.Items, ManifestItem{
			AccountID: item.AccountID, OldKey: item.Key, Action: ActionBlock,
		})
	}
	return manifest
}

// Hash 规范化 JSON 的 sha256：items 按 (AccountID, OldKey) 排序后整包序列化
// （Go struct 序列化按字段声明序，无 map 随机性）。
func (m Manifest) Hash() string {
	normalized := Manifest{
		Version:        m.Version,
		SchemaRevision: m.SchemaRevision,
		DiffHash:       m.DiffHash,
		Items:          append([]ManifestItem(nil), m.Items...),
	}
	sort.SliceStable(normalized.Items, func(i, j int) bool {
		left, right := normalized.Items[i], normalized.Items[j]
		if left.AccountID != right.AccountID {
			return left.AccountID < right.AccountID
		}
		return left.OldKey < right.OldKey
	})
	return sha256Hex(marshalCanonical(normalized))
}

// DiffHashOf 计算阻塞差异键清单的稳定哈希：{"blockingKeys":[...]} 规范化
// JSON 的 sha256。只覆盖键（不覆盖 detail 文案），信息型差异不参与。
func DiffHashOf(blockingKeys []string) string {
	keys := append([]string(nil), blockingKeys...)
	sort.Strings(keys)
	payload := struct {
		BlockingKeys []string `json:"blockingKeys"`
	}{BlockingKeys: keys}
	return sha256Hex(marshalCanonical(payload))
}

func marshalCanonical(value any) []byte {
	encoded, err := json.Marshal(value)
	if err != nil {
		// Report/Manifest 只含字符串与切片字段，marshal 不可能失败；
		// 保守兜底保持总函数无错误分支。
		panic(fmt.Sprintf("accountconnector: canonical json marshal: %v", err))
	}
	return encoded
}

func sha256Hex(payload []byte) string {
	sum := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ---------- 名字规则（设计 §5.2） ----------

const (
	supportNameMaxBytes  = 200
	mappingNameMaxBytes  = 256
	supportMaxPerAccount = 64
)

// SupportItemID 是支持项的确定性 ID："asm_" + sha256(account_id + "\x1f" +
// upstream_model) 前 24 hex（同一旧键在重跑/续跑中得到同一 ID）。
func SupportItemID(accountID, upstreamModel string) string {
	sum := sha256.Sum256([]byte(accountID + "\x1f" + upstreamModel))
	return "asm_" + hex.EncodeToString(sum[:])[:24]
}

// GeneratedMappingID 是迁移生成映射行的确定性 ID（保留旧行 id 的映射不经此函数）。
func GeneratedMappingID(accountID, sourceModel, sourceFamily string) string {
	sum := sha256.Sum256([]byte(accountID + "\x1f" + sourceModel + "\x1f" + sourceFamily))
	return "aem_" + hex.EncodeToString(sum[:])[:24]
}

// isValidNameBody 校验名字正文（prefix 模式先去掉末尾星号再校验）：字母、数字、
// `.`、`_`、`-`、`:`、`/`、`@`、`+`；拒绝空白、控制字符、URL 危险字符、`..`
// 路径段、全角星号。
func isValidNameBody(name string) bool {
	if name == "" {
		return false
	}
	if strings.Contains(name, "..") {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.' || r == '_' || r == '-' || r == ':' || r == '/' || r == '@' || r == '+':
		default:
			return false
		}
	}
	return true
}

// classifySupportName 把旧支持项名字归入迁移处置类：
//
//	exact        —— 合法 exact 名（返回规范化 trim 后的名字）
//	prefix       —— 仅末尾单个星号的合法 prefix 原名（可经 set_prefix 确认）
//	empty        —— trim 后为空
//	too-long     —— 超 200 bytes
//	illegal-star —— 裸星/中间星/多个星号/全角星
//	illegal-chars—— 白名单外字符或 `..` 路径段
//
// normalized 返回 trim 后的名字（错误类下供差异清单展示原文）。
func classifySupportName(raw string) (className string, normalized string) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return ProblemEmpty, name
	}
	// 设计按 UTF-8 bytes 计长。
	if len(name) > supportNameMaxBytes {
		return ProblemTooLong, name
	}
	if !strings.Contains(name, "*") {
		if isValidNameBody(name) {
			return "exact", name
		}
		if strings.Contains(name, "..") {
			return ProblemPathSegment, name
		}
		return ProblemIllegalChars, name
	}
	// 含星号：仅末尾单个星可确认为 prefix。
	if strings.HasSuffix(name, "*") && !strings.Contains(name[:len(name)-1], "*") {
		body := name[:len(name)-1]
		if body == "" {
			return ProblemIllegalStar, name
		}
		if !isValidNameBody(body) {
			if strings.Contains(body, "..") {
				return ProblemPathSegment, name
			}
			return ProblemIllegalChars, name
		}
		return "prefix", name
	}
	return ProblemIllegalStar, name
}

// classifyMappingSourceName 把旧映射源名（旧公开名）归入处置类：合法 exact
// 返回 "exact" 与原文；否则返回问题码。
func classifyMappingSourceName(raw string) (className string, normalized string) {
	name := raw
	if strings.TrimSpace(name) == "" {
		return ProblemEmpty, name
	}
	if len(name) > mappingNameMaxBytes {
		return ProblemTooLong, name
	}
	if strings.Contains(name, "*") {
		return ProblemIllegalStar, name
	}
	if !isValidNameBody(name) {
		if strings.Contains(name, "..") {
			return ProblemPathSegment, name
		}
		return ProblemIllegalChars, name
	}
	return "exact", name
}

// validExactTarget 校验 map_to / add_exact_anchor 的 target 必须是合法 exact 名
// （目标名字白名单不接受字面量星号，不得静默解释为通配）。
func validExactTarget(target string) bool {
	if class, _ := classifySupportName(target); class == "exact" {
		return true
	}
	return false
}

// validPrefixTarget 校验 set_prefix 的 target 必须是同一名字的合法 prefix 原名
// （不得借 set_prefix 改写前缀正文）。
func validPrefixTarget(original, target string) bool {
	if target != original {
		return false
	}
	class, _ := classifySupportName(target)
	return class == "prefix"
}

// ---------- 映射 family 矩阵（设计 §6.2 的 10 个 pair） ----------

var sameFamilyNames = []string{
	"chat_completions", "responses", "messages", "generate_content",
	"video_generation", "tts", "images", "embeddings", "rerank",
}

// allowedMappingPairs 报告 (source, target) family pair 是否允许：同族改名
// 9 族 + Gemini stream_generate_content → generate_content 归一。
func allowedMappingPairs(source, target string) bool {
	if source == target {
		for _, family := range sameFamilyNames {
			if family == source {
				return true
			}
		}
		return false
	}
	return source == "stream_generate_content" && target == "generate_content"
}

// familySourceModes 是各 family 在连接 account_endpoint_modes 上的可执行形态
// （与 gateway accounts.entryMappingPairTargetModes 同源；生成映射只要求连接
// 具备该 family 的任一形态，video 按写侧规则要求四形态齐备）。
var familySourceModes = map[string][]string{
	"chat_completions": {"chat_json", "chat_sse"},
	"responses":        {"responses_json", "responses_sse"},
	"messages":         {"messages_json", "messages_sse"},
	"generate_content": {"generate_content_json", "generate_content_sse"},
	"video_generation": {"video_create", "video_get", "video_content", "video_cancel"},
	"tts":              {"audio_speech"},
}

// capabilityDomainFamilies 按账户能力域给出生成映射的候选 family（按优先序；
// images/embeddings/rerank 属五域同族改名，不要求连接 endpoint mode）。
func capabilityDomainFamilies(domain string) []string {
	switch domain {
	case "chat":
		return []string{"chat_completions", "responses", "messages", "generate_content"}
	case "video":
		return []string{"video_generation"}
	case "audio":
		return []string{"tts"}
	case "image":
		return []string{"images"}
	case "embedding":
		return []string{"embeddings"}
	case "rerank":
		return []string{"rerank"}
	default:
		return nil
	}
}

// domainNeedsConnectionModes 报告该能力域的 family 是否要求连接 endpoint mode
// （video/tts 沿写侧 mode 门；image/embedding/rerank 五域不持有 mode 声明）。
func domainNeedsConnectionModes(domain string) bool {
	switch domain {
	case "chat", "video", "audio":
		return true
	default:
		return false
	}
}

// openSimpleNameShadow 判定映射源（迁移期恒 exact）是否与某个支持项名字
// 重叠（设计 §6.2：精确源 S 与精确支持项 T 相等；精确源 S 与通配支持项 P*
// 满足 S 以 P 开头且 len(S) > len(P)）。
func openSimpleNameShadow(source string, supportNames []string) bool {
	for _, name := range supportNames {
		if name == source {
			return true
		}
		if strings.HasSuffix(name, "*") {
			prefix := name[:len(name)-1]
			if len(prefix) > 0 && strings.HasPrefix(source, prefix) && len(source) > len(prefix) {
				return true
			}
		}
	}
	return false
}

// ---------- DB 形状探测 ----------

// columnExists 报告 information_schema 中列是否存在。
func columnExists(ctx context.Context, db queryer, schemaName, table, column string) (bool, error) {
	const query = `SELECT count(*) FROM information_schema.columns
		WHERE table_schema = $1 AND table_name = $2 AND column_name = $3`
	var count int
	if err := db.QueryRowContext(ctx, query, schemaName, table, column).Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}

// tableExists 报告表是否存在。
func tableExists(ctx context.Context, db queryer, schemaName, table string) (bool, error) {
	const query = `SELECT count(*) FROM information_schema.tables
		WHERE table_schema = $1 AND table_name = $2`
	var count int
	if err := db.QueryRowContext(ctx, query, schemaName, table).Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}

// queryer 是 DryRun/Apply 共用的 SQL 读面（*sql.DB 与 *sql.Tx 都满足）。
type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

var _ queryer = (*sql.DB)(nil)
var _ queryer = (*sql.Tx)(nil)
