package main

// T287 长音频异步任务（audio_job_*）候选能力门：没有长转写 adapter 的账户
// 在候选过滤阶段以 audio_job_adapter_unsupported 剔除（供应商与上游协议面
// 重构设计「通用账户派发」段）。谓词与派发层 chainAudioJobAdapterForAccount
// 同一：只有 qwen / volcengine 注册了长转写 adapter。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	platformmock "github.com/huanminabc/juhe-ai/backend-go-platform/mockupstream"
)

func t287AudioAccount(vendor string, credentialValues map[string]any) gatewaydispatch.AccountCandidate {
	return gatewaydispatch.AccountCandidate{
		ID: "acc_t287_" + vendor, VendorCode: vendor, ProtocolCode: "openai",
		CapabilityDomain: "audio",
		Credentials:      credentialValues,
	}
}

func t287Request(t *testing.T, method, target, body string) *gatewaypreauth.GatewayRequest {
	t.Helper()
	var request *http.Request
	if body != "" {
		request = httptest.NewRequest(method, target, strings.NewReader(body))
	} else {
		request = httptest.NewRequest(method, target, nil)
	}
	return gatewaypreauth.NewGatewayRequest(request)
}

func TestT287AudioJobAdapterMismatchReason(t *testing.T) {
	driver := newChainProviderDriver()
	genericAudio := t287AudioAccount("generic", nil)
	qwenAudio := t287AudioAccount("qwen", nil)
	volcengineAudio := t287AudioAccount("volcengine", map[string]any{"speech_token": "speech-token"})
	gptAudio := t287AudioAccount("gpt", nil)

	cases := []struct {
		name   string
		req    *gatewaypreauth.GatewayRequest
		direct string
		wiring string
	}{
		{
			name:   "generic audio job create rejected",
			req:    t287Request(t, http.MethodPost, "/v1/audio/jobs", `{"model":"paraformer-v2","input_url":"https://oss.example.com/a.mp3"}`),
			direct: gatewaydispatch.AudioJobAdapterSkipReason,
			wiring: gatewaydispatch.AudioJobAdapterSkipReason,
		},
		{
			name:   "generic audio job get rejected",
			req:    t287Request(t, http.MethodGet, "/v1/audio/jobs/audiojob_1", ""),
			direct: gatewaydispatch.AudioJobAdapterSkipReason,
		},
		{
			name:   "generic audio job content rejected",
			req:    t287Request(t, http.MethodGet, "/v1/audio/jobs/audiojob_1/content", ""),
			direct: gatewaydispatch.AudioJobAdapterSkipReason,
		},
		{
			name:   "generic audio job cancel rejected",
			req:    t287Request(t, http.MethodDelete, "/v1/audio/jobs/audiojob_1", ""),
			direct: gatewaydispatch.AudioJobAdapterSkipReason,
		},
		{
			name: "generic speech pass",
			req:  t287Request(t, http.MethodPost, "/v1/audio/speech", `{"model":"tts-1","input":"hi"}`),
		},
		{
			name: "generic video create pass (adapter gate shape only)",
			req:  t287Request(t, http.MethodPost, "/v1/video/generations", `{"model":"veo"}`),
		},
		{
			name:   "nil request pass",
			req:    nil,
			direct: "",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := chainAudioJobAdapterMismatchReason(testCase.req, genericAudio); got != testCase.direct {
				t.Fatalf("chainAudioJobAdapterMismatchReason(generic) = %q, want %q", got, testCase.direct)
			}
			if testCase.wiring != "" {
				if got := driver.gatewayRequestCapabilityMismatchReasonFor(testCase.req, genericAudio, ""); got != testCase.wiring {
					t.Fatalf("gatewayRequestCapabilityMismatchReasonFor(generic) = %q, want %q", got, testCase.wiring)
				}
			}
		})
	}

	// 有长转写 adapter 的厂商（qwen / volcengine）放行；派发层的
	// audioJobCreateRequest 检查继续承接真实构造（本测试不触达）。
	for _, account := range []gatewaydispatch.AccountCandidate{qwenAudio, volcengineAudio} {
		req := t287Request(t, http.MethodPost, "/v1/audio/jobs", "{}")
		if got := chainAudioJobAdapterMismatchReason(req, account); got != "" {
			t.Fatalf("%s audio job create = %q, want 放行", account.VendorCode, got)
		}
		if got := driver.gatewayRequestCapabilityMismatchReasonFor(req, account, ""); got != "" {
			t.Fatalf("%s 候选门 = %q, want 放行", account.VendorCode, got)
		}
	}

	// 无长转写 adapter 的其它厂商音频账户同样剔除（预期行为，不写 generic
	// 专属特判）：gpt 音频账户——派发层同样会以裸错中止整组。
	req := t287Request(t, http.MethodPost, "/v1/audio/jobs", "{}")
	if got := chainAudioJobAdapterMismatchReason(req, gptAudio); got != gatewaydispatch.AudioJobAdapterSkipReason {
		t.Fatalf("gpt 音频账户 audio job create = %q, want %q", got, gatewaydispatch.AudioJobAdapterSkipReason)
	}
}

