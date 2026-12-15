package gatewayclientip

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

func TestT375LegacyAvoidanceIsolation(t *testing.T) {
	for _, count := range []int{1, 2} {
		t.Run(map[int]string{1: "mixed", 2: "legacy"}[count], func(t *testing.T) {
			server := miniredis.RunT(t)
			a, err := NewAvoidance(AvoidanceOptions{RuntimeStateDriver: RuntimeStateDriverRedis, StateRedisURL: "redis://" + server.Addr(), RedisNamespace: "dev"})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			scope := AvoidanceScopeInput{SystemAccountID: "sys", APIKeyID: "key", ClientIP: "10.0.0.1"}
			key := `juhe-ai:{dev}:state:gateway-client-ip-account-avoidance:entry:{"systemAccountId":"sys","apiKeyId":"key","clientIp":"10.0.0.1"}:a`
			legacy := `{"accountId":"a","statusCode":502,"errorPhase":"upstream_response","failureCount":` + map[int]string{1: "1", 2: "2"}[count] + `}`
			if err := server.Set(key, legacy); err != nil {
				t.Fatal(err)
			}
			server.SetTTL(key, 90*time.Second)
			otherKey := "juhe-ai:{dev}:state:gateway-client-ip-error-circuit:entry:neighbor"
			if err := server.Set(otherKey, "neighbor"); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			accounts := []gatewayruntimecache.OpenAIAccountSecret{account("a", 1, false, false), account("b", 1, false, false)}
			order := func() AvoidanceOrderResult {
				r, e := a.OrderAccountsByClientIPAccountAvoidanceAsync(ctx, accounts, scope, nil)
				if e != nil {
					t.Fatal(e)
				}
				return r
			}
			if r := order(); r.Applied {
				t.Fatalf("legacy count %d applied: %+v", count, r)
			}
			send := func(id string) {
				tr := a.CreateAvoidanceTracker(scope)
				a.RememberPendingFailure(tr, id, id, AccountFailure{ErrorPhase: "upstream_request", ErrorCode: "upstream_transport_failure"})
				if _, e := a.ConfirmAfterFinalFailureAsync(ctx, tr, nil); e != nil {
					t.Fatal(e)
				}
			}
			send("a")
			if r := order(); r.Applied {
				t.Fatalf("old and new samples mixed: %+v", r)
			}
			if got, e := server.Get(key); e != nil || got != legacy || server.TTL(key) != 90*time.Second {
				t.Fatalf("legacy modified: %q ttl=%v err=%v", got, server.TTL(key), e)
			}
			send("a")
			if r := order(); !r.Applied || r.Accounts[0].ID != "b" {
				t.Fatalf("new failures: %+v", r)
			}
			other := scope
			other.ClientIP = "10.0.0.2"
			if r, e := a.OrderAccountsByClientIPAccountAvoidanceAsync(ctx, accounts, other, nil); e != nil || r.Applied {
				t.Fatalf("other source: %+v %v", r, e)
			}
			other = scope
			other.APIKeyID = "other-key"
			if r, e := a.OrderAccountsByClientIPAccountAvoidanceAsync(ctx, accounts, other, nil); e != nil || r.Applied {
				t.Fatalf("other API key: %+v %v", r, e)
			}
			send("b")
			send("b")
			if r := order(); !r.BypassedAllAvoided || r.Applied {
				t.Fatalf("all avoided: %+v", r)
			}
			if _, e := a.ClearForAccountAsync(ctx, a.CreateAvoidanceTracker(scope), "a"); e != nil {
				t.Fatal(e)
			}
			if got, e := server.Get(key); e != nil || got != legacy || server.TTL(key) != 90*time.Second {
				t.Fatalf("clear modified legacy: %q ttl=%v err=%v", got, server.TTL(key), e)
			}
			if got, e := server.Get(otherKey); e != nil || got != "neighbor" {
				t.Fatalf("other domain changed: %q %v", got, e)
			}
			server.FastForward(90 * time.Second)
			if server.Exists(key) {
				t.Fatal("legacy key did not expire naturally")
			}
		})
	}
}
