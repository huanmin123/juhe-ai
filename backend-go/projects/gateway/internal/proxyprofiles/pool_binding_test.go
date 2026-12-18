package proxyprofiles

// D1 代理侧绑定池契约测试（代理池设计 §8.1/§8.2 D1）：poolIds 校验、停用池
// 允许、每池 50 上限、priority 尾插/空池 0、交集保留权重与启停、移除先删
// 租约再删成员并归一 priority、pool 与 profile 的 updated_at 推进、失效与
// 健康键清理、列表/POST/PATCH 响应 pools 投影、OperationLog 摘要与错误码。
// PG 门控（缺 JUHE_AI_TEST_EXTERNAL=1 跳过）。

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
)

func seedAccountForPool(t *testing.T, db *sql.DB, accountID, poolID, profileID, at string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO juhe_business.accounts (id, name, proxy_pool_id) VALUES ($1, $2, $3)
		ON CONFLICT (id) DO NOTHING`, accountID, "账户-"+accountID, poolID); err != nil {
		t.Fatalf("seed account %s: %v", accountID, err)
	}
	if _, err := db.Exec(`INSERT INTO juhe_business.account_proxy_leases
		(account_id, pool_id, proxy_profile_id, generation, assignment_reason, assigned_at, updated_at)
		VALUES ($1, $2, $3, nextval('juhe_business.account_proxy_lease_generation_seq'), 'manual', $4, $4)`,
		accountID, poolID, profileID, at); err != nil {
		t.Fatalf("seed lease %s: %v", accountID, err)
	}
}

func seedMemberRow(t *testing.T, db *sql.DB, poolID, profileID string, priority, weight int, enabled bool, at string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO juhe_business.proxy_pool_members
		(pool_id, proxy_profile_id, priority, weight, enabled, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $6)`, poolID, profileID, priority, weight, enabled, at); err != nil {
		t.Fatalf("seed member %s/%s: %v", poolID, profileID, err)
	}
}

type memberSnapshot struct {
	priority  int
	weight    int
	enabled   bool
	updatedAt string
}

func readMemberRow(t *testing.T, db *sql.DB, poolID, profileID string) (memberSnapshot, bool) {
	t.Helper()
	var (
		priority, weight int
		enabled          any
		updatedAt        string
	)
	err := db.QueryRow(`SELECT priority, weight, enabled,
		to_char(updated_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
		FROM juhe_business.proxy_pool_members WHERE pool_id = $1 AND proxy_profile_id = $2`, poolID, profileID).
		Scan(&priority, &weight, &enabled, &updatedAt)
	if err == sql.ErrNoRows {
		return memberSnapshot{}, false
	}
	if err != nil {
		t.Fatalf("read member %s/%s: %v", poolID, profileID, err)
	}
	return memberSnapshot{priority: priority, weight: weight, enabled: boolFromValue(enabled), updatedAt: updatedAt}, true
}

func readProfileRevision(t *testing.T, db *sql.DB, id string) string {
	t.Helper()
	var revision string
	if err := db.QueryRow(`SELECT to_char(updated_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
		FROM juhe_business.proxy_profiles WHERE id = $1`, id).Scan(&revision); err != nil {
		t.Fatalf("read profile revision %s: %v", id, err)
	}
	return revision
}

func readPoolRevision(t *testing.T, db *sql.DB, id string) string {
	t.Helper()
	var revision string
	if err := db.QueryRow(`SELECT to_char(updated_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
		FROM juhe_business.proxy_pools WHERE id = $1`, id).Scan(&revision); err != nil {
		t.Fatalf("read pool revision %s: %v", id, err)
	}
	return revision
}

func countInt(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var count int
	if err := db.QueryRow(query, args...).Scan(&count); err != nil {
		t.Fatalf("count query: %v", err)
	}
	return count
}

func bindingCreateInput(name string, poolIDs []string) proxyInput {
	proxyName := name
	proxyType := "http"
	host := "h.internal"
	port := 8080
	input := proxyInput{Name: &proxyName, Type: &proxyType, Host: &host, Port: &port}
	if poolIDs != nil {
		input.HasPoolIDs = true
		input.PoolIDs = poolIDs
	}
	return input
}

func hasErrorCode(err error, code string) bool {
	if err == nil {
		return false
	}
	coder, ok := err.(interface{ ErrorCode() string })
	return ok && coder.ErrorCode() == code
}

