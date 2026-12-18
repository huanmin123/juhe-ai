package accounts

// D1 分层锁序的账户侧 PG 并发矩阵（计划 B6）：
//   - 账户绑停用池与代理 poolIds PATCH 并发：池锁先行、账户仍 400 拒绝；
//   - 账户改绑池与代理 PATCH 加入/切换池并发：池锁串行、租约与成员一致；
//   - 账户解绑（proxyPoolId:null）与代理 PATCH 移除成员并发：无死锁且租约/成员清理一致。
// 真实 PG 由 pgtestkit 门控（缺 JUHE_AI_TEST_EXTERNAL=1 跳过）。
// 账户侧走真实 HTTP 路由（含 expectedConfigRevision/PATCH 解析与事务），
// 代理侧挂真实 proxyprofiles HTTP 路由共享同一隔离库。

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/proxyprofiles"
)

func concurrencyProfileRevision(t *testing.T, db *sql.DB, id string) string {
	t.Helper()
	var revision string
	if err := db.QueryRow(`SELECT to_char(updated_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
		FROM juhe_business.proxy_profiles WHERE id = $1`, id).Scan(&revision); err != nil {
		t.Fatalf("read profile revision %s: %v", id, err)
	}
	return revision
}

func concurrencyCookieHeader(env *testEnv) string {
	env.mu.Lock()
	defer env.mu.Unlock()
	parts := make([]string, 0, len(env.jar))
	for name, value := range env.jar {
		parts = append(parts, name+"="+value)
	}
	return strings.Join(parts, "; ")
}

func concurrencyHTTPRequest(client *http.Client, url, cookie, method, body string) (int, string, error) {
	request, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if cookie != "" {
		request.Header.Set("Cookie", cookie)
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, "", err
	}
	raw, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr != nil {
		return 0, "", readErr
	}
	return response.StatusCode, string(raw), nil
}

func concurrencyProxyPatchBody(expectedUpdatedAt string, poolIDs []string) string {
	body, _ := json.Marshal(map[string]any{"expectedUpdatedAt": expectedUpdatedAt, "poolIds": poolIDs})
	return string(body)
}

func concurrencyAccountPatchBody(revision int, poolID *string) string {
	payload := map[string]any{"expectedConfigRevision": revision}
	if poolID == nil {
		payload["proxyPoolId"] = nil
	} else {
		payload["proxyPoolId"] = *poolID
	}
	body, _ := json.Marshal(payload)
	return string(body)
}

type concurrencyHTTPResult struct {
	status int
	body   string
	err    error
}

