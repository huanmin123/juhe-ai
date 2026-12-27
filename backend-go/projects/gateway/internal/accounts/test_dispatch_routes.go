package accounts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountstest"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
	capabilitydomain "github.com/huanminabc/juhe-ai/backend-go-platform/capabilitydomain"
)

// Manual account test diagnostic routes: the port of
// account-test-dispatch.routes.ts (test-options pair + POST /{id}/test),
// account-test-session.routes.ts (session lifecycle + cancel pair) and
// account-test-status.routes.ts (task/session status reads). Node registers
// every router on the shared accounts router, so both the admin surface and
// the my-* self surface expose the family.

// accountTestEndpointModeValues mirrors accountTestEndpointModeSchema.
var accountTestEndpointModeValues = []string{
	"images_json",
	"chat_json", "chat_sse",
	"responses_json", "responses_sse",
	"messages_json", "messages_sse",
	"generate_content_json", "generate_content_sse",
	"interactions_json", "interactions_sse",
	// M1 同步音频探针形态。
	"audio_speech", "audio_transcription_json",
	// 媒体域连通性探测（2026-11-01 用户裁决）：视频域 video_create 进入人工
	// 测试词表，探针按密钥连通性语义执行（不真实生成视频任务）。
	"video_create",
}

// unsupportedGatewayProtocolTestMessage mirrors the route copy.
const unsupportedGatewayProtocolTestMessage = "当前仅支持测试 OpenAI、Anthropic 或 Gemini 协议账户"

// testWorkerUnavailableMessage mirrors the dispatch-failure copy.
const testWorkerUnavailableMessage = "后台 worker 暂不可用，账号测试任务未能投递"

// mountTestRoutes wires the diagnostic family on both surfaces. The status
// and cancel namespaces use literal-first multi-segment paths
// (/accounts/test-tasks/{taskId}, /accounts/test-sessions/{sessionId}/...),
// which http.ServeMux cannot register alongside the /accounts/{id}/... family
// (neither pattern is more specific than the other). They therefore ride the
// least-specific /accounts/ and /my-accounts/ subtree handlers, which dispatch
// on the exact Node path shapes and fall through to the 404 JSON contract;
// the /{id}/test-options and /{id}/test routes carry no ambiguity and
// register directly.
func (d *Deps) mountTestRoutes(k *kernel.Kernel) {
	prefix := "/__aisys__/api"
	admin := d.Auth.RequireAdmin
	self := d.Auth.RequireSession(true)

	// Dispatch family (account-test-dispatch.routes.ts).
	k.Register("GET "+prefix+"/accounts/{id}/test-options", admin(d.scoped(d.testOptions)))
	k.Register("GET "+prefix+"/accounts/{id}/test-options/models/{modelId}", admin(d.scoped(d.testOptionsModel)))
	k.Register("POST "+prefix+"/accounts/{id}/test", admin(d.scoped(d.testAccount)))
	k.Register("POST "+prefix+"/accounts/{id}/model-health/verify", admin(d.scoped(func(w http.ResponseWriter, r *http.Request) {
		d.verifyModelHealth(w, r, false)
	})))
	k.Register("POST "+prefix+"/accounts/test-draft", admin(d.scoped(func(w http.ResponseWriter, r *http.Request) {
		d.testDraft(w, r, requestScope(r))
	})))
	k.Register("POST "+prefix+"/accounts/test-draft-options", admin(d.scoped(func(w http.ResponseWriter, r *http.Request) {
		d.testDraftOptions(w, r, requestScope(r))
	})))
	k.Register("GET "+prefix+"/my-accounts/{id}/test-options", self(d.scoped(d.testOptions)))
	k.Register("GET "+prefix+"/my-accounts/{id}/test-options/models/{modelId}", self(d.scoped(d.testOptionsModel)))
	k.Register("POST "+prefix+"/my-accounts/{id}/test", self(d.scoped(d.testAccount)))
	k.Register("POST "+prefix+"/my-accounts/{id}/model-health/verify", self(d.scoped(func(w http.ResponseWriter, r *http.Request) {
		d.verifyModelHealth(w, r, true)
	})))
	k.Register("POST "+prefix+"/my-accounts/test-draft", self(d.scoped(func(w http.ResponseWriter, r *http.Request) {
		d.testDraft(w, r, selfScope(r))
	})))
	k.Register("POST "+prefix+"/my-accounts/test-draft-options", self(d.scoped(func(w http.ResponseWriter, r *http.Request) {
		d.testDraftOptions(w, r, selfScope(r))
	})))

	// Session/task namespaces (account-test-session.routes.ts +
	// account-test-status.routes.ts). Single-segment literals register
	// directly (more specific than /accounts/{id}); the multi-segment shapes
	// ride the least-specific /accounts/ and /my-accounts/ subtree handlers,
	// which dispatch on the exact Node path shapes and fall through to the
	// 404 JSON contract.
	k.Register("POST "+prefix+"/accounts/test-sessions", admin(d.scoped(func(w http.ResponseWriter, r *http.Request) {
		d.createTestSession(w, r, requestScope(r))
	})))
	k.Register("POST "+prefix+"/my-accounts/test-sessions", self(d.scoped(func(w http.ResponseWriter, r *http.Request) {
		d.createTestSession(w, r, selfScope(r))
	})))
	k.Register("GET "+prefix+"/accounts/test-tasks", admin(d.scoped(func(w http.ResponseWriter, r *http.Request) {
		d.listTestTasks(w, r, requestScope(r))
	})))
	k.Register("GET "+prefix+"/my-accounts/test-tasks", self(d.scoped(func(w http.ResponseWriter, r *http.Request) {
		d.listTestTasks(w, r, selfScope(r))
	})))
	k.Register("GET "+prefix+"/accounts/", admin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.testTreeGET(w, r, false)
	})))
	k.Register("POST "+prefix+"/accounts/", admin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.testTreePOST(w, r, false)
	})))
	k.Register("GET "+prefix+"/my-accounts/", self(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.testTreeGET(w, r, true)
	})))
	k.Register("POST "+prefix+"/my-accounts/", self(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.testTreePOST(w, r, true)
	})))
}

// testTreeSegments splits the request path below the surface prefix
// ("/accounts" or "/my-accounts"); ok is false for paths outside it.
func testTreeSegments(r *http.Request, surface string) ([]string, bool) {
	prefix := "/__aisys__/api" + surface
	if r.URL.Path == prefix {
		return nil, true
	}
	rest, ok := strings.CutPrefix(r.URL.Path, prefix+"/")
	if !ok {
		return nil, false
	}
	return strings.Split(strings.Trim(rest, "/"), "/"), true
}

func (d *Deps) testTreeGET(w http.ResponseWriter, r *http.Request, selfOnly bool) {
	surface := "/accounts"
	if selfOnly {
		surface = "/my-accounts"
	}
	segs, ok := testTreeSegments(r, surface)
	if !ok {
		kernel.WriteAPINotFound(w)
		return
	}
	if !scopeQueryOK(r) {
		kernel.WriteBadRequest(w, "系统账号 ID 不能为空")
		return
	}
	access := requestScope(r)
	if selfOnly {
		access = selfScope(r)
	}
	switch {
	case len(segs) == 2 && segs[0] == "test-tasks":
		d.getTestTask(w, r, access, segs[1])
	case len(segs) == 2 && segs[0] == "test-sessions":
		d.getTestSession(w, r, access, segs[1])
	case len(segs) == 3 && segs[0] == "test-sessions" && segs[2] == "tasks":
		d.getTestSessionTasks(w, r, access, segs[1])
	default:
		kernel.WriteAPINotFound(w)
	}
}

func (d *Deps) testTreePOST(w http.ResponseWriter, r *http.Request, selfOnly bool) {
	surface := "/accounts"
	if selfOnly {
		surface = "/my-accounts"
	}
	segs, ok := testTreeSegments(r, surface)
	if !ok {
		kernel.WriteAPINotFound(w)
		return
	}
	if !scopeQueryOK(r) {
		kernel.WriteBadRequest(w, "系统账号 ID 不能为空")
		return
	}
	access := requestScope(r)
	if selfOnly {
		access = selfScope(r)
	}
	switch {
	case len(segs) == 3 && segs[0] == "test-sessions" && segs[2] == "heartbeat":
		d.heartbeatTestSession(w, r, access, segs[1])
	case len(segs) == 3 && segs[0] == "test-sessions" && segs[2] == "complete":
		d.completeTestSession(w, r, access, segs[1])
	case len(segs) == 3 && segs[0] == "test-sessions" && segs[2] == "cancel":
		d.cancelTestSession(w, r, access, segs[1])
	case len(segs) == 3 && segs[0] == "test-tasks" && segs[2] == "cancel":
		d.cancelTestTask(w, r, access, segs[1])
	default:
		kernel.WriteAPINotFound(w)
	}
}

// testAccess resolves the AccessScope for the surface (requestScope mirrors
// getRequestAccessScope: admins carry the query filter, the self surface pins
// the caller).
func (d *Deps) testAccess(r *http.Request) AccessScope {
	return requestScope(r)
}

// ---- dispatch routes ----

func (d *Deps) testOptions(w http.ResponseWriter, r *http.Request) {
	access := d.testAccess(r)
	ctx := ensureCtx(r.Context())
	context, err := d.Store.FindManualTestOptionsContext(ctx, r.PathValue("id"), &access)
	if err != nil {
		d.writeTestError(w, err)
		return
	}
	if context == nil {
		kernel.WriteError(w, http.StatusNotFound, "账户不存在")
		return
	}
	testKind := accountstest.ManualTestKind(context)
	if testKind == capabilitydomain.TestKindConnection {
		setNoStoreHeaders(w)
		kernel.WriteJSON(w, http.StatusOK, map[string]any{
			"data":     []any{},
			"total":    0,
			"hasMore":  false,
			"testKind": testKind,
		})
		return
	}
	query, message := NormalizeManualTestOptionsQuery(r.URL.Query())
	if message != "" {
		kernel.WriteBadRequest(w, message)
		return
	}
	options, total, err := d.Store.AccountManualTestOptionsWithTotal(ctx, context, query)
	if err != nil {
		d.writeTestError(w, err)
		return
	}
	setNoStoreHeaders(w)
	// T23：data 保持数组，顶层附加 total（limit 截断前候选总数）与
	// hasMore（total > 返回条数），前端以元数据替代条数推断。
	// 2026-11-21：顶层 testKind 区分模型测试与连接测试；连接测试不返回模型
	// 候选，前端只渲染连接测试入口。
	kernel.WriteJSON(w, http.StatusOK, map[string]any{
		"data":     options,
		"total":    total,
		"hasMore":  total > len(options),
		"testKind": testKind,
	})
}

