package gatewaydispatch

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaycircuit"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayclientip"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

// 建连前 dial 阶段（DNS 解析 / TCP dial）失败豁免回归测试：请求从未到达
// 上游，候选排除（failedAccountIDs / 换号扫描）保持不变，但不得喂账户熔断
// ——网关本机 DNS / 出口网络故障时，否则所有账户每次尝试都被记为已证实的
// 上游传输失败，批量污染熔断统计。非 dial 的 started transport 失败行为
// 完全不变（防回归对照）。

func TestIsPreConnectionDialErrorClassifiesDialPhase(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "tcp_dial_refused",
			err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
				Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")}},
			want: true,
		},
		{
			name: "dns_nested_in_dial_op",
			err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
				Err: &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "up.example"}}},
			want: true,
		},
		{
			name: "bare_dns_error",
			err: &url.Error{Op: "Get", URL: "https://up.example/v1/chat/completions",
				Err: &net.DNSError{Err: "no such host", Name: "up.example"}},
			want: true,
		},
		{
			name: "post_connection_read_op",
			err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
				Err: &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}},
			want: false,
		},
		{
			name: "tls_verify_failure",
			err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
				Err: errors.New("tls: failed to verify certificate: x509: certificate signed by unknown authority")},
			want: false,
		},
		{name: "plain_error", err: errors.New("连接被重置"), want: false},
		{name: "nil", err: nil, want: false},
	}
	for _, tc := range cases {
		if got := isPreConnectionDialError(tc.err); got != tc.want {
			t.Fatalf("%s: isPreConnectionDialError = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestIsDialPhaseStartedTransportErrorRequiresStartedWrapper(t *testing.T) {
	started := &StartedTransportError{Err: errors.New("dial tcp: connection refused")}
	if !IsDialPhaseStartedTransportError(&DialPhaseTransportError{Err: started}) {
		t.Fatal("started + dial 标记必须被识别为 dial 阶段 started 失败")
	}
	if IsDialPhaseStartedTransportError(&DialPhaseTransportError{Err: errors.New("缺少 started 包装")}) {
		t.Fatal("缺少 StartedTransportError 包装不得识别为 dial 阶段 started 失败")
	}
	if IsDialPhaseStartedTransportError(started) {
		t.Fatal("无 dial 标记的 started 失败不得识别为 dial 阶段")
	}
	if IsDialPhaseStartedTransportError(nil) {
		t.Fatal("nil 不得识别")
	}
}

// TestRequestUpstreamMarksDialPhaseStartedTransportError: 真实 client.Do 打到
// 已关闭端口，connection refused 属于建连前 dial 阶段，错误必须同时携带
// started 分类与 dial 标记。
func TestRequestUpstreamMarksDialPhaseStartedTransportError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	server.Close() // 只借地址：端口已关闭 → 拒绝连接
	_, err := RequestUpstream(context.Background(), server.URL+"/v1/chat/completions", UpstreamRequestOptions{
		Method:          http.MethodPost,
		Body:            []byte(`{"model":"gpt-test"}`),
		DisableTimeouts: true,
	}, TransportDeps{})
	if err == nil {
		t.Fatal("已关闭端口必须失败")
	}
	var started *StartedTransportError
	if !errors.As(err, &started) {
		t.Fatalf("必须保持 started transport 分类, got %v", err)
	}
	var dialPhase *DialPhaseTransportError
	if !errors.As(err, &dialPhase) {
		t.Fatalf("connection refused 必须标记 dial 阶段, got %v", err)
	}
	if IsProxyConnectStartedTransportError(err) {
		t.Fatal("直连上游的 dial 失败不得标记为代理连接失败")
	}
}

// TestRequestUpstreamMarksProxyConnectFailure: 绑定已关闭的 HTTP 代理时，
// client.Do 的 proxyconnect 失败必须同时携带 dial 阶段与代理连接事实
// （T317：代理主机连接失败可导出为可恢复失败并做代理级跳过）。
func TestRequestUpstreamMarksProxyConnectFailure(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"should-not-reach"}`))
	}))
	defer upstream.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	proxy.Close() // 只借地址：代理端口已关闭 → 代理主机连接失败

	_, err := RequestUpstream(context.Background(), upstream.URL+"/v1/chat/completions", UpstreamRequestOptions{
		Method:          http.MethodPost,
		Body:            []byte(`{"model":"gpt-test"}`),
		ProxyURL:        proxy.URL,
		DisableTimeouts: true,
	}, TransportDeps{})
	if err == nil {
		t.Fatal("代理端口已关闭必须失败")
	}
	if !IsProxyConnectStartedTransportError(err) {
		t.Fatalf("proxyconnect 失败必须标记代理主机连接失败, got %v", err)
	}
}

func TestIsProxyConnectStartedTransportErrorRequiresFlag(t *testing.T) {
	started := &StartedTransportError{Err: errors.New("proxyconnect tcp: connection refused")}
	if !IsProxyConnectStartedTransportError(&DialPhaseTransportError{Err: started, ProxyFailure: ProxyFailureConnect}) {
		t.Fatal("dial 阶段 + 代理连接标记必须被识别")
	}
	if IsProxyConnectStartedTransportError(&DialPhaseTransportError{Err: started}) {
		t.Fatal("无代理连接标记的 dial 阶段失败不得识别")
	}
	if IsProxyConnectStartedTransportError(started) {
		t.Fatal("无 dial 阶段包装不得识别")
	}
	if IsProxyConnectStartedTransportError(nil) {
		t.Fatal("nil 不得识别")
	}
}

// newRecordingCircuitAttempt 构造挂真实 CircuitService 的熔断尝试，
// OnMutation 计数器捕获熔断喂食（suspect / 证据推进）。
func newRecordingCircuitAttempt(t *testing.T, accountID string) (*gatewaycircuit.Attempt, *atomic.Int64) {
	t.Helper()
	store, err := gatewaycircuit.NewMemoryStore(gatewaycircuit.MemoryStoreOptions{Capacity: 1024})
	if err != nil {
		t.Fatalf("memory store: %v", err)
	}
	mutations := &atomic.Int64{}
	service, err := gatewaycircuit.NewCircuitService(store, gatewaycircuit.ServiceOptions{
		OnMutation: func(context.Context, gatewaycircuit.MutationEvent) error {
			mutations.Add(1)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("circuit service: %v", err)
	}
	model := "gpt-test"
	preparation, err := service.PrepareAttempt(context.Background(), gatewaycircuit.PrepareAttemptInput{
		Account: gatewayruntimecache.OpenAIAccountSecret{
			ID:                        accountID,
			VendorCode:                "gpt",
			ProviderProtocolProfileID: "openai_profile",
			ProtocolCode:              "openai",
			ProtocolVersion:           "v1",
			APIKey:                    "sk-test",
		},
		RequestLane:                 gatewaycircuit.LaneText,
		Model:                       &model,
		ConfirmationLeaseDurationMs: 30_000,
	})
	if err != nil {
		t.Fatalf("prepare attempt: %v", err)
	}
	if preparation.Outcome != gatewaycircuit.PrepareDispatchable || preparation.Attempt == nil {
		t.Fatalf("prepare = (%s, %#v)", preparation.Outcome, preparation.Attempt)
	}
	return preparation.Attempt, mutations
}

// newConfirmationCircuitAttempt 构造已进入 SUSPECT、下一次尝试携带
// confirmation 租约的熔断尝试；热质量终态只在确认态尝试上记录。
func newConfirmationCircuitAttempt(t *testing.T, accountID string) (*gatewaycircuit.Attempt, *atomic.Int64) {
	t.Helper()
	clock := int64(0)
	now := func() int64 { return clock }
	store, err := gatewaycircuit.NewMemoryStore(gatewaycircuit.MemoryStoreOptions{Capacity: 1024, Now: now})
	if err != nil {
		t.Fatalf("memory store: %v", err)
	}
	mutations := &atomic.Int64{}
	service, err := gatewaycircuit.NewCircuitService(store, gatewaycircuit.ServiceOptions{
		Now: now,
		OnMutation: func(context.Context, gatewaycircuit.MutationEvent) error {
			mutations.Add(1)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("circuit service: %v", err)
	}
	account := gatewayruntimecache.OpenAIAccountSecret{
		ID:                        accountID,
		VendorCode:                "gpt",
		ProviderProtocolProfileID: "openai_profile",
		ProtocolCode:              "openai",
		ProtocolVersion:           "v1",
		APIKey:                    "sk-test",
	}
	model := "gpt-test"
	firstEvidence := strings.Repeat("b", 64)
	preparation, err := service.PrepareAttempt(context.Background(), gatewaycircuit.PrepareAttemptInput{
		Account:                     account,
		RequestLane:                 gatewaycircuit.LaneText,
		Model:                       &model,
		ConfirmationLeaseDurationMs: 30_000,
		FailureEvidenceKey:          &firstEvidence,
	})
	if err != nil {
		t.Fatalf("prepare attempt: %v", err)
	}
	if preparation.Outcome != gatewaycircuit.PrepareDispatchable || preparation.Attempt == nil {
		t.Fatalf("prepare = (%s, %#v)", preparation.Outcome, preparation.Attempt)
	}
	if preparation.Attempt.IsConfirmation() {
		t.Fatal("CLOSED 账户的首次尝试不应携带 confirmation 租约")
	}
	if _, err := preparation.Attempt.ReportTransportFailure(context.Background(), gatewaycircuit.TransportFailure{
		Kind: gatewaycircuit.TransportFailureKindTransport, Reason: "proxy failure",
	}); err != nil {
		t.Fatalf("report transport failure: %v", err)
	}
	clock += 3_001
	confirmationEvidence := strings.Repeat("a", 64)
	confirmation, err := service.PrepareAttempt(context.Background(), gatewaycircuit.PrepareAttemptInput{
		Account:                     account,
		RequestLane:                 gatewaycircuit.LaneText,
		Model:                       &model,
		ConfirmationLeaseDurationMs: 30_000,
		FailureEvidenceKey:          &confirmationEvidence,
	})
	if err != nil {
		t.Fatalf("confirmation prepare: %v", err)
	}
	if confirmation.Outcome != gatewaycircuit.PrepareDispatchable || confirmation.Attempt == nil ||
		!confirmation.Attempt.IsConfirmation() {
		t.Fatalf("confirmation prepare = (%s, %#v)", confirmation.Outcome, confirmation.Attempt)
	}
	return confirmation.Attempt, mutations
}

// TestHandleUpstreamAttemptErrorDialPhaseSkipsCircuitButExcludesAccount:
// dial 阶段失败保持候选排除（failedAccountIDs），但不喂账户熔断。
func TestHandleUpstreamAttemptErrorDialPhaseSkipsCircuitButExcludesAccount(t *testing.T) {
	harness := newAttemptErrorHarness(t)
	circuitAttempt, mutations := newRecordingCircuitAttempt(t, "a-1")
	dialErr := &PrimaryStartedGatewayTransportError{Err: &DialPhaseTransportError{Err: &StartedTransportError{
		Err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")},
		},
	}}}
	_, kind, stop, err := harness.errorContext(testAccounts("a-1")[0], dialErr, func(errorCtx *upstreamAttemptErrorContext) {
		errorCtx.loop.in.accountCircuitAttempt = circuitAttempt
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if kind != errorKindHandled || stop.kind != errorStopSkipAccount {
		t.Fatalf("kind=%v stop=%#v", kind, stop)
	}
	if _, ok := harness.input.failedAccountIDs["a-1"]; !ok {
		t.Fatal("dial 阶段失败必须保持候选排除（failedAccountIDs）")
	}
	if len(harness.input.recoverableFailedAccountIDs) != 0 {
		t.Fatalf("普通 dial 阶段失败不得导出为可恢复失败, got %v", harness.input.recoverableFailedAccountIDs)
	}
	if len(harness.input.failedProxyDispatchKeys) != 0 {
		t.Fatalf("普通 dial 阶段失败不得登记代理记忆, got %v", harness.input.failedProxyDispatchKeys)
	}
	if mutations.Load() != 0 {
		t.Fatalf("dial 阶段失败不得喂账户熔断, mutations = %d", mutations.Load())
	}
}

// TestHandleUpstreamAttemptErrorProxyConnectFailureRegistersRecoverableFailure：
// 代理主机连接失败是请求内已独立确认的代理事实，终态跳过时必须同时导出
// 可恢复失败（T317）并登记代理记忆，供同代理账户本轮跳过。
func TestHandleUpstreamAttemptErrorProxyConnectFailureRegistersRecoverableFailure(t *testing.T) {
	harness := newAttemptErrorHarness(t)
	profileID := "proxy-1"
	account := testAccounts("a-1")[0]
	account.ProxyProfileID = &profileID
	proxyErr := &PrimaryStartedGatewayTransportError{Err: &DialPhaseTransportError{
		Err: &StartedTransportError{Err: &url.Error{
			Op:  "Post",
			URL: "https://up.example/v1/chat/completions",
			Err: &net.OpError{Op: "proxyconnect", Net: "tcp", Err: errors.New("connect: connection refused")},
		}},
		ProxyFailure: ProxyFailureConnect,
	}}
	_, kind, stop, err := harness.errorContext(account, proxyErr, func(errorCtx *upstreamAttemptErrorContext) {
		errorCtx.loop.in.args.RememberUpstreamAttemptFailure = func(string, gatewayclientip.AccountFailure) {
			t.Fatal("代理主机连接失败不得写入来源避让 PendingFailures")
		}
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if kind != errorKindHandled || stop.kind != errorStopSkipAccount {
		t.Fatalf("kind=%v stop=%#v", kind, stop)
	}
	if _, ok := harness.input.failedAccountIDs["a-1"]; !ok {
		t.Fatal("代理连接失败必须进入失败集合")
	}
	if _, ok := harness.input.recoverableFailedAccountIDs["a-1"]; !ok {
		t.Fatalf("代理主机连接失败必须导出为可恢复失败, got %v", harness.input.recoverableFailedAccountIDs)
	}
	if failure := harness.input.failedProxyDispatchKeys["profile:proxy-1"]; failure.Reason == "" {
		t.Fatalf("代理主机连接失败必须登记代理记忆, got %v", harness.input.failedProxyDispatchKeys)
	}
}

// TestHandleUpstreamAttemptErrorProxyConnectFailureSkipsApiKeyRotation：代理
// 主机连接失败是代理链路问题，不能因 opaque failover / 文本确认态进入同账户
// Key 轮换——轮换只会继续反向代理链路重试；必须直接跳过账户并登记代理记忆。
func TestHandleUpstreamAttemptErrorProxyConnectFailureSkipsApiKeyRotation(t *testing.T) {
	harness := newAttemptErrorHarness(t)
	harness.engine.FailureDispatcher = &fakeFailureDispatcher{opaqueFailover: true}
	profileID := "proxy-1"
	fingerprint := "fp-1"
	account := testAccounts("a-1")[0]
	account.ProxyProfileID = &profileID
	account.SelectedAPIKeyFingerprint = &fingerprint
	account.APIKeys = []string{"key-1", "key-2"}
	proxyErr := &PrimaryStartedGatewayTransportError{Err: &DialPhaseTransportError{
		Err: &StartedTransportError{Err: &url.Error{
			Op:  "Post",
			URL: "https://up.example/v1/chat/completions",
			Err: &net.OpError{Op: "proxyconnect", Net: "tcp", Err: errors.New("connect: connection refused")},
		}},
		ProxyFailure: ProxyFailureConnect,
	}}
	errorCtx, kind, stop, err := harness.errorContext(account, proxyErr, nil)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if errorCtx.loop.retryAccountApiKeyRef != nil && *errorCtx.loop.retryAccountApiKeyRef {
		t.Fatal("代理主机连接失败不得进入同账户 Key 轮换")
	}
	if kind != errorKindHandled || stop.kind != errorStopSkipAccount {
		t.Fatalf("kind=%v stop=%#v", kind, stop)
	}
	if _, ok := harness.input.failedAccountIDs["a-1"]; !ok {
		t.Fatal("代理连接失败必须进入失败集合")
	}
	if _, ok := harness.input.recoverableFailedAccountIDs["a-1"]; !ok {
		t.Fatalf("代理主机连接失败必须导出为可恢复失败, got %v", harness.input.recoverableFailedAccountIDs)
	}
	if failure := harness.input.failedProxyDispatchKeys["profile:proxy-1"]; failure.Reason == "" {
		t.Fatalf("代理主机连接失败必须登记代理记忆, got %v", harness.input.failedProxyDispatchKeys)
	}
}

// TestHandleUpstreamAttemptErrorProxyFailureMatrix 锁定 T320 两轴行为：
// 三类代理链路失败都跳过账户并写代理记忆，不写 IP 来源回避、不轮换 Key、
// 不喂账户电路/热质量、不进同账户同 Key 重试；只有连接级导出可恢复失败。
func TestHandleUpstreamAttemptErrorProxyFailureMatrix(t *testing.T) {
	cases := []struct {
		name        string
		kind        ProxyFailureKind
		recoverable bool
	}{
		{name: "connect", kind: ProxyFailureConnect, recoverable: true},
		{name: "handshake", kind: ProxyFailureHandshake, recoverable: false},
		{name: "tunnel", kind: ProxyFailureTunnel, recoverable: false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			harness := newAttemptErrorHarness(t)
			harness.engine.FailureDispatcher = &fakeFailureDispatcher{opaqueFailover: true}
			profileID := "proxy-1"
			fingerprint := "fp-1"
			account := testAccounts("a-1")[0]
			account.ProxyProfileID = &profileID
			account.SelectedAPIKeyFingerprint = &fingerprint
			account.APIKeys = []string{"key-1", "key-2"}

			circuitAttempt, mutations := newConfirmationCircuitAttempt(t, "a-1")
			mutationBaseline := mutations.Load()
			lifecycle := &terminalCapturingLifecycle{}
			keyModelStore := newHandoffProbeKeyModelStore()
			keyModelAttempt := newHandoffRealKeyModelAttempt(t, keyModelStore, &handoffRenewalScheduler{})
			retryReservations := 0
			harness.input.reserveSameAccountRetry = func(gatewayrouting.GatewayDispatchAttemptIdentity, string, string) (string, error) {
				retryReservations++
				return "retry-1", nil
			}
			proxyErr := &PrimaryStartedGatewayTransportError{Err: &DialPhaseTransportError{
				Err:          &StartedTransportError{Err: errors.New("proxy link failed")},
				ProxyFailure: testCase.kind,
			}}
			errorCtx, kind, stop, err := harness.errorContext(account, proxyErr, func(errorCtx *upstreamAttemptErrorContext) {
				errorCtx.loop.in.accountCircuitAttempt = circuitAttempt
				errorCtx.keyModelAttempt = keyModelAttempt
				errorCtx.hotQualityAttempt = &hotQualityAttemptHandle{
					factory: func(HotQualityLifecycleInput) HotQualityAttemptLifecycle { return lifecycle },
				}
				errorCtx.loop.in.args.RememberUpstreamAttemptFailure = func(string, gatewayclientip.AccountFailure) {
					t.Fatal("代理链路失败不得写入来源避让 PendingFailures")
				}
			})
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if kind != errorKindHandled || stop.kind != errorStopSkipAccount {
				t.Fatalf("kind=%v stop=%#v", kind, stop)
			}
			if retryReservations != 0 {
				t.Fatalf("代理链路失败不得进入同账户同 Key 重试, reservations = %d", retryReservations)
			}
			if errorCtx.loop.retryAccountApiKeyRef != nil && *errorCtx.loop.retryAccountApiKeyRef {
				t.Fatal("代理链路失败不得进入同账户 Key 轮换")
			}
			if _, ok := harness.input.failedAccountIDs["a-1"]; !ok {
				t.Fatal("代理链路失败必须进入失败集合")
			}
			_, recoverable := harness.input.recoverableFailedAccountIDs["a-1"]
			if recoverable != testCase.recoverable {
				t.Fatalf("recoverable = %v, want %v (set=%v)", recoverable, testCase.recoverable, harness.input.recoverableFailedAccountIDs)
			}
			if failure := harness.input.failedProxyDispatchKeys["profile:proxy-1"]; failure.Reason == "" {
				t.Fatalf("代理链路失败必须登记代理记忆, got %v", harness.input.failedProxyDispatchKeys)
			}
			if mutations.Load() != mutationBaseline {
				t.Fatalf("代理链路失败不得喂账户电路, mutations %d -> %d", mutationBaseline, mutations.Load())
			}
			// T320 复审 P1-1：代理链路失败没有到达上游，Key-模型许可只能按
			// unknown 释放；不得写 upstream_not_complete（会屏蔽该键-模型并
			// 派发 request_failure 健康检查）。
			assertHandedOffPermitSettled(t, keyModelStore, keyModelAttempt, false)
			if keyModelStore.recordFailureCalls.Load() != 0 {
				t.Fatalf("代理链路失败不得写 Key 模型失败状态, recordFailure=%d", keyModelStore.recordFailureCalls.Load())
			}
			for _, terminal := range lifecycle.terminals {
				if terminal.OutcomeClass == HotQualityOutcomeTransportFailure || terminal.OutcomeClass == HotQualityOutcomeTimeout {
					t.Fatalf("代理链路失败不得写热质量 transport 终态: %+v", terminal)
				}
			}
		})
	}
}

// TestHandleUpstreamAttemptErrorProxyFailureDefensiveExitsSettleUnknown 锁定
// 代理归因在两个防御性出口（失败派发器内部错误、非 skip_account 的未知
// 动作尾部）同样只按 unknown 释放 Key-模型许可，不写 upstream_not_complete。
func TestHandleUpstreamAttemptErrorProxyFailureDefensiveExitsSettleUnknown(t *testing.T) {
	cases := []struct {
		name       string
		dispatcher *handoffStubFailureDispatcher
		wantErr    bool
	}{
		{
			name:       "dispatcher_error",
			dispatcher: &handoffStubFailureDispatcher{err: errors.New("dispatcher boom")},
			wantErr:    true,
		},
		{
			name:       "unknown_action_tail",
			dispatcher: &handoffStubFailureDispatcher{action: "unexpected_action"},
			wantErr:    false,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			harness := newAttemptErrorHarness(t)
			harness.engine.FailureDispatcher = testCase.dispatcher
			keyModelStore := newHandoffProbeKeyModelStore()
			keyModelAttempt := newHandoffRealKeyModelAttempt(t, keyModelStore, &handoffRenewalScheduler{})
			proxyErr := &PrimaryStartedGatewayTransportError{Err: &DialPhaseTransportError{
				Err:          &StartedTransportError{Err: errors.New("proxy link failed")},
				ProxyFailure: ProxyFailureTunnel,
			}}
			_, kind, _, err := harness.errorContext(testAccounts("a-1")[0], proxyErr, func(errorCtx *upstreamAttemptErrorContext) {
				errorCtx.keyModelAttempt = keyModelAttempt
			})
			if testCase.wantErr {
				if err == nil {
					t.Fatal("expected dispatcher error")
				}
			} else if err != nil {
				t.Fatalf("err = %v", err)
			}
			if kind != errorKindHandled {
				t.Fatalf("kind = %v", kind)
			}
			assertHandedOffPermitSettled(t, keyModelStore, keyModelAttempt, false)
			if keyModelStore.recordFailureCalls.Load() != 0 {
				t.Fatalf("代理链路失败不得写 Key 模型失败状态, recordFailure=%d", keyModelStore.recordFailureCalls.Load())
			}
		})
	}
}

// TestRequestAccountFailureRecoverableClassification 锁定 T317 统一分类矩阵：
// 只有容量、本地抑制与代理主机连接失败可恢复；代理配置不可用、普通上游失败
// 与本地准备失败均为请求内终态。
func TestRequestAccountFailureRecoverableClassification(t *testing.T) {
	cases := []struct {
		cause accountFailureCause
		want  bool
	}{
		{accountFailureCapacity, true},
		{accountFailureLocalSuppression, true},
		{accountFailureProxyConnect, true},
		{accountFailureProxyTerminal, false},
		{accountFailureProxyConfig, false},
		{accountFailureUpstream, false},
		{accountFailureLocalPreparation, false},
	}
	for _, tc := range cases {
		if got := requestAccountFailureRecoverable(tc.cause); got != tc.want {
			t.Fatalf("cause=%d requestAccountFailureRecoverable = %v, want %v", tc.cause, got, tc.want)
		}
	}
	set := map[string]struct{}{}
	registerRecoverableAccountFailure(set, "a-1", accountFailureProxyConfig)
	if len(set) != 0 {
		t.Fatalf("终态根因不得写入集合, got %v", set)
	}
	registerRecoverableAccountFailure(set, "a-2", accountFailureProxyConnect)
	if _, ok := set["a-2"]; !ok {
		t.Fatalf("可恢复根因必须写入集合, got %v", set)
	}
	registerRecoverableAccountFailure(nil, "a-3", accountFailureCapacity) // nil 集合中性跳过
	registerRecoverableAccountFailure(set, "", accountFailureCapacity)    // 空 ID 不登记
	if len(set) != 1 {
		t.Fatalf("nil/空 ID 不得写入集合, got %v", set)
	}
}

// TestFetchFirstAvailableUpstreamProxyConnectFailureSkipsSharedProxyAndExportsRecoverable：
// 真实引擎路径：一个账户到代理主机的连接失败后，共享同一代理的第二个账户
// 本轮直接 proxy:skipped（不重复出站）；连接级事实对两个账户都是可恢复失败，
// 必须同时导出（跳过账户在整池重扫/链面强制重入时可重新拨号）。上游服务器
// 零命中（没有绕过代理直连）。
func TestFetchFirstAvailableUpstreamProxyConnectFailureSkipsSharedProxyAndExportsRecoverable(t *testing.T) {
	var upstreamHits atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"should-not-reach"}`))
	}))
	defer upstream.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	proxy.Close() // 代理端口已关闭 → 代理主机连接失败

	engine, driver, _ := newTestEngine(t)
	profileID := "proxy-1"
	proxyURL := proxy.URL
	accounts := testAccounts("a-1", "a-2")
	for index := range accounts {
		accounts[index].ProxyProfileID = &profileID
		accounts[index].ProxyURL = &proxyURL
	}
	driver.urlByAccount = map[string][]string{
		"a-1": {upstream.URL + "/v1/chat/completions"},
		"a-2": {upstream.URL + "/v1/chat/completions"},
	}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, accounts)
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("expected UpstreamAttemptError, got %v", err)
	}
	if len(attemptErr.RecoverableAccountIDs) != 2 {
		t.Fatalf("代理主机连接失败及同代理跳过账户都必须导出为可恢复失败, got %v", attemptErr.RecoverableAccountIDs)
	}
	recoverable := map[string]struct{}{}
	for _, id := range attemptErr.RecoverableAccountIDs {
		recoverable[id] = struct{}{}
	}
	for _, id := range []string{"a-1", "a-2"} {
		if _, ok := recoverable[id]; !ok {
			t.Fatalf("%s 必须导出为可恢复账户, got %v", id, attemptErr.RecoverableAccountIDs)
		}
	}
	failedAccountID := ""
	for _, id := range attemptErr.FailedAccountIDs {
		if id != "a-1" {
			failedAccountID = id
		}
	}
	if failedAccountID == "" {
		t.Fatalf("共享代理账户必须进入失败集合, got %v", attemptErr.FailedAccountIDs)
	}
	if attemptErr.LastAttempt == nil || attemptErr.LastAttempt.UpstreamURL != "proxy:skipped" ||
		attemptErr.LastAttempt.AccountID != failedAccountID {
		t.Fatalf("同代理账户必须以 proxy:skipped 结束, got %#v", attemptErr.LastAttempt)
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("代理连接失败时不得绕过代理直连上游, hits = %d", upstreamHits.Load())
	}
}

