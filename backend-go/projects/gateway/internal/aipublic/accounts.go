// Public welfare-account family (list/add/update/del), ported from
// external-public-account-push.service.ts (the addPublicWelfareAccount /
// updatePublicWelfareAccount / deletePublicWelfareAccount /
// listPublicWelfareAccounts branches) plus the payload/sanitize layers and the
// account write operation logs (recordPublicWelfareAccountWriteOperation /
// DeleteOperation). The Go composition keeps one transaction per store call;
// the configRevision CAS retry loop (3 attempts, PublicAccountUpdateConflict
// -> 409) mirrors the Node async path.
package aipublic

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

// accountListQuery mirrors accountListQuerySchema (strict).
type accountListQuery struct {
	TargetUsername  string
	TargetGroupName string
	HasGroupName    bool
	ProviderCode    string
	HasProvider     bool
	ProfileID       string
	HasProfileID    bool
	GroupID         string
	HasGroupID      bool
	Keyword         string
	HasKeyword      bool
	Type            string
	HasType         bool
	Status          string
	HasStatus       bool
	Schedulable     string
	HasSchedulable  bool
	Page            int
	HasPage         bool
	PageSize        int
	HasPageSize     bool
}

var accountSchedulableOptions = []string{"all", "enabled", "disabled", "cooling"}

func parseAccountListQuery(values url.Values) (*accountListQuery, string) {
	unknown := strictObjectKeys(valuesAsMap(values),
		"targetUsername", "targetGroupName", "providerCode", "providerProtocolProfileId",
		"groupId", "keyword", "type", "status", "schedulable", "page", "pageSize")
	if unknown != nil {
		return nil, zodUnrecognizedKeys(unknown...)
	}
	query := &accountListQuery{}
	username, issue := parseQueryString(values, "targetUsername", true, 2, 80)
	if issue != "" {
		return nil, issue
	}
	query.TargetUsername = username
	groupName, has, issue := parseOptionalQueryString(values, "targetGroupName", 1, 80)
	if issue != "" {
		return nil, issue
	}
	query.TargetGroupName, query.HasGroupName = groupName, has
	providerCode, has, issue := parseOptionalQueryString(values, "providerCode", 1, 60)
	if issue != "" {
		return nil, issue
	}
	query.ProviderCode, query.HasProvider = providerCode, has
	profileID, has, issue := parseOptionalQueryString(values, "providerProtocolProfileId", 1, 120)
	if issue != "" {
		return nil, issue
	}
	query.ProfileID, query.HasProfileID = profileID, has
	groupID, has, issue := parseOptionalQueryString(values, "groupId", 1, 120)
	if issue != "" {
		return nil, issue
	}
	query.GroupID, query.HasGroupID = groupID, has
	keyword, has, issue := parseOptionalQueryString(values, "keyword", 0, 120)
	if issue != "" {
		return nil, issue
	}
	query.Keyword, query.HasKeyword = keyword, has
	accountType, has, issue := parseOptionalQueryString(values, "type", 0, 60)
	if issue != "" {
		return nil, issue
	}
	query.Type, query.HasType = accountType, has
	status, has, issue := parseOptionalQueryString(values, "status", 0, 200)
	if issue != "" {
		return nil, issue
	}
	query.Status, query.HasStatus = status, has
	schedulable, has, issue := parseOptionalQueryEnum(values, "schedulable", accountSchedulableOptions)
	if issue != "" {
		return nil, issue
	}
	query.Schedulable, query.HasSchedulable = schedulable, has
	page, has, issue := parseOptionalQueryInt(values, "page", 1, 0)
	if issue != "" {
		return nil, issue
	}
	query.Page, query.HasPage = page, has
	pageSize, has, issue := parseOptionalQueryInt(values, "pageSize", 1, 100)
	if issue != "" {
		return nil, issue
	}
	query.PageSize, query.HasPageSize = pageSize, has
	return query, ""
}

func (d *Deps) listAccounts(w http.ResponseWriter, r *http.Request) {
	query, issue := parseAccountListQuery(r.URL.Query())
	if issue != "" {
		kernel.WriteBadRequest(w, issue)
		return
	}
	context := AuthContextFrom(r)
	if context.IsTestToken {
		page, pageSize := d.accountPaging(query.HasPage, query.Page, query.HasPageSize, query.PageSize)
		d.mockAccountList(w, map[string]string{
			"targetUsername":            query.TargetUsername,
			"targetGroupName":           query.TargetGroupName,
			"providerCode":              query.ProviderCode,
			"providerProtocolProfileId": query.ProfileID,
			"groupId":                   query.GroupID,
			"keyword":                   query.Keyword,
		}, page, pageSize)
		return
	}
	target, err := d.requirePublicTarget(r.Context(), query.TargetUsername)
	if err != nil {
		d.writeServiceError(w, err, "账号列表读取失败")
		return
	}
	if target.Account.Status != "active" {
		kernel.WriteBadRequest(w, "目标用户已停用："+target.Account.Username)
		return
	}
	profileFilter, err := d.resolveOptionalProfileID(r.Context(), query.ProviderCode, query.HasProvider, query.ProfileID, query.HasProfileID)
	if err != nil {
		kernel.WriteBadRequest(w, err.Error())
		return
	}
	groupFilter, err := d.resolveAccountListGroupID(r.Context(), target.SystemAccountID, query.ProviderCode, query.GroupID, query.HasGroupID, query.TargetGroupName, query.HasGroupName)
	if err != nil {
		kernel.WriteBadRequest(w, err.Error())
		return
	}
	page, pageSize := d.accountPaging(query.HasPage, query.Page, query.HasPageSize, query.PageSize)
	options := accounts.ListOptions{
		Page: page, PageSize: pageSize,
		Keyword: query.Keyword, ProviderCode: query.ProviderCode,
		GroupID: groupFilter,
	}
	if profileFilter != nil {
		options.ProviderProtocolProfileID = *profileFilter
	}
	if query.HasType {
		options.Type = query.Type
	}
	if query.HasStatus {
		options.Status = query.Status
	}
	if query.HasSchedulable {
		options.Schedulable = query.Schedulable
	}
	result, err := d.AiAccounts.ListPage(r.Context(), accounts.AccessScope{ViewerID: target.SystemAccountID}, options)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	ids := make([]string, 0, len(result.Items))
	for _, item := range result.Items {
		ids = append(ids, item.ID)
	}
	models, err := d.loadAccountSupportedModels(r.Context(), ids)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	items := make([]PublicAccountListItem, 0, len(result.Items))
	for index := range result.Items {
		items = append(items, sanitizeAccountItem(&result.Items[index], models[result.Items[index].ID]))
	}
	d.writeStatsEnvelope(w, map[string]any{
		"target":         target.Public,
		"page":           result.Page,
		"pageSize":       result.PageSize,
		"pageUpperBound": result.Total,
		"hasMore":        result.HasMore,
		"items":          items,
	})
}

func (d *Deps) accountPaging(hasPage bool, page int, hasPageSize bool, pageSize int) (int, int) {
	// normalizeAccountListOptions defaults pageSize 50; the public schema caps
	// explicit sizes at 100.
	currentPage := 1
	if hasPage && page > 0 {
		currentPage = page
	}
	size := 50
	if hasPageSize && pageSize > 0 {
		size = pageSize
	}
	return currentPage, size
}

