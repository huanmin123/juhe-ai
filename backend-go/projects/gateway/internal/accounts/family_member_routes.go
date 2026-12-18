package accounts

// 父子账户成员端点路由（AI账户父子账户与多Key容器设计 §6.2/§10.1 的 P3
// 读面）：管理面 /account-families/{id}/members，用户面同构
// /my-account-families/{id}/members；父编辑/PATCH 属 P4。

import (
	"errors"
	"math"
	"net/http"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

func (d *Deps) mountFamilyMemberRoutes(k *kernel.Kernel, prefix string) {
	admin := d.Auth.RequireAdmin
	self := d.Auth.RequireSession(true)
	k.Register("GET "+prefix+"/account-families/{id}", admin(d.scoped(d.familyDetailHandler)))
	k.Register("PATCH "+prefix+"/account-families/{id}", admin(d.scoped(d.familyPatchHandler)))
	k.Register("DELETE "+prefix+"/account-families/{id}", admin(d.scoped(d.familyDeleteHandler)))
	k.Register("POST "+prefix+"/account-families/batch-update", admin(d.scoped(d.familyBatchUpdateHandler(false))))
	k.Register("POST "+prefix+"/my-account-families/batch-update", self(d.scoped(d.familyBatchUpdateHandler(true))))
	k.Register("POST "+prefix+"/account-families/{id}/lock", d.mountGuarded(d.familyLockHandler(true), "accounts.lock", false))
	k.Register("POST "+prefix+"/account-families/{id}/unlock", d.mountGuarded(d.familyLockHandler(false), "accounts.unlock", false))
	k.Register("POST "+prefix+"/account-families/{id}/status", d.mountGuarded(d.familyStatusHandler, "accounts.update", false))
	k.Register("POST "+prefix+"/account-families/{id}/traffic-migration", d.mountGuarded(d.familyTrafficHandler, "accounts.traffic-migration", false))
	k.Register("GET "+prefix+"/account-families/{id}/members", admin(d.scoped(d.familyMembersHandler(false))))
	k.Register("POST "+prefix+"/account-families/{id}/members", d.m11Guarded(d.familyMemberAddHandler(false), "accounts.family_member_create", familyMemberAddFingerprint, false))
	k.Register("GET "+prefix+"/my-account-families/{id}/members", self(d.familyMembersHandler(true)))
	k.Register("POST "+prefix+"/my-account-families/{id}/members", d.m11Guarded(d.familyMemberAddHandler(true), "accounts.family_member_create", familyMemberAddFingerprint, true))
}

// familyMemberAddFingerprint 是成员新增的防重指纹：默认 accounts.create
// 指纹只读单创建/批量创建的字段键，成员请求体不含这些键会把不同族、不同
// Key 的连续新增误判为重复（复审 B2）。指纹含族 ID、Key 稳定哈希与全部
// 可提交的成员调度字段；Key 原文不进入指纹。
func familyMemberAddFingerprint(r *http.Request, _ string) map[string]any {
	apiKey, _ := kernel.BodyField(r, "apiKey").(string)
	return map[string]any{
		"familyId":             strings.TrimSpace(r.PathValue("id")),
		"apiKeyHash":           kernel.HashStableValue(apiKey),
		"priority":             kernel.BodyField(r, "priority"),
		"concurrencyLimit":     kernel.BodyField(r, "concurrencyLimit"),
		"rpmLimit":             kernel.BodyField(r, "rpmLimit"),
		"superPriorityEnabled": kernel.BodyField(r, "superPriorityEnabled"),
		"fallbackEnabled":      kernel.BodyField(r, "fallbackEnabled"),
		"notes":                kernel.BodyField(r, "notes"),
	}
}

func (d *Deps) familyMembersHandler(selfOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		access := requestScope(r)
		if selfOnly {
			access = selfScope(r)
		}
		items, err := d.Store.ListFamilyMembers(r.Context(), access, r.PathValue("id"))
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
		kernel.WriteOK(w, map[string]any{"items": items, "total": len(items)}, "")
	}
}

