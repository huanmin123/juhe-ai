// Package policyreads owns the M16 vertical slice: two admin-surface
// management domains ported from the Node system API —
//
//   - M16a response inspection policies (backend/src/modules/response-inspection-policies
//   - backend/src/storage/response-inspection-policy.repository.ts; business
//     table response_inspection_policies),
//   - M16b external integration sources (backend/src/modules/external-integrations
//     /external-integration-sources.routes.ts + backend/src/storage/
//     external-integration-source*.ts; business tables external_integration_sources
//     and external_integration_source_tokens).
//
// Both families mount behind requireAdmin on /__aisys__/api. The external
// public API itself and the gateway runtime consumers are companion slices;
// this package mirrors the management contracts only, including mutation
// guards, optimistic locking, conflicts and operation logs. The two domains
// share one package (file prefix split: inspection / external) because they
// reuse the same dual-mode persistence helpers and zod-message shims.
package policyreads

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// ===========================================================================
// M16a: response inspection policies.
// ===========================================================================

const (
	inspectionPrefix = "/__aisys__/api/response-inspection-policies"

	// maxManagementResponseInspectionPolicies mirrors
	// maxManagementResponseInspectionPolicies.
	maxManagementResponseInspectionPolicies = 100

	protocolCodeOpenAI    = "openai"
	protocolCodeAnthropic = "anthropic"
	protocolCodeGemini    = "gemini"
	vendorCodeGPT         = "gpt"
)

var inspectionProtocolCodes = []string{protocolCodeOpenAI, protocolCodeAnthropic, protocolCodeGemini}

var inspectionClientProfiles = []string{"codex", "generic_openai", "claude_code", "generic_anthropic", "generic_gemini", "gemini_cli"}

var inspectionMatchKeys = []string{
	"clientProfiles", "outputTextIncludes", "outputTextExcludes", "errorCodes",
	"errorTypes", "errorMessageIncludes", "finishReasons", "jsonPathsExists", "rawTextIncludes",
}

var inspectionPositiveMatchKeys = []string{
	"outputTextIncludes", "errorCodes", "errorTypes", "errorMessageIncludes",
	"finishReasons", "jsonPathsExists", "rawTextIncludes",
}

var inspectionPolicyActions = []string{
	"observe", "drop_event", "retry_no_avoidance", "retry_next_account",
	"avoid_account_ttl", "avoid_upstream_bucket_ttl",
}

// InspectionMatch mirrors ResponseInspectionPolicyMatch: known keys only,
// deduplicated trimmed string lists. Map marshaling sorts keys, which keeps
// JSON equality comparisons stable.
type InspectionMatch map[string][]string

// InspectionOverview mirrors ResponseInspectionPolicyOverview.
type InspectionOverview struct {
	ID           string  `json:"id"`
	DefaultRule  bool    `json:"defaultRule"`
	Editable     bool    `json:"editable"`
	Name         string  `json:"name"`
	Enabled      bool    `json:"enabled"`
	Priority     int     `json:"priority"`
	ProtocolCode string  `json:"protocolCode"`
	Action       string  `json:"action"`
	UpdatedAt    *string `json:"updatedAt,omitempty"`
}

// InspectionDetail mirrors ResponseInspectionPolicyDetail.
type InspectionDetail struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Enabled      bool            `json:"enabled"`
	Priority     int             `json:"priority"`
	ProtocolCode string          `json:"protocolCode"`
	Match        InspectionMatch `json:"match"`
	Action       string          `json:"action"`
	Notes        *string         `json:"notes,omitempty"`
	UpdatedAt    *string         `json:"updatedAt,omitempty"`
}

// InspectionListResult mirrors ResponseInspectionPolicyListResult.
type InspectionListResult struct {
	DefaultRules []InspectionOverview `json:"defaultRules"`
	Policies     []InspectionOverview `json:"policies"`
}

// systemDefaultRule mirrors one systemDefaultRules entry.
type systemDefaultRule struct {
	id           string
	name         string
	priority     int
	protocolCode string
	match        InspectionMatch
	action       string
	notes        string
}

