package accountstransfer

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// 父子账户嵌套导入（v5，AI账户父子账户与多Key容器设计 §10.4）：
// families[].members[] 先按普通账户计划函数逐成员归一化（共享配置合并到
// 每个成员），再以族为单位执行同一事务；族级或任一成员失败整族失败，其他
// 族继续。v4 扁平 accounts 路径保持不变。

// ImportFamiliesSummary 是 v5 父容器汇总。
type ImportFamiliesSummary struct {
	Total  int `json:"total"`
	Create int `json:"create"`
	Skip   int `json:"skip"`
	Failed int `json:"failed"`
}

// ImportFamilyItem 是 v5 导入预览/执行结果的父容器条目；成员嵌套在
// members[]，不进入顶层 accounts。
type ImportFamilyItem struct {
	Index                int          `json:"index"`
	Ref                  *string      `json:"ref,omitempty"`
	Name                 *string      `json:"name,omitempty"`
	BaseURL              *string      `json:"baseUrl,omitempty"`
	GroupID              *string      `json:"groupId,omitempty"`
	GroupName            *string      `json:"groupName,omitempty"`
	FamilyTier           *int         `json:"familyTier,omitempty"`
	SuperPriorityEnabled *bool        `json:"superPriorityEnabled,omitempty"`
	FallbackEnabled      *bool        `json:"fallbackEnabled,omitempty"`
	LockEnabled          *bool        `json:"lockEnabled,omitempty"`
	AccountExpiresAt     *string      `json:"accountExpiresAt,omitempty"`
	Action               string       `json:"action"`
	Messages             []string     `json:"messages"`
	Warnings             []string     `json:"warnings"`
	FamilyID             *string      `json:"familyId,omitempty"`
	Members              []ImportItem `json:"members"`
}

type importFamilyPlan struct {
	item         ImportFamilyItem
	members      []importAccountPlan
	sharedConfig string

	providerCode         string
	protocolFamily       string
	capabilityDomain     string
	connectionPresetCode string
	accountExpiresAt     *string
	familyTier           int
	superPriorityEnabled bool
	fallbackEnabled      bool
	lockEnabled          bool
}

var importFamilyKeys = map[string]bool{
	"ref": true, "name": true, "baseUrl": true, "groupId": true, "groupName": true,
	"familyTier": true, "superPriorityEnabled": true, "fallbackEnabled": true,
	"lockEnabled": true, "accountExpiresAt": true, "shared": true, "members": true,
}

var importFamilySharedKeys = map[string]bool{
	"providerCode": true, "protocolFamily": true, "capabilityDomain": true,
	"protocolFace": true, "protocols": true, "testProtocol": true,
	"supportedModels": true, "healthCheckModel": true,
	// 代理池导入引用：账户仅绑池；shared 的旧直连键 proxyRef/proxyProfileId
	// 不由白名单接受，planImportFamily 显式逐项拒绝定制文案。
	"proxyPoolRef": true, "proxyPoolId": true,
	"tags": true, "availabilitySchedule": true,
	"temporaryUnavailableContinuousProbeEnabled": true, "backgroundProbeEnabled": true,
	"modelMappings": true, "serviceTierOverride": true, "reasoningEffortOverride": true,
	"errorPolicyRules": true, "errorHandlingRuleOverrides": true, "responseInspectionRules": true,
}

var importFamilyMemberKeys = map[string]bool{
	"ref": true, "status": true, "credentials": true, "priority": true,
	"concurrencyLimit": true, "rpmLimit": true, "superPriorityEnabled": true,
	"fallbackEnabled": true, "notes": true,
}