func (d *Deps) familyMemberAddHandler(selfOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !scopeQueryOK(r) {
			kernel.WriteBadRequest(w, "系统账号 ID 不能为空")
			return
		}
		access := requestScope(r)
		if selfOnly {
			access = selfScope(r)
		}
		var body map[string]any
		if !kernel.DecodeJSON(w, r, &body) {
			return
		}
		input, message := parseFamilyMemberAddBody(body)
		if message != "" {
			kernel.WriteBadRequest(w, message)
			return
		}
		created, revision, err := d.Store.AddFamilyMember(r.Context(), access, r.PathValue("id"), input)
		if err != nil {
			var notFound *FamilyNotFoundError
			if errors.As(err, &notFound) {
				kernel.WriteError(w, http.StatusNotFound, notFound.Error())
				return
			}
			d.writeError(w, err)
			return
		}
		if d.Sink != nil {
			auth := authsys.AuthContextFrom(r)
			familyID := strings.TrimSpace(r.PathValue("id"))
			d.Sink.Record(authsys.OperationLogEntry{
				ActorSystemAccountID:          auth.SystemAccountID,
				ActorUsername:                 auth.Username,
				ActorDisplayName:              auth.DisplayName,
				ActorRole:                     auth.Role,
				OperationScopeSystemAccountID: created.OwnerSystemAccountID,
				Mode:                          operationMode(access),
				Module:                        "accounts",
				Action:                        "create",
				OperationKey:                  "accounts.create",
				ResourceType:                  "account_family",
				ResourceID:                    familyID,
				ResourceName:                  "父账户子账户新增",
				Summary:                       "新增子账户：" + created.Name,
				Changes: []authsys.OperationLogChange{
					{Field: "name", Label: "名称", After: created.Name},
					{Field: "status", Label: "状态", After: created.Status},
				},
				Targets: []authsys.OperationLogTarget{
					{
						TargetType:                 "account",
						TargetID:                   created.ID,
						TargetName:                 created.Name,
						TargetOwnerSystemAccountID: created.OwnerSystemAccountID,
						Relation:                   "created",
					},
					{
						TargetType:                 "account_family",
						TargetID:                   familyID,
						TargetOwnerSystemAccountID: created.OwnerSystemAccountID,
						Relation:                   "updated",
					},
				},
				Viewers: []authsys.OperationLogViewer{
					{SystemAccountID: created.OwnerSystemAccountID, Reason: "resource_owner"},
				},
			}, r)
		}
		setNoStoreHeaders(w)
		kernel.WriteJSON(w, http.StatusCreated, map[string]any{
			"data": map[string]any{
				"member": map[string]any{
					"id": created.ID, "name": created.Name, "status": created.Status,
					"configRevision": created.ConfigRevision,
				},
				"familyConfigRevision": revision,
			},
			"message": "",
		})
	}
}

func parseFamilyMemberAddBody(body map[string]any) (FamilyMemberAddInput, string) {
	input := FamilyMemberAddInput{}
	// 账户仅支持绑定代理池：已退役直接代理键显式定制拒绝。
	if _, exists := body["proxyProfileId"]; exists {
		return input, accountProxyProfileRetiredMessage
	}
	allowed := map[string]bool{
		"apiKey": true, "priority": true, "concurrencyLimit": true, "rpmLimit": true,
		"superPriorityEnabled": true, "fallbackEnabled": true, "notes": true,
	}
	for key := range body {
		if !allowed[key] {
			return input, "成员参数无效：不支持字段 " + key
		}
	}
	apiKey, ok := body["apiKey"].(string)
	if !ok || strings.TrimSpace(apiKey) == "" {
		return input, "API Key 不能为空"
	}
	input.APIKey = strings.TrimSpace(apiKey)
	if value, exists := body["priority"]; exists {
		parsed, valid := bodyInteger(value)
		if !valid {
			return input, "priority 必须是整数"
		}
		input.Priority = &parsed
	}
	if value, exists := body["concurrencyLimit"]; exists {
		parsed, valid := bodyInteger(value)
		if !valid || parsed <= 0 {
			return input, "concurrencyLimit 必须是正整数"
		}
		input.ConcurrencyLimit = &parsed
	}
	if value, exists := body["rpmLimit"]; exists {
		parsed, valid := bodyInteger(value)
		if !valid || parsed < 0 {
			return input, "rpmLimit 必须是非负整数"
		}
		input.RPMLimit = &parsed
	}
	if value, exists := body["superPriorityEnabled"]; exists {
		parsed, ok := value.(bool)
		if !ok {
			return input, "superPriorityEnabled 必须是布尔值"
		}
		input.SuperPriorityEnabled = &parsed
	}
	if value, exists := body["fallbackEnabled"]; exists {
		parsed, ok := value.(bool)
		if !ok {
			return input, "fallbackEnabled 必须是布尔值"
		}
		input.FallbackEnabled = &parsed
	}
	if value, exists := body["notes"]; exists {
		parsed, ok := value.(string)
		if !ok {
			return input, "notes 必须是字符串"
		}
		input.Notes = &parsed
	}
	return input, ""
}

func bodyInteger(value any) (int, bool) {
	number, ok := value.(float64)
	if !ok || math.Trunc(number) != number || number < math.MinInt32 || number > math.MaxInt32 {
		return 0, false
	}
	return int(number), true
}
