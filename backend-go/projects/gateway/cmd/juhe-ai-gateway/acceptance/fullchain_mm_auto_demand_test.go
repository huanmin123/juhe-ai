package acceptance

import (
	"database/sql"
	"fmt"
	"net/http"
	"testing"
	"time"

	platformmock "github.com/huanminabc/juhe-ai/backend-go-platform/mockupstream"
)

// TestMMModelDemand exercises real foreground demand and jobs arbitration.
// Only the dormant precondition is seeded, in the fixture's temporary PG:
// normal recovery has stopped and its Redis task has already been reclaimed.
func TestMMModelDemand(t *testing.T) {
	requireFullchainGate(t)
	f := startFullchainFixture(t)
	f.admin.do(http.MethodPatch, "/__aisys__/api/settings", map[string]any{
		"sameAccountRetryFastFailMaxMs": 0,
	}, wantStatus(http.StatusOK))
	route := func(tag string, sources, limit int) fullchainRoute {
		accounts := make([]fullchainAccountSpec, sources)
		for i := range accounts {
			accounts[i].extra = map[string]any{
				"supportedModels":  acceptanceExactModels(acceptanceModel, fullchainProbeModel),
				"healthCheckModel": fullchainProbeModel, "backgroundProbeEnabled": true,
				"concurrencyLimit": limit,
			}
		}
		return f.newRoute("MM-demand-"+tag, "normal", []fullchainGroupSpec{{accounts: accounts}}, nil, nil)
	}

	t.Run("assist", func(t *testing.T) {
		r := route("assist", 1, 100)
		key := r.upstreamKeys[0]
		if got := f.chatT(t, r.apiKey, chatBody(fullchainProbeModel, "warm up another model")); got.Status != http.StatusOK {
			t.Fatalf("source warmup status=%d", got.Status)
		}
		waitMMAC42Health(t, f, r.accountIDs[0], func(h map[string]any) bool {
			return mmAC42PathStatus(h, fullchainProbeModel, "chat_json") == "normal" && mmAC42PathStatus(h, acceptanceModel, "chat_json") == "unverified"
		})
		// Only the four original requests are held, before response headers.
		// Neither the independent challenge nor the 96 followers can release them.
		f.mock.script(key, fullchainHoldScenario, fullchainHoldScenario, fullchainHoldScenario, fullchainHoldScenario)
		defer f.mock.releaseHold(key)
		leaders := mmDemandWave(f, r, 4)
		mmWaitForHits(f, key, 5) // includes the successful warmup
		if len(f.mock.protocolCallsByKeyModel(key, acceptanceModel)) != 4 || f.mock.challengeCount(key, "") != 0 {
			t.Fatal("expected exactly four first-use requests and no speculative probe")
		}
		followers := mmDemandWave(f, r, 96)
		followers(t)
		if n := f.mock.challengeCount(key, acceptanceModel); n != 1 || f.mock.challengeCount(key, "") != 1 {
			t.Fatalf("expected one shared first-use verification, got %d for target", n)
		}
		if n := len(f.mock.protocolCallsByKeyModel(key, acceptanceModel)); n != 100 {
			t.Fatalf("followers did not dispatch exactly once before leaders completed: calls=%d", n)
		}
		f.mock.releaseHold(key)
		leaders(t)
		mmDemandStatus(t, f, r.accountIDs[0], "normal")
	})

	t.Run("emergency", func(t *testing.T) {
		r := route("emergency", 1, 100)
		key := r.upstreamKeys[0]
		mmDemandDormant(t, f, r.accountIDs[0])
		f.mock.setChallenge(key, fullchainHoldScenario)
		defer f.mock.releaseHold(key)
		complete := mmDemandWave(f, r, 100)
		mmDemandLedger(t, f, r, "emergency", true)
		mmWaitForDemandProbe(t, f, key, acceptanceModel)
		if n := len(f.mock.callsByKey(key)); n != 0 {
			t.Fatalf("%d business requests reached the isolated source before recovery", n)
		}
		f.mock.releaseHold(key)
		complete(t)
		mmDemandLedger(t, f, r, "emergency", false)
		mmDemandStatus(t, f, r.accountIDs[0], "normal")
		if calls, probes := len(f.mock.protocolCallsByKeyModel(key, acceptanceModel)), f.mock.challengeCount(key, ""); calls != 100 || probes != 1 {
			t.Fatalf("100 concurrent callers produced %d business calls and %d probes", calls, probes)
		}
	})

	t.Run("emergency_failure", func(t *testing.T) {
		r := route("failed", 1, 1)
		key := r.upstreamKeys[0]
		mmDemandDormant(t, f, r.accountIDs[0])
		f.mock.setChallenge(key, platformmock.ScenarioStatus500)
		resp := f.chatT(t, r.apiKey, chatBody(acceptanceModel, "must not be an upstream probe"))
		if resp.Status == http.StatusOK {
			t.Fatal("failed independent verification released business")
		}
		mmDemandLedger(t, f, r, "emergency", false)
		mmDemandStatus(t, f, r.accountIDs[0], "isolated")
		if f.mock.challengeCount(key, acceptanceModel) != 1 || len(f.mock.callsByKey(key)) != 0 {
			t.Fatal("expected one failed challenge and no business dispatch")
		}
	})

	t.Run("standby", func(t *testing.T) {
		r := route("standby", 3, 1)
		for i := 1; i < 3; i++ {
			mmDemandDormant(t, f, r.accountIDs[i])
			f.mock.setChallenge(r.upstreamKeys[i], fullchainHoldScenario)
			defer f.mock.releaseHold(r.upstreamKeys[i])
		}
		// A single successful business request must finish even while every
		// possible standby challenge is held. It funds only one attempt.
		complete := mmDemandWave(f, r, 1)
		complete(t)
		mmDemandLedger(t, f, r, "standby", true)
		if len(f.mock.protocolCallsByKeyModel(r.upstreamKeys[0], acceptanceModel)) != 1 || f.mock.challengeCount(r.upstreamKeys[0], "") != 0 {
			t.Fatal("healthy source did not exclusively serve the original request")
		}
		for _, key := range r.upstreamKeys[1:] {
			f.mock.releaseHold(key)
		}
		mmDemandLedger(t, f, r, "standby", false)
		recovered, probes := 0, 0
		for i := 1; i < 3; i++ {
			key := r.upstreamKeys[i]
			probes += f.mock.challengeCount(key, "")
			if len(f.mock.callsByKey(key)) != 0 {
				t.Fatal("standby received business traffic")
			}
			want := "isolated"
			if f.mock.challengeCount(key, acceptanceModel) == 1 {
				want = "normal"
				recovered++
			}
			mmDemandStatus(t, f, r.accountIDs[i], want)
		}
		if recovered != 1 || probes != 1 {
			t.Fatalf("one business request recovered %d standby sources with %d probes", recovered, probes)
		}
	})

	t.Run("cross_check", func(t *testing.T) {
		r := route("cross", 1, 2)
		key := r.upstreamKeys[0]
		if got := f.chatT(t, r.apiKey, chatBody(fullchainProbeModel, "previous B success")); got.Status != http.StatusOK {
			t.Fatalf("B status=%d", got.Status)
		}
		waitMMAC42Health(t, f, r.accountIDs[0], func(h map[string]any) bool { return mmAC42PathStatus(h, fullchainProbeModel, "chat_json") == "normal" })
		f.mock.setChallenge(key, fullchainHoldSSEChallenge)
		defer f.mock.releaseHold(key)
		mmAutoIsolate(t, f, r, 0, acceptanceModel)
		mmWaitForDemandProbe(t, f, key, fullchainProbeModel)
		if resp := f.chatT(t, r.apiKey, chatBody(fullchainProbeModel, "B after A failure")); resp.Status != http.StatusOK {
			t.Fatalf("B did not stay available, status=%d", resp.Status)
		}
		mmAutoWaitStatus(t, f, r.accountIDs[0], acceptanceModel, "isolated")
		if f.mock.challengeCount(key, fullchainProbeModel) != 1 || len(f.mock.protocolCallsByKeyModel(key, fullchainProbeModel)) != 2 {
			t.Fatal("expected two B business calls and a single independent B cross-check")
		}
	})
}

