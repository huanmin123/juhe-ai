package gatewayrouting

import (
	"fmt"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accountmodel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayopenai"
)

// Gateway account model priority ranks (dispatch/model-filter.ts
// gatewayAccountModelPriorityRank). 2026-11-07 跨协议映射退役后，运行时可接受
// 的映射只剩协议等价（同族改名或 Gemini stream 归一），与直接支持同权记
// rank 0；rank 1（跨协议转换）不再由任何代码路径产生。
const (
	gatewayAccountModelPriorityRankDirect      = 0
	gatewayAccountModelPriorityRankMapping     = 1 // 保留常量供既有比较器/观测词表取值，不再产生
	gatewayAccountModelPriorityRankUnsupported = 2
)

// Model filter reasons (dispatch/model-filter.ts).
const (
	ModelFilterReasonMissingModel     = "missing_model"
	ModelFilterReasonUnsupportedModel = "unsupported_model"
)

// GatewayAccountModelPriority mirrors GatewayAccountModelPriority: the
// per-account model rank map produced alongside the filtered accounts.
type GatewayAccountModelPriority struct {
	RequestedModel       string
	SourceEndpointFamily string
	RankByAccountID      map[string]int
}

// GatewayModelAccountFilterResult mirrors GatewayModelAccountFilterResult.
type GatewayModelAccountFilterResult struct {
	Accounts                    []UpstreamAccount
	SkippedCount                int
	LimitedAccountCount         int
	InvalidModelConstraintCount int
	DirectMatchedCount          int
	MappingMatchedCount         int
	RequestedModel              string
	SourceEndpointFamily        string
	ModelPriority               GatewayAccountModelPriority
	Reason                      string
}

// FilterAccountsByRequestedModel mirrors filterGatewayAccountsByRequestedModel
// (dispatch/model-filter.ts)。模型判定唯一走 §6.4 账户内解析
// （gatewayopenai.ResolveAccountModel → accountmodel.Resolve）：exact 支持项
// 直连、启用 exact 映射、最长前缀（支持项/映射源同场）全部 rank 0；解析产物
// 的映射目标经 account_entry_mappings 复合外键锁定本账户支持项，旧
// 「映射产出 ∈ 支持集」守卫成为结构事实，不再单独判定。无 exact 支持项
//（§5.3 exact 锚点缺失，含只有 prefix 通配的纯通配集合）属数据异常，按
// invalidModelConstraint 记数、不产出候选（§8）。
func FilterAccountsByRequestedModel(accounts []UpstreamAccount, requestedModel string, sourceEndpointFamily string) GatewayModelAccountFilterResult {
	model := trimModel(requestedModel)
	var skippedCount, limitedAccountCount, invalidModelConstraintCount int
	var directMatchedCount, mappingMatchedCount int
	rankByAccountID := make(map[string]int)
	// 方案B（2026-10-24）：单遍过滤、命中即按输入序保留（与 candfilters.go
	// 同型）——同族改名映射与直连同秩后，输出序必须继承上游装配序，不得按
	// 「直连桶+映射桶」分类重拼摧毁同秩内上游位置。
	filtered := make([]UpstreamAccount, 0, len(accounts))

	for _, account := range accounts {
		// §5.3/§8：账户最终支持项必须非空且至少含一个 exact 锚点——无 exact
		// 支持项（含只有 prefix 通配的纯通配集合）属数据异常，不产出候选，
		// 按 invalidModelConstraint 记数，不按「接受任意模型」处理。
		if len(account.SupportedModels) == 0 {
			invalidModelConstraintCount++
			skippedCount++
			rankByAccountID[account.ID] = gatewayAccountModelPriorityRankUnsupported
			continue
		}
		limitedAccountCount++
		resolution := gatewayopenai.ResolveAccountModel(account.runtimeAccount(), model, sourceEndpointFamily)
		if resolution != nil {
			if resolution.MatchKind == accountmodel.MatchKindMapping {
				mappingMatchedCount++
			} else {
				directMatchedCount++
			}
			// 直连与映射（exact/prefix）同为 rank 0（§6.4：跨账户不按命中
			// 方式排序；映射必为协议等价，解析层已拒绝越界 pair）。
			rankByAccountID[account.ID] = gatewayAccountModelPriorityRankDirect
			filtered = append(filtered, account)
			continue
		}
		// 计划 P3「删除 Volcengine TTS 六层等价组，改由支持项与显式映射表
		// 达」：路由层不再保留解析未命中后的占位名↔现役名等价兜底，模型判定
		// 唯一走 §6.4 解析；等价组外的名字形态差异由账户声明支持项/映射表达。
		skippedCount++
		rankByAccountID[account.ID] = gatewayAccountModelPriorityRankUnsupported
	}

	reason := ""
	if skippedCount > 0 && len(filtered) == 0 {
		if model != "" {
			reason = ModelFilterReasonUnsupportedModel
		} else {
			reason = ModelFilterReasonMissingModel
		}
	}

	return GatewayModelAccountFilterResult{
		Accounts:                    filtered,
		SkippedCount:                skippedCount,
		LimitedAccountCount:         limitedAccountCount,
		InvalidModelConstraintCount: invalidModelConstraintCount,
		DirectMatchedCount:          directMatchedCount,
		MappingMatchedCount:         mappingMatchedCount,
		RequestedModel:              model,
		SourceEndpointFamily:        sourceEndpointFamily,
		ModelPriority: GatewayAccountModelPriority{
			RequestedModel:       model,
			SourceEndpointFamily: sourceEndpointFamily,
			RankByAccountID:      rankByAccountID,
		},
		Reason: reason,
	}
}