func (d *Deps) testOptionsModel(w http.ResponseWriter, r *http.Request) {
	access := d.testAccess(r)
	ctx := ensureCtx(r.Context())
	context, err := d.Store.FindManualTestCapabilitiesContext(ctx, r.PathValue("id"), r.PathValue("modelId"), &access)
	if err != nil {
		d.writeTestError(w, err)
		return
	}
	if context == nil {
		kernel.WriteError(w, http.StatusNotFound, "账户不存在")
		return
	}
	if accountstest.ManualTestKind(context) == capabilitydomain.TestKindConnection {
		setNoStoreHeaders(w)
		kernel.WriteJSON(w, http.StatusOK, accountstest.ManualTestModelCapabilities{
			ID: r.PathValue("modelId"), TestEndpointModes: []string{},
		})
		return
	}
	capabilities, err := d.Store.AccountManualTestModelCapabilities(ctx, context, r.PathValue("modelId"))
	if err != nil {
		d.writeTestError(w, err)
		return
	}
	setNoStoreHeaders(w)
	kernel.WriteOK(w, capabilities, "")
}

// testAccount mirrors POST /:id/test: visibility + protocol + availability
// gates, optional draft snapshot, model/endpoint-mode selection, task row and
// the worker dispatch.
func (d *Deps) testAccount(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	access := d.testAccess(r)
	var body map[string]any
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	parsed, message := parseTestRequestBody(body)
	if message != "" {
		kernel.WriteBadRequest(w, message)
		return
	}
	ctx := ensureCtx(r.Context())
	view, err := d.Store.FindAccountForTestView(ctx, access, r.PathValue("id"))
	if err != nil {
		d.writeTestError(w, err)
		return
	}
	if view == nil {
		kernel.WriteError(w, http.StatusNotFound, "账户不存在")
		return
	}
	if !isGatewaySupportedTestProtocol(view.item) {
		kernel.WriteBadRequest(w, unsupportedGatewayProtocolTestMessage)
		return
	}
	if unavailable := accountTestUnavailableMessage(view.item, d.Store.now()); unavailable != "" {
		kernel.WriteBadRequest(w, unavailable)
		return
	}

	diagnostics := "full"
	if !access.IsAdmin && view.item.AccessType == "authorized" {
		diagnostics = "limited"
	}

	var draft *TestDraftSnapshot
	if parsed.Account != nil {
		draft, err = d.Store.savedAccountDraftTestSnapshot(ctx, view, parsed.Account, access)
		if err != nil {
			d.writeTestError(w, err)
			return
		}
	}

	manualContext := view.manualContext()
	if draft != nil {
		manualContext = manualTestCapabilitiesContextFromDraft(draft)
	}
	var model, testEndpointMode string
	if accountstest.ManualTestKind(manualContext) == capabilitydomain.TestKindModel {
		if draft != nil {
			// §5.1 草稿测试自由选模型：请求携带 model 时以请求为准（供应商目录
			// 能力校验，不做草稿支持列表成员校验），未携带回落草稿检查模型。
			model, testEndpointMode, err = d.Store.ResolveAccountManualTestSelection(ctx,
				manualContext,
				firstNonEmptyTextValue(parsed.Model, draft.HealthCheckModel),
				firstNonEmptyTextValue(parsed.TestEndpointMode, draft.HealthCheckEndpointMode))
		} else {
			model, testEndpointMode, err = d.Store.ResolveAccountManualTestSelection(ctx,
				manualContext,
				parsed.Model,
				parsed.TestEndpointMode)
		}
		if err != nil {
			d.writeTestError(w, err)
			return
		}
	}
	// 连接测试不提交模型与请求形态（契约：只验证 API Key 与上游地址可达性）；
	// 任务行 model/test_endpoint_mode 保持 NULL，执行侧按账户连接与注册表
	// 规格自行选择探测形态。

	protocolCode := view.item.ProtocolCode
	protocolVersion := view.item.ProtocolVersion
	if draft != nil {
		if draft.ProtocolCode != nil && *draft.ProtocolCode != "" {
			protocolCode = *draft.ProtocolCode
		}
		if draft.ProtocolVersion != nil && *draft.ProtocolVersion != "" {
			protocolVersion = *draft.ProtocolVersion
		}
	}
	task, err := d.Store.CreateTestTask(ctx, TestTaskCreateInput{
		AccountID:        view.item.ID,
		AccountName:      view.item.Name,
		ProtocolCode:     protocolCode,
		ProtocolVersion:  protocolVersion,
		Access:           access,
		Diagnostics:      diagnostics,
		SessionID:        parsed.TestSessionID,
		Model:            model,
		TestEndpointMode: testEndpointMode,
		Draft:            draft,
	})
	if err != nil {
		d.writeTestError(w, err)
		return
	}
	if effects := d.Store.testEffectsOrNil(); effects != nil && effects.DispatchAccountTestTasks(r.Context(), []string{task.ID}) {
		setNoStoreHeaders(w)
		kernel.WriteJSON(w, http.StatusAccepted, map[string]any{"data": task, "message": ""})
		return
	}
	_ = d.Store.FailTestTask(r.Context(), task.ID, testWorkerUnavailableMessage)
	kernel.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"message": testWorkerUnavailableMessage})
}

type modelHealthVerifyRequest struct {
	Model                  string
	Protocol               string
	Mode                   string
	ExpectedConfigRevision *int64
}

func parseModelHealthVerifyRequest(body map[string]any) (modelHealthVerifyRequest, string) {
	parsed := modelHealthVerifyRequest{}
	for key := range body {
		switch key {
		case "model", "protocol", "mode", "expectedConfigRevision":
		default:
			return parsed, "模型健康验证参数无效"
		}
	}
	for key, target := range map[string]*string{"model": &parsed.Model, "protocol": &parsed.Protocol, "mode": &parsed.Mode} {
		value, exists := body[key]
		if !exists {
			return parsed, "模型健康验证参数无效"
		}
		text, ok := value.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return parsed, "模型健康验证参数无效"
		}
		*target = strings.TrimSpace(text)
	}
	if !isAccountTestEndpointMode(parsed.Mode) {
		return parsed, "模型健康验证请求形态无效"
	}
	if value, exists := body["expectedConfigRevision"]; exists && value != nil {
		number, ok := value.(float64)
		if !ok || number != float64(int64(number)) || number < 1 {
			return parsed, "expectedConfigRevision 必须是大于等于 1 的整数"
		}
		revision := int64(number)
		parsed.ExpectedConfigRevision = &revision
	}
	return parsed, ""
}

// verifyModelHealth creates the same queued task as the diagnostic test path,
// with purpose=health_verification. It never writes the health fact inline.
func (d *Deps) verifyModelHealth(w http.ResponseWriter, r *http.Request, selfOnly bool) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	var body map[string]any
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	parsed, message := parseModelHealthVerifyRequest(body)
	if message != "" {
		kernel.WriteBadRequest(w, message)
		return
	}
	access := requestScope(r)
	if selfOnly {
		access = selfScope(r)
	}
	ctx := ensureCtx(r.Context())
	view, err := d.Store.FindAccountForTestView(ctx, access, r.PathValue("id"))
	if err != nil {
		d.writeTestError(w, err)
		return
	}
	if view == nil {
		kernel.WriteError(w, http.StatusNotFound, "账户不存在")
		return
	}
	if view.item.AccessType == "authorized" {
		kernel.WriteJSON(w, http.StatusForbidden, map[string]string{
			"message": "授权实例不能发起模型健康验证",
			"code":    "health_verification_forbidden",
		})
		return
	}
	if unavailable := accountTestUnavailableMessage(view.item, d.Store.now()); unavailable != "" {
		kernel.WriteBadRequest(w, unavailable)
		return
	}
	if accountstest.HealthProtocolForMode(parsed.Mode, "") != parsed.Protocol {
		kernel.WriteBadRequest(w, "模型健康验证协议与请求形态不匹配")
		return
	}
	// Use the same enabled path and catalog checks as the model health view.
	// The legacy diagnostic connection may speak a different protocol.
	model, mode := parsed.Model, parsed.Mode
	if !containsString(view.modeSource.SupportedModels, model) {
		kernel.WriteBadRequest(w, "请选择账户已配置的精确模型")
		return
	}
	manualContext, _, err := d.Store.healthModelContext(ctx, view.item.ID, model, mode)
	if err != nil {
		d.writeTestError(w, err)
		return
	}
	if manualContext == nil {
		kernel.WriteBadRequest(w, "当前模型没有与请求形态匹配的可验证连接")
		return
	}
	revision := view.item.ConfigRevision
	if parsed.ExpectedConfigRevision != nil {
		if *parsed.ExpectedConfigRevision != view.item.ConfigRevision {
			kernel.WriteJSON(w, http.StatusConflict, map[string]string{
				"message": RevisionConflictMessage,
				"code":    "revision_conflict",
			})
			return
		}
		revision = *parsed.ExpectedConfigRevision
	}
	input := TestTaskCreateInput{
		AccountID:              view.item.ID,
		AccountName:            view.item.Name,
		ProtocolCode:           manualContext.ProtocolCode,
		ProtocolVersion:        manualContext.ProtocolVersion,
		Access:                 access,
		Diagnostics:            "full",
		Model:                  model,
		TestEndpointMode:       mode,
		Purpose:                HealthVerificationPurpose,
		ExpectedConfigRevision: revision,
	}
	if checker, ok := d.Store.testEffectsOrNil().(interface {
		ModelRecoveryActive(context.Context, string, int64, ModelActivityPath) (bool, error)
	}); ok && capabilitydomain.IsModelTestEndpointMode(mode) {
		family, upstream, _, upstreamMode := resolveHealthPath(manualContext, model, mode, parsed.Protocol)
		path := ModelActivityPath{Model: model, Family: family, Upstream: upstream, Mode: upstreamMode}
		input.AutoRecoveryActive = func(ctx context.Context, dispatch int64) (bool, error) {
			return checker.ModelRecoveryActive(ctx, view.item.ID, dispatch, path)
		}
	}
	if err := d.Store.testService().CheckVerificationInFlight(ctx, d.Store.db, input); err != nil {
		d.writeTestError(w, err)
		return
	}
	if !d.checkHealthVerificationCapacity(w, view.item) {
		return
	}
	task, err := d.Store.CreateTestTask(ctx, input)
	if err != nil {
		d.writeTestError(w, err)
		return
	}
	if effects := d.Store.testEffectsOrNil(); effects != nil && effects.DispatchAccountTestTasks(ctx, []string{task.ID}) {
		locationPrefix := "/__aisys__/api/accounts"
		if selfOnly {
			locationPrefix = "/__aisys__/api/my-accounts"
		}
		w.Header().Set("Location", locationPrefix+"/test-tasks/"+task.ID)
		setNoStoreHeaders(w)
		kernel.WriteJSON(w, http.StatusAccepted, map[string]any{"data": task, "taskId": task.ID, "message": ""})
		return
	}
	_ = d.Store.FailTestTask(ctx, task.ID, testWorkerUnavailableMessage)
	kernel.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"message": testWorkerUnavailableMessage})
}

