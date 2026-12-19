package gatewayproxyhealth

import (
	"fmt"
	"math"
	"slices"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

// Ports runtime/account-dispatch-priority-order.ts.

const unknownGatewayDispatchModelRank = 3

// DispatchPriorityAccountView extracts the tier fields Node reads off the
// generic account. Pointer fields mirror the Node optional fields: nil means
// absent (priority 0 / superRank 1 / fallbackRank 0).
type DispatchPriorityAccountView struct {
	ID                   string
	Priority             *float64
	SuperPriorityEnabled *bool
	FallbackEnabled      *bool
	// 父子账户复合键（设计 §9.2）：Family* 为族级键，Child* 为族内子账户键。
	// 未设置 Family* 的调用方按独立账户语义把已有三字段映射到族级键、子账户
	// 键零值，保持既有非族调用方行为。
	FamilyFallbackEnabled      *bool
	FamilySuperPriorityEnabled *bool
	FamilyTier                 *float64
	ChildFallbackEnabled       *bool
	ChildSuperPriorityEnabled  *bool
	ChildPriority              *float64
}

// DispatchPriorityViewOf 将运行态账户投影为派发和会话亲和共用的层键。
// 独立账户用自身三键作为族级键，子级取默认值。
func DispatchPriorityViewOf(account *gatewayruntimecache.OpenAIAccountSecret) DispatchPriorityAccountView {
	priority := float64(account.Priority)
	view := DispatchPriorityAccountView{
		ID:                   account.ID,
		Priority:             &priority,
		SuperPriorityEnabled: &account.SuperPriorityEnabled,
		FallbackEnabled:      &account.FallbackEnabled,
	}
	if account.FamilyID != "" {
		tier := float64(account.FamilyTier)
		view.FamilyFallbackEnabled = &account.FamilyFallbackEnabled
		view.FamilySuperPriorityEnabled = &account.FamilySuperPriorityEnabled
		view.FamilyTier = &tier
		view.ChildFallbackEnabled = &account.FallbackEnabled
		view.ChildSuperPriorityEnabled = &account.SuperPriorityEnabled
		view.ChildPriority = &priority
	}
	return view
}

// DispatchPriorityOrderOptions mirrors GatewayDispatchPriorityOrderOptions; a
// nil modelRankByAccountID keeps every rank at 0 (Node: no map → rank 0).
type DispatchPriorityOrderOptions struct {
	ModelRankByAccountID map[string]int
}

// GatewayAccountDispatchPriorityTier mirrors gatewayAccountDispatchPriorityTier.
// 键顺序：模型档位 → 族级 fallback/super/tier → 子账户 fallback/super/priority。
func GatewayAccountDispatchPriorityTier(account DispatchPriorityAccountView, options DispatchPriorityOrderOptions) string {
	modelRank := gatewayAccountDispatchModelRank(account.ID, options)
	ranks := dispatchPriorityRanks(account)
	return fmt.Sprintf("%d:%d:%d:%d:%d:%d:%d",
		modelRank, ranks[0], ranks[1], ranks[2], ranks[3], ranks[4], ranks[5])
}

// CompareDispatchPriorityWithinModel 比较同一模型档位内的六个数值键。
func CompareDispatchPriorityWithinModel(left, right *gatewayruntimecache.OpenAIAccountSecret) int {
	l := dispatchPriorityRanks(DispatchPriorityViewOf(left))
	r := dispatchPriorityRanks(DispatchPriorityViewOf(right))
	return slices.Compare(l[:], r[:])
}

func dispatchPriorityRanks(account DispatchPriorityAccountView) [6]int64 {
	familyFallback := optionalDispatchBool(account.FamilyFallbackEnabled, optionalDispatchBool(account.FallbackEnabled, false))
	familySuper := optionalDispatchBool(account.FamilySuperPriorityEnabled, optionalDispatchBool(account.SuperPriorityEnabled, false))
	familyTier := optionalDispatchNumber(account.FamilyTier, optionalDispatchNumber(account.Priority, 0))
	childFallback := optionalDispatchBool(account.ChildFallbackEnabled, false)
	childSuper := optionalDispatchBool(account.ChildSuperPriorityEnabled, false)
	childPriority := optionalDispatchNumber(account.ChildPriority, 0)
	fallbackRank := 0
	if familyFallback {
		fallbackRank = 1
	}
	superRank := 1
	if familySuper {
		superRank = 0
	}
	childFallbackRank := 0
	if childFallback {
		childFallbackRank = 1
	}
	childSuperRank := 1
	if childSuper {
		childSuperRank = 0
	}
	return [6]int64{int64(fallbackRank), int64(superRank), int64(familyTier),
		int64(childFallbackRank), int64(childSuperRank), int64(childPriority)}
}

func optionalDispatchBool(value *bool, fallback bool) bool {
	if value == nil {
		return fallback
	}
	return *value
}

func optionalDispatchNumber(value *float64, fallback float64) float64 {
	if value == nil || math.IsNaN(*value) || math.IsInf(*value, 0) {
		return fallback
	}
	return math.Trunc(*value)
}

// PreserveGatewayAccountDispatchPriorityTiers mirrors
// preserveGatewayAccountDispatchPriorityTiers: the reordered accounts keep the
// base account tier sequence; accounts whose tier is unknown to the base
// preserve their relative order at the tail. view projects each element onto
// DispatchPriorityAccountView; 指针入参避免按值视图复制整个账户（dispatch
// 分配画像：视图副本逃逸 + 按 tier append 增长占该函数 88MB/3000 次）。
// view 返回的字段指针只在 GatewayAccountDispatchPriorityTier 的同步调用内
// 解引用，函数返回后不得保留。
func PreserveGatewayAccountDispatchPriorityTiers[T any](
	baseAccounts []T,
	reorderedAccounts []T,
	view func(*T) DispatchPriorityAccountView,
	options DispatchPriorityOrderOptions,
) []T {
	if len(baseAccounts) < 2 || len(reorderedAccounts) < 2 {
		return append([]T(nil), reorderedAccounts...)
	}

	baseTierOrder := make([]string, 0, len(baseAccounts))
	seenBaseTiers := make(map[string]struct{}, len(baseAccounts))
	for i := range baseAccounts {
		tier := GatewayAccountDispatchPriorityTier(view(&baseAccounts[i]), options)
		if _, seen := seenBaseTiers[tier]; seen {
			continue
		}
		seenBaseTiers[tier] = struct{}{}
		baseTierOrder = append(baseTierOrder, tier)
	}

	// 单次投影各账户 tier，再按基准 tier 序列分组输出：不再用
	// map[tier][]T 按 tier append（增长复制实测该项目 31.6MB）。
	tierOf := make([]string, len(reorderedAccounts))
	for i := range reorderedAccounts {
		tierOf[i] = GatewayAccountDispatchPriorityTier(view(&reorderedAccounts[i]), options)
	}

	output := make([]T, 0, len(reorderedAccounts))
	for _, tier := range baseTierOrder {
		for i := range reorderedAccounts {
			if tierOf[i] == tier {
				output = append(output, reorderedAccounts[i])
			}
		}
	}
	for i := range reorderedAccounts {
		if _, known := seenBaseTiers[tierOf[i]]; !known {
			output = append(output, reorderedAccounts[i])
		}
	}
	return output
}

func gatewayAccountDispatchModelRank(accountID string, options DispatchPriorityOrderOptions) int {
	if options.ModelRankByAccountID == nil {
		return 0
	}
	rank, ok := options.ModelRankByAccountID[accountID]
	if !ok {
		return unknownGatewayDispatchModelRank
	}
	if rank < 0 {
		return 0
	}
	return rank
}