func mmDemandDormant(t *testing.T, f *fullchainFixture, id string) {
	t.Helper()
	db, err := sql.Open("pgx", f.gw.dsn)
	if err != nil {
		t.Fatalf("open temporary demand database: %v", err)
	}
	defer db.Close()
	_, err = db.ExecContext(t.Context(), `INSERT INTO juhe_business.account_model_health_states
		(account_id,client_model,client_endpoint_family,final_upstream_model,upstream_endpoint_mode,config_revision,
		 status,last_outcome,last_failure_at,retry_eligible_at,reason_code,updated_at)
		SELECT id,$2,'chat_completions',$2,'chat_json',config_revision,'isolated','failure',
		       now()-interval '3 days',now()-interval '2 days','business_upstream_transport_failure',now()-interval '3 days'
		FROM juhe_business.accounts WHERE id=$1`, id, acceptanceModel)
	if err != nil {
		t.Fatalf("seed dormant path: %v", err)
	}
	mmDemandStatus(t, f, id, "isolated")
}

func mmDemandStatus(t *testing.T, f *fullchainFixture, id, want string) {
	t.Helper()
	waitMMAC42Health(t, f, id, func(h map[string]any) bool {
		return mmAC42PathStatus(h, acceptanceModel, "chat_json") == want && mmAC42PathStatus(h, acceptanceModel, "chat_sse") == "unverified"
	})
}

