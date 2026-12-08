package manualtest

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcrypto"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountprobe"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountquality"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/proberepo"
)

const testSecret = "0123456789abcdef0123456789abcdef"

// stubCandidateSource 满足 accountprobe.NewService 的必填依赖；draft 路径
// 视图由执行器直接组装，不触达该来源。
type stubCandidateSource struct{}

func (stubCandidateSource) LoadProbeView(context.Context, accountquality.ProbeRequest) (*accountprobe.View, error) {
	return nil, nil
}

type fakeSavedSource struct {
	account   *proberepo.AccountForTestView
	candidate *proberepo.CandidateAccount
}

func (f *fakeSavedSource) LoadAccountForTest(context.Context, string) (*proberepo.AccountForTestView, error) {
	return f.account, nil
}

func (f *fakeSavedSource) LoadAccountForGroup(context.Context, string, string, string) (*proberepo.CandidateAccount, error) {
	return f.candidate, nil
}

// newTestExecutor 构建执行器：分级超时压缩为毫秒级（结构不变：3 阶段仅
// 真实上游尝试后超时晋级），以便取消/失败路径快速收敛。
func newTestExecutor(t *testing.T, saved SavedAccountSource) *Executor {
	t.Helper()
	probe, err := accountprobe.NewService(accountprobe.Options{
		Source:        stubCandidateSource{},
		Client:        &http.Client{},
		Secret:        testSecret,
		RetryTimeouts: []time.Duration{40 * time.Millisecond, 60 * time.Millisecond, 80 * time.Millisecond},
	})
	if err != nil {
		t.Fatal(err)
	}
	executor, err := NewExecutor(ExecutorOptions{
		Probe:         probe,
		SavedAccounts: saved,
		Secret:        testSecret,
	})
	if err != nil {
		t.Fatal(err)
	}
	return executor
}

func draftEnvelope(t *testing.T, credentials map[string]any) string {
	t.Helper()
	draft := DraftSnapshot{
		ID:                        "acct-draft-1",
		OwnerSystemAccountID:      "sys-1",
		GroupID:                   "grp-1",
		ProviderCode:              "gpt",
		ProviderProtocolProfileID: "profile_gpt_openai_v1",
		ProtocolCode:              "openai",
		ProtocolVersion:           "v1",
		Name:                      "草稿账户",
		Credentials:               credentials,
		ClientCompatibility:       "openai_standard",
		SupportedModels:           []string{"gpt-test"},
		HealthCheckModel:          "gpt-test",
		HealthCheckEndpointMode:   "chat_json",
	}
	return encryptDraft(t, &draft)
}

func encryptDraft(t *testing.T, draft *DraftSnapshot) string {
	t.Helper()
	envelope, err := accountcrypto.EncryptJSON(testSecret, draft)
	if err != nil {
		t.Fatal(err)
	}
	return envelope
}

func manualTestTask(envelope string) accounttest.ManualTestTaskRecord {
	startedAt := "2030-01-01T00:00:00.000Z"
	return accounttest.ManualTestTaskRecord{
		ID:                    "task-1",
		AccountID:             "acc-1",
		Model:                 "gpt-test",
		TestEndpointMode:      "chat_json",
		Diagnostics:           "full",
		StartedAt:             &startedAt,
		DraftAccountEncrypted: envelope,
	}
}

func chatUpstream(t *testing.T, statusCode int, body string, requests *[][]string, hold *chan struct{}) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests != nil {
			*requests = append(*requests, []string{r.URL.Path, r.Header.Get("authorization")})
		}
		rawBody, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(rawBody)))
		if hold != nil {
			// 取消路径专用：挂住响应直到测试显式释放（不依赖服务端
			// r.Context().Done() 的断连感知；客户端取消由 attempt 超时与
			// ctx 取消覆盖）。
			select {
			case <-r.Context().Done():
			case <-*hold:
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(statusCode)
		_, _ = w.Write([]byte(strings.ReplaceAll(body, "juhe", challengeAnswerFromBody(rawBody))))
	}))
	t.Cleanup(server.Close)
	if hold != nil {
		// Cleanup LIFO：先释放 hold（handler 返回），再 Server.Close。
		t.Cleanup(func() {
			close(*hold)
		})
	}
	return server
}

