package authz

// T360③：授权面操作日志的 ResourceName 投影。写入点在写日志前按 grant 的
// 资源引用解析展示名（与治理读面同款 account/group COALESCE 解析）；资源行
// 缺失时名称为空串（前端显示中文占位，不硬造）。走 pgtestkit 真实 PG
// （JUHE_AI_TEST_EXTERNAL 授权门，默认跳过）。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
)

func TestAuthzRouteResourceName(t *testing.T) {
	f, deps, sink := wdNewRouteFixture(t)
	f.seedProvisionSource(t, "acc_prod", "owner", "生产账户-01", "gpt")
	adminCtx := wdAuthCtx("admin", "admin")

	// create_offer：grant 指向分组资源 → ResourceName = 分组名（seedGroup 以
	// "Group " + id 命名）。
	recorder := httptest.NewRecorder()
	deps.create(recorder, wdJSONRequest(t, http.MethodPost, "/__aisys__/api/authorizations?systemAccountId=owner",
		wdCreateBody("group", "grp_r", "system_account", "grantee", ""), adminCtx))
	if recorder.Code != http.StatusCreated {
		t.Fatalf("group create 应 201: %d %s", recorder.Code, recorder.Body.String())
	}
	if len(sink.entries) != 1 || sink.entries[0].Action != "create_offer" {
		t.Fatalf("create_offer 日志缺失: %#v", sink.entries)
	}
	if sink.entries[0].ResourceName != "Group grp_r" {
		t.Fatalf("create_offer 应携带分组名: %q", sink.entries[0].ResourceName)
	}

	// 账户资源 grant → ResourceName = 账户名。
	recorder = httptest.NewRecorder()
	deps.create(recorder, wdJSONRequest(t, http.MethodPost, "/__aisys__/api/authorizations?systemAccountId=owner",
		wdCreateBody("account", "acc_prod", "system_account", "grantee", ""), adminCtx))
	if recorder.Code != http.StatusCreated {
		t.Fatalf("account create 应 201: %d %s", recorder.Code, recorder.Body.String())
	}
	if len(sink.entries) != 2 || sink.entries[1].ResourceName != "生产账户-01" {
		t.Fatalf("create_offer 应携带账户名: %#v", sink.entries)
	}

	// revoke：按 grant 的资源引用回显名称（owner 自回收，self 面）。
	grantID, _ := f.createAcceptedDirectOffer(t, "group", "grp_r", "grantee")
	revokeReq := httptest.NewRequest(http.MethodDelete, "/my-authorizations/"+grantID, strings.NewReader(`{}`))
	revokeReq.Header.Set("Content-Length", strconv.Itoa(len(`{}`)))
	revokeReq.Header.Set("Content-Type", "application/json")
	revokeReq.SetPathValue("id", grantID)
	revokeReq = revokeReq.WithContext(authsys.WithAuthContext(revokeReq.Context(),
		&authsys.AuthContext{SystemAccountID: "owner", Role: "user"}))
	revokeRec := httptest.NewRecorder()
	deps.revokeSelf(revokeRec, revokeReq)
	if revokeRec.Code != http.StatusOK {
		t.Fatalf("revoke 应 200: %d %s", revokeRec.Code, revokeRec.Body.String())
	}
	var revokeEntry *authsys.OperationLogEntry
	for index := range sink.entries {
		if sink.entries[index].Action == "revoke" {
			revokeEntry = &sink.entries[index]
		}
	}
	if revokeEntry == nil {
		t.Fatalf("revoke 日志缺失: %#v", sink.entries)
	}
	if revokeEntry.ResourceName != "Group grp_r" {
		t.Fatalf("revoke 应携带分组名: %q", revokeEntry.ResourceName)
	}

	// update：active grant 的备注修改同样回显名称。
	updateGrant, _ := f.createAcceptedDirectOffer(t, "group", "grp_self", "grantee")
	patchReq := httptest.NewRequest(http.MethodPatch, "/authorizations/"+updateGrant, strings.NewReader(`{"remark":"新备注"}`))
	patchReq.Header.Set("Content-Length", strconv.Itoa(len(`{"remark":"新备注"}`)))
	patchReq.Header.Set("Content-Type", "application/json")
	patchReq.SetPathValue("id", updateGrant)
	patchReq = patchReq.WithContext(context.Background())
	patchReq = patchReq.WithContext(authsys.WithAuthContext(patchReq.Context(),
		&authsys.AuthContext{SystemAccountID: "owner", Role: "user"}))
	patchRec := httptest.NewRecorder()
	deps.patchSelf(patchRec, patchReq, false)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("update 应 200: %d %s", patchRec.Code, patchRec.Body.String())
	}
	var updateEntry *authsys.OperationLogEntry
	for index := range sink.entries {
		if sink.entries[index].Action == "update" {
			updateEntry = &sink.entries[index]
		}
	}
	if updateEntry == nil {
		t.Fatalf("update 日志缺失: %#v", sink.entries)
	}
	if updateEntry.ResourceName != "Group grp_self" {
		t.Fatalf("update 应携带分组名: %q", updateEntry.ResourceName)
	}
}

func TestAuthzRouteResourceNameMissingResource(t *testing.T) {
	f := newFixture(t)
	f.seedAccount(t, "owner", "active")
	f.seedAccount(t, "grantee", "active")
	// 先让分组真实存在并走完创建 + 领取，再物理删除分组行，模拟「授权后资源
	// 被删除」；CreateOffer 会校验资源存在，不能用不存在的 ID 直接造 grant。
	f.seedGroup(t, "grp-gone", "owner")
	grantID, _ := f.createAcceptedDirectOffer(t, "group", "grp-gone", "grantee")
	f.exec(t, `DELETE FROM groups WHERE id = 'grp-gone'`)
	// 资源行不存在：名称解析落空 → ResourceName 空串（前端中文占位），不硬造。
	if name := f.store.grantResourceName(context.Background(), grantID); name != "" {
		t.Fatalf("资源缺失时应返回空名: %q", name)
	}
	// grant 不存在同样空串，不崩溃。
	if name := f.store.grantResourceName(context.Background(), "rauthgrant_missing"); name != "" {
		t.Fatalf("grant 缺失时应返回空名: %q", name)
	}
}