// resolveOptionalProfileID mirrors resolveOptionalProviderProtocolProfileIdAsync.
func (d *Deps) resolveOptionalProfileID(ctx context.Context, providerCode string, hasProvider bool, profileID string, hasProfileID bool) (*string, error) {
	if !hasProvider && !hasProfileID {
		return nil, nil
	}
	if !hasProvider {
		return nil, errors.New("按协议档案查询时必须提供 providerCode")
	}
	if !hasProfileID || profileID == "" {
		return nil, nil
	}
	profile, err := d.requireProviderProfile(ctx, providerCode, profileID)
	if err != nil {
		return nil, err
	}
	return &profile.ID, nil
}

// resolveAccountListGroupID mirrors resolveAccountListGroupIdAsync: groupId
// wins, then targetGroupName (+providerCode), then the not-found sentinel.
func (d *Deps) resolveAccountListGroupID(ctx context.Context, ownerID, providerCode string, groupID string, hasGroupID bool, groupName string, hasGroupName bool) (string, error) {
	if hasGroupID {
		return groupID, nil
	}
	if !hasGroupName || groupName == "" {
		return "", nil
	}
	if providerCode == "" {
		return "", errors.New("按目标分组名称查询账号时必须提供 providerCode")
	}
	existing, err := d.findExistingTargetGroup(ctx, ownerID, groupName)
	if err != nil {
		return "", err
	}
	if existing == nil {
		return "__public_group_not_found__", nil
	}
	return existing.ID, nil
}

// loadAccountSupportedModels mirrors loadSupportedModelsByAccountIds（v27，
// 自定义模型与模型映射设计 §11.5 公开兼容形状）：支持项是
// account_supported_models.upstream_model + match_mode 自声明集合（目录不是
// 门禁 §3，不再 JOIN models）；投影侧由 sanitizeAccountItem 拆分为
// supportedModels（exact 名字）与 supportedPatterns（prefix 带星原名）。
func (d *Deps) loadAccountSupportedModels(ctx context.Context, ids []string) (map[string][]accountscore.SupportedModelInput, error) {
	result := map[string][]accountscore.SupportedModelInput{}
	if len(ids) == 0 {
		return result, nil
	}
	args := make([]any, 0, len(ids))
	placeholders := ""
	for i, id := range ids {
		if i > 0 {
			placeholders += ", "
		}
		placeholders += "?"
		args = append(args, id)
	}
	rows, err := d.db().QueryContext(ctx, d.bind(`SELECT supported.account_id, supported.upstream_model, supported.match_mode
		FROM `+d.table("account_supported_models")+` supported
		WHERE supported.account_id IN (`+placeholders+`)
		ORDER BY supported.account_id ASC, supported.upstream_model ASC`), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item accountscore.SupportedModelInput
		var accountID string
		if err := rows.Scan(&accountID, &item.Model, &item.MatchMode); err != nil {
			return nil, err
		}
		result[accountID] = append(result[accountID], item)
	}
	return result, rows.Err()
}

// publicSupportModelItemsFromBodies 把公开 API 的 supportedModels（exact
// 字符串）与 supportedPatterns（带星原名）合并为支持项输入（§11.5）。
// 支持项存储形态与 wire 一致：prefix 的 upstream_model 就是带末尾星号的
// 完整模式（§5.2 完整模式含星计入长度），因此这里不得去星；语法终审由写面
// buildSupportModelSet 承担。
func publicSupportModelItemsFromBodies(models []string, patterns []string) []accountscore.SupportedModelInput {
	items := make([]accountscore.SupportedModelInput, 0, len(models)+len(patterns))
	for _, model := range models {
		trimmed := strings.TrimSpace(model)
		if trimmed == "" {
			continue
		}
		items = append(items, accountscore.SupportedModelInput{Model: trimmed, MatchMode: accountscore.SupportMatchModeExact})
	}
	for _, pattern := range patterns {
		trimmed := strings.TrimSpace(pattern)
		if trimmed == "" {
			continue
		}
		items = append(items, accountscore.SupportedModelInput{Model: trimmed, MatchMode: accountscore.SupportMatchModePrefix})
	}
	return items
}

// parsePublicSupportPatterns 解析 supportedPatterns 数组：字符串数组、单项
// 2..200 字符（星号前至少 1 个字符）、必须以单个末尾星号结尾（带星原名契约），
// 返回带星原名数组（支持项 upstream_model 原样存储，§5.2；存储层再按 200 UTF-8 bytes 校验）。
func parsePublicSupportPatterns(raw any) ([]string, string) {
	items, isList := raw.([]any)
	if !isList {
		return nil, zodInvalidType("array", raw)
	}
	if len(items) > 500 {
		return nil, "Array must contain at most 500 element(s)"
	}
	values := make([]string, 0, len(items))
	for _, item := range items {
		text, isString := item.(string)
		if !isString {
			return nil, zodInvalidType("string", item)
		}
		trimmed := trimSpaces(text)
		if runeLen(trimmed) < 2 || runeLen(trimmed) > 200 || !strings.HasSuffix(trimmed, "*") {
			return nil, "supportedPatterns 条目必须是以单个末尾星号结尾的上游原名，长度 2..200 字符（星号前至少 1 个字符，如 gpt-4o-mini-*）"
		}
		values = append(values, trimmed)
	}
	return values, ""
}

// accountAddBody mirrors accountPushSchema (strict).
type accountAddBody struct {
	TargetUsername    string
	TargetDisplayName *string
	TargetGroupName   string
	ProviderCode      string
	ProfileID         string
	Name              string
	AccountType       string
	BaseURL           string
	APIKey            string
	SupportedModels   *[]string
	// SupportedPatterns 是公开创建面的 prefix 支持项（带星原名数组，§11.5）：
	// 可省略（缺省空）；与 supportedModels 合并后的最终集合非空且 ≥1 exact。
	SupportedPatterns *[]string
	Status            string
	HasStatus         bool
	ConcurrencyLimit  *int
	// RPMLimit 是公开 API 的每分钟请求上限入参（AI账户每分钟请求上限设计 §6.4）：
	// 0..1000000，0 = 不限制，nil = 未提交（缺省落 0）。
	RPMLimit             *int
	Priority             *int
	AvailabilitySchedule any
	HasSchedule          bool
	Notes                *string
	// B1 断点批（设计 §8）：连接集合与健康检查三件套直通管理面创建写链
	// （Store.Create 强校验，缺失由写链按 400 文案列明缺失字段）。
	Connections                     []accounts.ConnectionInput
	HealthCheckConnectionPresetCode *string
	HealthCheckEndpointMode         *string
	HealthCheckModel                *string
	// BackgroundProbeEnabled 是公开 API 的后台自动探测总开关入参（总开关设计
	// §2）：nil = 未提交（缺省开启）；手动模式状态派生（非 disabled 提交收敛
	// active，不落 pending_test）由 accounts 写面统一承载。
	BackgroundProbeEnabled *bool
}

