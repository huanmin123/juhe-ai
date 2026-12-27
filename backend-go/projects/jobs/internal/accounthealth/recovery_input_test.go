package accounthealth

import (
	"context"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/exactkeyprobe"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

func TestLoadRecoveryAccountUsesFailedConnectionWithoutJ1(t *testing.T) {
	db := pgtestkit.New(t)
	// 刻意不建 J1 版本表、主检查连接和检查模型列。
	_, err := db.Exec(`
CREATE SCHEMA IF NOT EXISTS juhe_business;
CREATE TABLE juhe_business.accounts (
  id text, config_revision bigint, dispatch_revision bigint, connection_driver_code text,
  status text, credentials_encrypted text, proxy_pool_id text, system_account_id text,
  background_probe_enabled int, schedulable int, availability_schedule_gate int,
  account_expires_at text, cooldown_until text, authorization_instance_source_account_id text, deleted_at text
);
CREATE TABLE juhe_business.group_accounts (group_id text, account_id text, system_account_id text, enabled int);
CREATE TABLE juhe_business.account_connections (
  id text, account_id text, enabled int, connection_preset_code text, base_url text, protocol_surface_code text
);
CREATE TABLE juhe_business.account_endpoint_modes (connection_id text, endpoint_mode text);
INSERT INTO juhe_business.group_accounts VALUES ('g', 'source', 'owner', 1);
INSERT INTO juhe_business.account_connections VALUES
 ('a', 'source', 1, 'generic_openai_v1', 'https://openai.invalid/v1', 'openai_v1'),
 ('b', 'source', 1, 'generic_anthropic_v1', 'https://messages.invalid/v1', 'anthropic_v1'),
 ('c', 'source', 1, 'generic_gemini_v1beta', 'https://gemini.invalid/v1beta', 'gemini_v1beta');
INSERT INTO juhe_business.account_endpoint_modes VALUES
 ('a','chat_json'),('b','messages_sse'),('c','generate_content_sse'),('c','interactions_json');`)
	if err != nil {
		t.Fatal(err)
	}
	const secret = "synthetic-recovery-test"
	encrypted, err := exactkeyprobe.EncryptV1Envelope(secret, []byte(`{"api_key":"fixture"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO juhe_business.accounts VALUES
 ('source', 8, 11, 'generic', 'active', $1, NULL, 'owner', 1, 1, 1, NULL, NULL, NULL, NULL)`, encrypted); err != nil {
		t.Fatal(err)
	}
	reader, err := NewPostgresDirectInputReader(db, secret, time.Minute, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	load := func(family, mode string) []exactkeyprobe.Input {
		t.Helper()
		inputs, err := reader.LoadRecoveryAccount(context.Background(), "source", family, mode, "mapped-B")
		if err != nil {
			t.Fatal(err)
		}
		return inputs
	}
	for _, test := range []struct{ family, mode, protocol, url string }{
		{"messages", "messages_sse", "anthropic", "https://messages.invalid/v1"},
		{"chat_completions", "chat_json", "openai", "https://openai.invalid/v1"},
		{"stream_generate_content", "generate_content_sse", "gemini", "https://gemini.invalid/v1beta"},
		{"interactions", "interactions_json", "gemini", "https://gemini.invalid/v1beta"},
	} {
		inputs := load(test.family, test.mode)
		if len(inputs) != 1 {
			t.Fatalf("%s: inputs=%d", test.mode, len(inputs))
		}
		in := inputs[0]
		if in.AccountID != "source" || in.ConfigRevision != 8 || in.DispatchRevision != 11 ||
			in.ProtocolCode != test.protocol || in.BaseURL != test.url || in.Credential.Ciphertext == "" ||
			in.HealthModel != "mapped-B" || in.EndpointMode != test.mode {
			t.Fatalf("恢复输入与 %s 来源连接不一致", test.mode)
		}
	}
	if len(load("messages", "chat_json")) != 0 || len(load("messages", "messages_json")) != 0 {
		t.Fatal("不能跨协议或借用其他模式")
	}
	if _, err := db.Exec(`UPDATE juhe_business.accounts SET background_probe_enabled=0`); err != nil {
		t.Fatal(err)
	}
	if len(load("messages", "messages_sse")) != 0 {
		t.Fatal("后台探测已停用")
	}
}
