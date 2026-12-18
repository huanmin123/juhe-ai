package accounts

// 父行批量编辑（AI账户父子账户与多Key容器设计 §10.4/§13.5）：与
// accounts/batch-update 分离，只接受父层共享配置与族级调度字段；父 ID 不得
// 当账户 ID 写入。逐父行独立事务，失败/冲突按 skipped 汇总，不影响其他父行。

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

// FamilyBatchUpdateLimit 是单次父行批量编辑的目标数上限。
const FamilyBatchUpdateLimit = 100

// FamilyBatchUpdateTarget 是一个父行目标；ConfigRevision <= 0 表示由后端读取
// 当前修订号后执行 CAS（批量表单未带版本时）。
type FamilyBatchUpdateTarget struct {
	FamilyID       string
	ConfigRevision int64
}

// FamilyBatchUpdateInput 是已解析的父行批量编辑入参；SharedPresent 区分
// “未提交 shared”和“整包覆盖为空对象”。
type FamilyBatchUpdateInput struct {
	Targets              []FamilyBatchUpdateTarget
	Shared               any
	SharedPresent        bool
	FamilyTier           *int
	SuperPriorityEnabled *bool
	FallbackEnabled      *bool
	LockEnabled          *bool
}

type FamilyBatchUpdateItem struct {
	FamilyID       string   `json:"familyId"`
	ConfigRevision int64    `json:"configRevision"`
	ChangedFields  []string `json:"changedFields"`
}

type FamilyBatchUpdateSkipped struct {
	FamilyID string `json:"familyId"`
	Reason   string `json:"reason"`
}

type FamilyBatchUpdateResult struct {
	Items   []FamilyBatchUpdateItem    `json:"items"`
	Skipped []FamilyBatchUpdateSkipped `json:"skipped"`
}

// BatchUpdateFamilies 逐个父行调用 PatchFamily（各自事务与 CAS）；任一失败
// 只进入 skipped，不影响其他父行。
func (s *Store) BatchUpdateFamilies(ctx context.Context, access AccessScope, input FamilyBatchUpdateInput) (*FamilyBatchUpdateResult, error) {
	ctx = ensureCtx(ctx)
	result := &FamilyBatchUpdateResult{
		Items:   []FamilyBatchUpdateItem{},
		Skipped: []FamilyBatchUpdateSkipped{},
	}
	for _, target := range input.Targets {
		familyID := strings.TrimSpace(target.FamilyID)
		if familyID == "" {
			continue
		}
		// shared 在批量编辑里按字段覆盖（merge），与父单行 PATCH 的整包覆盖
		// 区分：批量表单只提交勾选的共享字段，未提交字段保留父行现值，避免
		// 一次只改标签就把协议/模型整包清空。
		var detail *FamilyDetail
		if input.SharedPresent || target.ConfigRevision <= 0 {
			loaded, err := s.GetFamilyDetail(ctx, access, familyID)
			if err != nil {
				result.Skipped = append(result.Skipped, FamilyBatchUpdateSkipped{
					FamilyID: familyID, Reason: pipelineErrorMessage(err, "父账户不存在或无权访问"),
				})
				continue
			}
			detail = loaded
		}
		revision := target.ConfigRevision
		if revision <= 0 {
			revision = detail.ConfigRevision
		}
		patch := FamilyPatchInput{
			ExpectedConfigRevision: revision,
			FamilyTier:             input.FamilyTier,
			SuperPriorityEnabled:   input.SuperPriorityEnabled,
			FallbackEnabled:        input.FallbackEnabled,
			LockEnabled:            input.LockEnabled,
		}
		if input.SharedPresent {
			merged, err := mergeFamilyBatchShared(detail.Shared.FamilySharedConfig, input.Shared)
			if err != nil {
				result.Skipped = append(result.Skipped, FamilyBatchUpdateSkipped{
					FamilyID: familyID, Reason: "共享配置无效",
				})
				continue
			}
			patch.SharedRaw = &merged
		}
		patched, err := s.PatchFamily(ctx, access, familyID, patch)
		if err != nil {
			result.Skipped = append(result.Skipped, FamilyBatchUpdateSkipped{
				FamilyID: familyID, Reason: pipelineErrorMessage(err, "父账户编辑失败"),
			})
			continue
		}
		result.Items = append(result.Items, FamilyBatchUpdateItem{
			FamilyID: familyID, ConfigRevision: patched.Detail.ConfigRevision,
			ChangedFields: append([]string{}, patched.ChangedFields...),
		})
	}
	return result, nil
}

