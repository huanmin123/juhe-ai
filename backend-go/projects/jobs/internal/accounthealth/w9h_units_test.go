package accounthealth

import (
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/exactkeyprobe"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// Credential envelope crypto arms
// ---------------------------------------------------------------------------

func TestW9HCredentialEnvelopeArms(t *testing.T) {
	if _, err := exactkeyprobe.EncryptV1Envelope("  ", []byte("x")); err == nil || !strings.Contains(err.Error(), "secret 不能为空") {
		t.Fatalf("empty secret err=%v", err)
	}
	if _, err := exactkeyprobe.DecryptV1Envelope("s", "v1:only:three"); err == nil || !strings.Contains(err.Error(), "不支持的凭据 envelope 格式") {
		t.Fatalf("bad shape err=%v", err)
	}
	if _, err := exactkeyprobe.DecryptV1Envelope("s", "v2:a:b:c"); err == nil || !strings.Contains(err.Error(), "不支持") {
		t.Fatalf("bad version err=%v", err)
	}
	if _, err := exactkeyprobe.DecryptV1Envelope("s", "v1:!!!:!!!:!!!"); err == nil {
		t.Fatal("bad base64 must fail")
	}
	// Round trip proves the secret/key derivation; a wrong secret must fail.
	sealed, err := exactkeyprobe.EncryptV1Envelope("secret-w9h", []byte(`{"k":"v"}`))
	if err != nil {
		t.Fatalf("seal err=%v", err)
	}
	plaintext, err := exactkeyprobe.DecryptV1Envelope("secret-w9h", sealed)
	if err != nil || string(plaintext) != `{"k":"v"}` {
		t.Fatalf("round trip=%q err=%v", plaintext, err)
	}
	if _, err := exactkeyprobe.DecryptV1Envelope("other-secret", sealed); err == nil {
		t.Fatal("wrong secret must fail")
	}
}

// ---------------------------------------------------------------------------
// Executor early-return arms
// ---------------------------------------------------------------------------

func w9hValidConfigEnv() map[string]string {
	return map[string]string{
		"JUHE_AI_ACCOUNT_HEALTH_JOBS_OWNER":         "go",
		"JUHE_AI_ACCOUNT_HEALTH_INSTANCE_ID":        "inst-w9h",
		"JUHE_AI_POSTGRES_URL":                      "postgres://w9h.invalid/jobs",
		"JUHE_AI_ACCOUNT_HEALTH_INPUT_POSTGRES_URL": "postgres://w9h.invalid/business",
		"JUHE_AI_ACCOUNT_HEALTH_CREDENTIAL_SECRET":  "secret-w9h",
	}
}

func TestW9HLoadConfigMatrix(t *testing.T) {
	load := func(env map[string]string) (Config, error) {
		return LoadConfig(func(key string) string { return env[key] })
	}
	// Explicit non-go owner is rejected (default/absent owner means go now).
	env := w9hValidConfigEnv()
	env["JUHE_AI_ACCOUNT_HEALTH_JOBS_OWNER"] = "node"
	if _, err := load(env); err == nil || !strings.Contains(err.Error(), "仅支持 go") {
		t.Fatalf("owner err=%v", err)
	}
	// Bad input direct URL.
	env = w9hValidConfigEnv()
	env["JUHE_AI_ACCOUNT_HEALTH_INPUT_POSTGRES_URL"] = ""
	if _, err := load(env); err == nil || !strings.Contains(err.Error(), "INPUT_POSTGRES_URL") {
		t.Fatalf("input err=%v", err)
	}
	// Missing credential secret（production；非生产回退开发密钥）。
	env = w9hValidConfigEnv()
	env["JUHE_AI_ACCOUNT_HEALTH_CREDENTIAL_SECRET"] = ""
	env["NODE_ENV"] = "production"
	if _, err := load(env); err == nil || !strings.Contains(err.Error(), "CREDENTIAL_SECRET") {
		t.Fatalf("credential secret err=%v", err)
	}
	// Owner lease must exceed the probe timeout.
	env = w9hValidConfigEnv()
	env["JUHE_AI_ACCOUNT_HEALTH_OWNER_LEASE"] = "15s"
	env["JUHE_AI_ACCOUNT_HEALTH_PROBE_TIMEOUT"] = "15s"
	if _, err := load(env); err == nil || !strings.Contains(err.Error(), "必须大于") {
		t.Fatalf("lease vs timeout err=%v", err)
	}
	// The happy path parses every knob（D12：InputSource 恒 postgres）。
	cfg, err := load(w9hValidConfigEnv())
	if err != nil {
		t.Fatalf("valid config err=%v", err)
	}
	if cfg.InstanceID != "inst-w9h" || cfg.InputSource != "postgres" {
		t.Fatalf("cfg=%+v", cfg)
	}
	// The happy postgres path accepts pool limits and the direct input source.
	env = w9hValidConfigEnv()
	env["JUHE_AI_POSTGRES_URL"] = "postgres://example"
	env["JUHE_AI_ACCOUNT_HEALTH_INPUT_SOURCE"] = "postgres"
	env["JUHE_AI_ACCOUNT_HEALTH_INPUT_POSTGRES_URL"] = "postgres://business"
	cfg, err = load(env)
	if err != nil || cfg.BusinessPostgresURL != "postgres://business" {
		t.Fatalf("valid pg config=%+v err=%v", cfg, err)
	}
}

// ---------------------------------------------------------------------------
// store guard arms (sqlite)
// ---------------------------------------------------------------------------

func w9hCursor(observedAtText, outcomeID string) *OutcomeCursor {
	cursor, err := normalizeProjectionCursor(observedAtText, outcomeID)
	if err != nil {
		panic(err)
	}
	return cursor
}
