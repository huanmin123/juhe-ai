//go:build windows

package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountbalance"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
	"github.com/huanminabc/juhe-ai/backend-go-platform/proxyresolve"
)

func TestManualBalancePoolTransport(t *testing.T) {
	ctx := context.Background()
	var hits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if !r.URL.IsAbs() || r.URL.Host != "127.0.0.1:1" {
			t.Errorf("expected an HTTP proxy request")
		}
		fmt.Fprint(w, `{"unit":"USD","remaining":"12.5"}`)
	}))
	defer proxy.Close()
	candidate := w1zSealedCandidate(t, accounts.Credentials{"api_key": "sk-test", "base_url": "http://127.0.0.1:1"})
	candidate.ProxyPoolID = sql.NullString{String: "pool", Valid: true}
	target := proxyresolve.Target{Kind: proxyresolve.KindPoolMember, PoolID: "pool", MemberProfileID: "a", Generation: 7, URL: proxy.URL}
	var resolveErr error
	r := &gatewayManualBalanceRefresher{secret: w1zRefreshSecret, now: time.Now, resolveProxy: func(context.Context, string) (proxyresolve.Target, error) { return target, resolveErr }}
	input, err := r.buildManualInput(ctx, candidate)
	if err != nil || input.Proxy == nil || input.ProxyPoolID != "pool" || input.ProxyMemberProfileID != "a" || input.ProxyLeaseGeneration != 7 {
		t.Fatalf("frozen proxy: %v", err)
	}
	result, err := accountbalance.ExecuteAccountBalanceQuery(ctx, input, accountbalance.QueryOptions{Secret: w1zRefreshSecret})
	if err != nil || hits.Load() != 1 || result.Snapshot.Status != accountbalance.StatusFresh || result.Snapshot.InputDigest == "" {
		t.Fatalf("proxy hits=%d status=%q err=%v", hits.Load(), result.Snapshot.Status, err)
	}
	for _, bad := range []proxyresolve.Target{{Kind: proxyresolve.KindDirect}, {UnavailableCode: proxyresolve.CodeProxyPoolUnavailable}, {Kind: proxyresolve.KindPoolMember, PoolID: "other", MemberProfileID: "b", Generation: 8, URL: proxy.URL}} {
		target = bad
		if _, err := r.RefreshManual(ctx, candidate); !errors.Is(err, accounts.ErrBalanceProxyUnavailable) {
			t.Fatalf("expected business refusal: %v", err)
		}
	}
	resolveErr = errors.New("test database failure")
	if _, err := r.RefreshManual(ctx, candidate); !errors.Is(err, resolveErr) {
		t.Fatalf("resolver error: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatal("unavailable proxy attempted outbound request")
	}
}