func parseAccountAddBody(body map[string]any) (*accountAddBody, string) {
	allowed := []string{"targetUsername", "targetDisplayName", "targetGroupName", "providerCode",
		"providerProtocolProfileId", "name", "type", "baseUrl", "apiKey", "supportedModels",
		"supportedPatterns",
		"status", "concurrencyLimit", "rpmLimit", "priority", "availabilitySchedule", "notes",
		"connections", "healthCheckConnectionPresetCode", "healthCheckEndpointMode", "healthCheckModel",
		"backgroundProbeEnabled"}
	unknown := strictObjectKeys(body, allowed...)
	if unknown != nil {
		return nil, zodUnrecognizedKeys(unknown...)
	}
	parsed := &accountAddBody{}
	username, issue := requiredTrimmedBody(body, "targetUsername", 2, 80)
	if issue != "" {
		return nil, issue
	}
	parsed.TargetUsername = username
	if bodyHas(body, "targetDisplayName") {
		displayName, issue := optionalTrimmedBody(body, "targetDisplayName", 1, 80)
		if issue != "" {
			return nil, issue
		}
		parsed.TargetDisplayName = displayName
	}
	groupName, issue := requiredTrimmedBody(body, "targetGroupName", 1, 80)
	if issue != "" {
		return nil, issue
	}
	parsed.TargetGroupName = groupName
	providerCode, issue := requiredTrimmedBody(body, "providerCode", 1, 60)
	if issue != "" {
		return nil, issue
	}
	parsed.ProviderCode = providerCode
	profileID, issue := requiredTrimmedBody(body, "providerProtocolProfileId", 1, 120)
	if issue != "" {
		return nil, issue
	}
	parsed.ProfileID = profileID
	name, issue := requiredTrimmedBody(body, "name", 1, 120)
	if issue != "" {
		return nil, issue
	}
	parsed.Name = name
	if bodyHas(body, "type") {
		value, present := body["type"]
		if !present || value == nil {
			return nil, "公开账号接口仅支持 API Key 账户"
		}
		text, isString := value.(string)
		if !isString || text != "api_key" {
			return nil, "公开账号接口仅支持 API Key 账户"
		}
		parsed.AccountType = text
	}
	baseURL, issue := requiredTrimmedBody(body, "baseUrl", 1, 500)
	if issue != "" {
		return nil, issue
	}
	parsed.BaseURL = baseURL
	apiKey, issue := requiredTrimmedBody(body, "apiKey", 1, 1000)
	if issue != "" {
		return nil, issue
	}
	parsed.APIKey = apiKey
	if bodyHas(body, "supportedModels") {
		raw := body["supportedModels"]
		items, isList := raw.([]any)
		if !isList {
			return nil, zodInvalidType("array", raw)
		}
		if len(items) > 500 {
			return nil, "Array must contain at most 500 element(s)"
		}
		values := make([]string, 0, len(items))
		for _, item := range items {
			text, isString := item.(string)
			if !isString {
				return nil, zodInvalidType("string", item)
			}
			trimmed := trimSpaces(text)
			if runeLen(trimmed) < 1 || runeLen(trimmed) > 200 {
				if runeLen(trimmed) < 1 {
					return nil, zodStringMin(1)
				}
				return nil, zodStringMax(200)
			}
			values = append(values, trimmed)
		}
		parsed.SupportedModels = &values
	}
	// supportedPatterns（§11.5 公开创建面）：prefix 支持项带星原名数组，可
	// 省略（缺省空）；显式空数组 = 无 prefix 项。
	if bodyHas(body, "supportedPatterns") {
		values, issue := parsePublicSupportPatterns(body["supportedPatterns"])
		if issue != "" {
			return nil, issue
		}
		parsed.SupportedPatterns = &values
	}
	status, hasStatus, issue := bodyOptionalEnumField(body, "status", []string{"active", "disabled"})
	if issue != "" {
		return nil, issue
	}
	parsed.Status, parsed.HasStatus = status, hasStatus
	// 后台自动探测总开关（总开关设计 §2）：严格布尔，类型门在此；状态派生在
	// accounts 写面承载。
	if bodyHas(body, "backgroundProbeEnabled") && body["backgroundProbeEnabled"] != nil {
		enabled, ok := body["backgroundProbeEnabled"].(bool)
		if !ok {
			return nil, zodInvalidType("boolean", body["backgroundProbeEnabled"])
		}
		parsed.BackgroundProbeEnabled = &enabled
	}
	if bodyHas(body, "concurrencyLimit") && body["concurrencyLimit"] != nil {
		limit, _, issue := bodyOptionalInt(body["concurrencyLimit"], true, 1, 100000)
		if issue != "" {
			return nil, issue
		}
		parsed.ConcurrencyLimit = &limit
	}
	// 每分钟请求上限（设计 §6.4）：0..1000000，0 = 不限制；null 与 add 面其他
	// 数值字段同语义视为未提供。
	if bodyHas(body, "rpmLimit") && body["rpmLimit"] != nil {
		limit, _, issue := bodyOptionalInt(body["rpmLimit"], true, 0, 1000000)
		if issue != "" {
			return nil, issue
		}
		parsed.RPMLimit = &limit
	}
	if bodyHas(body, "priority") && body["priority"] != nil {
		priority, _, issue := bodyOptionalInt(body["priority"], true, 0, 100000)
		if issue != "" {
			return nil, issue
		}
		parsed.Priority = &priority
	}
	if bodyHas(body, "availabilitySchedule") {
		parsed.AvailabilitySchedule, parsed.HasSchedule = body["availabilitySchedule"], true
	}
	if bodyHas(body, "notes") {
		notes, issue := optionalTrimmedBody(body, "notes", 0, 1000)
		if issue != "" {
			return nil, issue
		}
		parsed.Notes = notes
	}
	// B1 断点批（设计 §8）：connections 元素契约与管理面同款（复用
	// accounts.NormalizeConnectionBody，不造第二份解析器）。
	if bodyHas(body, "connections") {
		raw := body["connections"]
		items, isList := raw.([]any)
		if !isList {
			return nil, zodInvalidType("array", raw)
		}
		for _, item := range items {
			object, isObject := item.(map[string]any)
			if !isObject {
				return nil, zodInvalidType("object", item)
			}
			connection, ok := accounts.NormalizeConnectionBody(object)
			if !ok {
				return nil, "connections 条目必须包含 connectionPresetCode、baseUrl、非空 endpointModes 和显式 enabled"
			}
			parsed.Connections = append(parsed.Connections, connection)
		}
	}
	if bodyHas(body, "healthCheckConnectionPresetCode") {
		preset, issue := optionalTrimmedBody(body, "healthCheckConnectionPresetCode", 1, 120)
		if issue != "" {
			return nil, issue
		}
		parsed.HealthCheckConnectionPresetCode = preset
	}
	if bodyHas(body, "healthCheckEndpointMode") {
		mode, issue := optionalTrimmedBody(body, "healthCheckEndpointMode", 1, 60)
		if issue != "" {
			return nil, issue
		}
		parsed.HealthCheckEndpointMode = mode
	}
	if bodyHas(body, "healthCheckModel") {
		model, issue := optionalTrimmedBody(body, "healthCheckModel", 1, 200)
		if issue != "" {
			return nil, issue
		}
		parsed.HealthCheckModel = model
	}
	return parsed, ""
}

func trimSpaces(value string) string {
	out := []rune(value)
	start, end := 0, len(out)
	for start < end && isSpaceRune(out[start]) {
		start++
	}
	for end > start && isSpaceRune(out[end-1]) {
		end--
	}
	return string(out[start:end])
}

func isSpaceRune(char rune) bool {
	return char == ' ' || char == '\t' || char == '\n' || char == '\r' || char == '\v' || char == '\f'
}

