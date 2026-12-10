package proberepo

// B3b：账户状态写入提交后必须按来源 + 授权实例 bump 账户状态序号，gateway
// runtime 下一次读重载；bump 失败不影响已提交的变更。账户多 key 退役
// （2026-12-10）：原 key 级冷却复测 bump 用例（RecordKeySuccess/Failure/
// DeferKeyProbe）随 account_api_key_runtime_states 表（schema rev46 DROP）
// 删除，bump 契约由 precheck 变更路径（MarkPrecheckTemporaryUnavailable）
// 承载。

import (
	"context"
	"errors"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountquality"
)

type fakeAccountStateVersionBumper struct {
	ids []string
	err error
}

func (f *fakeAccountStateVersionBumper) BumpAccountState(_ context.Context, accountID string) error {
	f.ids = append(f.ids, accountID)
	return f.err
}

func b3bSeedInstance(t *testing.T, h *testDB, instanceID, sourceID string) {
	t.Helper()
	h.exec(t, h.store.bind(`
    INSERT INTO `+h.store.table("accounts")+` (
      id, system_account_id, name, account_type, status, schedulable, connection_driver_code,
      health_check_endpoint_mode,
      credentials_encrypted, dispatch_revision, authorization_instance_source_account_id, created_at, updated_at)
    VALUES (?, 'sys-1', '实例', 'api_key', 'active', 1, 'gpt', 'chat_json', ?, 3, ?, ?, ?)`),
		instanceID, h.sealCredentials(t, map[string]any{"api_key": "sk-inst"}), sourceID, nowMillisText(), nowMillisText())
}

func TestB3BNewStoreWiresStateVersionPort(t *testing.T) {
	h := openTestDBPostgres(t)
	bumper := &fakeAccountStateVersionBumper{}
	store, err := NewStore(Config{DB: h.db, Secret: "test-secret", StateVersion: bumper})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if store.stateVersion != bumper {
		t.Fatal("Config.StateVersion 未装配到 Store")
	}
}

func TestB3BBumpFailureDoesNotFailMutation(t *testing.T) {
	h := openTestDBPostgres(t)
	h.store.stateVersion = &fakeAccountStateVersionBumper{err: errors.New("redis down")}
	h.seedAccount(t, "acc-1")
	b3bSeedInstance(t, h, "acc-inst", "acc-1")

	result, err := h.store.MarkPrecheckTemporaryUnavailable(context.Background(), accountquality.PrecheckMutationInput{
		AccountID: "acc-1", Reason: "probe failed",
		PrecheckStartedAt: nowMillisText(), ExpectedDispatchRevision: 3, ExpectedStatus: "active",
	})
	if err != nil || !result.Updated {
		t.Fatalf("bump 失败不得影响变更提交: %+v err=%v", result, err)
	}
}

func TestB3BPrecheckStatusBump(t *testing.T) {
	h := openTestDBPostgres(t)
	bumper := &fakeAccountStateVersionBumper{}
	h.store.stateVersion = bumper
	h.seedAccount(t, "acc-precheck")
	b3bSeedInstance(t, h, "acc-precheck-inst", "acc-precheck")
	result, err := h.store.MarkPrecheckTemporaryUnavailable(context.Background(), accountquality.PrecheckMutationInput{
		AccountID: "acc-precheck", Reason: "probe failed",
		PrecheckStartedAt: nowMillisText(), ExpectedDispatchRevision: 3, ExpectedStatus: "active",
	})
	if err != nil || !result.Updated {
		t.Fatalf("precheck mutation = %+v err=%v", result, err)
	}
	if len(bumper.ids) != 2 || !containsID(bumper.ids, "acc-precheck") || !containsID(bumper.ids, "acc-precheck-inst") {
		t.Fatalf("precheck bump ids = %v, want source + instance", bumper.ids)
	}
}

func containsID(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}
