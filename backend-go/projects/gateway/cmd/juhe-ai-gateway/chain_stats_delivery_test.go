package main

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayclientip"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/settings"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagewriter"
)

// 在网络层丢掉服务端已发出的第一次回复。ProcessHook 位于库内重试的
// 外层，在那里直接返回 EOF 无法覆盖真实重发。
type lostStatsReply struct {
	xadd, eval atomic.Int32
}

func (h *lostStatsReply) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := next(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &lostStatsConn{Conn: conn, hook: h}, nil
	}
}

func (*lostStatsReply) ProcessHook(next redis.ProcessHook) redis.ProcessHook { return next }
func (*lostStatsReply) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

type lostStatsConn struct {
	net.Conn
	hook *lostStatsReply
	drop bool
	eof  bool
}

func (c *lostStatsConn) Write(p []byte) (int, error) {
	switch {
	case bytes.Contains(p, []byte("\r\n$4\r\nxadd\r\n")):
		c.drop = c.hook.xadd.Add(1) == 1
	case bytes.Contains(p, []byte("\r\n$4\r\neval\r\n")):
		c.drop = c.hook.eval.Add(1) == 1
	}
	return c.Conn.Write(p)
}

func (c *lostStatsConn) Read(p []byte) (int, error) {
	// RESP3 会先 Peek 检查推送，随后再次读取命令回复。模拟对端关闭时，
	// 这条连接之后的每一次读都必须返回 EOF。
	if c.eof {
		return 0, io.EOF
	}
	n, err := c.Conn.Read(p)
	if n > 0 && c.drop {
		c.eof = true
		_ = c.Conn.Close()
		return 0, io.EOF
	}
	return n, err
}

