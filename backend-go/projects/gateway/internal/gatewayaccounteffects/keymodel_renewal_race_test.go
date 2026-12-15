package gatewayaccounteffects

import (
	"context"
	"errors"
	"testing"
	"time"
)

type t388RenewalStore struct {
	KeyModelRuntimeStore
	entered        chan struct{}
	result         chan struct{}
	releaseEntered chan struct{}
	releaseResult  chan struct{}
	renewed        *KeyModelForegroundPermit
	renewErr       error
}

func (s *t388RenewalStore) RenewForeground(context.Context, KeyModelForegroundPermit) (*KeyModelForegroundPermit, error) {
	close(s.entered)
	<-s.result
	return s.renewed, s.renewErr
}

func (s *t388RenewalStore) ReleaseForeground(ctx context.Context, permit KeyModelForegroundPermit) (bool, error) {
	close(s.releaseEntered)
	<-s.releaseResult
	return s.KeyModelRuntimeStore.ReleaseForeground(ctx, permit)
}

func t388Wait(t *testing.T, ch <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatalf("等待 %s 超时", label)
	}
}

func TestT388RenewalLateResultAfterStop(t *testing.T) {
	for _, stop := range []string{"precommit", "terminal"} {
		for _, result := range []string{"error", "lost", "success"} {
			t.Run(stop+"/"+result, func(t *testing.T) {
				store := &t388RenewalStore{
					KeyModelRuntimeStore: newMockKeyModelStore(),
					entered:              make(chan struct{}), result: make(chan struct{}),
					releaseEntered: make(chan struct{}), releaseResult: make(chan struct{}),
				}
				switch result {
				case "error":
					store.renewErr = errors.New("renew failed")
				case "success":
					store.renewed = &KeyModelForegroundPermit{AttemptID: "late-renewal"}
				}
				logger := &t312CapturingLogger{}
				attempt, scheduler := t312Prepare(t, store, GatewayKeyModelCapability{AccountID: "acc-1", Capability: testCapability()}, logger)
				const failed = `juhe_ai_gateway_key_model_permit_failures_total{service="juhe-ai",stage="renew_failed"}`
				const lost = `juhe_ai_gateway_key_model_permit_failures_total{service="juhe-ai",stage="renew_lost"}`
				const success = `juhe_ai_gateway_key_model_permit_settlements_total{outcome="complete_success",service="juhe-ai"}`
				const unknown = `juhe_ai_gateway_key_model_permit_settlements_total{outcome="unknown",service="juhe-ai"}`
				beforeFailed, beforeLost := t312MetricValue(t, failed), t312MetricValue(t, lost)
				beforeSuccess, beforeUnknown := t312MetricValue(t, success), t312MetricValue(t, unknown)
				renewDone := make(chan struct{})
				go func() { scheduler.Fire(); close(renewDone) }()
				t388Wait(t, store.entered, "续租进入")
				settled := make(chan struct{})
				if stop == "precommit" {
					attempt.MarkPrecommit()
				} else {
					go func() { _ = attempt.ReportCompleteSuccess(context.Background()); close(settled) }()
				}
				t388Wait(t, store.releaseEntered, "释放进入")
				close(store.result)
				t388Wait(t, renewDone, "续租返回")
				select {
				case <-attempt.PermitLost():
					t.Error("停止后迟到的续租不能触发失租")
				default:
				}
				if scheduler.Pending() != 0 {
					t.Errorf("停止后不应重新排程，pending=%d", scheduler.Pending())
				}
				if permit := attempt.snapshotPermit(); permit.AttemptID != "att-t312" {
					t.Errorf("迟到续租改变许可: %+v", permit)
				}
				if got := t312MetricValue(t, failed); got != beforeFailed {
					t.Errorf("续租失败指标被污染: %v -> %v", beforeFailed, got)
				}
				if got := t312MetricValue(t, lost); got != beforeLost {
					t.Errorf("失租指标被污染: %v -> %v", beforeLost, got)
				}
				if logger.has("foreground_permit_renew_failed") || logger.has("foreground_permit_renew_lost") {
					t.Error("迟到结果不应产生续租失败日志")
				}
				close(store.releaseResult)
				if stop == "terminal" {
					t388Wait(t, settled, "终态结算")
				} else {
					t312WaitFor(t, func() bool { attempt.mu.Lock(); defer attempt.mu.Unlock(); return attempt.released }, "等待异步释放")
					if err := attempt.ReportCompleteSuccess(context.Background()); err != nil {
						t.Fatal(err)
					}
				}
				if err := attempt.ReportUnknown(context.Background()); err != nil {
					t.Fatal(err)
				}
				if got := t312MetricValue(t, success); got != beforeSuccess+1 {
					t.Errorf("成功必须且只能结算一次: %v -> %v", beforeSuccess, got)
				}
				if got := t312MetricValue(t, unknown); got != beforeUnknown {
					t.Errorf("迟到续租或重复结算改变结果: %v -> %v", beforeUnknown, got)
				}
			})
		}
	}
}

func TestT388RenewalBeforeStop(t *testing.T) {
	for _, result := range []string{"error", "lost", "success"} {
		t.Run(result, func(t *testing.T) {
			store := &t388RenewalStore{KeyModelRuntimeStore: newMockKeyModelStore(), entered: make(chan struct{}), result: make(chan struct{}), releaseEntered: make(chan struct{}), releaseResult: make(chan struct{})}
			switch result {
			case "error":
				store.renewErr = errors.New("renew failed")
			case "success":
				store.renewed = &KeyModelForegroundPermit{AttemptID: "renewed"}
			}
			attempt, scheduler := t312Prepare(t, store, GatewayKeyModelCapability{AccountID: "acc-1", Capability: testCapability()}, NopLogger{})
			done := make(chan struct{})
			go func() { scheduler.Fire(); close(done) }()
			t388Wait(t, store.entered, "续租进入")
			close(store.result)
			t388Wait(t, done, "续租返回")
			if result == "success" {
				if scheduler.Pending() != 1 || attempt.snapshotPermit().AttemptID != "renewed" {
					t.Error("成功续租应更新许可并重新排程")
				}
				select {
				case <-attempt.PermitLost():
					t.Error("成功续租不能失租")
				default:
				}
			} else {
				select {
				case <-attempt.PermitLost():
				default:
					t.Error("正常在途续租失败应失租")
				}
				if scheduler.Pending() != 0 {
					t.Error("失租后不能重新排程")
				}
			}
			close(store.releaseResult)
			if err := attempt.ReportCompleteSuccess(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}
