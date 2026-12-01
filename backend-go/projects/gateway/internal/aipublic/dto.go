// Public response envelopes and sanitize helpers, ported from
// external-public-account-push.sanitize.ts and
// external-public-route-strategy.sanitize.ts. The public payloads are strict
// field subsets of the management DTOs; generatedAt is RFC3339 UTC "now".
package aipublic

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/apikeys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/groups"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/routestrategies"
)

// PublicTarget mirrors the target summary shared by every public response.
type PublicTarget struct {
	Username        string `json:"username"`
	DisplayName     string `json:"displayName"`
	SystemAccountID string `json:"systemAccountId"`
	Created         bool   `json:"created"`
}

// PublicGroupTarget adds the group projection account add/delete carry.
type PublicGroupTarget struct {
	PublicTarget
	GroupID      string `json:"groupId"`
	GroupName    string `json:"groupName"`
	GroupCreated bool   `json:"groupCreated"`
}

// PublicGroupSummary 是公开分组脱敏摘要；组无 provider 维度（供应商解耦
// 设计 §8），响应不携带 providerCode。
type PublicGroupSummary struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description *string `json:"description,omitempty"`
	Enabled     bool    `json:"enabled"`
	GroupType   string  `json:"groupType"`
	IsDefault   bool    `json:"isDefault"`
}

// PublicBindingSummary mirrors PublicRouteStrategyGroupBindingSummary（组无
// provider 维度，设计 §8：公开策略绑定不携带 providerCode）。
type PublicBindingSummary struct {
	ID           string  `json:"id"`
	GroupID      string  `json:"groupId"`
	GroupName    *string `json:"groupName,omitempty"`
	Priority     int     `json:"priority"`
	Weight       int     `json:"weight"`
	Status       string  `json:"status"`
	GroupEnabled bool    `json:"groupEnabled"`
}

// PublicStrategySummary mirrors PublicRouteStrategySummary.
type PublicStrategySummary struct {
	ID                  string                 `json:"id"`
	Name                string                 `json:"name"`
	Description         *string                `json:"description,omitempty"`
	Mode                string                 `json:"mode"`
	Status              string                 `json:"status"`
	IsDefault           bool                   `json:"isDefault"`
	NormalRoutingConfig any                    `json:"normalRoutingConfig,omitempty"`
	GroupBindings       []PublicBindingSummary `json:"groupBindings"`
	APIKeyCount         int                    `json:"apiKeyCount,omitempty"`
	CreatedAt           string                 `json:"createdAt"`
	UpdatedAt           string                 `json:"updatedAt"`
}

// PublicApiKeySummary mirrors PublicApiKeySummary.
type PublicApiKeySummary struct {
	ID                   string  `json:"id"`
	Name                 string  `json:"name"`
	KeyPrefix            string  `json:"keyPrefix"`
	Key                  *string `json:"key,omitempty"`
	Status               string  `json:"status"`
	RouteStrategyID      string  `json:"routeStrategyId"`
	RouteStrategyName    *string `json:"routeStrategyName,omitempty"`
	RouteStrategyMode    *string `json:"routeStrategyMode,omitempty"`
	RouteStrategyStatus  *string `json:"routeStrategyStatus,omitempty"`
	ExpiresAt            *string `json:"expiresAt,omitempty"`
	AvailabilitySchedule any     `json:"availabilitySchedule,omitempty"`
	// 单 IP 并发上限（API Key 单 IP 并发限制设计 §2.1）：0 关闭，1..1000000
	// 生效，超限固定 429；与内面 ApiKeyListItem 同字段同语义。
	ClientIPConcurrencyLimit int `json:"clientIpConcurrencyLimit"`
	// 调度偏好绑定投影（P1）：与内面 ApiKeyListItem 同规则，null = 历史沿
	// 用策略路由（迁移期）；摘要不返回完整速度参数。
	SchedulingPreferenceID      *string `json:"schedulingPreferenceId"`
	SchedulingPreferenceName    *string `json:"schedulingPreferenceName"`
	SchedulingPreferenceBuiltIn *bool   `json:"schedulingPreferenceBuiltIn"`
	// 安全策略绑定投影（批A，§4.2）：与内面 ApiKeyListItem 同规则，创建缺省
	// /null 即内置固定 ID；存量行 NULL 回显 null 由前端按内置行渲染。
	SecurityPolicyID      *string `json:"securityPolicyId"`
	SecurityPolicyName    *string `json:"securityPolicyName"`
	SecurityPolicyBuiltIn *bool   `json:"securityPolicyBuiltIn"`
}