func TestProxyCreateWithPoolIdsBindsSortedPoolsAndMembers(t *testing.T) {
	fixture := newPoolProfileFixture(t)
	fixture.seedProfile(t, "old-a", "旧成员A", true)
	fixture.seedProfile(t, "old-b", "旧成员B", true)
	fixture.seedPool(t, "pool-a", "Alpha池", true)
	fixture.seedPool(t, "pool-b", "Beta停用池", false)
	if _, err := fixture.db.Exec(`UPDATE juhe_business.proxy_pools SET updated_at = '2026-11-06T12:00:00.000000Z'`); err != nil {
		t.Fatalf("seed pool revision: %v", err)
	}
	// pool-a 既有成员 priority=2（不是 max+1 以外的值），max weight/disabled
	// 供交集属性保持语义验证；pool-b 空池 priority 必须从 0 开始。
	seedMemberRow(t, fixture.db, "pool-a", "old-a", 2, 7, false, "2026-11-01T00:00:00.000000Z")

	created, err := fixture.store.Create(context.Background(),
		bindingCreateInput("新代理", []string{"pool-b", "pool-a"}), "sa-1")
	if err != nil {
		t.Fatalf("create with pools: %v", err)
	}
	// 停用池允许绑定；response pools 按池名排序且带 enabled 实际值。
	if len(created.Pools) != 2 || created.Pools[0].ID != "pool-a" || created.Pools[0].Name != "Alpha池" || !created.Pools[0].Enabled ||
		created.Pools[1].ID != "pool-b" || created.Pools[1].Name != "Beta停用池" || created.Pools[1].Enabled {
		t.Fatalf("created pools projection wrong: %#v", created.Pools)
	}
	if created.UpdatedAt != "2026-11-06T12:00:00.000000Z" {
		t.Fatalf("created updatedAt wrong: %q", created.UpdatedAt)
	}
	memberA, ok := readMemberRow(t, fixture.db, "pool-a", created.ID)
	if !ok || memberA.priority != 3 || memberA.weight != 1 || !memberA.enabled {
		t.Fatalf("pool-a append member wrong: %#v %v", memberA, ok)
	}
	memberB, ok := readMemberRow(t, fixture.db, "pool-b", created.ID)
	if !ok || memberB.priority != 0 || memberB.weight != 1 || !memberB.enabled {
		t.Fatalf("pool-b empty append member wrong: %#v %v", memberB, ok)
	}
	// 既有成员（非新增）不被改写。
	oldMember, ok := readMemberRow(t, fixture.db, "pool-a", "old-a")
	if !ok || oldMember.priority != 2 || oldMember.weight != 7 || oldMember.enabled || oldMember.updatedAt != "2026-11-01T00:00:00.000000Z" {
		t.Fatalf("existing member changed: %#v", oldMember)
	}
	// 池 updated_at GREATEST 推进：种子已等于 now，故推进 1ms。
	for _, poolID := range []string{"pool-a", "pool-b"} {
		if got := readPoolRevision(t, fixture.db, poolID); got != "2026-11-06T12:00:00.001000Z" {
			t.Fatalf("pool %s updated_at not advanced: %q", poolID, got)
		}
	}
	if len(fixture.inval.reasons) != 2 || fixture.inval.reasons[0] != "proxy_profile_updated" || fixture.inval.reasons[1] != "proxy_pool_updated" {
		t.Fatalf("create invalidation reasons wrong: %#v", fixture.inval.reasons)
	}
	if len(fixture.health.ids) != 0 {
		t.Fatalf("create must not reset member health: %#v", fixture.health.ids)
	}
}

func TestProxyCreatePoolIdsValidationAndLimit(t *testing.T) {
	fixture := newPoolProfileFixture(t)
	ctx := context.Background()

	// 非法结构（空串/重复）→ proxy_pool_member_invalid；不存在池 →
	// proxy_pool_not_found；两者都不得写入 profile。
	for _, ids := range [][]string{{"pool-a", "pool-a"}, {" "}} {
		_, err := fixture.store.Create(ctx, bindingCreateInput("非法"+strings.Join(ids, "-"), ids), "sa-1")
		if !hasErrorCode(err, "proxy_pool_member_invalid") || err.Error() != "代理参数无效" {
			t.Fatalf("invalid poolIds %v error wrong: %v", ids, err)
		}
	}
	_, err := fixture.store.Create(ctx, bindingCreateInput("缺池", []string{"ghost"}), "sa-1")
	if !hasErrorCode(err, "proxy_pool_not_found") || err.Error() != "所属代理池不存在" {
		t.Fatalf("missing pool error wrong: %v", err)
	}
	if count := countInt(t, fixture.db, `SELECT COUNT(*) FROM juhe_business.proxy_profiles`); count != 0 {
		t.Fatalf("failed creates wrote profiles: %d", count)
	}

	// 停用池允许创建绑定。
	fixture.seedPool(t, "pool-disabled", "停用池", false)
	created, err := fixture.store.Create(ctx, bindingCreateInput("停用池代理", []string{"pool-disabled"}), "sa-1")
	if err != nil || len(created.Pools) != 1 || created.Pools[0].Enabled {
		t.Fatalf("disabled pool binding failed: %#v %v", created, err)
	}

	// 每池上限 50：49 个已有成员允许追加（priority=49）；已有 50 个则拒绝。
	fixture.seedPool(t, "pool-near", "将满池", true)
	fixture.seedPool(t, "pool-full", "已满池", true)
	for index := 0; index < 50; index++ {
		profileID := fmt.Sprintf("limit-p-%02d", index)
		fixture.seedProfile(t, profileID, "限额代理"+profileID, true)
		if index < 49 {
			seedMemberRow(t, fixture.db, "pool-near", profileID, index, 1, true, "2026-11-01T00:00:00.000000Z")
		}
		seedMemberRow(t, fixture.db, "pool-full", profileID, index, 1, true, "2026-11-01T00:00:00.000000Z")
	}
	near, err := fixture.store.Create(ctx, bindingCreateInput("第50个成员", []string{"pool-near"}), "sa-1")
	if err != nil {
		t.Fatalf("49 existing should allow append: %v", err)
	}
	nearMember, ok := readMemberRow(t, fixture.db, "pool-near", near.ID)
	if !ok || nearMember.priority != 49 || nearMember.weight != 1 || !nearMember.enabled {
		t.Fatalf("near-limit append member wrong: %#v %v", nearMember, ok)
	}
	profilesBefore := countInt(t, fixture.db, `SELECT COUNT(*) FROM juhe_business.proxy_profiles`)
	invalBefore := len(fixture.inval.reasons)
	_, err = fixture.store.Create(ctx, bindingCreateInput("超限成员", []string{"pool-full"}), "sa-1")
	if !hasErrorCode(err, "proxy_pool_member_limit") || err.Error() != "代理池成员数量超出上限（最多 50 个）" {
		t.Fatalf("full pool error wrong: %v", err)
	}
	if profilesAfter := countInt(t, fixture.db, `SELECT COUNT(*) FROM juhe_business.proxy_profiles`); profilesAfter != profilesBefore {
		t.Fatalf("limit failure wrote profile: %d -> %d", profilesBefore, profilesAfter)
	}
	if count := countInt(t, fixture.db, `SELECT COUNT(*) FROM juhe_business.proxy_pool_members WHERE pool_id = 'pool-full'`); count != 50 {
		t.Fatalf("full pool members changed: %d", count)
	}
	if len(fixture.inval.reasons) != invalBefore {
		t.Fatalf("failed creation must not invalidate: %#v", fixture.inval.reasons)
	}
}