func TestManualBalancePoolRefreshPG(t *testing.T) {
	db := pgtestkit.NewTestDatabase(t).DB
	w1uFinalEnsureBalanceJobsSchema(t, db)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE SCHEMA IF NOT EXISTS juhe_business;
        CREATE TABLE juhe_business.system_accounts (
            id TEXT PRIMARY KEY, username TEXT NOT NULL UNIQUE, display_name TEXT NOT NULL, description TEXT,
            role TEXT NOT NULL DEFAULT 'user', status TEXT NOT NULL DEFAULT 'active', password_hash TEXT NOT NULL,
            must_change_password INTEGER NOT NULL DEFAULT 0, image_generation_enabled INTEGER NOT NULL DEFAULT 0,
            ai_account_limit INTEGER, expedited_account_limit INTEGER, request_limits_json TEXT,
            last_login_at TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
        INSERT INTO juhe_business.system_accounts(id,username,display_name,role,password_hash,created_at,updated_at)
            VALUES ('sys','test-admin','Test','admin','x','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z');
        CREATE TABLE juhe_business.accounts(id text PRIMARY KEY,system_account_id text,connection_driver_code text,status text,schedulable integer,config_revision bigint,dispatch_revision bigint,credentials_encrypted text,credential_fingerprint text,balance_query_config_json text,balance_query_next_refresh_at text,proxy_pool_id text,authorization_instance_source_account_id text,authorization_instance_authorization_id text,deleted_at text,balance_query_enabled integer);
        CREATE TABLE juhe_business.proxy_pools(id text PRIMARY KEY,name text,strategy text,enabled boolean);
        CREATE TABLE juhe_business.proxy_profiles(id text PRIMARY KEY,name text,type text,host text,port integer,username text,password_encrypted text,enabled boolean,test_status text);
        CREATE TABLE juhe_business.proxy_pool_members(pool_id text,proxy_profile_id text,priority integer,weight integer,enabled boolean);
        CREATE TABLE juhe_business.account_proxy_leases(account_id text PRIMARY KEY,pool_id text,proxy_profile_id text,generation bigint,assignment_reason text);
        INSERT INTO juhe_business.proxy_pools VALUES('pool','pool','round_robin',true);
        INSERT INTO juhe_business.proxy_pool_members VALUES ('pool','a',0,1,true),('pool','b',1,1,true);`)
	var hits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !r.URL.IsAbs() || r.URL.Host != "127.0.0.1:1" {
			t.Error("expected proxy request")
		}
		var q string
		switch hits.Add(1) {
		case 1:
			q = `UPDATE juhe_business.account_proxy_leases SET proxy_profile_id='b',generation=2`
		case 2:
			q = `UPDATE juhe_business.account_proxy_leases SET generation=3`
		case 3:
			q = `UPDATE juhe_business.proxy_profiles SET test_status='failed' WHERE id='b'`
		}
		if q != "" {
			if _, err := db.Exec(q); err != nil {
				t.Errorf("invalidate lease: %v", err)
			}
		}
		fmt.Fprint(w, `{"unit":"USD","remaining":"12.5"}`)
	}))
	defer proxy.Close()
	u, _ := url.Parse(proxy.URL)
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		exec(`INSERT INTO juhe_business.proxy_profiles VALUES($1,$1,'http',$2,$3,NULL,NULL,true,'unknown')`, id, u.Hostname(), port)
	}
	sealed := w1zSealedCandidate(t, accounts.Credentials{"api_key": "sk-test", "base_url": "http://127.0.0.1:1"})
	exec(`INSERT INTO juhe_business.accounts VALUES($1,'sys','gpt','active',1,1,1,$2,NULL,$3,NULL,'pool',NULL,NULL,NULL,1)`, sealed.ID, sealed.CredentialsEnvelope, sealed.ConfigJSON)
	as, err := accounts.NewStore(db, w1zRefreshSecret, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	composed := &composition{db: db}
	cfg := runtimeConfig{Secret: w1zRefreshSecret, UpstreamURLSecurity: UpstreamURLSecurityConfig{AllowPrivateBaseUrls: true}}
	if err := wireInProcessBalanceAndCatalogRefresh(composed, cfg, as, nil); err != nil {
		t.Fatal(err)
	}
	for _, shutdown := range composed.shutdowns {
		t.Cleanup(shutdown)
	}
	if as.BalanceRefresherPort() == nil {
		t.Fatal("manual balance port not wired")
	}
	auth := schedulingPreferencesWiringAuth(t, db)
	auth.DevAutoLoginUsername = "test-admin"
	k := kernel.New(kernel.Options{CompressionDisabled: true})
	(&accounts.Deps{Store: as, Auth: auth}).Mount(k)
	handler := k.Handler()
	refresh := func(status int, want string, count int32) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/__aisys__/api/accounts/"+sealed.ID+"/balance/refresh", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		body := rec.Body.String()
		if rec.Code != status || !strings.Contains(body, want) || hits.Load() != count || (status != http.StatusOK && strings.Contains(body, "12.5")) {
			t.Fatalf("manual balance: got status=%d hits=%d, want status=%d hits=%d and %q", rec.Code, hits.Load(), status, count, want)
		}
	}
	refresh(http.StatusBadRequest, accounts.ErrBalanceProxyUnavailable.Error(), 0)
	exec(`INSERT INTO juhe_business.account_proxy_leases VALUES($1,'pool','a',1,'initial')`, sealed.ID)
	for n := 1; n <= 3; n++ {
		refresh(http.StatusConflict, "账户余额配置已变化", int32(n))
		var total int
		if err := db.QueryRow(`SELECT (SELECT count(*) FROM juhe_jobs.account_balance_outcomes)+(SELECT count(*) FROM juhe_jobs.account_balance_snapshots)`).Scan(&total); err != nil || total != 0 {
			t.Fatalf("stale persisted: %d %v", total, err)
		}
	}
	refresh(http.StatusBadRequest, accounts.ErrBalanceProxyUnavailable.Error(), 3)
	exec(`UPDATE juhe_business.proxy_profiles SET test_status='unknown', password_encrypted='invalid' WHERE id='b'`)
	refresh(http.StatusInternalServerError, "服务器内部错误", 3)
	exec(`UPDATE juhe_business.proxy_profiles SET password_encrypted=NULL WHERE id='b'`)
	// 并发编辑分别占用两次复核需要的行。不能持有池锁等待账户锁。
	for i, query := range []string{
		"SELECT id FROM juhe_business.proxy_pools WHERE id='pool' FOR UPDATE",
		"SELECT id FROM juhe_business.accounts FOR UPDATE",
	} {
		func() {
			holder, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback()
			if _, err := holder.Exec(query); err != nil {
				t.Fatal(err)
			}
			refresh(http.StatusConflict, "正在更新，请稍后重试", int32(4+i))
			var total int
			if err := db.QueryRow(`SELECT (SELECT count(*) FROM juhe_jobs.account_balance_outcomes)+(SELECT count(*) FROM juhe_jobs.account_balance_snapshots)`).Scan(&total); err != nil || total != 0 {
				t.Fatalf("busy persisted: %d %v", total, err)
			}
		}()
	}
	refresh(http.StatusOK, "12.5", 6)
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM juhe_jobs.account_balance_outcomes WHERE committed`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("committed: %d %v", count, err)
	}
}