// planImportFamily 解析并归一化一个族。成员计划复用 planImportAccount：
// 把族级 shared 字段合并进成员记录后，所有既有 provider/协议/模型/代理/分组
// 校验与 v4 单账户导入完全同源。
func (s *Service) planImportFamily(ctx context.Context, value any, index int, planCtx *importPlanContext,
	groupIDsByKey map[string]string,
	groupNamesToCreate map[string]ImportGroupCreatePlan, nextAccountIndex *int,
) (importFamilyPlan, error) {
	plan := importFamilyPlan{
		item: ImportFamilyItem{
			Index: index, Action: ImportActionCreate, Messages: []string{}, Warnings: []string{},
		},
	}
	messages := &plan.item.Messages
	record, ok := value.(map[string]any)
	if !ok {
		plan.item.Action = ImportActionFailed
		plan.item.Messages = append(plan.item.Messages, "父子账户族必须是对象")
		return plan, nil
	}
	appendUnknownImportFields(record, importFamilyKeys, "父子账户族", messages)
	plan.item.Ref = TextPointerOrNil(ImportOptionalTextField(record, "ref", "族 ref", messages))
	plan.item.Name = TextPointerOrNil(ImportOptionalTextField(record, "name", "族名称", messages))
	plan.item.BaseURL = TextPointerOrNil(ImportOptionalTextField(record, "baseUrl", "族 baseUrl", messages))
	plan.item.GroupID = TextPointerOrNil(ImportOptionalTextField(record, "groupId", "族 groupId", messages))
	plan.item.GroupName = TextPointerOrNil(ImportOptionalTextField(record, "groupName", "族 groupName", messages))
	familyTier := ImportOptionalNonNegativeIntegerField(record, "familyTier", "族 familyTier", messages)
	if familyTier > 0 {
		plan.familyTier = familyTier
		plan.item.FamilyTier = &plan.familyTier
	}
	superPriority := ImportOptionalBooleanField(record, "superPriorityEnabled", "族 superPriorityEnabled", messages)
	fallback := ImportOptionalBooleanField(record, "fallbackEnabled", "族 fallbackEnabled", messages)
	lockEnabled := ImportOptionalBooleanField(record, "lockEnabled", "族 lockEnabled", messages)
	if superPriority != nil {
		plan.superPriorityEnabled = *superPriority
	}
	if fallback != nil {
		plan.fallbackEnabled = *fallback
	}
	if lockEnabled != nil {
		plan.lockEnabled = *lockEnabled
	}
	plan.item.SuperPriorityEnabled = superPriority
	plan.item.FallbackEnabled = fallback
	plan.item.LockEnabled = lockEnabled
	plan.item.AccountExpiresAt = TextPointerOrNil(ImportOptionalDateTimeField(record, "accountExpiresAt", "族 accountExpiresAt", messages))
	plan.accountExpiresAt = plan.item.AccountExpiresAt
	if plan.superPriorityEnabled && plan.fallbackEnabled {
		plan.item.Messages = append(plan.item.Messages, "整族超级优先与整族降级备用不能同时开启")
	}
	if plan.item.Name == nil || strings.TrimSpace(*plan.item.Name) == "" {
		plan.item.Messages = append(plan.item.Messages, "族名称不能为空")
	}
	if plan.item.BaseURL == nil || strings.TrimSpace(*plan.item.BaseURL) == "" {
		plan.item.Messages = append(plan.item.Messages, "族 baseUrl 不能为空")
	}
	if (plan.item.GroupID == nil || strings.TrimSpace(*plan.item.GroupID) == "") &&
		(plan.item.GroupName == nil || strings.TrimSpace(*plan.item.GroupName) == "") {
		plan.item.Messages = append(plan.item.Messages, "族必须选择分组（groupId 或 groupName）")
	}

	sharedRecord, _ := record["shared"].(map[string]any)
	if _, exists := record["shared"]; !exists {
		plan.item.Messages = append(plan.item.Messages, "族 shared 不能为空")
	} else if sharedRecord == nil {
		plan.item.Messages = append(plan.item.Messages, "族 shared 必须是对象")
	} else if accountImportHasRetiredProxyBinding(sharedRecord) {
		// 家庭 shared 含旧直连代理键（proxyProfileId/proxyRef）逐项 failed
		// 定制文案；过滤校验视图避免通用未知字段报错覆盖定制文案，不改原数据。
		plan.item.Messages = append(plan.item.Messages, accountImportProxyProfileRetiredMessage)
		appendUnknownImportFields(filterImportRetiredProxyBindingKeys(sharedRecord), importFamilySharedKeys, "族 shared", messages)
	} else {
		appendUnknownImportFields(sharedRecord, importFamilySharedKeys, "族 shared", messages)
	}
	if len(plan.item.Messages) > 0 {
		plan.item.Action = ImportActionFailed
		return plan, nil
	}

	rawMembers, _ := record["members"].([]any)
	if _, exists := record["members"]; !exists {
		plan.item.Messages = append(plan.item.Messages, "族 members 不能为空")
	} else if rawMembers == nil {
		plan.item.Messages = append(plan.item.Messages, "族 members 必须是数组")
	}
	if len(rawMembers) == 0 {
		plan.item.Messages = append(plan.item.Messages, "族至少需要 1 个子账户")
	}
	if len(rawMembers) > 20 {
		plan.item.Messages = append(plan.item.Messages, "族最多 20 个子账户")
	}
	if len(plan.item.Messages) > 0 {
		plan.item.Action = ImportActionFailed
		return plan, nil
	}

	sharedBase, sharedCredentials, err := familySharedToAccountRecord(sharedRecord)
	if err != nil {
		plan.item.Messages = append(plan.item.Messages, err.Error())
		plan.item.Action = ImportActionFailed
		return plan, nil
	}
	names := accountscore.BatchNumberedNames(strings.TrimSpace(*plan.item.Name), len(rawMembers))
	seenKeys := map[string]bool{}
	for memberIndex, rawMember := range rawMembers {
		memberRecord, ok := rawMember.(map[string]any)
		if !ok {
			plan.item.Messages = append(plan.item.Messages, fmt.Sprintf("第 %d 个子账户必须是对象", memberIndex+1))
			plan.item.Action = ImportActionFailed
			break
		}
		memberMessages := &[]string{}
		memberView := memberRecord
		if accountImportHasRetiredProxyBinding(memberRecord) {
			// 子账户行同样只允许绑池：旧直连代理键由 planImportAccount 显式
			// 逐项拒绝定制文案，未知字段校验使用过滤视图避免叠加通用报错。
			memberView = filterImportRetiredProxyBindingKeys(memberRecord)
		}
		appendUnknownImportFields(memberView, importFamilyMemberKeys, fmt.Sprintf("第 %d 个子账户", memberIndex+1), memberMessages)
		credentials := map[string]any{}
		for key, value := range sharedCredentials {
			credentials[key] = value
		}
		memberCredentials, _ := memberRecord["credentials"].(map[string]any)
		if memberCredentials == nil {
			*memberMessages = append(*memberMessages, "子账户 credentials 必须是对象且包含 api_key")
		} else {
			for key, value := range memberCredentials {
				if key != "api_key" {
					*memberMessages = append(*memberMessages, "子账户 credentials 只支持 api_key："+key)
					continue
				}
				credentials[key] = value
			}
		}
		apiKey, _ := credentials["api_key"].(string)
		apiKey = strings.TrimSpace(apiKey)
		if apiKey == "" {
			*memberMessages = append(*memberMessages, "子账户 API Key 不能为空")
		} else if seenKeys[apiKey] {
			*memberMessages = append(*memberMessages, "同一族内 API Key 不能重复")
		} else {
			seenKeys[apiKey] = true
		}
		merged := map[string]any{}
		for key, value := range sharedBase {
			merged[key] = value
		}
		merged["name"] = names[memberIndex]
		merged["credentials"] = credentials
		if plan.item.BaseURL != nil {
			merged["baseUrl"] = *plan.item.BaseURL
		}
		if plan.item.GroupID != nil {
			merged["groupId"] = *plan.item.GroupID
		}
		if plan.item.GroupName != nil {
			merged["groupName"] = *plan.item.GroupName
		}
		if plan.accountExpiresAt != nil {
			merged["accountExpiresAt"] = *plan.accountExpiresAt
		}
		for key, value := range memberRecord {
			if key == "credentials" {
				continue
			}
			merged[key] = value
		}
		memberPlan, planErr := s.planImportAccount(ctx, merged, *nextAccountIndex, planCtx, groupIDsByKey, groupNamesToCreate)
		*nextAccountIndex = *nextAccountIndex + 1
		if planErr != nil {
			return plan, planErr
		}
		if len(*memberMessages) > 0 {
			memberPlan.item.Action = ImportActionFailed
			memberPlan.item.Messages = append(memberPlan.item.Messages, *memberMessages...)
		}
		plan.members = append(plan.members, memberPlan)
	}

	// 族级连接身份以首个成员归一化结果为准；所有成员必须与父层一致。
	if len(plan.members) > 0 {
		first := &plan.members[0]
		plan.providerCode = first.source.providerCode
		plan.protocolFamily = first.source.protocolFamily
		plan.capabilityDomain = first.source.capabilityDomain
		plan.connectionPresetCode = first.source.connectionPreset
		canonical, err := canonicalFamilyShared(first)
		if err != nil {
			plan.item.Messages = append(plan.item.Messages, err.Error())
			// 预览阶段族计划失败必须同时置 failed，否则 canImport 仍为 true，
			// 用户确认后才在执行期失败（与 §10.4 的 all-or-nothing 口径不符）。
			plan.item.Action = ImportActionFailed
		} else {
			plan.sharedConfig = canonical
		}
	}
	for index := range plan.members {
		if plan.members[index].item.Action != ImportActionCreate {
			plan.item.Action = ImportActionFailed
			plan.item.Messages = append(plan.item.Messages, fmt.Sprintf("子账户 %d 计划失败，整族不会导入", index+1))
		}
	}
	return plan, nil
}

