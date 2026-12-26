//go:build scenario

package main

import (
	"context"
	"database/sql"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagewriter"
)

func TestProbeStatsWiringRealRedis(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	url := strings.TrimSpace(os.Getenv("JUHE_AI_TEST_REDIS_URL"))
	base := rediscfg.CanonicalRedisNamespace(os.Getenv("JUHE_AI_TEST_REDIS_NAMESPACE"))
	if url == "" || base == "" {
		t.Skip("需要 JUHE_AI_TEST_REDIS_URL 和独立 JUHE_AI_TEST_REDIS_NAMESPACE")
	}
	ns := base + ":probe-" + usagewriter.NewRandomUUID()
	tdb := pgtestkit.NewTestDatabase(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, probeCoreTablesPGDDL)
		return err
	})
	observation := probeAdmissionObservation()
	const owner = "probe-owner"
	if _, err := tdb.DB.ExecContext(t.Context(), `INSERT INTO juhe_business.accounts
		(id, system_account_id, connection_driver_code, account_type, status)
		VALUES ($1, $2, 'gpt', 'api_key', 'active')`, observation.AccountID, owner); err != nil {
		t.Fatal(err)
	}
	a := newWorkerAssembly(workerConfig{
		PostgresURL: tdb.DSN, PostgresMaxOpenConns: 50, PostgresMaxIdleConns: 10,
		RedisURL: url, RedisNamespace: ns, RedisMode: rediscfg.ModeSingle,
	}, slog.Default())
	t.Cleanup(a.closeStores)
	if err := a.wireUsageStreamFamily(); err != nil {
		t.Fatal(err)
	}
	recorder, err := a.wireProbeUsageRecorder()
	if err != nil {
		t.Fatal(err)
	}
	// 使用装配出的普通读客户端检查独立写客户端的结果，不启动消费循环。
	client := a.probeUsageCircuit.client
	key := usagewriter.NewUsageStreamKeys(ns).Stream
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := client.Del(ctx, key).Err(); err != nil {
			t.Errorf("清理本例探针用量键: %v", err)
		}
	})
	if err := recorder.RecordProbeUsage(t.Context(), observation); err != nil {
		t.Fatal(err)
	}
	messages, err := client.XRangeN(t.Context(), key, "-", "+", 2).Result()
	if err != nil || len(messages) != 1 {
		t.Fatalf("探针用量回读条数=%d err=%v stats=%+v", len(messages), err, a.usageStreamProducer.Stats())
	}
	payload, _ := messages[0].Values[usagewriter.UsageStreamPayloadField].(string)
	got, err := usagewriter.DecodeUsageStreamPayload([]byte(payload))
	if err != nil || got.AccountID != observation.AccountID || got.TrafficSource != observation.TrafficSource ||
		got.SystemAccountID != owner || got.AccountOwnerSystemAccountID != owner ||
		got.AccountAccessType != usagewriter.AccountAccessTypeOwner || got.ID == "" || !got.Success {
		t.Fatalf("探针用量回读不符: %+v err=%v", got, err)
	}
}