func (d *Deps) addAccount(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	parsed, issue := parseAccountAddBody(body)
	if issue != "" {
		kernel.WriteBadRequest(w, issue)
		return
	}
	context := AuthContextFrom(r)
	if context.IsTestToken {
		d.mockAccountPush(w, body)
		return
	}
	// Node order: provider + profile + type validation before any write.
	profile, err := d.requireProviderProfile(r.Context(), parsed.ProviderCode, parsed.ProfileID)
	if err != nil {
		kernel.WriteBadRequest(w, err.Error())
		return
	}
	if err := assertSupportedPushAccountType(parsed.AccountType, profile); err != nil {
		kernel.WriteBadRequest(w, err.Error())
		return
	}
	// Node renders 账户支持模型不能为空 from inside createAccount's
	// transaction; the Go composition runs one transaction per store call, so
	// precheck here to keep a failed push from leaving the auto-created
	// target user/group behind.
	if parsed.SupportedModels == nil || len(normalizedStringList(*parsed.SupportedModels)) == 0 {
		kernel.WriteBadRequest(w, "账户支持模型不能为空，请至少选择一个该 Base URL 支持的模型")
		return
	}
	target, err := d.ensureTargetSystemAccount(r.Context(), parsed.TargetUsername, parsed.TargetDisplayName)
	if err != nil {
		kernel.WriteBadRequest(w, serviceMessage(err, "账号新增失败"))
		return
	}
	if target.Account.Status != "active" {
		kernel.WriteBadRequest(w, "目标用户已停用："+target.Account.Username)
		return
	}
	group, groupCreated, err := d.ensureTargetGroup(r.Context(), target.SystemAccountID, parsed.TargetGroupName)
	if err != nil {
		kernel.WriteBadRequest(w, serviceMessage(err, "账号新增失败"))
		return
	}
	// Duplicate check: same owner + provider + profile + group + name.
	if existing := d.findDuplicateAccount(r.Context(), target.SystemAccountID, parsed.ProviderCode, group.ID, parsed.Name); existing {
		kernelWriteError(w, http.StatusConflict, "账号已存在："+parsed.Name)
		return
	}
	input := accounts.CreateInput{
		ProviderCode:         parsed.ProviderCode,
		Name:                 parsed.Name,
		AccountType:          "api_key",
		Credentials:          accounts.Credentials{"api_key": parsed.APIKey, "base_url": parsed.BaseURL},
		GroupID:              strPtr(group.ID),
		AvailabilitySchedule: nil,
	}
	// B1 断点批（设计 §8）：显式提交的连接集合与健康检查三件套直通创建写链；
	// 公开 API 的外部契约不要求提交 connections，缺省按 vendor + api_key +
	// chat 域从 §1.1/§2 registry 派生（与 OAuth 管理式建户同口径），派生载荷
	// 仍进入 Store.Create 全量校验。
	connections := parsed.Connections
	healthPreset := parsed.HealthCheckConnectionPresetCode
	healthMode := parsed.HealthCheckEndpointMode
	healthModel := parsed.HealthCheckModel
	if len(connections) == 0 {
		baseURL := parsed.BaseURL
		model := ""
		if parsed.SupportedModels != nil {
			if models := normalizedStringList(*parsed.SupportedModels); len(models) > 0 {
				model = models[0]
			}
		}
		defaults, ok := DefaultPublicConnections(parsed.ProviderCode, parsed.ProfileID, baseURL, model)
		if !ok {
			kernel.WriteBadRequest(w, "connection_capability_unsupported: 无法为供应商 "+parsed.ProviderCode+" 派生连接")
			return
		}
		connections = defaults.Connections
		if healthPreset == nil {
			preset := defaults.HealthCheckConnectionPresetCode
			healthPreset = &preset
		}
		if healthMode == nil {
			mode := defaults.HealthCheckEndpointMode
			healthMode = &mode
		}
		if healthModel == nil && model != "" {
			healthModel = &model
		}
	}
	// 档案是唯一入口（与导入链同口径，导入协议 §2）：显式提交的连接与健康
	// 检查连接 preset 必须等于档案在 registry 的唯一 preset，避免「提交
	// general 档案、落 coding 连接」的静默身份错配（缺省派生分支天然同源）。
	expectedPreset, presetOK := publicChatPresetForProfile(parsed.ProviderCode, parsed.ProfileID)
	if !presetOK {
		kernel.WriteBadRequest(w, "供应商未配置协议档案："+parsed.ProviderCode)
		return
	}
	for index, connection := range connections {
		if connection.ConnectionPresetCode != expectedPreset {
			kernel.WriteBadRequest(w, "connections["+strconv.Itoa(index)+"].connectionPresetCode="+
				connection.ConnectionPresetCode+" 与 providerProtocolProfileId="+parsed.ProfileID+
				" 的 preset="+expectedPreset+" 不一致")
			return
		}
	}
	if healthPreset != nil && *healthPreset != expectedPreset {
		kernel.WriteBadRequest(w, "healthCheckConnectionPresetCode="+*healthPreset+
			" 与 providerProtocolProfileId="+parsed.ProfileID+" 的 preset="+expectedPreset+" 不一致")
		return
	}
	input.Connections = connections
	input.HealthCheckConnectionPresetCode = healthPreset
	input.HealthCheckEndpointMode = healthMode
	input.HealthCheckModel = healthModel
	// 支持项 v27（§11.5 公开兼容形状）：supportedModels（exact 字符串）+
	// supportedPatterns（prefix 带星原名）合并为支持项对象集合进创建链
	// buildSupportModelSet（非空 + ≥1 exact 由创建链终审）。
	if parsed.SupportedModels != nil {
		var patterns []string
		if parsed.SupportedPatterns != nil {
			patterns = *parsed.SupportedPatterns
		}
		input.SupportedModelItems = publicSupportModelItemsFromBodies(normalizedStringList(*parsed.SupportedModels), patterns)
	}
	// Node payload: status = input.status === 'disabled' ? 'disabled' :
	// 'pending_test', schedulable = false. 手动模式（backgroundProbeEnabled
	// 显式关闭）由 accounts 写面把 pending_test 哨兵收敛为 active（总开关设计
	// §8：无后台激活路径，真实流量即验收）。
	if parsed.HasStatus && parsed.Status == "disabled" {
		input.Status = accounts.CreationStatus{Status: "disabled", Schedulable: false}
	} else {
		input.Status = accounts.CreationStatus{Status: "pending_test", Schedulable: false}
	}
	input.BackgroundProbeEnabled = parsed.BackgroundProbeEnabled
	input.ConcurrencyLimit = parsed.ConcurrencyLimit
	input.RPMLimit = parsed.RPMLimit
	input.Priority = parsed.Priority
	if parsed.HasSchedule {
		input.AvailabilitySchedule = parsed.AvailabilitySchedule
	}
	input.Notes = parsed.Notes
	created, err := d.AiAccounts.Create(r.Context(), input, accounts.AccessScope{ViewerID: target.SystemAccountID})
	if err != nil {
		d.writeServiceError(w, err, "账号新增失败")
		return
	}
	item := d.readAccountItem(r, created.ID, target.SystemAccountID)
	summary := PublicAccountSummary{}
	if item != nil {
		models, _ := d.loadAccountSupportedModels(r.Context(), []string{created.ID})
		listItem := sanitizeAccountItem(item, models[created.ID])
		summary = listItem.PublicAccountSummary
	}
	d.recordAccountWriteLog(r, context, "account_add", "external_integrations.public_account_add",
		"新增", summary.ID, summary.Name, target, groupCreated,
		map[string]any{"status": summary.Status, "schedulable": summary.Schedulable})
	d.writeStatsCreated(w, map[string]any{
		"action": "created",
		"target": PublicGroupTarget{
			PublicTarget: target.Public,
			GroupID:      group.ID, GroupName: group.Name, GroupCreated: groupCreated,
		},
		"account": summary,
	})
}

