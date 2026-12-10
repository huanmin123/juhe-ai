package accounts

// w13a patch_runtime_state.go 未覆盖臂补齐：nextRuntimeState 状态机全分支
// 直测（disabled/error、冷却重置、过期、clearRetest 代际保留）、
// applyRuntimeStateColumns 列差异、冷却端口回退、操作变更字段查重。
//（Key 池隔离与保留活跃 Key 判定用例已随多 Key 退役删除。）

import (
	"database/sql"
	"testing"
	"time"
)

func TestW13ANextRuntimeStateArms(t *testing.T) {
	env := newTestEnv(t)
	armed := sqlNullString("2026-09-17T09:00:00.000Z")
	generation := sqlNullString("w13a-gen")
	before := patchRuntimeStateBefore{
		status:                     "rate_limited",
		cooldownUntil:              armed,
		lastErrorCode:              sqlNullString("rate_limit"),
		lastErrorMessage:           sqlNullString("触发限流"),
		lastErrorTraceID:           sqlNullString("trace-1"),
		cooldownRetestFailureCount: 2,
		cooldownRetestObservation:  sqlNullString("2026-09-17T07:00:00.000Z"),
		cooldownRetestGeneration:   generation,
		cooldownRetestLastAt:       sqlNullString("2026-09-17T07:30:00.000Z"),
		cooldownRetestLastStatusCode: sql.NullInt64{
			Int64: 429, Valid: true,
		},
	}

	// disabled 臂：清冷却/观察并 clearRetest（178-180 区域）。
	state := env.store.nextRuntimeState(before, patchRuntimeStateInput{nextStatus: "disabled", hasStatusInput: true})
	if state.cooldownUntil.Valid || state.lastErrorCode.Valid || state.cooldownRetestObservation.Valid {
		t.Fatalf("disabled 应清空冷却与错误投影：%+v", state)
	}
	if state.cooldownRetestFailureCount != 0 || state.cooldownRetestLastAt.Valid || state.cooldownRetestLastStatusCode.Valid {
		t.Fatalf("disabled 应清空重试观察：%+v", state)
	}
	// error 臂：保留错误列，仅清冷却/观察，不触发 clearRetest 的代际清空。
	state = env.store.nextRuntimeState(before, patchRuntimeStateInput{nextStatus: "error", hasStatusInput: true})
	if !state.lastErrorCode.Valid || state.lastErrorCode.String != "rate_limit" {
		t.Fatalf("error 应保留错误码：%+v", state)
	}
	if state.cooldownUntil.Valid || state.cooldownRetestObservation.Valid {
		t.Fatalf("error 应清空冷却与观察：%+v", state)
	}
	if state.cooldownRetestGeneration != generation {
		t.Fatalf("观察被清但代际应一并清空：%+v", state)
	}

	// 冷却重置臂（148-154）：目标冷却态与当前相同但冷却窗口失效 → 重新武装。
	disarmed := before
	disarmed.cooldownUntil = sql.NullString{}
	state = env.store.nextRuntimeState(disarmed, patchRuntimeStateInput{nextStatus: "rate_limited", hasStatusInput: true})
	if !state.cooldownUntil.Valid {
		t.Fatalf("失效冷却应重新武装：%+v", state)
	}
	if !state.cooldownRetestObservation.Valid || !state.cooldownRetestGeneration.Valid {
		t.Fatalf("冷却重置应写入观察起点与新代际：%+v", state)
	}
	if state.lastErrorMessage.String != "手动设置为限流中" {
		t.Fatalf("rate_limited 文案不一致：%+v", state)
	}
	// temporary_unavailable 重置文案与 clearRetest。
	state = env.store.nextRuntimeState(disarmed, patchRuntimeStateInput{nextStatus: "temporary_unavailable", hasStatusInput: true})
	if state.lastErrorMessage.String != "手动设置为临时不可调用" || state.cooldownRetestFailureCount != 0 {
		t.Fatalf("temporary_unavailable 重置不一致：%+v", state)
	}

	// 套餐过期臂：强制停用 + account_expired + clearRetest。
	state = env.store.nextRuntimeState(before, patchRuntimeStateInput{expiredByPackage: true})
	if state.lastErrorCode.String != "account_expired" || state.cooldownUntil.Valid {
		t.Fatalf("过期应清冷却并写 account_expired：%+v", state)
	}
}

