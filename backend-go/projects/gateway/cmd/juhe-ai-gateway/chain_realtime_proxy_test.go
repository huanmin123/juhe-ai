package main

// T325 实时语音链回归：gorilla WS 拨号的代理错误必须进入与 /v1 同一套
// 请求级代理记忆，同代理候选只真实拨号一次；非法代理 URL 必须失败而不得
// 静默回退直连。

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	platformmock "github.com/huanminabc/juhe-ai/backend-go-platform/mockupstream"
)

// TestChainRealtimeSharedProxyDialsOnce 两个 realtime 候选绑定同一代理，代理
// 对所有 CONNECT 返回 407：首个候选真实拨号后，第二个候选必须被请求级代理
// 记忆跳过，最终 503；代理命中数 1 是唯一证据。
func TestChainRealtimeSharedProxyDialsOnce(t *testing.T) {
	fixture := newChainFixture(t)
	upstream := platformmock.New()
	defer upstream.Close()

	proxy, proxyAddr := startConnectRejectProxy(t, http.StatusProxyAuthRequired)
	proxyHost, proxyPortText, err := net.SplitHostPort(proxyAddr)
	if err != nil {
		t.Fatalf("split proxy address: %v", err)
	}
	proxyPort, err := strconv.Atoi(proxyPortText)
	if err != nil {
		t.Fatalf("parse proxy port: %v", err)
	}
	now := "2026-10-04T00:00:00.000Z"
	if _, err := fixture.db.Exec(fixtureBind(`INSERT INTO proxy_profiles (id, name, type, host, port, username, password_encrypted, enabled, created_at, updated_at)
		VALUES ('proxy_reject', '拒绝隧道代理', 'http', ?, ?, NULL, NULL, 1, ?, ?)`), proxyHost, proxyPort, now, now); err != nil {
		t.Fatalf("seed proxy profile: %v", err)
	}

	seedRealtimeAccount(t, fixture, "acc_rt_proxy_1", upstream.URL, "sk-rt-proxy-1", 0)
	seedRealtimeAccount(t, fixture, "acc_rt_proxy_2", upstream.URL, "sk-rt-proxy-2", 10)
	if _, err := fixture.db.Exec(fixtureBind(`UPDATE accounts SET proxy_profile_id = 'proxy_reject' WHERE id IN ('acc_rt_proxy_1', 'acc_rt_proxy_2')`)); err != nil {
		t.Fatalf("bind realtime accounts to proxy: %v", err)
	}

	chain, apiKey, _, _ := realtimeBridgeCompose(t, fixture, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	conn, response, err := realtimeDial(t, server.URL, "/v1/realtime?model=gpt-realtime", apiKey)
	if err == nil {
		_ = conn.Close()
		t.Fatal("同代理候选耗尽后不应握手成功")
	}
	if response == nil || response.StatusCode != http.StatusServiceUnavailable {
		status := 0
		if response != nil {
			status = response.StatusCode
		}
		t.Fatalf("status=%d want 503: %v", status, err)
	}
	payload := realtimeErrorPayload(t, response)
	if !strings.Contains(payload, "upstream_unavailable") {
		t.Fatalf("503 错误码缺失: %s", payload)
	}
	if hits := proxy.Hits(); hits != 1 {
		t.Fatalf("proxy CONNECT hits=%d want 1（同代理候选必须被请求级记忆跳过）", hits)
	}
	if requests := upstream.Requests(); len(requests) != 0 {
		t.Fatalf("代理失败不得到达上游, got %d requests", len(requests))
	}
}

// TestChainRealtimeTargetScopedProxyFailureRetriesOtherHost 502/504 只证明
// 代理到某个目标 host 不可达；同一代理下指向其他 host 的候选仍须真实拨号，
// 不能被目标级记忆误跳过。
func TestChainRealtimeTargetScopedProxyFailureRetriesOtherHost(t *testing.T) {
	fixture := newChainFixture(t)
	proxy, proxyAddr := startConnectRejectProxy(t, http.StatusBadGateway)
	proxyHost, proxyPortText, err := net.SplitHostPort(proxyAddr)
	if err != nil {
		t.Fatalf("split proxy address: %v", err)
	}
	proxyPort, err := strconv.Atoi(proxyPortText)
	if err != nil {
		t.Fatalf("parse proxy port: %v", err)
	}
	now := "2026-10-04T00:00:00.000Z"
	if _, err := fixture.db.Exec(fixtureBind(`INSERT INTO proxy_profiles (id, name, type, host, port, username, password_encrypted, enabled, created_at, updated_at)
		VALUES ('proxy_502', '目标不可达代理', 'http', ?, ?, NULL, NULL, 1, ?, ?)`), proxyHost, proxyPort, now, now); err != nil {
		t.Fatalf("seed proxy profile: %v", err)
	}

	seedRealtimeAccount(t, fixture, "acc_rt_target_a", "http://127.0.0.1:8", "sk-rt-target-a", 0)
	seedRealtimeAccount(t, fixture, "acc_rt_target_b", "http://127.0.0.1:9", "sk-rt-target-b", 10)
	if _, err := fixture.db.Exec(fixtureBind(`UPDATE accounts SET proxy_profile_id = 'proxy_502' WHERE id IN ('acc_rt_target_a', 'acc_rt_target_b')`)); err != nil {
		t.Fatalf("bind realtime accounts to proxy: %v", err)
	}

	chain, apiKey, _, _ := realtimeBridgeCompose(t, fixture, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	conn, response, err := realtimeDial(t, server.URL, "/v1/realtime?model=gpt-realtime", apiKey)
	if err == nil {
		_ = conn.Close()
		t.Fatal("两个目标 host 均不可达时不应握手成功")
	}
	if response == nil || response.StatusCode != http.StatusServiceUnavailable {
		status := 0
		if response != nil {
			status = response.StatusCode
		}
		t.Fatalf("status=%d want 503: %v", status, err)
	}
	payload := realtimeErrorPayload(t, response)
	if !strings.Contains(payload, "upstream_unavailable") {
		t.Fatalf("503 错误码缺失: %s", payload)
	}
	if hits := proxy.Hits(); hits != 2 {
		t.Fatalf("proxy CONNECT hits=%d want 2（目标级失败不得跳过其他 host）", hits)
	}
}

// TestChainRealtimeUnavailableProxyDoesNotDialDirect 绑定但不可用的代理档案
// （停用/缺失/解密失败/池不可分配）必须按代理链路失败收口，禁止静默回退
// 直连。唯一候选被跳过时返回 503 upstream_unavailable（而非候选过滤空的
// model_target_group_unavailable），mock 上游请求数为 0 是“没有直连”的证据。
func TestChainRealtimeUnavailableProxyDoesNotDialDirect(t *testing.T) {
	fixture := newChainFixture(t)
	upstream := platformmock.New()
	defer upstream.Close()

	now := "2026-10-04T00:00:00.000Z"
	if _, err := fixture.db.Exec(fixtureBind(`INSERT INTO proxy_profiles (id, name, type, host, port, username, password_encrypted, enabled, created_at, updated_at)
		VALUES ('proxy_disabled', '停用代理', 'http', '127.0.0.1', 3128, NULL, NULL, 0, ?, ?)`), now, now); err != nil {
		t.Fatalf("seed disabled proxy profile: %v", err)
	}
	seedRealtimeAccount(t, fixture, "acc_rt_proxy_disabled", upstream.URL, "sk-rt-proxy-disabled", 0)
	if _, err := fixture.db.Exec(fixtureBind(`UPDATE accounts SET proxy_profile_id = 'proxy_disabled' WHERE id = 'acc_rt_proxy_disabled'`)); err != nil {
		t.Fatalf("bind disabled proxy: %v", err)
	}

	chain, apiKey, _, _ := realtimeBridgeCompose(t, fixture, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	conn, response, err := realtimeDial(t, server.URL, "/v1/realtime?model=gpt-realtime", apiKey)
	if err == nil {
		_ = conn.Close()
		t.Fatal("代理不可用时不得建立会话")
	}
	if response == nil || response.StatusCode != http.StatusServiceUnavailable {
		status := 0
		if response != nil {
			status = response.StatusCode
		}
		t.Fatalf("status=%d want 503: %v", status, err)
	}
	payload := realtimeErrorPayload(t, response)
	if !strings.Contains(payload, "upstream_unavailable") {
		t.Fatalf("503 错误码缺失（应走代理跳过而非候选过滤空）: %s", payload)
	}
	if requests := upstream.Requests(); len(requests) != 0 {
		t.Fatalf("代理不可用时不得回退直连（上游请求数=%d）", len(requests))
	}
}

// TestChainRealtimeMalformedProxyDoesNotDialDirect 绑定但非法的代理 URL 必须
// 作为代理链路失败处理；回退直连会命中 mock 上游，因此上游请求数为 0 是
// “没有静默降级”的验收证据。
func TestChainRealtimeMalformedProxyDoesNotDialDirect(t *testing.T) {
	fixture := newChainFixture(t)
	upstream := platformmock.New()
	defer upstream.Close()

	now := "2026-10-04T00:00:00.000Z"
	// 空 type/host 由 chainProxyURLFromRow 拼成 "://:0"：解析失败形态。
	if _, err := fixture.db.Exec(fixtureBind(`INSERT INTO proxy_profiles (id, name, type, host, port, username, password_encrypted, enabled, created_at, updated_at)
		VALUES ('proxy_malformed', '非法代理', '', '', 0, NULL, NULL, 1, ?, ?)`), now, now); err != nil {
		t.Fatalf("seed malformed proxy profile: %v", err)
	}
	seedRealtimeAccount(t, fixture, "acc_rt_malformed", upstream.URL, "sk-rt-malformed", 0)
	if _, err := fixture.db.Exec(fixtureBind(`UPDATE accounts SET proxy_profile_id = 'proxy_malformed' WHERE id = 'acc_rt_malformed'`)); err != nil {
		t.Fatalf("bind malformed proxy: %v", err)
	}

	chain, apiKey, _, _ := realtimeBridgeCompose(t, fixture, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	conn, response, err := realtimeDial(t, server.URL, "/v1/realtime?model=gpt-realtime", apiKey)
	if err == nil {
		_ = conn.Close()
		t.Fatal("非法代理不得建立会话")
	}
	if response == nil || response.StatusCode != http.StatusServiceUnavailable {
		status := 0
		if response != nil {
			status = response.StatusCode
		}
		t.Fatalf("status=%d want 503: %v", status, err)
	}
	payload := realtimeErrorPayload(t, response)
	if !strings.Contains(payload, "upstream_unavailable") {
		t.Fatalf("503 错误码缺失: %s", payload)
	}
	if requests := upstream.Requests(); len(requests) != 0 {
		body := ""
		if len(requests) > 0 {
			body = requests[0].Path
		}
		t.Fatalf("非法代理不得回退直连（上游请求数=%d path=%s）", len(requests), body)
	}
}

// rawStatusConnectProxy 是最小 HTTP 代理：按调用方给定的原始状态行（可无
// reason phrase）拒绝 CONNECT，用于覆盖 CONNECT 状态行解析边界。
type rawStatusConnectProxy struct {
	listener   net.Listener
	statusLine string
	mu         sync.Mutex
	hits       int
}

func startRawStatusConnectProxy(t *testing.T, statusLine string) (*rawStatusConnectProxy, string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen proxy: %v", err)
	}
	proxy := &rawStatusConnectProxy{listener: listener, statusLine: statusLine}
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

func (p *rawStatusConnectProxy) serve(conn net.Conn) {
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
	_, _ = fmt.Fprintf(conn, "HTTP/1.1 %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", p.statusLine)
}

func (p *rawStatusConnectProxy) Hits() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hits
}

// TestChainRealtimeCONNECTWithoutReasonPhraseIsAttributed：代理返回无 reason
// phrase 的 CONNECT 状态行（`HTTP/1.1 407`）时，共享隧道 dialer 直接保留
// 数字状态码并返回类型化隧道错误；实时链按代理级终态跳过候选，释放账户并发
// 槽并按 503 upstream_unavailable 收口。同代理的第二候选必须被代理记忆跳过
// （proxy.Hits 仍为 1），证明归因不只是单候选的巧合。该用例同时回归 gorilla
// v1.5.3 代理路径的 `SplitN(...)[1]` panic——T327 后实时链不再走该库代理路径。
func TestChainRealtimeCONNECTWithoutReasonPhraseIsAttributed(t *testing.T) {
	fixture := newChainFixture(t)
	proxy, proxyAddr := startRawStatusConnectProxy(t, "407")
	proxyHost, proxyPortText, err := net.SplitHostPort(proxyAddr)
	if err != nil {
		t.Fatalf("split proxy address: %v", err)
	}
	proxyPort, err := strconv.Atoi(proxyPortText)
	if err != nil {
		t.Fatalf("parse proxy port: %v", err)
	}
	now := "2026-10-04T00:00:00.000Z"
	if _, err := fixture.db.Exec(fixtureBind(`INSERT INTO proxy_profiles (id, name, type, host, port, username, password_encrypted, enabled, created_at, updated_at)
		VALUES ('proxy_no_reason', '无 reason phrase 代理', 'http', ?, ?, NULL, NULL, 1, ?, ?)`), proxyHost, proxyPort, now, now); err != nil {
		t.Fatalf("seed proxy profile: %v", err)
	}
	seedRealtimeAccount(t, fixture, "acc_rt_no_reason", "http://127.0.0.1:8", "sk-rt-no-reason", 0)
	// 同代理的第二候选用于证明 CONNECT 状态归因真正写入代理记忆：若未写入，
	// 第二候选会再次真实拨号，proxy.Hits() 变成 2。
	seedRealtimeAccount(t, fixture, "acc_rt_no_reason_2", "http://127.0.0.1:9", "sk-rt-no-reason-2", 1)
	if _, err := fixture.db.Exec(fixtureBind(`UPDATE accounts SET proxy_profile_id = 'proxy_no_reason' WHERE id IN ('acc_rt_no_reason', 'acc_rt_no_reason_2')`)); err != nil {
		t.Fatalf("bind realtime accounts to proxy: %v", err)
	}

	chain, apiKey, _, _ := realtimeBridgeCompose(t, fixture, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	conn, response, err := realtimeDial(t, server.URL, "/v1/realtime?model=gpt-realtime", apiKey)
	if err == nil {
		_ = conn.Close()
		t.Fatal("代理拒绝 CONNECT 后不应握手成功")
	}
	if response == nil || response.StatusCode != http.StatusServiceUnavailable {
		status := 0
		if response != nil {
			status = response.StatusCode
		}
		t.Fatalf("无 reason phrase 的 CONNECT 拒绝必须收敛为 503（status=%d, err=%v）", status, err)
	}
	payload := realtimeErrorPayload(t, response)
	if !strings.Contains(payload, "upstream_unavailable") {
		t.Fatalf("503 错误码缺失: %s", payload)
	}
	if hits := proxy.Hits(); hits != 1 {
		t.Fatalf("proxy CONNECT hits=%d want 1", hits)
	}
}

// TestChainRealtimeInvalidProxyDoesNotConsumeDialBudget：非法代理 URL 是未出站
// 的本地配置失败，不得消耗请求级真实拨号预算。预算=1 时，非法代理账户之后
// 的直连账户必须仍有一次真实拨号机会并成功升级。
func TestChainRealtimeInvalidProxyDoesNotConsumeDialBudget(t *testing.T) {
	fixture := newChainFixture(t)
	upstream := platformmock.New()
	defer upstream.Close()

	now := "2026-10-04T00:00:00.000Z"
	if _, err := fixture.db.Exec(fixtureBind(`INSERT INTO proxy_profiles (id, name, type, host, port, username, password_encrypted, enabled, created_at, updated_at)
		VALUES ('proxy_invalid_budget', '非法代理', '', '', 0, NULL, NULL, 1, ?, ?)`), now, now); err != nil {
		t.Fatalf("seed malformed proxy profile: %v", err)
	}
	seedRealtimeAccount(t, fixture, "acc_rt_invalid_budget", upstream.URL, "sk-rt-invalid-budget", 0)
	seedRealtimeAccount(t, fixture, "acc_rt_direct_budget", upstream.URL, "sk-rt-direct-budget", 10)
	if _, err := fixture.db.Exec(fixtureBind(`UPDATE accounts SET proxy_profile_id = 'proxy_invalid_budget' WHERE id = 'acc_rt_invalid_budget'`)); err != nil {
		t.Fatalf("bind malformed proxy: %v", err)
	}

	chain, apiKey, _, _ := realtimeBridgeComposeWithDeps(t, fixture, true, func(deps *chainRuntimeDeps) {
		deps.RequestRealAttemptLimit = 1
	})
	server := httptest.NewServer(chain)
	defer server.Close()

	conn, response, err := realtimeDial(t, server.URL, "/v1/realtime?model=gpt-realtime", apiKey)
	if err != nil {
		status := 0
		if response != nil {
			status = response.StatusCode
		}
		t.Fatalf("非法代理不得截断后续真实拨号预算（status=%d）: %v", status, err)
	}
	defer conn.Close()
	requests := realtimeUpstreamRequests(upstream)
	if len(requests) != 1 || requests[0].AuthHeader != "Bearer sk-rt-direct-budget" {
		t.Fatalf("真实拨号必须只来自直连账户, got %#v", requests)
	}
}

// socks5TestProxy 是测试用最小 SOCKS5 代理：完成无认证握手后按请求地址拨通
// 目标并双向转发，记录目标地址类型为域名的请求（远端 DNS 语义证据）。
type socks5TestProxy struct {
	listener net.Listener
	mu       sync.Mutex
	domains  []string
}

func startSocks5TestProxy(t *testing.T) (*socks5TestProxy, string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen socks5 proxy: %v", err)
	}
	proxy := &socks5TestProxy{listener: listener}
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

func (p *socks5TestProxy) serve(conn net.Conn) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	greeting := make([]byte, 2)
	if _, err := io.ReadFull(reader, greeting); err != nil || greeting[0] != 0x05 {
		return
	}
	methods := make([]byte, int(greeting[1]))
	if _, err := io.ReadFull(reader, methods); err != nil {
		return
	}
	if _, err := conn.Write([]byte{0x05, 0x00}); err != nil {
		return
	}
	request := make([]byte, 4)
	if _, err := io.ReadFull(reader, request); err != nil || request[0] != 0x05 || request[1] != 0x01 {
		return
	}
	host := ""
	switch request[3] {
	case 0x01:
		address := make([]byte, net.IPv4len)
		if _, err := io.ReadFull(reader, address); err != nil {
			return
		}
		host = net.IP(address).String()
	case 0x03:
		length := make([]byte, 1)
		if _, err := io.ReadFull(reader, length); err != nil {
			return
		}
		address := make([]byte, int(length[0]))
		if _, err := io.ReadFull(reader, address); err != nil {
			return
		}
		host = string(address)
		p.mu.Lock()
		p.domains = append(p.domains, host)
		p.mu.Unlock()
	case 0x04:
		address := make([]byte, net.IPv6len)
		if _, err := io.ReadFull(reader, address); err != nil {
			return
		}
		host = net.IP(address).String()
	default:
		return
	}
	portBytes := make([]byte, 2)
	if _, err := io.ReadFull(reader, portBytes); err != nil {
		return
	}
	target, err := net.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(portBytes)))))
	if err != nil {
		_, _ = conn.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer target.Close()
	if _, err := conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(target, reader); done <- struct{}{} }()
	go func() { _, _ = io.Copy(conn, target); done <- struct{}{} }()
	<-done
}

