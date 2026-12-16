package gatewaydispatch

import (
	"context"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
)

// planSessionAffinitySlot 在准备期选择会话名额账户：
//   - 存在未降级/未回避候选时，候选只含 owner 与正常账户（降级/回避账户
//     不得因有空名额被选中并前移）；全员降级/全员回避时保留对应候选；
//   - owner 层自身可选且其前存在可选层时不规划名额（T389）：名额端口会选中
//     owner/同层候选并由调用方提到全局首位，越过更高层或迁移等显式覆盖；
//     owner 层不可选时保持 T319 的跨层回退与 slot_fallback 语义；
//   - 候选层级只取 owner 同层；同层没有可选账户时才按层序选择下一层，
//     不跨层提拔其他层空闲账户；
//   - 名额等待与 owner 并发等待共享同一预算，准备期消耗后把剩余额度带给
//     dispatch；
//   - 端口未实现（memory 降级/测试 fake）时不规划，保持原排序。
func (p *CandidatePipeline) planSessionAffinitySlot(ctx context.Context, input gatewaypreauth.DispatchPreparationInput, ownerAccountID string, ownerEstablished bool, degradedAccountIDs map[string]struct{}, avoidedAccountIDs map[string]struct{}, accounts []AccountCandidate) (SessionAffinitySlotPlan, int, int64, bool) {
	port, ok := p.engine.Affinity.(SessionAffinitySlotPort)
	if !ok || input.SessionAffinityKey == "" || ownerAccountID == "" || len(accounts) == 0 {
		return SessionAffinitySlotPlan{}, -1, 0, false
	}
	budgetMs := p.engine.Config.SessionAffinityOwnerWaitBudgetMs
	if budgetMs < 0 {
		budgetMs = 0
	}
	if input.ServerRetryBudget != nil {
		if remaining := input.ServerRetryBudget.RemainingMs(nil); remaining < budgetMs {
			budgetMs = remaining
		}
	}
	if budgetMs < 0 {
		budgetMs = 0
	}
	var ownerTier DispatchPriorityTier
	ownerFound := false
	for _, account := range accounts {
		if account.ID == ownerAccountID {
			ownerTier = dispatchPriorityTierOf(account, input.ModelPriority)
			ownerFound = true
			break
		}
	}
	if !ownerFound {
		return SessionAffinitySlotPlan{}, -1, 0, false
	}
	// T304 复审 R1/C308-2：存在未降级/未回避候选时，降级与回避账户不进入
	// 名额候选。名额端口按候选顺序挑选第一个有空名额的账户；若把它们留在
	// 候选表里，正常账户名额全满时仍会选中降级/回避账户并把它前移，绕过
	// 层内尾部分区。全员降级/全员回避时没有可选正常账户，保留候选维持既有
	// 名额分配。owner 始终保留：名额端口以 owner 定位等待对象，owner 自己的
	// 降级/回避抑制由调用方的前移守卫负责。
	hasHealthyCandidate := false
	for _, account := range accounts {
		if _, degraded := degradedAccountIDs[account.ID]; !degraded {
			hasHealthyCandidate = true
			break
		}
	}
	skipDegradedCandidates := hasHealthyCandidate && len(degradedAccountIDs) > 0
	hasNonAvoidedCandidate := false
	for _, account := range accounts {
		if _, avoided := avoidedAccountIDs[account.ID]; !avoided {
			hasNonAvoidedCandidate = true
			break
		}
	}
	skipAvoidedCandidates := hasNonAvoidedCandidate && len(avoidedAccountIDs) > 0
	accountHardBusy := func(account AccountCandidate) bool {
		current := 0
		if account.CurrentConcurrency != nil {
			current = *account.CurrentConcurrency
		}
		return current >= accountHardConcurrencyLimit(account)
	}
	// T304 复审 P2-1：存在未硬忙的可选账户时，硬忙的非 owner 账户不进入名额
	// 候选。名额端口按候选顺序取第一个有空名额的账户，会把硬忙账户选成首选并
	// 前移，请求先在它上面做最多 1.2s 的并发短等；硬忙尾分区因此失效。全员
	// 硬忙时保留候选（全池都满由名额端口保留 owner）；owner 始终保留，其自身
	// 硬忙由调用方以 ownerEstablished=false 免等待处理。
	skipHardBusyCandidates := false
	for _, account := range accounts {
		if skipDegradedCandidates && account.ID != ownerAccountID {
			if _, degraded := degradedAccountIDs[account.ID]; degraded {
				continue
			}
		}
		if skipAvoidedCandidates && account.ID != ownerAccountID {
			if _, avoided := avoidedAccountIDs[account.ID]; avoided {
				continue
			}
		}
		if !accountHardBusy(account) {
			skipHardBusyCandidates = true
			break
		}
	}
	candidates := make([]SessionSlotCandidate, 0, len(accounts))
	appendCandidate := func(account AccountCandidate) {
		if account.ID != ownerAccountID {
			if skipDegradedCandidates {
				if _, degraded := degradedAccountIDs[account.ID]; degraded {
					return
				}
			}
			if skipAvoidedCandidates {
				if _, avoided := avoidedAccountIDs[account.ID]; avoided {
					return
				}
			}
			if skipHardBusyCandidates && accountHardBusy(account) {
				return
			}
		}
		candidates = append(candidates, SessionSlotCandidate{
			AccountID:        account.ID,
			ConcurrencyLimit: accountHardConcurrencyLimit(account),
			RPMLimit:         account.RPMLimit,
		})
	}
	// T319：名额表只做调度层内的软分配。候选只取「第一个存在可选账户的
	// 调度层」：先看 owner 同层，同层没有可选账户时才按层序进入下一层；
	// 同层名额全满时由名额端口保留 owner / 同层 LRU 驱逐，不再把其他层空闲
	// 账户提到首位。层内仍保持正常账户优先于降级/回避账户；owner 始终保留
	// 供端口定位等待对象，其自身降级/回避/硬忙由调用方前移守卫与
	// ownerEstablished 免等待处理。
	// T389：owner 层自身可选时，若其前已存在可选层则本轮不规划名额，避免
	// 名额首选前移越过更高层或迁移等显式覆盖；owner 层不可选时不拦截，
	// 保持 T319 的跨层回退与 slot_fallback。
	selectableCandidate := func(account AccountCandidate) bool {
		if skipDegradedCandidates {
			if _, degraded := degradedAccountIDs[account.ID]; degraded {
				return false
			}
		}
		if skipAvoidedCandidates {
			if _, avoided := avoidedAccountIDs[account.ID]; avoided {
				return false
			}
		}
		if skipHardBusyCandidates && accountHardBusy(account) {
			return false
		}
		return true
	}
	tierOrder := make([]DispatchPriorityTier, 0, len(accounts))
	seenTiers := make(map[DispatchPriorityTier]struct{}, len(accounts))
	for _, account := range accounts {
		tier := dispatchPriorityTierOf(account, input.ModelPriority)
		if _, seen := seenTiers[tier]; seen {
			continue
		}
		seenTiers[tier] = struct{}{}
		tierOrder = append(tierOrder, tier)
	}
	tierSelectable := func(tier DispatchPriorityTier) bool {
		for _, account := range accounts {
			if dispatchPriorityTierOf(account, input.ModelPriority) != tier {
				continue
			}
			if selectableCandidate(account) {
				return true
			}
		}
		return false
	}
	// T389：owner 层自身可选时，名额首选前移不得越过它前面的可选层。
	// tierOrder 以当前候选顺序首次出现为准；owner 层之前存在可选层（含
	// 流量迁移等显式覆盖把更低层候选提前的情况）时，本轮不规划名额：端口会
	// 选中 owner/同层候选并由调用方 moveAccountToFront 提到全局首位，从而
	// 覆盖更高层或显式覆盖。owner 层自身不可选时保持 T319 的跨层回退与
	// slot_fallback 语义不变。
	if tierSelectable(ownerTier) {
		for _, tier := range tierOrder {
			if tier == ownerTier {
				break
			}
			if tierSelectable(tier) {
				return SessionAffinitySlotPlan{}, -1, 0, false
			}
		}
	}
	selectedTier := ownerTier
	tierSelected := tierSelectable(ownerTier)
	if !tierSelected {
		for _, tier := range tierOrder {
			if tier == ownerTier {
				continue
			}
			if tierSelectable(tier) {
				selectedTier = tier
				tierSelected = true
				break
			}
		}
	}
	if !tierSelected {
		// 所有账户都同时被降级/回避/硬忙排除（极端混合池）：退回「全池都满」
		// 语义，保留 owner 与既有候选，避免候选表为空。
		selectedTier = ownerTier
	}
	for _, account := range accounts {
		if account.ID == ownerAccountID {
			appendCandidate(account)
			break
		}
	}
	appendSelectedTier := func(degraded bool) {
		for _, account := range accounts {
			if account.ID == ownerAccountID {
				continue
			}
			if dispatchPriorityTierOf(account, input.ModelPriority) != selectedTier {
				continue
			}
			_, isDegraded := degradedAccountIDs[account.ID]
			if isDegraded != degraded {
				continue
			}
			appendCandidate(account)
		}
	}
	appendSelectedTier(false)
	appendSelectedTier(true)
	plan, err := port.PlanSessionSlot(ctx, input.SessionAffinityKey, ownerAccountID, ownerEstablished, candidates, budgetMs)
	if err != nil {
		// 名额探测失败是 advisory：不把“已规划”传给 dispatch，否则会把 owner
		// 并发等待预算误置 0；按未规划处理，保留原有 owner 等待。
		return SessionAffinitySlotPlan{}, -1, 0, false
	}
	preferredIndex := -1
	if plan.PreferredAccountID != "" {
		for index, account := range accounts {
			if account.ID == plan.PreferredAccountID {
				preferredIndex = index
				break
			}
		}
	}
	remaining := budgetMs - plan.WaitedMs
	if remaining < 0 {
		remaining = 0
	}
	plan.WaitedMs = budgetMs - remaining
	return plan, preferredIndex, remaining, true
}

func moveAccountToFront(accounts []AccountCandidate, index int) []AccountCandidate {
	if index <= 0 || index >= len(accounts) {
		return accounts
	}
	ordered := make([]AccountCandidate, 0, len(accounts))
	ordered = append(ordered, accounts[index])
	ordered = append(ordered, accounts[:index]...)
	ordered = append(ordered, accounts[index+1:]...)
	return ordered
}
