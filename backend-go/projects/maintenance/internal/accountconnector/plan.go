package accountconnector

// buildPlan：扫描事实 + manifest 决策 → 迁移计划与差异清单（纯内存变换，
// 不写库）。Apply 传入 manifest 做决策校验；DryRun 传 nil（全部阻塞差异原样
// 报告，计划仅用于计数披露）。
//
// 支持项以「名字组」为合并单位：class（exact/prefix/问题码）是 trim 后名字的
// 纯函数，同名旧行必属同一组；决策 map_to/set_prefix 以组为单位改名，discard
// 以旧 model_id 为单位移除贡献。

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// supportCandidate 是迁移后的支持项（合并去重后）。
type supportCandidate struct {
	AccountID      string
	Name           string // 含末尾星号时为 prefix 模式
	Mode           string // exact | prefix
	CatalogModelID string
	SourceModelIDs []string
	Publics        []string
	FromAnchor     bool
}

// plannedMapping 是迁移后的映射行。
type plannedMapping struct {
	ID              string
	AccountID       string
	Source          string
	SourceMode      string
	SourceFamily    string
	TargetSupportID string
	TargetFamily    string
	TargetConn      string
	Enabled         int
}

// plan 是 Apply 单事务内将要写入的全部行。
type plan struct {
	Supports      []*supportCandidate
	Mappings      []plannedMapping
	HealthCheck   map[string]string // accountID -> support id（"" = 保持 NULL）
	MediaBackfill map[string]string // jobID -> 出站名
}

// nameGroup 是同名旧支持行的合并单位。
type nameGroup struct {
	accountID string
	name      string // trim 后名字
	class     string // exact | prefix | 问题码
	facts     []modelRowFact
	rowKeys   []string
}

// modelRowFact 是一个旧 model_id 的目录事实。
type modelRowFact struct {
	modelID string
	public  string
	scope   string
	status  string
}

