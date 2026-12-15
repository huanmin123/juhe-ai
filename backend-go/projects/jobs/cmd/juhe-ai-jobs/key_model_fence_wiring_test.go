package main

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/accounthealth"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
)

func TestKeyModelFenceSettlerUsesGatewayNamespaceAndSharedClient(t *testing.T) {
	for _, namespace := range []string{"dev", "juhe-ai:dev"} {
		t.Run(namespace, func(t *testing.T) {
			server := miniredis.RunT(t)
			assembly := &workerAssembly{config: workerConfig{RedisURL: "redis://" + server.Addr(), RedisNamespace: namespace}, logger: slog.Default()}
			settle, err := assembly.wireKeyModelProbeFenceSettler()
			if err != nil || settle == nil {
				t.Fatalf("settler: %v", err)
			}
			_, client, err := assembly.crossProcessState()
			if err != nil || client == nil || len(assembly.closers) != 1 {
				t.Fatalf("shared client: %v closers=%d", err, len(assembly.closers))
			}
			hash := strings.Repeat("a", 64)
			// Gateway chain_runtime passes DomainNamespace to NewKeyModelRedisKeys,
			// whose prefix is NamespacedKey of this exact group.
			gatewayPrefix := rediscfg.NamespacedKey("juhe-ai:gateway-account-circuit-key-model", rediscfg.DomainNamespace(namespace, rediscfg.DomainKeyModel))
			key := gatewayPrefix + ":mainProbeFence:" + hash
			server.Set(key, "owner")
			server.SetTTL(key, time.Minute)
			if err := settle(context.Background(), accounthealth.KeyModelFence{CapabilityHash: hash, DispatchRevision: 1, OwnerID: "owner"}, true); err != nil {
				t.Fatal(err)
			}
			if server.Exists(key) {
				t.Fatalf("gateway key was not cleared: %s", key)
			}
			assembly.closeStores()
			if err := client.Ping(context.Background()).Err(); err == nil {
				t.Fatal("shared Redis client remained open")
			}
		})
	}
}
