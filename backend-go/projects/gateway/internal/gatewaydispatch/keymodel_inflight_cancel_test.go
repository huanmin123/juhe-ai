package gatewaydispatch

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
)

type inflightPermitScheduler struct{ callbacks chan func() }

func (s *inflightPermitScheduler) After(_ int64, fn func()) gatewayaccounteffects.SchedulerHandle {
	s.callbacks <- fn
	return &handoffRenewalHandle{}
}

type inflightPermitAdmission struct{ scheduler *inflightPermitScheduler }

func (a inflightPermitAdmission) Prepare(ctx context.Context, store gatewayaccounteffects.KeyModelRuntimeStore, input gatewayaccounteffects.PrepareGatewayKeyModelAttemptInput) (gatewayaccounteffects.GatewayKeyModelAttemptPreparation, error) {
	input.Scheduler = a.scheduler
	return gatewayaccounteffects.PrepareGatewayKeyModelAttempt(ctx, store, input)
}

type inflightLostPermitStore struct {
	*handoffProbeKeyModelStore
	renewals atomic.Int64
}

func (s *inflightLostPermitStore) RenewForeground(context.Context, gatewayaccounteffects.KeyModelForegroundPermit) (*gatewayaccounteffects.KeyModelForegroundPermit, error) {
	s.renewals.Add(1)
	return nil, errors.New("injected renewal failure")
}

func TestKeyModelInflightPermitLoss(t *testing.T) {
	for _, scenario := range []struct {
		reason string
		gzip   bool
	}{
		{"permit_loss", false}, {"client_cancel", false},
		{"permit_loss", true}, {"client_cancel", true},
	} {
		reason, name := scenario.reason, scenario.reason
		if scenario.gzip {
			name += "_gzip"
		}
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int64
			started := make(chan struct{}, 1)
			closed := make(chan struct{}, 1)
			releaseServer := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				calls.Add(1)
				if scenario.gzip {
					w.Header().Set("Content-Encoding", "gzip")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte{0x1f})
					w.(http.Flusher).Flush()
				}
				select {
				case started <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
					select {
					case closed <- struct{}{}:
					default:
					}
				case <-releaseServer:
				}
			}))
			defer server.Close()
			defer close(releaseServer)

			engine, driver, dispatcher := newTestEngine(t)
			driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}, "a-2": {server.URL + "/v1/chat/completions"}}
			store := &inflightLostPermitStore{handoffProbeKeyModelStore: newHandoffProbeKeyModelStore()}
			scheduler := &inflightPermitScheduler{callbacks: make(chan func(), 4)}
			engine.KeyModelStore = store
			engine.KeyModel = inflightPermitAdmission{scheduler: scheduler}
			req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
			args := fastDispatchArgs(t, req, []AccountCandidate{revisedSingleKeyTestAccount("a-1"), revisedSingleKeyTestAccount("a-2")})
			args.Settings.GatewayAttemptStartMinWindowMs = 0
			signal, cancel := context.WithCancel(context.Background())
			defer cancel()
			audit := &t388Audit{}
			args.AuditCapture = AuditCapture{Context: &frozenAudit{}, Sink: audit}
			received := make(chan struct{}, 1)
			if scenario.gzip {
				driver.partsHeaders = map[string]string{"Accept-Encoding": "gzip"}
				signal = httptrace.WithClientTrace(signal, &httptrace.ClientTrace{
					GotFirstResponseByte: func() {
						select {
						case received <- struct{}{}:
						default:
						}
					},
				})
			}
			args.Signal = signal
			parent := context.Background()
			done := make(chan error, 1)
			go func() {
				result, err := engine.FetchFirstAvailableUpstream(parent, args)
				if result.Response != nil && result.Response.Body != nil {
					_ = result.Response.Body.Close()
				}
				done <- err
			}()
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("首跳未到达上游")
			}
			if scenario.gzip {
				select {
				case <-received:
					// HTTP 头已到达，gzip 解码器仍在等余下的压缩头。
					time.Sleep(25 * time.Millisecond)
				case <-time.After(3 * time.Second):
					t.Fatal("没有收到 200 响应头")
				}
			}
			select {
			case renew := <-scheduler.callbacks:
				if reason == "permit_loss" {
					renew()
				} else {
					cancel()
				}
			case <-time.After(3 * time.Second):
				t.Fatal("未取得真实许可续租回调")
			}
			var err error
			select {
			case err = <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("在途请求未退出")
			}
			select {
			case <-closed:
			case <-time.After(3 * time.Second):
				t.Error("上游请求未释放")
			}
			var aborted *UpstreamRequestAbortedError
			if err == nil {
				t.Error("在途请求终止必须返回错误")
			} else if reason == "permit_loss" && errors.As(err, &aborted) {
				t.Errorf("许可失效不能误报客户端取消：%T %v", err, err)
			} else if reason == "client_cancel" && (!errors.As(err, &aborted) || !aborted.UpstreamRequestStarted) {
				t.Errorf("客户端取消应返回已出站的取消错误：%T %v", err, err)
			}
			if reason == "permit_loss" {
				if !errors.Is(err, ErrKeyModelPermitLost) {
					t.Errorf("未识别为许可失效：%T %v", err, err)
				}
				if len(audit.completions) != 1 || audit.completions[0].ErrorPhase != "gateway_local_dispatch" || audit.completions[0].ErrorCode != KeyModelPermitLostCode {
					t.Errorf("许可失效审计错误：%+v", audit.completions)
				}
			}
			if reason == "permit_loss" && (signal.Err() != nil || parent.Err() != nil || store.renewals.Load() != 1) {
				t.Errorf("许可失效触发条件不符：signal=%v parent=%v renewals=%d", signal.Err(), parent.Err(), store.renewals.Load())
			}
			if calls.Load() != 1 || args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts() != 1 {
				t.Errorf("不得重放：HTTP=%d 真实出站=%d", calls.Load(), args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts())
			}
			if store.recordFailureCalls.Load() != 0 || len(engine.Usage.(*fakeUsage).records) != 0 || dispatcher.handleFailedCalls.Load() != 0 {
				t.Errorf("不得归因账户失败：keyModel=%d usage=%d response=%d", store.recordFailureCalls.Load(), len(engine.Usage.(*fakeUsage).records), dispatcher.handleFailedCalls.Load())
			}
		})
	}
}