func firstNonEmptyTextValue(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// nullableTrimmedString 把可选字符串转为可空指针（空串 = 字段缺失）。
func nullableTrimmedString(value string) *string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return &value
}

// testDraftWorkerUnavailableMessage mirrors the dispatch-failure copy of
// POST /test-draft (账号草稿测试, distinct from the saved-account route copy).
const testDraftWorkerUnavailableMessage = "后台 worker 暂不可用，账号草稿测试任务未能投递"

// testDraft mirrors POST /test-draft (accounts.routes.ts:69-114, BUG-0175
// D-170): the unsaved-draft account test. The draft snapshot preparation runs
// through the shared prepareAccountDraftTestSnapshot chain, selection rides
// the draft's health-check model, and any failure renders 400 with the error
// message (the archive wraps the whole block in try/catch badRequest).
func (d *Deps) testDraft(w http.ResponseWriter, r *http.Request, access AccessScope) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	var body map[string]any
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	parsed, message := parseTestRequestBody(body)
	if message != "" {
		kernel.WriteBadRequest(w, "账户草稿测试参数无效")
		return
	}
	if parsed.Account == nil {
		kernel.WriteBadRequest(w, "账户草稿测试参数无效")
		return
	}
	ctx := ensureCtx(r.Context())
	draft, err := d.Store.prepareAccountDraftTestSnapshot(ctx, parsed.Account, access, "")
	if err != nil {
		kernel.WriteBadRequest(w, pipelineErrorMessage(err, "创建账户草稿测试任务失败"))
		return
	}
	draftContext := manualTestCapabilitiesContextFromDraft(draft)
	var model, testEndpointMode string
	if accountstest.ManualTestKind(draftContext) == capabilitydomain.TestKindModel {
		// §5.1 草稿测试自由选模型：请求携带 model 时以请求为准（供应商目录
		// 能力校验，不做草稿支持列表成员校验），未携带回落草稿检查模型。
		model, testEndpointMode, err = d.Store.ResolveAccountManualTestSelection(ctx,
			draftContext,
			firstNonEmptyTextValue(parsed.Model, draft.HealthCheckModel),
			firstNonEmptyTextValue(parsed.TestEndpointMode, draft.HealthCheckEndpointMode))
		if err != nil {
			kernel.WriteBadRequest(w, pipelineErrorMessage(err, "创建账户草稿测试任务失败"))
			return
		}
	}
	protocolCode := ""
	if draft.ProtocolCode != nil {
		protocolCode = *draft.ProtocolCode
	}
	protocolVersion := ""
	if draft.ProtocolVersion != nil {
		protocolVersion = *draft.ProtocolVersion
	}
	task, err := d.Store.CreateTestTask(ctx, TestTaskCreateInput{
		AccountID:        draft.ID,
		AccountName:      draft.Name,
		ProtocolCode:     protocolCode,
		ProtocolVersion:  protocolVersion,
		Access:           access,
		Diagnostics:      "full",
		SessionID:        parsed.TestSessionID,
		Model:            model,
		TestEndpointMode: testEndpointMode,
		Draft:            draft,
	})
	if err != nil {
		kernel.WriteBadRequest(w, pipelineErrorMessage(err, "创建账户草稿测试任务失败"))
		return
	}
	if effects := d.Store.testEffectsOrNil(); effects != nil && effects.DispatchAccountTestTasks(r.Context(), []string{task.ID}) {
		setNoStoreHeaders(w)
		kernel.WriteJSON(w, http.StatusAccepted, map[string]any{"data": task, "message": ""})
		return
	}
	_ = d.Store.FailTestTask(r.Context(), task.ID, testDraftWorkerUnavailableMessage)
	kernel.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"message": testDraftWorkerUnavailableMessage})
}

// testDraftOptions mirrors POST /test-draft-options (§5.1 新增/编辑表单测试
// 自由选模型)：草稿载荷走与实际草稿测试一致的 prepareAccountDraftTestSnapshot
// 校验链（draftAccountID 为空，草稿不落任何已保存账户），产出上下文喂给与
// GET /{id}/test-options 同一个 AccountManualTestOptions 目录装配；filter 三元
// 组语义对齐 GET（keyword/limit/selectedIds，limit 默认 50 上限 50）。
func (d *Deps) testDraftOptions(w http.ResponseWriter, r *http.Request, access AccessScope) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	var body map[string]any
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	account, query, message := parseDraftTestOptionsBody(body)
	if message != "" {
		kernel.WriteBadRequest(w, message)
		return
	}
	ctx := ensureCtx(r.Context())
	draft, err := d.Store.prepareAccountDraftTestSnapshot(ctx, account, access, "")
	if err != nil {
		kernel.WriteBadRequest(w, pipelineErrorMessage(err, "读取草稿测试模型选项失败"))
		return
	}
	draftContext := manualTestCapabilitiesContextFromDraft(draft)
	testKind := accountstest.ManualTestKind(draftContext)
	if testKind == capabilitydomain.TestKindConnection {
		setNoStoreHeaders(w)
		kernel.WriteJSON(w, http.StatusOK, map[string]any{
			"data":     []any{},
			"total":    0,
			"hasMore":  false,
			"testKind": testKind,
		})
		return
	}
	options, total, err := d.Store.AccountManualTestOptionsWithTotal(ctx, draftContext, query)
	if err != nil {
		d.writeTestError(w, err)
		return
	}
	setNoStoreHeaders(w)
	kernel.WriteJSON(w, http.StatusOK, map[string]any{
		"data":     options,
		"total":    total,
		"hasMore":  total > len(options),
		"testKind": testKind,
	})
}

// parseDraftTestOptionsBody mirrors the POST /test-draft-options body schema
// (strict key set)：account 复用 POST /test-draft 的草稿账户 schema，filter
// 三元组复用 NormalizeManualTestOptionsQuery 的规范化语义（body 字段版本：
// keyword 去空白、limit 1-50 默认 50、selectedIds 去重截断 50）。
func parseDraftTestOptionsBody(body map[string]any) (*TestDraftAccountInput, ManualTestOptionsQuery, string) {
	query := ManualTestOptionsQuery{Limit: 50}
	for key := range body {
		switch key {
		case "account", "keyword", "limit", "selectedIds":
		default:
			return nil, query, "账户草稿测试参数无效"
		}
	}
	var account *TestDraftAccountInput
	if value, exists := body["account"]; exists && value != nil {
		record, ok := value.(map[string]any)
		if !ok {
			return nil, query, "账户草稿测试参数无效"
		}
		parsed, message := parseTestDraftAccountInput(record)
		if message != "" {
			return nil, query, "账户草稿测试参数无效"
		}
		account = parsed
	}
	if account == nil {
		return nil, query, "账户草稿测试参数无效"
	}
	if value, exists := body["keyword"]; exists && value != nil {
		text, ok := value.(string)
		if !ok {
			return nil, query, "账户草稿测试参数无效"
		}
		query.Keyword = strings.TrimSpace(text)
	}
	if value, exists := body["limit"]; exists && value != nil {
		number, ok := value.(float64)
		if !ok || number != float64(int(number)) || number < 1 || number > 50 {
			return nil, query, "limit 必须是 1 到 50 的整数"
		}
		query.Limit = int(number)
	}
	if value, exists := body["selectedIds"]; exists && value != nil {
		list, ok := value.([]any)
		if !ok {
			return nil, query, "账户草稿测试参数无效"
		}
		query.SelectedIDs = normalizeDraftSelectedIDs(list)
		if query.SelectedIDs == nil {
			return nil, query, "账户草稿测试参数无效"
		}
	}
	return account, query, ""
}

// normalizeDraftSelectedIDs mirrors normalizedQueryTextList for the body array
// form: trim + dedupe + cap 50; a nil result flags a non-string member.
func normalizeDraftSelectedIDs(list []any) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, item := range list {
		text, ok := item.(string)
		if !ok {
			return nil
		}
		trimmed := strings.TrimSpace(text)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
		if len(out) >= 50 {
			break
		}
	}
	return out
}

// ---- session routes ----

func (d *Deps) createTestSession(w http.ResponseWriter, r *http.Request, access AccessScope) {
	session, err := d.Store.CreateTestSession(ensureCtx(r.Context()), access)
	if err != nil {
		d.writeTestError(w, err)
		return
	}
	setNoStoreHeaders(w)
	kernel.WriteJSON(w, http.StatusCreated, map[string]any{"data": session, "message": ""})
}

func (d *Deps) heartbeatTestSession(w http.ResponseWriter, r *http.Request, access AccessScope, sessionID string) {
	session, err := d.Store.HeartbeatTestSession(ensureCtx(r.Context()), sessionID, &access)
	d.writeSessionResponse(w, session, err)
}

func (d *Deps) completeTestSession(w http.ResponseWriter, r *http.Request, access AccessScope, sessionID string) {
	session, err := d.Store.CompleteTestSession(ensureCtx(r.Context()), sessionID, &access)
	d.writeSessionResponse(w, session, err)
}

func (d *Deps) writeSessionResponse(w http.ResponseWriter, session *AccountTestSession, err error) {
	if err != nil {
		d.writeTestError(w, err)
		return
	}
	if session == nil {
		kernel.WriteError(w, http.StatusNotFound, "账户测试会话不存在")
		return
	}
	setNoStoreHeaders(w)
	kernel.WriteOK(w, session, "")
}

func (d *Deps) cancelTestSession(w http.ResponseWriter, r *http.Request, access AccessScope, sessionID string) {
	result, err := d.Store.CancelTestSession(ensureCtx(r.Context()), sessionID, &access, "已停止测试")
	if err != nil {
		d.writeTestError(w, err)
		return
	}
	if result == nil {
		kernel.WriteError(w, http.StatusNotFound, "账户测试会话不存在")
		return
	}
	if effects := d.Store.testEffectsOrNil(); effects != nil {
		for _, taskID := range result.TaskIDs {
			effects.DispatchAccountTestCancel(taskID)
		}
	}
	setNoStoreHeaders(w)
	kernel.WriteOK(w, &result.Session, "")
}

func (d *Deps) cancelTestTask(w http.ResponseWriter, r *http.Request, access AccessScope, taskID string) {
	task, err := d.Store.CancelTestTask(ensureCtx(r.Context()), taskID, &access)
	if err != nil {
		d.writeTestError(w, err)
		return
	}
	if task == nil {
		kernel.WriteError(w, http.StatusNotFound, "账户测试任务不存在")
		return
	}
	if effects := d.Store.testEffectsOrNil(); effects != nil {
		effects.DispatchAccountTestCancel(task.ID)
	}
	setNoStoreHeaders(w)
	kernel.WriteOK(w, task, "")
}

// ---- status routes ----

func (d *Deps) listTestTasks(w http.ResponseWriter, r *http.Request, access AccessScope) {
	tasks, err := d.Store.ListTestTasks(ensureCtx(r.Context()), textListQuery(r.URL.Query()["ids"]), &access)
	if err != nil {
		d.writeTestError(w, err)
		return
	}
	setNoStoreHeaders(w)
	kernel.WriteOK(w, tasks, "")
}

