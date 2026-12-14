package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
)

// 反向代理透传验证（T121 本地等价物）：非流式交接必须先提交 200 传输头再
// 断连，代理才会把「已开始响应但正文截断」透传给客户端；直接在未提交任何
// 响应时断连会被代理合成为 502（客户端收到错误响应，不是断连）。
//
// 时序前提（2026-12-15）：标准库 ReverseProxy 靠异步定时器把响应头刷给
// 客户端（copyResponse 的 initial timer）；上游提交 200 头后立刻断连时，正文
// 读错误可能先于刷头到达，代理按 ErrAbortHandler 中止并直接断开——客户端
// 拿到的是 EOF 而不是「200 + 截断正文」。这是代理侧的时序竞争（低 GOMAXPROCS
// 下每 100 次即有失败），不是交接实现的缺陷。本测试验证的是「头已提交 → 不
// 被改写为错误状态、截断透传」，因此第一个子用例让正文读错误等到代理刷完
// 响应头后再交付，把前提固定下来。
func TestClientHandoffThroughReverseProxyStaysTruncated(t *testing.T) {
	// newProxy 构造「标准库 ReverseProxy → backend」两级本地等价物；
	// syncHeaderFlush 为 true 时启用刷头同步（见 errorAfterFlushBody）。
	newProxy := func(t *testing.T, backendHandler http.HandlerFunc, syncHeaderFlush bool) *httptest.Server {
		t.Helper()
		backend := httptest.NewServer(backendHandler)
		t.Cleanup(backend.Close)
		target, err := url.Parse(backend.URL)
		if err != nil {
			t.Fatalf("parse backend url: %v", err)
		}
		proxy := httputil.NewSingleHostReverseProxy(target)
		var frontHandler http.HandlerFunc = proxy.ServeHTTP
		if syncHeaderFlush {
			flushed := make(chan struct{})
			proxy.ModifyResponse = func(res *http.Response) error {
				res.Body = &errorAfterFlushBody{ReadCloser: res.Body, flushed: flushed}
				return nil
			}
			frontHandler = func(w http.ResponseWriter, r *http.Request) {
				proxy.ServeHTTP(&flushSignalWriter{ResponseWriter: w, flushed: flushed}, r)
			}
		}
		front := httptest.NewServer(frontHandler)
		t.Cleanup(front.Close)
		return front
	}

	t.Run("先提交200头再断连保持截断", func(t *testing.T) {
		front := newProxy(t, func(w http.ResponseWriter, _ *http.Request) {
			res := gatewaypreauth.NewTrackingWriter(w)
			if interrupted, _ := interruptDownstreamConnection(res); !interrupted {
				t.Error("底层真实连接必须可 Hijack")
			}
		}, true)
		resp, err := http.Get(front.URL)
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d，提交 200 后断连不得被代理改写为错误状态", resp.StatusCode)
		}
		if _, readErr := io.ReadAll(resp.Body); readErr == nil {
			t.Fatal("代理必须把截断正文透传给客户端（网络级读错误）")
		}
	})

	t.Run("未提交响应直接断连被代理合成502", func(t *testing.T) {
		front := newProxy(t, func(w http.ResponseWriter, _ *http.Request) {
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				t.Error("底层真实连接必须可 Hijack")
				return
			}
			conn, _, err := hijacker.Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			_ = conn.Close()
		}, false)
		resp, err := http.Get(front.URL)
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status = %d，未提交响应的 pre-commit 断连应被代理合成为 502", resp.StatusCode)
		}
	})
}

// flushSignalWriter 在 ReverseProxy 把响应头刷到客户端连接时发信号（代理经
// http.ResponseController.Flush 调到这里的 FlushError），其余能力经 Unwrap
// 透传给底层 ResponseWriter。
type flushSignalWriter struct {
	http.ResponseWriter
	flushed chan struct{}
	once    sync.Once
}

func (w *flushSignalWriter) FlushError() error {
	err := http.NewResponseController(w.ResponseWriter).Flush()
	w.once.Do(func() { close(w.flushed) })
	return err
}

func (w *flushSignalWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// errorAfterFlushBody 把非 EOF 的正文读错误推迟到代理刷完响应头之后交付。
// 代理不刷头时（不应发生）最多等待 2 秒即放行错误，让用例以原来的 EOF 失败
// 而不是挂死。
type errorAfterFlushBody struct {
	io.ReadCloser
	flushed <-chan struct{}
}

func (b *errorAfterFlushBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		select {
		case <-b.flushed:
		case <-time.After(2 * time.Second):
		}
	}
	return n, err
}