func TestProxyPatchPoolIdsDifferentialMembership(t *testing.T) {
	fixture := newPoolProfileFixture(t)
	ctx := context.Background()
	oldRevision := "2026-11-01T00:00:00.000000Z"
	fixture.seedPool(t, "pool-p", "Alpha", true)
	fixture.seedPool(t, "pool-q", "Beta", true)
	fixture.seedPool(t, "pool-r", "Gamma停用", false)
	fixture.seedPool(t, "pool-s", "Delta", true)
	if _, err := fixture.db.Exec(`UPDATE juhe_business.proxy_pools SET updated_at = $1`, oldRevision); err != nil {
		t.Fatalf("seed pool revisions: %v", err)
	}
	for _, profileID := range []string{"target", "a", "b", "c", "q0", "q1", "r0"} {
		fixture.seedProfile(t, profileID, "代理-"+profileID, true)
	}
	if _, err := fixture.db.Exec(`UPDATE juhe_business.proxy_profiles SET updated_at = $1 WHERE id = 'target'`, oldRevision); err != nil {
		t.Fatalf("seed target revision: %v", err)
	}
	// P = [a(0), target(1, weight5, disabled), b(2), c(3)]
	seedMemberRow(t, fixture.db, "pool-p", "a", 0, 1, true, oldRevision)
	seedMemberRow(t, fixture.db, "pool-p", "target", 1, 5, false, oldRevision)
	seedMemberRow(t, fixture.db, "pool-p", "b", 2, 2, true, oldRevision)
	seedMemberRow(t, fixture.db, "pool-p", "c", 3, 1, true, oldRevision)
	// Q = [q0(0), target(1), q1(2)]
	seedMemberRow(t, fixture.db, "pool-q", "q0", 0, 1, true, oldRevision)
	seedMemberRow(t, fixture.db, "pool-q", "target", 1, 3, true, oldRevision)
	seedMemberRow(t, fixture.db, "pool-q", "q1", 2, 1, true, oldRevision)
	// R = [r0(2)]，新增 target 应 append 到 max+1=3。
	seedMemberRow(t, fixture.db, "pool-r", "r0", 2, 1, true, oldRevision)
	seedAccountForPool(t, fixture.db, "acc-p", "pool-p", "target", oldRevision)
	seedAccountForPool(t, fixture.db, "acc-q", "pool-q", "target", oldRevision)

	// PATCH poolIds=[pool-r, pool-p]：P 交集保留属性，R 新增 append，Q 移除。
	outcome, err := fixture.store.Patch(ctx, "target", proxyInput{
		HasPoolIDs: true, PoolIDs: []string{"pool-r", "pool-p"}, ExpectedUpdatedAt: oldRevision,
	})
	if err != nil {
		t.Fatalf("patch differential: %v", err)
	}
	if outcome == nil || !outcome.Mutation.Changed || !outcome.RuntimeChanged {
		t.Fatalf("patch outcome wrong: %#v", outcome)
	}
	if outcome.Mutation.UpdatedAt != "2026-11-06T12:00:00.000000Z" {
		t.Fatalf("updatedAt not advanced to now: %q", outcome.Mutation.UpdatedAt)
	}
	if len(outcome.Mutation.Pools) != 2 ||
		outcome.Mutation.Pools[0].ID != "pool-p" || outcome.Mutation.Pools[0].Name != "Alpha" || !outcome.Mutation.Pools[0].Enabled ||
		outcome.Mutation.Pools[1].ID != "pool-r" || outcome.Mutation.Pools[1].Name != "Gamma停用" || outcome.Mutation.Pools[1].Enabled {
		t.Fatalf("response pools wrong: %#v", outcome.Mutation.Pools)
	}
	// 交集 P 保留 weight/priority/enabled 且不重写行。
	pMember, ok := readMemberRow(t, fixture.db, "pool-p", "target")
	if !ok || pMember.priority != 1 || pMember.weight != 5 || pMember.enabled || pMember.updatedAt != oldRevision {
		t.Fatalf("intersection member must be preserved: %#v", pMember)
	}
	// 新增 R priority=max+1=3。
	rMember, ok := readMemberRow(t, fixture.db, "pool-r", "target")
	if !ok || rMember.priority != 3 || rMember.weight != 1 || !rMember.enabled {
		t.Fatalf("added member wrong: %#v %v", rMember, ok)
	}
	// 移除 Q：成员与租约删除，剩余 priority 归一为 0..n-1。
	if _, ok := readMemberRow(t, fixture.db, "pool-q", "target"); ok {
		t.Fatal("removed member row still present")
	}
	if q0, _ := readMemberRow(t, fixture.db, "pool-q", "q0"); q0.priority != 0 {
		t.Fatalf("q0 priority after normalize: %#v", q0)
	}
	if q1, _ := readMemberRow(t, fixture.db, "pool-q", "q1"); q1.priority != 1 {
		t.Fatalf("q1 priority after normalize: %#v", q1)
	}
	if count := countInt(t, fixture.db, `SELECT COUNT(*) FROM juhe_business.account_proxy_leases WHERE account_id = 'acc-q'`); count != 0 {
		t.Fatalf("removed pool lease not deleted: %d", count)
	}
	if count := countInt(t, fixture.db, `SELECT COUNT(*) FROM juhe_business.account_proxy_leases WHERE account_id = 'acc-p'`); count != 1 {
		t.Fatalf("kept pool lease must remain: %d", count)
	}
	// touched pools P/Q/R 推进，未触碰 S 不变。
	for _, poolID := range []string{"pool-p", "pool-q", "pool-r"} {
		if got := readPoolRevision(t, fixture.db, poolID); got != "2026-11-06T12:00:00.000000Z" {
			t.Fatalf("touched pool %s updated_at wrong: %q", poolID, got)
		}
	}
	if got := readPoolRevision(t, fixture.db, "pool-s"); got != oldRevision {
		t.Fatalf("untouched pool s updated_at changed: %q", got)
	}
	if len(fixture.inval.reasons) != 2 || fixture.inval.reasons[0] != "proxy_profile_updated" || fixture.inval.reasons[1] != "proxy_pool_updated" {
		t.Fatalf("patch invalidation wrong: %#v", fixture.inval.reasons)
	}
	if len(fixture.health.ids) != 1 || fixture.health.ids[0] != "target" {
		t.Fatalf("removal must reset member health: %#v", fixture.health.ids)
	}
	if got := outcome.Before["pools"]; got != "Alpha（pool-p）、Beta（pool-q）" {
		t.Fatalf("before pools summary wrong: %#v", got)
	}
	if got := outcome.After["pools"]; got != "Alpha（pool-p）、Gamma停用（pool-r）" {
		t.Fatalf("after pools summary wrong: %#v", got)
	}

	// 相同 poolIds（不同顺序）且无字段变化 → changed=false，带 pools/updatedAt，
	// 不推进版本、不失效、不重置健康。
	invalBefore := len(fixture.inval.reasons)
	healthBefore := len(fixture.health.ids)
	revisionAfterFirst := outcome.Mutation.UpdatedAt
	noop, err := fixture.store.Patch(ctx, "target", proxyInput{
		HasPoolIDs: true, PoolIDs: []string{"pool-p", "pool-r"}, ExpectedUpdatedAt: revisionAfterFirst,
	})
	if err != nil || noop == nil || noop.Mutation.Changed {
		t.Fatalf("no-op poolIds patch wrong: %v %#v", err, noop)
	}
	if noop.Mutation.UpdatedAt != revisionAfterFirst || len(noop.Mutation.Pools) != 2 ||
		noop.Mutation.Pools[0].ID != "pool-p" || noop.Mutation.Pools[1].ID != "pool-r" {
		t.Fatalf("no-op patch must carry pools and updatedAt: %#v", noop.Mutation)
	}
	if got := readProfileRevision(t, fixture.db, "target"); got != revisionAfterFirst {
		t.Fatalf("no-op must not advance profile revision: %q != %q", got, revisionAfterFirst)
	}
	if len(fixture.inval.reasons) != invalBefore || len(fixture.health.ids) != healthBefore {
		t.Fatalf("no-op must not invalidate/reset health: %#v %#v", fixture.inval.reasons, fixture.health.ids)
	}

	// 仅 poolIds 变为 []（清空）→ changed=true 且 profile updated_at 经 GREATEST 推进。
	cleared, err := fixture.store.Patch(ctx, "target", proxyInput{
		HasPoolIDs: true, PoolIDs: []string{}, ExpectedUpdatedAt: revisionAfterFirst,
	})
	if err != nil || cleared == nil || !cleared.Mutation.Changed {
		t.Fatalf("clear poolIds failed: %v %#v", err, cleared)
	}
	if cleared.Mutation.Pools == nil || len(cleared.Mutation.Pools) != 0 {
		t.Fatalf("cleared pools must be non-nil empty: %#v", cleared.Mutation.Pools)
	}
	if cleared.Mutation.UpdatedAt != "2026-11-06T12:00:00.001000Z" {
		t.Fatalf("poolIds-only clear must advance updatedAt via GREATEST: %q", cleared.Mutation.UpdatedAt)
	}
	if got := readProfileRevision(t, fixture.db, "target"); got != cleared.Mutation.UpdatedAt {
		t.Fatalf("response updatedAt differs from DB: %q %q", got, cleared.Mutation.UpdatedAt)
	}
	if _, ok := readMemberRow(t, fixture.db, "pool-p", "target"); ok {
		t.Fatal("target still member of P after clear")
	}
	if _, ok := readMemberRow(t, fixture.db, "pool-r", "target"); ok {
		t.Fatal("target still member of R after clear")
	}
	// P 剩余 a(0), b(2), c(3) → 0,1,2；R 剩余 r0(2) → 0。
	for profileID, priority := range map[string]int{"a": 0, "b": 1, "c": 2} {
		if member, _ := readMemberRow(t, fixture.db, "pool-p", profileID); member.priority != priority {
			t.Fatalf("P member %s priority after clear: %#v", profileID, member)
		}
	}
	if r0, _ := readMemberRow(t, fixture.db, "pool-r", "r0"); r0.priority != 0 {
		t.Fatalf("R r0 priority after clear: %#v", r0)
	}
	if count := countInt(t, fixture.db, `SELECT COUNT(*) FROM juhe_business.account_proxy_leases WHERE account_id = 'acc-p'`); count != 0 {
		t.Fatalf("cleared pool lease not deleted: %d", count)
	}
	if got := readPoolRevision(t, fixture.db, "pool-p"); got != "2026-11-06T12:00:00.001000Z" {
		t.Fatalf("P pool updated_at did not bump again: %q", got)
	}
	if got := readPoolRevision(t, fixture.db, "pool-q"); got != "2026-11-06T12:00:00.000000Z" {
		t.Fatalf("Q must not be touched by second patch: %q", got)
	}
	if len(fixture.inval.reasons) != invalBefore+2 {
		t.Fatalf("clear must publish profile+pool invalidation: %#v", fixture.inval.reasons)
	}
	if len(fixture.health.ids) != healthBefore+1 || fixture.health.ids[len(fixture.health.ids)-1] != "target" {
		t.Fatalf("clear must reset member health: %#v", fixture.health.ids)
	}
}