// TestFetchFirstAvailableUpstreamProxyTunnelRejectionSkipsSharedProxyWithoutRecoverableExport：
// 真实引擎路径：代理以 407 拒绝 CONNECT 时，首个账户按请求内终态的代理
// 隧道拒绝处理，共享同一代理的第二个账户本轮 proxy:skipped；不得导出可恢复
// 账户（不会为不会自愈的认证/隧道失败进入恢复等待），上游零命中。
func TestFetchFirstAvailableUpstreamProxyTunnelRejectionSkipsSharedProxyWithoutRecoverableExport(t *testing.T) {
	var upstreamHits atomic.Int64
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"should-not-reach"}`))
	}))
	defer upstream.Close()
	var proxyHits atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		if r.Method == http.MethodConnect {
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()

	engine, driver, _ := newTestEngine(t)
	profileID := "proxy-1"
	proxyURL := proxy.URL
	accounts := testAccounts("a-1", "a-2")
	for index := range accounts {
		accounts[index].ProxyProfileID = &profileID
		accounts[index].ProxyURL = &proxyURL
	}
	driver.urlByAccount = map[string][]string{
		"a-1": {upstream.URL + "/v1/chat/completions"},
		"a-2": {upstream.URL + "/v1/chat/completions"},
	}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, accounts)
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("expected UpstreamAttemptError, got %v", err)
	}
	if len(attemptErr.RecoverableAccountIDs) != 0 {
		t.Fatalf("代理隧道拒绝不得导出可恢复账户, got %v", attemptErr.RecoverableAccountIDs)
	}
	if attemptErr.LastAttempt == nil || attemptErr.LastAttempt.UpstreamURL != "proxy:skipped" {
		t.Fatalf("同代理账户必须以 proxy:skipped 结束, got %#v", attemptErr.LastAttempt)
	}
	if proxyHits.Load() != 1 {
		t.Fatalf("同一代理只应真实尝试一次, hits = %d", proxyHits.Load())
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("代理隧道拒绝时不得绕过代理直连上游, hits = %d", upstreamHits.Load())
	}
}

// TestFetchFirstAvailableUpstreamTargetScopedProxyRejectionSkipsOnlySameTarget：
// T323 目标级隧道拒绝（CONNECT 502）只跳过同一代理 + 同一目标 host 的账户；
// 同代理但不同上游 host 的账户必须继续真实尝试。代理真实命中次数为 2
// （a-1 与 a-3），a-2 以 proxy:skipped 结束且不重复出站。
func TestFetchFirstAvailableUpstreamTargetScopedProxyRejectionSkipsOnlySameTarget(t *testing.T) {
	upstreamA := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"should-not-reach-a"}`))
	}))
	defer upstreamA.Close()
	upstreamB := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"should-not-reach-b"}`))
	}))
	defer upstreamB.Close()
	var proxyHits atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			proxyHits.Add(1)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()

	engine, driver, _ := newTestEngine(t)
	profileID := "proxy-1"
	proxyURL := proxy.URL
	accounts := testAccounts("a-1", "a-2", "a-3")
	for index := range accounts {
		accounts[index].ProxyProfileID = &profileID
		accounts[index].ProxyURL = &proxyURL
	}
	accounts[0].BaseURL = upstreamA.URL
	accounts[1].BaseURL = upstreamA.URL
	accounts[2].BaseURL = upstreamB.URL
	driver.urlByAccount = map[string][]string{
		"a-1": {upstreamA.URL + "/v1/chat/completions"},
		"a-2": {upstreamA.URL + "/v1/chat/completions"},
		"a-3": {upstreamB.URL + "/v1/chat/completions"},
	}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, accounts)
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("expected UpstreamAttemptError, got %v", err)
	}
	if proxyHits.Load() != 2 {
		t.Fatalf("目标级隧道拒绝只应跳过同 host 账户, proxy hits = %d want 2", proxyHits.Load())
	}
	if len(attemptErr.RecoverableAccountIDs) != 0 {
		t.Fatalf("目标级隧道拒绝不得导出可恢复账户, got %v", attemptErr.RecoverableAccountIDs)
	}
	skippedSeen := false
	for _, id := range attemptErr.FailedAccountIDs {
		if id == "a-2" {
			skippedSeen = true
		}
	}
	if !skippedSeen {
		t.Fatalf("同 host 共享代理账户必须进入失败集合, got %v", attemptErr.FailedAccountIDs)
	}
}

// TestHandleUpstreamAttemptErrorNonDialTransportStillReportsCircuit: 非 dial
// 的 started transport 失败仍进账户熔断（防回归对照）。
func TestHandleUpstreamAttemptErrorNonDialTransportStillReportsCircuit(t *testing.T) {
	harness := newAttemptErrorHarness(t)
	circuitAttempt, mutations := newRecordingCircuitAttempt(t, "a-1")
	started := &PrimaryStartedGatewayTransportError{Err: &StartedTransportError{Err: errors.New("连接被重置")}}
	_, kind, stop, err := harness.errorContext(testAccounts("a-1")[0], started, func(errorCtx *upstreamAttemptErrorContext) {
		errorCtx.loop.in.accountCircuitAttempt = circuitAttempt
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if kind != errorKindHandled || stop.kind != errorStopSkipAccount {
		t.Fatalf("kind=%v stop=%#v", kind, stop)
	}
	if _, ok := harness.input.failedAccountIDs["a-1"]; !ok {
		t.Fatal("非 dial transport 失败必须进入失败集合")
	}
	if mutations.Load() == 0 {
		t.Fatal("非 dial transport 失败必须喂账户熔断")
	}
}
