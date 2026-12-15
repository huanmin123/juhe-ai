package gatewayhotquality

// T368 分位数基准（隔离 miniredis，不接触 dev/prod）：每个候选规模与变体
// 采集 20 次预热后的端到端 OrderGatewayAccountsByHotQuality 耗时，报告
// p50-ns/op / p95-ns/op / mean-ns/op。与 ns/op 吞吐基准分开运行
// （go test -bench '^BenchmarkT368HotQualityOrderPercentiles$' -benchtime=1x）。

import (
	"context"
	"fmt"
	"math"
	"sort"
	"testing"
	"time"
)

func t368PercentileDuration(samples []time.Duration, quantile float64) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	index := int(math.Ceil(quantile*float64(len(samples)))) - 1
	if index < 0 {
		index = 0
	}
	if index >= len(samples) {
		index = len(samples) - 1
	}
	return samples[index]
}

func BenchmarkT368HotQualityOrderPercentiles(b *testing.B) {
	const samples = 20
	for _, count := range []int{130, 1000, 3000} {
		b.Run(fmt.Sprintf("n=%d", count), func(b *testing.B) {
			for _, variant := range []struct {
				name       string
				sequential bool
			}{
				{name: "batch"},
				{name: "sequential", sequential: true},
			} {
				b.Run(variant.name, func(b *testing.B) {
					if b.N != 1 {
						b.Skip("分位数基准固定采集样本，使用 -benchtime=1x 运行")
					}
					store := t368BenchHotQualityStore(b, count, variant.sequential)
					runtime, _, _ := newTestRuntime(store, &mockExplorationStore{})
					accounts := make([]GatewayHotQualityAccountView, count)
					for index := range accounts {
						accounts[index] = testAccount(fmt.Sprintf("acc-%05d", index), 0)
					}
					input := GatewayHotQualityCandidateOrderInput[GatewayHotQualityAccountView]{
						Accounts: accounts, Base: baseView, Mode: HotQualityModeCostFirst,
						SystemAccountID: "sys", GroupID: "t368bench", RequestLane: "text",
						RequestID: "t368bench-req", NowMs: int64Ptr(1_000_000),
					}
					ctx := context.Background()
					for warmup := 0; warmup < 3; warmup++ {
						if _, err := OrderGatewayAccountsByHotQuality(ctx, runtime, input); err != nil {
							b.Fatal(err)
						}
					}
					durations := make([]time.Duration, 0, samples)
					var total time.Duration
					for sample := 0; sample < samples; sample++ {
						start := time.Now()
						result, err := OrderGatewayAccountsByHotQuality(ctx, runtime, input)
						elapsed := time.Since(start)
						if err != nil {
							b.Fatal(err)
						}
						if len(result.Accounts) != count {
							b.Fatalf("accounts=%d want %d", len(result.Accounts), count)
						}
						durations = append(durations, elapsed)
						total += elapsed
					}
					sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
					b.ReportMetric(float64(t368PercentileDuration(durations, 0.50).Nanoseconds()), "p50-ns/op")
					b.ReportMetric(float64(t368PercentileDuration(durations, 0.95).Nanoseconds()), "p95-ns/op")
					b.ReportMetric(float64(total.Nanoseconds()/int64(samples)), "mean-ns/op")
				})
			}
		})
	}
}
