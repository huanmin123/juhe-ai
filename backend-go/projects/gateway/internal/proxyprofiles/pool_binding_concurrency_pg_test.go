package proxyprofiles

// D1 分层锁序的 PG 门控并发矩阵（代理池设计 §4.5/§8.1，计划 B6）：
//   - 两个代理并发绑定同一池：池行 FOR UPDATE 串行，priority 不冲突；
//   - 同一代理仅 poolIds 并发 PATCH：profile FOR UPDATE/CAS 只有一个成功；
//   - 代理 PATCH 绑定池与 Delete 并发：不产生死锁，终态符合引用保护；
//   - 代理 PATCH 移除池与请求时 PGLeaseWriter.AssignLease 并发：池锁先行
//     串行，无死锁且租约/成员终态一致；
//   - 代理 poolIds PATCH 与池 PATCH 并发：池锁先行，池 CAS 409 或串行成功；
//   - 两个代理并发从同一池移除：池锁串行，剩余 priority 归一；
//   - AssignLease 与代理 DELETE 并发：无死锁且引用保护不破坏。
// 真实 PG 由 pgtestkit 门控（缺 JUHE_AI_TEST_EXTERNAL=1 跳过）。

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/proxypools"
	"github.com/huanminabc/juhe-ai/backend-go-platform/proxyresolve"
	"github.com/jackc/pgx/v5/pgconn"
)

func newConcurrencyStore(t *testing.T, fixture *poolProfileFixture) *Store {
	t.Helper()
	store, err := NewStore(Deps{
		DB:     fixture.db,
		Secret: "test-secret",
		Now:    func() time.Time { return fixture.now },
		NewID:  func(prefix string) string { return prefix + "_concurrency" },
	})
	if err != nil {
		t.Fatalf("concurrency store: %v", err)
	}
	return store
}

func isDeadlockError(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "40P01"
}

func TestProxyPatchPoolIdsConcurrentSharedPoolPG(t *testing.T) {
	fixture := newPoolProfileFixture(t)
	store := newConcurrencyStore(t, fixture)
	oldRevision := "2026-11-01T00:00:00.000000Z"
	fixture.seedPool(t, "pool-conc", "并发池", true)
	for _, profileID := range []string{"conc-a", "conc-b"} {
		fixture.seedProfile(t, profileID, "代理-"+profileID, true)
	}
	if _, err := fixture.db.Exec(`UPDATE juhe_business.proxy_profiles SET updated_at = $1 WHERE id IN ('conc-a','conc-b')`, oldRevision); err != nil {
		t.Fatalf("seed concurrent profile revisions: %v", err)
	}

	errs := make([]error, 2)
	var wg sync.WaitGroup
	for index, profileID := range []string{"conc-a", "conc-b"} {
		index, profileID := index, profileID
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[index] = store.Patch(context.Background(), profileID, proxyInput{
				HasPoolIDs: true, PoolIDs: []string{"pool-conc"}, ExpectedUpdatedAt: oldRevision,
			})
		}()
	}
	wg.Wait()
	for index, err := range errs {
		if err != nil {
			t.Fatalf("concurrent attach %d failed: %v (deadlock=%v)", index, err, isDeadlockError(err))
		}
	}
	var priorities []int
	rows, err := fixture.db.Query(`SELECT priority FROM juhe_business.proxy_pool_members WHERE pool_id = 'pool-conc' ORDER BY priority`)
	if err != nil {
		t.Fatalf("read concurrent members: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var priority int
		if err := rows.Scan(&priority); err != nil {
			t.Fatalf("scan priority: %v", err)
		}
		priorities = append(priorities, priority)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate priorities: %v", err)
	}
	if len(priorities) != 2 || priorities[0] != 0 || priorities[1] != 1 {
		t.Fatalf("concurrent attach priorities = %v, want [0 1]", priorities)
	}
}