// mergeFamilyBatchShared 把批量编辑提交的共享字段合并到父行 canonical
// shared_config 上（顶层键覆盖，嵌套数组/对象整键替换）。
func mergeFamilyBatchShared(current accountscore.FamilySharedConfig, updates any) (string, error) {
	base := map[string]any{}
	encoded, err := json.Marshal(current)
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(encoded, &base); err != nil {
		return "", err
	}
	patch, ok := updates.(map[string]any)
	if !ok {
		return "", &ValidationError{Message: "shared 必须是对象"}
	}
	for key, value := range patch {
		base[key] = value
	}
	merged, err := json.Marshal(base)
	if err != nil {
		return "", err
	}
	return string(merged), nil
}

func (d *Deps) familyBatchUpdateHandler(selfOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !scopeQueryOK(r) {
			kernel.WriteBadRequest(w, "系统账号 ID 不能为空")
			return
		}
		access := requestScopeFor(r, selfOnly)
		var body map[string]any
		if !kernel.DecodeJSON(w, r, &body) {
			return
		}
		input, message := parseFamilyBatchUpdateBody(body)
		if message != "" {
			kernel.WriteBadRequest(w, message)
			return
		}
		result, err := d.Store.BatchUpdateFamilies(r.Context(), access, input)
		if err != nil {
			d.writeError(w, err)
			return
		}
		if d.Sink != nil && len(result.Items) > 0 {
			auth := authsys.AuthContextFrom(r)
			targets := make([]authsys.OperationLogTarget, 0, len(result.Items)+len(result.Skipped))
			names := make([]string, 0, len(result.Items))
			for _, item := range result.Items {
				names = append(names, item.FamilyID)
				targets = append(targets, authsys.OperationLogTarget{
					TargetType: "account_family",
					TargetID:   item.FamilyID,
					Relation:   "updated",
				})
			}
			d.Sink.Record(authsys.OperationLogEntry{
				ActorSystemAccountID: auth.SystemAccountID,
				ActorUsername:        auth.Username,
				ActorDisplayName:     auth.DisplayName,
				ActorRole:            auth.Role,
				Mode:                 operationMode(access),
				Module:               "accounts",
				Action:               "update",
				OperationKey:         "accounts.family_batch_update",
				ResourceType:         "account_family",
				ResourceName:         "AI 父账户批量编辑",
				Summary:              "批量编辑父账户：" + strings.Join(names, "、"),
				Targets:              targets,
			}, r)
		}
		setNoStoreHeaders(w)
		kernel.WriteOK(w, result, "")
	}
}

