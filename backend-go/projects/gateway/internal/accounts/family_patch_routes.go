package accounts

// 父账户编辑端点（AI账户父子账户与多Key容器设计 §7）：GET 读取父编辑上下文，
// PATCH 父层字段 + canonical shared + 族级调度字段，CAS + fan-out 在 Store
// 单事务内完成；DELETE 与族级操作见 family_delete.go / family_ops.go。

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

func (d *Deps) familyDetailHandler(w http.ResponseWriter, r *http.Request) {
	detail, err := d.Store.GetFamilyDetail(r.Context(), requestScope(r), r.PathValue("id"))
	if err != nil {
		var notFound *FamilyNotFoundError
		if errors.As(err, &notFound) {
			kernel.WriteError(w, http.StatusNotFound, notFound.Error())
			return
		}
		d.writeError(w, err)
		return
	}
	setNoStoreHeaders(w)
	kernel.WriteOK(w, detail, "")
}

func (d *Deps) familyPatchHandler(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	input, message := parseFamilyPatchBody(body)
	if message != "" {
		kernel.WriteBadRequest(w, message)
		return
	}
	access := requestScope(r)
	familyID := r.PathValue("id")
	result, err := d.Store.PatchFamily(r.Context(), access, familyID, input)
	if err != nil {
		var notFound *FamilyNotFoundError
		if errors.As(err, &notFound) {
			kernel.WriteError(w, http.StatusNotFound, notFound.Error())
			return
		}
		d.writeError(w, err)
		return
	}
	changes := make([]authsys.OperationLogChange, 0, len(result.ChangedFields))
	for _, field := range result.ChangedFields {
		changes = append(changes, authsys.OperationLogChange{Field: field, Label: field})
	}
	targets := []authsys.OperationLogTarget{{TargetType: "account_family", TargetID: familyID,
		TargetName: result.Detail.Name, TargetOwnerSystemAccountID: result.Detail.OwnerSystemAccountID, Relation: "updated"}}
	for _, memberID := range result.ChangedMemberIDs {
		targets = append(targets, authsys.OperationLogTarget{TargetType: "account", TargetID: memberID,
			TargetOwnerSystemAccountID: result.Detail.OwnerSystemAccountID, Relation: "updated"})
	}
	d.recordFamilyOperation(r, access, "update", "accounts.update", familyID, result.Detail.Name,
		result.Detail.OwnerSystemAccountID, "编辑父账户："+result.Detail.Name, changes, targets)
	setNoStoreHeaders(w)
	kernel.WriteOK(w, result.Detail, "")
}

func (d *Deps) familyDeleteHandler(w http.ResponseWriter, r *http.Request) {
	access := requestScope(r)
	familyID := r.PathValue("id")
	result, err := d.Store.DeleteFamily(r.Context(), access, familyID)
	if err != nil {
		var notFound *FamilyNotFoundError
		if errors.As(err, &notFound) {
			kernel.WriteError(w, http.StatusNotFound, notFound.Error())
			return
		}
		d.writeError(w, err)
		return
	}
	targets := []authsys.OperationLogTarget{{TargetType: "account_family", TargetID: familyID,
		TargetName: result.familyName, TargetOwnerSystemAccountID: result.ownerSystemAccountID, Relation: "deleted"}}
	for _, accountID := range result.DeletedAccountIDs {
		targets = append(targets, authsys.OperationLogTarget{TargetType: "account", TargetID: accountID,
			TargetOwnerSystemAccountID: result.ownerSystemAccountID, Relation: "deleted"})
	}
	d.recordFamilyOperation(r, access, "delete", "accounts.delete", familyID, result.familyName,
		result.ownerSystemAccountID, "删除父账户及全部子账户："+result.familyName,
		[]authsys.OperationLogChange{{Field: "status", Label: "状态", After: "disabled"}}, targets)
	setNoStoreHeaders(w)
	kernel.WriteOK(w, result, "")
}

func parseFamilyPatchBody(body map[string]any) (FamilyPatchInput, string) {
	input := FamilyPatchInput{}
	// 账户仅支持绑定代理池：已退役的直接代理字段 proxyProfileId（含 null/
	// 任意值）优先于通用未知字段报错命中定制 400 文案。
	if _, exists := body["proxyProfileId"]; exists {
		return input, accountProxyProfileRetiredMessage
	}
	if shared, ok := body["shared"].(map[string]any); ok {
		if _, exists := shared["proxyProfileId"]; exists {
			return input, accountProxyProfileRetiredMessage
		}
	}
	allowed := map[string]bool{
		"expectedConfigRevision": true, "name": true, "baseUrl": true, "groupId": true,
		"accountExpiresAt": true, "familyTier": true, "superPriorityEnabled": true,
		"fallbackEnabled": true, "lockEnabled": true, "shared": true,
	}
	for key := range body {
		if !allowed[key] {
			if key == "members" || key == "apiKey" || key == "credentials" || key == "priority" ||
				key == "concurrencyLimit" || key == "rpmLimit" || key == "status" ||
				key == "apiKeys" || key == "providerCode" || key == "protocolFamily" {
				return input, "子账户专属字段或连接身份请走对应入口：" + key
			}
			return input, "父账户更新参数无效：不支持字段 " + key
		}
	}
	revision, ok := bodyInteger(body["expectedConfigRevision"])
	if !ok || revision < 1 {
		return input, "expectedConfigRevision 必须是大于等于 1 的整数"
	}
	input.ExpectedConfigRevision = int64(revision)
	if value, exists := body["name"]; exists {
		text, ok := value.(string)
		if !ok {
			return input, "name 必须是字符串"
		}
		input.Name = &text
	}
	if value, exists := body["baseUrl"]; exists {
		text, ok := value.(string)
		if !ok {
			return input, "baseUrl 必须是字符串"
		}
		input.BaseURL = &text
	}
	if value, exists := body["groupId"]; exists {
		text, ok := value.(string)
		if !ok {
			return input, "groupId 必须是字符串"
		}
		input.GroupID = &text
	}
	if value, exists := body["accountExpiresAt"]; exists {
		input.AccountExpiresAtPresent = true
		if value != nil {
			text, ok := value.(string)
			if !ok {
				return input, "accountExpiresAt 必须是字符串或 null"
			}
			input.AccountExpiresAt = &text
		}
	}
	if value, exists := body["familyTier"]; exists {
		tier, ok := bodyInteger(value)
		if !ok || tier < 0 {
			return input, "familyTier 必须是大于等于 0 的整数"
		}
		input.FamilyTier = &tier
	}
	for key, target := range map[string]**bool{
		"superPriorityEnabled": &input.SuperPriorityEnabled,
		"fallbackEnabled":      &input.FallbackEnabled,
		"lockEnabled":          &input.LockEnabled,
	} {
		if value, exists := body[key]; exists {
			parsed, ok := value.(bool)
			if !ok {
				return input, key + " 必须是布尔值"
			}
			*target = &parsed
		}
	}
	if value, exists := body["shared"]; exists {
		record, ok := value.(map[string]any)
		if !ok {
			return input, "shared 必须是对象"
		}
		if _, exists := record["proxyProfileId"]; exists {
			return input, accountProxyProfileRetiredMessage
		}
		raw, err := json.Marshal(record)
		if err != nil {
			return input, "shared 序列化失败"
		}
		text := string(raw)
		input.SharedRaw = &text
	}
	return input, ""
}
