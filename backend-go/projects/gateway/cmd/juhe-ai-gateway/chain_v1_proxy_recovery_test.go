package main

// T330 链级回归：连接级代理失败跨分组记忆 → 强制可恢复重入撤销 → 真实重拨
// 成功。用请求时池目标解析替身在同一 profile 上轮换“死→活”代理 URL，避免
// 依赖真实代理自愈或 sleep 竞态。
//
// 断言：后备组同代理账户首轮被 proxy:skipped（不真实拨号），强制重入后使用
// 解析出的活代理完成真实拨号并成功；活代理命中恰好 1 次。

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
)

// forwardTestProxy 是测试用 HTTP 转发代理：绝对 URI 请求直接转发；CONNECT
// 请求建立隧道。命中计数用于证明后备组账户是否真实拨号。
type forwardTestProxy struct {
	listener net.Listener
	mu       sync.Mutex
	hits     int
}

func startForwardTestProxy(t *testing.T) (*forwardTestProxy, string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen forward proxy: %v", err)
	}
	proxy := &forwardTestProxy{listener: listener}
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			go proxy.serve(conn)
		}
	}()
	t.Cleanup(func() { _ = listener.Close() })
	return proxy, listener.Addr().String()
}

func (p *forwardTestProxy) serve(conn net.Conn) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	request, err := http.ReadRequest(reader)
	if err != nil {
		return
	}
	p.mu.Lock()
	p.hits++
	p.mu.Unlock()
	if request.Method == http.MethodConnect {
		target, dialErr := net.Dial("tcp", request.Host)
		if dialErr != nil {
			_, _ = io.WriteString(conn, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
			return
		}
		defer target.Close()
		if _, err := io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n"); err != nil {
			return
		}
		done := make(chan struct{}, 2)
		go func() { _, _ = io.Copy(target, reader); done <- struct{}{} }()
		go func() { _, _ = io.Copy(conn, target); done <- struct{}{} }()
		<-done
		return
	}
	request.RequestURI = ""
	response, err := http.DefaultTransport.RoundTrip(request)
	if err != nil {
		_, _ = io.WriteString(conn, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
		return
	}
	defer response.Body.Close()
	_ = response.Write(conn)
}

func (p *forwardTestProxy) Hits() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hits
}

// closingProxy 接受连接后立即关闭并计数。用于证明后备组同代理账户首轮被
// 请求级记忆跳过：若跳过失效，该账户会真实拨到该端口并拿到握手级终态，
// 而不是继续到强制重入后的活代理。
type closingProxy struct {
	listener net.Listener
	mu       sync.Mutex
	hits     int
}

func startClosingProxy(t *testing.T) (*closingProxy, string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen closing proxy: %v", err)
	}
	proxy := &closingProxy{listener: listener}
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			proxy.mu.Lock()
			proxy.hits++
			proxy.mu.Unlock()
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() { _ = listener.Close() })
	return proxy, listener.Addr().String()
}

func (p *closingProxy) Hits() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hits
}

// t330ProxyTargetResolver 在同一 profile 上按调用次数轮换代理 URL：主组
// 账户恒死代理；后备组账户首轮为“接受即关”探针（证明记忆跳过）、第二轮为
// 活代理（证明强制重入后真实重拨）。
type t330ProxyTargetResolver struct {
	mu           sync.Mutex
	calls        map[string]int
	profileID    string
	deadURL      string
	skipProbeURL string
	liveURL      string
}

func (r *t330ProxyTargetResolver) ResolveAccountProxyTarget(_ context.Context, account gatewaydispatch.AccountCandidate) (gatewaydispatch.AccountCandidate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.calls == nil {
		r.calls = map[string]int{}
	}
	r.calls[account.ID]++
	profileID := r.profileID
	proxyURL := r.deadURL
	if account.ID == "acc_t330_fb" {
		if r.calls[account.ID] > 1 {
			proxyURL = r.liveURL
		} else {
			proxyURL = r.skipProbeURL
		}
	}
	account.ProxyProfileID = &profileID
	account.ProxyURL = &proxyURL
	return account, nil
}

func (r *t330ProxyTargetResolver) Calls(accountID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls[accountID]
}