// parseFamilyBatchUpdateBody 严格解析父行批量编辑请求：
// {targets:[{familyId,configRevision?}], updates:{shared?,familyTier?,
// superPriorityEnabled?,fallbackEnabled?,lockEnabled?}}。父不支持的字段一律 400。
func parseFamilyBatchUpdateBody(body map[string]any) (FamilyBatchUpdateInput, string) {
	input := FamilyBatchUpdateInput{}
	// 账户仅支持绑定代理池：已退役直接代理键在顶层或 updates/shared 任意
	// 位置出现都优先返回定制文案。
	if _, exists := body["proxyProfileId"]; exists {
		return input, accountProxyProfileRetiredMessage
	}
	if rawUpdates, ok := body["updates"].(map[string]any); ok {
		if _, exists := rawUpdates["proxyProfileId"]; exists {
			return input, accountProxyProfileRetiredMessage
		}
		if rawShared, ok := rawUpdates["shared"].(map[string]any); ok {
			if _, exists := rawShared["proxyProfileId"]; exists {
				return input, accountProxyProfileRetiredMessage
			}
		}
	}
	for key := range body {
		if key != "targets" && key != "updates" {
			return input, "父账户批量编辑参数无效：不支持字段 " + key
		}
	}
	rawTargets, ok := body["targets"].([]any)
	if !ok || len(rawTargets) == 0 {
		return input, "请选择要编辑的父账户"
	}
	if len(rawTargets) > FamilyBatchUpdateLimit {
		return input, "单次最多编辑 100 个父账户"
	}
	seen := map[string]bool{}
	for _, rawTarget := range rawTargets {
		target, ok := rawTarget.(map[string]any)
		if !ok {
			return input, "父账户目标格式无效"
		}
		for key := range target {
			if key != "familyId" && key != "configRevision" {
				return input, "父账户目标不支持字段 " + key
			}
		}
		familyID, _ := target["familyId"].(string)
		familyID = strings.TrimSpace(familyID)
		if familyID == "" {
			return input, "父账户 ID 不能为空"
		}
		if seen[familyID] {
			continue
		}
		seen[familyID] = true
		item := FamilyBatchUpdateTarget{FamilyID: familyID}
		if value, exists := target["configRevision"]; exists {
			number, valid := value.(float64)
			if !valid || math.Trunc(number) != number || number < 1 {
				return input, "configRevision 必须是正整数"
			}
			item.ConfigRevision = int64(number)
		}
		input.Targets = append(input.Targets, item)
	}

	updates, ok := body["updates"].(map[string]any)
	if !ok {
		return input, "updates 必须是对象"
	}
	for key := range updates {
		if key == "proxyProfileId" {
			return input, accountProxyProfileRetiredMessage
		}
		switch key {
		case "shared", "familyTier", "superPriorityEnabled", "fallbackEnabled", "lockEnabled":
		default:
			return input, "父账户批量编辑不支持字段 " + key
		}
	}
	if len(updates) == 0 {
		return input, "请选择要修改的字段"
	}
	if value, exists := updates["shared"]; exists {
		record, ok := value.(map[string]any)
		if !ok {
			return input, "shared 必须是对象"
		}
		if _, exists := record["proxyProfileId"]; exists {
			return input, accountProxyProfileRetiredMessage
		}
		input.Shared = value
		input.SharedPresent = true
	}
	if value, exists := updates["familyTier"]; exists {
		number, valid := value.(float64)
		if !valid || math.Trunc(number) != number || number < 0 || number > math.MaxInt32 {
			return input, "familyTier 必须是非负整数"
		}
		parsed := int(number)
		input.FamilyTier = &parsed
	}
	parseBool := func(key string) (*bool, string) {
		value, exists := updates[key]
		if !exists {
			return nil, ""
		}
		parsed, ok := value.(bool)
		if !ok {
			return nil, key + " 必须是布尔值"
		}
		return &parsed, ""
	}
	var message string
	if input.SuperPriorityEnabled, message = parseBool("superPriorityEnabled"); message != "" {
		return input, message
	}
	if input.FallbackEnabled, message = parseBool("fallbackEnabled"); message != "" {
		return input, message
	}
	if input.LockEnabled, message = parseBool("lockEnabled"); message != "" {
		return input, message
	}
	if input.SuperPriorityEnabled != nil && input.FallbackEnabled != nil &&
		*input.SuperPriorityEnabled && *input.FallbackEnabled {
		return input, "整族超级优先与整族降级备用不能同时开启"
	}
	return input, ""
}