func TestProxyPatchPoolIdsConcurrentSameProfileCASPG(t *testing.T) {
	fixture := newPoolProfileFixture(t)
	store := newConcurrencyStore(t, fixture)
	oldRevision := "2026-11-01T00:00:00.000000Z"
	fixture.seedProfile(t, "target", "代理-target", true)
	fixture.seedPool(t, "pool-a", "A", true)
	fixture.seedPool(t, "pool-b", "B", true)
	if _, err := fixture.db.Exec(`UPDATE juhe_business.proxy_profiles SET updated_at = $1 WHERE id = 'target'`, oldRevision); err != nil {
		t.Fatalf("seed target revision: %v", err)
	}

	results := make([]struct {
		outcome *patchOutcome
		err     error
	}, 2)
	var wg sync.WaitGroup
	for index, poolID := range []string{"pool-a", "pool-b"} {
		index, poolID := index, poolID
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[index].outcome, results[index].err = store.Patch(context.Background(), "target", proxyInput{
				HasPoolIDs: true, PoolIDs: []string{poolID}, ExpectedUpdatedAt: oldRevision,
			})
		}()
	}
	wg.Wait()
	successes := 0
	conflicts := 0
	winnerPool := ""
	for index, result := range results {
		if result.err == nil && result.outcome != nil {
			successes++
			if index == 0 {
				winnerPool = "pool-a"
			} else {
				winnerPool = "pool-b"
			}
			continue
		}
		if result.err == ErrConflict {
			conflicts++
			continue
		}
		t.Fatalf("concurrent same-profile result[%d] unexpected: outcome=%+v err=%v (deadlock=%v)",
			index, result.outcome, result.err, isDeadlockError(result.err))
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("concurrent same-profile successes=%d conflicts=%d, want 1/1", successes, conflicts)
	}
	if count := countInt(t, fixture.db, `SELECT COUNT(*) FROM juhe_business.proxy_pool_members WHERE proxy_profile_id = 'target'`); count != 1 {
		t.Fatalf("concurrent same-profile memberships=%d, want 1", count)
	}
	if count := countInt(t, fixture.db, `SELECT COUNT(*) FROM juhe_business.proxy_pool_members WHERE proxy_profile_id = 'target' AND pool_id = $1`, winnerPool); count != 1 {
		t.Fatalf("winner pool membership missing for %s", winnerPool)
	}
}

func TestProxyPatchPoolIdsConcurrentWithDeletePG(t *testing.T) {
	fixture := newPoolProfileFixture(t)
	store := newConcurrencyStore(t, fixture)
	oldRevision := "2026-11-01T00:00:00.000000Z"
	fixture.seedProfile(t, "target", "代理-target", true)
	fixture.seedPool(t, "pool-conc", "并发池", true)
	if _, err := fixture.db.Exec(`UPDATE juhe_business.proxy_profiles SET updated_at = $1 WHERE id = 'target'`, oldRevision); err != nil {
		t.Fatalf("seed target revision: %v", err)
	}

	var (
		patchOutcome *patchOutcome
		patchErr     error
		deleteName   string
		deleteErr    error
		wg           sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		patchOutcome, patchErr = store.Patch(context.Background(), "target", proxyInput{
			HasPoolIDs: true, PoolIDs: []string{"pool-conc"}, ExpectedUpdatedAt: oldRevision,
		})
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		deleteName, deleteErr = store.Delete(context.Background(), "target")
	}()
	wg.Wait()
	if isDeadlockError(patchErr) || isDeadlockError(deleteErr) {
		t.Fatalf("delete/attach deadlock: patch=%v delete=%v", patchErr, deleteErr)
	}
	if patchErr != nil {
		t.Fatalf("attach error: %v", patchErr)
	}
	if deleteErr != nil {
		var refErr *PoolMemberReferenceError
		if !errors.As(deleteErr, &refErr) {
			t.Fatalf("delete unexpected error: %v", deleteErr)
		}
		// 删除被引用保护拒绝：attach 必须已成功并留下成员。
		if patchOutcome == nil || !patchOutcome.Mutation.Changed {
			t.Fatalf("delete rejected by reference but attach outcome missing: %+v", patchOutcome)
		}
		if count := countInt(t, fixture.db, `SELECT COUNT(*) FROM juhe_business.proxy_pool_members WHERE proxy_profile_id = 'target'`); count != 1 {
			t.Fatalf("reference-protected delete left members=%d, want 1", count)
		}
		return
	}
	if deleteName != "代理-target" {
		t.Fatalf("delete succeeded with name %q, want 代理-target", deleteName)
	}
	// 删除先提交：attach 看到 profile 已删除，outcome 为空且无成员。
	if patchOutcome != nil && patchOutcome.Mutation.Changed {
		t.Fatalf("delete won but attach reported change: %+v", patchOutcome)
	}
	if count := countInt(t, fixture.db, `SELECT COUNT(*) FROM juhe_business.proxy_pool_members WHERE proxy_profile_id = 'target'`); count != 0 {
		t.Fatalf("delete won but members remain: %d", count)
	}
}