// findDuplicateAccount mirrors findTargetAccount: exact-name lookup plus
// provider equality. 目标 schema 不再持久化档案 ID（§2.1），重复判定去掉
// profile 维度（同 owner + vendor + 分组 + 名称）。ExactName 走精确匹配：
// 不能用 Keyword 的包含匹配做候选窗口，否则同子串候选超过页大小会漏掉精确
// 同名行并落到唯一索引冲突（500）。
func (d *Deps) findDuplicateAccount(ctx context.Context, ownerID, providerCode, groupID, name string) bool {
	result, err := d.AiAccounts.ListPage(ctx, accounts.AccessScope{ViewerID: ownerID}, accounts.ListOptions{
		Page: 1, PageSize: 20, ExactName: name,
		ProviderCode: providerCode, GroupID: groupID,
	})
	if err != nil {
		return false
	}
	for index := range result.Items {
		item := result.Items[index]
		if item.ProviderCode == providerCode && sameText(item.Name, name) {
			return true
		}
	}
	return false
}

// readAccountItem re-reads one account row for the response projection.
func (d *Deps) readAccountItem(r *http.Request, accountID, ownerID string) *accounts.ListItem {
	result, err := d.AiAccounts.ListPage(r.Context(), accounts.AccessScope{ViewerID: ownerID}, accounts.ListOptions{IDs: []string{accountID}, Page: 1, PageSize: 1})
	if err != nil {
		return nil
	}
	for index := range result.Items {
		if result.Items[index].ID == accountID {
			return &result.Items[index]
		}
	}
	return nil
}

// accountUpdateBody mirrors accountUpdateSchema (strict + refine).
type accountUpdateBody struct {
	AccountID          string
	TargetUsername     string
	HasTarget          bool
	TargetGroupName    string
	HasGroupName       bool
	ProviderCode       string
	HasProvider        bool
	ProfileID          string
	HasProfileID       bool
	Name               *string
	HasName            bool
	AccountType        string
	HasType            bool
	BaseURL            *string
	HasBaseURL         bool
	APIKey             *string
	HasAPIKey          bool
	SupportedModels    *[]string
	HasSupportedModels bool
	// SupportedPatterns 是公开更新面的 prefix 支持项（带星原名数组，§11.5）：
	// 省略 = 保留现有 prefix 项；显式数组整组替换；空数组清空全部 prefix。
	SupportedPatterns    *[]string
	HasSupportedPatterns bool
	// HealthCheckModel 是公开更新面的检查模型入参（§11.5）：可选；显式提交
	// 必须是最终集合 exact 支持项；省略时由 PatchInput 的重派生语义承载
	// （registry 默认 exact ∩ 最终集合，再退首个 exact）。
	HealthCheckModel    *string
	HasHealthCheckModel bool
	Status              string
	HasStatus           bool
	// BackgroundProbeEnabled 是公开 API 更新面的后台自动探测总开关入参（总开关
	// 设计 §2）：经 accounts.PatchInput 走统一翻转语义（实例拒绝 / 媒体域忽略 /
	// 状态归一化），与编辑面同链。
	BackgroundProbeEnabled *bool
	ConcurrencyLimit       *int
	HasConcurrencyLimit    bool
	// RPMLimit 是公开 API 更新面的每分钟请求上限入参（设计 §6.4）：0..1000000，
	// 0 = 解除限制；经 accounts.PatchInput 走统一校验与授权实例守卫。
	RPMLimit             *int
	HasRPMLimit          bool
	Priority             *int
	HasPriority          bool
	AvailabilitySchedule any
	HasSchedule          bool
	Notes                *string
	HasNotes             bool
}

var accountUpdateMutableFields = []string{"name", "baseUrl", "apiKey", "supportedModels", "supportedPatterns",
	"healthCheckModel", "status",
	"backgroundProbeEnabled",
	"concurrencyLimit", "rpmLimit", "priority", "availabilitySchedule", "notes"}

func parseAccountUpdateBody(body map[string]any) (*accountUpdateBody, string) {
	allowed := []string{"accountId", "targetUsername", "targetGroupName", "providerCode",
		"providerProtocolProfileId", "name", "type", "baseUrl", "apiKey", "supportedModels",
		"supportedPatterns", "healthCheckModel",
		"status", "backgroundProbeEnabled", "concurrencyLimit", "rpmLimit", "priority", "availabilitySchedule", "notes"}
	unknown := strictObjectKeys(body, allowed...)
	if unknown != nil {
		return nil, zodUnrecognizedKeys(unknown...)
	}
	parsed := &accountUpdateBody{}
	accountID, issue := requiredTrimmedBody(body, "accountId", 1, 120)
	if issue != "" {
		return nil, issue
	}
	parsed.AccountID = accountID
	if bodyHas(body, "targetUsername") {
		username, issue := requiredTrimmedBody(body, "targetUsername", 2, 80)
		if issue != "" {
			return nil, issue
		}
		parsed.TargetUsername, parsed.HasTarget = username, true
	}
	if bodyHas(body, "targetGroupName") {
		groupName, issue := optionalTrimmedBody(body, "targetGroupName", 1, 80)
		if issue != "" {
			return nil, issue
		}
		if groupName != nil {
			parsed.TargetGroupName, parsed.HasGroupName = *groupName, true
		}
	}
	if bodyHas(body, "providerCode") {
		providerCode, issue := optionalTrimmedBody(body, "providerCode", 1, 60)
		if issue != "" {
			return nil, issue
		}
		if providerCode != nil {
			parsed.ProviderCode, parsed.HasProvider = *providerCode, true
		}
	}
	if bodyHas(body, "providerProtocolProfileId") {
		profileID, issue := optionalTrimmedBody(body, "providerProtocolProfileId", 1, 120)
		if issue != "" {
			return nil, issue
		}
		if profileID != nil {
			parsed.ProfileID, parsed.HasProfileID = *profileID, true
		}
	}
	if bodyHas(body, "name") {
		name, issue := optionalTrimmedBody(body, "name", 1, 120)
		if issue != "" {
			return nil, issue
		}
		parsed.Name, parsed.HasName = name, true
	}
	if bodyHas(body, "type") {
		value := body["type"]
		text, isString := value.(string)
		if !isString || text != "api_key" {
			return nil, "公开账号接口仅支持 API Key 账户"
		}
		parsed.AccountType, parsed.HasType = text, true
	}
	if bodyHas(body, "baseUrl") {
		baseURL, issue := optionalTrimmedBody(body, "baseUrl", 1, 500)
		if issue != "" {
			return nil, issue
		}
		parsed.BaseURL, parsed.HasBaseURL = baseURL, true
	}
	if bodyHas(body, "apiKey") {
		apiKey, issue := optionalTrimmedBody(body, "apiKey", 1, 1000)
		if issue != "" {
			return nil, issue
		}
		parsed.APIKey, parsed.HasAPIKey = apiKey, true
	}
	if bodyHas(body, "supportedModels") {
		raw := body["supportedModels"]
		items, isList := raw.([]any)
		if !isList {
			return nil, zodInvalidType("array", raw)
		}
		if len(items) > 500 {
			return nil, "Array must contain at most 500 element(s)"
		}
		values := make([]string, 0, len(items))
		for _, item := range items {
			text, isString := item.(string)
			if !isString {
				return nil, zodInvalidType("string", item)
			}
			trimmed := trimSpaces(text)
			if runeLen(trimmed) < 1 || runeLen(trimmed) > 200 {
				if runeLen(trimmed) < 1 {
					return nil, zodStringMin(1)
				}
				return nil, zodStringMax(200)
			}
			values = append(values, trimmed)
		}
		parsed.SupportedModels, parsed.HasSupportedModels = &values, true
	}
	// supportedPatterns（§11.5 公开更新面）：省略 = 保留现有 prefix 项；显式
	// 数组整组替换；空数组清空全部 prefix。
	if bodyHas(body, "supportedPatterns") {
		values, issue := parsePublicSupportPatterns(body["supportedPatterns"])
		if issue != "" {
			return nil, issue
		}
		parsed.SupportedPatterns, parsed.HasSupportedPatterns = &values, true
	}
	if bodyHas(body, "healthCheckModel") {
		model, issue := optionalTrimmedBody(body, "healthCheckModel", 1, 200)
		if issue != "" {
			return nil, issue
		}
		parsed.HealthCheckModel, parsed.HasHealthCheckModel = model, true
	}
	if bodyHas(body, "status") {
		status, _, issue := bodyOptionalEnumField(body, "status", []string{"active", "disabled"})
		if issue != "" {
			return nil, issue
		}
		parsed.Status, parsed.HasStatus = status, true
	}
	// 后台自动探测总开关（总开关设计 §2）：严格布尔，类型门在此；翻转语义在
	// accounts.Patch 内统一承载。
	if bodyHas(body, "backgroundProbeEnabled") {
		if body["backgroundProbeEnabled"] == nil {
			return nil, zodInvalidType("boolean", nil)
		}
		enabled, ok := body["backgroundProbeEnabled"].(bool)
		if !ok {
			return nil, zodInvalidType("boolean", body["backgroundProbeEnabled"])
		}
		parsed.BackgroundProbeEnabled = &enabled
	}
	if bodyHas(body, "concurrencyLimit") {
		if body["concurrencyLimit"] == nil {
			return nil, zodInvalidType("number", nil)
		}
		limit, _, issue := bodyOptionalInt(body["concurrencyLimit"], true, 1, 100000)
		if issue != "" {
			return nil, issue
		}
		parsed.ConcurrencyLimit, parsed.HasConcurrencyLimit = &limit, true
	}
	// 每分钟请求上限（设计 §6.4）：0..1000000，0 = 解除限制；null 与 update 面
	// concurrencyLimit 同语义按类型错误拒绝。
	if bodyHas(body, "rpmLimit") {
		if body["rpmLimit"] == nil {
			return nil, zodInvalidType("number", nil)
		}
		limit, _, issue := bodyOptionalInt(body["rpmLimit"], true, 0, 1000000)
		if issue != "" {
			return nil, issue
		}
		parsed.RPMLimit, parsed.HasRPMLimit = &limit, true
	}
	if bodyHas(body, "priority") {
		if body["priority"] == nil {
			return nil, zodInvalidType("number", nil)
		}
		priority, _, issue := bodyOptionalInt(body["priority"], true, 0, 100000)
		if issue != "" {
			return nil, issue
		}
		parsed.Priority, parsed.HasPriority = &priority, true
	}
	if bodyHas(body, "availabilitySchedule") {
		parsed.AvailabilitySchedule, parsed.HasSchedule = body["availabilitySchedule"], true
	}
	if bodyHas(body, "notes") {
		notes, issue := optionalTrimmedBody(body, "notes", 0, 1000)
		if issue != "" {
			return nil, issue
		}
		parsed.Notes, parsed.HasNotes = notes, true
	}
	if !hasAnyField(body, accountUpdateMutableFields) {
		return nil, "账号修改至少提供一个要修改的字段"
	}
	return parsed, ""
}

