package gatewaymedia

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestMediaJobRequestSnapshotTargetUpstreamJSONKey 锁定设计契约的 wire 键：
// request_snapshot_json 里出站名固定为 target_upstream_model（snake_case），
// 迁移器与任务续查共用同一键；改成 camelCase 会让在途任务补写/读取失配。
func TestMediaJobRequestSnapshotTargetUpstreamJSONKey(t *testing.T) {
	encoded, err := json.Marshal(MediaJobRequestSnapshot{
		Model:               "client-model",
		TargetUpstreamModel: "upstream-model",
	})
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	payload := string(encoded)
	if !strings.Contains(payload, `"target_upstream_model":"upstream-model"`) {
		t.Fatalf("snapshot JSON misses target_upstream_model key: %s", payload)
	}
	if strings.Contains(payload, "targetUpstreamModel") {
		t.Fatalf("snapshot JSON must not use camelCase key: %s", payload)
	}
}
