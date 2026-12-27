package accounts

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountprobe"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountquality"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/manualtest"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/proberepo"
)

// The account's old health check uses Chat. Explicit verification of Messages
// must choose its enabled connection independently both at enqueue and dispatch.
func TestVerifyModelHealthUsesRequestedProtocol(t *testing.T) {
	env, owner := newVerificationTaskEnv(t, &fakeTestEffects{accept: true})
	var calls, wrong atomic.Int32
	challenge := regexp.MustCompile(`请计算 ([0-9]+)\+([0-9]+)`)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/messages/v1/messages" || r.Header.Get("X-Api-Key") == "" {
			wrong.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		matches := challenge.FindSubmatch(raw)
		if len(matches) != 3 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		a, _ := strconv.Atoi(string(matches[1]))
		b, _ := strconv.Atoi(string(matches[2]))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"type":"message","role":"assistant","content":[{"type":"text","text":"%d"}],"stop_reason":"end_turn"}`, a+b)
	}))
	defer upstream.Close()
	const id = "acc-test-1"
	const route = "/__aisys__/api/accounts/" + id + "/model-health/verify"
	const body = `{"model":"gpt-4o-mini","protocol":"messages","mode":"messages_json"}`
	const now = "2026-01-01T00:00:00Z"
	sealed, err := EncryptJSON(testSecret, Credentials{"api_key": "mock-verify", "base_url": upstream.URL + "/default/v1"})
	if err != nil {
		t.Fatal(err)
	}
	env.exec(t, `UPDATE accounts SET connection_driver_code='generic',credentials_encrypted=?,health_check_endpoint_mode='chat_json' WHERE id=?`, sealed, id)
	env.exec(t, `UPDATE account_connections SET protocol_surface_code='openai_v1',connection_preset_code='generic_openai_v1',base_url=? WHERE account_id=?`, upstream.URL+"/default/v1", id)
	env.exec(t, `UPDATE models SET supported_endpoint_modes_json='["chat_json","messages_json"]' WHERE upstream_model='gpt-4o-mini'`)
	env.exec(t, `INSERT INTO group_accounts(system_account_id,group_id,account_id,created_at,updated_at) VALUES (?,?,?,?,?)`, owner, "grp-default-"+owner, id, now, now)
	env.exec(t, `INSERT INTO account_connections(id,account_id,connection_preset_code,protocol_surface_code,base_url,enabled,created_at,updated_at) VALUES('secondary',?,'generic_anthropic_v1','anthropic_v1',?,1,?,?)`, id, upstream.URL+"/messages/v1", now, now)
	env.exec(t, `INSERT INTO account_endpoint_modes(connection_id,endpoint_mode) VALUES('secondary','messages_json')`)
	t.Run("enqueue", func(t *testing.T) {
		code, payload := env.do(t, http.MethodPost, route, body)
		if code != http.StatusAccepted {
			t.Fatalf("status=%d message=%v", code, payload["message"])
		}
		if protocol := env.queryCell(t, `SELECT protocol_code FROM account_test_tasks WHERE id=?`, payload["taskId"]); protocol != "anthropic" {
			t.Fatalf("task protocol=%v", protocol)
		}
	})
	saved, err := proberepo.NewStore(proberepo.Config{DB: env.db, Secret: testSecret})
	if err != nil {
		t.Fatal(err)
	}
	probe, err := accountprobe.NewService(accountprobe.Options{Source: saved, Client: upstream.Client(), Secret: testSecret})
	if err != nil {
		t.Fatal(err)
	}
	executor, err := manualtest.NewExecutor(manualtest.ExecutorOptions{SavedAccounts: saved, Probe: probe, Secret: testSecret,
		AcquireVerification: func(context.Context, accounttest.ManualTestTaskRecord) (func(*accountquality.ProbeObservation), error) {
			return func(*accountquality.ProbeObservation) {}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	task := accounttest.ManualTestTaskRecord{Purpose: HealthVerificationPurpose, AccountID: id, RequestSystemAccountID: owner, Model: "gpt-4o-mini", TestEndpointMode: "messages_json", ExpectedConfigRevision: 1}
	t.Run("dispatch", func(t *testing.T) {
		result, err := executor.Execute(t.Context(), task, nil)
		if err != nil || !result.Success || !result.HealthObserved || calls.Load() != 1 || wrong.Load() != 0 {
			t.Fatalf("verification success=%v message=%s err=%v calls=%d wrong=%d", result.Success, result.Message, err, calls.Load(), wrong.Load())
		}
		primary, err := saved.LoadAccountForGroup(t.Context(), "grp-default-"+owner, id, owner)
		if err != nil || primary == nil || primary.ProtocolCode != "openai" || primary.BaseURL != upstream.URL+"/default/v1" {
			t.Fatalf("diagnostic connection changed, err=%v", err)
		}
	})
	t.Run("disabled", func(t *testing.T) {
		before := calls.Load()
		env.exec(t, `UPDATE account_connections SET enabled=0 WHERE id='secondary'`)
		code, _ := env.do(t, http.MethodPost, route, body)
		if code != http.StatusBadRequest {
			t.Fatalf("disabled enqueue=%d", code)
		}
		result, err := executor.Execute(t.Context(), task, nil)
		if err != nil || result.Success || result.HealthObserved || calls.Load() != before || wrong.Load() != 0 {
			t.Fatalf("disabled connection reused or fell back: err=%v calls=%d wrong=%d", err, calls.Load(), wrong.Load())
		}
	})
}

func TestVerifyModelHealthInteractionsTaskProtocol(t *testing.T) {
	env, _ := newVerificationTaskEnv(t, &fakeTestEffects{accept: true})
	env.exec(t, `UPDATE accounts SET connection_driver_code='generic' WHERE id='acc-test-1'`)
	env.exec(t, `UPDATE models SET supported_endpoint_modes_json='["interactions_json","interactions_sse"]' WHERE upstream_model='gpt-4o-mini'`)
	env.exec(t, `INSERT INTO account_connections(id,account_id,connection_preset_code,protocol_surface_code,base_url,enabled,created_at,updated_at)
		VALUES('gemini','acc-test-1','generic_gemini_v1beta','gemini_v1beta','http://127.0.0.1/v1beta',1,'2026-01-01','2026-01-01')`)
	for _, mode := range []string{"interactions_json", "interactions_sse"} {
		t.Run(mode, func(t *testing.T) {
			env.exec(t, `INSERT INTO account_endpoint_modes(connection_id,endpoint_mode) VALUES('gemini',?)`, mode)
			body := fmt.Sprintf(`{"model":"gpt-4o-mini","protocol":"interactions","mode":"%s"}`, mode)
			code, response := env.do(t, http.MethodPost, "/__aisys__/api/accounts/acc-test-1/model-health/verify", body)
			if code != http.StatusAccepted {
				t.Fatalf("enqueue status=%d message=%v", code, response["message"])
			}
			code, response = env.do(t, http.MethodGet, "/__aisys__/api/accounts/test-tasks/"+response["taskId"].(string), "")
			task, _ := response["data"].(map[string]any)
			health, _ := task["health"].(map[string]any)
			if code != http.StatusOK || task["testEndpointMode"] != mode || health["protocol"] != "interactions" || health["mode"] != mode {
				t.Fatalf("task status=%d mode=%v health=%v", code, task["testEndpointMode"], health)
			}
		})
	}
}
