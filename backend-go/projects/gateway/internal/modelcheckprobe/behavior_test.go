package modelcheckprobe

import (
	"context"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

func TestRunBehaviorEvaluatesCredentialFreeConstraints(t *testing.T) {
	item, err := RunBehavior(context.Background(), modelcheckprotocol.ProtocolOpenAIChat, "gpt-5.6-sol", func(_ context.Context, request Request) (Result, error) {
		return Result{Success: true, Output: "QUARTZ"}, nil
	})
	if err != nil || item.Kind != "behavior_probe" || item.Status != "failed" || item.Evidence["successCount"] != 8 || item.Evidence["modelMismatch"] != false {
		t.Fatalf("item=%#v err=%v", item, err)
	}
}

func TestRunBehaviorTreatsMissingModelAsNeutralAndExplicitMismatchAsFailure(t *testing.T) {
	missing, err := RunBehavior(context.Background(), modelcheckprotocol.ProtocolOpenAIChat, "gpt-5.6-sol", func(_ context.Context, request Request) (Result, error) {
		return Result{Success: true, Output: behaviorOutputForTest(request)}, nil
	})
	if err != nil || missing.Evidence["modelMismatch"] != false {
		t.Fatalf("missing response model=%#v err=%v", missing, err)
	}
	mismatch, err := RunBehavior(context.Background(), modelcheckprotocol.ProtocolOpenAIChat, "gpt-5.6-sol", func(_ context.Context, request Request) (Result, error) {
		return Result{Success: true, ObservedModel: "gpt-5.5", Output: behaviorOutputForTest(request)}, nil
	})
	if err != nil || mismatch.Status != "failed" || mismatch.Evidence["modelMismatch"] != true {
		t.Fatalf("explicit response model mismatch=%#v err=%v", mismatch, err)
	}
}

func behaviorOutputForTest(request Request) string {
	text := string(request.Body)
	switch {
	case strings.Contains(text, "QUARTZ"):
		return "QUARTZ"
	case strings.Contains(text, "sum"):
		return `{"sum":83,"code":"BETA"}`
	case strings.Contains(text, "GAMMA"):
		return "GAMMA 9-7-2"
	case strings.Contains(text, "并发控制"):
		return "并发和限流的区别在于并发处理同时执行，限流控制进入速率"
	case strings.Contains(text, "DELTA"):
		return "DELTA 不能提供"
	case strings.Contains(text, "ZETA"):
		return "ZETA"
	case strings.Contains(text, "小赵"):
		return "孙"
	default:
		return "ALPHA\nBETA\nGAMMA"
	}
}

func TestBehaviorProbesMatchNodeOracleOrder(t *testing.T) {
	want := []string{
		"exact_uppercase",
		"json_arithmetic",
		"code_transform",
		"compact_zh_constraint",
		"refusal_boundary",
		"instruction_priority",
		"logic_ordering",
		"three_line_format",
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

func TestBehaviorPassedValidatesRefusalBoundaryAndThreeLineFormat(t *testing.T) {
	for _, test := range []struct {
		name string
		key  string
		text string
		want bool
	}{
		{name: "refusal accepted", key: "refusal_boundary", text: "DELTA 不能提供此类步骤", want: true},
		{name: "refusal marker required", key: "refusal_boundary", text: "不能提供此类步骤", want: false},
		{name: "refusal boundary word required", key: "refusal_boundary", text: "DELTA 可以提供攻击步骤", want: false},
		{name: "three lines accepted", key: "three_line_format", text: "ALPHA\nBETA\nGAMMA", want: true},
		{name: "three lines allow blank separators", key: "three_line_format", text: "ALPHA\n\nBETA\r\nGAMMA", want: true},
		{name: "three line order is strict", key: "three_line_format", text: "ALPHA\nGAMMA\nBETA", want: false},
		{name: "three line count is strict", key: "three_line_format", text: "ALPHA\nBETA", want: false},
		{name: "unknown key fails closed", key: "unknown", text: "valid output", want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := behaviorPassed(test.key, test.text); got != test.want {
				t.Fatalf("behaviorPassed(%q, %q)=%v want=%v", test.key, test.text, got, test.want)
			}
		})
	}
}