// buildPlan 汇总扫描事实与决策，产出计划、差异清单与错误（未决策阻塞差异 /
// 非法决策在 manifest != nil 时返回错误，调用方保证零写入）。
func buildPlan(ctx context.Context, db queryer, scanned *scanResult, manifest *Manifest) (*plan, Report, error) {
	report := &Report{Counts: map[string]int{}}
	migrationPlan := &plan{
		HealthCheck:   map[string]string{},
		MediaBackfill: map[string]string{},
	}

	decisions := map[string]ManifestItem{}
	if manifest != nil {
		for _, item := range manifest.Items {
			decisions[item.OldKey] = item
		}
	}

	report.Counts["oldSupportRows"] = len(scanned.supportRows)
	report.Counts["oldMappingRows"] = len(scanned.mappingRows)
	report.Counts["accounts"] = len(scanned.accounts)
	report.Counts["pendingMediaJobs"] = len(scanned.media)

	accounts := map[string]accountRow{}
	for _, account := range scanned.accounts {
		accounts[account.ID] = account
	}

	// ---------- 1. 支持项名字组（按 (account, trim 后名字) 合并） ----------
	groups := map[string]*nameGroup{} // accountID\x1fname -> group
	groupOrder := []*nameGroup{}
	for _, row := range scanned.supportRows {
		// 授权实例零支持项（领取/回收不复制资源事实）：旧行不产候选，只登记
		// 信息型差异；旧表随 contract 相删除。
		if account, known := accounts[row.AccountID]; known && account.Authorized {
			addDiff(report, diffItemOf(KindAuthorizedSupport, false, row.AccountID,
				accountKey(KindAuthorizedSupport, row.AccountID, row.ModelID), "", row.ModelID,
				"授权实例名下的旧支持项残留不复制；旧 account_supported_models 随 contract 相删除"))
			continue
		}
		class, normalized := classifySupportName(row.Upstream)
		key := accountKey(KindSupportName, row.AccountID, row.ModelID)
		if row.Upstream == "" && row.ModelScope == "" {
			// LEFT JOIN 未命中目录行：外键 RESTRICT 下不应出现，登记差异。
			addDiff(report, diffItemOf(KindSupportName, true, row.AccountID, key,
				ProblemTargetUnresolved, row.ModelID, "旧支持项引用的目录行不存在（models 缺行）"))
			continue
		}
		if row.Status == "disabled" {
			addDiff(report, diffItemOf(KindDisabledCatalog, false, row.AccountID,
				accountKey(KindDisabledCatalog, row.AccountID, row.ModelID), "", row.ModelID,
				"支持项引用的目录行 status=disabled，支持项照常迁移"))
		}
		if class != "exact" && class != "prefix" {
			addDiff(report, diffItemOf(KindSupportName, true, row.AccountID, key, class, row.ModelID,
				fmt.Sprintf("旧支持项名字非法（%s）：%q，需 map_to/set_prefix/discard 决策", class, normalized)))
		}
		if class == "prefix" {
			// 设计 §5.2：历史名字含 `*` 时只进差异清单，不写入目标支持项表；
			// 仅末尾单星可经 set_prefix 显式确认为 prefix（不决策不写入，
			// 禁止静默丢弃或静默解释为通配）。
			addDiff(report, diffItemOf(KindSupportName, true, row.AccountID, key, class, row.ModelID,
				fmt.Sprintf("旧支持项名 %q 以末尾单星结尾（合法 prefix 原名）：需 set_prefix 确认、map_to 改为具体名或 discard；不确认不写入目标表", normalized)))
		}
		composite := row.AccountID + "\x1f" + normalized
		group := groups[composite]
		if group == nil {
			group = &nameGroup{accountID: row.AccountID, name: normalized, class: class}
			groups[composite] = group
			groupOrder = append(groupOrder, group)
		}
		group.rowKeys = append(group.rowKeys, key)
		group.facts = append(group.facts, modelRowFact{
			modelID: row.ModelID, public: row.Public, scope: row.ModelScope, status: row.Status,
		})
	}

	// discard 决策按旧 model_id 移除贡献。
	discarded := map[string]bool{} // modelID -> true
	for _, group := range groupOrder {
		for _, key := range group.rowKeys {
			if decision, has := decisions[key]; has && decision.Action == ActionDiscard {
				for _, fact := range group.facts {
					if accountKey(KindSupportName, group.accountID, fact.modelID) == key {
						discarded[fact.modelID] = true
					}
				}
			}
		}
	}

	// 改名决策（map_to/set_prefix）以组为单位；目标名可与既有组合并。
	type renameDirective struct {
		target string
		mode   string
		key    string
	}
	renames := map[*nameGroup]renameDirective{}
	for _, group := range groupOrder {
		for _, key := range group.rowKeys {
			decision, has := decisions[key]
			if !has {
				continue
			}
			switch decision.Action {
			case ActionDiscard:
				continue
			case ActionMapTo, ActionSetPrefix:
				if decision.Action == ActionMapTo && !validExactTarget(decision.Target) {
					return nil, *report, fmt.Errorf("manifest 决策 %s: map_to target 必须是合法 exact 名，得到 %q", key, decision.Target)
				}
				if decision.Action == ActionSetPrefix && !validPrefixTarget(group.name, decision.Target) {
					return nil, *report, fmt.Errorf("manifest 决策 %s: set_prefix target 必须是同一名字 %q 的合法 prefix 原名，得到 %q",
						key, group.name, decision.Target)
				}
				mode := "exact"
				if decision.Action == ActionSetPrefix {
					mode = "prefix"
				}
				if existing, has := renames[group]; has && (existing.target != decision.Target || existing.mode != mode) {
					return nil, *report, fmt.Errorf("manifest 决策冲突：%s 与 %s 对同一名字组给出不同 map_to/set_prefix 目标", existing.key, key)
				}
				renames[group] = renameDirective{target: decision.Target, mode: mode, key: key}
			default:
				return nil, *report, fmt.Errorf("manifest 决策 %s: 动作 %s 不适用于 support-name 差异", key, decision.Action)
			}
		}
	}

	// 组装最终支持项候选：改名后的组落到目标名，未改名组保留原名。
	finalCandidates := map[string]*supportCandidate{} // accountID\x1fname -> candidate
	candidateOrder := []*supportCandidate{}
	for _, group := range groupOrder {
		directive, renaming := renames[group]
		name, mode := group.name, ""
		switch group.class {
		case "exact":
			mode = "exact"
		case "prefix":
			mode = "pending" // 未 set_prefix 决策不写入目标表
		default:
			mode = "invalid" // 未 map_to 决策不写入目标表
		}
		if renaming {
			name, mode = directive.target, directive.mode
		}
		if mode == "pending" || mode == "invalid" {
			continue
		}
		composite := group.accountID + "\x1f" + name
		candidate := finalCandidates[composite]
		if candidate == nil {
			candidate = &supportCandidate{AccountID: group.accountID, Name: name, Mode: mode}
			finalCandidates[composite] = candidate
			candidateOrder = append(candidateOrder, candidate)
		} else if candidate.Mode != mode {
			return nil, *report, fmt.Errorf("支持项 %s/%s 目标模式冲突（exact 与 prefix 并存，自然键唯一）", group.accountID, name)
		}
		for _, fact := range group.facts {
			if discarded[fact.modelID] {
				continue
			}
			candidate.SourceModelIDs = append(candidate.SourceModelIDs, fact.modelID)
			if fact.public != "" {
				candidate.Publics = append(candidate.Publics, fact.public)
			}
			if candidate.CatalogModelID == "" || fact.modelID < candidate.CatalogModelID {
				candidate.CatalogModelID = fact.modelID
			}
		}
	}
	for _, candidate := range candidateOrder {
		if len(candidate.SourceModelIDs) == 0 {
			continue // 全部贡献被 discard：不落行。
		}
		candidate.SourceModelIDs = distinctSorted(candidate.SourceModelIDs)
		candidate.Publics = distinctSorted(candidate.Publics)
		migrationPlan.Supports = append(migrationPlan.Supports, candidate)
	}
	sort.SliceStable(migrationPlan.Supports, func(i, j int) bool {
		left, right := migrationPlan.Supports[i], migrationPlan.Supports[j]
		if left.AccountID != right.AccountID {
			return left.AccountID < right.AccountID
		}
		return left.Name < right.Name
	})
	report.Counts["mergedSupports"] = len(migrationPlan.Supports)

	supportsByAccount := map[string][]*supportCandidate{}
	supportNamesByAccount := map[string][]string{}
	for _, candidate := range migrationPlan.Supports {
		supportsByAccount[candidate.AccountID] = append(supportsByAccount[candidate.AccountID], candidate)
		supportNamesByAccount[candidate.AccountID] = append(supportNamesByAccount[candidate.AccountID], candidate.Name)
	}
	for accountID := range supportNamesByAccount {
		sort.Strings(supportNamesByAccount[accountID])
	}

	// ---------- 2. add_exact_anchor / 空支持集 / 数量上限 ----------
	// anchorForHealth 记录本次已应用的 add_exact_anchor（设计 §5.2/§5.4：锚点
	// 兼任检查模型锚点——空支持项账户的旧检查模型无法解析，锚点是唯一收敛
	// 路径；只认显式锚点决策，不做「任意首个 exact 兜底」的静默改写）。
	anchorForHealth := map[string]string{} // accountID -> anchor target name
	for _, account := range scanned.accounts {
		if account.Authorized {
			continue // 授权实例零支持项、不参与回填与拒绝。
		}
		candidates := supportsByAccount[account.ID]
		hasExact := false
		for _, candidate := range candidates {
			if candidate.Mode == "exact" {
				hasExact = true
				break
			}
		}
		key := accountKey(KindEmptySupport, account.ID, "")
		anchorDecision, hasAnchor := decisions[key]
		if !hasExact {
			addDiff(report, diffItemOf(KindEmptySupport, !account.Deleted, account.ID, key, "", "",
				anchorDetail(account, len(candidates))))
			if hasAnchor {
				if anchorDecision.Action != ActionAddExactAnchor {
					return nil, *report, fmt.Errorf("manifest 决策 %s: 空支持集差异只接受 add_exact_anchor，得到 %s",
						key, anchorDecision.Action)
				}
				if !account.Deleted {
					target := anchorDecision.Target
					if !validExactTarget(target) {
						return nil, *report, fmt.Errorf("manifest 决策 %s: add_exact_anchor target 必须是合法 exact 名，得到 %q", key, target)
					}
					if openSimpleNameShadow(target, supportNamesByAccount[account.ID]) {
						return nil, *report, fmt.Errorf("manifest 决策 %s: add_exact_anchor target %q 与本账户既有支持项同名/通配重叠（目标态禁止）", key, target)
					}
					if indexSupportCandidate(supportsByAccount[account.ID], target) == nil {
						anchor := &supportCandidate{
							AccountID:  account.ID,
							Name:       target,
							Mode:       "exact",
							FromAnchor: true,
						}
						migrationPlan.Supports = append(migrationPlan.Supports, anchor)
						supportsByAccount[account.ID] = append(supportsByAccount[account.ID], anchor)
						supportNamesByAccount[account.ID] = append(supportNamesByAccount[account.ID], target)
						sort.Strings(supportNamesByAccount[account.ID])
					}
					// 锚点兼任检查模型锚点（§7 回填用）；与既有 exact 同名去重时
					// 同一确定性 ID 解析到该既有项。
					anchorForHealth[account.ID] = target
				}
			}
		} else if hasAnchor {
			return nil, *report, fmt.Errorf("manifest 决策 %s: 账户已有 exact 支持项，add_exact_anchor 不适用", key)
		}
		if len(supportsByAccount[account.ID]) > supportMaxPerAccount {
			addDiff(report, diffItemOf(KindSupportLimit, true, account.ID,
				accountKey(KindSupportLimit, account.ID, ""), "", "",
				fmt.Sprintf("账户支持项 %d 项超每账户 %d 项上限，需窗口前收缩", len(supportsByAccount[account.ID]), supportMaxPerAccount)))
		}
	}
	sort.SliceStable(migrationPlan.Supports, func(i, j int) bool {
		left, right := migrationPlan.Supports[i], migrationPlan.Supports[j]
		if left.AccountID != right.AccountID {
			return left.AccountID < right.AccountID
		}
		return left.Name < right.Name
	})
	report.Counts["plannedSupports"] = len(migrationPlan.Supports)

	// ---------- 3. family 选择（每账户一次） ----------
	familyChoice := map[string]familyResolution{}
	for _, account := range scanned.accounts {
		familyChoice[account.ID] = chooseFamily(account, scanned.connections[account.ID])
	}

	// 旧映射目标解析索引必须按账户隔离：同一 models 行可被多个账户的支持项
	// 引用，全局 map 会让后遍历账户覆盖前者，最终把映射指向别的账户支持项；
	// 目标态外键 (account_id, target_supported_model_id) 在真实 PG 上直接
	// 23503（dev 演练实锤）。目标只能解析到本账户合并后的支持项。
	modelIndexByAccount := map[string]map[string]*supportCandidate{}
	for _, candidate := range migrationPlan.Supports {
		index := modelIndexByAccount[candidate.AccountID]
		if index == nil {
			index = map[string]*supportCandidate{}
			modelIndexByAccount[candidate.AccountID] = index
		}
		for _, modelID := range candidate.SourceModelIDs {
			index[modelID] = candidate
		}
	}

	// ---------- 4. 旧映射迁移（entry-map 决策先行） ----------
	type mappingWork struct {
		row    oldMappingRow
		source string // 决策改写后的源名
	}
	works := make([]mappingWork, 0, len(scanned.mappingRows))
	for _, row := range scanned.mappingRows {
		// 授权实例零映射：旧行不迁移，只登记信息型差异（旧表随 contract 删除）。
		if account, known := accounts[row.AccountID]; known && account.Authorized {
			addDiff(report, diffItemOf(KindAuthorizedSupport, false, row.AccountID,
				accountKey(KindAuthorizedSupport, row.AccountID, row.ID), "", row.ID,
				"授权实例名下的旧映射残留不迁移；旧 account_entry_mappings 随 contract 相删除"))
			continue
		}
		key := accountKey(KindEntryMap, row.AccountID, row.ID)
		// 全量问题清单：同一行多问题全部披露（不按第一问题短路），决策以
		// 全部问题可修复为前提。
		problems := entryMapProblems(row, supportNamesByAccount[row.AccountID], modelIndexByAccount[row.AccountID])
		if len(problems) == 0 {
			works = append(works, mappingWork{row: row, source: row.Source})
			continue
		}
		addDiff(report, diffItemOf(KindEntryMap, true, row.AccountID, key,
			strings.Join(problems, ","), row.ID, entryMapDetail(problems, row)))
		decision, has := decisions[key]
		if !has {
			continue
		}
		switch decision.Action {
		case ActionDiscard:
			// 显式丢弃：不迁移。
		case ActionMapTo:
			// map_to 只改源名：问题清单中的每一项都必须是源名类，否则决策无效
			//（target-unresolved / family-pair 无法由改名修复，只接受 discard）。
			for _, problem := range problems {
				switch problem {
				case ProblemShadowsSupport, ProblemEmpty, ProblemTooLong,
					ProblemIllegalStar, ProblemIllegalChars, ProblemPathSegment:
				default:
					return nil, *report, fmt.Errorf("manifest 决策 %s: 问题 %s 无法由 map_to 修复（只接受 discard）", key, problem)
				}
			}
			if !validExactTarget(decision.Target) {
				return nil, *report, fmt.Errorf("manifest 决策 %s: map_to target 必须是合法 exact 名，得到 %q", key, decision.Target)
			}
			if openSimpleNameShadow(decision.Target, supportNamesByAccount[row.AccountID]) {
				return nil, *report, fmt.Errorf("manifest 决策 %s: map_to target %q 仍与支持项同名/重叠", key, decision.Target)
			}
			works = append(works, mappingWork{row: row, source: decision.Target})
		default:
			return nil, *report, fmt.Errorf("manifest 决策 %s: 动作 %s 不适用于 entry-map 差异", key, decision.Action)
		}
	}

	// ---------- 5. public≠upstream 生成的映射（public-map 决策先行） ----------
	type generatedWork struct {
		accountID     string
		source        string
		targetSupport *supportCandidate
		modelID       string
	}
	generated := []generatedWork{}
	for _, candidate := range migrationPlan.Supports {
		if candidate.FromAnchor {
			continue // 锚点是补声明，不产生生成映射。
		}
		resolution := familyChoice[candidate.AccountID]
		if resolution.family == "" {
			account := accounts[candidate.AccountID]
			if !account.Authorized && len(candidate.Publics) > 0 {
				addDiff(report, diffItemOf(KindSkippedFamily, false, candidate.AccountID,
					accountKey(KindSkippedFamily, candidate.AccountID, ""), "", "",
					"账户没有可执行 "+strings.Join(capabilityDomainFamilies(account.Domain), "/")+" family 的启用连接，public≠upstream 映射行跳过（信息型）"))
			}
			continue
		}
		for _, public := range candidate.Publics {
			if public == candidate.Name {
				continue
			}
			key := accountKey(KindPublicMap, candidate.AccountID, public)
			class, _ := classifyMappingSourceName(public)
			problem := ""
			if class != "exact" {
				problem = class
			} else if openSimpleNameShadow(public, supportNamesByAccount[candidate.AccountID]) {
				problem = ProblemShadowsSupport
			}
			if problem == "" {
				generated = append(generated, generatedWork{
					accountID: candidate.AccountID, source: public,
					targetSupport: candidate, modelID: candidate.CatalogModelID})
				continue
			}
			addDiff(report, diffItemOf(KindPublicMap, true, candidate.AccountID, key, problem, candidate.CatalogModelID,
				fmt.Sprintf("旧公开名 %q 无法直接生成映射（%s），需 map_to/discard 决策", public, problem)))
			decision, has := decisions[key]
			if !has {
				continue
			}
			switch decision.Action {
			case ActionDiscard:
			case ActionMapTo:
				if !validExactTarget(decision.Target) {
					return nil, *report, fmt.Errorf("manifest 决策 %s: map_to target 必须是合法 exact 名，得到 %q", key, decision.Target)
				}
				if openSimpleNameShadow(decision.Target, supportNamesByAccount[candidate.AccountID]) {
					return nil, *report, fmt.Errorf("manifest 决策 %s: map_to target %q 仍与支持项同名/重叠", key, decision.Target)
				}
				generated = append(generated, generatedWork{
					accountID: candidate.AccountID, source: decision.Target,
					targetSupport: candidate, modelID: candidate.CatalogModelID})
			default:
				return nil, *report, fmt.Errorf("manifest 决策 %s: 动作 %s 不适用于 public-map 差异", key, decision.Action)
			}
		}
	}

	// ---------- 6. 自然键占用与冲突（keep_existing / replace_target） ----------
	// naturalKey 存计划行下标（不是值拷贝指针）：replace_target 必须改写真正
	// 落计划的行，而不是占用登记的副本。
	naturalKey := map[string]int{} // account\x1fsource\x1ffamily -> migrationPlan.Mappings 下标

	for _, work := range works {
		// 决策后进入 works 的映射独立复验最终态（不依赖问题清单顺序或第一问题
		// 为空的判定）：目标可解析、family pair、源名不遮蔽，任一不成立直接
		// 报错拒绝执行。
		target := modelIndexByAccount[work.row.AccountID][work.row.TargetModel]
		if target == nil {
			return nil, *report, fmt.Errorf("映射 %s 决策后目标旧 model_id %s 仍无法解析到合并后支持项（discard 该映射或修正支持项后重跑 dry-run）",
				work.row.ID, work.row.TargetModel)
		}
		if !allowedMappingPairs(work.row.SourceFamily, work.row.TargetFamily) {
			return nil, *report, fmt.Errorf("映射 %s 决策后 family pair (%s -> %s) 仍不在允许矩阵内（只接受 discard）",
				work.row.ID, work.row.SourceFamily, work.row.TargetFamily)
		}
		if openSimpleNameShadow(work.source, supportNamesByAccount[work.row.AccountID]) {
			return nil, *report, fmt.Errorf("映射 %s 决策后源名 %q 仍与本账户支持项同名/通配重叠", work.row.ID, work.source)
		}
		mapping := plannedMapping{
			ID:              work.row.ID,
			AccountID:       work.row.AccountID,
			Source:          work.source,
			SourceMode:      "exact",
			SourceFamily:    work.row.SourceFamily,
			TargetSupportID: SupportItemID(target.AccountID, target.Name),
			TargetFamily:    work.row.TargetFamily,
			TargetConn:      work.row.TargetConn,
			Enabled:         work.row.Enabled,
		}
		composite := mapping.AccountID + "\x1f" + mapping.Source + "\x1f" + mapping.SourceFamily
		if idx, has := naturalKey[composite]; !has {
			migrationPlan.Mappings = append(migrationPlan.Mappings, mapping)
			naturalKey[composite] = len(migrationPlan.Mappings) - 1
			continue
		} else {
			occupant := &migrationPlan.Mappings[idx]
			if occupant.TargetSupportID == mapping.TargetSupportID &&
				occupant.TargetFamily == mapping.TargetFamily && occupant.TargetConn == mapping.TargetConn {
				continue // 同目标重复：跳过。
			}
			if err := resolveNKConflict(report, decisions, occupant, mapping, work.row.ID,
				fmt.Sprintf("映射自然键 (%s, %s, %s) 已有异目标行（target=%s），迁移候选 target=%s，需 keep_existing/replace_target 决策",
					mapping.AccountID, mapping.Source, mapping.SourceFamily, occupant.TargetSupportID, mapping.TargetSupportID)); err != nil {
				return nil, *report, err
			}
		}
	}

	for _, work := range generated {
		// 生成路径同样做最终态复验：目标支持项必须在最终计划中，源名不得
		// 与最终支持名集合重叠。
		if work.targetSupport == nil {
			return nil, *report, fmt.Errorf("生成映射（账户 %s，源 %s）目标支持项缺失（内部不变量违反）", work.accountID, work.source)
		}
		resolution := familyChoice[work.accountID]
		if openSimpleNameShadow(work.source, supportNamesByAccount[work.accountID]) {
			return nil, *report, fmt.Errorf("生成映射源 %q（账户 %s）与本账户支持项同名/通配重叠（决策后仍成立）", work.source, work.accountID)
		}
		mapping := plannedMapping{
			ID:              GeneratedMappingID(work.accountID, work.source, resolution.family),
			AccountID:       work.accountID,
			Source:          work.source,
			SourceMode:      "exact",
			SourceFamily:    resolution.family,
			TargetSupportID: SupportItemID(work.targetSupport.AccountID, work.targetSupport.Name),
			TargetFamily:    resolution.family,
			TargetConn:      resolution.connectionID,
			Enabled:         1,
		}
		composite := mapping.AccountID + "\x1f" + mapping.Source + "\x1f" + mapping.SourceFamily
		if idx, has := naturalKey[composite]; !has {
			migrationPlan.Mappings = append(migrationPlan.Mappings, mapping)
			naturalKey[composite] = len(migrationPlan.Mappings) - 1
			continue
		} else {
			occupant := &migrationPlan.Mappings[idx]
			if occupant.TargetSupportID == mapping.TargetSupportID &&
				occupant.TargetConn == mapping.TargetConn {
				continue // 同目标重复。
			}
			if err := resolveNKConflict(report, decisions, occupant, mapping, work.modelID,
				fmt.Sprintf("生成的映射自然键 (%s, %s, %s) 已有异目标行（target=%s），迁移候选 target=%s，需 keep_existing/replace_target 决策",
					mapping.AccountID, mapping.Source, mapping.SourceFamily, occupant.TargetSupportID, mapping.TargetSupportID)); err != nil {
				return nil, *report, err
			}
		}
	}
	report.Counts["plannedMappings"] = len(migrationPlan.Mappings)

	// ---------- 6.5 终态不变量：映射源不得与本账户支持项同名/通配重叠 ----------
	// （设计 §6.2；迁移只产出 exact 源，覆盖「精确源 vs 精确支持项」与「精确
	// 源 vs 通配支持项」两象限。改名/锚点/map_to 决策引入的重叠在此显式报错，
	// 而不是悄悄落行；存量重叠已由第 4/5 节登记差异并要求决策，不会进入
	// Mappings。）
	for _, mapping := range migrationPlan.Mappings {
		if openSimpleNameShadow(mapping.Source, supportNamesByAccount[mapping.AccountID]) {
			return nil, *report, fmt.Errorf("终态不变量违反：映射 %s（账户 %s）源名 %q 与本账户支持项同名/通配重叠；discard 该映射或调整决策后重跑 dry-run",
				mapping.ID, mapping.AccountID, mapping.Source)
		}
	}

	// ---------- 7. 检查模型回填 ----------
	for _, account := range scanned.accounts {
		if account.Authorized {
			// 授权实例强制 NULL（不复制资源事实）。
			migrationPlan.HealthCheck[account.ID] = ""
			continue
		}
		hc := trimOrEmpty(account.HealthModel)
		candidates := supportsByAccount[account.ID]
		resolved := resolveHealthCheck(hc, candidates)
		if resolved == "" {
			// 无法从旧文本解析时只认显式 add_exact_anchor 决策：锚点即检查模型
			// 锚点（设计 §5.4），不做任意 exact 兜底。
			if anchorTarget, has := anchorForHealth[account.ID]; has {
				resolved = SupportItemID(account.ID, anchorTarget)
			}
		}
		migrationPlan.HealthCheck[account.ID] = resolved
		if resolved != "" {
			continue
		}
		key := accountKey(KindHealthCheck, account.ID, "")
		addDiff(report, diffItemOf(KindHealthCheck, !account.Deleted, account.ID, key, "", "",
			healthCheckDetail(hc, len(candidates), account.Deleted)))
	}

	// ---------- 8. 媒体快照补写 ----------
	for _, job := range scanned.media {
		if job.TargetUpstreamModel != "" {
			continue
		}
		model := job.Model
		if trimOrEmpty(model) == "" {
			addDiff(report, diffItemOf(KindMediaSnapshot, true, "", accountKey(KindMediaSnapshot, "", job.ID), "", job.ID,
				"非终态媒体任务快照缺 target_upstream_model 且 request_snapshot_json.model 为空，无法补写；需窗口前人工处置任务终态"))
			continue
		}
		migrationPlan.MediaBackfill[job.ID] = model
	}
	report.Counts["mediaBackfills"] = len(migrationPlan.MediaBackfill)

	// ---------- 9. 个人行归属 ----------
	referencedModels := map[string]bool{}
	for _, row := range scanned.supportRows {
		referencedModels[row.ModelID] = true
	}
	unreferenced := 0
	for _, personal := range scanned.personals {
		if referencedModels[personal.ID] {
			continue
		}
		unreferenced++
		addDiff(report, diffItemOf(KindPersonalRow, false, "", accountKey(KindPersonalRow, "", personal.ID), "", personal.ID,
			"无任何账户引用的 personal 目录行，contract 相删除（discard 仅作留痕决策）"))
	}
	report.Counts["unreferencedPersonalRows"] = unreferenced
	report.Counts["referencedPersonalRows"] = len(scanned.personals) - unreferenced

	// ---------- 9.5 models 身份三元组冲突（旧四元组索引遗留） ----------
	for _, collision := range scanned.collisions {
		addDiff(report, diffItemOf(KindIdentityCollision, true, "",
			fmt.Sprintf("models-identity:%s:%s", collision.VendorCode, collision.Upstream), "", "",
			fmt.Sprintf("models 在 (vendor=%s, scope∈{builtin,global}, upstream=%s) 下有 %d 行；步骤 7 重建三元组身份唯一索引前必须人工收敛为 1 行",
				collision.VendorCode, collision.Upstream, collision.Count)))
	}

	// 决策完整性校验不在此处：probeWithManifest（preflight.go）在哈希复核后
	// 统一调用 validateDecisions，保证「决策改变了阻塞差异集合」优先于逐项
	// 完整性错误被报告。

	return migrationPlan, *report, nil
}