func (d *Deps) getTestTask(w http.ResponseWriter, r *http.Request, access AccessScope, taskID string) {
	task, err := d.Store.GetTestTask(ensureCtx(r.Context()), taskID, &access)
	if err != nil {
		d.writeTestError(w, err)
		return
	}
	if task == nil {
		kernel.WriteError(w, http.StatusNotFound, "账户测试任务不存在")
		return
	}
	setNoStoreHeaders(w)
	kernel.WriteOK(w, task, "")
}

func (d *Deps) getTestSession(w http.ResponseWriter, r *http.Request, access AccessScope, sessionID string) {
	session, err := d.Store.GetTestSession(ensureCtx(r.Context()), sessionID, &access)
	d.writeSessionResponse(w, session, err)
}

func (d *Deps) getTestSessionTasks(w http.ResponseWriter, r *http.Request, access AccessScope, sessionID string) {
	_, tasks, err := d.Store.GetTestSessionDetail(ensureCtx(r.Context()), sessionID, &access)
	if err != nil {
		d.writeTestError(w, err)
		return
	}
	if tasks == nil {
		kernel.WriteError(w, http.StatusNotFound, "账户测试会话不存在")
		return
	}
	setNoStoreHeaders(w)
	kernel.WriteOK(w, tasks, "")
}

// writeTestError preserves public validation and conflict details. Internal
// errors are logged, with only an opaque 500 response exposed to the caller.
func (d *Deps) writeTestError(w http.ResponseWriter, err error) {
	if errors.Is(err, accountstest.ErrRecoveryLeaseUnavailable) {
		if d.Log != nil {
			d.Log.Error("检查模型自动验证租约失败", "error", err.Error())
		}
		kernel.WriteError(w, http.StatusServiceUnavailable, accountstest.ErrRecoveryLeaseUnavailable.Error())
		return
	}
	var duplicate *accountstest.VerificationInProgress
	if errors.As(err, &duplicate) {
		kernel.WriteJSON(w, http.StatusConflict, map[string]string{
			"message": duplicate.Error(), "code": "verification_in_progress", "taskId": duplicate.TaskID,
		})
		return
	}
	var revision *accountscore.RevisionConflictError
	if errors.As(err, &revision) {
		kernel.WriteJSON(w, http.StatusConflict, map[string]string{
			"message": revision.Error(), "code": "revision_conflict",
		})
		return
	}
	var validation *ValidationError
	if errors.As(err, &validation) {
		kernel.WriteBadRequest(w, validation.Message)
		return
	}
	// BUG-0248：裸 println 改走注入的 slog（对齐 writeError/writeM11ReadError
	// 落点；调用面跨本文件多个 handler，签名保持 (w, err)，无 path/id 上下文）。
	if d.Log != nil {
		d.Log.Error("accounts test slice internal error", "error", err.Error())
	}
	kernel.WriteError(w, http.StatusInternalServerError, "服务器内部错误")
}

// ---- request body (accountTestSchema) ----

// TestDraftAccountInput mirrors accountDraftTestAccountSchema.parse output.
type TestDraftAccountInput struct {
	ProviderCode string
	// CapabilityDomain 是草稿账户的能力域（五域退役修订，AI账户上游接口能力
	// 设计 §3/§5）：创建/编辑表单经 draft payload 透传 form.capabilityDomain；
	// saved 账户草稿由 savedAccountDraftTestSnapshot 以账户行 capability_domain
	// 覆写为权威。空串按 chat 缺省（列 DEFAULT 'chat' 同义），chat 链行为不变。
	CapabilityDomain string
	// ConnectionPresetCode 是草稿测试所用连接 preset（连接测试规格查找）；
	// 前端从表单连接载荷透传，缺失时连接测试 fail closed。
	ConnectionPresetCode string
	// ProtocolFamily 是协议族单选（openai/anthropic/gemini/media）；与
	// ConnectionPresetCode 二选一，同时提交时以 family 为准。
	ProtocolFamily string
	// ProtocolFace 是草稿账户的测试协议兼容通道：chat 域 = 所选协议面
	// （chat_completions/responses/messages/generate_content），五域 = 域名；
	// 当同时提交 TestProtocol 时以 TestProtocol 优先。空串走多协议首项或
	// resolveCreateConnection 缺省规则。
	ProtocolFace string
	// Protocols 是对话域草稿可选支持协议集合（chat_completions / responses /
	// messages / generate_content）；非 nil 时按多协议规则校验词表并要求测试
	// 协议属于支持协议集合。
	Protocols []string
	// TestProtocol 是对话域草稿可选测试协议（优先于 ProtocolFace，与创建/PATCH
	// 的多协议模型同源）。
	TestProtocol string
	// BaseURL 是唯一连接的上游版本根（缺省取 preset 默认值）。
	BaseURL                 string
	Name                    string
	Credentials             Credentials
	SupportedModels         []string
	HealthCheckModel        string
	HealthCheckEndpointMode string
	ModelMappings           []ModelMapping
	ConcurrencyLimit        *int
	Priority                *int
	SuperPriorityEnabled    *bool
	FallbackEnabled         *bool
	// ProxyPoolID 是草稿测试的代理池绑定（代理池设计 §6.1 草稿测试行 /
	// §8.3）：执行时临时选成员、不固化租约。草稿输入池-only，直接代理
	// proxyProfileId 已退役（解析层显式拒绝）；选定成员仅写入执行快照
	// TestDraftSnapshot.ProxyProfileID。
	ProxyPoolID          *string
	GroupID              string
	AccountExpiresAt     *string
	AvailabilitySchedule any
	Notes                *string
}

// TestRequestBody mirrors accountTestSchema.parse output (the prompt field
// parses but is discarded, exactly like the Node destructure).
type TestRequestBody struct {
	Model            string
	TestEndpointMode string
	TestSessionID    string
	Account          *TestDraftAccountInput
}

func isAccountTestEndpointMode(value string) bool {
	for _, mode := range accountTestEndpointModeValues {
		if mode == value {
			return true
		}
	}
	return false
}

// parseTestRequestBody mirrors accountTestSchema.safeParse (strict key sets;
// any failure renders the route's 账户测试参数无效 message).
func parseTestRequestBody(body map[string]any) (TestRequestBody, string) {
	parsed := TestRequestBody{}
	for key := range body {
		switch key {
		case "model", "testEndpointMode", "prompt", "testSessionId", "account":
		default:
			return parsed, "账户测试参数无效"
		}
	}
	if value, exists := body["model"]; exists && value != nil {
		text, ok := value.(string)
		if !ok {
			return parsed, "账户测试参数无效"
		}
		parsed.Model = strings.TrimSpace(text)
	}
	if value, exists := body["testEndpointMode"]; exists && value != nil {
		text, ok := value.(string)
		if !ok || !isAccountTestEndpointMode(strings.TrimSpace(text)) {
			return parsed, "账户测试参数无效"
		}
		parsed.TestEndpointMode = strings.TrimSpace(text)
	}
	if value, exists := body["prompt"]; exists && value != nil {
		if _, ok := value.(string); !ok {
			return parsed, "账户测试参数无效"
		}
	}
	if value, exists := body["testSessionId"]; exists && value != nil {
		text, ok := value.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return parsed, "账户测试参数无效"
		}
		parsed.TestSessionID = strings.TrimSpace(text)
	}
	if value, exists := body["account"]; exists && value != nil {
		record, ok := value.(map[string]any)
		if !ok {
			return parsed, "账户测试参数无效"
		}
		account, message := parseTestDraftAccountInput(record)
		if message != "" {
			return parsed, "账户测试参数无效"
		}
		parsed.Account = account
	}
	return parsed, ""
}

