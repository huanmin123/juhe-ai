package gatewayrouting

import (
	"context"
	"fmt"
)

// Normal gateway model route outcomes (normal-model-route.service.ts).
const (
	NormalRouteOutcomeSelected = "selected"
	NormalRouteOutcomeSkipped  = "skipped"
	NormalRouteOutcomeFailed   = "failed"
)

// Skip reasons emitted by resolveNormalGatewayModelRoute.
const (
	SkipReasonMissingRequestedModel = "missing_requested_model"
	SkipReasonEmptyBinding          = "empty_binding"
)

// Failure codes emitted by resolveNormalGatewayModelRoute.
const (
	// FailCodeModelNotFound 是 §8 声明语义的终态错误：没有任何可见账户
	// 支持项/映射源（精确或通配）命中请求名 → 404 model_not_found。可见性
	// 由 ModelDeclarationVisibility 独立快照判定，不读 models 目录。
	FailCodeModelNotFound = "model_not_found"

	// model_not_routable_for_api_key / model_route_unavailable /
	// model_target_group_not_bound / model_route_ambiguous 已随供应商解耦退役
	// （§6.1：迁移完成后不得再用供应商目录判定）：供应商目录收窄时代的 400
	// 分类由 model_not_found（404）与 model_target_group_unavailable（503）
	// 二分取代；单表目录无多供应商歧义。路由不再发出这些错误码。
	FailCodeModelTargetGroupUnavailable = "model_target_group_unavailable"
)

// NormalRouteGroupSegment carries one member group's contribution to a super
// target's expanded candidate pool (超级分组设计 §4.2; empty for standard
// targets).
type NormalRouteGroupSegment struct {
	GroupID     string
	GroupAccess GroupUsageAccessMetadata
	Accounts    []UpstreamAccount
}

// NormalGatewayModelRouteResult mirrors the Node
// NormalGatewayModelRouteResult union: Outcome picks the active variant and
// only the matching fields carry data.
type NormalGatewayModelRouteResult struct {
	Outcome string

	// skipped
	Reason string

	// requestedModel: present for selected/failed and every skipped reason
	// except missing_requested_model (Node omits it there).
	RequestedModel string

	// failed
	StatusCode int
	Type       string
	Code       string
	Message    string

	// selected
	APIKeyRecord               *APIKeyRow
	GroupID                    string
	GroupAccess                GroupUsageAccessMetadata
	Accounts                   []UpstreamAccount
	ResponseInspectionPolicies []ResponseInspectionPolicySummary
	RouteSource                NormalGatewayModelRouteSource
	// GroupSegments holds the per-member-group fragments behind a super
	// target's expanded pool; filled only for super targets (GroupKind=super),
	// nil for standard targets. GroupID stays the super group (route_group).
	GroupSegments []NormalRouteGroupSegment
	// SkippedSuperGroupIDs 是选中目标之前评估为空候选的超级分组绑定
	// （设计 §4.2 外层目标分类的 no_candidate 证据）。
	SkippedSuperGroupIDs []string
}

// ResolveNormalGatewayModelRouteInput mirrors
// ResolveNormalGatewayModelRouteInput.
type ResolveNormalGatewayModelRouteInput struct {
	Request                    RequestView
	APIKeyRecord               *APIKeyRow
	RequestClientCompatibility string
}

// ModelDeclarationVisibility 是 §8「可见声明」的独立判定端口：只按 Key 的
// active 分组绑定（超级分组已展开为成员组）、分组访问/授权臂、账户静态状态
// 白名单与到期判定；不读 schedulable、可用性时间计划、cooldown、额度或瞬时
// 健康。404/503 与 /v1/models 成员共用这一总体，不得回退 models 目录或有限
// 成员的并集缓存。
type ModelDeclarationVisibility interface {
	ModelDeclaredForGroups(ctx context.Context, systemAccountID string, groupIDs []string, requestedModel, sourceEndpointFamily string) (bool, error)
}

// NormalModelRouteService mirrors normal-model-route.service.ts
// resolveNormalGatewayModelRoute: resolve the target group for the API key's
// strategy, or produce the exact skip/failure contract.
type NormalModelRouteService struct {
	TargetGroups *TargetGroupSelector
	// declarations 是终态 404/503 的唯一判据端口；生产组合根必须装配。nil
	// 时终态判定显式报错，不回退目录/缓存猜测分类。
	declarations ModelDeclarationVisibility
}

