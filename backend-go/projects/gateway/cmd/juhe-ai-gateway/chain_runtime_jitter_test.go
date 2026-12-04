package main

// T299 装配级锁定：gatewayproxyhealth 两个被动循环（用户请求限额同步
// `userRequestLimitSyncIntervalMs`=1000ms、延迟降级恢复探测
// `normalRouteRecoveryProbeIntervalMs`=5000ms）的组合根抖动随机源非 nil，
// 间隔语义为名义值 ±window 对称抖动。历史缺陷形态是 Random 为 nil 时取
// schedulejitter 确定性 0 样本（偏移 -window，间隔恒为名义值一半），
// 本文件同时锁定 chain_runtime.go 的注入接线数量，防止回退。

import (
	"os"
	"regexp"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproxyhealth"
	"github.com/huanminabc/juhe-ai/backend-go-platform/schedulejitter"
)

func TestGatewayProxyHealthJitterRandomSamples(t *testing.T) {
	if gatewayProxyHealthJitterRandom == nil {
		t.Fatal("gatewayProxyHealthJitterRandom 必须非 nil（组合根注入的抖动随机源）")
	}
	for i := 0; i < 100; i++ {
		if sample := gatewayProxyHealthJitterRandom(); sample < 0 || sample >= 1 {
			t.Fatalf("随机样本越界 [0,1): %v", sample)
		}
	}
}

func TestGatewayProxyHealthJitterRandomDelaySemantics(t *testing.T) {
	cases := []struct {
		name     string
		interval int64
	}{
		{name: "user-request-limit-sync", interval: 1_000},
		{name: "latency-recovery-probe", interval: 5_000},
	}
	for _, tc := range cases {
		window := schedulejitter.WindowMS(tc.interval)
		if window <= 0 || window > tc.interval/2 {
			t.Fatalf("%s: 抖动窗口语义异常 interval=%d window=%d", tc.name, tc.interval, window)
		}
		sawBelow, sawAbove := false, false
		for i := 0; i < 400; i++ {
			delay := gatewayproxyhealth.PassiveScheduleDelayMs(tc.interval, gatewayProxyHealthJitterRandom)
			if delay < tc.interval-window || delay > tc.interval+window {
				t.Fatalf("%s: 延迟越出对称窗口 interval=%d window=%d delay=%d", tc.name, tc.interval, window, delay)
			}
			if delay < tc.interval {
				sawBelow = true
			}
			if delay > tc.interval {
				sawAbove = true
			}
		}
		// nil 随机源恒取 -window：delay 恒低于名义值且永不高于名义值；注入
		// 随机源后两侧都必须出现，否则视为确定性样本回归。
		if !sawBelow || !sawAbove {
			t.Fatalf("%s: 400 个样本未同时出现低于/高于名义值的抖动（below=%v above=%v），疑似确定性样本", tc.name, sawBelow, sawAbove)
		}
	}
}

func TestGatewayProxyHealthJitterRandomWired(t *testing.T) {
	source, err := os.ReadFile("chain_runtime.go")
	if err != nil {
		t.Fatalf("读取 chain_runtime.go: %v", err)
	}
	// 恰两处注入：用户请求限额同步循环 + 延迟降级服务；少于两处说明组合根
	// 回退到 nil（确定性 -window，间隔减半）。
	wired := regexp.MustCompile(`Random:\s+gatewayProxyHealthJitterRandom`)
	if got := len(wired.FindAllString(string(source), -1)); got != 2 {
		t.Fatalf("chain_runtime.go 应恰有 2 处注入 gatewayProxyHealthJitterRandom，实际 %d", got)
	}
}
