package connectivityhealth

// 连通性检查写入 account_health_hourly 的 PG 集成回归（外部 PG 门禁沿用
// pgtestkit：JUHE_AI_TEST_EXTERNAL=1，日常回归默认跳过）。

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountprobe"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountquality"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/proberepo"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

type connectivityHourlyRecorder struct {
	mu           sync.Mutex
	observations []HourlyObservation
	err          error
}

func (r *connectivityHourlyRecorder) RecordConnectivityHourly(_ context.Context, observation HourlyObservation) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.observations = append(r.observations, observation)
	return r.err
}

func (r *connectivityHourlyRecorder) list() []HourlyObservation {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]HourlyObservation, len(r.observations))
	copy(out, r.observations)
	return out
}

type connectivityHourlyProber struct {
	statusCode int
	success    bool
	err        error
	onProbe    func()
}

func (p *connectivityHourlyProber) ManualConnectivityDiagnostics(_ context.Context, _ *accountprobe.View, _ bool) (*accountquality.ProbeObservation, error) {
	if p.onProbe != nil {
		p.onProbe()
	}
	if p.err != nil {
		return nil, p.err
	}
	status := p.statusCode
	if status == 0 {
		status = 200
	}
	return &accountquality.ProbeObservation{
		Result:   accountquality.ProbeResult{Success: p.success, StatusCode: &status},
		Evidence: accountquality.ProbeEvidence{Connectivity: true},
	}, nil
}

func newConnectivityHourlyPG(t *testing.T) *sql.DB {
	t.Helper()
	return pgtestkit.New(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, connectivityPGSchema)
		return err
	})
}

func seedConnectivityHourlyAccount(t *testing.T, db *sql.DB, id, preset string) {
	t.Helper()
	connectivityPGExec(t, db, `INSERT INTO juhe_business.accounts
		(id, system_account_id, name, account_type, status, connection_driver_code,
		 credentials_encrypted, capability_domain, health_check_endpoint_mode, created_at, updated_at)
		VALUES ($1, 'sys-hourly', $1, 'api_key', 'active', 'gpt',
		 $2, 'image', 'images_json', $3, $3)`,
		id, connectivityPGSeal(t, map[string]any{"api_key": "sk-" + id}), connectivityPGNow)
	connectivityPGSeedCheckModel(t, db, id, "gpt-image-model")
	connectivityPGSeedConnection(t, db, id, preset, "https://"+id+".example.com/v1", "images_json")
	connectivityPGSeedBinding(t, db, "group-"+id, "sys-hourly", id)
}

