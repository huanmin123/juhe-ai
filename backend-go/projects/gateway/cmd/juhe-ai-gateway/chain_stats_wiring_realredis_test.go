//go:build scenario

package main

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/settings"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagewriter"
)

func TestGatewayStatsWiringRealRedis(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	url := strings.TrimSpace(os.Getenv("JUHE_AI_TEST_REDIS_URL"))
	base := rediscfg.CanonicalRedisNamespace(os.Getenv("JUHE_AI_TEST_REDIS_NAMESPACE"))
	if url == "" || base == "" {
		t.Skip("需要 JUHE_AI_TEST_REDIS_URL 和独立 JUHE_AI_TEST_REDIS_NAMESPACE")
	}
	// Key-model 校验的是追加 :keymodel 后的完整命名空间（至多 64 字符）。
	id := usagewriter.NewRandomUUID()
	ns := base + ":g-" + id[len(id)-12:]
	fixture := newChainFixture(t)
	store, err := settings.NewStore(fixture.db, time.Now, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := runtimeConfig{
		RedisURL: url, RedisNamespace: ns, RedisMode: rediscfg.ModeSingle,
		Secret: "chain-test-secret", DispatchAccountCandidateLimit: 20,
	}
	composed := &composition{db: fixture.db, statsDB: fixture.statsDB, settingsStore: store}
	services, err := composeChainRuntimeServices(composed, cfg, settingsValueReader(store))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(services.Close)
	stream, err := newUsageStreamRuntime(url, cfg.RedisMode, "", ns, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	stream.Start()
	t.Cleanup(stream.Close)
	streamKey := usagewriter.NewUsageStreamKeys(ns).Stream
	hitsKey := usagewriter.IPPolicyHitsKey(ns)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := stream.client.Del(ctx, streamKey, hitsKey).Err(); err != nil {
			t.Errorf("清理本例统计键: %v", err)
		}
	})

	t.Run("usage", func(t *testing.T) {
		recorder := newDirectUsageRecorder(usageBridgeConfig{}, usageStreamDeliverer{producer: stream.producer})
		input := usagewriter.UsageRecordInput{
			TraceID: "gateway-trace", TrafficSource: usagewriter.TrafficSourceGateway,
			SystemAccountID: fixture.systemAccount, Success: true,
		}
		if err := recorder.EnqueueUsageRecord(t.Context(), input); err != nil {
			t.Fatal(err)
		}
		messages, err := stream.client.XRangeN(t.Context(), streamKey, "-", "+", 2).Result()
		if err != nil || len(messages) != 1 {
			t.Fatalf("用量回读条数=%d err=%v stats=%+v", len(messages), err, stream.producer.Stats())
		}
		payload, _ := messages[0].Values[usagewriter.UsageStreamPayloadField].(string)
		got, err := usagewriter.DecodeUsageStreamPayload([]byte(payload))
		if err != nil || got.TraceID != input.TraceID || got.TrafficSource != input.TrafficSource ||
			got.SystemAccountID != input.SystemAccountID || !got.Success || got.ID == "" || got.CreatedAt == "" {
			t.Fatalf("网关用量回读不符: %+v err=%v", got, err)
		}
	})

	t.Run("policy-hit", func(t *testing.T) {
		// 从隔离 PG 冷读时区。选与 UTC 跨日的地区，使静默回退 UTC 也能被检出。
		zone := "Etc/GMT+12"
		if time.Now().UTC().Hour() >= 11 {
			zone = "Pacific/Kiritimati"
		}
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.db.ExecContext(t.Context(), `UPDATE juhe_business.system_settings
			SET value_json = $1 WHERE system_account_id = $2 AND key = 'usageStatsTimezone'`,
			`"`+zone+`"`, settings.SystemSettingsAccountID); err != nil {
			t.Fatal(err)
		}
		store.InvalidateSnapshotCache()
		policy := gatewaypreauth.BlacklistPolicy{ID: "policy-id", IPHash: strings.Repeat("a", 64)}
		services.IPPolicy.RecordClientIPPolicyHit(policy)
		hits, err := stream.client.HGetAll(t.Context(), hitsKey).Result()
		if err != nil || len(hits) != 1 {
			t.Fatalf("IP 命中回读字段数=%d err=%v", len(hits), err)
		}
		for field, value := range hits {
			count, stamp, _ := strings.Cut(value, "|")
			at, err := time.Parse(time.RFC3339Nano, stamp)
			if err != nil || count != "1" {
				t.Fatalf("IP 命中值=%q err=%v", value, err)
			}
			date := at.In(loc).Format(time.DateOnly)
			if date == at.UTC().Format(time.DateOnly) || field != policy.IPHash+"|"+date+"|"+policy.ID {
				t.Fatalf("IP 命中字段=%q 时间=%s 时区=%s 期望日期=%s", field, stamp, zone, date)
			}
		}
	})
}