func TestProxyPatchPoolIdsValidationAndRollback(t *testing.T) {
	fixture := newPoolProfileFixture(t)
	ctx := context.Background()
	oldRevision := "2026-11-01T00:00:00.000000Z"
	fixture.seedProfile(t, "target", "代理-target", true)
	fixture.seedPool(t, "pool-p", "P", true)
	fixture.seedPool(t, "pool-q", "Q", true)
	if _, err := fixture.db.Exec(`UPDATE juhe_business.proxy_profiles SET updated_at = $1 WHERE id = 'target'`, oldRevision); err != nil {
		t.Fatal(err)
	}

	// 非法 poolIds 与不存在池只校验，不落库。
	_, err := fixture.store.Patch(ctx, "target", proxyInput{
		HasPoolIDs: true, PoolIDs: []string{"pool-p", "pool-p"}, ExpectedUpdatedAt: oldRevision,
	})
	if !hasErrorCode(err, "proxy_pool_member_invalid") || err.Error() != "代理参数无效" {
		t.Fatalf("duplicate patch poolIds wrong: %v", err)
	}
	_, err = fixture.store.Patch(ctx, "target", proxyInput{
		HasPoolIDs: true, PoolIDs: []string{"pool-p", "ghost"}, ExpectedUpdatedAt: oldRevision,
	})
	if !hasErrorCode(err, "proxy_pool_not_found") || err.Error() != "所属代理池不存在" {
		t.Fatalf("missing patch pool wrong: %v", err)
	}
	if count := countInt(t, fixture.db, `SELECT COUNT(*) FROM juhe_business.proxy_pool_members WHERE proxy_profile_id = 'target'`); count != 0 {
		t.Fatalf("failed validations wrote members: %d", count)
	}
	if len(fixture.inval.reasons) != 0 {
		t.Fatalf("failed validations invalidated: %#v", fixture.inval.reasons)
	}

	// 成功绑定一次，后续失败（CAS/缺池/超限）必须整体回滚。
	outcome, err := fixture.store.Patch(ctx, "target", proxyInput{
		HasPoolIDs: true, PoolIDs: []string{"pool-p"}, ExpectedUpdatedAt: oldRevision,
	})
	if err != nil || outcome == nil || !outcome.Mutation.Changed {
		t.Fatalf("bind P failed: %v %#v", err, outcome)
	}
	revision := outcome.Mutation.UpdatedAt
	poolRevision := readPoolRevision(t, fixture.db, "pool-p")
	invalCount := len(fixture.inval.reasons)

	_, err = fixture.store.Patch(ctx, "target", proxyInput{
		HasPoolIDs: true, PoolIDs: []string{}, ExpectedUpdatedAt: oldRevision,
	})
	if err != ErrConflict {
		t.Fatalf("stale poolIds patch must conflict: %v", err)
	}
	_, err = fixture.store.Patch(ctx, "target", proxyInput{
		HasPoolIDs: true, PoolIDs: []string{"pool-p", "ghost"}, ExpectedUpdatedAt: revision,
	})
	if !hasErrorCode(err, "proxy_pool_not_found") {
		t.Fatalf("missing pool patch with current rev wrong: %v", err)
	}
	if _, ok := readMemberRow(t, fixture.db, "pool-p", "target"); !ok {
		t.Fatal("failed patch rolled back valid membership")
	}
	if got := readProfileRevision(t, fixture.db, "target"); got != revision {
		t.Fatalf("failed patches advanced profile revision: %q %q", got, revision)
	}
	if got := readPoolRevision(t, fixture.db, "pool-p"); got != poolRevision {
		t.Fatalf("failed patches advanced pool revision: %q %q", got, poolRevision)
	}
	if len(fixture.inval.reasons) != invalCount {
		t.Fatalf("failed patches invalidated: %#v", fixture.inval.reasons)
	}
}