// familySharedToAccountRecord 把 v5 shared 转换成 planImportAccount 可消费的
// 账户记录字段与凭据片段。类型化规则/覆盖在导出侧是顶层字段，导入时回填到
// 账户凭据的同名 snake_case 键，再由既有创建链归一化。
func familySharedToAccountRecord(shared map[string]any) (map[string]any, map[string]any, error) {
	record := map[string]any{}
	credentials := map[string]any{}
	for key, value := range shared {
		switch key {
		case "serviceTierOverride":
			if value == nil {
				continue
			}
			text, ok := value.(string)
			if !ok {
				return nil, nil, fmt.Errorf("族 shared.serviceTierOverride 必须是字符串")
			}
			if strings.TrimSpace(text) != "" {
				credentials["service_tier_override"] = text
			}
		case "reasoningEffortOverride":
			if value == nil {
				continue
			}
			text, ok := value.(string)
			if !ok {
				return nil, nil, fmt.Errorf("族 shared.reasoningEffortOverride 必须是字符串")
			}
			if strings.TrimSpace(text) != "" {
				credentials["reasoning_effort_override"] = text
			}
		case "errorPolicyRules":
			credentials["error_handling_rules"] = value
		case "errorHandlingRuleOverrides":
			if value != nil {
				credentials["error_handling_rule_overrides"] = value
			}
		case "responseInspectionRules":
			credentials["response_inspection_rules"] = value
		default:
			record[key] = value
		}
	}
	// shared 的协议字段与账户行字段同义：testProtocol 是账户测试协议，账户
	// 行 v4 用 protocolFace 承载。仅提交 protocols 时取首项作为测试协议。
	if _, exists := record["protocolFace"]; !exists {
		if test, ok := record["testProtocol"].(string); ok && strings.TrimSpace(test) != "" {
			record["protocolFace"] = test
		} else if protocols, ok := record["protocols"].([]any); ok && len(protocols) > 0 {
			if first, ok := protocols[0].(string); ok {
				record["protocolFace"] = first
			}
		}
	}
	return record, credentials, nil
}

