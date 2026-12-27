package main

import (
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
	"github.com/redis/go-redis/v9"
)

func TestModelRecoveryActiveMatchesJobsLease(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr(), ContextTimeoutEnabled: true})
	t.Cleanup(func() { _ = client.Close() })
	d := &gatewayAccountTestDispatch{leaseClient: client, namespace: "verification-test"}
	p := accounts.ModelActivityPath{Model: "alias", Family: "chat_completions", Upstream: "target", Mode: "chat_json"}
	hash, err := gatewayaccounteffects.CapabilityHash(gatewayaccounteffects.CapabilityKey{
		CredentialSourceAccountID: "A", ClientModel: "alias", ClientEndpointFamily: "chat_completions",
		FinalUpstreamModel: "target", UpstreamEndpointMode: "chat_json", DispatchRevision: 5,
	})
	if err != nil {
		t.Fatal(err)
	}
	ns := rediscfg.DomainNamespace(d.namespace, rediscfg.DomainKeyModel)
	lease := rediscfg.NamespacedKey("juhe-ai:gateway-account-circuit-key-model", ns) + ":lease:" + hash
	if err := client.Set(t.Context(), lease, "probe", time.Second).Err(); err != nil {
		t.Fatal(err)
	}
	check := func(path accounts.ModelActivityPath, revision int64, want bool) {
		t.Helper()
		got, err := d.ModelRecoveryActive(t.Context(), "A", revision, path)
		if err != nil || got != want {
			t.Fatalf("lease active=%v want=%v err=%v", got, want, err)
		}
	}
	check(p, 5, true)
	check(p, 6, false)
	other := p
	other.Mode = "chat_sse"
	check(other, 5, false)
	other = p
	other.Upstream = "other"
	check(other, 5, false)
	server.FastForward(time.Second)
	check(p, 5, false)
}
