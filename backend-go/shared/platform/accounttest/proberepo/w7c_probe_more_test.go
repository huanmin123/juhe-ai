package proberepo

// w7c second wave：canceled-context 错误臂与探针视图缺失臂。
// 账户多 key 退役（2026-12-10）：凭据 helper 矩阵、mutation 纯 helper 矩阵与
// ListDueForProbe 候选过滤臂随 key 池机制删除。

import (
	"context"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountquality"
)

// TestW7CCredentialHelperMatrix / TestW7CMutationPureHelpers 已随账户多 key
// 退役删除（2026-12-10）：mapIndex/normalizeAPIKeyWeight/asFloat/
// IsAccountAPIKeyPoolIsolationEnabled 与 configFenceSQL/quotaModeFromErrorCode/
// quotaRecoveryStartedAt 等 key 池与 key 级复测 helper 一并退役。

func TestW7CCanceledContextMutationArms(t *testing.T) {
	h := openTestDBPostgres(t)
	h.seedAccount(t, "acc-1")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// RecordKeySuccess/Failure、DeferKeyProbe、ListDueForProbe、EnsureSchema 的
	// canceled 臂已随账户多 key 退役删除（2026-12-10）。
	if _, err := h.store.MarkPrecheckTemporaryUnavailable(ctx, accountquality.PrecheckMutationInput{
		AccountID: "acc-1", Reason: "r", PrecheckStartedAt: nowMillisText(), ExpectedDispatchRevision: 3, ExpectedStatus: "active",
	}); err == nil {
		t.Fatal("canceled precheck must fail")
	}
	if _, err := h.store.loadProbeConnection(ctx, "acc-1"); err == nil {
		t.Fatal("canceled probe connection must fail")
	}
	if _, err := h.store.LoadAccountMetadataByIds(ctx, []string{"acc-1"}); err == nil {
		t.Fatal("canceled metadata must fail")
	}
	if _, err := h.store.LoadAccountForGroupFull(ctx, "acc-1"); err == nil {
		t.Fatal("canceled full reload must fail")
	}
	if _, err := h.store.LoadProbeView(ctx, accountquality.ProbeRequest{AccountID: "acc-1"}); err == nil {
		t.Fatal("canceled probe view must fail")
	}
}

// TestW7CListDueForProbeFiltersBrokenCandidates 已随账户多 key 退役删除
// （2026-12-10）：ListDueForProbe 候选扫描随 account_api_key_runtime_states
// 表（schema rev46 DROP）整体退役。

func TestW7CLoadProbeViewMissingArms(t *testing.T) {
	h := openTestDBPostgres(t)
	h.seedAccount(t, "acc-1")

	// Missing account view and missing group candidate both yield nil.
	if view, err := h.store.LoadProbeView(context.Background(), accountquality.ProbeRequest{AccountID: "w7c-missing"}); err != nil || view != nil {
		t.Fatalf("missing account: %v %v", view, err)
	}
	if view, err := h.store.LoadProbeView(context.Background(), accountquality.ProbeRequest{
		AccountID: "acc-1", GroupID: "w7c-none", SystemAccountID: "sys-1",
	}); err != nil || view != nil {
		t.Fatalf("missing candidate: %v %v", view, err)
	}
	// loadSupportedModels skips blank and duplicate upstream names（v27 直存
	// upstream_model：空名行跳过，重名 = 同账户两个 exact 支持项同名）。
	h.exec(t, `INSERT INTO juhe_business.account_supported_models (account_id, id, upstream_model, match_mode, created_at) VALUES ('acc-1', 'model-blank', '', 'exact', $1)`, nowMillisText())
	h.exec(t, `INSERT INTO juhe_business.account_supported_models (account_id, id, upstream_model, match_mode, created_at) VALUES ('acc-1', 'model-dup', 'gpt-test', 'exact', $1)`, nowMillisText())
	account, err := h.store.LoadAccountForTest(context.Background(), "acc-1")
	if err != nil || account == nil {
		t.Fatalf("account: %v %v", account, err)
	}
	if len(account.SupportedModels) != 1 || account.SupportedModels[0] != "gpt-test" {
		t.Fatalf("models: %v", account.SupportedModels)
	}
	// loadAPIKeyRuntimeStatuses / APIKeyRuntime 断言与「未围栏成功 vs 未来
	// last_attempt_at」臂已随账户多 key 退役删除（2026-12-10）。
}