// runtimeAccount projects the account onto gatewayopenai.RuntimeAccount for
// §6.4 model resolution (支持项 + 映射行全集)。
func (a *UpstreamAccount) runtimeAccount() *gatewayopenai.RuntimeAccount {
	if a == nil {
		return nil
	}
	mappings := make([]gatewayopenai.AccountModelMapping, 0, len(a.ModelMappings))
	for _, item := range a.ModelMappings {
		mappings = append(mappings, gatewayopenai.AccountModelMapping{
			SourceModel:            item.SourceModel,
			SourceMatchMode:        item.SourceMatchMode,
			SourceEndpointFamily:   item.SourceEndpointFamily,
			UpstreamModel:          item.UpstreamModel,
			UpstreamMatchMode:      item.UpstreamMatchMode,
			UpstreamEndpointFamily: item.UpstreamEndpointFamily,
			Enabled:                item.Enabled,
			RuntimeSource:          item.RuntimeSource,
			RuntimeRouteRuleID:     item.RuntimeRouteRuleID,
		})
	}
	return &gatewayopenai.RuntimeAccount{
		SupportedModels:   a.SupportedModels,
		SupportedPatterns: a.SupportedPatterns,
		ModelMappings:     mappings,
	}
}

// （计划 P3 等价组删除：本包旧 helper isMappingAllowedBySupportedModels /
// resolveGatewayAccountModelMatch 已随 §6.4 解析唯一路径移除；等价组语义由
// 支持项与显式映射表达。调度侧——候选窗口 SQL、路由过滤器与 dispatch——
// 不再消费 VolcengineTTSModelAliasVariantsOf 展开；该 helper 当前仅剩
// 计价面（cmd chain_pricing）与 SQL 谓词钉子测试消费，按计划 P4
// 「删除 Volcengine TTS 六层等价组」随统一计价 resolver 一并退役。）

// GatewayModelFilterFailureMessage mirrors gatewayModelFilterFailureMessage
// (Chinese text preserved byte-for-byte).
func GatewayModelFilterFailureMessage(result GatewayModelAccountFilterResult) string {
	if result.Reason == ModelFilterReasonMissingModel {
		return "请求缺少 model，当前分组内账户均需要按支持模型匹配，无法调度"
	}
	requested := result.RequestedModel
	if requested == "" {
		requested = "未知模型"
	}
	return fmt.Sprintf("当前分组无账户支持请求模型：%s", requested)
}

// GatewayAccountModelPriorityFor mirrors gatewayAccountModelPriority:
// unranked accounts default to the unsupported rank.
func GatewayAccountModelPriorityFor(account UpstreamAccount, priority *GatewayAccountModelPriority) int {
	if priority == nil {
		return gatewayAccountModelPriorityRankDirect
	}
	if rank, ok := priority.RankByAccountID[account.ID]; ok {
		return rank
	}
	return gatewayAccountModelPriorityRankUnsupported
}

// CompareGatewayAccountModelPriority mirrors compareGatewayAccountModelPriority.
func CompareGatewayAccountModelPriority(left, right UpstreamAccount, priority *GatewayAccountModelPriority) int {
	return GatewayAccountModelPriorityFor(left, priority) - GatewayAccountModelPriorityFor(right, priority)
}

// trimModel mirrors `requestedModel?.trim()` at the filter boundary.
func trimModel(value string) string {
	return trimSpace(value)
}