// systemDefaultRules mirrors systemDefaultRules in
// storage/response-inspection-policy.repository.ts.
var systemDefaultRules = []systemDefaultRule{
	{
		id: "default_openai_transient_precommit_error", name: "OpenAI 首输出前短暂错误", priority: 0,
		protocolCode: protocolCodeOpenAI,
		match: InspectionMatch{
			"clientProfiles": {"generic_openai", "codex"},
			"errorCodes":     {"server_error", "internal_server_error", "server_overloaded", "overloaded", "service_unavailable", "temporarily_unavailable", "unavailable", "timeout", "deadline_exceeded", "resource_exhausted", "internal", "cancelled", "canceled"},
		},
		action: "retry_next_account",
		notes:  "仅限尚未向客户端提交语义输出的明确短暂上游错误；网关先按当前物理账号的有界预算重试，耗尽后再切换候选，不写长期账号状态。",
	},
	{
		id: "default_gpt_upstream_error", name: "OpenAI 上游限流/过载错误", priority: 0,
		protocolCode: protocolCodeOpenAI,
		match: InspectionMatch{
			"errorTypes":           {"upstream_error", "server_error"},
			"errorMessageIncludes": {"overloaded"},
		},
		action: "retry_no_avoidance",
		notes:  "upstream_error 是上游包装层的流内失败帧标记（type=upstream_error 无 code），不只代表过载——为避免误杀，本规则在 type 之上叠加 errorMessageIncludes=overloaded（AND），仅上游过载文案（'Our servers are currently overloaded'）原地有界重试（瞬态白名单授予同账号重试资格），不切换账户；其余 upstream_error 帧落通用 error 对象兜底交客户端。server_error 兼容直连 OpenAI 官方账户（官方原生过载 type，中转包装场景见 upstream_error）。",
	},
	{
		id: "default_openai_transient_precommit_error_type", name: "OpenAI 首输出前短暂错误（官方原生 type）", priority: 0,
		protocolCode: protocolCodeOpenAI,
		match: InspectionMatch{
			"clientProfiles": {"generic_openai", "codex"},
			"errorTypes":     {"server_error"},
		},
		action: "retry_next_account",
		notes:  "直连官方账户的流内错误帧为官方原生形态 type=server_error 且 code 通常为空，仅配 errorCodes 的瞬态规则接不到（改写型中转见 default_gpt_upstream_error / upstream_error）。server_error 是官方定义的 5xx 可重试错误；语义与 Anthropic/Gemini 的 errorTypes 瞬态规则同构。匹配谓词为 AND，故与仅配 errorCodes 的规则拆分为两条。",
	},
	{
		id: "default_openai_context_window_error", name: "OpenAI 上下文窗口错误", priority: 1,
		protocolCode: protocolCodeOpenAI,
		match: InspectionMatch{
			"clientProfiles": {"generic_openai", "codex"},
			"errorCodes":     {"context_length_exceeded", "input_too_large", "max_tokens_exceeded"},
		},
		action: "retry_next_account",
		notes:  "上下文容量属于当前账号/模型约束，直接切换候选账号，不在同一账号重复提交。",
	},
	{
		id: "default_openai_error_object", name: "OpenAI error 对象", priority: 2,
		protocolCode: protocolCodeOpenAI,
		match:        InspectionMatch{"jsonPathsExists": {"error"}},
		action:       "retry_no_avoidance",
		notes:        "OpenAI v1 JSON / SSE data.error 默认检查规则；是否允许客户端专用重试由运行时客户端能力门控。",
	},
	{
		id: "default_openai_response_error", name: "OpenAI response.error", priority: 3,
		protocolCode: protocolCodeOpenAI,
		match:        InspectionMatch{"jsonPathsExists": {"response.error"}},
		action:       "retry_no_avoidance",
		notes:        "OpenAI v1 Responses response.error 默认检查规则。",
	},
	{
		id: "default_openai_failed_status", name: "OpenAI failed 状态", priority: 4,
		protocolCode: protocolCodeOpenAI,
		match:        InspectionMatch{"finishReasons": {"failed"}},
		action:       "retry_no_avoidance",
		notes:        "OpenAI v1 Responses failed 状态默认检查规则。",
	},
	{
		id: "default_codex_response_incomplete", name: "Codex response.incomplete", priority: 5,
		protocolCode: protocolCodeOpenAI,
		match:        InspectionMatch{"clientProfiles": {"codex"}, "finishReasons": {"incomplete"}},
		action:       "retry_no_avoidance",
		notes:        "Codex 客户端会把 Responses response.incomplete 当成可重试流式错误；网关在写下游前拦截为统一可重试失败，避免服务端误判成功。",
	},
	{
		id: "default_codex_compaction_contract", name: "Codex compact 输出契约", priority: 5,
		protocolCode: protocolCodeOpenAI,
		match:        InspectionMatch{"clientProfiles": {"codex"}, "errorCodes": {"codex_compaction_contract_mismatch"}},
		action:       "retry_next_account",
		notes:        "Codex Remote Compaction V2 的本地结构契约；只接受网关生成的契约失败帧，上游同名错误码不能触发。",
	},
	{
		id: "default_gpt_cyber_policy", name: "OpenAI cyber_policy", priority: 6,
		protocolCode: protocolCodeOpenAI,
		match:        InspectionMatch{"errorCodes": {"cyber_policy"}},
		action:       "retry_no_avoidance",
		notes:        "OpenAI 协议精确匹配错误码 cyber_policy，Codex /responses 的精确失败终态保持透传。",
	},
	{
		id: "default_anthropic_transient_precommit_error", name: "Anthropic 首输出前短暂错误", priority: 0,
		protocolCode: protocolCodeAnthropic,
		match: InspectionMatch{
			"clientProfiles": {"generic_anthropic", "claude_code"},
			"errorTypes":     {"api_error", "overloaded_error", "server_error", "internal_error", "service_unavailable"},
		},
		action: "retry_next_account",
		notes:  "仅限尚未向客户端提交语义输出的明确短暂上游错误；先按当前物理账号的有界预算重试，耗尽后使用与 OpenAI/Gemini 相同的候选切换机制。",
	},
	{
		id: "default_anthropic_error_object", name: "Anthropic error 对象", priority: 1,
		protocolCode: protocolCodeAnthropic,
		match:        InspectionMatch{"jsonPathsExists": {"error"}},
		action:       "retry_no_avoidance",
		notes:        "Anthropic Messages JSON / SSE event:error 默认检查规则；错误类型只作为响应语义输入，不直接写账号状态。",
	},
	{
		id: "default_gemini_transient_precommit_error", name: "Gemini 首输出前短暂错误", priority: 0,
		protocolCode: protocolCodeGemini,
		match: InspectionMatch{
			"clientProfiles": {"generic_gemini", "gemini_cli"},
			"errorTypes":     {"RESOURCE_EXHAUSTED", "UNAVAILABLE", "DEADLINE_EXCEEDED", "INTERNAL", "CANCELLED"},
		},
		action: "retry_next_account",
		notes:  "仅限尚未向客户端提交语义输出的 Google canonical 短暂错误；网关先按当前物理账号的有界预算重试，耗尽后切换候选而不是把首次失败直接交给客户端。",
	},
	{
		id: "default_gemini_cli_retryable_error", name: "Gemini CLI 可重试错误", priority: 1,
		protocolCode: protocolCodeGemini,
		match: InspectionMatch{
			"clientProfiles": {"gemini_cli"},
			"errorTypes":     {"RESOURCE_EXHAUSTED", "UNAVAILABLE", "DEADLINE_EXCEEDED", "INTERNAL", "CANCELLED"},
		},
		action: "retry_next_account",
		notes:  "gemini-cli 已知会把 429、499、5xx 和超时类 Google canonical error 当作可重试错误；该规则只在 gemini_cli 客户端画像下请求下一个账号，不扩散到普通 Gemini 客户端。",
	},
	{
		id: "default_gemini_error_object", name: "Gemini error 对象", priority: 20,
		protocolCode: protocolCodeGemini,
		match:        InspectionMatch{"jsonPathsExists": {"error"}},
		action:       "retry_no_avoidance",
		notes:        "Gemini JSON / SSE error 默认检查规则；错误状态只作为响应语义输入，不直接写账号状态。",
	},
}