// resolveNKConflict 处理自然键异目标冲突：无决策登记阻塞差异；keep_existing
// 保留既有行；replace_target 把既有行目标改写为迁移候选的目标。
func resolveNKConflict(report *Report, decisions map[string]ManifestItem, occupant *plannedMapping, candidate plannedMapping, oldKey, detail string) error {
	conflictKey := fmt.Sprintf("nk:%s:%s:%s:%s", candidate.AccountID, candidate.Source, candidate.SourceFamily, candidate.TargetSupportID)
	addDiff(report, diffItemOf(KindNKConflict, true, candidate.AccountID, conflictKey, "", oldKey, detail))
	decision, has := decisions[conflictKey]
	if !has {
		return nil // 无决策：Apply 阶段由 validateDecisions 阻塞。
	}
	switch decision.Action {
	case ActionKeepExisting:
		return nil
	case ActionReplaceTarget:
		occupant.TargetSupportID = candidate.TargetSupportID
		occupant.TargetFamily = candidate.TargetFamily
		occupant.TargetConn = candidate.TargetConn
		return nil
	default:
		return fmt.Errorf("manifest 决策 %s: 自然键冲突只接受 keep_existing/replace_target，得到 %s", conflictKey, decision.Action)
	}
}

// resolveHealthCheck 按设计 §13 两级解析检查模型：先在该账户支持项
// upstream_model 精确匹配，未命中再在旧公开名中匹配（多义返回空）。两级都
// 只解析到 match_mode=exact 的支持项——检查模型必须是具体项，指向通配的进
// 差异清单（设计 §13「指向通配的进差异清单」）。
func resolveHealthCheck(hc string, candidates []*supportCandidate) string {
	if hc == "" {
		return ""
	}
	for _, candidate := range candidates {
		if candidate.Mode == "exact" && candidate.Name == hc {
			return SupportItemID(candidate.AccountID, candidate.Name)
		}
	}
	matched := map[string]bool{}
	for _, candidate := range candidates {
		if candidate.Mode != "exact" {
			continue // 指向通配支持项按差异清单处置，不静默回填。
		}
		for _, public := range candidate.Publics {
			if public == hc {
				matched[SupportItemID(candidate.AccountID, candidate.Name)] = true
			}
		}
	}
	if len(matched) == 1 {
		for id := range matched {
			return id
		}
	}
	return ""
}