func (p *socks5TestProxy) Domains() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.domains...)
}

// TestChainRealtimeExplicitSocks5ResolvesLocally 锁定共享隧道拨号器对显式
// `socks5://` 的本地解析分支：目标地址必须以 ATYP=IPv4 发出（代理不收到
// 域名），而不是被档案层归一为 socks5h。实时链虽然只从档案拿到 socks5h，
// 共享拨号器本身仍须保持与 /v1 一致的显式 socks5 能力。
func TestChainRealtimeExplicitSocks5ResolvesLocally(t *testing.T) {
	proxy, proxyAddr := startSocks5TestProxy(t)
	targetListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen target: %v", err)
	}
	t.Cleanup(func() { _ = targetListener.Close() })
	go func() {
		conn, acceptErr := targetListener.Accept()
		if acceptErr != nil {
			return
		}
		defer conn.Close()
		buffer := make([]byte, 1)
		_, _ = io.ReadFull(conn, buffer)
		_, _ = conn.Write([]byte("ok"))
	}()

	dial, err := chainRealtimeProxyDialContext("socks5://" + proxyAddr)
	if err != nil {
		t.Fatalf("dial context: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := dial(ctx, "tcp", targetListener.Addr().String())
	if err != nil {
		t.Fatalf("explicit socks5 dial: %v", err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("x")); err != nil {
		t.Fatalf("write through tunnel: %v", err)
	}
	response := make([]byte, 2)
	if _, err := io.ReadFull(conn, response); err != nil || string(response) != "ok" {
		t.Fatalf("tunnel echo = %q, err=%v", response, err)
	}
	if domains := proxy.Domains(); len(domains) != 0 {
		t.Fatalf("显式 socks5 必须本地解析，代理不应收到域名: %v", domains)
	}
}

// TestChainRealtimeSocks5hProxyUsesRemoteDNS 锁定 T327：共享代理 URL 构造器
// 把 socks5/socks5h 档案统一归一为 socks5h，实时链必须与 /v1 一样可用，且
// 目标域名交给代理解析（远端 DNS）。代理记录到的 ATYP=域名 请求即证据。
func TestChainRealtimeSocks5hProxyUsesRemoteDNS(t *testing.T) {
	fixture := newChainFixture(t)
	upstream := platformmock.New()
	defer upstream.Close()

	proxy, proxyAddr := startSocks5TestProxy(t)
	proxyHost, proxyPortText, err := net.SplitHostPort(proxyAddr)
	if err != nil {
		t.Fatalf("split proxy address: %v", err)
	}
	proxyPort, err := strconv.Atoi(proxyPortText)
	if err != nil {
		t.Fatalf("parse proxy port: %v", err)
	}
	now := "2026-10-04T00:00:00.000Z"
	if _, err := fixture.db.Exec(fixtureBind(`INSERT INTO proxy_profiles (id, name, type, host, port, username, password_encrypted, enabled, created_at, updated_at)
		VALUES ('proxy_socks5h', 'SOCKS5H 代理', 'socks5h', ?, ?, NULL, NULL, 1, ?, ?)`), proxyHost, proxyPort, now, now); err != nil {
		t.Fatalf("seed proxy profile: %v", err)
	}
	// localhost 强制代理侧解析域名；本地解析会退化为 IPv4 ATYP。
	baseURL := strings.Replace(upstream.URL, "127.0.0.1", "localhost", 1)
	seedRealtimeAccount(t, fixture, "acc_rt_socks5h", baseURL, "sk-rt-socks5h", 0)
	if _, err := fixture.db.Exec(fixtureBind(`UPDATE accounts SET proxy_profile_id = 'proxy_socks5h' WHERE id = 'acc_rt_socks5h'`)); err != nil {
		t.Fatalf("bind realtime account to proxy: %v", err)
	}

	chain, apiKey, _, _ := realtimeBridgeCompose(t, fixture, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	conn, response, err := realtimeDial(t, server.URL, "/v1/realtime?model=gpt-realtime", apiKey)
	if err != nil {
		status := 0
		if response != nil {
			status = response.StatusCode
		}
		t.Fatalf("socks5h 代理必须可用（status=%d）: %v", status, err)
	}
	defer conn.Close()
	if requests := realtimeUpstreamRequests(upstream); len(requests) != 1 {
		t.Fatalf("上游请求数=%d want 1", len(requests))
	}
	domains := proxy.Domains()
	if len(domains) != 1 || domains[0] != "localhost" {
		t.Fatalf("socks5h 必须把目标域名交给代理解析，got %v", domains)
	}
}

// connectTunnelProxy 是测试用最小 HTTP 代理：CONNECT 后拨通目标并双向转发。
type connectTunnelProxy struct {
	listener net.Listener
	mu       sync.Mutex
	hits     int
}

func startConnectTunnelProxy(t *testing.T) (*connectTunnelProxy, string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tunnel proxy: %v", err)
	}
	proxy := &connectTunnelProxy{listener: listener}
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

func (p *connectTunnelProxy) serve(conn net.Conn) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	requestLine, err := reader.ReadString('\n')
	if err != nil {
		return
	}
	for {
		line, headerErr := reader.ReadString('\n')
		if headerErr != nil {
			return
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	fields := strings.Fields(requestLine)
	if len(fields) < 2 || fields[0] != http.MethodConnect {
		return
	}
	p.mu.Lock()
	p.hits++
	p.mu.Unlock()
	target, err := net.Dial("tcp", fields[1])
	if err != nil {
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
}

func (p *connectTunnelProxy) Hits() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hits
}

// realtimeProxyTargetResolver 是实时链池目标解析端口的测试替身：记录调用
// 次数并返回预置的账户目标（可携带不同 ProxyURL）。
type realtimeProxyTargetResolver struct {
	mu             sync.Mutex
	calls          int
	proxyProfileID string
	proxyURL       string
	err            error
}

func (r *realtimeProxyTargetResolver) ResolveAccountProxyTarget(ctx context.Context, account gatewaydispatch.AccountCandidate) (gatewaydispatch.AccountCandidate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if r.err != nil {
		return account, r.err
	}
	if r.proxyProfileID != "" {
		profileID := r.proxyProfileID
		account.ProxyProfileID = &profileID
	}
	if r.proxyURL != "" {
		proxyURL := r.proxyURL
		account.ProxyURL = &proxyURL
	}
	return account, nil
}

func (r *realtimeProxyTargetResolver) Calls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

// TestChainRealtimeProxyTargetResolutionUsesResolvedMember 锁定 T329：实时链
// 候选必须经过与 /v1 相同的请求时池目标解析；解析返回的 ProxyURL 必须用于
// 实际拨号（账户本身无代理时，解析前会直连上游——代理命中 0 即回归）。
func TestChainRealtimeProxyTargetResolutionUsesResolvedMember(t *testing.T) {
	fixture := newChainFixture(t)
	upstream := platformmock.New()
	defer upstream.Close()

	proxy, proxyAddr := startConnectTunnelProxy(t)
	seedRealtimeAccount(t, fixture, "acc_rt_pool", upstream.URL, "sk-rt-pool", 0)

	resolver := &realtimeProxyTargetResolver{
		proxyProfileID: "proxy_pool_live",
		proxyURL:       "http://" + proxyAddr,
	}
	chain, apiKey, _, _ := realtimeBridgeCompose(t, fixture, true)
	chain.engine.ProxyTargets = resolver
	server := httptest.NewServer(chain)
	defer server.Close()

	conn, response, err := realtimeDial(t, server.URL, "/v1/realtime?model=gpt-realtime", apiKey)
	if err != nil {
		status := 0
		if response != nil {
			status = response.StatusCode
		}
		t.Fatalf("解析后的代理成员必须可用（status=%d）: %v", status, err)
	}
	defer conn.Close()
	if resolver.Calls() != 1 {
		t.Fatalf("池目标解析调用次数=%d want 1", resolver.Calls())
	}
	if hits := proxy.Hits(); hits != 1 {
		t.Fatalf("解析后的代理命中=%d want 1（未使用解析结果会直连成功、命中为 0）", hits)
	}
	if requests := realtimeUpstreamRequests(upstream); len(requests) != 1 {
		t.Fatalf("上游请求数=%d want 1", len(requests))
	}
}

// TestChainRealtimeProxyTargetResolutionErrorFailsClosed：解析端口返回错误
// （存储不可用）时整请求按 503 收口，禁止回退直连。
func TestChainRealtimeProxyTargetResolutionErrorFailsClosed(t *testing.T) {
	fixture := newChainFixture(t)
	upstream := platformmock.New()
	defer upstream.Close()

	seedRealtimeAccount(t, fixture, "acc_rt_pool_err", upstream.URL, "sk-rt-pool-err", 0)
	resolver := &realtimeProxyTargetResolver{err: errors.New("proxy pool store unavailable")}
	chain, apiKey, _, _ := realtimeBridgeCompose(t, fixture, true)
	chain.engine.ProxyTargets = resolver
	server := httptest.NewServer(chain)
	defer server.Close()

	conn, response, err := realtimeDial(t, server.URL, "/v1/realtime?model=gpt-realtime", apiKey)
	if err == nil {
		_ = conn.Close()
		t.Fatal("池目标解析失败不得建立会话")
	}
	if response == nil || response.StatusCode != http.StatusServiceUnavailable {
		status := 0
		if response != nil {
			status = response.StatusCode
		}
		t.Fatalf("status=%d want 503: %v", status, err)
	}
	if requests := realtimeUpstreamRequests(upstream); len(requests) != 0 {
		t.Fatalf("解析失败不得回退直连（上游请求数=%d）", len(requests))
	}
}

// TestChainRealtimeTargetScopedProxyFailureSkipsSameHost 目标级 502 只应跳过
// 同一目标 host 的后续候选；两个同代理、同 BaseURL host 的候选必须只真实
// 拨号一次（当前另一个 host 用例只证明“其他 host 仍拨号”，不能证明同 host
// 被跳过）。
func TestChainRealtimeTargetScopedProxyFailureSkipsSameHost(t *testing.T) {
	fixture := newChainFixture(t)
	proxy, proxyAddr := startConnectRejectProxy(t, http.StatusBadGateway)
	proxyHost, proxyPortText, err := net.SplitHostPort(proxyAddr)
	if err != nil {
		t.Fatalf("split proxy address: %v", err)
	}
	proxyPort, err := strconv.Atoi(proxyPortText)
	if err != nil {
		t.Fatalf("parse proxy port: %v", err)
	}
	now := "2026-10-04T00:00:00.000Z"
	if _, err := fixture.db.Exec(fixtureBind(`INSERT INTO proxy_profiles (id, name, type, host, port, username, password_encrypted, enabled, created_at, updated_at)
		VALUES ('proxy_502_same', '同目标不可达代理', 'http', ?, ?, NULL, NULL, 1, ?, ?)`), proxyHost, proxyPort, now, now); err != nil {
		t.Fatalf("seed proxy profile: %v", err)
	}
	seedRealtimeAccount(t, fixture, "acc_rt_same_a", "http://127.0.0.1:8", "sk-rt-same-a", 0)
	seedRealtimeAccount(t, fixture, "acc_rt_same_b", "http://127.0.0.1:8", "sk-rt-same-b", 10)
	if _, err := fixture.db.Exec(fixtureBind(`UPDATE accounts SET proxy_profile_id = 'proxy_502_same' WHERE id IN ('acc_rt_same_a', 'acc_rt_same_b')`)); err != nil {
		t.Fatalf("bind realtime accounts to proxy: %v", err)
	}

	chain, apiKey, _, _ := realtimeBridgeCompose(t, fixture, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	conn, response, err := realtimeDial(t, server.URL, "/v1/realtime?model=gpt-realtime", apiKey)
	if err == nil {
		_ = conn.Close()
		t.Fatal("同目标 502 后不应握手成功")
	}
	if response == nil || response.StatusCode != http.StatusServiceUnavailable {
		status := 0
		if response != nil {
			status = response.StatusCode
		}
		t.Fatalf("status=%d want 503: %v", status, err)
	}
	if hits := proxy.Hits(); hits != 1 {
		t.Fatalf("proxy CONNECT hits=%d want 1（同目标 host 的后续候选必须被目标级记忆跳过）", hits)
	}
}

// TestChainRealtimeProxyTargetResolutionErrorPayloadCode 锁定池解析错误的
// fail-closed 契约：客户端错误码必须是 service_unavailable（不是候选过滤空
// 的 model_target_group_unavailable），且不直连上游。
func TestChainRealtimeProxyTargetResolutionErrorPayloadCode(t *testing.T) {
	fixture := newChainFixture(t)
	upstream := platformmock.New()
	defer upstream.Close()

	seedRealtimeAccount(t, fixture, "acc_rt_pool_err_code", upstream.URL, "sk-rt-pool-err-code", 0)
	resolver := &realtimeProxyTargetResolver{err: errors.New("proxy pool store unavailable")}
	chain, apiKey, _, _ := realtimeBridgeCompose(t, fixture, true)
	chain.engine.ProxyTargets = resolver
	server := httptest.NewServer(chain)
	defer server.Close()

	conn, response, err := realtimeDial(t, server.URL, "/v1/realtime?model=gpt-realtime", apiKey)
	if err == nil {
		_ = conn.Close()
		t.Fatal("池目标解析失败不得建立会话")
	}
	if response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status=%v want 503: %v", response, err)
	}
	payload := realtimeErrorPayload(t, response)
	if !strings.Contains(payload, "service_unavailable") {
		t.Fatalf("payload code 必须为 service_unavailable: %s", payload)
	}
	if requests := realtimeUpstreamRequests(upstream); len(requests) != 0 {
		t.Fatalf("解析失败不得回退直连（上游请求数=%d）", len(requests))
	}
}
