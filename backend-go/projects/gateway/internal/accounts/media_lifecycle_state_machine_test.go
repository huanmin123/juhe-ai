package accounts

// 媒体账户生命周期定案表（R1 状态机恢复闭环）的域守卫覆盖：audio/video 域
// 账户不参与对话健康检查状态机——创建默认 active（显式 disabled 仍 disabled）、
// 编辑连接变化不降级 pending_test、人工恢复（ClearFailureState）error 直达
// active；chat/image 域行为不变（对照臂）。

import (
	"fmt"
	"net/http"
	"testing"
)

// mediaCreatePayload 构造带 capabilityDomain 的创建请求体（gpt 档案四域全
// 支持；status 为空串 = 不携带 status 字段，走缺省哨兵）。B1 断点批（设计
// §8）：连接集合的 endpointModes 与健康检查三件套按域显式提交（连接 modes =
// 域 lane 全集，检查形态 = DefaultHealthCheckEndpointModeForDomain 同值）。
func mediaCreatePayload(name, domain, status string) string {
	modes := map[string][]string{
		"chat":  {"chat_json", "chat_sse"},
		"image": {"images_json"},
		"video": {"video_create", "video_get", "video_content", "video_cancel"},
		"audio": {"audio_speech"},
	}[domain]
	healthMode := map[string]string{
		"chat": "chat_json", "image": "images_json", "video": "video_create", "audio": "audio_speech",
	}[domain]
	body := `{"providerCode":"gpt","name":"` + name +
		`","type":"api_key","capabilityDomain":"` + domain +
		`","credentials":{"api_key":"sk-live-secret-1234567890","base_url":"https://api.openai.com/v1"},` +
		`"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}]` +
		`,"connections":` + b1ConnectionsJSON(modes...) +
		`,"healthCheckConnectionPresetCode":"gpt_openai_v1","healthCheckEndpointMode":"` + healthMode + `","healthCheckModel":"gpt-4o-mini"`
	if status != "" {
		body += `,"status":"` + status + `"`
	}
	return body + `}`
}

// createMediaAccount 走真实创建链建一个指定域账户并返回行 id。
func createMediaAccount(t *testing.T, env *testEnv, name, domain, status string) string {
	t.Helper()
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", mediaCreatePayload(name, domain, status))
	if code != http.StatusCreated {
		t.Fatalf("create %s(%s): %d %v", name, domain, code, payload)
	}
	return dataMap(t, payload)["id"].(string)
}

// TestMediaDomainCreateDefaultsActive：2026-11-21 起媒体域（图像/音频/视频）
// 接入连通性健康检查，缺省创建与 chat 域一致落 pending_test 等待探测（四域
// 统一，媒体生命周期 v7 定案）；显式 active（派生跳过首检 + 可调度）与显式
// disabled 保持。媒体域为连接测试账户，创建不写 J1 快照；chat 域对照保留
// J1 快照。
func TestMediaDomainCreateDefaultsActive(t *testing.T) {
	cases := []struct {
		domain          string
		statusField     string
		wantStatus      string
		wantSchedulable int
		wantNotice      bool
	}{
		{domain: "audio", statusField: "", wantStatus: "pending_test", wantSchedulable: 0, wantNotice: true},
		{domain: "video", statusField: "", wantStatus: "pending_test", wantSchedulable: 0, wantNotice: true},
		{domain: "audio", statusField: "active", wantStatus: "active", wantSchedulable: 1},
		{domain: "video", statusField: "active", wantStatus: "active", wantSchedulable: 1},
		{domain: "audio", statusField: "disabled", wantStatus: "disabled", wantSchedulable: 0},
		// 对照臂：chat/image 域缺省行为不变。
		{domain: "chat", statusField: "", wantStatus: "pending_test", wantSchedulable: 0, wantNotice: true},
		{domain: "image", statusField: "", wantStatus: "pending_test", wantSchedulable: 0, wantNotice: true},
	}
	for index, testCase := range cases {
		t.Run(fmt.Sprintf("%s/%s", testCase.domain, testCase.statusField), func(t *testing.T) {
			env := newTestEnv(t)
			adminID := env.login(t, "root", "root-pass", "super_admin")
			env.seedProviderAndDefaultGroup(t, adminID)
			id := createMediaAccount(t, env, fmt.Sprintf("media-create-%d", index), testCase.domain, testCase.statusField)
			if env.count(t, `SELECT COUNT(*) FROM accounts WHERE id = ? AND status = ?
				AND schedulable = ?`, id, testCase.wantStatus, testCase.wantSchedulable) != 1 {
				t.Fatalf("%s 域创建应落 %s：行不符", testCase.domain, testCase.wantStatus)
			}
			if testCase.wantNotice {
				if env.count(t, `SELECT COUNT(*) FROM accounts WHERE id = ?
					AND last_error_message = '账户已保存，等待后台健康检查'`, id) != 1 {
					t.Fatalf("%s 域缺省创建应保留等待检查提示", testCase.domain)
				}
			} else if env.queryCell(t, `SELECT COALESCE(last_error_message, '') FROM accounts WHERE id = ?`, id) != "" {
				t.Fatalf("%s 域 active 创建不应带等待检查提示", testCase.domain)
			}
			healthRows := env.count(t, `SELECT COUNT(*) FROM account_health_jobs_input_outbox WHERE account_id = ?`, id)
			if testCase.domain == "chat" {
				if healthRows == 0 {
					t.Fatal("chat 域对照账户应保留健康检查快照")
				}
			} else if healthRows != 0 {
				t.Fatalf("%s 域为连接测试账户，创建不应写入 J1 健康检查快照 outbox: got %d", testCase.domain, healthRows)
			}
		})
	}
}