// canonicalFamilyShared 从首个成员计划生成父表 canonical shared_config。
// 代理/池使用目标环境解析后的本地 ID；导入/导出 wire 的 ref 由导出侧再映射。
func canonicalFamilyShared(member *importAccountPlan) (string, error) {
	source := &member.source
	protocols := []string{}
	testProtocol := ""
	// v5 允许 shared 只写 protocolFace（testProtocol 的别名）。这种输入在
	// planImportAccount 中已归一化为 source.protocolFace，但 canonical 若不
	// 落测试协议，导出文件会缺少协议字段、无法再次导入（P2b 复审 M4）。
	// 仅 chat 域补齐：五域不接受 protocols/testProtocol，protocolFace 即域名。
	// 空能力域按 chat 理解（与 familySharedConfigFromCreateInput 一致）；
	// 非法/无法推导时成员计划已失败，这里不再追加误导性域错误。
	if source.capabilityDomain == "" || source.capabilityDomain == "chat" {
		protocols = append(protocols, source.protocols...)
		testProtocol = source.testProtocol
		if source.protocolFace != "" {
			if testProtocol == "" {
				testProtocol = source.protocolFace
			}
			if len(protocols) == 0 {
				protocols = []string{testProtocol}
			}
		}
	} else if len(source.protocols) > 0 || strings.TrimSpace(source.testProtocol) != "" {
		// 五域协议由父表能力域唯一决定，canonical 必须保持为空（设计 §7.1/§7.2）。
		return "", fmt.Errorf("非对话域族 shared 不支持 protocols/testProtocol")
	}
	config := accountscore.FamilySharedConfig{
		Protocols:            protocols,
		TestProtocol:         testProtocol,
		SupportedModels:      append([]accountscore.SupportedModelInput{}, source.supportedModelItems...),
		HealthCheckModel:     source.healthCheckModel,
		ProxyPoolID:          member.proxyPoolID,
		Tags:                 append([]string{}, source.tags...),
		AvailabilitySchedule: source.availabilityScheduleRaw,
		TemporaryUnavailableContinuousProbeEnabled: source.temporaryUnavailableContinuousProbeEnabled,
		BackgroundProbeEnabled:                     source.backgroundProbeEnabled,
		ModelMappings:                              append([]accountscore.ModelMapping{}, source.modelMappings...),
	}
	if value, ok := source.credentials["service_tier_override"].(string); ok {
		config.ServiceTierOverride = value
	}
	if value, ok := source.credentials["reasoning_effort_override"].(string); ok {
		config.ReasoningEffortOverride = value
	}
	config.ErrorPolicyRules = anySlice(source.credentials["error_handling_rules"])
	config.ErrorHandlingRuleOverrides = anySlice(source.credentials["error_handling_rule_overrides"])
	config.ResponseInspectionRules = anySlice(source.credentials["response_inspection_rules"])
	data, err := json.Marshal(config)
	if err != nil {
		return "", fmt.Errorf("族共享配置序列化失败：%w", err)
	}
	return string(data), nil
}

