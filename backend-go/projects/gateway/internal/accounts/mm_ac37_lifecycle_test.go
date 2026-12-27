package accounts

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// MM-AC-37/D-151 验收：新普通对话账户的 active 创建只保存配置，不因保存动作
// 调用上游。旧字段可用作诊断默认值，只有 pending_test 继续派发激活探针。
func TestMMAC37ActiveCreateAndLegacyPendingCompatibility(t *testing.T) {
	env, effects := newBug0162Env(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	modern := strings.Replace(createPayload("modern-active"), `,"healthCheckModel":"gpt-4o-mini"`,
		`,"protocols":["chat_completions"],"testProtocol":"chat_completions"`, 1)
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", modern)
	if code != http.StatusCreated {
		t.Fatalf("modern active create: %d %v", code, payload)
	}
	modernID := dataMap(t, payload)["id"].(string)
	if got := env.queryCell(t, `SELECT status FROM accounts WHERE id = ?`, modernID); got != "active" {
		t.Fatalf("modern active status = %q, want active", got)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_health_jobs_input_outbox WHERE account_id = ?`, modernID); got != 0 {
		t.Fatalf("modern active create wrote health snapshot outbox rows = %d", got)
	}
	if len(effects.healthCheckDispatches) != 0 {
		t.Fatalf("modern active create dispatched health check: %v", effects.healthCheckDispatches)
	}

	legacy := createPayload("legacy-active")
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts", legacy)
	if code != http.StatusCreated {
		t.Fatalf("legacy active create: %d %v", code, payload)
	}
	if len(effects.healthCheckDispatches) != 0 {
		t.Fatalf("legacy fields do not request activation, got %v", effects.healthCheckDispatches)
	}

	pending := strings.Replace(createPayload("legacy-pending"), `,"status":"active"`, `,"status":"pending_test"`, 1)
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts", pending)
	if code != http.StatusCreated {
		t.Fatalf("pending create: %d %v", code, payload)
	}
	if len(effects.healthCheckDispatches) != 1 || effects.healthCheckDispatches[0][1] != "activation" {
		t.Fatalf("pending_test create must retain activation dispatch, got %v", effects.healthCheckDispatches)
	}
}

// MM-AC-37/D-151 验收：active 普通对话账户编辑支持模型时只更新配置版本，
// 不因保存动作立即派发整账户探针。
func TestMMAC37ActiveEditDoesNotDispatchConfigurationProbe(t *testing.T) {
	env, effects := newBug0162Env(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	modern := strings.Replace(createPayload("modern-edit"), `,"healthCheckModel":"gpt-4o-mini"`, "", 1)
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", modern)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, payload)
	}
	id := dataMap(t, payload)["id"].(string)
	code, patched := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id,
		`{"expectedConfigRevision":1,"name":"modern-edit-renamed","supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}]}`)
	if code != http.StatusOK {
		t.Fatalf("patch: %d %v", code, patched)
	}
	if len(effects.healthCheckDispatches) != 0 {
		t.Fatalf("active ordinary edit dispatched health check: %v", effects.healthCheckDispatches)
	}
	if got := env.queryCell(t, `SELECT status FROM accounts WHERE id = ?`, id); got != "active" {
		t.Fatalf("edit changed status = %q, want active", got)
	}
}

// 换 Key 只让受影响的路径证据失效，不能把用户明确启用的普通账户隐式
// 改成旧 pending_test 状态，也不能触发上游调用。
func TestMMAC37ActiveKeyRotationPreservesStatus(t *testing.T) {
	env, effects := newBug0162Env(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	modern := strings.Replace(createPayload("modern-key-rotation"), `,"healthCheckModel":"gpt-4o-mini"`, "", 1)
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", modern)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, payload)
	}
	id := dataMap(t, payload)["id"].(string)
	code, patched := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id,
		`{"expectedConfigRevision":1,"credentials":{"api_key":"sk-rotated-modern-1234567890"}}`)
	if code != http.StatusOK {
		t.Fatalf("key rotation: %d %v", code, patched)
	}
	if got := env.queryCell(t, `SELECT status FROM accounts WHERE id = ?`, id); got != "active" {
		t.Fatalf("key rotation changed status = %q, want active", got)
	}
	if len(effects.healthCheckDispatches) != 0 {
		t.Fatalf("key rotation dispatched health check: %v", effects.healthCheckDispatches)
	}
}

func TestMMAC37LegacyImport(t *testing.T) {
	env, effects := newBug0162Env(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	for _, version := range []int{4, 5} {
		ordinary := w2APIKeyAccount(fmt.Sprintf("legacy-import-%d", version), "legacy-group")
		manual := w2APIKeyAccount(fmt.Sprintf("manual-import-%d", version), "legacy-group")
		manual["backgroundProbeEnabled"] = false
		doc := w2NativeDoc([]map[string]any{ordinary, manual}, nil)
		doc["version"] = version
		body, err := json.Marshal(map[string]any{"data": doc, "options": map[string]bool{"createMissingGroups": true}})
		if err != nil {
			t.Fatal(err)
		}
		code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/import/confirm", string(body))
		if code != http.StatusOK || dataMap(t, payload)["imported"] != true {
			t.Fatalf("v%d import: %d %v", version, code, payload["message"])
		}
		for name, status := range map[any]string{ordinary["name"]: "pending_test", manual["name"]: "active"} {
			if got := env.queryCell(t, "SELECT status FROM accounts WHERE name = ?", name); got != status {
				t.Fatalf("%v status = %q, want %q", name, got, status)
			}
		}
	}
	if len(effects.healthCheckDispatches) != 2 {
		t.Fatalf("expected only two pending activations: %v", effects.healthCheckDispatches)
	}
}

func TestMMAC37EditKeepsExistingRestrictions(t *testing.T) {
	env, effects := newBug0162Env(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	for _, status := range []string{"pending_test", "disabled", "temporary_unavailable", "rate_limited", "quality_isolated"} {
		t.Run(status, func(t *testing.T) {
			code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", createPayload("legacy-"+status))
			if code != http.StatusCreated {
				t.Fatalf("create: %d %v", code, payload["message"])
			}
			id := dataMap(t, payload)["id"].(string)
			env.exec(t, "UPDATE accounts SET status = ?, schedulable = 0 WHERE id = ?", status, id)
			cooling := isCoolingAccountStatus(status)
			if cooling {
				env.exec(t, "UPDATE accounts SET cooldown_until = '2035-01-01T00:00:00.000Z', cooldown_retest_generation = 'legacy' WHERE id = ?", id)
			}
			calls := len(effects.healthCheckDispatches)
			for i, edit := range []string{
				`"name":"renamed-` + status + `"`,
				`"modelMappings":[{"sourceModel":"legacy-alias","sourceEndpointFamily":"chat_completions","targetSupportedModel":"gpt-4o-mini","targetEndpointFamily":"chat_completions","enabled":true}]`,
				`"credentials":{"api_key":"sk-rotated-legacy-1234567890"}`,
			} {
				body := fmt.Sprintf(`{"expectedConfigRevision":%d,%s}`, i+1, edit)
				code, patched := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id, body)
				if code != http.StatusOK {
					t.Fatalf("edit %d: %d %v", i, code, patched["message"])
				}
				if env.count(t, "SELECT COUNT(*) FROM accounts WHERE id = ? AND status = ? AND schedulable = 0", id, status) != 1 {
					t.Fatalf("edit %d changed account restrictions", i)
				}
				if cooling && env.count(t, "SELECT COUNT(*) FROM accounts WHERE id = ? AND cooldown_until = '2035-01-01T00:00:00.000Z' AND cooldown_retest_generation = 'legacy'", id) != 1 {
					t.Fatalf("edit %d changed cooldown", i)
				}
				if status != "pending_test" && len(effects.healthCheckDispatches) != calls {
					t.Fatalf("edit %d triggered a probe while restricted", i)
				}
			}
		})
	}
}