// TestMediaDomainEditConnectionChangeLandsPendingTest：2026-11-21 起连接变化
// 降级臂对媒体域同样适用（patch.go 连接变化降级臂注释）——开启后台探测时
// base_url 编辑不带显式 status 一律落 pending_test，由连通性健康检查通道复检
// （原「媒体域保持 active」分支退役）；chat 域行为不变（既有语义）。
func TestMediaDomainEditConnectionChangeLandsPendingTest(t *testing.T) {
	for _, domain := range []string{"audio", "video", "chat"} {
		t.Run(domain, func(t *testing.T) {
			env := newTestEnv(t)
			adminID := env.login(t, "root", "root-pass", "super_admin")
			env.seedProviderAndDefaultGroup(t, adminID)
			id := createMediaAccount(t, env, "conn-change-"+domain, domain, "active")

			code, payload := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id,
				`{"expectedConfigRevision":1,"credentialsPatch":{"base_url":"https://api.openai.com/v2"}}`)
			if code != http.StatusOK {
				t.Fatalf("patch %s: %d %v", domain, code, payload)
			}
			// 三域统一：连接变化编辑落 pending_test 并停调度。
			if env.count(t, `SELECT COUNT(*) FROM accounts WHERE id = ? AND status = 'pending_test'
				AND schedulable = 0 AND cooldown_until IS NULL`, id) != 1 {
				t.Fatalf("%s 域连接变化编辑后应落 pending_test（schedulable=0）", domain)
			}
			if domain != "chat" && env.count(t, `SELECT COUNT(*) FROM account_health_jobs_input_outbox WHERE account_id = ?`, id) != 0 {
				t.Fatalf("%s 域连接编辑不应排队健康快照", domain)
			}
		})
	}
}

// TestMediaDomainClearFailureStateErrorLandsPendingTest：2026-11-21 起媒体域
// 接入连通性健康检查，开启后台探测的账户（含媒体域）error 人工恢复落
// pending_test 待复检（patch.go clearFailureRestoreTarget 注释）；直连 active
// 的恢复只属于手动模式（覆盖见
// TestPatchClearFailureStateManualModeErrorRestoresDirectlyToActive）。
func TestMediaDomainClearFailureStateErrorLandsPendingTest(t *testing.T) {
	for _, domain := range []string{"audio", "video", "chat"} {
		t.Run(domain, func(t *testing.T) {
			env := newTestEnv(t)
			adminID := env.login(t, "root", "root-pass", "super_admin")
			env.seedProviderAndDefaultGroup(t, adminID)
			id := createMediaAccount(t, env, "restore-error-"+domain, domain, "active")
			env.seedCoolingRetestState(t, id, "error")

			code, payload := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id,
				`{"expectedConfigRevision":1,"clearFailureState":true}`)
			if code != http.StatusOK {
				t.Fatalf("clearFailureState %s: %d %v", domain, code, payload)
			}
			if env.count(t, `SELECT COUNT(*) FROM accounts WHERE id = ? AND status = 'pending_test'
				AND schedulable = 0 AND cooldown_until IS NULL
				AND last_error_code IS NULL AND last_error_message IS NULL`, id) != 1 {
				t.Fatalf("%s 域 error 人工恢复应落 pending_test（schedulable=0）", domain)
			}
		})
	}
}

// TestMediaDomainClearFailureStateCoolingStillActive：audio 域冷却态行
// （temporary_unavailable/rate_limited）的人工恢复目标本就是 active，域守卫
// 不改变冷却臂语义（对齐既有 BUG-0288 行为的媒体域平移）。
func TestMediaDomainClearFailureStateCoolingStillActive(t *testing.T) {
	for _, status := range []string{"temporary_unavailable", "rate_limited"} {
		t.Run(status, func(t *testing.T) {
			env := newTestEnv(t)
			adminID := env.login(t, "root", "root-pass", "super_admin")
			env.seedProviderAndDefaultGroup(t, adminID)
			id := createMediaAccount(t, env, "restore-cooling-audio", "audio", "active")
			env.seedCoolingRetestState(t, id, status)
			env.exec(t, `UPDATE accounts SET schedulable = 0 WHERE id = ?`, id)

			code, payload := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id,
				`{"expectedConfigRevision":1,"clearFailureState":true}`)
			if code != http.StatusOK {
				t.Fatalf("clearFailureState %s: %d %v", status, code, payload)
			}
			if env.count(t, `SELECT COUNT(*) FROM accounts WHERE id = ?
				AND status = 'active' AND schedulable = 1 AND cooldown_until IS NULL`, id) != 1 {
				t.Fatalf("%s 冷却态人工恢复应保持原子翻转到 active", status)
			}
		})
	}
}
