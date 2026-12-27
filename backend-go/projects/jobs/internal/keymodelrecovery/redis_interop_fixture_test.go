package keymodelrecovery

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/exactkeyprobe"
)

// TestNodeRedisRecoveryInteropFixture is opt-in. Its Node driver owns an
// isolated Redis namespace, publishes the failure intent, and removes all
// fixture keys after this test completes.
func TestNodeRedisRecoveryInteropFixture(t *testing.T) {
	url := strings.TrimSpace(os.Getenv("JUHE_AI_KEY_MODEL_REDIS_INTEROP_URL"))
	namespace := strings.TrimSpace(os.Getenv("JUHE_AI_KEY_MODEL_REDIS_INTEROP_NAMESPACE"))
	sourceID := strings.TrimSpace(os.Getenv("JUHE_AI_KEY_MODEL_REDIS_INTEROP_SOURCE_ID"))
	if url == "" || namespace == "" || sourceID == "" {
		t.Skip("Node Redis interop fixture 未启用")
	}
	store, err := OpenRedisStore(RedisConfig{Enabled: true, URL: url, Namespace: namespace})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if err := store.Ping(ctx); err != nil {
		t.Fatalf("ping fixture Redis: %v", err)
	}

	// 账户多 key 退役（2026-12-10）：CapabilityKey 无 key 维度；Node 驱动侧
	// 发布的 due state hash 必须使用退役后的 canonical JSON（6 字段、无
	// keyFingerprint），否则 Redis 存量键族失配作废（运行态可重建）。
	key := CapabilityKey{
		CredentialSourceAccountID: sourceID,
		ClientModel:               "gpt-node-go-interop",
		ClientEndpointFamily:      "chat_completions",
		FinalUpstreamModel:        "gpt-node-go-interop",
		UpstreamEndpointMode:      "chat_json",
		DispatchRevision:          1,
	}
	hash, err := Hash(key)
	if err != nil {
		t.Fatal(err)
	}
	now, err := store.ServerNow(ctx)
	if err != nil {
		t.Fatalf("读取 interop Redis 时间: %v", err)
	}
	due, err := store.ListDue(ctx, now, recoveryBatchLimit)
	if err != nil {
		t.Fatalf("读取 Node 发布的 interop due state: %v", err)
	}
	if len(due) != 1 || due[0].CapabilityHash != hash || due[0].Phase != Open {
		t.Fatalf("Node 发布的 interop due state 不存在或不精确: %#v", due)
	}
	runner := NewRunner(store, redisInteropLoader{input: exactkeyprobe.Input{AccountID: sourceID, DispatchRevision: key.DispatchRevision}}, nil)
	runner.probe = func(_ context.Context, state State, input exactkeyprobe.Input) Outcome {
		if state.CapabilityHash != hash || input.AccountID != sourceID || input.DispatchRevision != key.DispatchRevision {
			t.Errorf("精确恢复输入不匹配: state=%#v input=%#v", state, input)
		}
		return CompleteSuccess
	}

	if err := runner.RunCycle(ctx); err != nil {
		t.Fatalf("recovery cycle: %v", err)
	}
	state := waitForInteropState(t, ctx, store, hash)
	if state.Phase != Closed || state.LastOutcome != CompleteSuccess {
		t.Fatalf("一次完整恢复后应关闭: %#v", state)
	}
}

type redisInteropLoader struct{ input exactkeyprobe.Input }

func (l redisInteropLoader) LoadAccount(context.Context, string) ([]exactkeyprobe.Input, error) {
	return []exactkeyprobe.Input{l.input}, nil
}

func waitForInteropState(t *testing.T, ctx context.Context, store *RedisStore, hash string) State {
	t.Helper()
	for {
		raw, err := store.client.Get(ctx, store.keys.State(hash)).Bytes()
		if err == nil {
			var state State
			if err := json.Unmarshal(raw, &state); err != nil {
				t.Fatalf("读取 interop state: %v", err)
			}
			if state.Phase == Closed {
				return state
			}
		} else {
			t.Fatalf("读取 interop Redis state: %v", err)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("等待 interop 恢复超时: %v", ctx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
}