const publicAccountConcurrentChangeMessage = "账号配置已发生并发变更，请重试"

func (d *Deps) updateAccount(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	parsed, issue := parseAccountUpdateBody(body)
	if issue != "" {
		kernel.WriteBadRequest(w, issue)
		return
	}
	context := AuthContextFrom(r)
	if context.IsTestToken {
		d.mockAccountPush(w, body)
		return
	}
	owner, err := d.findAccountOwnerByID(r.Context(), parsed.AccountID)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	if owner == nil {
		d.writeNotFoundEnvelope(w, "账号不存在")
		return
	}
	target, targetErr := d.resolveOwnedTarget(r.Context(), parsed.TargetUsername, parsed.HasTarget, owner)
	if targetErr != nil || target == nil {
		d.writeNotFoundEnvelope(w, "账号不存在")
		return
	}
	if target.Account.Status != "active" {
		kernel.WriteBadRequest(w, "目标用户已停用："+target.Account.Username)
		return
	}
	access := accounts.AccessScope{ViewerID: target.SystemAccountID}
	basic, err := d.AiAccounts.FindEditBasicDetail(r.Context(), parsed.AccountID, access)
	if err != nil {
		kernel.WriteBadRequest(w, serviceMessage(err, "账号修改失败"))
		return
	}
	if basic == nil {
		d.writeNotFoundEnvelope(w, "账号不存在")
		return
	}
	if basic.Type != "api_key" {
		kernel.WriteBadRequest(w, "公开账号修改仅支持 API Key 账户")
		return
	}
	// 目标 schema（§2.1）accounts 不再持久化档案 ID：档案身份由该账户健康检查
	// 连接的 preset 派生（FindEditBasicDetail），update 的类型校验按账户真实档案
	// 进行，不再用 vendor 默认档案，避免 coding/anthropic 档账户被误判。仅当
	// 提交 type 需要类型校验时才解析档案：存量行可能没有健康检查连接（档案
	// 空串），普通字段更新不得因此被拒绝。
	if parsed.HasType {
		profile, err := d.requireProviderProfile(r.Context(), basic.ProviderCode, basic.ProviderProtocolProfileID)
		if err != nil {
			kernel.WriteBadRequest(w, err.Error())
			return
		}
		if err := assertSupportedPushAccountType(parsed.AccountType, profile); err != nil {
			kernel.WriteBadRequest(w, err.Error())
			return
		}
	}
	group, groupErr := d.resolveAccountGroupFilter(r, parsed, basic, access)
	if groupErr != nil {
		kernel.WriteBadRequest(w, groupErr.Error())
		return
	}
	input := accounts.PatchInput{ExpectedConfigRevision: basic.ConfigRevision}
	if parsed.HasName && parsed.Name != nil {
		input.Name = parsed.Name
	}
	if parsed.HasAPIKey || parsed.HasBaseURL {
		credentials := accounts.Credentials{}
		for key, value := range basic.Credentials {
			credentials[key] = value
		}
		apiKey := valueOrEmpty(parsed.APIKey, credentials["api_key"])
		baseURL := valueOrEmpty(parsed.BaseURL, credentials["base_url"])
		if baseURL == "" {
			kernel.WriteBadRequest(w, "Base URL 不能为空")
			return
		}
		if apiKey == "" {
			kernel.WriteBadRequest(w, "API Key 不能为空")
			return
		}
		credentials["api_key"] = apiKey
		credentials["base_url"] = baseURL
		input.Credentials = credentials
		input.CredentialsPresent = true
		// T96-①：公开 API 改 baseUrl 必须整集合提交连接行（网关拨号事实源 =
		// account_connections.base_url）——否则凭据域与连接域分叉，健康检查与
		// 网关继续拨旧域名（BUG-0341 同型）。preset/modes 沿用账户现有连接行，
		// 不做缺省派生（避免重置用户定制的请求形态）；仅改 apiKey 时同值幂等。
		// 无连接行的异常存量账户 fail closed。
		if basic.ConnectionPresetCode == "" || len(basic.ConnectionEndpointModes) == 0 {
			kernel.WriteBadRequest(w, "账户缺少连接事实，无法更新 Base URL；请改用管理面编辑或先补建连接")
			return
		}
		input.Connections = []accounts.ConnectionInput{{
			ConnectionPresetCode: basic.ConnectionPresetCode,
			BaseURL:              baseURL,
			EndpointModes:        append([]string(nil), basic.ConnectionEndpointModes...),
			Enabled:              true,
		}}
		input.ConnectionsPresent = true
	}
	if parsed.HasSupportedModels || parsed.HasSupportedPatterns {
		// 支持项 v27（§11.5 公开兼容形状）：supportedModels 替换 exact 子集、
		// supportedPatterns 替换 prefix 子集，各自省略保留该子集现值；合并后
		// 整组替换（buildSupportModelSet 终审非空 + ≥1 exact）。
		exactNames := []string{}
		prefixNames := []string{}
		for _, item := range basic.SupportedModels {
			if item.MatchMode == accountscore.SupportMatchModePrefix {
				if !parsed.HasSupportedPatterns {
					prefixNames = append(prefixNames, item.Model)
				}
			} else if !parsed.HasSupportedModels {
				exactNames = append(exactNames, item.Model)
			}
		}
		if parsed.HasSupportedModels {
			exactNames = normalizedStringList(*parsed.SupportedModels)
		}
		if parsed.HasSupportedPatterns {
			prefixNames = *parsed.SupportedPatterns
		}
		input.SupportedModelItems = publicSupportModelItemsFromBodies(exactNames, prefixNames)
		input.SupportedModelsPresent = true
	}
	if parsed.HasHealthCheckModel && parsed.HealthCheckModel != nil {
		input.HealthCheckModel = parsed.HealthCheckModel
	}
	// 公开更新面的检查模型重派生语义（§11.5）：省略 healthCheckModel 且现行
	// 检查模型不在最终 exact 集合时，同一事务内按 registry vendor × domain
	// 默认 exact 具体名、再退首个 exact 重派生；最终无 exact 由写链 400。
	input.HealthCheckRederiveOnShrink = true
	if defaults, ok := contracts.ConnectorDefaultExactModelNames(basic.ProviderCode, basic.CapabilityDomain); ok {
		input.HealthCheckRegistryDefaultModels = defaults
	}
	if parsed.HasStatus {
		// T91-3（B1-10）：schedulable 由状态派生（active→可调度、disabled→关闭），
		// 公开面不再显式传该入参。
		status := "active"
		if parsed.Status == "disabled" {
			status = "disabled"
		}
		input.Status = &status
	}
	if parsed.BackgroundProbeEnabled != nil {
		input.BackgroundProbeEnabled = parsed.BackgroundProbeEnabled
	}
	if parsed.HasConcurrencyLimit {
		input.ConcurrencyLimit = parsed.ConcurrencyLimit
	}
	if parsed.HasRPMLimit {
		input.RPMLimit = parsed.RPMLimit
	}
	if parsed.HasPriority {
		priority := 0
		if parsed.Priority != nil {
			priority = *parsed.Priority
		}
		input.Priority = &priority
	}
	if parsed.HasNotes {
		input.Notes = parsed.Notes
	}
	if parsed.HasSchedule {
		input.AvailabilitySchedule = parsed.AvailabilitySchedule
		input.AvailabilitySchedulePresent = true
	}
	// 3-attempt CAS retry loop (retryPublicAccountUpdateAfterConfigConflict).
	var changed *accounts.PatchResult
	for attempt := 1; attempt <= 3; attempt++ {
		result, patchErr := d.AiAccounts.Patch(r.Context(), parsed.AccountID, input, access)
		if patchErr == nil {
			changed = result
			break
		}
		var revision *accounts.RevisionConflictError
		if !errors.As(patchErr, &revision) {
			// v27 冲突码（account_support_item_in_use /
			// account_public_model_conflict）经 writeServiceError 渲染 409，
			// 其余校验错误 400（§11.5/§11.6）。
			d.writeServiceError(w, patchErr, "账号修改失败")
			return
		}
		if attempt == 3 {
			kernelWriteError(w, http.StatusConflict, publicAccountConcurrentChangeMessage)
			return
		}
		// Re-read the current revision like the Node retry path.
		reloaded, readErr := d.AiAccounts.FindEditBasicDetail(r.Context(), parsed.AccountID, access)
		if readErr != nil || reloaded == nil {
			kernelWriteBadRequest(w, serviceMessage(readErr, "账号修改失败"))
			return
		}
		basic = reloaded
		input.ExpectedConfigRevision = basic.ConfigRevision
	}
	if changed == nil {
		d.writeNotFoundEnvelope(w, "账号不存在")
		return
	}
	item := d.readAccountItem(r, parsed.AccountID, target.SystemAccountID)
	summary := PublicAccountSummary{}
	if item != nil {
		models, _ := d.loadAccountSupportedModels(r.Context(), []string{parsed.AccountID})
		summary = sanitizeAccountItem(item, models[parsed.AccountID]).PublicAccountSummary
	}
	d.recordAccountWriteLog(r, context, "account_update", "external_integrations.public_account_update",
		"修改", summary.ID, summary.Name, target, false,
		map[string]any{"status": summary.Status, "schedulable": summary.Schedulable})
	groupID := ""
	groupName := ""
	if group != nil {
		groupID = group.ID
		groupName = group.Name
	} else if summary.BoundGroupID != nil {
		groupID = *summary.BoundGroupID
	}
	if groupName == "" && summary.BoundGroupName != nil {
		groupName = *summary.BoundGroupName
	}
	d.writeStatsEnvelope(w, map[string]any{
		"action": "updated",
		"target": PublicGroupTarget{
			PublicTarget: target.Public,
			GroupID:      groupID, GroupName: groupName, GroupCreated: false,
		},
		"account": summary,
	})
}