func TestProxyPatchPoolIdsConcurrentWithAssignLeasePG(t *testing.T) {
	fixture := newPoolProfileFixture(t)
	store := newConcurrencyStore(t, fixture)
	oldRevision := "2026-11-01T00:00:00.000000Z"
	fixture.seedProfile(t, "target", "代理-target", true)
	fixture.seedPool(t, "pool-conc", "并发池", true)
	seedMemberRow(t, fixture.db, "pool-conc", "target", 0, 1, true, oldRevision)
	if _, err := fixture.db.Exec(`UPDATE juhe_business.proxy_profiles SET updated_at = $1 WHERE id = 'target'`, oldRevision); err != nil {
		t.Fatalf("seed target revision: %v", err)
	}
	if _, err := fixture.db.Exec(`INSERT INTO juhe_business.accounts (id, name, proxy_pool_id) VALUES ('acc-conc', '租约账户', 'pool-conc')`); err != nil {
		t.Fatalf("seed lease account: %v", err)
	}
	writer, err := proxyresolve.NewPGLeaseWriter(fixture.db)
	if err != nil {
		t.Fatalf("lease writer: %v", err)
	}

	var (
		patchOutcome *patchOutcome
		patchErr     error
		lease        proxyresolve.Lease
		leaseErr     error
		wg           sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		patchOutcome, patchErr = store.Patch(context.Background(), "target", proxyInput{
			HasPoolIDs: true, PoolIDs: []string{}, ExpectedUpdatedAt: oldRevision,
		})
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		lease, leaseErr = writer.AssignLease(context.Background(), "acc-conc", "pool-conc", "target", proxyresolve.AssignmentInitial, nil)
	}()
	wg.Wait()
	if isDeadlockError(patchErr) || isDeadlockError(leaseErr) {
		t.Fatalf("assign lease/remove deadlock: patch=%v lease=%v", patchErr, leaseErr)
	}
	if patchErr != nil {
		t.Fatalf("remove member error: %v", patchErr)
	}
	if patchOutcome == nil || !patchOutcome.Mutation.Changed {
		t.Fatalf("remove member outcome missing: %+v", patchOutcome)
	}
	if leaseErr != nil && !strings.Contains(leaseErr.Error(), "proxy pool member unavailable") {
		t.Fatalf("assign lease unexpected error: %v", leaseErr)
	}
	if leaseErr == nil && (lease.ProxyProfileID != "target" || lease.PoolID != "pool-conc") {
		t.Fatalf("unexpected assigned lease: %+v", lease)
	}
	if count := countInt(t, fixture.db, `SELECT COUNT(*) FROM juhe_business.proxy_pool_members WHERE pool_id = 'pool-conc' AND proxy_profile_id = 'target'`); count != 0 {
		t.Fatalf("member remains after remove: %d", count)
	}
	if count := countInt(t, fixture.db, `SELECT COUNT(*) FROM juhe_business.account_proxy_leases WHERE account_id = 'acc-conc'`); count != 0 {
		t.Fatalf("lease remains after member removal: %d", count)
	}
}