// PublicAccountSummary mirrors PublicAccountPushResponse.account.
type PublicAccountSummary struct {
	ID                        string  `json:"id"`
	Name                      string  `json:"name"`
	ProviderCode              string  `json:"providerCode"`
	ProviderProtocolProfileID *string `json:"providerProtocolProfileId,omitempty"`
	ProtocolCode              *string `json:"protocolCode,omitempty"`
	ProtocolVersion           *string `json:"protocolVersion,omitempty"`
	ProtocolFamily            string  `json:"protocolFamily"`
	// ProtocolFace 是账户协议（revision 41 起全表非空；公开新建 chat 账户缺省取
	// 档案首个声明协议）：公开投影只读回显。
	ProtocolFace        string `json:"protocolFace"`
	ClientCompatibility string `json:"clientCompatibility"`
	Status              string `json:"status"`
	// SupportedModels 只承载 match_mode=exact 支持项名字；prefix 项按带星
	// 原名进 SupportedPatterns（自定义模型与模型映射设计 §11.5 公开兼容形状）。
	SupportedModels      []string `json:"supportedModels,omitempty"`
	SupportedPatterns    []string `json:"supportedPatterns,omitempty"`
	BoundGroupID         *string  `json:"boundGroupId,omitempty"`
	BoundGroupName       *string  `json:"boundGroupName,omitempty"`
	Schedulable          bool     `json:"schedulable"`
	AvailabilitySchedule any      `json:"availabilitySchedule,omitempty"`
}

// PublicAccountListItem adds the list-only concurrency/priority fields.
type PublicAccountListItem struct {
	PublicAccountSummary
	ConcurrencyLimit int `json:"concurrencyLimit"`
	// RPMLimit 是公开列表的每分钟请求上限投影（AI账户每分钟请求上限设计 §6.4）：
	// 恒输出，0 = 不限制，与 ConcurrencyLimit 同暴露面。
	RPMLimit int `json:"rpmLimit"`
	Priority int `json:"priority"`
}

func (d *Deps) generatedAt() string {
	return d.clock().UTC().Format(time.RFC3339Nano)
}

// writeStatsEnvelope writes ok({source:'stats', generatedAt, ...rest}).
func (d *Deps) writeStatsEnvelope(w http.ResponseWriter, rest map[string]any) {
	payload := map[string]any{"source": "stats", "generatedAt": d.generatedAt()}
	for key, value := range rest {
		payload[key] = value
	}
	kernel.WriteOK(w, payload, "")
}

// writeStatsCreated writes 201 ok({source:'stats', ...}) (Node
// res.status(201).json(ok(response))).
func (d *Deps) writeStatsCreated(w http.ResponseWriter, rest map[string]any) {
	payload := map[string]any{"source": "stats", "generatedAt": d.generatedAt()}
	for key, value := range rest {
		payload[key] = value
	}
	writeCreatedEnvelope(w, payload)
}