func TestProxyPatchPoolIdsPreservesIntersectionAndEnforcesLimit(t *testing.T) {
	fixture := newPoolProfileFixture(t)
	ctx := context.Background()
	oldRevision := "2026-11-01T00:00:00.000000Z"
	fixture.seedProfile(t, "target", "代理-target", true)
	fixture.seedPool(t, "pool-p", "P", true)
	fixture.seedPool(t, "pool-q", "Q", true)
	fixture.seedPool(t, "pool-full", "Full", true)
	if _, err := fixture.db.Exec(`UPDATE juhe_business.proxy_profiles SET updated_at = $1 WHERE id = 'target'`, oldRevision); err != nil {
		t.Fatal(err)
	}
	// P 交集成员带池侧修改过的权重/启停/priority。
	fixture.seedProfile(t, "other", "代理-other", true)
	fixture.seedProfile(t, "third", "代理-third", true)
	seedMemberRow(t, fixture.db, "pool-p", "other", 0, 1, true, oldRevision)
	seedMemberRow(t, fixture.db, "pool-p", "target", 1, 9, false, oldRevision)
	seedMemberRow(t, fixture.db, "pool-p", "third", 2, 1, true, oldRevision)

	// 加 Q（空池 → priority=0），交集 P 属性保持。
	outcome, err := fixture.store.Patch(ctx, "target", proxyInput{
		HasPoolIDs: true, PoolIDs: []string{"pool-q", "pool-p"}, ExpectedUpdatedAt: oldRevision,
	})
	if err != nil || outcome == nil || !outcome.Mutation.Changed {
		t.Fatalf("patch intersection failed: %v %#v", err, outcome)
	}
	pMember, _ := readMemberRow(t, fixture.db, "pool-p", "target")
	if pMember.priority != 1 || pMember.weight != 9 || pMember.enabled {
		t.Fatalf("intersection attributes overwritten: %#v", pMember)
	}
	qMember, ok := readMemberRow(t, fixture.db, "pool-q", "target")
	if !ok || qMember.priority != 0 || qMember.weight != 1 || !qMember.enabled {
		t.Fatalf("empty pool append wrong: %#v %v", qMember, ok)
	}

	// Full 池已满 50：PATCH 追加必须 400 语义且整事务回滚（Q 保持，不新增）。
	for index := 0; index < 50; index++ {
		profileID := fmt.Sprintf("full-p-%02d", index)
		fixture.seedProfile(t, profileID, "满池代理"+profileID, true)
		seedMemberRow(t, fixture.db, "pool-full", profileID, index, 1, true, oldRevision)
	}
	revision := outcome.Mutation.UpdatedAt
	poolQRevision := readPoolRevision(t, fixture.db, "pool-q")
	poolFullRevision := readPoolRevision(t, fixture.db, "pool-full")
	_, err = fixture.store.Patch(ctx, "target", proxyInput{
		HasPoolIDs: true, PoolIDs: []string{"pool-p", "pool-q", "pool-full"}, ExpectedUpdatedAt: revision,
	})
	if !hasErrorCode(err, "proxy_pool_member_limit") || err.Error() != "代理池成员数量超出上限（最多 50 个）" {
		t.Fatalf("patch limit error wrong: %v", err)
	}
	if _, ok := readMemberRow(t, fixture.db, "pool-full", "target"); ok {
		t.Fatal("full pool gained member on failed patch")
	}
	if _, ok := readMemberRow(t, fixture.db, "pool-q", "target"); !ok {
		t.Fatal("failed patch removed existing Q membership")
	}
	if got := readProfileRevision(t, fixture.db, "target"); got != revision {
		t.Fatalf("failed limit patch advanced profile revision: %q %q", got, revision)
	}
	if got := readPoolRevision(t, fixture.db, "pool-q"); got != poolQRevision {
		t.Fatalf("failed limit patch touched Q: %q %q", got, poolQRevision)
	}
	if got := readPoolRevision(t, fixture.db, "pool-full"); got != poolFullRevision {
		t.Fatalf("failed limit patch touched Full: %q %q", got, poolFullRevision)
	}
}