func parseTestDraftAccountInput(record map[string]any) (*TestDraftAccountInput, string) {
	input := &TestDraftAccountInput{}
	// 草稿输入池-only：已退役的直接代理入参 proxyProfileId（含 null/任意值）
	// 显式拒绝，不落入通用未知键路径。
	if _, exists := record["proxyProfileId"]; exists {
		return nil, "账户测试参数无效"
	}
	for key := range record {
		switch key {
		case "providerCode", "connectionPresetCode", "protocolFamily", "protocolFace", "protocols", "testProtocol", "baseUrl", "name", "type", "credentials",
			"supportedModels", "healthCheckModel", "healthCheckEndpointMode", "modelMappings",
			"concurrencyLimit", "priority", "superPriorityEnabled", "fallbackEnabled",
			"proxyPoolId", "groupId", "accountExpiresAt", "availabilitySchedule", "notes",
			"capabilityDomain":
		default:
			return nil, "账户测试参数无效"
		}
	}
	text := func(key string) (string, bool) {
		value, exists := record[key]
		if !exists || value == nil {
			return "", false
		}
		read, ok := value.(string)
		if !ok {
			return "", true
		}
		return strings.TrimSpace(read), true
	}
	input.ProviderCode, _ = text("providerCode")
	input.ConnectionPresetCode, _ = text("connectionPresetCode")
	input.Name, _ = text("name")
	// type 仅作旧客户端兼容接收（OAuth 已退役），协议以 protocolFamily 为准。
	input.ProtocolFamily, _ = text("protocolFamily")
	input.ProtocolFamily = strings.ToLower(input.ProtocolFamily)
	// protocolFace 是草稿协议通道：字符串读取并归一小写，非字符串在解析层
	// 拒绝；词表外值交由快照准备链统一校验拒绝。
	if value, exists := record["protocolFace"]; exists && value != nil {
		face, ok := value.(string)
		if !ok {
			return nil, "账户测试参数无效"
		}
		input.ProtocolFace = strings.ToLower(strings.TrimSpace(face))
	}
	// protocols（对话域支持协议集合，可选）：若出现且非 nil 必须是字符串数组，
	// 元素去空白转小写、忽略空元素；遇非数组或非字符串成员报 400。
	if value, exists := record["protocols"]; exists && value != nil {
		items, ok := value.([]any)
		if !ok {
			return nil, "账户测试参数无效"
		}
		protocols := make([]string, 0, len(items))
		for _, item := range items {
			text, ok := item.(string)
			if !ok {
				return nil, "账户测试参数无效"
			}
			if trimmed := strings.ToLower(strings.TrimSpace(text)); trimmed != "" {
				protocols = append(protocols, trimmed)
			}
		}
		input.Protocols = protocols
	}
	// testProtocol（对话域测试协议，可选）：若出现且非 nil 必须是字符串，去空白
	// 转小写；非字符串报 400。
	if value, exists := record["testProtocol"]; exists && value != nil {
		face, ok := value.(string)
		if !ok {
			return nil, "账户测试参数无效"
		}
		input.TestProtocol = strings.ToLower(strings.TrimSpace(face))
	}
	input.BaseURL, _ = text("baseUrl")
	input.HealthCheckModel, _ = text("healthCheckModel")
	// capabilityDomain 是草稿能力域通道（五域退役修订，设计 §3/§5）：空串/
	// 缺失按 chat 缺省；词表外值在解析层拒绝（fail closed），不静默折到 chat。
	if value, exists := record["capabilityDomain"]; exists && value != nil {
		domain, ok := value.(string)
		if !ok {
			return nil, "账户测试参数无效"
		}
		input.CapabilityDomain = strings.TrimSpace(domain)
		if input.CapabilityDomain != "" && !capabilitydomain.Domain(strings.ToLower(input.CapabilityDomain)).Valid() {
			return nil, "账户测试参数无效"
		}
	}
	if value, exists := record["healthCheckEndpointMode"]; exists && value != nil {
		mode, ok := value.(string)
		if !ok || !isAccountHealthCheckEndpointMode(strings.TrimSpace(mode)) {
			return nil, "账户测试参数无效"
		}
		input.HealthCheckEndpointMode = strings.TrimSpace(mode)
	}
	if input.ProviderCode == "" || input.Name == "" {
		return nil, "账户测试参数无效"
	}
	// 健康检查模型/形态不再在解析层强制：连接测试草稿（媒体域与只声明输入型
	// 形态的 chat 账户）允许省略，由 prepareAccountDraftTestSnapshot 按最终
	// 凭据声明集派生；模型测试草稿仍在快照准备阶段强制三件套。
	if value, exists := record["groupId"]; exists && value != nil {
		groupID, ok := value.(string)
		if !ok || strings.TrimSpace(groupID) == "" {
			return nil, "账户测试参数无效"
		}
		input.GroupID = strings.TrimSpace(groupID)
	}
	if input.GroupID == "" {
		return nil, "账户测试参数无效"
	}
	if value, exists := record["credentials"]; exists && value != nil {
		credentials, ok := value.(map[string]any)
		if !ok {
			return nil, "账户测试参数无效"
		}
		input.Credentials = Credentials(credentials)
	}
	if value, exists := record["supportedModels"]; exists && value != nil {
		list, ok := value.([]any)
		if !ok || len(list) < 1 || len(list) > 500 {
			return nil, "账户测试参数无效"
		}
		// supportedModels v2 对象数组（自定义模型与模型映射设计 §11.2）：73b1cb8b1
		// 把管理写面统一为 {model, matchMode} 对象形态（创建/更新链经
		// normalizeSupportedModelItemsInput 只收对象），草稿测试通道漏迁仍收
		// 字符串数组导致对象载荷 400（小缺陷收口）；草稿链保留完整名字列表
		//（exact + prefix，prefix 供映射目标校验），matchMode 不透传；人工测试
		// 候选由 ExactSupportedModelNames 只取 exact 项。字符串数组按退役形态拒绝。
		models := []string{}
		for _, item := range list {
			object, ok := item.(map[string]any)
			if !ok {
				return nil, "账户测试参数无效"
			}
			for key := range object {
				switch key {
				case "model", "matchMode":
				default:
					return nil, "账户测试参数无效"
				}
			}
			text, ok := object["model"].(string)
			if !ok || strings.TrimSpace(text) == "" {
				return nil, "账户测试参数无效"
			}
			models = append(models, strings.TrimSpace(text))
		}
		input.SupportedModels = models
	}
	if value, exists := record["modelMappings"]; exists && value != nil {
		list, ok := value.([]any)
		if !ok || len(list) > 500 {
			return nil, "账户测试参数无效"
		}
		for _, item := range list {
			object, ok := item.(map[string]any)
			if !ok {
				return nil, "账户测试参数无效"
			}
			mapping, ok := normalizeModelMappingBody(object)
			if !ok {
				return nil, "账户测试参数无效"
			}
			input.ModelMappings = append(input.ModelMappings, mapping)
		}
	}
	if value, exists := record["concurrencyLimit"]; exists && value != nil {
		number, ok := value.(float64)
		if !ok || number != float64(int(number)) || number < 1 {
			return nil, "账户测试参数无效"
		}
		limit := int(number)
		input.ConcurrencyLimit = &limit
	}
	if value, exists := record["priority"]; exists && value != nil {
		number, ok := value.(float64)
		if !ok || number != float64(int(number)) || number < 0 {
			return nil, "账户测试参数无效"
		}
		priority := int(number)
		input.Priority = &priority
	}
	if value, exists := record["superPriorityEnabled"]; exists && value != nil {
		enabled, ok := value.(bool)
		if !ok {
			return nil, "账户测试参数无效"
		}
		input.SuperPriorityEnabled = &enabled
	}
	if value, exists := record["fallbackEnabled"]; exists && value != nil {
		enabled, ok := value.(bool)
		if !ok {
			return nil, "账户测试参数无效"
		}
		input.FallbackEnabled = &enabled
	}
	// 代理池绑定（代理池设计 §8.3 草稿测试）：草稿信封携带 proxyPoolId；
	// 执行链临时选成员、不固化租约（prepare 段解析，见 prepareAccountDraft
	// TestSnapshotWithOwner）。草稿输入池-only，proxyProfileId 已拒绝。
	if value, exists := record["proxyPoolId"]; exists {
		if value == nil {
			input.ProxyPoolID = nil
		} else if text, ok := value.(string); ok {
			trimmed := strings.TrimSpace(text)
			input.ProxyPoolID = &trimmed
		} else {
			return nil, "账户测试参数无效"
		}
	}
	if value, exists := record["accountExpiresAt"]; exists {
		if value == nil {
			input.AccountExpiresAt = nil
		} else if text, ok := value.(string); ok {
			trimmed := strings.TrimSpace(text)
			input.AccountExpiresAt = &trimmed
		} else {
			return nil, "账户测试参数无效"
		}
	}
	if value, exists := record["availabilitySchedule"]; exists && value != nil {
		if _, ok := value.(map[string]any); !ok {
			return nil, "账户测试参数无效"
		}
		input.AvailabilitySchedule = value
	}
	if value, exists := record["notes"]; exists && value != nil {
		note, ok := value.(string)
		if !ok {
			return nil, "账户测试参数无效"
		}
		input.Notes = &note
	}
	return input, ""
}

// ---- availability gate (accountTestUnavailableMessage) ----

// accountTestUnavailableMessage mirrors the same-named helper: authorized
// instances only, with the runtime-scope and recoverable instance failure
// exceptions.
func accountTestUnavailableMessage(item ListItem, now time.Time) string {
	if item.AccessType != "authorized" {
		return ""
	}
	if item.EffectiveAvailability.Available {
		return ""
	}
	blocker := ""
	if item.EffectiveAvailability.BlockerScope != nil {
		blocker = *item.EffectiveAvailability.BlockerScope
	}
	if blocker == "runtime" {
		return ""
	}
	if blocker == "authorized_instance" {
		switch item.EffectiveAvailability.Status {
		case "instance_disabled":
			return ""
		case "instance_error", "instance_pending_test", "instance_rate_limited",
			"instance_temporary_unavailable", "instance_cooldown":
			if canTestAuthorizedInstanceFailureState(item, now) {
				return ""
			}
		}
	}
	if item.EffectiveAvailability.Reason != nil && *item.EffectiveAvailability.Reason != "" {
		return *item.EffectiveAvailability.Reason
	}
	return item.EffectiveAvailability.Label
}

// canTestAuthorizedInstanceFailureState mirrors the same-named helper.
func canTestAuthorizedInstanceFailureState(item ListItem, now time.Time) bool {
	if item.AccessType != "authorized" || item.BoundGroupID == nil {
		return false
	}
	if item.Status == "active" || item.Status == "disabled" {
		return false
	}
	// isAuthorizedInstanceAvailable: the only unavailability input is account
	// expiry (authorizedAccountInstanceUnavailableMessage).
	if item.AccountExpiresAt != nil && isAccountExpired(*item.AccountExpiresAt, now) {
		return false
	}
	return true
}

// isGatewaySupportedTestProtocol mirrors isGatewaySupportedProtocolProfile on
// the account summary fields.
func isGatewaySupportedTestProtocol(item ListItem) bool {
	profile := protocolPredicateInput{
		// vendor_code 退役换轨（设计 §4.1）：连接驱动身份 item.DriverCode，
		// 值与原 providerCode（vendor_code 投影）恒等，协议身份派生零变化。
		providerCode:              item.DriverCode,
		protocolCode:              item.ProtocolCode,
		protocolVersion:           item.ProtocolVersion,
		providerProtocolProfileID: item.ProviderProtocolProfileID,
	}
	return isOpenAIProtocolProfileOf(profile) ||
		isAnthropicProtocolProfileOf(profile) ||
		isGeminiProtocolProfileOf(profile)
}

// ---- POST /test account view ----

// AccountForTestView mirrors the findAccountForTestAsync projection: the
// visible management summary plus the fact-account credential modes and
// mappings the selection step consumes.
type AccountForTestView struct {
	item                 ListItem
	factAccountID        string
	ownerSystemAccountID string
	modeSource           manualTestModeSource
}

func (v *AccountForTestView) manualContext() *ManualTestContext {
	return &ManualTestContext{
		ID:                        v.item.ID,
		FactAccountID:             v.factAccountID,
		OwnerSystemAccountID:      v.ownerSystemAccountID,
		ProviderCode:              v.item.DriverCode,
		ProviderProtocolProfileID: v.item.ProviderProtocolProfileID,
		ProtocolCode:              v.item.ProtocolCode,
		ProtocolVersion:           v.item.ProtocolVersion,
		HealthCheckModel:          v.item.HealthCheckModel,
		HealthCheckEndpointMode:   v.item.HealthCheckEndpointMode,
		// CapabilityDomain 随列表行走读通道投影（五域退役修订：五域账户按域
		// 判定测试方式，不再依赖声明集词面）。
		CapabilityDomain:       v.item.CapabilityDomain,
		SupportedEndpointModes: v.modeSource.SupportedEndpointModes,
		// exact 支持项（含目录外自定义模型）随 modeSource 透传：POST /test 的
		// 模型校验取「供应商目录可测模型 ∪ 账户 exact 支持项」（自定义模型与
		// 模型映射设计 §3/§5.4）。
		SupportedModels: v.modeSource.SupportedModels,
		ModelMappings:   v.modeSource.ModelMappings,
	}
}