func TestW13AApplyRuntimeStateColumnsArms(t *testing.T) {
	before := patchRuntimeStateBefore{
		status:                       "active",
		cooldownRetestLastStatusCode: sql.NullInt64{Int64: 500, Valid: true},
	}
	// 目标态仅状态码列差异 → 只该列进入赋值集（222-224）。
	state := patchRuntimeState{
		cooldownRetestLastStatusCode: sql.NullInt64{Int64: 503, Valid: true},
	}
	seen := map[string]any{}
	applyRuntimeStateColumns(func(column string, value any) { seen[column] = value }, before, state)
	if len(seen) != 1 || seen["cooldown_retest_last_status_code"] == nil {
		t.Fatalf("仅状态码列应进入赋值集：%v", seen)
	}
	// nullInt64Value/nullStringValue 的 Valid/Invalid 双形态（256/267）。
	if got := nullInt64Value(sql.NullInt64{Int64: 7, Valid: true}); got != int64(7) {
		t.Fatalf("Valid 状态码应透传：%v", got)
	}
	if got := nullInt64Value(sql.NullInt64{}); got != nil {
		t.Fatalf("Invalid 状态码应为 nil：%v", got)
	}
	if got := nullStringValue(sql.NullString{String: "x", Valid: true}); got != "x" {
		t.Fatalf("Valid 文本应透传：%v", got)
	}
	if got := nullStringValue(sql.NullString{}); got != nil {
		t.Fatalf("Invalid 文本应为 nil：%v", got)
	}
}

func TestW13ARuntimeMutationInitialCooldownUntil(t *testing.T) {
	env := newTestEnv(t)
	now := time.Date(2026, 9, 17, 8, 0, 0, 0, time.UTC)
	// temporary_unavailable：3 秒初始退避。
	if got := env.store.runtimeMutationInitialCooldownUntil("temporary_unavailable", now); !got.Valid ||
		got.String != "2026-09-17T08:00:03.000Z" {
		t.Fatalf("temporary_unavailable 初始退避不一致：%+v", got)
	}
	// rate_limited：settings 端口未装配 → 2 分钟回退（50-50）。
	if got := env.store.runtimeMutationInitialCooldownUntil("rate_limited", now); !got.Valid ||
		got.String != "2026-09-17T08:02:00.000Z" {
		t.Fatalf("rate_limited 回退窗口不一致：%+v", got)
	}
	// 其他状态：不武装。
	if got := env.store.runtimeMutationInitialCooldownUntil("active", now); got.Valid {
		t.Fatalf("非冷却态不应武装：%+v", got)
	}
	// settings 端口装配后使用装配值。
	env.store.SetRuntimeCooldownSettings(w13aFixedCooldownSettings{minutes: 7})
	if got := env.store.runtimeMutationInitialCooldownUntil("rate_limited", now); got.String != "2026-09-17T08:07:00.000Z" {
		t.Fatalf("装配端口应生效：%+v", got)
	}
}

type w13aFixedCooldownSettings struct{ minutes int }

func (s w13aFixedCooldownSettings) DefaultTemporaryUnschedulableMinutes() int { return s.minutes }

// （TestW13AAPIKeyPoolIsolationArms / TestW13ARetainedActiveAPIKeyState 已随
// 多 Key 退役删除——池隔离判定与 Key 池保留臂（及其运行态表）一并退役，
// 见 AI账户多key退役与批量多账户创建设计 §5.2/§5.5。）

func TestW13AChangesHaveField(t *testing.T) {
	changes := []PatchChange{{Field: "name"}}
	if !changesHaveField(changes, "name") || changesHaveField(changes, "status") {
		t.Fatal("changesHaveField 判定不一致")
	}
	if changesHaveField(nil, "name") {
		t.Fatal("空变更不应命中")
	}
}
