package gatewaydispatch

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamhttp"
)

// 只替代 HTTP 对端。实际出站计时器、超时归因和下一账户派发均在虚拟时钟内运行。
type stalledNonStreamUpstream struct {
	hosts []string
	waits []time.Duration
}

func (s *stalledNonStreamUpstream) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	start := time.Now()
	<-req.Context().Done()
	s.hosts = append(s.hosts, req.URL.Host)
	s.waits = append(s.waits, time.Since(start))
	return nil, req.Context().Err()
}

func TestNonStreamWallClipsActualRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		engine, driver, _ := newTestEngine(t)
		pool := upstreamhttp.NewClientPool()
		defer pool.CloseIdleConnections()
		client, err := pool.Client("", upstreamhttp.TransportOptions{DialGuard: engine.Transport.DialGuard})
		if err != nil {
			t.Fatal(err)
		}
		stalled := &stalledNonStreamUpstream{}
		client.Transport = stalled
		engine.Transport.ClientPool = pool
		driver.urlByAccount = map[string][]string{
			"a-1": {"https://first.invalid/v1/chat/completions"},
			"a-2": {"https://second.invalid/v1/chat/completions"},
			"a-3": {"https://third.invalid/v1/chat/completions"},
		}
		req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
		args := dispatchArgs(t, req, testAccounts("a-1", "a-2", "a-3"))
		args.Settings.TextNonStreamFirstResponseTimeoutSeconds = 600
		args.Settings.TextUncommittedAttemptMaxLifetimeSeconds = 1800
		args.Settings.GatewayAttemptStartMinWindowMs = 30_000
		withWallBudgetMs(t, &args, time.Now().UnixMilli(), 720_000)
		_, err = engine.FetchFirstAvailableUpstream(context.Background(), args)
		if err == nil || len(stalled.hosts) != 2 || stalled.hosts[0] != "first.invalid" || stalled.hosts[1] != "second.invalid" ||
			stalled.waits[0] != 600*time.Second || stalled.waits[1] != 118*time.Second {
			t.Fatalf("期望首轮 600 秒后换号，第二轮 118 秒后收尾，实际 hosts=%v waits=%v err=%v", stalled.hosts, stalled.waits, err)
		}
	})
}