// Assert independent budgets via the same owner-scoped endpoint the UI reads.
func mmDemandLedger(t *testing.T, f *fullchainFixture, r fullchainRoute, mode string, running bool) {
	t.Helper()
	standby, emergency, inFlight := float64(1), float64(12), float64(0)
	if mode == "emergency" {
		emergency--
		if running {
			inFlight++
		}
	} else {
		standby--
	}
	var last map[string]any
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		_, payload := f.admin.do(http.MethodGet, "/__aisys__/api/groups/"+r.groupIDs[0]+"/model-recovery", nil, wantStatus(http.StatusOK))
		last = data(payload)
		targets, _ := last["targets"].([]any)
		if len(targets) == 1 && last["standbyRemaining"] == standby && last["emergencyRemaining"] == emergency && last["emergencyRunning"] == inFlight {
			row, _ := targets[0].(map[string]any)
			if row["mode"] == mode && row["model"] == acceptanceModel && row["family"] == "chat_completions" {
				if running && row["running"] == float64(1) {
					return
				}
				if !running && row["running"] == float64(0) && row["dispatched"] == float64(1) && row["checked"] == float64(1) {
					return
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("missing %s ledger running=%v, last=%v", mode, running, last)
}

func mmWaitForDemandProbe(t *testing.T, f *fullchainFixture, key, model string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && f.mock.challengeCount(key, model) == 0 {
		time.Sleep(25 * time.Millisecond)
	}
	f.mock.mu.Lock()
	defer f.mock.mu.Unlock()
	for _, call := range f.mock.challenges {
		if call.Key == key && call.Model == model && !call.ProbeStream && call.Path == "/v1/chat/completions" {
			return
		}
	}
	t.Fatalf("missing independent JSON challenge for %s", model)
}

func mmDemandWave(f *fullchainFixture, r fullchainRoute, n int) func(*testing.T) {
	done := make(chan error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		go func(i int) {
			<-start
			resp, err := f.chatE(r.apiKey, chatBody(acceptanceModel, fmt.Sprintf("demand wave %d/%d", i, n)))
			if err == nil && resp.Status != http.StatusOK {
				err = fmt.Errorf("request %d status=%d", i, resp.Status)
			}
			done <- err
		}(i)
	}
	close(start)
	return func(t *testing.T) {
		t.Helper()
		timeout := time.After(25 * time.Second)
		for i := 0; i < n; i++ {
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("demand wave: %v", err)
				}
			case <-timeout:
				t.Fatalf("only %d of %d requests completed before held calls were released", i, n)
			}
		}
	}
}