// seedT287GenericAudioAccount 种一个通用中转音频域账户（vendor_code=generic，
// capability_domain=audio，五域运行时声明投影恒空），并挂到指定分组。
func seedT287GenericAudioAccount(t *testing.T, fixture *chainFixture, id, groupID, baseURL, apiKey string, priority int) {
	t.Helper()
	credentials := map[string]any{"api_key": apiKey, "base_url": baseURL}
	seed := func(query string, args ...any) {
		t.Helper()
		if _, err := fixture.db.Exec(fixtureBind(query), args...); err != nil {
			t.Fatalf("seed generic audio row: %v: %v", query, err)
		}
	}
	seed(`INSERT INTO accounts (id, system_account_id, vendor_code, name, status, schedulable, concurrency_limit, priority, capability_domain, credentials_encrypted, deleted_at)
		VALUES (?, ?, 'generic', ?, 'active', 1, 0, ?, 'audio', ?, NULL)`,
		id, fixture.systemAccount, id, priority, mustEncryptCredentials(t, credentials))
	seed(`INSERT INTO group_accounts (group_id, system_account_id, account_id, enabled, created_at)
		VALUES (?, ?, ?, 1, '2026-10-04T00:00:00.000Z')`, groupID, fixture.systemAccount, id)
	seed(`INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, created_at)
		VALUES (?, ?, 'paraformer-v2', 'exact', '2026-10-04T00:00:00.000Z')`, id, "sup_"+id)
	// generic 五域连接按 OpenAI 兼容单连接（preset generic_openai_v1 / surface
	// openai_v1）；五域 account_endpoint_modes 不参与运行时声明投影，仅承接
	// base_url 事实。
	chainSeedAccountConnectionSurface(t, fixture.db, id, "generic_openai_v1", "openai_v1", baseURL,
		"audio_job_create", "audio_job_get", "audio_job_content", "audio_job_cancel")
}