func TestProxyPatchPoolIdsConcurrentWithNormalPatchPG(t *testing.T) {
	fixture := newPoolProfileFixture(t)
	store := newConcurrencyStore(t, fixture)
	oldRevision := "2026-11-01T00:00:00.000000Z"
	fixture.seedProfile(t, "target", "代理-target", true)
	fixture.seedPool(t, "pool-conc", "并发池", true)
	if _, err := fixture.db.Exec(`UPDATE juhe_business.proxy_profiles SET updated_at = $1 WHERE id = 'target'`, oldRevision); err != nil {
		t.Fatalf("seed target revision: %v", err)
	}
	renamed := "代理-target-改名"

	results := make([]struct {
		outcome *patchOutcome
		err     error
	}, 2)
	var wg sync.WaitGroup
	for index := range results {
		index := index
		wg.Add(1)
		go func() {
			defer wg.Done()
			input := proxyInput{ExpectedUpdatedAt: oldRevision}
			if index == 0 {
				input.HasPoolIDs = true
				input.PoolIDs = []string{"pool-conc"}
			} else {
				input.Name = &renamed
			}
			results[index].outcome, results[index].err = store.Patch(context.Background(), "target", input)
		}()
	}
	wg.Wait()
	successes := 0
	conflicts := 0
	poolWon := false
	for index, result := range results {
		if result.err == ErrConflict {
			conflicts++
			continue
		}
		if result.err != nil {
			t.Fatalf("concurrent patch result[%d] unexpected: outcome=%+v err=%v (deadlock=%v)",
				index, result.outcome, result.err, isDeadlockError(result.err))
		}
		if result.outcome == nil || !result.outcome.Mutation.Changed {
			t.Fatalf("concurrent patch winner outcome missing: %+v", result.outcome)
		}
		successes++
		poolWon = index == 0
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("concurrent pool/normal patch successes=%d conflicts=%d, want 1/1", successes, conflicts)
	}
	if revision := readProfileRevision(t, fixture.db, "target"); revision == oldRevision {
		t.Fatalf("winner updated_at did not advance: %s", revision)
	}
	var name string
	if err := fixture.db.QueryRow(`SELECT name FROM juhe_business.proxy_profiles WHERE id = 'target'`).Scan(&name); err != nil {
		t.Fatalf("read target name: %v", err)
	}
	members := countInt(t, fixture.db, `SELECT COUNT(*) FROM juhe_business.proxy_pool_members WHERE pool_id = 'pool-conc' AND proxy_profile_id = 'target'`)
	if poolWon {
		if name != "代理-target" || members != 1 {
			t.Fatalf("poolIds winner: name=%q members=%d", name, members)
		}
	} else if name != renamed || members != 0 {
		t.Fatalf("normal patch winner: name=%q members=%d", name, members)
	}
}

const concurrencySystemAccountsSchema = `CREATE TABLE IF NOT EXISTS juhe_business.system_accounts (
	id TEXT PRIMARY KEY, username TEXT NOT NULL UNIQUE, display_name TEXT NOT NULL, description TEXT,
	role TEXT NOT NULL DEFAULT 'user', status TEXT NOT NULL DEFAULT 'active', password_hash TEXT NOT NULL,
	must_change_password INTEGER NOT NULL DEFAULT 0, image_generation_enabled INTEGER NOT NULL DEFAULT 0,
	ai_account_limit INTEGER, expedited_account_limit INTEGER, request_limits_json TEXT,
	last_login_at TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL)`

