package main

// T324 链面回归：请求级代理记忆必须跨分组 fallback 生效。
//
// 主组账户与 fallback 组首选账户绑定同一个代理档案；主组经代理 CONNECT
// 收到 407（代理级终态）后，fallback 组的同代理账户不得再次真实拨号，只有
// 同组的下一个直连账户成功。代理命中数恰好 1 是“记忆跨组传递且读取顺序
// 正确”的直接证据。

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
)

// connectRejectProxy 是只处理 CONNECT 的最小 HTTP 代理：读取请求行后按固定
// 状态码拒绝隧道。命中计数用于断言请求级代理记忆是否阻止了重复拨号。
type connectRejectProxy struct {
	listener net.Listener
	status   int
	mu       sync.Mutex
	hits     int
}

func startConnectRejectProxy(t *testing.T, status int) (*connectRejectProxy, string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen proxy: %v", err)
	}
	proxy := &connectRejectProxy{listener: listener, status: status}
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

func (p *connectRejectProxy) serve(conn net.Conn) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	line, err := reader.ReadString('\n')
	if err != nil {
		return
	}
	if strings.HasPrefix(line, "CONNECT ") {
		p.mu.Lock()
		p.hits++
		p.mu.Unlock()
	}
	_, _ = fmt.Fprintf(conn, "HTTP/1.1 %d %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n",
		p.status, http.StatusText(p.status))
}

func (p *connectRejectProxy) Hits() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hits
}

