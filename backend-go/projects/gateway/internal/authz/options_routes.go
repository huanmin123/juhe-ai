package authz

// Authorization-options family (Node
// backend/src/modules/authorization-options/authorization-options.routes.ts +
// storage/authorization-options.repository.ts). Three grantee option reads
// mounted on both the admin /authorization-options prefix (requireAdmin) and
// the forceSelfAccessScope /my-authorization-options prefix. The option
// queries themselves are scope-free (Node's repo functions void the access
// scope); the surface only decides visibility of the route.

import (
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

// MountAuthorizationOptions wires the grantee option route family.
//
// 管理面返回全量候选；用户面只能读取与当前登录账户相关的候选，禁止普通用户
// 枚举全量用户、团队或他人的分组（授权接收方确认与来源治理设计 §1.2/§9）。
func (d *Deps) MountAuthorizationOptions(k *kernel.Kernel) {
	prefix := "/__aisys__/api"
	admin := d.RequireAdmin
	self := d.RequireSelf

	adminBase := prefix + "/authorization-options"
	k.Register("GET "+adminBase+"/grantee-accounts", admin(http.HandlerFunc(d.granteeAccounts)))
	k.Register("GET "+adminBase+"/grantee-teams", admin(http.HandlerFunc(d.granteeTeams)))
	k.Register("GET "+adminBase+"/grantee-groups", admin(http.HandlerFunc(d.granteeGroups)))

	myBase := prefix + "/my-authorization-options"
	k.Register("GET "+myBase+"/grantee-accounts", self(http.HandlerFunc(d.myGranteeAccounts)))
	k.Register("GET "+myBase+"/grantee-teams", self(http.HandlerFunc(d.myGranteeTeams)))
	k.Register("GET "+myBase+"/grantee-groups", self(http.HandlerFunc(d.myGranteeGroups)))
}

func (d *Deps) granteeAccounts(w http.ResponseWriter, r *http.Request) {
	options := parseAuthorizationOptionListOptions(r.URL.Query())
	rows, err := d.Store.ListAuthorizationGranteeAccounts(r.Context(), options)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	kernel.WriteOK(w, rows, "")
}

func (d *Deps) granteeTeams(w http.ResponseWriter, r *http.Request) {
	options := parseAuthorizationOptionListOptions(r.URL.Query())
	rows, err := d.Store.ListAuthorizationGranteeTeams(r.Context(), options)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	kernel.WriteOK(w, rows, "")
}

func (d *Deps) granteeGroups(w http.ResponseWriter, r *http.Request) {
	if rejectGroupProviderCodeQuery(w, r.URL.Query()) {
		return
	}
	options := parseAuthorizationGranteeGroupOptionListOptions(r.URL.Query())
	if options.GranteeSystemAccountID == "" {
		kernel.WriteBadRequest(w, "被授权用户不能为空")
		return
	}
	rows, err := d.Store.ListAuthorizationGranteeGroups(r.Context(), options)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	kernel.WriteOK(w, rows, "")
}

func (d *Deps) myGranteeAccounts(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	options := parseAuthorizationOptionListOptions(r.URL.Query())
	rows, err := d.Store.ListAuthorizationGranteeAccountsScoped(r.Context(), auth.SystemAccountID, options)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	kernel.WriteOK(w, rows, "")
}

func (d *Deps) myGranteeTeams(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	options := parseAuthorizationOptionListOptions(r.URL.Query())
	rows, err := d.Store.ListAuthorizationGranteeTeamsScoped(r.Context(), auth.SystemAccountID, options)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	kernel.WriteOK(w, rows, "")
}

func (d *Deps) myGranteeGroups(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	if rejectGroupProviderCodeQuery(w, r.URL.Query()) {
		return
	}
	options := parseAuthorizationGranteeGroupOptionListOptions(r.URL.Query())
	// 用户面只允许查看自己的分组；忽略越权传入的 granteeSystemAccountId。
	options.GranteeSystemAccountID = auth.SystemAccountID
	rows, err := d.Store.ListAuthorizationGranteeGroups(r.Context(), options)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	kernel.WriteOK(w, rows, "")
}

// parseAuthorizationOptionListOptions mirrors
// parseAuthorizationOptionListOptions: comma-splitting ids (max 50), trimmed
// keyword, limit clamped to 1..50 (default 50).
func parseAuthorizationOptionListOptions(values url.Values) authorizationPrincipalOptionListOptions {
	return authorizationPrincipalOptionListOptions{
		IDs:     queryTextList(values["ids"], 50),
		Keyword: strings.TrimSpace(values.Get("keyword")),
		Limit:   optionLimitValue(integerQueryOrZero(values.Get("limit")), integerQueryPresent(values.Get("limit"))),
	}
}

// parseAuthorizationGranteeGroupOptionListOptions mirrors the group variant.
func parseAuthorizationGranteeGroupOptionListOptions(values url.Values) authorizationGranteeGroupOptionListOptions {
	base := parseAuthorizationOptionListOptions(values)
	return authorizationGranteeGroupOptionListOptions{
		authorizationPrincipalOptionListOptions: base,
		GranteeSystemAccountID:                  strings.TrimSpace(values.Get("granteeSystemAccountId")),
		PreferDefault:                           booleanQueryValue(values.Get("preferDefault")),
		HasPreferDefault:                        values.Has("preferDefault"),
	}
}

// rejectGroupProviderCodeQuery 拒绝已退役的 providerCode 查询参数：组无
// provider 维度（供应商解耦设计 §8），与 groups options 端点共用同一错误码。
func rejectGroupProviderCodeQuery(w http.ResponseWriter, values url.Values) bool {
	if !values.Has("providerCode") {
		return false
	}
	kernel.WriteJSON(w, http.StatusBadRequest, map[string]any{
		"code":    "legacy_group_provider_field",
		"message": "分组已无供应商维度，不接受 providerCode 参数",
	})
	return true
}

// queryTextList mirrors shared/query-values.ts queryTextList: comma-splitting
// within each repeated value, trim, dedupe in first-seen order, capped.
func queryTextList(raw []string, maxItems int) []string {
	if maxItems < 1 {
		maxItems = 1
	}
	seen := map[string]bool{}
	normalized := []string{}
	for _, value := range raw {
		for _, item := range strings.Split(value, ",") {
			text := strings.TrimSpace(item)
			if text == "" || seen[text] {
				continue
			}
			seen[text] = true
			normalized = append(normalized, text)
			if len(normalized) >= maxItems {
				return normalized
			}
		}
	}
	return normalized
}

func integerQueryOrZero(raw string) int {
	text := strings.TrimSpace(raw)
	if text == "" {
		return 0
	}
	value := 0
	isDigits := text != ""
	for _, char := range text {
		if char < '0' || char > '9' {
			isDigits = false
			break
		}
		value = value*10 + int(char-'0')
	}
	if !isDigits {
		return 0
	}
	return value
}

func integerQueryPresent(raw string) bool {
	return strings.TrimSpace(raw) != ""
}

// optionLimitValue mirrors optionLimitValue: absent keeps the repo default 50.
func optionLimitValue(value int, present bool) int {
	if !present {
		return 50
	}
	if value < 1 {
		return 1
	}
	if value > 50 {
		return 50
	}
	return value
}

// booleanQueryValue mirrors booleanQueryValue: 1/true/yes -> true, 0/false/no
// -> false, anything else undefined.
func booleanQueryValue(raw string) *bool {
	normalized := strings.ToLower(strings.TrimSpace(raw))
	switch normalized {
	case "1", "true", "yes":
		value := true
		return &value
	case "0", "false", "no":
		value := false
		return &value
	default:
		return nil
	}
}

// normalizeTextList mirrors normalizeTextList in the option repository.
func normalizeTextList(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := map[string]bool{}
	normalized := []string{}
	for _, value := range values {
		text := strings.TrimSpace(value)
		if text == "" || seen[text] {
			continue
		}
		seen[text] = true
		normalized = append(normalized, text)
	}
	sort.Strings(normalized)
	if len(normalized) > 50 {
		normalized = normalized[:50]
	}
	return normalized
}

// textPrefixUpperBound mirrors the repository's textPrefixUpperBound.
func textPrefixUpperBound(value string) string {
	chars := []rune(value)
	for index := len(chars) - 1; index >= 0; index-- {
		codePoint := chars[index]
		if codePoint >= 0x10ffff {
			continue
		}
		return string(chars[:index]) + string(codePoint+1)
	}
	return value + "\U0010ffff"
}

type authorizationPrincipalOptionListOptions struct {
	IDs     []string
	Keyword string
	Limit   int
}

type authorizationGranteeGroupOptionListOptions struct {
	authorizationPrincipalOptionListOptions
	GranteeSystemAccountID string
	PreferDefault          *bool
	HasPreferDefault       bool
}