// FindAccountForTestView resolves the POST /test account projection
// (findAccountSummary visibility + findAccountForTest credentials merge).
func (s *Store) FindAccountForTestView(ctx context.Context, access AccessScope, accountID string) (*AccountForTestView, error) {
	ctx = ensureCtx(ctx)
	page, err := s.ListPage(ctx, access, ListOptions{IDs: []string{accountID}, PageSize: 1, IncludeFamilyMembers: true})
	if err != nil {
		return nil, err
	}
	if page == nil || len(page.Items) == 0 || !page.Items[0].Permissions.CanUse {
		return nil, nil
	}
	item := page.Items[0]
	// Fact-account credential modes + mappings (the authorized-instance
	// source account carries the credentials).
	context, err := s.FindManualTestOptionsContext(ctx, accountID, &access)
	if err != nil {
		return nil, err
	}
	view := &AccountForTestView{item: item}
	if context != nil {
		view.factAccountID = context.FactAccountID
		// 授权实例的目录解析必须使用来源账户 owner：实例行 owner 是被授权
		// 用户（grantee），拿它查 personal 目录会漏掉来源用户的目录归属。
		view.ownerSystemAccountID = context.OwnerSystemAccountID
		view.modeSource = context.ModeSource()
	} else {
		view.factAccountID = item.ID
		view.ownerSystemAccountID = item.OwnerSystemAccountID
		view.modeSource = manualTestModeSource{
			ProviderCode:              item.DriverCode,
			ProviderProtocolProfileID: item.ProviderProtocolProfileID,
			ProtocolCode:              item.ProtocolCode,
			ProtocolVersion:           item.ProtocolVersion,
			HealthCheckEndpointMode:   item.HealthCheckEndpointMode,
		}
	}
	return view, nil
}

// ---- draft snapshot (account-draft-test.service.ts) ----

// manualTestCapabilitiesContextFromDraft mirrors
// accountManualTestCapabilitiesContextFromDraft.
func manualTestCapabilitiesContextFromDraft(draft *TestDraftSnapshot) *ManualTestContext {
	factAccountID := draft.ID
	if draft.StateTargetAccountID != nil && *draft.StateTargetAccountID != "" {
		factAccountID = *draft.StateTargetAccountID
	}
	profileID := ""
	if draft.ProviderProtocolProfileID != nil {
		profileID = *draft.ProviderProtocolProfileID
	}
	protocolCode := ""
	if draft.ProtocolCode != nil {
		protocolCode = *draft.ProtocolCode
	}
	protocolVersion := ""
	if draft.ProtocolVersion != nil {
		protocolVersion = *draft.ProtocolVersion
	}
	modes := supportedEndpointModesFromCredentials(Credentials(draft.Credentials))
	// 能力域优先取快照显式键（五域退役修订）：五域草稿凭据不落声明键，从
	// modes 反推恒 chat 是误报 testKind=model 的根因；旧快照无该键维持
	// DeriveDomain 既有语义（chat 链行为不变）。
	capabilityDomain := strings.TrimSpace(draft.CapabilityDomain)
	if capabilityDomain == "" {
		capabilityDomain = string(capabilitydomain.DeriveDomain(modes))
	}
	return &ManualTestContext{
		ID:                        draft.ID,
		FactAccountID:             factAccountID,
		OwnerSystemAccountID:      draft.OwnerSystemAccountID,
		ProviderCode:              draft.ProviderCode,
		ProviderProtocolProfileID: profileID,
		ProtocolCode:              protocolCode,
		ProtocolVersion:           protocolVersion,
		HealthCheckModel:          draft.HealthCheckModel,
		HealthCheckEndpointMode:   draft.HealthCheckEndpointMode,
		CapabilityDomain:          capabilityDomain,
		SupportedEndpointModes:    modes,
		SupportedModels:           accountstest.ExactSupportedModelNames(draft.SupportedModels),
		ModelMappings:             draft.ModelMappings,
	}
}

// resolveDraftChatProtocolTarget 解析对话域草稿多协议通道的目标协议集合与测试协议：
//   - protocols 非 nil 时按 normalizeChatProtocolSelection 校验词表（空数组/词表外 400）；
//   - targetFace 优先 TestProtocol → ProtocolFace → protocols[0]；
//   - 提交了 protocols 且 targetFace 不在其中 → 400「测试协议必须属于支持协议」。
func resolveDraftChatProtocolTarget(input *TestDraftAccountInput) (normalized []string, targetFace string, err error) {
	if input.Protocols != nil {
		normalized, err = normalizeChatProtocolSelection(input.Protocols)
		if err != nil {
			return nil, "", err
		}
	}
	for _, candidate := range []string{
		strings.ToLower(strings.TrimSpace(input.TestProtocol)),
		strings.ToLower(strings.TrimSpace(input.ProtocolFace)),
	} {
		if candidate != "" {
			targetFace = candidate
			break
		}
	}
	if targetFace == "" && len(normalized) > 0 {
		targetFace = normalized[0]
	}
	if len(normalized) > 0 && !containsString(normalized, targetFace) {
		return nil, "", &ValidationError{Message: "测试协议必须属于支持协议"}
	}
	return normalized, targetFace, nil
}

// isDeclaredChatProtocolFace 判定 face 是否属于 preset 在 chat 域的声明面。
func isDeclaredChatProtocolFace(preset, face string) bool {
	for _, declared := range contracts.ProtocolFacesForPresetDomain(preset, contracts.DomainChat) {
		if declared.Code == face {
			return true
		}
	}
	return false
}

// savedDraftProtocolMismatch 是 saved 草稿协议不一致的统一 400（与
// savedAccountDraftTestSnapshotAsync 文案同源）。
func savedDraftProtocolMismatch() error {
	return &ValidationError{Message: "账户测试草稿与当前账户协议不一致"}
}

// savedAccountDraftTestSnapshot mirrors savedAccountDraftTestSnapshotAsync:
// the consistency gates, the provider/profile/group preparation chain and the
// stateTargetAccountId stamp.
func (s *Store) savedAccountDraftTestSnapshot(ctx context.Context, view *AccountForTestView, input *TestDraftAccountInput, access AccessScope) (*TestDraftSnapshot, error) {
	ctx = ensureCtx(ctx)
	account := view.item
	if account.AccessType == "authorized" {
		return nil, &ValidationError{Message: "授权账户测试不支持使用未保存表单配置"}
	}
	if input.ProviderCode != account.DriverCode {
		return nil, &ValidationError{Message: "账户测试草稿与当前账户不一致"}
	}
	draftInput := *input
	input = &draftInput
	// saved 草稿以账户行 capability_domain 为权威（域创建时确定、不可更改 D3）：
	// 编辑态表单域与账户行同源，覆写保证 prepare 链按行值落域——saved 账户的
	// 测试方式与连接测试口径不依赖入参。
	input.CapabilityDomain = account.CapabilityDomain

	accountDomain := strings.ToLower(strings.TrimSpace(account.CapabilityDomain))
	accountFace := strings.ToLower(strings.TrimSpace(account.ProtocolFace))
	accountFamily := strings.ToLower(strings.TrimSpace(account.ProtocolFamily))
	submittedFamily := strings.ToLower(strings.TrimSpace(input.ProtocolFamily))
	submittedFace := strings.ToLower(strings.TrimSpace(input.ProtocolFace))
	submittedTestProtocol := strings.ToLower(strings.TrimSpace(input.TestProtocol))

	if accountDomain != "" && accountDomain != contracts.DomainChat {
		// 非对话五域不支持协议编辑与多协议键（协议 = 域名，不可更换）：保持严格口径。
		if input.Protocols != nil || submittedTestProtocol != "" ||
			(submittedFamily != "" && submittedFamily != accountFamily) {
			return nil, savedDraftProtocolMismatch()
		}
		if accountFace != "" {
			if submittedFace != "" && submittedFace != accountFace {
				return nil, savedDraftProtocolMismatch()
			}
			input.ProtocolFace = accountFace
		} else if submittedFace != "" && submittedFace != accountDomain {
			return nil, savedDraftProtocolMismatch()
		}
	} else {
		// 对话域编辑态草稿协议校验（与 patch.go:1197-1231 严格同源）：
		//   - generic 通用账户允许任意合法 chat 面（含跨协议族切换）；
		//   - 十家真实厂商只允许当前账户所属 preset 声明面内切换，禁止跨协议族/跨 preset。
		normalizedProtocols, targetFace, err := resolveDraftChatProtocolTarget(input)
		if err != nil {
			return nil, err
		}
		if targetFace == "" {
			targetFace = accountFace
		}
		if targetFace != "" {
			targetFamily := contracts.ProtocolFamilyForFace(targetFace)
			if targetFamily == "" {
				return nil, savedDraftProtocolMismatch()
			}
			if submittedFamily != "" && submittedFamily != targetFamily {
				return nil, savedDraftProtocolMismatch()
			}
			if !strings.EqualFold(account.DriverCode, contracts.VendorGeneric) {
				resolvedAccountFamily := accountFamily
				if resolvedAccountFamily == "" && accountFace != "" {
					resolvedAccountFamily = contracts.ProtocolFamilyForFace(accountFace)
				}
				if resolvedAccountFamily == "" {
					resolvedAccountFamily, err = resolveProtocolFamily(account.DriverCode, contracts.DomainChat, "")
					if err != nil {
						return nil, savedDraftProtocolMismatch()
					}
				}
				if targetFamily != resolvedAccountFamily {
					return nil, savedDraftProtocolMismatch()
				}
				preset, ok := contracts.PresetForDriverDomainFamily(account.DriverCode, contracts.DomainChat, resolvedAccountFamily)
				if !ok || !isDeclaredChatProtocolFace(preset, targetFace) {
					return nil, savedDraftProtocolMismatch()
				}
				for _, face := range normalizedProtocols {
					if contracts.ProtocolFamilyForFace(face) != resolvedAccountFamily || !isDeclaredChatProtocolFace(preset, face) {
						return nil, savedDraftProtocolMismatch()
					}
				}
			}
			input.ProtocolFace = targetFace
			input.ProtocolFamily = targetFamily
			input.Protocols = normalizedProtocols
			input.TestProtocol = targetFace
			// 清空可能滞后的旧 connectionPresetCode，避免跨族切换时老 preset 干扰解析。
			input.ConnectionPresetCode = ""
		} else if !strings.EqualFold(account.DriverCode, contracts.VendorGeneric) {
			if submittedFamily != "" && accountFamily != "" && submittedFamily != accountFamily {
				return nil, savedDraftProtocolMismatch()
			}
		}
	}
	draft, err := s.prepareAccountDraftTestSnapshotWithOwner(ctx, input, access, account.ID, account.OwnerSystemAccountID)
	if err != nil {
		return nil, err
	}
	// profile 行已随目标 schema 退役（§9.3）：草稿协议档案不再来自入参，旧的
	// 「账户测试草稿与当前账户协议档案不一致」pin 比对随 profile 维度一并拆除
	// ——saved 草稿的一致性契约由上方 providerCode 相等断言与协议一致性断言承载。
	// owner 已在 prepare 内按账户归属覆盖（含 images_json 目录证据），此处只
	// 保留 stateTargetAccountId 戳记。
	stateTarget := account.ID
	draft.StateTargetAccountID = &stateTarget
	return draft, nil
}

type draftTestGroupReference struct {
	id             string
	ownerAccountID string
	name           string
}