// familyResolution 是一账户生成映射的 family 与目标连接。
type familyResolution struct {
	family       string
	connectionID string
}

// chooseFamily 按能力域与连接可执行形态选生成映射 family（设计 §5.2）：
// chat 按候选序取第一个连接具备形态的 family（Gemini stream 形态按同族归一
// 计入 generate_content）；video 要求四形态齐备；tts 要求 audio_speech；
// image/embedding/rerank 五域不要求 mode，只需存在启用连接。
func chooseFamily(account accountRow, connections []connectionRow) familyResolution {
	families := capabilityDomainFamilies(account.Domain)
	needsModes := domainNeedsConnectionModes(account.Domain)
	for _, family := range families {
		modes := familySourceModes[family]
		for _, connection := range connections {
			if !needsModes {
				return familyResolution{family: family, connectionID: connection.ID}
			}
			if family == "video_generation" {
				if connectionHasAllModes(connection, modes) {
					return familyResolution{family: family, connectionID: connection.ID}
				}
				continue
			}
			if connectionHasAnyMode(connection, modes) {
				return familyResolution{family: family, connectionID: connection.ID}
			}
		}
	}
	return familyResolution{}
}

func connectionHasAnyMode(connection connectionRow, modes []string) bool {
	for _, mode := range modes {
		for _, candidate := range connection.Modes {
			if candidate == mode {
				return true
			}
		}
	}
	return false
}