// NewNormalModelRouteService wires the service onto a target group selector.
func NewNormalModelRouteService(runtimeCache RuntimeCacheReader, capabilityFilter AccountCapabilityFilter) *NormalModelRouteService {
	return &NormalModelRouteService{
		TargetGroups: &TargetGroupSelector{
			RuntimeCache:     runtimeCache,
			CapabilityFilter: capabilityFilter,
		},
	}
}

// SetDeclarationVisibility 装配声明可见性端口（组合根/测试显式注入）。
func (s *NormalModelRouteService) SetDeclarationVisibility(visibility ModelDeclarationVisibility) {
	s.declarations = visibility
}

// ResolveNormalGatewayModelRoute mirrors resolveNormalGatewayModelRoute. 供应
// 商解耦后的 normal 语义：对 API Key 绑定的全部分组直接做候选过滤（无单
// provider 短路、无目录 provider 收窄），无候选时按 §8 声明可见性做终态二
// 分：可见账户声明命中 → 503 model_target_group_unavailable；无可见声明 →
// 404 model_not_found。
func (s *NormalModelRouteService) ResolveNormalGatewayModelRoute(ctx context.Context, input ResolveNormalGatewayModelRouteInput) (NormalGatewayModelRouteResult, error) {
	apiKeyRecord := input.APIKeyRecord

	requestedModel := trimSpace(input.Request.requestModel())
	if requestedModel == "" {
		return NormalGatewayModelRouteResult{Outcome: NormalRouteOutcomeSkipped, Reason: SkipReasonMissingRequestedModel}, nil
	}

	bindings := activeGatewayAPIKeyGroupBindings(apiKeyRecord)
	if len(bindings) == 0 {
		return NormalGatewayModelRouteResult{Outcome: NormalRouteOutcomeSkipped, Reason: SkipReasonEmptyBinding, RequestedModel: requestedModel}, nil
	}

	// 超级分组目标（超级分组设计 §4.2）：目标选择器已按成员组展开候选并
	// 携带 GroupSegments，此处直接透传；标准目标的片段为空。
	mappingTarget, err := s.TargetGroups.SelectGatewayModelTargetGroup(ctx, ModelTargetGroupInput{
		Request:                    input.Request,
		APIKeyRecord:               apiKeyRecord,
		Bindings:                   bindings,
		TargetModel:                requestedModel,
		RequestClientCompatibility: input.RequestClientCompatibility,
	})
	if err != nil {
		return NormalGatewayModelRouteResult{}, err
	}
	if mappingTarget != nil {
		routeSource := NormalGatewayModelRouteSourceOf(mappingTarget.ModelFilter)
		// 供应商解耦后不再按 ProviderCode 收窄：随行绑定收窄为选中分组的绑定。
		selectedGroupBindings := make([]GroupBindingRow, 0)
		for _, candidate := range bindings {
			if candidate.GroupID == mappingTarget.GroupID {
				selectedGroupBindings = append(selectedGroupBindings, candidate)
			}
		}
		updatedRecord := *apiKeyRecord
		updatedRecord.SelectedGroupID = mappingTarget.GroupID
		updatedRecord.GroupBindings = selectedGroupBindings
		return NormalGatewayModelRouteResult{
			Outcome:                    NormalRouteOutcomeSelected,
			APIKeyRecord:               &updatedRecord,
			GroupID:                    mappingTarget.GroupID,
			GroupAccess:                mappingTarget.GroupAccess,
			Accounts:                   mappingTarget.Accounts,
			ResponseInspectionPolicies: mappingTarget.ResponseInspectionPolicies,
			RequestedModel:             requestedModel,
			RouteSource:                routeSource,
			GroupSegments:              mappingTarget.GroupSegments,
			SkippedSuperGroupIDs:       mappingTarget.SkippedSuperGroupIDs,
		}, nil
	}

	return s.resolveDeclarationTerminalFailure(ctx, requestedModel, input.Request.RequestEndpointFamily(), apiKeyRecord.SystemAccountID, bindings)
}