func TestProxyPatchPoolIdsConcurrentWithPoolPatchPG(t *testing.T) {
	fixture := newPoolProfileFixture(t)
	store := newConcurrencyStore(t, fixture)
	oldRevision := "2026-11-01T00:00:00.000000Z"
	fixture.seedProfile(t, "target", "代理-target", true)
	fixture.seedPool(t, "pool-conc", "并发池", true)
	if _, err := fixture.db.Exec(`UPDATE juhe_business.proxy_profiles SET updated_at = $1 WHERE id = 'target'`, oldRevision); err != nil {
		t.Fatalf("seed target revision: %v", err)
	}
	if _, err := fixture.db.Exec(`UPDATE juhe_business.proxy_pools SET updated_at = $1 WHERE id = 'pool-conc'`, oldRevision); err != nil {
		t.Fatalf("seed pool revision: %v", err)
	}

	if _, err := fixture.db.Exec(concurrencySystemAccountsSchema); err != nil {
		t.Fatalf("system accounts schema: %v", err)
	}
	if _, err := fixture.db.Exec(`INSERT INTO juhe_business.system_accounts
		(id, username, display_name, role, status, password_hash, created_at, updated_at)
		VALUES ('acc-conc-admin', 'admin', '管理员', 'admin', 'active', 'x', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("seed admin: %v", err)
	}
	accountStore, err := authsys.NewAccountStore(fixture.db, modelcheckauth.Postgres, nil)
	if err != nil {
		t.Fatalf("auth account store: %v", err)
	}
	poolStore, err := proxypools.NewStore(proxypools.Deps{
		DB: fixture.db, Now: func() time.Time { return fixture.now },
		NewID: func(prefix string) string { return prefix + "_concurrency" },
	})
	if err != nil {
		t.Fatalf("pool store: %v", err)
	}
	kern := kernel.New(kernel.Options{CompressionDisabled: true})
	proxypools.Mount(kern, &authsys.Deps{Accounts: accountStore, DevAutoLoginUsername: "admin"}, poolStore, nil)
	server := httptest.NewServer(kern.Handler())
	t.Cleanup(server.Close)

	poolResult := struct {
		status int
		body   string
		err    error
	}{}
	var (
		profileOutcome *patchOutcome
		profileErr     error
		wg             sync.WaitGroup
		start          = make(chan struct{})
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		body := `{"expectedUpdatedAt":"` + oldRevision + `","name":"并发池-改名"}`
		req, err := http.NewRequest(http.MethodPatch, server.URL+"/__aisys__/api/proxy-pools/pool-conc", strings.NewReader(body))
		if err != nil {
			poolResult.err = err
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := server.Client().Do(req)
		if err != nil {
			poolResult.err = err
			return
		}
		raw, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			poolResult.err = readErr
			return
		}
		poolResult.status = resp.StatusCode
		poolResult.body = string(raw)
	}()
	go func() {
		defer wg.Done()
		<-start
		profileOutcome, profileErr = store.Patch(context.Background(), "target", proxyInput{
			HasPoolIDs: true, PoolIDs: []string{"pool-conc"}, ExpectedUpdatedAt: oldRevision,
		})
	}()
	close(start)
	wg.Wait()

	if poolResult.err != nil {
		t.Fatalf("pool patch request error: %v", poolResult.err)
	}
	if profileErr != nil {
		t.Fatalf("profile patch error (deadlock=%v): %v", isDeadlockError(profileErr), profileErr)
	}
	if profileOutcome == nil || !profileOutcome.Mutation.Changed {
		t.Fatalf("profile patch outcome missing: %+v", profileOutcome)
	}
	var poolName string
	if err := fixture.db.QueryRow(`SELECT name FROM juhe_business.proxy_pools WHERE id = 'pool-conc'`).Scan(&poolName); err != nil {
		t.Fatalf("read pool name: %v", err)
	}
	switch poolResult.status {
	case http.StatusOK:
		if poolName != "并发池-改名" {
			t.Fatalf("pool patch succeeded but name = %q", poolName)
		}
	case http.StatusConflict:
		if !strings.Contains(poolResult.body, "proxy_pool_revision_conflict") || poolName != "并发池" {
			t.Fatalf("pool patch CAS conflict unexpected: name=%q body=%s", poolName, poolResult.body)
		}
	default:
		t.Fatalf("pool patch unexpected status %d: %s", poolResult.status, poolResult.body)
	}
	if count := countInt(t, fixture.db, `SELECT COUNT(*) FROM juhe_business.proxy_pool_members WHERE pool_id = 'pool-conc' AND proxy_profile_id = 'target'`); count != 1 {
		t.Fatalf("profile member missing after pool/profile race: %d", count)
	}

	// A newly opened profile editor sees the membership. Removing the
	// member from the pool page must invalidate that editor's full poolIds.
	var profileRev, poolRev string
	if err := fixture.db.QueryRow(`SELECT to_char(updated_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"') FROM juhe_business.proxy_profiles WHERE id='target'`).Scan(&profileRev); err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.QueryRow(`SELECT to_char(updated_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"') FROM juhe_business.proxy_pools WHERE id='pool-conc'`).Scan(&poolRev); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPatch, server.URL+"/__aisys__/api/proxy-pools/pool-conc", strings.NewReader(`{"expectedUpdatedAt":"`+poolRev+`","members":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("remove member: %d", resp.StatusCode)
	}
	stale := proxyInput{HasPoolIDs: true, PoolIDs: []string{"pool-conc"}, ExpectedUpdatedAt: profileRev}
	if _, err := store.Patch(context.Background(), "target", stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale profile: %v", err)
	}
	if count := countInt(t, fixture.db, `SELECT count(*) FROM juhe_business.proxy_pool_members WHERE pool_id='pool-conc'`); count != 0 {
		t.Fatal("stale form restored removed membership")
	}
	if _, _, err := poolStore.Delete(context.Background(), "pool-conc"); err != nil {
		t.Fatal(err)
	}
	var missing *PoolNotFoundError
	if _, err := store.Patch(context.Background(), "target", stale); !errors.As(err, &missing) {
		t.Fatalf("missing pool must precede CAS: %v", err)
	}
}

func TestProxyPatchPoolIdsConcurrentRemoveSamePoolPG(t *testing.T) {
	fixture := newPoolProfileFixture(t)
	store := newConcurrencyStore(t, fixture)
	oldRevision := "2026-11-01T00:00:00.000000Z"
	fixture.seedPool(t, "pool-remove", "并发移除池", true)
	for _, profileID := range []string{"rem-a", "rem-target-1", "rem-target-2", "rem-b"} {
		fixture.seedProfile(t, profileID, "代理-"+profileID, true)
	}
	if _, err := fixture.db.Exec(`UPDATE juhe_business.proxy_profiles SET updated_at = $1 WHERE id IN ('rem-a','rem-target-1','rem-target-2','rem-b')`, oldRevision); err != nil {
		t.Fatalf("seed profile revisions: %v", err)
	}
	seedMemberRow(t, fixture.db, "pool-remove", "rem-a", 0, 1, true, oldRevision)
	seedMemberRow(t, fixture.db, "pool-remove", "rem-target-1", 1, 1, true, oldRevision)
	seedMemberRow(t, fixture.db, "pool-remove", "rem-target-2", 2, 1, true, oldRevision)
	seedMemberRow(t, fixture.db, "pool-remove", "rem-b", 3, 1, true, oldRevision)
	seedAccountForPool(t, fixture.db, "acc-rt1", "pool-remove", "rem-target-1", oldRevision)
	seedAccountForPool(t, fixture.db, "acc-rt2", "pool-remove", "rem-target-2", oldRevision)

	outcomes := make([]*patchOutcome, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for index, profileID := range []string{"rem-target-1", "rem-target-2"} {
		index, profileID := index, profileID
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			outcomes[index], errs[index] = store.Patch(context.Background(), profileID, proxyInput{
				HasPoolIDs: true, PoolIDs: []string{}, ExpectedUpdatedAt: oldRevision,
			})
		}()
	}
	close(start)
	wg.Wait()
	for index, err := range errs {
		if err != nil {
			t.Fatalf("remove target %d error (deadlock=%v): %v", index, isDeadlockError(err), err)
		}
		if outcomes[index] == nil || !outcomes[index].Mutation.Changed {
			t.Fatalf("remove target %d outcome missing: %+v", index, outcomes[index])
		}
	}
	if count := countInt(t, fixture.db, `SELECT COUNT(*) FROM juhe_business.proxy_pool_members WHERE pool_id = 'pool-remove'`); count != 2 {
		t.Fatalf("remaining members = %d, want 2", count)
	}
	if member, ok := readMemberRow(t, fixture.db, "pool-remove", "rem-a"); !ok || member.priority != 0 {
		t.Fatalf("rem-a member after concurrent remove: %#v %v", member, ok)
	}
	if member, ok := readMemberRow(t, fixture.db, "pool-remove", "rem-b"); !ok || member.priority != 1 {
		t.Fatalf("rem-b member after concurrent remove: %#v %v", member, ok)
	}
	for _, profileID := range []string{"rem-target-1", "rem-target-2"} {
		if _, ok := readMemberRow(t, fixture.db, "pool-remove", profileID); ok {
			t.Fatalf("removed target member remains: %s", profileID)
		}
	}
	if count := countInt(t, fixture.db, `SELECT COUNT(*) FROM juhe_business.account_proxy_leases WHERE pool_id = 'pool-remove'`); count != 0 {
		t.Fatalf("removed targets leases remain: %d", count)
	}
	if got := readPoolRevision(t, fixture.db, "pool-remove"); got == oldRevision {
		t.Fatalf("pool revision did not advance: %s", got)
	}
}

func TestAssignLeaseConcurrentWithProfileDeletePG(t *testing.T) {
	fixture := newPoolProfileFixture(t)
	store := newConcurrencyStore(t, fixture)
	oldRevision := "2026-11-01T00:00:00.000000Z"
	fixture.seedProfile(t, "del-target", "代理-删除并发", true)
	fixture.seedPool(t, "pool-del", "删除并发池", true)
	seedMemberRow(t, fixture.db, "pool-del", "del-target", 0, 1, true, oldRevision)
	if _, err := fixture.db.Exec(`INSERT INTO juhe_business.accounts (id, name, proxy_pool_id) VALUES ('acc-del', '删除并发账户', 'pool-del')`); err != nil {
		t.Fatalf("seed account: %v", err)
	}
	writer, err := proxyresolve.NewPGLeaseWriter(fixture.db)
	if err != nil {
		t.Fatalf("lease writer: %v", err)
	}

	var (
		deleteName string
		deleteErr  error
		lease      proxyresolve.Lease
		leaseErr   error
		wg         sync.WaitGroup
		start      = make(chan struct{})
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		deleteName, deleteErr = store.Delete(context.Background(), "del-target")
	}()
	go func() {
		defer wg.Done()
		<-start
		lease, leaseErr = writer.AssignLease(context.Background(), "acc-del", "pool-del", "del-target", proxyresolve.AssignmentInitial, nil)
	}()
	close(start)
	wg.Wait()

	if isDeadlockError(deleteErr) || isDeadlockError(leaseErr) {
		t.Fatalf("delete/lease deadlock: delete=%v lease=%v", deleteErr, leaseErr)
	}
	var refErr *PoolMemberReferenceError
	if !errors.As(deleteErr, &refErr) {
		t.Fatalf("delete must be rejected by pool member reference, got name=%q err=%v", deleteName, deleteErr)
	}
	if leaseErr != nil {
		t.Fatalf("assign lease error: %v", leaseErr)
	}
	if lease.ProxyProfileID != "del-target" || lease.PoolID != "pool-del" {
		t.Fatalf("unexpected lease: %+v", lease)
	}
	if count := countInt(t, fixture.db, `SELECT COUNT(*) FROM juhe_business.proxy_profiles WHERE id = 'del-target'`); count != 1 {
		t.Fatalf("profile removed despite reference guard: %d", count)
	}
	if count := countInt(t, fixture.db, `SELECT COUNT(*) FROM juhe_business.account_proxy_leases WHERE account_id = 'acc-del'`); count != 1 {
		t.Fatalf("lease missing after delete/lease race: %d", count)
	}
}