func newConnectivityHourlyRunner(t *testing.T, db *sql.DB, prober ProbeRunner, sink HourlySink, now func() time.Time) *Runner {
	t.Helper()
	store, err := proberepo.NewStore(proberepo.Config{
		DB:     db,
		Secret: connectivityPGSecret,
		Now:    now,
	})
	if err != nil {
		t.Fatal(err)
	}
	runner, err := NewRunner(Config{
		DB:          db,
		Reader:      store,
		Prober:      prober,
		Hourly:      sink,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:         now,
		Concurrency: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	return runner
}

func TestConnectivityRunnerWritesHourlyStripSuccessPG(t *testing.T) {
	db := newConnectivityHourlyPG(t)
	ctx := context.Background()
	seedConnectivityHourlyAccount(t, db, "j2-ok", "gpt_openai_v1")
	sink := &connectivityHourlyRecorder{}
	runner := newConnectivityHourlyRunner(t, db, &connectivityHourlyProber{success: true, statusCode: 200}, sink, func() time.Time { return connectivityPGNowTime })

	result, err := runner.Run(ctx)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if result.Succeeded != 1 {
		t.Fatalf("result = %+v, want 1 success", result)
	}
	observations := sink.list()
	if len(observations) != 1 {
		t.Fatalf("hourly observations = %#v, want 1", observations)
	}
	observation := observations[0]
	if observation.AccountID != "j2-ok" || observation.SystemAccountID != "sys-hourly" || observation.ProviderCode != "gpt" {
		t.Fatalf("hourly observation identity wrong: %+v", observation)
	}
	if !observation.Success || observation.StatusCode != 200 || !observation.ObservedAt.Equal(connectivityPGNowTime) {
		t.Fatalf("hourly observation result wrong: %+v", observation)
	}
	if !strings.HasPrefix(observation.OutcomeID, "connectivity:") {
		t.Fatalf("hourly outcome id wrong: %q", observation.OutcomeID)
	}
}

func TestConnectivityRunnerWritesHourlyStripFailurePG(t *testing.T) {
	t.Run("auth failure", func(t *testing.T) {
		db := newConnectivityHourlyPG(t)
		seedConnectivityHourlyAccount(t, db, "j2-auth", "gpt_openai_v1")
		sink := &connectivityHourlyRecorder{}
		runner := newConnectivityHourlyRunner(t, db, &connectivityHourlyProber{success: false, statusCode: 401}, sink, func() time.Time { return connectivityPGNowTime })
		result, err := runner.Run(context.Background())
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if result.AuthFailed != 1 {
			t.Fatalf("result = %+v, want 1 auth failed", result)
		}
		observations := sink.list()
		if len(observations) != 1 || observations[0].Success || observations[0].StatusCode != 401 || observations[0].ErrorCode != "connectivity_auth_failed" {
			t.Fatalf("auth failure hourly observation wrong: %#v", observations)
		}
	})
	t.Run("probe execution error", func(t *testing.T) {
		db := newConnectivityHourlyPG(t)
		seedConnectivityHourlyAccount(t, db, "j2-err", "gpt_openai_v1")
		sink := &connectivityHourlyRecorder{}
		runner := newConnectivityHourlyRunner(t, db, &connectivityHourlyProber{err: errors.New("dial failed")}, sink, func() time.Time { return connectivityPGNowTime })
		result, err := runner.Run(context.Background())
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if result.Transient != 1 {
			t.Fatalf("result = %+v, want 1 transient", result)
		}
		observations := sink.list()
		if len(observations) != 1 || observations[0].Success || observations[0].ErrorCode != "connectivity_probe_error" {
			t.Fatalf("probe error hourly observation wrong: %#v", observations)
		}
	})
	t.Run("non-auth 4xx", func(t *testing.T) {
		db := newConnectivityHourlyPG(t)
		seedConnectivityHourlyAccount(t, db, "j2-4xx", "gpt_openai_v1")
		sink := &connectivityHourlyRecorder{}
		runner := newConnectivityHourlyRunner(t, db, &connectivityHourlyProber{success: false, statusCode: 400}, sink, func() time.Time { return connectivityPGNowTime })
		result, err := runner.Run(context.Background())
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if result.Transient != 1 {
			t.Fatalf("result = %+v, want 1 transient", result)
		}
		observations := sink.list()
		if len(observations) != 1 || observations[0].Success || observations[0].StatusCode != 400 || observations[0].ErrorCode != "connectivity_probe_failed" {
			t.Fatalf("4xx hourly observation wrong: %#v", observations)
		}
	})
}

func TestConnectivityRunnerSkipsHourlyStripWhenNoObservationPG(t *testing.T) {
	t.Run("missing probe spec", func(t *testing.T) {
		db := newConnectivityHourlyPG(t)
		seedConnectivityHourlyAccount(t, db, "j2-nospec", "unknown_preset")
		sink := &connectivityHourlyRecorder{}
		runner := newConnectivityHourlyRunner(t, db, &connectivityHourlyProber{success: true, statusCode: 200}, sink, func() time.Time { return connectivityPGNowTime })
		result, err := runner.Run(context.Background())
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if result.Transient != 1 || result.Probed != 1 {
			t.Fatalf("result = %+v, want missing-spec transient outcome", result)
		}
		if observations := sink.list(); len(observations) != 0 {
			t.Fatalf("missing probe spec must not write hourly strip: %#v", observations)
		}
		var errorCode sql.NullString
		if err := db.QueryRow(`SELECT last_health_check_error_code FROM juhe_business.accounts WHERE id = 'j2-nospec'`).Scan(&errorCode); err != nil {
			t.Fatal(err)
		}
		if errorCode.String != "connectivity_probe_spec_missing" {
			t.Fatalf("missing spec error code = %q", errorCode.String)
		}
	})
	t.Run("stale affected=0", func(t *testing.T) {
		db := newConnectivityHourlyPG(t)
		seedConnectivityHourlyAccount(t, db, "j2-stale", "gpt_openai_v1")
		sink := &connectivityHourlyRecorder{}
		prober := &connectivityHourlyProber{success: true, statusCode: 200, onProbe: func() {
			connectivityPGExec(t, db, `UPDATE juhe_business.accounts SET config_revision = config_revision + 1 WHERE id = 'j2-stale'`)
		}}
		runner := newConnectivityHourlyRunner(t, db, prober, sink, func() time.Time { return connectivityPGNowTime })
		result, err := runner.Run(context.Background())
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if result.Stale != 1 {
			t.Fatalf("result = %+v, want 1 stale", result)
		}
		if observations := sink.list(); len(observations) != 0 {
			t.Fatalf("stale update must not write hourly strip: %#v", observations)
		}
	})
	t.Run("health fact write failure", func(t *testing.T) {
		db := newConnectivityHourlyPG(t)
		seedConnectivityHourlyAccount(t, db, "j2-writeerr", "gpt_openai_v1")
		sink := &connectivityHourlyRecorder{}
		prober := &connectivityHourlyProber{success: true, statusCode: 200, onProbe: func() {
			connectivityPGExec(t, db, `ALTER TABLE juhe_business.accounts RENAME TO accounts_hourly_offline`)
		}}
		runner := newConnectivityHourlyRunner(t, db, prober, sink, func() time.Time { return connectivityPGNowTime })
		result, err := runner.Run(context.Background())
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if result.Skipped != 1 {
			t.Fatalf("result = %+v, want 1 skipped", result)
		}
		if observations := sink.list(); len(observations) != 0 {
			t.Fatalf("health fact write failure must not write hourly strip: %#v", observations)
		}
	})
}

func TestConnectivityRunnerHourlySinkFailureDoesNotBlockHealthFactPG(t *testing.T) {
	db := newConnectivityHourlyPG(t)
	seedConnectivityHourlyAccount(t, db, "j2-sinkerr", "gpt_openai_v1")
	sink := &connectivityHourlyRecorder{err: errors.New("stats db unavailable")}
	runner := newConnectivityHourlyRunner(t, db, &connectivityHourlyProber{success: true, statusCode: 200}, sink, func() time.Time { return connectivityPGNowTime })
	result, err := runner.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if result.Succeeded != 1 {
		t.Fatalf("result = %+v, want 1 success despite sink error", result)
	}
	if observations := sink.list(); len(observations) != 1 {
		t.Fatalf("sink must still be called: %#v", observations)
	}
	var lastCheck, lastSuccess sql.NullString
	if err := db.QueryRow(`SELECT last_health_check_at, last_health_success_at FROM juhe_business.accounts WHERE id = 'j2-sinkerr'`).Scan(&lastCheck, &lastSuccess); err != nil {
		t.Fatal(err)
	}
	if !lastCheck.Valid || lastCheck.String == "" || !lastSuccess.Valid || lastSuccess.String == "" {
		t.Fatalf("health fact must be written despite sink failure: lastCheck=%v lastSuccess=%v", lastCheck, lastSuccess)
	}
}

func TestConnectivityRunnerHourlyObservationsSameHourFailureThenSuccessPG(t *testing.T) {
	db := newConnectivityHourlyPG(t)
	seedConnectivityHourlyAccount(t, db, "j2-flip", "gpt_openai_v1")
	sink := &connectivityHourlyRecorder{}
	now := time.Date(2026, 11, 21, 10, 5, 0, 0, time.UTC)
	prober := &connectivityHourlyProber{success: false, statusCode: 500}
	runner := newConnectivityHourlyRunner(t, db, prober, sink, func() time.Time { return now })
	if result, err := runner.Run(context.Background()); err != nil {
		t.Fatalf("first run: %v", err)
	} else if result.Transient != 1 {
		t.Fatalf("first result = %+v, want 1 transient", result)
	}
	now = time.Date(2026, 11, 21, 10, 55, 0, 0, time.UTC)
	prober.success = true
	prober.statusCode = 200
	if result, err := runner.Run(context.Background()); err != nil {
		t.Fatalf("second run: %v", err)
	} else if result.Succeeded != 1 {
		t.Fatalf("second result = %+v, want 1 success", result)
	}
	observations := sink.list()
	if len(observations) != 2 {
		t.Fatalf("hourly observations = %#v, want failure then success", observations)
	}
	if observations[0].Success || !observations[1].Success {
		t.Fatalf("same-hour observations order wrong: %#v", observations)
	}
	if observations[0].ObservedAt.Format("2006-01-02T15") != observations[1].ObservedAt.Format("2006-01-02T15") {
		t.Fatalf("expected same stat hour: %v / %v", observations[0].ObservedAt, observations[1].ObservedAt)
	}
}
