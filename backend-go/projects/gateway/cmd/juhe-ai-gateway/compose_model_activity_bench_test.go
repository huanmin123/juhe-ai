package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// BenchmarkModelActivityRefresh measures the PG work behind opening an owner's
// health page. No isolated paths, Redis, upstream or HTTP timings are involved.
// Use -benchtime=1x. The sample is deliberately bounded on shared dev hardware.
func BenchmarkModelActivityRefresh(b *testing.B) {
	db := pgtestkit.New(b)
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	ctx, cancel := context.WithTimeout(b.Context(), 2*time.Minute)
	defer cancel()
	exec := func(q string) {
		b.Helper()
		if _, err := db.ExecContext(ctx, q); err != nil {
			b.Fatal(err)
		}
	}
	// Mirror the relevant usage index prefixes and predicates. This narrow
	// fixture understates the size of an actual retained usage row.
	exec(`CREATE SCHEMA juhe_business;
CREATE SCHEMA juhe_usage;
CREATE TABLE juhe_business.accounts (
 id text PRIMARY KEY, config_revision bigint, dispatch_revision bigint, deleted_at text,
 system_account_id text, authorization_instance_source_account_id text);
INSERT INTO juhe_business.accounts SELECT 'a'||i,1,1,NULL,'s'||i,CASE WHEN i=1 THEN 'a0' END FROM generate_series(0,199) i;
CREATE TABLE juhe_usage.usage_records(
 created_at text, id text, account_id text, model text, traffic_source text, system_account_id text,
 account_owner_system_account_id text, api_key_id text, endpoint text, provider_code text,
 PRIMARY KEY(created_at,id)) PARTITION BY RANGE(created_at);`)
	for day := 1; day <= 4; day++ {
		exec(fmt.Sprintf(`CREATE TABLE juhe_usage.day%d PARTITION OF juhe_usage.usage_records
 FOR VALUES FROM ('2026-01-0%d') TO ('2026-01-0%d');
INSERT INTO juhe_usage.usage_records
SELECT '2026-01-0%dT'||to_char(time '00:00' + i * interval '1 sec','HH24:MI:SS')||'Z',
 i::text,'a'||(i%%200),'m'||(i/200%%16),'gateway','s'||(i%%200),'s'||(i%%200),'k','/chat','gpt'
 FROM generate_series(0,31999) i;`, day, day, day+1, day))
	}
	exec(`CREATE INDEX ON juhe_usage.usage_records(system_account_id,account_id,created_at DESC,id DESC);
CREATE INDEX ON juhe_usage.usage_records(system_account_id,account_id,model,created_at DESC)
 WHERE traffic_source='gateway' AND model IS NOT NULL;
CREATE INDEX ON juhe_usage.usage_records(account_owner_system_account_id,account_id,created_at);
CREATE INDEX ON juhe_usage.usage_records(account_id,created_at DESC,id DESC,provider_code)
 WHERE api_key_id IS NOT NULL AND traffic_source='gateway' AND endpoint IS NOT NULL AND btrim(endpoint)<>'';
INSERT INTO juhe_usage.usage_records(created_at,id,account_id,model,traffic_source,system_account_id)
VALUES ('2026-01-04T23:55:00Z','legacy','a1','m0','gateway','s1'),
 ('2026-01-04T23:56:30Z','wrong-tenant','a1','m0','gateway','s999'),
 ('2026-01-04T23:56:00Z','probe','a0','m0','probe','s0'),
 ('2026-01-04T23:57:00Z','unrelated','a2','m0','gateway','s2');
ANALYZE juhe_business.accounts;
ANALYZE juhe_usage.usage_records;`)
	models := make([]string, 0, 16)
	for i := range 16 {
		models = append(models, fmt.Sprintf("m%d", i))
	}
	rows, err := db.QueryContext(ctx, "EXPLAIN (ANALYZE, BUFFERS, TIMING OFF) "+modelActivityUsageSQL, "a0", postgresTextArrayLiteral(models))
	if err != nil {
		b.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var line string
		if err = rows.Scan(&line); err != nil {
			b.Fatal(err)
		}
		if strings.Contains(line, "Scan on day") || strings.Contains(line, "Execution Time") || strings.HasPrefix(line, "  Buffers:") {
			b.Log(strings.TrimSpace(line))
		}
	}
	if err = rows.Err(); err != nil {
		b.Fatal(err)
	}
	reader := newModelActivityReader(db, nil, "activitybench")
	for _, clients := range []int{1, 4} {
		for _, name := range []string{"revision", "refresh"} {
			b.Run(fmt.Sprintf("%s/%d", name, clients), func(b *testing.B) {
				read := func() error {
					if name == "revision" {
						var rev int64
						return db.QueryRowContext(ctx, `SELECT dispatch_revision FROM juhe_business.accounts
 WHERE id=$1 AND config_revision=$2 AND deleted_at IS NULL`, "a0", 1).Scan(&rev)
					}
					got, err := reader(ctx, "a0", 1, models, nil)
					if err == nil && (len(got.Used) != 16 || got.Used["m0"] != "2026-01-04T23:55:00Z") {
						return fmt.Errorf("incorrect ownership, source or historical usage: %v", got.Used)
					}
					return err
				}
				runWave := func(latencies []time.Duration) {
					var wg sync.WaitGroup
					start := make(chan struct{})
					for i := range clients {
						wg.Go(func() {
							<-start
							begin := time.Now()
							err := read()
							latencies[i] = time.Since(begin)
							if err != nil {
								b.Errorf("refresh: %v", err)
							}
						})
					}
					close(start)
					wg.Wait()
				}
				// Open the whole pool and execute the exact query before sampling.
				runWave(make([]time.Duration, clients))
				const waves = 12
				samples := make([]time.Duration, clients*waves*b.N)
				b.ResetTimer()
				for wave := range waves * b.N {
					runWave(samples[wave*clients:])
				}
				b.StopTimer()
				slices.Sort(samples)
				b.ReportMetric(float64(len(samples))/b.Elapsed().Seconds(), "reads/s")
				for _, p := range []int{50, 95, 100} {
					b.ReportMetric(float64(samples[(len(samples)*p-1)/100])/float64(time.Millisecond), fmt.Sprintf("p%d-ms", p))
				}
			})
		}
	}
}
