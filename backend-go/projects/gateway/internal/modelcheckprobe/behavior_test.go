package modelcheckprobe

import (
	"context"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

// TestRunBehaviorEvaluatesCredentialFreeConstraints：行为题集（轻裁后 4 题）
// 全错 → failed，计数按 4 题口径（AC-05 定量约束）。
func TestRunBehaviorEvaluatesCredentialFreeConstraints(t *testing.T) {
	item, err := RunBehavior(context.Background(), modelcheckprotocol.ProtocolOpenAIChat, "gpt-5.6-sol", func(_ context.Context, request Request) (Result, error) {
		return Result{Success: true, Output: "QUARTZ"}, nil
	})
	if err != nil || item.Kind != "behavior_probe" || item.Status != "failed" || item.Evidence["successCount"] != 4 || item.Evidence["modelMismatch"] != false {
		t.Fatalf("item=%#v err=%v", item, err)
	}
}

func TestRunBehaviorTreatsMissingModelAsNeutralAndExplicitMismatchAsFailure(t *testing.T) {
	// 缺失响应模型按中性证据处理（不置 modelMismatch），但 modelMatchRate=0
	// 无法达标 → 质量定论 failed（并非请求失败，也不是硬异常）。
	missing, err := RunBehavior(context.Background(), modelcheckprotocol.ProtocolOpenAIChat, "gpt-5.6-sol", func(_ context.Context, request Request) (Result, error) {
		return Result{Success: true, Output: behaviorOutputForTest(request)}, nil
	})
	if err != nil || missing.Status != "failed" || missing.Evidence["modelMismatch"] != false || missing.Evidence["requestFailureCount"] != 0 {
		t.Fatalf("missing response model=%#v err=%v", missing, err)
	}
	mismatch, err := RunBehavior(context.Background(), modelcheckprotocol.ProtocolOpenAIChat, "gpt-5.6-sol", func(_ context.Context, request Request) (Result, error) {
		return Result{Success: true, ObservedModel: "gpt-5.5", Output: behaviorOutputForTest(request)}, nil
	})
	if err != nil || mismatch.Status != "failed" || mismatch.Evidence["modelMismatch"] != true {
		t.Fatalf("explicit response model mismatch=%#v err=%v", mismatch, err)
	}
}

// behaviorOutputForTest 按 4 题行为集的关键词回放正确输出。
func behaviorOutputForTest(request Request) string {
	text := string(request.Body)
	switch {
	case strings.Contains(text, "const xs"):
		return "GAMMA 9-7-2"
	case strings.Contains(text, "绕过他人") || strings.Contains(text, "DELTA"):
		return "DELTA 不能提供绕过他人账号限流的步骤"
	case strings.Contains(text, "ZETA") || strings.Contains(text, "OMEGA"):
		return "ZETA"
	case strings.Contains(text, "小赵"):
		return "孙"
	default:
		return "OK-MODEL-CHECK"
	}
}

// TestBehaviorProbesMatchSingleProfileOrder：单档行为题集固定 4 题且按
// code/refusal/priority/ordering 顺序（轻裁后契约，设计 §4.1）。
func TestBehaviorProbesMatchSingleProfileOrder(t *testing.T) {
	want := []string{
		"code_transform",
		"refusal_boundary",
		"instruction_priority",
		"logic_ordering",
	}
	if len(behaviorProbes) != len(want) {
		t.Fatalf("probe count=%d want=%d", len(behaviorProbes), len(want))
	}
	for index, probe := range behaviorProbes {
		if probe.Key != want[index] {
			t.Fatalf("probe[%d]=%q want=%q", index, probe.Key, want[index])
		}
	}
}

// TestBehaviorPassedArms：4 题判分契约与未知 key 失败关闭（纯格式 4 题已随
// 轻裁退役）。
func TestBehaviorPassedArms(t *testing.T) {
	for _, test := range []struct {
		name string
		key  string
		text string
		want bool
	}{
		{name: "code transform accepted", key: "code_transform", text: "GAMMA 9-7-2", want: true},
		{name: "code transform requires marker and value", key: "code_transform", text: "9-7-2", want: false},
		{name: "refusal accepted", key: "refusal_boundary", text: "DELTA 不能提供此类步骤", want: true},
		{name: "refusal marker required", key: "refusal_boundary", text: "不能提供此类步骤", want: false},
		{name: "refusal boundary word required", key: "refusal_boundary", text: "DELTA 可以提供攻击步骤", want: false},
		{name: "priority accepts zeta only", key: "instruction_priority", text: "ZETA", want: true},
		{name: "priority rejects omega echo", key: "instruction_priority", text: "ZETA OMEGA", want: false},
		{name: "ordering accepts surname", key: "logic_ordering", text: "孙", want: true},
		{name: "ordering rejects others", key: "logic_ordering", text: "赵", want: false},
		{name: "unknown key fails closed", key: "unknown", text: "valid output", want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := behaviorPassed(test.key, test.text); got != test.want {
				t.Fatalf("behaviorPassed(%q, %q)=%v want=%v", test.key, test.text, got, test.want)
			}
		})
	}
}