func TestAccountPoolBindingConcurrentWithProxyPatchPG(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	seedProxyPoolFixture(t, env, adminID, "prof-a", "代理A", true, "", "pool-a", "池A", "round_robin", true, true, 0, 1)
	seedProxyPoolFixture(t, env, adminID, "prof-b", "代理B", true, "", "pool-b", "池B", "round_robin", true, true, 0, 1)
	seedProxyPoolFixture(t, env, adminID, "prof-off", "停用代理", true, "", "pool-off", "停用池", "round_robin", false, true, 0, 1)

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", poolCreatePayload("concurrent-account", "pool-a"))
	if code != http.StatusCreated {
		t.Fatalf("create account: %d %v", code, payload)
	}
	accountID := dataMap(t, payload)["id"].(string)
	cookie := concurrencyCookieHeader(env)

	proxyDeps := *env.deps
	proxyDeps.DevAutoLoginUsername = "root"
	sequence := 0
	store, err := proxyprofiles.NewStore(proxyprofiles.Deps{
		DB: env.db, Secret: testSecret, Now: time.Now,
		NewID: func(prefix string) string { sequence++; return prefix + "_concurrent" },
	})
	if err != nil {
		t.Fatalf("proxyprofiles store: %v", err)
	}
	kern := kernel.New(kernel.Options{CompressionDisabled: true})
	proxyprofiles.Mount(kern, &proxyDeps, store, env.sink)
	proxyServer := httptest.NewServer(kern.Handler())
	t.Cleanup(proxyServer.Close)

	runRace := func(t *testing.T, accountBody, profileID string, poolIDs []string) (concurrencyHTTPResult, concurrencyHTTPResult) {
		t.Helper()
		profileBody := concurrencyProxyPatchBody(concurrencyProfileRevision(t, env.db, profileID), poolIDs)
		var accountResult, profileResult concurrencyHTTPResult
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			accountResult.status, accountResult.body, accountResult.err = concurrencyHTTPRequest(
				http.DefaultClient, env.server.URL+"/__aisys__/api/accounts/"+accountID,
				cookie, http.MethodPatch, accountBody)
		}()
		go func() {
			defer wg.Done()
			<-start
			profileResult.status, profileResult.body, profileResult.err = concurrencyHTTPRequest(
				proxyServer.Client(), proxyServer.URL+"/__aisys__/api/proxies/"+profileID,
				"", http.MethodPatch, profileBody)
		}()
		close(start)
		wg.Wait()
		return accountResult, profileResult
	}

	t.Run("bind_disabled_pool", func(t *testing.T) {
		disabledPool := "pool-off"
		accountResult, profileResult := runRace(t, concurrencyAccountPatchBody(1, &disabledPool), "prof-off", []string{})
		if accountResult.err != nil || profileResult.err != nil {
			t.Fatalf("request error: account=%v profile=%v", accountResult.err, profileResult.err)
		}
		if accountResult.status != http.StatusBadRequest || !strings.Contains(accountResult.body, "proxy_pool_disabled") {
			t.Fatalf("disabled pool bind must be 400 proxy_pool_disabled: %d %s", accountResult.status, accountResult.body)
		}
		if profileResult.status != http.StatusOK {
			t.Fatalf("profile patch failed: %d %s", profileResult.status, profileResult.body)
		}
		if got := env.queryCell(t, `SELECT proxy_pool_id FROM accounts WHERE id = ?`, accountID); got != "pool-a" {
			t.Fatalf("failed bind changed account pool: %q", got)
		}
		assertPoolLease(t, env, accountID, "pool-a", "prof-a", "initial")
	})

	t.Run("rebind", func(t *testing.T) {
		reboundPool := "pool-b"
		accountResult, profileResult := runRace(t, concurrencyAccountPatchBody(1, &reboundPool), "prof-a", []string{"pool-b"})
		if accountResult.err != nil || profileResult.err != nil {
			t.Fatalf("request error: account=%v profile=%v", accountResult.err, profileResult.err)
		}
		if accountResult.status != http.StatusOK {
			t.Fatalf("account rebind failed: %d %s", accountResult.status, accountResult.body)
		}
		if profileResult.status != http.StatusOK {
			t.Fatalf("profile patch failed: %d %s", profileResult.status, profileResult.body)
		}
		if got := env.queryCell(t, `SELECT proxy_pool_id FROM accounts WHERE id = ?`, accountID); got != "pool-b" {
			t.Fatalf("account proxy_pool_id after rebind: %q", got)
		}
		if got := env.queryCell(t, `SELECT pool_id FROM account_proxy_leases WHERE account_id = ?`, accountID); got != "pool-b" {
			t.Fatalf("lease pool after rebind: %q", got)
		}
		if got := env.queryCell(t, `SELECT COUNT(*) FROM account_proxy_leases lease
			JOIN proxy_pool_members member ON member.pool_id = lease.pool_id AND member.proxy_profile_id = lease.proxy_profile_id
			WHERE lease.account_id = ? AND lease.pool_id = 'pool-b'`, accountID); got != "1" {
			t.Fatalf("lease member must exist in pool-b: %s", got)
		}
	})

	t.Run("unbind", func(t *testing.T) {
		accountResult, profileResult := runRace(t, concurrencyAccountPatchBody(2, nil), "prof-b", []string{})
		if accountResult.err != nil || profileResult.err != nil {
			t.Fatalf("request error: account=%v profile=%v", accountResult.err, profileResult.err)
		}
		if accountResult.status != http.StatusOK {
			t.Fatalf("account unbind failed: %d %s", accountResult.status, accountResult.body)
		}
		if profileResult.status != http.StatusOK {
			t.Fatalf("profile patch failed: %d %s", profileResult.status, profileResult.body)
		}
		if got := env.queryCell(t, `SELECT COALESCE(proxy_pool_id, '') FROM accounts WHERE id = ?`, accountID); got != "" {
			t.Fatalf("account pool after unbind: %q", got)
		}
		if got := env.queryCell(t, `SELECT COUNT(*) FROM account_proxy_leases WHERE account_id = ?`, accountID); got != "0" {
			t.Fatalf("lease remains after unbind: %s", got)
		}
		if got := env.queryCell(t, `SELECT COUNT(*) FROM proxy_pool_members WHERE pool_id = 'pool-b' AND proxy_profile_id = 'prof-b'`); got != "0" {
			t.Fatalf("prof-b member remains after remove: %s", got)
		}
		if got := env.queryCell(t, `SELECT priority FROM proxy_pool_members WHERE pool_id = 'pool-b' AND proxy_profile_id = 'prof-a'`); got != "0" {
			t.Fatalf("remaining prof-a priority not normalized: %s", got)
		}
	})
}