func chatSuccessBody() string {
	return `{"choices":[{"finish_reason":"stop","message":{"content":"juhe"}}]}`
}

// challengeAnswerFromBody 解析探针请求里的随机算术挑战（"请计算 A+B，只回复
// 数字"）并返回十进制答案：2026-10-15 起探针挑战逐请求随机（protocol.go），
// mock 上游必须回显本次请求期望的数字，固定 "juhe" 报文不再能通过验证。
func challengeAnswerFromBody(raw []byte) string {
	body := string(raw)
	marker := "请计算 "
	start := strings.Index(body, marker)
	if start < 0 {
		return "juhe"
	}
	rest := body[start+len(marker):]
	plus := strings.Index(rest, "+")
	end := strings.Index(rest, "，")
	if plus < 0 || end < 0 || plus > end {
		return "juhe"
	}
	left, leftErr := strconv.Atoi(strings.TrimSpace(rest[:plus]))
	right, rightErr := strconv.Atoi(strings.TrimSpace(rest[plus+1 : end]))
	if leftErr != nil || rightErr != nil {
		return "juhe"
	}
	return strconv.Itoa(left + right)
}

// 快乐路径：draft 解密 → chat_json 诊断 → 成功信封（result_json 形状对照
// Node AccountTestResult）。
func TestExecutorDraftSuccessWritesEnvelope(t *testing.T) {
	var requests [][]string
	server := chatUpstream(t, http.StatusOK, chatSuccessBody(), &requests, nil)
	executor := newTestExecutor(t, nil)
	task := manualTestTask(draftEnvelope(t, map[string]any{
		"api_key":                  "sk-test-123456",
		"base_url":                 server.URL + "/v1",
		"supported_endpoint_modes": []any{"chat_json"},
	}))
	var progress []string
	result, err := executor.Execute(context.Background(), task, func(message string) {
		progress = append(progress, message)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Success {
		t.Fatalf("应成功: %+v", result)
	}
	if result.Message != "OpenAI Chat Completions 测试通过" {
		t.Fatalf("message = %q", result.Message)
	}
	if len(progress) != 1 || progress[0] != "真实请求测试中：本次诊断最长等待 90s" {
		t.Fatalf("进度消息 = %v", progress)
	}
	if len(requests) != 1 || requests[0][0] != "/v1/chat/completions" {
		t.Fatalf("上游请求 = %v", requests)
	}
	if requests[0][1] != "Bearer sk-test-123456" {
		t.Fatalf("认证头 = %q", requests[0][1])
	}
	var envelope map[string]any
	if err := json.Unmarshal([]byte(result.ResultJSON), &envelope); err != nil {
		t.Fatalf("result_json 不是 JSON: %v", err)
	}
	if envelope["accountId"] != "acct-draft-1" || envelope["accountName"] != "草稿账户" ||
		envelope["providerCode"] != "gpt" || envelope["protocolCode"] != "openai" ||
		envelope["providerProtocolProfileId"] != "profile_gpt_openai_v1" ||
		envelope["success"] != true ||
		envelope["model"] != "gpt-test" || envelope["testEndpointMode"] != "chat_json" ||
		envelope["accountStatus"] != "active" {
		t.Fatalf("信封字段不符: %v", envelope)
	}
	if _, exists := envelope["type"]; exists {
		t.Fatalf("account_type 维度退场后信封不得再输出 type: %v", envelope)
	}
	if code, ok := envelope["statusCode"].(float64); !ok || int(code) != 200 {
		t.Fatalf("statusCode = %v", envelope["statusCode"])
	}
	if trace, ok := envelope["traceId"].(string); !ok || !strings.HasPrefix(trace, "trace-") {
		t.Fatalf("traceId = %v", envelope["traceId"])
	}
	if _, ok := envelope["durationMs"].(float64); !ok {
		t.Fatalf("durationMs 缺失: %v", envelope)
	}
}

// 草稿账户也会携带 modelMappings。它不能在手动测试时退回存储协议（OpenAI），
// 否则和后台 J1 对同一份草稿的实际供应商选择不一致。hybrid 退役后模型映射
// 只改上游模型名，不再切换协议。
func TestExecutorDraftMappingRewritesUpstreamModel(t *testing.T) {
	var seenPath, seenModel, seenAPIKey, seenAuthorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenAPIKey = r.Header.Get("x-api-key")
		seenAuthorization = r.Header.Get("authorization")
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("body must be JSON: %v", err)
		}
		seenModel, _ = body["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"` + challengeAnswerFromBody(raw) + `"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()

	draft := DraftSnapshot{
		ID: "acct-draft-mapping", OwnerSystemAccountID: "sys-1", GroupID: "grp-1",
		ProviderCode: "gpt", ProviderProtocolProfileID: "profile_gpt_openai_v1",
		ProtocolCode: "openai", ProtocolVersion: "v1", Name: "映射草稿",
		Credentials: map[string]any{
			"api_key": "sk-test-123456", "base_url": server.URL + "/v1",
			"supported_endpoint_modes": []any{"chat_json"},
		},
		ClientCompatibility: "openai_standard", SupportedModels: []string{"client-model"},
		HealthCheckModel: "client-model", HealthCheckEndpointMode: "chat_json",
		ModelMappings: []accountprobe.ModelMapping{{
			SourceModel: "client-model", SourceEndpointFamily: "chat_completions",
			UpstreamModel: "gpt-target", UpstreamEndpointFamily: "chat_completions",
		}},
	}
	envelope := encryptDraft(t, &draft)
	decoded, decodeErr := DecryptDraft(testSecret, envelope)
	if decodeErr != nil || decoded == nil || len(decoded.ModelMappings) != 1 {
		t.Fatalf("draft mappings decode=%+v err=%v", decoded, decodeErr)
	}
	task := manualTestTask(envelope)
	task.Model = "client-model"
	result, err := newTestExecutor(t, nil).Execute(context.Background(), task, func(string) {})
	if err != nil || !result.Success {
		t.Fatalf("mapped draft result=%+v err=%v", result, err)
	}
	if seenPath != "/v1/chat/completions" || seenModel != "gpt-target" {
		t.Fatalf("mapped draft request path=%q model=%q", seenPath, seenModel)
	}
	if seenAPIKey != "" || seenAuthorization != "Bearer sk-test-123456" {
		t.Fatalf("mapped draft auth x-api-key=%q authorization=%q", seenAPIKey, seenAuthorization)
	}
}

// TestExecutorDraftV27MappingRewrite 锁定网关 v27 草稿信封（只写
// targetSupportedModel/targetEndpointFamily）经 worker 解析后仍按目标上游发送；
// 修复前 worker 只读旧 upstreamModel 键，整行丢弃。
func TestExecutorDraftV27MappingRewrite(t *testing.T) {
	var seenModel string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("body must be JSON: %v", err)
		}
		seenModel, _ = body["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"` + challengeAnswerFromBody(raw) + `"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()

	record := validDraftRecord()
	record["protocolCode"] = "openai"
	record["protocolVersion"] = "v1"
	record["supportedModels"] = []any{"gpt-test"}
	record["credentials"] = map[string]any{
		"api_key": "sk-test-123456", "base_url": server.URL + "/v1",
		"supported_endpoint_modes": []any{"chat_json"},
	}
	record["modelMappings"] = []any{map[string]any{
		"sourceModel": "gpt-test", "sourceMatchMode": "exact",
		"sourceEndpointFamily": "chat_completions",
		"targetSupportedModel": "gpt-target", "targetEndpointFamily": "chat_completions",
		"enabled": true,
	}}
	draft := normalizeDraftSnapshot(record)
	if draft == nil || len(draft.ModelMappings) != 1 {
		t.Fatalf("v27 draft mappings=%+v", draft)
	}
	envelope := encryptDraft(t, draft)
	task := manualTestTask(envelope)
	task.Model = "gpt-test"
	result, err := newTestExecutor(t, nil).Execute(context.Background(), task, func(string) {})
	if err != nil || !result.Success {
		t.Fatalf("v27 mapped draft result=%+v err=%v", result, err)
	}
	if seenModel != "gpt-target" {
		t.Fatalf("v27 草稿应发送映射目标，实际 model=%q", seenModel)
	}
}

// TestExecutorDraftV27PrefixMappingRewrite 锁定草稿 prefix→prefix 映射的完整
// 执行链：目标前缀按请求后缀替换后发送上游，而不是发送源通配字面量或目标模式。
func TestExecutorDraftV27PrefixMappingRewrite(t *testing.T) {
	var seenModel string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("body must be JSON: %v", err)
		}
		seenModel, _ = body["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"` + challengeAnswerFromBody(raw) + `"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()

	record := validDraftRecord()
	record["protocolCode"] = "openai"
	record["protocolVersion"] = "v1"
	record["supportedModels"] = []any{"gpt-test"}
	record["credentials"] = map[string]any{
		"api_key": "sk-test-123456", "base_url": server.URL + "/v1",
		"supported_endpoint_modes": []any{"chat_json"},
	}
	record["modelMappings"] = []any{map[string]any{
		"sourceModel": "alias-*", "sourceMatchMode": "prefix",
		"sourceEndpointFamily": "chat_completions",
		"targetSupportedModel": "target-*", "targetEndpointFamily": "chat_completions",
		"enabled": true,
	}}
	draft := normalizeDraftSnapshot(record)
	if draft == nil || len(draft.ModelMappings) != 1 {
		t.Fatalf("v27 prefix draft mappings=%+v", draft)
	}
	task := manualTestTask(encryptDraft(t, draft))
	task.Model = "alias-video"
	result, err := newTestExecutor(t, nil).Execute(context.Background(), task, func(string) {})
	if err != nil || !result.Success {
		t.Fatalf("v27 prefix mapped draft result=%+v err=%v", result, err)
	}
	if seenModel != "target-video" {
		t.Fatalf("v27 prefix 草稿应发送目标后缀替换结果，实际 model=%q", seenModel)
	}
}

// TestExecutorSavedAccountMappingRewrite 锁定保存账户路径的映射应用：候选
// 账户装载 account_entry_mappings 后，人工测试发送目标上游而不是源名字
// （修复前 proberepo 从未填充 CandidateAccount.ModelMappings）。
func TestExecutorSavedAccountMappingRewrite(t *testing.T) {
	var seenModel string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("body must be JSON: %v", err)
		}
		seenModel, _ = body["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"` + challengeAnswerFromBody(raw) + `"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()

	saved := &fakeSavedSource{
		account: &proberepo.AccountForTestView{
			AccountForTest: accountquality.AccountForTest{
				ID: "acc-saved", Name: "保存账户", Status: "active",
				BoundGroupID: "grp-1", OwnerSystemAccountID: "sys-1",
			},
			ProviderCode:              "gpt",
			ProviderProtocolProfileID: "profile_gpt_openai_v1",
			ProtocolVersion:           "v1",
			HealthCheckModel:          "gpt-test",
			HealthCheckEndpointMode:   "chat_json",
			SupportedModels:           []string{"gpt-test"},
			Credentials:               map[string]any{"api_key": "sk-saved"},
		},
		candidate: &proberepo.CandidateAccount{
			OpenAIAccountCandidate: accountquality.OpenAIAccountCandidate{
				ID: "acc-saved", Name: "保存账户", Status: "active",
			},
			ProviderCode:    "gpt",
			ProtocolCode:    "openai",
			ProtocolVersion: "v1",
			BaseURL:         server.URL + "/v1",
			Credentials:     map[string]any{"api_key": "sk-saved"},
			SelectedAPIKey:  "sk-saved",
			APIKeyEntries: []proberepo.KeyEntry{
				{Key: "sk-saved", Fingerprint: "fp", Index: 0},
			},
			ModelMappings: []accountprobe.ModelMapping{{
				SourceModel: "gpt-test", SourceMatchMode: accountprobe.MappingMatchModeExact,
				SourceEndpointFamily: "chat_completions",
				UpstreamModel:        "gpt-target", UpstreamEndpointFamily: "chat_completions",
				TargetMatchMode: accountprobe.MappingMatchModeExact,
			}},
		},
	}
	task := manualTestTask("")
	task.ID = "task-saved-mapping"
	task.AccountID = "acc-saved"
	result, err := newTestExecutor(t, saved).Execute(context.Background(), task, func(string) {})
	if err != nil || !result.Success {
		t.Fatalf("saved mapped result=%+v err=%v", result, err)
	}
	if seenModel != "gpt-target" {
		t.Fatalf("保存账户应发送映射目标，实际 model=%q", seenModel)
	}
}

// 诊断失败路径：上游 401 → fail 结果仍带信封（Node complete(failed) 行形状）。
func TestExecutorDraftUpstreamFailureCarriesEnvelope(t *testing.T) {
	server := chatUpstream(t, http.StatusUnauthorized, `{"error":{"message":"Incorrect API key","code":"invalid_api_key"}}`, nil, nil)
	executor := newTestExecutor(t, nil)
	result, err := executor.Execute(context.Background(), manualTestTask(draftEnvelope(t, map[string]any{
		"api_key":                  "sk-bad",
		"base_url":                 server.URL + "/v1",
		"supported_endpoint_modes": []any{"chat_json"},
	})), func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if result.Success {
		t.Fatal("401 不应成功")
	}
	if result.Message == "" {
		t.Fatal("失败消息缺失")
	}
	var envelope map[string]any
	if err := json.Unmarshal([]byte(result.ResultJSON), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope["success"] != false {
		t.Fatalf("信封 success = %v", envelope["success"])
	}
	if envelope["errorCode"] != "invalid_api_key" {
		t.Fatalf("errorCode = %v", envelope["errorCode"])
	}
}

// 解密失败回退：draft 信封损坏 → Node 语义回退保存账户路径 → 账户缺失
// 时按 “账户不存在” fail（无结果信封）。
func TestExecutorDecryptFailureFallsBackToSavedPath(t *testing.T) {
	executor := newTestExecutor(t, &fakeSavedSource{})
	result, err := executor.Execute(context.Background(), manualTestTask("not-a-valid-envelope"), func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if result.Success || result.Message != accountMissingMessage {
		t.Fatalf("应按账户不存在失败: %+v", result)
	}
	if result.ResultJSON != "" {
		t.Fatalf("fail 路径不得携带结果信封: %q", result.ResultJSON)
	}
}

// draft 形状不合法（缺必填字段）→ 同样回退保存账户路径。
func TestExecutorInvalidDraftFallsBackToSavedPath(t *testing.T) {
	executor := newTestExecutor(t, &fakeSavedSource{})
	incomplete := encryptDraft(t, &DraftSnapshot{ID: "acct-draft-1"})
	result, err := executor.Execute(context.Background(), manualTestTask(incomplete), func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if result.Success || result.Message != accountMissingMessage {
		t.Fatalf("应按账户不存在失败: %+v", result)
	}
}

// 协议门禁：非 OpenAI/Anthropic/Gemini 协议草稿 → Node 同文案 fail。
func TestExecutorUnsupportedProtocolFails(t *testing.T) {
	executor := newTestExecutor(t, nil)
	draft := DraftSnapshot{
		ID: "acct-draft-1", OwnerSystemAccountID: "sys-1", GroupID: "grp-1",
		ProviderCode: "coze", ProviderProtocolProfileID: "profile_coze_v1",
		ProtocolCode: "coze", ProtocolVersion: "v1",
		Name:                    "草稿",
		Credentials:             map[string]any{"api_key": "sk-1"},
		ClientCompatibility:     "openai_standard",
		SupportedModels:         []string{"gpt-test"},
		HealthCheckModel:        "gpt-test",
		HealthCheckEndpointMode: "chat_json",
	}
	result, err := executor.Execute(context.Background(), manualTestTask(encryptDraft(t, &draft)), func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if result.Success || result.Message != unsupportedGatewayProtocolTestMessage {
		t.Fatalf("应按协议不支持失败: %+v", result)
	}
}

// 取消路径：上游挂住请求，执行中取消 ctx → Canceled 响应（队列写 cancel）。
func TestExecutorCancelRespondsCanceled(t *testing.T) {
	hold := make(chan struct{})
	server := chatUpstream(t, http.StatusOK, chatSuccessBody(), nil, &hold)
	executor := newTestExecutor(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	result, err := executor.Execute(ctx, manualTestTask(draftEnvelope(t, map[string]any{
		"api_key":                  "sk-test-123456",
		"base_url":                 server.URL + "/v1",
		"supported_endpoint_modes": []any{"chat_json"},
	})), func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Canceled {
		t.Fatalf("应响应取消: %+v", result)
	}
}

type testRoundTripFunc func(*http.Request) (*http.Response, error)

func (f testRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type testOnCloseReadCloser struct {
	io.ReadCloser
	onClose func()
}

func (c *testOnCloseReadCloser) Close() error {
	err := c.ReadCloser.Close()
	if c.onClose != nil {
		c.onClose()
	}
	return err
}

// Key 池路径：双 Key 草稿，首把 401、次把成功 → 池摘要信封与聚合文案。
func TestExecutorPoolSummaryEnvelope(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") == "Bearer sk-key-aaaaaaaa" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"bad","code":"invalid_api_key"}}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		_, _ = w.Write([]byte(strings.ReplaceAll(chatSuccessBody(), "juhe", challengeAnswerFromBody(raw))))
	}))
	t.Cleanup(server.Close)

	// 并发池探针下，确保首把 Key 的 401 响应读完关闭后再放行次把 Key 200，
	// 确定性验证「胜出前完成的失败 Key + 胜出 Key」的 2/2 池摘要信封。
	firstDone := make(chan struct{})
	var once sync.Once
	baseTransport := http.DefaultTransport
	client := &http.Client{
		Transport: testRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.Header.Get("Authorization") == "Bearer sk-key-bbbbbbbb" {
				select {
				case <-firstDone:
				case <-req.Context().Done():
					return nil, req.Context().Err()
				}
			}
			resp, err := baseTransport.RoundTrip(req)
			if err == nil && resp != nil && req.Header.Get("Authorization") == "Bearer sk-key-aaaaaaaa" {
				resp.Body = &testOnCloseReadCloser{
					ReadCloser: resp.Body,
					onClose:    func() { once.Do(func() { close(firstDone) }) },
				}
			}
			return resp, err
		}),
	}
	probe, err := accountprobe.NewService(accountprobe.Options{
		Source:        stubCandidateSource{},
		Client:        client,
		Secret:        testSecret,
		RetryTimeouts: []time.Duration{2 * time.Second},
	})
	if err != nil {
		t.Fatal(err)
	}
	executor, err := NewExecutor(ExecutorOptions{
		Probe:  probe,
		Secret: testSecret,
	})
	if err != nil {
		t.Fatal(err)
	}
	task := manualTestTask(draftEnvelope(t, map[string]any{
		"api_keys":                 []any{"sk-key-aaaaaaaa", "sk-key-bbbbbbbb"},
		"base_url":                 server.URL + "/v1",
		"supported_endpoint_modes": []any{"chat_json"},
	}))
	result, err := executor.Execute(context.Background(), task, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Success {
		t.Fatalf("池内第二把 Key 应胜出: %+v", result)
	}
	if result.Message != "API Key 池测试通过：已测 2/2，1 个 Key 可用，1 个 Key 未通过" {
		t.Fatalf("池文案 = %q", result.Message)
	}
	var envelope struct {
		APIKeyPool *struct {
			Total        int `json:"total"`
			Tested       int `json:"tested"`
			SuccessCount int `json:"successCount"`
			FailedCount  int `json:"failedCount"`
			Results      []struct {
				KeyIndex  int    `json:"keyIndex"`
				KeyPrefix string `json:"keyPrefix"`
				KeySuffix string `json:"keySuffix"`
				Success   bool   `json:"success"`
			} `json:"results"`
		} `json:"apiKeyPool"`
		Success bool `json:"success"`
	}
	if err := json.Unmarshal([]byte(result.ResultJSON), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.APIKeyPool == nil {
		t.Fatal("apiKeyPool 信封缺失")
	}
	pool := envelope.APIKeyPool
	if pool.Total != 2 || pool.Tested != 2 || pool.SuccessCount != 1 || pool.FailedCount != 1 {
		t.Fatalf("池摘要不符: %+v", pool)
	}
	if len(pool.Results) != 2 || pool.Results[0].KeyIndex != 0 || pool.Results[1].KeyIndex != 1 {
		t.Fatalf("池明细 = %+v", pool.Results)
	}
	if pool.Results[0].KeyPrefix != "sk-k" || pool.Results[0].KeySuffix != "aaaa" ||
		pool.Results[1].KeyPrefix != "sk-k" || pool.Results[1].KeySuffix != "bbbb" {
		t.Fatalf("Key 前后缀 = %+v", pool.Results)
	}
}

// 保存账户路径：LoadAccountForTest + LoadAccountForGroup 双查询投影 → 视图诊断。
func TestExecutorSavedAccountPath(t *testing.T) {
	server := chatUpstream(t, http.StatusOK, chatSuccessBody(), nil, nil)
	saved := &fakeSavedSource{
		account: &proberepo.AccountForTestView{
			AccountForTest: accountquality.AccountForTest{
				ID: "acc-saved", Name: "保存账户", Status: "active",
				BoundGroupID: "grp-1", OwnerSystemAccountID: "sys-1",
			},
			ProviderCode:              "gpt",
			ProviderProtocolProfileID: "profile_gpt_openai_v1",
			ProtocolVersion:           "v1",
			HealthCheckModel:          "gpt-test",
			HealthCheckEndpointMode:   "chat_json",
			SupportedModels:           []string{"gpt-test"},
			Credentials: map[string]any{
				"api_key": "sk-saved",
			},
		},
		candidate: &proberepo.CandidateAccount{
			OpenAIAccountCandidate: accountquality.OpenAIAccountCandidate{
				ID:     "acc-saved",
				Name:   "保存账户",
				Status: "active",
			},
			ProviderCode:    "gpt",
			ProtocolCode:    "openai",
			ProtocolVersion: "v1",
			// 供应商解耦：探针上游地址来自候选连接面（凭据 JSON 不再承载 base_url）。
			BaseURL:        server.URL + "/v1",
			Credentials:    map[string]any{"api_key": "sk-saved"},
			SelectedAPIKey: "sk-saved",
			APIKeyEntries: []proberepo.KeyEntry{
				{Key: "sk-saved", Fingerprint: "fp", Index: 0},
			},
		},
	}
	executor := newTestExecutor(t, saved)
	task := manualTestTask("")
	task.ID = "task-saved"
	task.AccountID = "acc-saved"
	result, err := executor.Execute(context.Background(), task, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Success {
		t.Fatalf("保存账户路径应成功: %+v", result)
	}
	var envelope map[string]any
	if err := json.Unmarshal([]byte(result.ResultJSON), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope["accountId"] != "acc-saved" {
		t.Fatalf("accountId = %v", envelope["accountId"])
	}
}

// BUG-0255：人工测试选中供应商目录内、但不在账户 SupportedModels 里的模型
// 时必须照常执行——契约允许验证尚未加入支持列表的模型，只覆写
// HealthCheckModel 的旧路径会撞 resolveTestModel 成员校验直接失败。
func TestExecutorSavedAccountModelOutsideSupportedList(t *testing.T) {
	var seenModel string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("body must be JSON: %v", err)
		}
		seenModel, _ = body["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(strings.ReplaceAll(chatSuccessBody(), "juhe", challengeAnswerFromBody(raw))))
	}))
	defer server.Close()

	saved := &fakeSavedSource{
		account: &proberepo.AccountForTestView{
			AccountForTest: accountquality.AccountForTest{
				ID: "acc-saved", Name: "保存账户", Status: "active",
				BoundGroupID: "grp-1", OwnerSystemAccountID: "sys-1",
			},
			ProviderCode:              "gpt",
			ProviderProtocolProfileID: "profile_gpt_openai_v1",
			ProtocolVersion:           "v1",
			HealthCheckModel:          "gpt-test",
			HealthCheckEndpointMode:   "chat_json",
			SupportedModels:           []string{"gpt-test"},
			Credentials:               map[string]any{"api_key": "sk-saved"},
		},
		candidate: &proberepo.CandidateAccount{
			OpenAIAccountCandidate: accountquality.OpenAIAccountCandidate{
				ID: "acc-saved", Name: "保存账户", Status: "active",
			},
			ProviderCode:    "gpt",
			ProtocolCode:    "openai",
			ProtocolVersion: "v1",
			// 供应商解耦：探针上游地址来自候选连接面（凭据 JSON 不再承载 base_url）。
			BaseURL:        server.URL + "/v1",
			Credentials:    map[string]any{"api_key": "sk-saved"},
			SelectedAPIKey: "sk-saved",
			APIKeyEntries: []proberepo.KeyEntry{
				{Key: "sk-saved", Fingerprint: "fp", Index: 0},
			},
		},
	}
	executor := newTestExecutor(t, saved)
	task := manualTestTask("")
	task.ID = "task-saved-free-model"
	task.AccountID = "acc-saved"
	task.Model = "gpt-catalog-only"
	result, err := executor.Execute(context.Background(), task, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Success {
		t.Fatalf("支持列表外模型应照常测试: %+v", result)
	}
	if seenModel != "gpt-catalog-only" {
		t.Fatalf("上游请求 model = %q，期望 gpt-catalog-only", seenModel)
	}
	var envelope map[string]any
	if err := json.Unmarshal([]byte(result.ResultJSON), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope["model"] != "gpt-catalog-only" {
		t.Fatalf("结果信封 model = %v", envelope["model"])
	}
}

// BUG-0255 草稿路径同语义：编辑弹窗草稿测试选中的目录模型不在草稿
// SupportedModels 内时（§5.1 自由选模型），draftView 只覆写 HealthCheckModel
// 会落回 resolveTestModel 的成员校验直接失败；必须钉住 ProbeModelOverride
// 走显式分支，请求直达上游且请求体 model 为所选值。
func TestExecutorDraftModelOutsideSupportedList(t *testing.T) {
	var seenModel string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("body must be JSON: %v", err)
		}
		seenModel, _ = body["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(strings.ReplaceAll(chatSuccessBody(), "juhe", challengeAnswerFromBody(raw))))
	}))
	defer server.Close()

	draft := DraftSnapshot{
		ID:                        "acct-draft-free",
		OwnerSystemAccountID:      "sys-1",
		GroupID:                   "grp-1",
		ProviderCode:              "gpt",
		ProviderProtocolProfileID: "profile_gpt_openai_v1",
		ProtocolCode:              "openai",
		ProtocolVersion:           "v1",
		Name:                      "草稿账户",
		Credentials: map[string]any{
			"api_key":                  "sk-test-123456",
			"base_url":                 server.URL + "/v1",
			"supported_endpoint_modes": []any{"chat_json"},
		},
		ClientCompatibility:     "openai_standard",
		SupportedModels:         []string{"gpt-test"},
		HealthCheckModel:        "gpt-test",
		HealthCheckEndpointMode: "chat_json",
	}
	task := manualTestTask(encryptDraft(t, &draft))
	task.Model = "gpt-catalog-only"
	result, err := newTestExecutor(t, nil).Execute(context.Background(), task, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Success {
		t.Fatalf("草稿支持列表外模型应照常直达上游: %+v", result)
	}
	if seenModel != "gpt-catalog-only" {
		t.Fatalf("上游请求 model = %q，期望 gpt-catalog-only", seenModel)
	}
	var envelope map[string]any
	if err := json.Unmarshal([]byte(result.ResultJSON), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope["model"] != "gpt-catalog-only" {
		t.Fatalf("结果信封 model = %v", envelope["model"])
	}
}

// TestOverlayRotatedCredentials 已随 OAuth 账户形态退场删除
//（PLAN-20261130T030430596Z）：API Key 凭据即 Key，不存在 token 轮换覆盖。