func writeCreatedEnvelope(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

// writeMockEnvelope writes ok({source:'mock', ...rest}).
func (d *Deps) writeMockEnvelope(w http.ResponseWriter, status int, rest map[string]any) {
	payload := map[string]any{"source": "mock", "generatedAt": d.generatedAt()}
	for key, value := range rest {
		payload[key] = value
	}
	if status == http.StatusCreated {
		writeCreatedEnvelope(w, payload)
		return
	}
	kernel.WriteOK(w, payload, "")
}

// emptyTarget mirrors publicGroupNotFoundResponse / publicApiKeyNotFoundResponse
// / publicRouteStrategyNotFoundResponse target projection.
func emptyTarget(usernameInput string) PublicTarget {
	username := normalizedText(usernameInput)
	return PublicTarget{Username: username, DisplayName: username, SystemAccountID: ""}
}

// emptyGroupTarget mirrors targetFromInput.
func emptyGroupTarget(usernameInput, groupNameInput string) PublicGroupTarget {
	username := normalizedText(usernameInput)
	groupName := normalizedText(groupNameInput)
	return PublicGroupTarget{
		PublicTarget: PublicTarget{Username: username, DisplayName: username},
		GroupName:    groupName,
	}
}

// sanitizeGroup mirrors sanitizeGroup over a groups.Detail.
func sanitizeGroup(detail *groups.Detail) PublicGroupSummary {
	return PublicGroupSummary{
		ID:          detail.ID,
		Name:        detail.Name,
		Description: detail.Description,
		Enabled:     detail.Enabled,
		GroupType:   detail.GroupType,
		IsDefault:   detail.IsDefault,
	}
}

// sanitizeStrategy mirrors sanitizeRouteStrategy over routestrategies.Detail.
func sanitizeStrategy(detail *routestrategies.Detail) PublicStrategySummary {
	bindings := make([]PublicBindingSummary, 0, len(detail.GroupBindings))
	for _, binding := range detail.GroupBindings {
		bindings = append(bindings, PublicBindingSummary{
			ID:           binding.ID,
			GroupID:      binding.GroupID,
			GroupName:    binding.GroupName,
			Priority:     binding.Priority,
			Weight:       binding.Weight,
			Status:       binding.Status,
			GroupEnabled: binding.GroupEnabled,
		})
	}
	return PublicStrategySummary{
		ID:                  detail.ID,
		Name:                detail.Name,
		Description:         detail.Description,
		Mode:                detail.Mode,
		Status:              detail.Status,
		IsDefault:           detail.IsDefault,
		NormalRoutingConfig: normalRoutingConfigValue(detail.NormalRoutingConfig),
		GroupBindings:       bindings,
		APIKeyCount:         detail.APIKeyCount,
		CreatedAt:           detail.CreatedAt,
		UpdatedAt:           detail.UpdatedAt,
	}
}

func normalRoutingConfigValue(config *routestrategies.NormalRoutingConfig) any {
	if config == nil {
		return nil
	}
	return config
}

// sanitizeApiKeyItem mirrors sanitizeApiKey (no secret).
func sanitizeApiKeyItem(item *apikeys.ListItem) PublicApiKeySummary {
	return PublicApiKeySummary{
		ID:                          item.ID,
		Name:                        item.Name,
		KeyPrefix:                   item.KeyPrefix,
		Status:                      item.Status,
		RouteStrategyID:             item.RouteStrategyID,
		RouteStrategyName:           item.RouteStrategyName,
		RouteStrategyMode:           item.RouteStrategyMode,
		RouteStrategyStatus:         item.RouteStrategyStatus,
		ExpiresAt:                   item.ExpiresAt,
		AvailabilitySchedule:        availabilityScheduleValue(item.AvailabilitySchedule),
		ClientIPConcurrencyLimit:    item.ClientIPConcurrencyLimit,
		SchedulingPreferenceID:      item.SchedulingPreferenceID,
		SchedulingPreferenceName:    item.SchedulingPreferenceName,
		SchedulingPreferenceBuiltIn: item.SchedulingPreferenceBuiltIn,
		SecurityPolicyID:            item.SecurityPolicyID,
		SecurityPolicyName:          item.SecurityPolicyName,
		SecurityPolicyBuiltIn:       item.SecurityPolicyBuiltIn,
	}
}

func availabilityScheduleValue(schedule *apikeys.AvailabilitySchedule) any {
	if schedule == nil {
		return nil
	}
	return schedule
}

// sanitizeAccountItem mirrors sanitizeAccount plus concurrencyLimit/priority
// (the list projection). 支持项投影（§11.5）：exact 项名字进 supportedModels，
// prefix 项按带星原名进 supportedPatterns——支持项 upstream_model 对 prefix
// 本就保存带末尾星号的完整模式（§5.2），不得再次补星。
func sanitizeAccountItem(item *accounts.ListItem, supportItems []accountscore.SupportedModelInput) PublicAccountListItem {
	supportedModels := []string{}
	supportedPatterns := []string{}
	for _, support := range supportItems {
		if support.MatchMode == accountscore.SupportMatchModePrefix {
			supportedPatterns = append(supportedPatterns, support.Model)
		} else {
			supportedModels = append(supportedModels, support.Model)
		}
	}
	summary := PublicAccountSummary{
		ID:                  item.ID,
		Name:                item.Name,
		ProviderCode:        item.ProviderCode,
		ProtocolFamily:      item.ProtocolFamily,
		ProtocolFace:        item.ProtocolFace,
		ClientCompatibility: item.ClientCompatibility,
		Status:              item.Status,
		Schedulable:         item.Schedulable,
	}
	if item.ProviderProtocolProfileID != "" {
		profileID := item.ProviderProtocolProfileID
		summary.ProviderProtocolProfileID = &profileID
	}
	if item.ProtocolCode != "" {
		protocolCode := item.ProtocolCode
		summary.ProtocolCode = &protocolCode
	}
	if item.ProtocolVersion != "" {
		protocolVersion := item.ProtocolVersion
		summary.ProtocolVersion = &protocolVersion
	}
	if len(supportedModels) > 0 {
		summary.SupportedModels = supportedModels
	}
	if len(supportedPatterns) > 0 {
		summary.SupportedPatterns = supportedPatterns
	}
	summary.BoundGroupID = item.BoundGroupID
	summary.BoundGroupName = item.BoundGroupName
	if item.AvailabilitySchedule != nil {
		summary.AvailabilitySchedule = item.AvailabilitySchedule
	}
	return PublicAccountListItem{
		PublicAccountSummary: summary,
		ConcurrencyLimit:     item.ConcurrencyLimit,
		RPMLimit:             item.RPMLimit,
		Priority:             item.Priority,
	}
}