// resolveDeclarationTerminalFailure 是无候选时的终态二分（§8）：可见账户
// 支持项/映射源（精确或通配）命中请求名 → 503 model_target_group_unavailable
// （有声明但硬过滤无候选）；没有任何可见账户声明 → 404 model_not_found
// （不可见账户的声明不参与判定，避免用 404/503 差异枚举未授权模型）。
func (s *NormalModelRouteService) resolveDeclarationTerminalFailure(ctx context.Context, requestedModel, sourceEndpointFamily, systemAccountID string, bindings []GroupBindingRow) (NormalGatewayModelRouteResult, error) {
	if s.declarations == nil {
		return NormalGatewayModelRouteResult{}, fmt.Errorf("普通路由终态判定缺少声明可见性端口")
	}
	declared, err := s.declarations.ModelDeclaredForGroups(ctx, systemAccountID, declarationGroupIDs(bindings), requestedModel, sourceEndpointFamily)
	if err != nil {
		return NormalGatewayModelRouteResult{}, err
	}
	if declared {
		return NormalGatewayModelRouteResult{
			Outcome:        NormalRouteOutcomeFailed,
			StatusCode:     503,
			Type:           "service_unavailable",
			Code:           FailCodeModelTargetGroupUnavailable,
			Message:        fmt.Sprintf("请求模型当前没有可用账号：%s", requestedModel),
			RequestedModel: requestedModel,
		}, nil
	}
	return NormalGatewayModelRouteResult{
		Outcome:        NormalRouteOutcomeFailed,
		StatusCode:     404,
		Type:           "invalid_request_error",
		Code:           FailCodeModelNotFound,
		Message:        fmt.Sprintf("请求模型不存在或不可用：%s", requestedModel),
		RequestedModel: requestedModel,
	}, nil
}

// declarationGroupIDs 展开绑定到可见性判定输入：标准目标取分组本身，超级
// 目标取 enabled 成员组（与 TargetGroupSelector 的成员展开及 /v1/models 的
// gatewayModelsBindings 完全同口径；超级分组自身不直接持有 group_accounts）。
func declarationGroupIDs(bindings []GroupBindingRow) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(bindings))
	appendGroup := func(groupID string) {
		groupID = trimSpace(groupID)
		if groupID == "" || seen[groupID] {
			return
		}
		seen[groupID] = true
		out = append(out, groupID)
	}
	for _, binding := range bindings {
		if binding.Status != RowStatusActive {
			continue
		}
		if binding.GroupKind == "super" {
			for _, memberID := range binding.MemberGroupIDs {
				appendGroup(memberID)
			}
			continue
		}
		appendGroup(binding.GroupID)
	}
	return out
}

// NormalGatewayModelTargetPriority 过渡保留（导出符号，cmd 与测试仍引用）：
// catalogProviderMatched 维度随供应商目录拆除后不再被路由调用链消费，direct >
// mapping 的序仍是候选排序的既有语义。
func NormalGatewayModelTargetPriority(modelFilter GatewayModelAccountFilterResult, catalogProviderMatched bool) float64 {
	if modelFilter.DirectMatchedCount > 0 {
		return 2
	}
	if modelFilter.MappingMatchedCount > 0 {
		return 1
	}
	if catalogProviderMatched {
		return 0
	}
	return negInf()
}

// NormalGatewayModelRouteSourceOf mirrors normalGatewayModelRouteSource.
func NormalGatewayModelRouteSourceOf(modelFilter GatewayModelAccountFilterResult) NormalGatewayModelRouteSource {
	if modelFilter.DirectMatchedCount > 0 {
		return RouteSourceCatalogProvider
	}
	return RouteSourceAccountMapping
}

// activeGatewayAPIKeyGroupBindings mirrors activeGatewayApiKeyGroupBindings:
// status === 'active' only (group_enabled is NOT consulted here — that
// filter belongs to the dispatch ordering path).
func activeGatewayAPIKeyGroupBindings(apiKeyRecord *APIKeyRow) []GroupBindingRow {
	bindings := make([]GroupBindingRow, 0, len(apiKeyRecord.GroupBindings))
	for _, binding := range apiKeyRecord.GroupBindings {
		if binding.Status != RowStatusActive {
			continue
		}
		bindings = append(bindings, binding)
	}
	return bindings
}