func TestProxyListProjectsPoolsSortedByName(t *testing.T) {
	fixture := newPoolProfileFixture(t)
	fixture.seedProfile(t, "p-a", "VisibleProxy", true)
	fixture.seedProfile(t, "p-b", "OtherProxy", true)
	fixture.seedProfile(t, "p-c", "EmptyProxy", true)
	fixture.seedPool(t, "pool-z", "Zulu", true)
	fixture.seedPool(t, "pool-a", "Alpha", false)
	fixture.seedPool(t, "pool-m", "Beta", true)
	seedMemberRow(t, fixture.db, "pool-z", "p-a", 0, 1, true, "2026-11-01T00:00:00.000000Z")
	seedMemberRow(t, fixture.db, "pool-a", "p-a", 0, 1, true, "2026-11-01T00:00:00.000000Z")
	seedMemberRow(t, fixture.db, "pool-m", "p-a", 0, 1, true, "2026-11-01T00:00:00.000000Z")
	seedMemberRow(t, fixture.db, "pool-z", "p-b", 1, 1, true, "2026-11-01T00:00:00.000000Z")

	// keyword 只按代理名过滤（池名命中不返回代理）。
	result, err := fixture.store.ListPage(context.Background(), 1, 20, "Visible")
	if err != nil || len(result.Items) != 1 || result.Items[0].ID != "p-a" {
		t.Fatalf("keyword proxy filter wrong: %#v %v", result, err)
	}
	if len(result.Items[0].Pools) != 3 ||
		result.Items[0].Pools[0].ID != "pool-a" || result.Items[0].Pools[0].Enabled ||
		result.Items[0].Pools[1].ID != "pool-m" || !result.Items[0].Pools[1].Enabled ||
		result.Items[0].Pools[2].ID != "pool-z" || !result.Items[0].Pools[2].Enabled {
		t.Fatalf("list pools projection wrong: %#v", result.Items[0].Pools)
	}
	byPoolName, err := fixture.store.ListPage(context.Background(), 1, 20, "Alpha")
	if err != nil || len(byPoolName.Items) != 0 {
		t.Fatalf("keyword must not match pool names: %#v %v", byPoolName, err)
	}
	emptyResult, err := fixture.store.ListPage(context.Background(), 1, 20, "EmptyProxy")
	if err != nil || len(emptyResult.Items) != 1 || emptyResult.Items[0].Pools == nil || len(emptyResult.Items[0].Pools) != 0 {
		t.Fatalf("profile without pools must project []pools: %#v %v", emptyResult, err)
	}
	encoded, err := json.Marshal(emptyResult.Items[0])
	if err != nil || !strings.Contains(string(encoded), `"pools":[]`) {
		t.Fatalf("empty pools must marshal as [] not null: %s %v", string(encoded), err)
	}
}

