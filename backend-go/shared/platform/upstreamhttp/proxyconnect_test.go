package upstreamhttp

import (
	"context"
	"net/http"
	"net/url"
	"testing"
)

// TestProxyConnectObservationIsPerRequest 锁定观察器的请求级隔离：并发请求
// 各自携带自己的 observation，transport hook 只写当前请求的槽位，不能串号。
func TestProxyConnectObservationIsPerRequest(t *testing.T) {
	first := &ProxyConnectObservation{}
	second := &ProxyConnectObservation{}
	firstCtx := WithProxyConnectObservation(context.Background(), first)
	secondCtx := WithProxyConnectObservation(context.Background(), second)

	observeProxyConnectResponse(firstCtx, &url.URL{}, &http.Request{}, &http.Response{StatusCode: http.StatusProxyAuthRequired})
	observeProxyConnectResponse(secondCtx, &url.URL{}, &http.Request{}, &http.Response{StatusCode: http.StatusBadGateway})

	if got := first.StatusCode(); got != http.StatusProxyAuthRequired {
		t.Fatalf("first observation = %d, want 407", got)
	}
	if got := second.StatusCode(); got != http.StatusBadGateway {
		t.Fatalf("second observation = %d, want 502", got)
	}
}

// TestProxyConnectObservationInertWithoutObserver 锁定 hook 对未携带观察器的
// 请求保持惰性（探针/目录等既有调用方行为不变），且 nil 观察器安全返回 0。
func TestProxyConnectObservationInertWithoutObserver(t *testing.T) {
	observeProxyConnectResponse(context.Background(), &url.URL{}, &http.Request{}, &http.Response{StatusCode: http.StatusBadGateway})
	var nilObservation *ProxyConnectObservation
	if got := nilObservation.StatusCode(); got != 0 {
		t.Fatalf("nil observation = %d, want 0", got)
	}
}