func anySlice(value any) []any {
	if values, ok := value.([]any); ok {
		return values
	}
	return nil
}

// renderImportFamilyItems 把族计划渲染为结果条目；成员条目在重复标记与
// 执行后由调用方重新渲染。
func renderImportFamilyItems(families []importFamilyPlan) []ImportFamilyItem {
	items := make([]ImportFamilyItem, 0, len(families))
	for index := range families {
		item := families[index].item
		item.Members = renderImportAccountItems(families[index].members)
		items = append(items, item)
	}
	return items
}

// executeImportFamilyPlan 逐族执行：父容器 + 全部成员同一事务；失败整族
// 标记 failed 并继续下一族。分组/代理资源已由既有执行段先行创建。
func (s *Service) executeImportFamilyPlan(ctx context.Context, plan *ImportPlan, access accountscore.AccessScope) {
	for familyIndex := range plan.families {
		family := &plan.families[familyIndex]
		if family.item.Action != ImportActionCreate {
			continue
		}
		memberInputs := make([]accountscore.CreateInput, 0, len(family.members))
		groupID := ""
		if len(family.members) > 0 {
			groupID = family.members[0].groupID
			if groupID == "" && family.members[0].source.groupName != "" {
				groupID = plan.groupIDsByKey[accountImportGroupKey(family.members[0].source.groupName)]
			}
		}
		for memberIndex := range family.members {
			member := &family.members[memberIndex]
			if member.item.Action != ImportActionCreate {
				family.item.Action = ImportActionFailed
				family.item.Messages = append(family.item.Messages, "子账户计划失败，整族未导入")
				break
			}
			memberGroupID := member.groupID
			if memberGroupID == "" && member.source.groupName != "" {
				memberGroupID = plan.groupIDsByKey[accountImportGroupKey(member.source.groupName)]
			}
			memberInputs = append(memberInputs, ImportCreateInput(&member.source, memberGroupID, member.proxyPoolID))
		}
		if family.item.Action == ImportActionFailed {
			s.failImportFamily(family, "子账户计划失败，整族未导入")
			continue
		}
		if len(family.members) == 0 {
			s.failImportFamily(family, "族没有可导入的子账户")
			continue
		}
		// canonical 必须在代理/分组执行段之后重建：池绑定的本地代理池 ID 在
		// 计划期已解析并落在 member.proxyPoolID（proxyPoolRef 由导出侧映射）。
		sharedConfig, err := canonicalFamilyShared(&family.members[0])
		if err != nil {
			s.failImportFamily(family, err.Error())
			continue
		}
		result, err := s.deps.Writer.CreateFamily(ctx, accountscore.FamilyCreateInput{
			Name:                 textValue(family.item.Name),
			BaseURL:              textValue(family.item.BaseURL),
			GroupID:              groupID,
			AccountExpiresAt:     family.accountExpiresAt,
			ProviderCode:         family.providerCode,
			ProtocolFamily:       family.protocolFamily,
			CapabilityDomain:     family.capabilityDomain,
			ConnectionPresetCode: family.connectionPresetCode,
			SharedConfig:         sharedConfig,
			FamilyTier:           family.familyTier,
			SuperPriorityEnabled: family.superPriorityEnabled,
			FallbackEnabled:      family.fallbackEnabled,
			LockEnabled:          family.lockEnabled,
			Members:              memberInputs,
		}, access)
		if err != nil {
			s.failImportFamily(family, err.Error())
			continue
		}
		family.item.Action = ImportActionCreate
		family.item.FamilyID = &result.FamilyID
		family.item.Messages = append(family.item.Messages, "已创建父子账户")
		for memberIndex := range family.members {
			member := &family.members[memberIndex]
			if memberIndex >= len(result.Members) {
				member.item.Action = ImportActionFailed
				member.item.Messages = append(member.item.Messages, "创建结果缺失子账户")
				continue
			}
			created := result.Members[memberIndex]
			member.item.AccountID = &created.ID
			member.item.FamilyID = &result.FamilyID
			member.item.Messages = append(member.item.Messages, "已创建子账户")
		}
	}
}