// resolveAccountGroupFilter mirrors resolvePublicAccountGroupFilterAsync.
func (d *Deps) resolveAccountGroupFilter(r *http.Request, parsed *accountUpdateBody, basic *accounts.EditBasicDetail, access accounts.AccessScope) (*accounts.ListItem, error) {
	if parsed.HasProvider && parsed.ProviderCode != basic.ProviderCode {
		return nil, errors.New("账号不存在")
	}
	profileCode := basic.ProviderCode
	if parsed.HasProvider && parsed.ProviderCode != "" {
		profileCode = parsed.ProviderCode
	}
	if parsed.HasProfileID && parsed.ProfileID != "" {
		if _, err := d.requireProviderProfile(r.Context(), profileCode, parsed.ProfileID); err != nil {
			return nil, err
		}
		// accounts 不再持久化档案 ID：请求档案必须等于该账户健康检查连接派生的
		// 真实档案身份，否则视为找不到该账户（保持公开 API 防误删/防误改语义）。
		if parsed.ProfileID != basic.ProviderProtocolProfileID {
			return nil, errors.New("账号不存在")
		}
	}
	if !parsed.HasGroupName || parsed.TargetGroupName == "" {
		if basic.BoundGroupID == nil {
			return nil, nil
		}
		return d.readAccountGroupItem(r, access, *basic.BoundGroupID)
	}
	existing, err := d.findExistingTargetGroup(r.Context(), access.ViewerID, parsed.TargetGroupName)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, errors.New("账号不存在")
	}
	// The account must actually belong to that group.
	result, err := d.AiAccounts.ListPage(r.Context(), access, accounts.ListOptions{
		IDs: []string{basic.ID}, Page: 1, PageSize: 1,
		ProviderCode: basic.ProviderCode,
		GroupID:      existing.ID,
	})
	if err != nil {
		return nil, err
	}
	found := false
	for index := range result.Items {
		if result.Items[index].ID == basic.ID {
			found = true
		}
	}
	if !found {
		return nil, errors.New("账号不存在")
	}
	return d.readAccountGroupItem(r, access, existing.ID)
}