func connectionHasAllModes(connection connectionRow, modes []string) bool {
	for _, mode := range modes {
		found := false
		for _, candidate := range connection.Modes {
			if candidate == mode {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func distinctSorted(values []string) []string {
	seen := map[string]bool{}
	unique := make([]string, 0, len(values))
	for _, value := range values {
		if seen[value] {
			continue
		}
		seen[value] = true
		unique = append(unique, value)
	}
	sort.Strings(unique)
	return unique
}

func indexSupportCandidate(candidates []*supportCandidate, name string) *supportCandidate {
	for _, candidate := range candidates {
		if candidate.Name == name {
			return candidate
		}
	}
	return nil
}

func anchorDetail(account accountRow, supportCount int) string {
	state := "支持集合为空"
	if supportCount > 0 {
		state = "支持集合没有 exact 锚点（纯通配）"
	}
	if account.Deleted {
		return state + "；软删账户豁免阻塞"
	}
	return state + "；非软删资源账户必须由 add_exact_anchor 指定合法具体名"
}

func healthCheckDetail(hc string, supportCount int, deleted bool) string {
	base := fmt.Sprintf("检查模型 %q 无法解析到合并后的支持项（支持项 %d 项）", hc, supportCount)
	if hc == "" {
		base = fmt.Sprintf("检查模型为空（支持项 %d 项）", supportCount)
	}
	if deleted {
		return base + "；软删账户检查模型保持 NULL（信息型）"
	}
	return base + "；经 support-name map_to 重命名或窗口前修正账户后重跑 dry-run"
}

// entryMapProblems 汇总旧映射行的全部迁移问题（不短路：同一行多问题全披露）。
// 顺序：源名类 → 目标解析 → family pair。
func entryMapProblems(row oldMappingRow, supportNames []string, modelIndex map[string]*supportCandidate) []string {
	problems := []string{}
	class, _ := classifyMappingSourceName(row.Source)
	if class != "exact" {
		problems = append(problems, class)
	} else if openSimpleNameShadow(row.Source, supportNames) {
		problems = append(problems, ProblemShadowsSupport)
	}
	if _, resolvable := modelIndex[row.TargetModel]; !resolvable {
		problems = append(problems, ProblemTargetUnresolved)
	}
	if !allowedMappingPairs(row.SourceFamily, row.TargetFamily) {
		problems = append(problems, ProblemFamilyPair)
	}
	return problems
}

func entryMapDetail(problems []string, row oldMappingRow) string {
	parts := make([]string, 0, len(problems))
	for _, problem := range problems {
		switch problem {
		case ProblemTargetUnresolved:
			parts = append(parts, fmt.Sprintf("目标旧 model_id %s 无法解析到合并后支持项（支持项名字非法/被丢弃/账户无该行）", row.TargetModel))
		case ProblemShadowsSupport:
			parts = append(parts, fmt.Sprintf("源名 %q 与本账户支持项同名/通配重叠（目标态禁止）", row.Source))
		case ProblemFamilyPair:
			parts = append(parts, fmt.Sprintf("family pair (%s -> %s) 不在允许 pair 矩阵内", row.SourceFamily, row.TargetFamily))
		default:
			parts = append(parts, fmt.Sprintf("源名 %q 非法（%s）", row.Source, problem))
		}
	}
	return fmt.Sprintf("映射 %s：%s", row.ID, strings.Join(parts, "；"))
}