// TestGatewayChainFallbackSharedProxySkipsSecondDial 锁定 T324：代理记忆是
// v1DispatchLoop 的请求级状态，不随 fallback 切组丢失；代理级终态（407）
// 对同一代理档案的所有账户生效，目标级拒绝才按 host 收窄。
func TestGatewayChainFallbackSharedProxySkipsSecondDial(t *testing.T) {
	fixture := newChainFixture(t)
	shortenChainWaitBudgets(t, fixture)
	now := "2026-09-04T00:00:00.000Z"

	proxy, proxyAddr := startConnectRejectProxy(t, http.StatusProxyAuthRequired)
	proxyHost, proxyPortText, err := net.SplitHostPort(proxyAddr)
	if err != nil {
		t.Fatalf("split proxy address: %v", err)
	}
	proxyPort, err := strconv.Atoi(proxyPortText)
	if err != nil {
		t.Fatalf("parse proxy port: %v", err)
	}

	var directHits atomic.Int64
	directUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		directHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-fallback-direct","object":"chat.completion","model":"gpt-test","choices":[{"index":0,"message":{"role":"assistant","content":"fallback 直连内容"},"finish_reason":"stop"}]}`))
	}))
	defer directUpstream.Close()

	seed := func(query string, args ...any) {
		t.Helper()
		if _, err := fixture.db.Exec(fixtureBind(query), args...); err != nil {
			t.Fatalf("seed: %v: %v", query, err)
		}
	}

	seed(`INSERT INTO proxy_profiles (id, name, type, host, port, username, password_encrypted, enabled, created_at, updated_at)
		VALUES ('proxy_reject', '拒绝隧道代理', 'http', ?, ?, NULL, NULL, TRUE, ?, ?)`, proxyHost, proxyPort, now, now)
	seed(`INSERT INTO proxy_pools (id, system_account_id, name, strategy, enabled, created_at, updated_at)
		VALUES ('pool_reject', ?, '拒绝隧道代理池', 'round_robin', TRUE, ?, ?)`, fixture.systemAccount, now, now)
	seed(`INSERT INTO proxy_pool_members (pool_id, proxy_profile_id, priority, weight, enabled, created_at, updated_at)
		VALUES ('pool_reject', 'proxy_reject', 0, 1, TRUE, ?, ?)`, now, now)

	// 主组账户绑定坏代理池；CONNECT 在 TLS 之前被拒绝，目标地址不会真实连接。
	seed(`UPDATE accounts SET proxy_pool_id = 'pool_reject' WHERE id = ?`, fixture.accountID)
	chainPointAccountAtUpstream(t, fixture.db, fixture.accountID, "https://127.0.0.1:9/v1")

	// fallback 组：同代理池账户优先（local_priority 0），直连账户兜底（1）。
	seed(`INSERT INTO groups (id, system_account_id, enabled, group_type) VALUES ('group_fb', ?, 1, 'personal')`, fixture.systemAccount)
	proxyCredentials := mustEncryptCredentials(t, map[string]any{"api_key": "sk-upstream-account-key", "base_url": "https://127.0.0.1:9/v1"})
	seed(`INSERT INTO accounts (id, system_account_id, name, status, schedulable, credentials_encrypted, proxy_pool_id, deleted_at, health_check_supported_model_id)
		VALUES ('acc_fb_proxy', ?, 'fallback 同代理账户', 'active', 1, ?, 'pool_reject', NULL, 'mdl_gpt-test')`,
		fixture.systemAccount, proxyCredentials)
	seed(`INSERT INTO account_proxy_leases (account_id, pool_id, proxy_profile_id, assignment_reason, assigned_at, updated_at)
		VALUES (?, 'pool_reject', 'proxy_reject', 'initial', ?, ?), ('acc_fb_proxy', 'pool_reject', 'proxy_reject', 'initial', ?, ?)`,
		fixture.accountID, now, now, now, now)
	seed(`INSERT INTO group_accounts (group_id, system_account_id, account_id, enabled, local_priority, created_at)
		VALUES ('group_fb', ?, 'acc_fb_proxy', 1, 0, ?)`, fixture.systemAccount, now)
	seed(`INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, created_at) VALUES ('acc_fb_proxy', 'mdl_gpt-test', 'gpt-test', 'exact', ?)`, now)
	chainSeedAccountConnection(t, fixture.db, "acc_fb_proxy", "https://127.0.0.1:9/v1")

	directCredentials := mustEncryptCredentials(t, map[string]any{"api_key": "sk-upstream-account-key", "base_url": directUpstream.URL})
	seed(`INSERT INTO accounts (id, system_account_id, name, status, schedulable, credentials_encrypted, deleted_at, health_check_supported_model_id)
		VALUES ('acc_fb_direct', ?, 'fallback 直连账户', 'active', 1, ?, NULL, 'mdl_gpt-test')`,
		fixture.systemAccount, directCredentials)
	seed(`INSERT INTO group_accounts (group_id, system_account_id, account_id, enabled, local_priority, created_at)
		VALUES ('group_fb', ?, 'acc_fb_direct', 1, 1, ?)`, fixture.systemAccount, now)
	seed(`INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, created_at) VALUES ('acc_fb_direct', 'mdl_gpt-test', 'gpt-test', 'exact', ?)`, now)
	chainSeedAccountConnection(t, fixture.db, "acc_fb_direct", directUpstream.URL)

	seed(`INSERT INTO route_strategy_groups (id, route_strategy_id, system_account_id, group_id, priority, weight, status, created_at)
		VALUES ('rsg_proxy_fb', 'rs_1', ?, 'group_fb', 1, 1, 'active', ?)`, fixture.systemAccount, now)

	chain, shutdown, err := composeGatewayChain(chainSmokeDeps(t, fixture, gatewaypreauth.SystemClock{}, filepath.Join(t.TempDir(), "spool")))
	if err != nil {
		t.Fatalf("compose gateway chain: %v", err)
	}
	defer shutdown()
	server := httptest.NewServer(chain)
	defer server.Close()

	status, raw := chainV1ChatRequest(t, server.URL, fixture.apiKeySecret,
		`{"model":"gpt-test","messages":[{"role":"user","content":"你好"}]}`)
	if status != http.StatusOK {
		t.Fatalf("status=%d want 200 via fallback direct account: %s", status, raw)
	}
	if !strings.Contains(raw, "fallback 直连内容") {
		t.Fatalf("fallback direct content missing: %s", raw)
	}
	// 主组一次真实 CONNECT；fallback 同代理账户必须被 proxy:skipped 拦下，
	// 否则这里会是 2。
	if hits := proxy.Hits(); hits != 1 {
		t.Fatalf("proxy CONNECT hits=%d want 1 (同代理 fallback 账户不得重复拨号)", hits)
	}
	if hits := directHits.Load(); hits != 1 {
		t.Fatalf("fallback direct upstream hits=%d want 1", hits)
	}
}
