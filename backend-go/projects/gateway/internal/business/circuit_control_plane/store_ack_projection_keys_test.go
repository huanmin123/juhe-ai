package circuitcontrolplane

// BUG-0359 P2（2026-11-28，#T183）：ack 入口的投影键词表此前只被 external
// 真实 PG 契约测试覆盖（JUHE_AI_TEST_EXTERNAL=1 门控，日常回归默认跳过），
// BUG-0359 的「J3b 键恒拿 (false,nil)」回归因此未能在发布前暴露。本文件把
// 词表抽出的纯函数钉进无 PG 单测：主键与 J3b 键必须都放行，其余一律拒绝，
// 且键面字面量与 circuitstate 注册表逐字节一致（行级投影键已持久化，注册表
// 漂移会破坏历史行）。

import (
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/circuitstate"
)

func TestProjectionKeyAckableAllowsBothRegisteredProjections(t *testing.T) {
	if !projectionKeyAckable(ProjectionKey) {
		t.Fatal("主运行态投影键必须放行")
	}
	if !projectionKeyAckable(J3bProjectionKey) {
		t.Fatal("J3b 运行态投影键必须放行（BUG-0359 根因回归面）")
	}
	if ProjectionKey != circuitstate.ProjectionKeyRuntime || J3bProjectionKey != circuitstate.ProjectionKeyJ3B {
		t.Fatalf("包内常量必须与 circuitstate 注册表一致: %s / %s", ProjectionKey, J3bProjectionKey)
	}
	if ProjectionKey != "account_circuit_runtime_v1" || J3bProjectionKey != "account_circuit_runtime_j3b_v1" {
		t.Fatalf("投影键字面量已持久化于 outbox 行，漂移会破坏历史行: %s / %s", ProjectionKey, J3bProjectionKey)
	}
}

func TestProjectionKeyAckableRejectsUnknownKeys(t *testing.T) {
	for _, key := range []string{
		"",
		"   ",
		"account_circuit_runtime_v0",
		"account_circuit_runtime_j3b_v2",
		"account_circuit_runtime_v1 ",
		"projection:circuit",
	} {
		if projectionKeyAckable(key) {
			t.Fatalf("未注册投影键必须拒绝: %q", key)
		}
	}
}
