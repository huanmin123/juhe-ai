package gatewaydispatch

import (
	"context"
	"errors"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

// 高并发分组准备路径的错误传播。

type errorLaneConcurrencyStore struct{}

func (errorLaneConcurrencyStore) LoadCurrentAsync(context.Context, []string) (map[string]int, error) {
	return nil, errPortBoom
}

func (errorLaneConcurrencyStore) LoadCurrentRPMAsync(context.Context, []string) (map[string]AccountRPMState, error) {
	return map[string]AccountRPMState{}, nil
}

func (errorLaneConcurrencyStore) LoadCurrentByLaneAsync(context.Context, []string, string) (map[string]int, error) {
	return nil, errPortBoom
}

func (errorLaneConcurrencyStore) TryAcquireAsync(context.Context, string, int, AccountConcurrencyAcquireOptions) (ConcurrencySlot, error) {
	return ConcurrencySlot{Acquired: true}, nil
}

// 高并发繁忙检查（errorBusyAffinity）已随等待分支退役删除；快照刷新与热度
// 排序的错误传播用例保留。
func TestPrepareDispatchAccountsHighConcurrencyErrorsPropagate(t *testing.T) {
	cases := []struct {
		name  string
		setup func(engine *Engine)
	}{
		{"snapshot_refresh", func(engine *Engine) { engine.Concurrency = errorLaneConcurrencyStore{} }},
		{"hot_quality", func(engine *Engine) { engine.HotQuality = errorHotQualityPort{} }},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			pipeline, engine, _, _ := newPipeline(t)
			testCase.setup(engine)
			policy := gatewayruntimecache.GroupSchedulingPolicy{}
			input := dispatchPreparationInput(t, testAccounts("a-1"))
			input.GroupAccess = ordinaryGroupAccess(&policy)
			_, err := pipeline.PrepareDispatchAccounts(context.Background(), input)
			if !errors.Is(err, errPortBoom) {
				t.Fatalf("expected 端口爆炸, got %v", err)
			}
		})
	}
}