// TestChainT287AudioJobSkipsAccountWithoutAdapter 同组 generic 音频账户 +
// qwen 长转写账户：generic 优先级更高（修复前会成为首选候选并以裸错中止
// 整组），候选门必须把它剔除并把请求正常路由到 qwen。
func TestChainT287AudioJobSkipsAccountWithoutAdapter(t *testing.T) {
	fixture := newChainFixture(t)
	recorder, _, upstreamURL := newQwenRecordedUpstream(t)
	apiKey := seedMediaQwenASRAccount(t, fixture, "acc_qwen_asr", upstreamURL, "sk-dashscope-asr-a")
	// qwen 让出首选位：generic priority=0、qwen=100（ASC 排序），确保修复前
	// 首个候选恒为无 adapter 的 generic 账户。
	if _, err := fixture.db.Exec(fixtureBind(`UPDATE accounts SET priority = 100 WHERE id = ?`), "acc_qwen_asr"); err != nil {
		t.Fatalf("raise qwen priority: %v", err)
	}
	seedT287GenericAudioAccount(t, fixture, "acc_generic_audio", "group_qwen_asr", upstreamURL, "sk-generic-audio", 0)

	server := httptest.NewServer(composeMediaVideoChain(t, fixture, filepath.Join(t.TempDir(), "spool")))
	defer server.Close()

	job := mediaAudioJobCreate(t, server.URL, apiKey,
		`{"model":"paraformer-v2","input_url":"https://oss.example.com/audio/meeting.mp3"}`,
		map[string]string{"X-Mock-Scenario": string(platformmock.ScenarioMediaQwenASRCreatePending)})
	if job["provider"] != "qwen" {
		t.Fatalf("job provider = %v, want qwen（generic 音频账户必须在候选阶段剔除）: %#v", job["provider"], job)
	}
	records := recorder.snapshot()
	if len(records) != 1 {
		t.Fatalf("上游创建请求计数 = %d, want 1（generic 不得被派发）: %+v", len(records), records)
	}
	if records[0].Authorization != "Bearer sk-dashscope-asr-a" {
		t.Fatalf("上游 Authorization = %q, want qwen 账户 Key（generic 账户 Key 不得出现）", records[0].Authorization)
	}
}

// TestChainT287AudioJobAllCandidatesFiltered 分组只剩 generic 音频账户：
// 候选阶段全部剔除 → 既有能力不匹配终态（503 + 逐账户 reason
// audio_job_adapter_unsupported，文案「当前分组无账户支持请求路径或客户端
// 协议」，与 speech_credentials_missing 同一出口），不再以未预期异常
// 503 upstream_retryable_error 收尾，也不再携带「暂不支持长音频转写」。
func TestChainT287AudioJobAllCandidatesFiltered(t *testing.T) {
	fixture := newChainFixture(t)
	recorder, _, upstreamURL := newQwenRecordedUpstream(t)
	apiKey := seedMediaQwenASRAccount(t, fixture, "acc_qwen_asr", upstreamURL, "sk-dashscope-asr-a")
	// 分组里只留 generic 音频账户：先移除 qwen 的组成员关系。
	if _, err := fixture.db.Exec(fixtureBind(`DELETE FROM group_accounts WHERE account_id = ?`), "acc_qwen_asr"); err != nil {
		t.Fatalf("remove qwen membership: %v", err)
	}
	seedT287GenericAudioAccount(t, fixture, "acc_generic_audio", "group_qwen_asr", upstreamURL, "sk-generic-audio", 0)

	server := httptest.NewServer(composeMediaVideoChain(t, fixture, filepath.Join(t.TempDir(), "spool")))
	defer server.Close()

	response, payload := mediaVideoClientDo(t, server.URL, http.MethodPost, "/v1/audio/jobs", apiKey,
		`{"model":"paraformer-v2","input_url":"https://oss.example.com/audio/meeting.mp3"}`,
		map[string]string{"X-Mock-Scenario": string(platformmock.ScenarioMediaQwenASRCreatePending)})
	if response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", response.StatusCode, payload)
	}
	var envelope struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		t.Fatalf("decode error payload: %v: %s", err, payload)
	}
	if envelope.Error.Code != gatewaydispatch.AudioJobAdapterSkipReason {
		t.Fatalf("错误码 = %q, want %q（实际 message=%q type=%q）",
			envelope.Error.Code, gatewaydispatch.AudioJobAdapterSkipReason, envelope.Error.Message, envelope.Error.Type)
	}
	if envelope.Error.Message != "当前分组无账户支持请求路径或客户端协议" {
		t.Fatalf("错误消息 = %q, want 既有无可用候选文案", envelope.Error.Message)
	}
	if strings.Contains(string(payload), "暂不支持长音频转写") ||
		strings.Contains(envelope.Error.Code, "upstream_retryable_error") {
		t.Fatalf("不应再渲染派发期裸错: %s", payload)
	}
	if records := recorder.snapshot(); len(records) != 0 {
		t.Fatalf("无 adapter 的 generic 账户不得触达上游: %+v", records)
	}
}