func TestGatewayChainConnectProxyRecoveryAfterForcedReentry(t *testing.T) {
	fixture := newChainFixture(t)
	shortenChainWaitBudgets(t, fixture)
	now := "2026-09-04T00:00:00.000Z"

	var directHits int
	var directMu sync.Mutex
	directUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		directMu.Lock()
		directHits++
		directMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-t330","object":"chat.completion","model":"gpt-test","choices":[{"index":0,"message":{"role":"assistant","content":"强制重入后重拨成功"},"finish_reason":"stop"}]}`))
	}))
	defer directUpstream.Close()

	liveProxy, liveProxyAddr := startForwardTestProxy(t)
	skipProbe, skipProbeAddr := startClosingProxy(t)
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen dead proxy placeholder: %v", err)
	}
	deadProxyAddr := closed.Addr().String()
	_ = closed.Close()

	seed := func(query string, args ...any) {
		t.Helper()
		if _, err := fixture.db.Exec(fixtureBind(query), args...); err != nil {
			t.Fatalf("seed: %v: %v", query, err)
		}
	}

	// 主组账户：由解析替身提供同一个死代理 profile。
	chainPointAccountAtUpstream(t, fixture.db, fixture.accountID, directUpstream.URL)

	// 后备组：同 profile 的同代理账户优先。
	seed(`INSERT INTO groups (id, system_account_id, enabled, group_type) VALUES ('group_t330', ?, 1, 'personal')`, fixture.systemAccount)
	proxyCredentials := mustEncryptCredentials(t, map[string]any{"api_key": "sk-upstream-account-key", "base_url": directUpstream.URL})
	seed(`INSERT INTO accounts (id, system_account_id, name, status, schedulable, credentials_encrypted, deleted_at, health_check_supported_model_id)
		VALUES ('acc_t330_fb', ?, 'T330 后备同代理账户', 'active', 1, ?, NULL, 'mdl_gpt-test')`,
		fixture.systemAccount, proxyCredentials)
	seed(`INSERT INTO group_accounts (group_id, system_account_id, account_id, enabled, local_priority, created_at)
		VALUES ('group_t330', ?, 'acc_t330_fb', 1, 0, ?)`, fixture.systemAccount, now)
	seed(`INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, created_at) VALUES ('acc_t330_fb', 'mdl_gpt-test', 'gpt-test', 'exact', ?)`, now)
	chainSeedAccountConnection(t, fixture.db, "acc_t330_fb", directUpstream.URL)
	seed(`INSERT INTO route_strategy_groups (id, route_strategy_id, system_account_id, group_id, priority, weight, status, created_at)
		VALUES ('rsg_t330', 'rs_1', ?, 'group_t330', 1, 1, 'active', ?)`, fixture.systemAccount, now)

	chain, shutdown, err := composeGatewayChain(chainSmokeDeps(t, fixture, gatewaypreauth.SystemClock{}, filepath.Join(t.TempDir(), "spool")))
	if err != nil {
		t.Fatalf("compose gateway chain: %v", err)
	}
	defer shutdown()
	resolver := &t330ProxyTargetResolver{
		profileID:    "proxy_t330_shared",
		deadURL:      "http://" + deadProxyAddr,
		skipProbeURL: "http://" + skipProbeAddr,
		liveURL:      "http://" + liveProxyAddr,
	}
	chain.engine.ProxyTargets = resolver
	server := httptest.NewServer(chain)
	defer server.Close()

	status, raw := chainV1ChatRequest(t, server.URL, fixture.apiKeySecret,
		`{"model":"gpt-test","messages":[{"role":"user","content":"你好"}]}`)
	if status != http.StatusOK {
		t.Fatalf("status=%d want 200 after forced reentry redial: %s", status, raw)
	}
	if !strings.Contains(raw, "强制重入后重拨成功") {
		t.Fatalf("redial content missing: %s", raw)
	}
	if mainCalls := resolver.Calls(fixture.accountID); mainCalls != 1 {
		t.Fatalf("主组解析调用=%d want 1（主组只应首轮尝试一次）", mainCalls)
	}
	if fallbackCalls := resolver.Calls("acc_t330_fb"); fallbackCalls != 2 {
		t.Fatalf("后备组解析调用=%d want 2（首轮记忆跳过 + 强制重入重拨）", fallbackCalls)
	}
	if hits := skipProbe.Hits(); hits != 0 {
		t.Fatalf("首轮 skip 探针命中=%d want 0（后备组同代理账户必须被 proxy:skipped，不得真实拨号）", hits)
	}
	if hits := liveProxy.Hits(); hits != 1 {
		t.Fatalf("活代理命中=%d want 1（首轮 proxy:skipped 不得真实拨号）", hits)
	}
	directMu.Lock()
	defer directMu.Unlock()
	if directHits != 1 {
		t.Fatalf("上游命中=%d want 1", directHits)
	}
}