func TestStatsSingleAttemptAfterLostReply(t *testing.T) {
	for _, mode := range []rediscfg.Mode{rediscfg.ModeSingle, rediscfg.ModeCluster} {
		t.Run(string(mode), func(t *testing.T) {
			server := miniredis.RunT(t)
			var logs bytes.Buffer
			r, err := newUsageStreamRuntime("redis://"+server.Addr()+"?max_retries=4", mode, "", "test", slog.New(slog.NewTextHandler(&logs, nil)))
			if err != nil {
				t.Fatal(err)
			}
			r.circuit.logger = slog.New(slog.DiscardHandler)
			r.Start()
			defer r.Close()
			if r.writer == r.circuit.client {
				t.Fatal("采样器不能使用禁止重试的写客户端")
			}
			hook := &lostStatsReply{}
			if cluster, ok := r.writer.(*redis.ClusterClient); ok {
				cluster.OnNewNode(func(node *redis.Client) { node.AddHook(hook) })
			} else {
				r.writer.AddHook(hook)
			}
			input := usagewriter.UsageRecordInput{TraceID: "lost", TrafficSource: usagewriter.TrafficSourceGateway}
			if err := r.producer.Deliver(t.Context(), input); err != nil {
				t.Fatal(err)
			}
			entries, err := server.Stream(usagewriter.NewUsageStreamKeys("test").Stream)
			if err != nil || len(entries) != 1 || hook.xadd.Load() != 1 {
				t.Fatalf("XADD sends=%d entries=%d err=%v", hook.xadd.Load(), len(entries), err)
			}
			if stats := r.producer.Stats(); stats.DroppedXADD != 1 || stats.Accepted != 0 || !strings.Contains(logs.String(), "EOF") {
				t.Fatalf("lost XADD reply stats=%+v logs=%s", stats, logs.String())
			}
			sink, err := gatewayclientip.NewRedisPolicyHitSink(gatewayclientip.RedisPolicyHitSinkConfig{
				Client: r.writer, RootNamespace: "test",
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := sink.RegisterPolicyHit(t.Context(), "ip", "p1"); !errors.Is(err, io.EOF) {
				t.Fatalf("EVAL error = %v, want EOF", err)
			}
			key := usagewriter.IPPolicyHitsKey("test")
			fields, err := server.HKeys(key)
			if err != nil || len(fields) != 1 || !strings.HasPrefix(server.HGet(key, fields[0]), "1|") || hook.eval.Load() != 1 {
				t.Fatalf("EVAL sends=%d fields=%v err=%v", hook.eval.Load(), fields, err)
			}
			if stats := sink.Stats(); stats.DroppedFailures != 1 || stats.Registered != 0 {
				t.Fatalf("lost EVAL reply stats=%+v", stats)
			}
			// 下一条独立投递应能正常重连，不补发之前的命令。
			input.TraceID = "ok"
			if err := r.producer.Deliver(t.Context(), input); err != nil || r.producer.Stats().Accepted != 1 || hook.xadd.Load() != 2 {
				t.Fatalf("next XADD stats=%+v err=%v", r.producer.Stats(), err)
			}
			if err := sink.RegisterPolicyHit(t.Context(), "ip", "p2"); err != nil || sink.Stats().Registered != 1 || hook.eval.Load() != 2 {
				t.Fatalf("next EVAL stats=%+v err=%v", sink.Stats(), err)
			}
		})
	}
}

type coldSettingsConnector struct {
	driver.Connector
	calls int
}

func (c *coldSettingsConnector) Connect(ctx context.Context) (driver.Conn, error) {
	c.calls++
	if _, ok := ctx.Deadline(); !ok {
		return nil, errors.New("设置冷读未继承登记截止时间")
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestPolicyHitColdSettingsDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		connector := &coldSettingsConnector{}
		db := sql.OpenDB(connector)
		defer db.Close()
		store, err := settings.NewStore(db, time.Now, nil)
		if err != nil {
			t.Fatal(err)
		}
		client := &deadlineStatsRedis{}
		sink, err := gatewayclientip.NewRedisPolicyHitSink(gatewayclientip.RedisPolicyHitSinkConfig{
			Client: client, Timezone: ipstatsTimezone(store.Load),
		})
		if err != nil {
			t.Fatal(err)
		}
		// 再次命中仍须回源，不能缓存首次超时产生的 UTC。
		for i := 1; i <= 2; i++ {
			start := time.Now()
			err := sink.RegisterPolicyHit(t.Context(), "ip", "p1")
			if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 100*time.Millisecond || connector.calls != i {
				t.Fatalf("cold read %d: err=%v elapsed=%v calls=%d", i, err, time.Since(start), connector.calls)
			}
		}
		if stats := sink.Stats(); stats.DroppedFailures != 2 || stats.Registered != 0 || client.evals != 0 {
			t.Fatalf("cold timeout stats=%+v, EVALs=%d", stats, client.evals)
		}
	})
}

type deadlineStatsRedis struct {
	redis.UniversalClient
	evals, adds int
}

func (c *deadlineStatsRedis) Eval(ctx context.Context, _ string, _ []string, _ ...any) *redis.Cmd {
	c.evals++
	<-ctx.Done()
	return redis.NewCmdResult(nil, ctx.Err())
}

func (c *deadlineStatsRedis) XAdd(ctx context.Context, _ *redis.XAddArgs) *redis.StringCmd {
	c.adds++
	<-ctx.Done()
	return redis.NewStringResult("", ctx.Err())
}

func TestStatsWriteDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := &deadlineStatsRedis{}
		sink, err := gatewayclientip.NewRedisPolicyHitSink(gatewayclientip.RedisPolicyHitSinkConfig{
			Client: client,
			Timezone: func(ctx context.Context) (string, error) {
				// 模拟双冷读已用去 60ms，Redis 只剩 40ms。
				<-time.After(60 * time.Millisecond)
				return "UTC", nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel() // 统计预算独立于请求断开。
		start := time.Now()
		err = sink.RegisterPolicyHit(ctx, "ip", "p1")
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 100*time.Millisecond || client.evals != 1 {
			t.Fatalf("EVAL err=%v elapsed=%v calls=%d", err, time.Since(start), client.evals)
		}
		producer := usagewriter.NewUsageStreamProducer(usagewriter.UsageStreamProducerConfig{
			Client: client, Keys: usagewriter.NewUsageStreamKeys("test"), Logger: slog.New(slog.DiscardHandler),
		})
		start = time.Now()
		err = producer.Deliver(ctx, usagewriter.UsageRecordInput{TraceID: "deadline"})
		if err != nil || time.Since(start) != 500*time.Millisecond || client.adds != 1 || producer.Stats().DroppedXADD != 1 {
			t.Fatalf("XADD err=%v elapsed=%v calls=%d stats=%+v", err, time.Since(start), client.adds, producer.Stats())
		}
	})
}