// InspectionStore is the response_inspection_policies persistence.
type InspectionStore struct {
	baseStore
}

// NewInspectionStore builds the inspection store; inval may be nil.
func NewInspectionStore(db *sql.DB, now func() time.Time, newID func(string) string, inval RuntimeInvalidator) (*InspectionStore, error) {
	base, err := newBaseStore(db, now, newID, inval)
	if err != nil {
		return nil, err
	}
	return &InspectionStore{baseStore: base}, nil
}

type inspectionOverviewRow struct {
	id           string
	name         string
	enabled      bool
	priority     int
	protocolCode string
	action       string
	updatedAt    string
}

func scanInspectionOverviewRow(scan func(...any) error) (inspectionOverviewRow, error) {
	var row inspectionOverviewRow
	var enabled int
	err := scan(&row.id, &row.name, &enabled, &row.priority, &row.protocolCode,
		&row.action, &row.updatedAt)
	if err != nil {
		return inspectionOverviewRow{}, err
	}
	row.enabled = enabled == 1
	return row, nil
}

type inspectionPatchRow struct {
	id           string
	name         string
	enabled      bool
	priority     int
	protocolCode string
	matchJSON    string
	action       string
	notes        sql.NullString
	updatedAt    string
}

func scanInspectionPatchRow(scan func(...any) error) (inspectionPatchRow, error) {
	var row inspectionPatchRow
	var enabled int
	err := scan(&row.id, &row.name, &enabled, &row.priority, &row.protocolCode,
		&row.matchJSON, &row.action, &row.notes, &row.updatedAt)
	if err != nil {
		return inspectionPatchRow{}, err
	}
	row.enabled = enabled == 1
	return row, nil
}