func TestProxyPoolIdsRoutesResponsesLogsAndCodes(t *testing.T) {
	fixture := newProxyFixture(t)
	fixtureAuth := fixture.auth("")
	if _, err := fixture.db.Exec(`INSERT INTO juhe_business.proxy_pools (id, system_account_id, name, strategy, enabled, created_at, updated_at) VALUES
		('pool-a', 'sa-1', 'Alpha池', 'round_robin', true, '2026-09-01', '2026-09-01'),
		('pool-b', 'sa-1', 'Beta池', 'round_robin', true, '2026-09-01', '2026-09-01')`); err != nil {
		t.Fatalf("seed pools: %v", err)
	}
	// POST 带 poolIds：201 + data.pools + create 日志所属池摘要。
	recorder := httptest.NewRecorder()
	request := wjJSONRequest(t, http.MethodPost, "/__aisys__/api/proxies",
		`{"name":"路由代理","type":"http","host":"h","port":8080,"poolIds":["pool-b","pool-a"]}`, fixtureAuth)
	createHandler(recorder, request, fixture.store, fixture.sink)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("create route status wrong: %d %s", recorder.Code, recorder.Body.String())
	}
	var createEnvelope struct {
		Data ProfileSummary `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &createEnvelope); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	created := createEnvelope.Data
	if len(created.Pools) != 2 || created.Pools[0].ID != "pool-a" || created.Pools[1].ID != "pool-b" {
		t.Fatalf("POST response pools wrong: %#v", created.Pools)
	}
	if len(fixture.sink.entries) != 1 || fixture.sink.entries[0].Action != "create" {
		t.Fatalf("create log missing: %#v", fixture.sink.entries)
	}
	createPools := findLogChange(t, fixture.sink.entries[0].Changes, "pools")
	if createPools.Label != "所属代理池" || createPools.After != "Alpha池（pool-a）、Beta池（pool-b）" {
		t.Fatalf("create log pools summary wrong: %#v", createPools)
	}

	// PATCH 解绑 pool-b：200 + changed=true + pools/updatedAt + update 日志差异。
	recorder = httptest.NewRecorder()
	request = wjJSONRequest(t, http.MethodPatch, "/__aisys__/api/proxies/"+created.ID,
		`{"poolIds":["pool-a"],"expectedUpdatedAt":"`+created.UpdatedAt+`"}`, fixtureAuth)
	request.SetPathValue("id", created.ID)
	patchHandler(recorder, request, fixture.store, fixture.sink)
	if recorder.Code != http.StatusOK {
		t.Fatalf("patch route status wrong: %d %s", recorder.Code, recorder.Body.String())
	}
	var mutationEnvelope struct {
		Data ProfileMutationResult `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &mutationEnvelope); err != nil {
		t.Fatalf("decode patch: %v", err)
	}
	mutation := mutationEnvelope.Data
	if !mutation.Changed || len(mutation.Pools) != 1 || mutation.Pools[0].ID != "pool-a" || mutation.UpdatedAt == "" {
		t.Fatalf("PATCH response wrong: %#v", mutation)
	}
	if len(fixture.sink.entries) != 2 || fixture.sink.entries[1].Action != "update" {
		t.Fatalf("update log missing: %#v", fixture.sink.entries)
	}
	updatePools := findLogChange(t, fixture.sink.entries[1].Changes, "pools")
	if updatePools.Before != "Alpha池（pool-a）、Beta池（pool-b）" || updatePools.After != "Alpha池（pool-a）" {
		t.Fatalf("update log pools summary wrong: %#v", updatePools)
	}

	// PATCH poolIds 与现状相同 → changed=false，响应仍带 pools 与 updatedAt，无新日志。
	recorder = httptest.NewRecorder()
	request = wjJSONRequest(t, http.MethodPatch, "/__aisys__/api/proxies/"+created.ID,
		`{"poolIds":["pool-a"],"expectedUpdatedAt":"`+mutation.UpdatedAt+`"}`, fixtureAuth)
	request.SetPathValue("id", created.ID)
	patchHandler(recorder, request, fixture.store, fixture.sink)
	if recorder.Code != http.StatusOK {
		t.Fatalf("noop patch route status wrong: %d %s", recorder.Code, recorder.Body.String())
	}
	mutationEnvelope.Data = ProfileMutationResult{}
	if err := json.Unmarshal(recorder.Body.Bytes(), &mutationEnvelope); err != nil {
		t.Fatalf("decode noop patch: %v", err)
	}
	if mutationEnvelope.Data.Changed || mutationEnvelope.Data.UpdatedAt != mutation.UpdatedAt ||
		len(mutationEnvelope.Data.Pools) != 1 || mutationEnvelope.Data.Pools[0].ID != "pool-a" {
		t.Fatalf("noop PATCH response wrong: %#v", mutationEnvelope.Data)
	}
	if len(fixture.sink.entries) != 2 {
		t.Fatalf("noop patch must not log: %d", len(fixture.sink.entries))
	}

	// 非法 poolIds 结构/重复/空串/非数组 → 400 proxy_pool_member_invalid / 代理参数无效。
	for _, body := range []string{
		`{"poolIds":["pool-a","pool-a"],"expectedUpdatedAt":"` + mutation.UpdatedAt + `"}`,
		`{"poolIds":[""],"expectedUpdatedAt":"` + mutation.UpdatedAt + `"}`,
		`{"poolIds":"pool-a","expectedUpdatedAt":"` + mutation.UpdatedAt + `"}`,
		`{"poolIds":[1],"expectedUpdatedAt":"` + mutation.UpdatedAt + `"}`,
		`{"poolIds":null,"expectedUpdatedAt":"` + mutation.UpdatedAt + `"}`,
	} {
		recorder = httptest.NewRecorder()
		request = wjJSONRequest(t, http.MethodPatch, "/__aisys__/api/proxies/"+created.ID, body, fixtureAuth)
		request.SetPathValue("id", created.ID)
		patchHandler(recorder, request, fixture.store, fixture.sink)
		assertErrorEnvelope(t, recorder, http.StatusBadRequest, "proxy_pool_member_invalid", "代理参数无效")
	}
	// 不存在池 → 400 proxy_pool_not_found / 所属代理池不存在。
	recorder = httptest.NewRecorder()
	request = wjJSONRequest(t, http.MethodPatch, "/__aisys__/api/proxies/"+created.ID,
		`{"poolIds":["ghost"],"expectedUpdatedAt":"`+mutation.UpdatedAt+`"}`, fixtureAuth)
	request.SetPathValue("id", created.ID)
	patchHandler(recorder, request, fixture.store, fixture.sink)
	assertErrorEnvelope(t, recorder, http.StatusBadRequest, "proxy_pool_not_found", "所属代理池不存在")

	// profile PATCH CAS 冲突沿用 409 + message，不新增 code。
	recorder = httptest.NewRecorder()
	request = wjJSONRequest(t, http.MethodPatch, "/__aisys__/api/proxies/"+created.ID,
		`{"poolIds":[],"expectedUpdatedAt":"2020-01-01T00:00:00Z"}`, fixtureAuth)
	request.SetPathValue("id", created.ID)
	patchHandler(recorder, request, fixture.store, fixture.sink)
	if recorder.Code != http.StatusConflict || strings.Contains(recorder.Body.String(), `"code"`) {
		t.Fatalf("profile CAS conflict must stay 409 without code: %d %s", recorder.Code, recorder.Body.String())
	}

	// 删除仍被池引用的代理 → 409 proxy_pool_member_reference_conflict 行为不变。
	recorder = httptest.NewRecorder()
	request = wjJSONRequest(t, http.MethodDelete, "/__aisys__/api/proxies/"+created.ID, "", fixtureAuth)
	request.SetPathValue("id", created.ID)
	deleteHandler(recorder, request, fixture.store, fixture.sink)
	assertErrorEnvelope(t, recorder, http.StatusConflict, "proxy_pool_member_reference_conflict", "代理被代理池引用，请先解除成员关系")
}