func (s *Service) failImportFamily(family *importFamilyPlan, message string) {
	family.item.Action = ImportActionFailed
	family.item.Messages = append(family.item.Messages, message)
	for memberIndex := range family.members {
		member := &family.members[memberIndex]
		if member.item.Action == ImportActionCreate {
			member.item.Action = ImportActionFailed
			member.item.Messages = append(member.item.Messages, message)
		}
	}
}

func textValue(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}

// recountImportPlanSummary 在执行后按最终动作重算账户/族计数；代理与分组
// 汇总是执行过程的增量结果，保持原值。
func recountImportPlanSummary(plan *ImportPlan) {
	allItems := append([]ImportItem{}, plan.result.Accounts...)
	for familyIndex := range plan.result.Families {
		allItems = append(allItems, plan.result.Families[familyIndex].Members...)
	}
	accounts := ImportAccountsSummary{Total: len(allItems)}
	for index := range allItems {
		switch allItems[index].Action {
		case ImportActionCreate:
			accounts.Create++
		case ImportActionSkip:
			accounts.Skip++
		default:
			accounts.Failed++
		}
	}
	families := &ImportFamiliesSummary{Total: len(plan.result.Families)}
	for index := range plan.result.Families {
		switch plan.result.Families[index].Action {
		case ImportActionCreate:
			families.Create++
		case ImportActionSkip:
			families.Skip++
		default:
			families.Failed++
		}
	}
	plan.result.Summary.Accounts = accounts
	if len(plan.result.Families) > 0 {
		plan.result.Summary.Families = families
	}
}