// ListPage returns built-in rules and up to 100 stored policies without match details.
func (s *InspectionStore) ListPage(ctx context.Context) (*InspectionListResult, error) {
	ctx = ensureCtx(ctx)
	defaultRules := make([]InspectionOverview, 0, len(systemDefaultRules))
	for _, rule := range systemDefaultRules {
		overview := inspectionOverviewFromSummary(
			rule.id, rule.name, true, false, rule.priority, rule.protocolCode,
			rule.action, nil)
		defaultRules = append(defaultRules, overview)
	}
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT rip.id, rip.name, rip.enabled, rip.priority, rip.protocol_code,
		rip.action, rip.updated_at
		FROM `+s.table("response_inspection_policies")+` rip
		ORDER BY rip.priority ASC, rip.updated_at DESC, rip.id ASC
		LIMIT ?`), maxManagementResponseInspectionPolicies)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	policies := []InspectionOverview{}
	for rows.Next() {
		row, scanErr := scanInspectionOverviewRow(rows.Scan)
		if scanErr != nil {
			return nil, scanErr
		}
		action, scanErr := normalizeInspectionAction(row.action)
		if scanErr != nil {
			return nil, scanErr
		}
		overview := inspectionOverviewFromSummary(
			row.id, row.name, row.enabled, true, row.priority, row.protocolCode,
			action, ptrString(row.updatedAt))
		policies = append(policies, overview)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &InspectionListResult{DefaultRules: defaultRules, Policies: policies}, nil
}

func inspectionOverviewFromSummary(
	id, name string, enabled, editable bool, priority int, protocolCode string,
	action string, updatedAt *string,
) InspectionOverview {
	return InspectionOverview{
		ID: id, DefaultRule: !editable, Editable: editable, Name: name, Enabled: enabled,
		Priority: priority, ProtocolCode: protocolCode,
		Action: action, UpdatedAt: updatedAt,
	}
}

// overviewFromDetail mirrors the route-local policyOverview.
func overviewFromDetail(detail *InspectionDetail) InspectionOverview {
	return InspectionOverview{
		ID: detail.ID, DefaultRule: false, Editable: true, Name: detail.Name, Enabled: detail.Enabled,
		Priority: detail.Priority, ProtocolCode: detail.ProtocolCode,
		Action:    detail.Action,
		UpdatedAt: detail.UpdatedAt,
	}
}

// FindDetail mirrors getResponseInspectionPolicyDetailAsync: default rules are
// answered from the static table, everything else from the management row.
func (s *InspectionStore) FindDetail(ctx context.Context, id string) (*InspectionDetail, error) {
	ctx = ensureCtx(ctx)
	normalizedID := strings.TrimSpace(id)
	if normalizedID == "" {
		return nil, nil
	}
	for _, rule := range systemDefaultRules {
		if rule.id != normalizedID {
			continue
		}
		match := InspectionMatch{}
		for key, values := range rule.match {
			match[key] = append([]string{}, values...)
		}
		return &InspectionDetail{
			ID: rule.id, Name: rule.name, Enabled: true, Priority: rule.priority,
			ProtocolCode: rule.protocolCode,
			Match:        match, Action: rule.action, Notes: ptrString(rule.notes),
		}, nil
	}
	row, err := s.loadInspectionRow(ctx, normalizedID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	normalized, err := normalizedFromPatchRow(row)
	if err != nil {
		return nil, err
	}
	return normalized.detail(row.id), nil
}

// Legacy supplier rows use the same protocol-only projection as new rows.
func (s *InspectionStore) loadInspectionRow(ctx context.Context, id string) (inspectionPatchRow, error) {
	return scanInspectionPatchRow(s.db.QueryRowContext(ctx, s.bind(`SELECT id, name, enabled, priority, protocol_code,
        match_json, action, notes, updated_at FROM `+s.table("response_inspection_policies")+` WHERE id = ?`), id).Scan)
}

func inspectionSupportedProtocol(code string) bool {
	for _, supported := range inspectionProtocolCodes {
		if code == supported {
			return true
		}
	}
	return false
}

// queryer abstracts *sql.DB / *sql.Tx reads and writes so the transactional
// paths never touch s.db while a transaction holds the connection (the SQLite
// test runtime runs with MaxOpenConns(1)).
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}
