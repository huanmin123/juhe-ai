package proberepo

// w12h 补充 arms：precheck 的跳过原因与错误传播。
// 本文件补充登记的不可达语句（modernc 驱动层无注入点 / 需真实 PG）：
//   - mutation.go MarkPrecheckTemporaryUnavailable 变更后 changed==0 的
//     stale_dispatch_revision 返回：UPDATE 条件与 loadPrecheckState 门禁一致，
//     仅剩 SELECT/UPDATE 间并发窗口（TOCTOU），单连接 SQLite 无法确定性触发；
//   - RowsAffected / rows.Err 兜底分支（驱动对合法 SQL 不产生错误）。
//
// 账户多 key 退役（2026-12-10）：原候选扫描（ListDueForProbe /
// claimProbeCandidates CAS 竞争臂）与 Key 变更写中止/跳过臂随
// account_api_key_runtime_states 表（schema rev46 DROP）整体删除。

import (
	"context"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountquality"
)

// precheck：updated_at 非法时间命中 invalid_runtime_state（健康时间臂由 w7c 覆盖）。
func TestW12HPrecheckInvalidUpdatedAtArm(t *testing.T) {
	h := openTestDBPostgres(t)
	h.seedAccount(t, "acc-1")
	h.exec(t, `UPDATE juhe_business.accounts SET updated_at='garbage', last_used_at='2020-01-01T00:00:00.000Z' WHERE id='acc-1'`)
	result, err := h.store.MarkPrecheckTemporaryUnavailable(context.Background(), accountquality.PrecheckMutationInput{
		AccountID: "acc-1", Reason: "r", PrecheckStartedAt: nowMillisText(),
		ExpectedDispatchRevision: 3, ExpectedStatus: "active",
	})
	if err != nil || result.Updated || result.SkippedReason != "invalid_runtime_state" {
		t.Fatalf("非法 updated_at 必须跳过: %+v %v", result, err)
	}
}

// precheck：UPDATE 执行错误必须原样传播。
func TestW12HPrecheckExecErrorArm(t *testing.T) {
	h := openTestDBPostgres(t)
	h.seedAccount(t, "acc-1")
	h.exec(t, `CREATE FUNCTION w12h_abort_acc_fn() RETURNS trigger LANGUAGE plpgsql AS $fn$ BEGIN RAISE EXCEPTION 'w12h acc abort'; END $fn$;
CREATE TRIGGER w12h_abort_acc BEFORE UPDATE ON juhe_business.accounts FOR EACH ROW EXECUTE FUNCTION w12h_abort_acc_fn()`)
	_, err := h.store.MarkPrecheckTemporaryUnavailable(context.Background(), accountquality.PrecheckMutationInput{
		AccountID: "acc-1", Reason: "r", PrecheckStartedAt: nowMillisText(),
		ExpectedDispatchRevision: 3, ExpectedStatus: "active",
	})
	if err == nil || !strings.Contains(err.Error(), "w12h acc abort") {
		t.Fatalf("写中止必须失败: %v", err)
	}
}

// TestW12HListDueForProbeArms / TestW12HClaimProbeCandidatesArms /
// TestW12HKeyMutationExecErrorArms / TestW12HKeyMutationSkipArms 已随账户多
// key 退役删除（2026-12-10）：ListDueForProbe / claimProbeCandidates 与
// RecordKeySuccess / RecordKeyFailure / DeferKeyProbe 读写
// account_api_key_runtime_states（schema rev46 DROP），key 级冷却复测链整体
// 退役。
