package gatewaydispatch

// T363/F1：普通派发共享上游故障桶的自动写入边界。只有已到达上游后的共同
// 传输失败写入 upstream 作用域；代理建立失败、拨号阶段（未到达上游）、完整
// HTTP 响应、客户端取消与诊断流量不得扩大归因。

import (
	"context"
	"errors"
	"net"
	"net/url"
	"testing"
)

func fakeProxyHealthOf(t *testing.T, harness *attemptErrorHarness) *fakeProxyHealth {
	t.Helper()
	fake, ok := harness.engine.ProxyHealth.(*fakeProxyHealth)
	if !ok || fake == nil {
		t.Fatalf("测试引擎必须装配 fakeProxyHealth，实际 %T", harness.engine.ProxyHealth)
	}
	return fake
}

func TestHandleUpstreamAttemptErrorRecordsUpstreamBucketForProvenTransportFailure(t *testing.T) {
	harness := newAttemptErrorHarness(t)
	proxyHealth := fakeProxyHealthOf(t, harness)
	failure := &PrimaryStartedGatewayTransportError{Err: &StartedTransportError{Err: errors.New("连接被重置")}}
	_, kind, stop, err := harness.errorContext(testAccounts("a-1")[0], failure, nil)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if kind != errorKindHandled || stop.kind != errorStopSkipAccount {
		t.Fatalf("kind=%v stop=%#v", kind, stop)
	}
	if len(proxyHealth.recordedUpstreamFailures) != 1 ||
		proxyHealth.recordedUpstreamFailures[0] != "a-1:upstream_transport_failure" {
		t.Fatalf("上游传输失败必须写入 upstream 桶: %v", proxyHealth.recordedUpstreamFailures)
	}
	if len(proxyHealth.recordedFailures) != 0 {
		t.Fatalf("上游传输失败不得写 proxy 作用域: %v", proxyHealth.recordedFailures)
	}
}

func TestHandleUpstreamAttemptErrorSkipsUpstreamBucketForProxyAndDialFailures(t *testing.T) {
	// 代理链路建立失败：请求级代理记忆已覆盖，共享上游桶不得扩大归因。
	harness := newAttemptErrorHarness(t)
	proxyHealth := fakeProxyHealthOf(t, harness)
	profileID := "proxy-1"
	account := testAccounts("a-1")[0]
	account.ProxyProfileID = &profileID
	proxyErr := &PrimaryStartedGatewayTransportError{Err: &DialPhaseTransportError{
		Err: &StartedTransportError{Err: &url.Error{
			Op:  "Post",
			URL: "https://up.example/v1/chat/completions",
			Err: &net.OpError{Op: "proxyconnect", Net: "tcp", Err: errors.New("connect: connection refused")},
		}},
		ProxyFailure: ProxyFailureConnect,
	}}
	if _, _, _, err := harness.errorContext(account, proxyErr, nil); err != nil {
		t.Fatalf("proxy err = %v", err)
	}
	if len(proxyHealth.recordedUpstreamFailures) != 0 {
		t.Fatalf("代理建立失败不得写 upstream 桶: %v", proxyHealth.recordedUpstreamFailures)
	}

	// 直连拨号阶段失败：未到达上游，不构成上游桶证据。
	dialHarness := newAttemptErrorHarness(t)
	dialHealth := fakeProxyHealthOf(t, dialHarness)
	dialErr := &PrimaryStartedGatewayTransportError{Err: &DialPhaseTransportError{Err: &StartedTransportError{
		Err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")},
		},
	}}}
	if _, _, _, err := dialHarness.errorContext(testAccounts("a-1")[0], dialErr, nil); err != nil {
		t.Fatalf("dial err = %v", err)
	}
	if len(dialHealth.recordedUpstreamFailures) != 0 {
		t.Fatalf("拨号阶段失败不得写 upstream 桶: %v", dialHealth.recordedUpstreamFailures)
	}
}

func TestHandleUpstreamAttemptErrorSkipsUpstreamBucketForDiagnosticAndCancellation(t *testing.T) {
	// 诊断流量：真实传输失败也不进共享桶。
	diagnosticHarness := newAttemptErrorHarness(t)
	diagnosticHealth := fakeProxyHealthOf(t, diagnosticHarness)
	diagnosticHarness.input.usageContext.TrafficSource = "manual_account_test"
	failure := &PrimaryStartedGatewayTransportError{Err: &StartedTransportError{Err: errors.New("连接被重置")}}
	if _, _, _, err := diagnosticHarness.errorContext(testAccounts("a-1")[0], failure, nil); err != nil {
		t.Fatalf("diagnostic err = %v", err)
	}
	if len(diagnosticHealth.recordedUpstreamFailures) != 0 {
		t.Fatalf("诊断流量不得写 upstream 桶: %v", diagnosticHealth.recordedUpstreamFailures)
	}

	// 客户端取消：请求生命周期中止，不是上游共同故障证据。
	cancelHarness := newAttemptErrorHarness(t)
	cancelHealth := fakeProxyHealthOf(t, cancelHarness)
	signal, cancel := context.WithCancel(context.Background())
	cancel()
	cancelHarness.input.signal = signal
	if _, _, _, err := cancelHarness.errorContext(testAccounts("a-1")[0], failure, nil); err != nil {
		t.Fatalf("cancel err = %v", err)
	}
	if len(cancelHealth.recordedUpstreamFailures) != 0 {
		t.Fatalf("客户端取消不得写 upstream 桶: %v", cancelHealth.recordedUpstreamFailures)
	}
}

func TestDispatchCompleteResponseFailureDoesNotRecordUpstreamBucket(t *testing.T) {
	failServer := slowFailServer(t, 0, 500)
	okServer := sequentialServer(t, 0, 502)
	engine, driver, _ := newTestEngine(t)
	proxyHealth := engine.ProxyHealth.(*fakeProxyHealth)
	driver.urlByAccount = map[string][]string{
		"a-1": {failServer.URL + "/v1/chat/completions"},
		"a-2": {okServer.URL + "/v1/chat/completions"},
	}
	args := fastDispatchArgs(t, newTestRequest(t, `{"model":"gpt-test","stream":false}`), testAccounts("a-1", "a-2"))
	result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	if err != nil {
		t.Fatalf("FetchFirstAvailableUpstream: %v", err)
	}
	if result.Account.ID != "a-2" {
		t.Fatalf("account = %s", result.Account.ID)
	}
	if len(proxyHealth.recordedUpstreamFailures) != 0 {
		t.Fatalf("完整 HTTP 响应失败不得写 upstream 桶: %v", proxyHealth.recordedUpstreamFailures)
	}
}