func TestWriteMutationErrorPoolCodeEnvelopes(t *testing.T) {
	tests := []struct {
		err  error
		code string
		msg  string
	}{
		{&PoolMemberInvalidError{}, "proxy_pool_member_invalid", "代理参数无效"},
		{&PoolNotFoundError{}, "proxy_pool_not_found", "所属代理池不存在"},
		{&PoolMemberLimitError{}, "proxy_pool_member_limit", "代理池成员数量超出上限（最多 50 个）"},
	}
	for _, tt := range tests {
		recorder := httptest.NewRecorder()
		writeMutationError(recorder, tt.err, "fallback")
		assertErrorEnvelope(t, recorder, http.StatusBadRequest, tt.code, tt.msg)
	}
	recorder := httptest.NewRecorder()
	writeMutationError(recorder, &PoolMemberReferenceError{}, "fallback")
	assertErrorEnvelope(t, recorder, http.StatusConflict, "proxy_pool_member_reference_conflict", "代理被代理池引用，请先解除成员关系")
	recorder = httptest.NewRecorder()
	writeMutationError(recorder, ErrConflict, "fallback")
	if recorder.Code != http.StatusConflict || strings.Contains(recorder.Body.String(), `"code"`) {
		t.Fatalf("ErrConflict must not carry code: %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestParseProxyInputPoolIdsAndCreateHandlerCodedErrors(t *testing.T) {
	// 三态：缺省不设置 HasPoolIDs；[] 合法并 HasPoolIDs=true；数组 trim。
	input, message := parseProxyInput(map[string]any{
		"name": "n", "type": "http", "host": "h", "port": float64(8080),
	}, false)
	if message != "" || input.HasPoolIDs || input.PoolIDs != nil {
		t.Fatalf("absent poolIds wrong: %+v %q", input, message)
	}
	input, message = parseProxyInput(map[string]any{
		"name": "n2", "type": "http", "host": "h", "port": float64(8080), "poolIds": []any{" pool-a ", "pool-b"},
	}, false)
	if message != "" || !input.HasPoolIDs || len(input.PoolIDs) != 2 || input.PoolIDs[0] != "pool-a" {
		t.Fatalf("valid poolIds parse wrong: %+v %q", input, message)
	}
	input, message = parseProxyInput(map[string]any{
		"poolIds": []any{}, "expectedUpdatedAt": "2026-09-04T12:00:00Z",
	}, true)
	if message != "" || !input.HasPoolIDs || input.PoolIDs == nil || len(input.PoolIDs) != 0 {
		t.Fatalf("empty patch poolIds wrong: %+v %q", input, message)
	}
	// 非法形状标记 poolIDsInvalid 并给出通用 message。
	for _, value := range []any{"pool-a", []any{"a", "a"}, []any{""}, []any{float64(1)}, nil} {
		input, message = parseProxyInput(map[string]any{
			"name": "bad", "type": "http", "host": "h", "port": float64(8080), "poolIds": value,
		}, false)
		if message != "代理参数无效" || !input.poolIDsInvalid {
			t.Fatalf("invalid poolIds %v parse flags wrong: %+v %q", value, input, message)
		}
	}
	// 只有 expectedUpdatedAt 仍拒绝（at-least-one-field 规则）。
	if _, message = parseProxyInput(map[string]any{"expectedUpdatedAt": "2026-09-04T12:00:00Z"}, true); message != "代理参数无效" {
		t.Fatalf("payload-only expectedUpdatedAt must reject: %q", message)
	}

	// create handler 的 poolIds 结构错误 → 400 code proxy_pool_member_invalid。
	fixture := newProxyFixture(t)
	recorder := httptest.NewRecorder()
	request := wjJSONRequest(t, http.MethodPost, "/__aisys__/api/proxies",
		`{"name":"编码错误","type":"http","host":"h","port":8080,"poolIds":"pool-a"}`, fixture.auth(""))
	createHandler(recorder, request, fixture.store, fixture.sink)
	assertErrorEnvelope(t, recorder, http.StatusBadRequest, "proxy_pool_member_invalid", "代理参数无效")

	// create handler 缺池 → 400 code proxy_pool_not_found。
	recorder = httptest.NewRecorder()
	request = wjJSONRequest(t, http.MethodPost, "/__aisys__/api/proxies",
		`{"name":"缺池创建","type":"http","host":"h","port":8080,"poolIds":["ghost"]}`, fixture.auth(""))
	createHandler(recorder, request, fixture.store, fixture.sink)
	assertErrorEnvelope(t, recorder, http.StatusBadRequest, "proxy_pool_not_found", "所属代理池不存在")
}

func findLogChange(t *testing.T, changes []authsys.OperationLogChange, field string) authsys.OperationLogChange {
	t.Helper()
	for _, change := range changes {
		if change.Field == field {
			return change
		}
	}
	t.Fatalf("log change field %q missing: %#v", field, changes)
	return authsys.OperationLogChange{}
}

func assertErrorEnvelope(t *testing.T, recorder *httptest.ResponseRecorder, status int, code, message string) {
	t.Helper()
	if recorder.Code != status {
		t.Fatalf("status=%d want %d body=%s", recorder.Code, status, recorder.Body.String())
	}
	var payload map[string]string
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode error envelope: %v body=%s", err, recorder.Body.String())
	}
	if payload["code"] != code || payload["message"] != message {
		t.Fatalf("error envelope=%v want code=%q message=%q", payload, code, message)
	}
}