// prepareAccountDraftTestSnapshot mirrors
// prepareAccountDraftTestSnapshotResolvedAsync (message copy verbatim).
func (s *Store) prepareAccountDraftTestSnapshot(ctx context.Context, input *TestDraftAccountInput, access AccessScope, draftAccountID string) (*TestDraftSnapshot, error) {
	return s.prepareAccountDraftTestSnapshotWithOwner(ctx, input, access, draftAccountID, "")
}

// draftTestConnectionBaseURL 把通用中转草稿的站点根派生为协议族版本根：
// 草稿表单与保存链共用站点根，探针 URL 直拼连接模板，必须与连接行一致。
// 厂商账户或派生参数非法时原样返回，由 resolveCreateConnection 给出标准 400。
func draftTestConnectionBaseURL(domain, providerCode, protocolFamily, protocolFace, baseURL string) string {
	if !strings.EqualFold(strings.TrimSpace(providerCode), contracts.VendorGeneric) || strings.TrimSpace(baseURL) == "" {
		return baseURL
	}
	family := strings.ToLower(strings.TrimSpace(protocolFamily))
	if domain == contracts.DomainChat {
		if face := strings.ToLower(strings.TrimSpace(protocolFace)); face != "" {
			family = contracts.ProtocolFamilyForFace(face)
		}
	}
	resolvedFamily, err := resolveProtocolFamily(providerCode, domain, family)
	if err != nil {
		return baseURL
	}
	siteRoot, err := normalizeGenericSiteRoot(baseURL)
	if err != nil {
		return baseURL
	}
	return deriveGenericConnectionBaseURL(siteRoot, resolvedFamily)
}

// prepareAccountDraftTestSnapshotWithOwner 是 prepare 链的实际实现：owner 默认
// 按 group 归属三级回落；ownerOverride 非空时以其为权威（已保存账户草稿用
// 账户归属覆盖 group 主，保证 images_json 目录证据也按账户 owner 解析）。
func (s *Store) prepareAccountDraftTestSnapshotWithOwner(ctx context.Context, input *TestDraftAccountInput, access AccessScope, draftAccountID, ownerOverride string) (*TestDraftSnapshot, error) {
	draftInput := *input
	input = &draftInput
	// Group summary (findGroupSummary): the caller must see the group（组无
	// provider 维度，设计 §8：owner 可见 + enabled 已足够）。
	group, err := s.findDraftTestGroup(ctx, access, input.GroupID)
	if err != nil {
		return nil, err
	}
	if group == nil {
		return nil, &ValidationError{Message: "账户分组无效"}
	}
	// profile 行已随目标 schema 退役（§9.3）：草稿链按协议族 + 能力域解析
	// registry 唯一 preset（端点形态自动派生），provider 归属校验改为 vendors
	// 表存在性（assertVendorEnabled，§2.1）。
	if err := s.assertVendorEnabled(ctx, s.db, input.ProviderCode); err != nil {
		return nil, err
	}
	ownerSystemAccountID := group.ownerAccountID
	if ownerSystemAccountID == "" {
		ownerSystemAccountID = access.FilterID
	}
	if ownerSystemAccountID == "" {
		ownerSystemAccountID = access.ViewerID
	}
	if override := strings.TrimSpace(ownerOverride); override != "" {
		ownerSystemAccountID = override
	}
	if ownerSystemAccountID == "" {
		return nil, &ValidationError{Message: "账户分组缺少归属用户，无法测试"}
	}

	// 草稿能力域通道（五域退役修订，AI账户上游接口能力设计 §3/§5）：入参域
	// 空/词表外按 chat 缺省（列 DEFAULT 'chat' 同义）。
	draftDomain := capabilitydomain.DomainChat
	if trimmed := strings.TrimSpace(input.CapabilityDomain); trimmed != "" {
		if domain := capabilitydomain.Domain(strings.ToLower(trimmed)); domain.Valid() {
			draftDomain = domain
		}
	}
	// 统一归一 chat 域可选多协议字段（protocols + testProtocol），保证
	// POST /test-draft、POST /test-draft-options 与已保存账户编辑草稿走同一规则。
	if draftDomain == capabilitydomain.DomainChat {
		normalizedProtocols, targetFace, err := resolveDraftChatProtocolTarget(input)
		if err != nil {
			return nil, err
		}
		if targetFace != "" {
			input.ProtocolFace = targetFace
			if targetFamily := contracts.ProtocolFamilyForFace(targetFace); targetFamily != "" {
				explicitFamily := strings.ToLower(strings.TrimSpace(input.ProtocolFamily))
				if explicitFamily == "" {
					input.ProtocolFamily = targetFamily
				} else if explicitFamily != targetFamily {
					return nil, &ValidationError{Message: "协议无效"}
				}
			}
		}
		// 非 generic 厂商提交多协议集合时，集合内全部面必须同协议族且均属于
		// 该 preset 声明面（与 resolveCreateConnections 保持一致）。
		if len(normalizedProtocols) > 0 && !strings.EqualFold(strings.TrimSpace(input.ProviderCode), contracts.VendorGeneric) {
			targetFamily := contracts.ProtocolFamilyForFace(targetFace)
			for _, face := range normalizedProtocols {
				if contracts.ProtocolFamilyForFace(face) != targetFamily {
					return nil, &ValidationError{Message: "当前供应商不支持跨协议族多协议"}
				}
			}
			if preset, ok := contracts.PresetForDriverDomainFamily(input.ProviderCode, contracts.DomainChat, targetFamily); ok {
				for _, face := range normalizedProtocols {
					if !isDeclaredChatProtocolFace(preset, face) {
						return nil, &ValidationError{Message: "协议无效"}
					}
				}
			}
		}
	} else if input.Protocols != nil || strings.TrimSpace(input.TestProtocol) != "" {
		return nil, &ValidationError{Message: "协议无效"}
	}
	// 唯一连接：protocolFace（测试协议）/ protocolFamily + domain 解析 preset；旧
	// connectionPresetCode 仍可接收（转 family 后走同一解析）。草稿面缺省时与
	// 创建链同规则取 preset 首个声明面；显式面不在词表或不属于该 preset 统一
	// 400「协议无效」。Base URL 缺省取 preset 默认值，端点形态由 preset 自动派生。
	if input.ProtocolFamily == "" {
		if preset := strings.TrimSpace(input.ConnectionPresetCode); preset != "" {
			if family, ok := contracts.ProtocolFamilyForPreset(preset); ok {
				input.ProtocolFamily = family
			}
		}
	}
	// 草稿测试的连接地址：通用中转账户的表单 Base URL 是站点根，探针必须
	// 打到按协议族派生的版本根（与创建/PATCH 写面同源）。厂商账户的 Base URL
	// 本身就是版本根，保持原样。
	rawBaseURL := input.BaseURL
	if strings.TrimSpace(rawBaseURL) == "" && strings.EqualFold(strings.TrimSpace(input.ProviderCode), contracts.VendorGeneric) && input.Credentials != nil {
		if credBaseURL, ok := input.Credentials["base_url"].(string); ok && strings.TrimSpace(credBaseURL) != "" {
			rawBaseURL = strings.TrimSpace(credBaseURL)
		}
	}
	draftBaseURL := draftTestConnectionBaseURL(string(draftDomain), input.ProviderCode, input.ProtocolFamily, input.ProtocolFace, rawBaseURL)
	connection, err := resolveCreateConnection(string(draftDomain), input.ProviderCode, input.ProtocolFamily, input.ProtocolFace, draftBaseURL)
	if err != nil {
		return nil, err
	}
	protocol := deriveConnectionProtocolContext([]resolvedConnection{connection})
	// 与保存账户测试、J1 后台探针及 /v1 派发对齐，草稿路径不再自动派生已退役的
	// codex_responses B 形态；不可设为空串，因 manualtest/draft.go 校验允许值为
	// openai_standard|codex_responses。
	clientCompatibility := "openai_standard"
	credentialsInput := Credentials{}
	if input.Credentials != nil {
		credentialsInput = input.Credentials
	}
	// 端点形态自动派生：chat 域按 registry 允许集播种，五域剥离声明键；
	// base_url 与账户唯一连接同源。
	seeded := Credentials{}
	for key, value := range credentialsInput {
		seeded[key] = value
	}
	if accountscore.EndpointModesDeclarationRetired(string(draftDomain)) {
		delete(seeded, "supported_endpoint_modes")
	} else {
		seeded["supported_endpoint_modes"] = anyStrings(connection.modes)
	}
	if connection.baseURL != "" {
		seeded["base_url"] = connection.baseURL
	}
	credentials, err := NormalizeAccountCredentialsForWrite(seeded, &EndpointModeDefaultContext{
		ProviderCode:     input.ProviderCode,
		Preset:           connection.preset,
		CapabilityDomain: string(draftDomain),
	})
	if err != nil {
		return nil, err
	}

	var schedule any
	if input.AvailabilitySchedule != nil {
		normalized, err := NormalizeSchedule(input.AvailabilitySchedule)
		if err != nil {
			return nil, err
		}
		schedule = normalized
	} // Supported models: explicit list（创建链同契约：providers 缺省目录列已
	// 随表退役，无 vendor 默认回落）。
	supportedModels := normalizeDraftTextList(input.SupportedModels)
	if err := assertSupportedModelsRequired(supportedModels); err != nil {
		return nil, err
	}
	// 连接测试草稿（媒体域与只声明输入型形态的 chat 账户）不要求检查模型/
	// 形态：模型取首个支持模型，形态交给 resolveHealthCheckEndpointMode 按
	// 最终声明集落默认值。模型测试草稿仍要求显式三件套。
	enabledModes := supportedEndpointModesFromCredentials(credentials)
	// 五域退役修订：入参域为退役五域时草稿域直接取入参——五域凭据不落声明
	// 键（enabledModes 恒空），从播种结果反推恒 chat 是断链根因（五域草稿被
	// 误判模型测试后撞「检查模型不能为空」400）；chat（含空串缺省）保持既有
	// 从凭据声明集推导的语义。
	draftDomainResolved := draftDomain
	if draftDomainResolved == capabilitydomain.DomainChat {
		draftDomainResolved = capabilitydomain.DeriveDomain(enabledModes)
	}
	connectionTest := capabilitydomain.TestKindForAccount(string(draftDomainResolved), enabledModes) == capabilitydomain.TestKindConnection
	healthCheckModel := strings.TrimSpace(input.HealthCheckModel)
	if healthCheckModel == "" {
		if !connectionTest {
			return nil, &ValidationError{Message: "账户检查模型不能为空"}
		}
		// 连接测试草稿不要求检查模型，但探测请求仍需要一个具体模型名；
		// prefix 项是匹配模式不是具体模型，派生时跳过（与保存账户路径
		// resolveCreateHealthCheckTrio 同口径）。纯通配草稿没有 exact 锚点，
		// 与 §5.3 保存契约一致直接拒绝，避免把 `foo-*` 发给上游。
		if exact := accountstest.ExactSupportedModelNames(supportedModels); len(exact) > 0 {
			healthCheckModel = exact[0]
		}
		if healthCheckModel == "" {
			return nil, &ValidationError{Message: "账户支持模型必须至少包含一个精确（exact）模型作为检查模型锚点，纯通配集合不允许保存"}
		}
	}
	if healthCheckModel != "" && !containsString(supportedModels, healthCheckModel) {
		return nil, &ValidationError{Message: "账户检查模型必须属于账户支持模型"}
	}
	if strings.Contains(healthCheckModel, "*") {
		// 草稿信封只携带支持项名字，prefix 项以末尾单星表达；检查模型必须
		// 是具体名（与保存链禁止通配项同口径），否则连接/模型探测会把模式
		// 字面量发给上游。
		return nil, &ValidationError{Message: "账户检查模型必须是具体模型，不能使用 prefix 通配项"}
	}
	// resolveHealthCheckEndpointMode（images 证据仅模型测试需要，见下）.
	var endpointModeValue *string
	if mode := strings.TrimSpace(input.HealthCheckEndpointMode); mode != "" {
		endpointModeValue = &mode
	} else if !connectionTest {
		return nil, &ValidationError{Message: "账户健康检查请求形态不能为空"}
	}
	// 显式健康检查形态的成员校验集：chat 入参域按凭据声明集（既有语义，含
	// 空串缺省经播种推导的分支）；入参为退役五域时声明集剥键恒空，改用域
	// lane 探测形态集（五域 lane 的权威用途即健康检查默认形态与探测规格
	// 选型），词表外值仍然拒绝。
	modeVocabulary := enabledModes
	if draftDomain != capabilitydomain.DomainChat {
		modeVocabulary = capabilitydomain.LaneModesForDomain(draftDomain)
	}
	var modelSupportsImages *bool
	if endpointModeValue != nil && *endpointModeValue == "images_json" {
		if connectionTest {
			// 连接测试不调用模型（AI账户检查模型与人工测试设计 §5/§14）：显式
			// images_json 只作为图像域 lane 的连通性落库形态，按域 lane 词表
			// 校验，不再要求检查模型命中目录 images 协议——目录是字典不是门禁，
			// 账户声明的目录外图像模型同样必须能发起连接测试。
			if !containsString(modeVocabulary, "images_json") {
				return nil, &ValidationError{Message: "账户健康检查请求形态 images_json 未启用"}
			}
			supported := true
			modelSupportsImages = &supported
		} else {
			item, err := s.findTestCatalogItem(ctx, input.ProviderCode, healthCheckModel)
			if err != nil {
				return nil, err
			}
			supported := item != nil && containsString(item.SupportedAPIProtocols, "images")
			modelSupportsImages = &supported
		}
	}
	// 退役五域连接草稿省略形态：直接落域常量默认（与前端
	// defaultHealthCheckEndpointModeForCapabilityDomain 同值）——声明集派生
	// 不再适用（凭据不落声明键，空集派生恒报「无可用请求形态」），也不进
	// images_json 证据分支（连接测试不做模型能力校验）。显式提交的形态仍走
	// resolveHealthCheckEndpointMode：连接测试按域 lane 词表校验 images_json，
	// 模型测试才要求目录 images 证据。
	healthCheckEndpointMode := ""
	if endpointModeValue != nil || draftDomain == capabilitydomain.DomainChat {
		healthCheckEndpointMode, err = resolveHealthCheckEndpointMode(endpointModeValue, input.ProviderCode, protocol.profileID, modeVocabulary, modelSupportsImages)
		if err != nil {
			return nil, err
		}
	} else {
		healthCheckEndpointMode = accountscore.DefaultHealthCheckEndpointModeForDomain(string(draftDomain))
	}

	// Model mappings (strict schema + upstream-allowed assert).
	mappings := []ModelMapping{}
	mappings = append(mappings, input.ModelMappings...)
	if err := assertMappingUpstreamsAllowed(mappings, supportedModels); err != nil {
		return nil, err
	}
	// 草稿信封同时保留 v27 目标键与旧 upstream 镜像：worker 新版本按目标键
	// 解析，滚动升级中尚未更新的旧 worker 仍能读到映射（自定义模型与模型映射
	// 设计 §6.1 的目标支持项引用语义不变）。
	for index := range mappings {
		mappings[index] = normalizeModelMappingForWrite(mappings[index])
	}

	// 草稿不再做声明兼容断言（原 assertDraftEndpointModesCompatible /
	// assertEndpointModesCompatible 已随协议单选退役）：草稿 mode 集 =
	// contracts.ProtocolFaceModes(preset, 所选协议)，init 已校验其为该 preset
	// AllowedModes 的子集且必含该协议主形态，断言恒真；其中 OAuth 时代的
	// 「Codex 账户必须启用 Responses Streaming」约束更与单协议矛盾（gpt
	// Chat Completions 账户按定义不含 responses_sse，创建链与 revision 41 均
	// 接受），曾使全部 gpt Chat Completions 草稿测试被误拒。

	draftID := draftAccountID
	if draftID == "" {
		draftID = s.newI("acctdraft")
	}
	concurrencyLimit := 20
	if input.ConcurrencyLimit != nil {
		concurrencyLimit = *input.ConcurrencyLimit
	}
	priority := 0
	if input.Priority != nil {
		priority = *input.Priority
	}
	superPriority := false
	if input.SuperPriorityEnabled != nil {
		superPriority = *input.SuperPriorityEnabled
	}
	fallback := false
	if input.FallbackEnabled != nil {
		fallback = *input.FallbackEnabled
	}
	groupName := group.name
	providerProfileID := protocol.profileID
	protocolCode := protocol.protocolCode
	protocolVersion := protocol.protocolVersion
	availabilityScheduleMap := map[string]any(nil)
	if typed, ok := schedule.(*AvailabilitySchedule); ok && typed != nil {
		availabilityScheduleMap = scheduleToMap(typed)
	}
	scheduleJSON := scheduleToJSONString(schedule)
	accountExpiresAt := input.AccountExpiresAt
	// 代理池草稿测试（代理池设计 §6.1 草稿测试行 / §8.3）：临时选成员、不固
	// 化——不写 account_proxy_leases；本地解析不可用按显式 400 拒绝（fail-
	// closed，不直连）。选定成员写进草稿信封的 TestDraftSnapshot.ProxyProfileID
	// 作为有效成员执行快照参数，由既有测试执行链解析出站 URL；执行侧不感知池。
	// 草稿是诊断，不承诺与保存后出口一致。草稿输入池-only（proxyProfileId 已拒）。
	var proxyProfileID *string
	proxyPoolID := input.ProxyPoolID
	if proxyPoolID != nil && strings.TrimSpace(*proxyPoolID) != "" {
		trimmedPool := strings.TrimSpace(*proxyPoolID)
		memberID, err := s.selectProxyPoolMemberForWrite(ctx, s.db, trimmedPool)
		if err != nil {
			return nil, err
		}
		if memberID == "" {
			return nil, &ValidationError{Message: "代理池当前没有可分配成员，无法执行测试"}
		}
		poolID := trimmedPool
		proxyPoolID = &poolID
		proxyProfileID = &memberID
	} else {
		proxyPoolID = nil
	}
	notes := input.Notes
	connectionPresetCode := connection.preset
	credentialsMap := map[string]any{}
	for key, value := range credentials {
		credentialsMap[key] = value
	}
	return &TestDraftSnapshot{
		ID:                        draftID,
		OwnerSystemAccountID:      ownerSystemAccountID,
		GroupID:                   input.GroupID,
		GroupName:                 &groupName,
		ProviderCode:              input.ProviderCode,
		ProviderProtocolProfileID: &providerProfileID,
		ConnectionPresetCode:      nullableTrimmedString(connectionPresetCode),
		ProtocolCode:              &protocolCode,
		ProtocolVersion:           &protocolVersion,
		Name:                      input.Name,
		Credentials:               credentialsMap,
		ConcurrencyLimit:          concurrencyLimit,
		Priority:                  priority,
		SuperPriorityEnabled:      superPriority,
		FallbackEnabled:           fallback,
		ClientCompatibility:       clientCompatibility,
		SupportedModels:           supportedModels,
		HealthCheckModel:          healthCheckModel,
		HealthCheckEndpointMode:   healthCheckEndpointMode,
		// 能力域随快照出站（五域退役修订）：test-draft-options 与草稿测试的
		// testKind 按域判定；执行侧 worker 投影不消费该键（宽松解析忽略未知
		// 字段），旧快照无此键走 modes 反推既有语义。
		CapabilityDomain:         string(draftDomainResolved),
		ModelMappings:            mappings,
		ProxyProfileID:           proxyProfileID,
		ProxyPoolID:              proxyPoolID,
		AccountExpiresAt:         accountExpiresAt,
		AvailabilitySchedule:     availabilityScheduleMap,
		AvailabilityScheduleJSON: scheduleJSON,
		Notes:                    notes,
	}, nil
}