func (d *Deps) readAccountGroupItem(r *http.Request, access accounts.AccessScope, groupID string) (*accounts.ListItem, error) {
	// Node resolves the group summary via findGroupSummary; the public target
	// only needs id/name, both carried by the bound-group projection.
	result, err := d.AiAccounts.ListPage(r.Context(), access, accounts.ListOptions{GroupID: groupID, Page: 1, PageSize: 1})
	if err != nil {
		return nil, err
	}
	if len(result.Items) == 0 {
		// The group exists even when no account is bound; return an empty
		// projection carrier.
		return &accounts.ListItem{BoundGroupID: strPtr(groupID)}, nil
	}
	item := &result.Items[0]
	return item, nil
}

func valueOrEmpty(override *string, current any) string {
	if override != nil {
		return *override
	}
	if text, isString := current.(string); isString {
		return trimSpaces(text)
	}
	return ""
}

// accountDeleteBody mirrors accountDeleteSchema (strict).
type accountDeleteBody struct {
	AccountID       string
	TargetUsername  string
	HasTarget       bool
	TargetGroupName string
	HasGroupName    bool
	ProviderCode    string
	HasProvider     bool
	ProfileID       string
	HasProfileID    bool
}

func parseAccountDeleteBody(body map[string]any) (*accountDeleteBody, string) {
	unknown := strictObjectKeys(body, "accountId", "targetUsername", "targetGroupName", "providerCode", "providerProtocolProfileId")
	if unknown != nil {
		return nil, zodUnrecognizedKeys(unknown...)
	}
	parsed := &accountDeleteBody{}
	accountID, issue := requiredTrimmedBody(body, "accountId", 1, 120)
	if issue != "" {
		return nil, issue
	}
	parsed.AccountID = accountID
	if bodyHas(body, "targetUsername") {
		username, issue := requiredTrimmedBody(body, "targetUsername", 2, 80)
		if issue != "" {
			return nil, issue
		}
		parsed.TargetUsername, parsed.HasTarget = username, true
	}
	if bodyHas(body, "targetGroupName") {
		groupName, issue := optionalTrimmedBody(body, "targetGroupName", 1, 80)
		if issue != "" {
			return nil, issue
		}
		if groupName != nil {
			parsed.TargetGroupName, parsed.HasGroupName = *groupName, true
		}
	}
	if bodyHas(body, "providerCode") {
		providerCode, issue := optionalTrimmedBody(body, "providerCode", 1, 60)
		if issue != "" {
			return nil, issue
		}
		if providerCode != nil {
			parsed.ProviderCode, parsed.HasProvider = *providerCode, true
		}
	}
	if bodyHas(body, "providerProtocolProfileId") {
		profileID, issue := optionalTrimmedBody(body, "providerProtocolProfileId", 1, 120)
		if issue != "" {
			return nil, issue
		}
		if profileID != nil {
			parsed.ProfileID, parsed.HasProfileID = *profileID, true
		}
	}
	return parsed, ""
}

func (d *Deps) deleteAccount(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	parsed, issue := parseAccountDeleteBody(body)
	if issue != "" {
		kernel.WriteBadRequest(w, issue)
		return
	}
	context := AuthContextFrom(r)
	if context.IsTestToken {
		d.mockAccountDelete(w, body)
		return
	}
	owner, err := d.findAccountOwnerByID(r.Context(), parsed.AccountID)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	if owner == nil {
		d.writeAccountNotFoundDelete(w, parsed)
		return
	}
	target, targetErr := d.resolveOwnedTarget(r.Context(), parsed.TargetUsername, parsed.HasTarget, owner)
	if targetErr != nil || target == nil {
		d.writeAccountNotFoundDelete(w, parsed)
		return
	}
	if target.Account.Status != "active" {
		kernel.WriteBadRequest(w, "目标用户已停用："+target.Account.Username)
		return
	}
	access := accounts.AccessScope{ViewerID: target.SystemAccountID}
	basic, err := d.AiAccounts.FindEditBasicDetail(r.Context(), parsed.AccountID, access)
	if err != nil {
		kernel.WriteBadRequest(w, serviceMessage(err, "账号删除失败"))
		return
	}
	if basic == nil {
		d.writeAccountNotFoundDelete(w, parsed)
		return
	}
	if basic.Type != "api_key" {
		kernel.WriteBadRequest(w, "公开账号删除仅支持 API Key 账户")
		return
	}
	if _, err := d.resolveAccountGroupFilter(r, &accountUpdateBody{
		TargetUsername: parsed.TargetUsername, HasTarget: parsed.HasTarget,
		TargetGroupName: parsed.TargetGroupName, HasGroupName: parsed.HasGroupName,
		ProviderCode: parsed.ProviderCode, HasProvider: parsed.HasProvider,
		ProfileID: parsed.ProfileID, HasProfileID: parsed.HasProfileID,
	}, basic, access); err != nil {
		kernelWriteBadRequest(w, err.Error())
		return
	}
	deleted, err := d.AiAccounts.Delete(r.Context(), parsed.AccountID, access)
	if err != nil {
		kernelWriteBadRequest(w, serviceMessage(err, "账号删除失败"))
		return
	}
	if !deleted {
		kernelWriteBadRequest(w, "目标账号无法删除，可能正在作为授权实例使用")
		return
	}
	models, _ := d.loadAccountSupportedModels(r.Context(), []string{parsed.AccountID})
	summary := sanitizeAccountItem(&accounts.ListItem{
		ID: basic.ID, Name: basic.Name, ProviderCode: basic.ProviderCode,
		ProviderProtocolProfileID: basic.ProviderProtocolProfileID,
		ProtocolCode:              basic.ProtocolCode, ProtocolVersion: basic.ProtocolVersion,
		Type: basic.Type, ClientCompatibility: basic.ClientCompatibility,
		Status: basic.Status, BoundGroupID: basic.BoundGroupID, BoundGroupName: basic.BoundGroupName,
	}, models[parsed.AccountID]).PublicAccountSummary
	d.recordAccountDeleteLog(r, context, summary.ID, summary.Name, target, parsed)
	groupID := ""
	groupName := parsed.TargetGroupName
	if basic.BoundGroupID != nil {
		groupID = *basic.BoundGroupID
	}
	if groupName == "" && basic.BoundGroupName != nil {
		groupName = *basic.BoundGroupName
	}
	d.writeStatsEnvelope(w, map[string]any{
		"action": "deleted",
		"target": PublicGroupTarget{
			PublicTarget: target.Public,
			GroupID:      groupID, GroupName: groupName, GroupCreated: false,
		},
		"account": summary,
	})
}

// writeAccountNotFoundDelete mirrors notFoundAccountDeleteResponse (200).
func (d *Deps) writeAccountNotFoundDelete(w http.ResponseWriter, parsed *accountDeleteBody) {
	target := PublicGroupTarget{
		PublicTarget: emptyTarget(parsed.TargetUsername),
		GroupName:    parsed.TargetGroupName,
	}
	d.writeStatsEnvelope(w, map[string]any{
		"action": "not_found", "target": target, "account": nil,
	})
}
