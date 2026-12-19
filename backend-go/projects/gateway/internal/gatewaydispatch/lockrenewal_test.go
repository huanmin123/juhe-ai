package gatewaydispatch

import (
	"context"
	"net/http"
	"testing"
)

func TestNonStreamLockLeaseDispatch(t *testing.T) {
	for _, tc := range []struct {
		name       string
		reacquire  bool
		stream     bool
		protocol   string
		denied     bool
		alwaysFail bool
	}{
		{name: "直接消费"},
		{name: "等待后重新领取", reacquire: true},
		{name: "流式不续租", stream: true},
		{name: "协议指定流式不续租", protocol: "gemini_stream_generate_content_sse"},
		{name: "消费失败不续租", denied: true},
		{name: "引擎内失败释放", alwaysFail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, driver, _ := newTestEngine(t)
			failures := 1
			if tc.alwaysFail {
				failures = 3
			}
			server := sequentialServer(t, failures, http.StatusBadGateway)
			defer server.Close()
			driver.urlByAccount = map[string][]string{"a-1": {server.URL}}
			locks := &scriptedLocks{}
			if tc.reacquire {
				locks.acquireResults = append(locks.acquireResults, LockLeaseAcquire{WaitMs: 1})
			}
			starts, stops := 0, 0
			locks.acquireResults = append(locks.acquireResults, LockLeaseAcquire{
				Allowed: true, LeaseID: "lease",
				StartRenewal: func(context.Context) func() {
					if locks.consumeCalls.Load() != 1 {
						t.Fatal("必须在消费成功后才启动续租")
					}
					starts++
					return func() { stops++ }
				},
			})
			locks.consumeAllowed.Store(!tc.denied)
			engine.Locks = locks
			body := `{"model":"gpt-test","stream":false}`
			if tc.stream {
				body = `{"model":"gpt-test","stream":true}`
			}
			args := fastDispatchArgs(t, newTestRequest(t, body), testAccounts("a-1"))
			args.DownstreamProtocol = tc.protocol
			result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
			if tc.alwaysFail {
				if err == nil || starts != 1 || stops != 1 || locks.releaseCalls.Load() != 1 {
					t.Fatalf("引擎失败未停止续租并释放，启动 %d 停止 %d 释放 %d", starts, stops, locks.releaseCalls.Load())
				}
				return
			}
			if tc.denied {
				if err == nil || locks.consumeCalls.Load() != 1 || starts != 0 || stops != 0 {
					t.Fatalf("消费失败不应启动续租，err=%v 启动 %d 停止 %d", err, starts, stops)
				}
				return
			}
			if err != nil {
				t.Fatalf("同账户重试失败 %v", err)
			}
			defer result.Response.Body.Close()
			want := 1
			if tc.stream || tc.protocol != "" {
				want = 0
			}
			if starts != want || stops != 0 || locks.releaseCalls.Load() != 0 {
				t.Fatalf("正文阶段租约未随响应移交，启动 %d 停止 %d 释放 %d", starts, stops, locks.releaseCalls.Load())
			}
			result.ReleaseAccountLockRetryLease(false)
			result.ReleaseAccountLockRetryLease(false)
			if stops != want || locks.releaseCalls.Load() != 1 {
				t.Fatalf("响应轮出口应只释放一次，停止 %d 释放 %d", stops, locks.releaseCalls.Load())
			}
		})
	}
}