// findDraftTestGroup mirrors the findGroupSummary visibility gate for the
// draft path (owner or admin; the authorized-group grant surface is owned by
// the groups slice and stays out of this port).
func (s *Store) findDraftTestGroup(ctx context.Context, access AccessScope, groupID string) (*draftTestGroupReference, error) {
	normalized := strings.TrimSpace(groupID)
	if normalized == "" {
		return nil, nil
	}
	var row struct {
		id              string
		systemAccountID string
		name            string
		enabled         int
	}
	err := s.db.QueryRowContext(ctx, s.bind(`SELECT id, system_account_id, name, enabled
		FROM `+s.table("groups")+` WHERE id = ? LIMIT 1`), normalized).Scan(
		&row.id, &row.systemAccountID, &row.name, &row.enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if row.enabled != 1 {
		return nil, nil
	}
	if !access.CanAccessAll() && row.systemAccountID != access.ViewerID {
		return nil, nil
	}
	return &draftTestGroupReference{
		id:             row.id,
		ownerAccountID: row.systemAccountID,
		name:           row.name,
	}, nil
}

func credentialTextPresent(value any) bool {
	text, ok := value.(string)
	return ok && strings.TrimSpace(text) != ""
}

func normalizeDraftTextList(values []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, value := range values {
		text := strings.TrimSpace(value)
		if text == "" || seen[text] {
			continue
		}
		seen[text] = true
		out = append(out, text)
	}
	return out
}

// scheduleToMap renders the normalized schedule as the draft JSON map.
func scheduleToMap(schedule *AvailabilitySchedule) map[string]any {
	if schedule == nil {
		return nil
	}
	raw, err := json.Marshal(schedule)
	if err != nil {
		return nil
	}
	var out map[string]any
	if json.Unmarshal(raw, &out) != nil {
		return nil
	}
	return out
}

// scheduleToJSONString mirrors accountAvailabilityScheduleJson.
func scheduleToJSONString(schedule any) *string {
	typed, ok := schedule.(*AvailabilitySchedule)
	if !ok || typed == nil {
		return nil
	}
	raw, err := json.Marshal(typed)
	if err != nil {
		return nil
	}
	text := string(raw)
	return &text
}
