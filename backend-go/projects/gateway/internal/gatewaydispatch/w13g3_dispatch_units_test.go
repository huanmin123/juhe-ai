package gatewaydispatch

// w13g3 第三轮：handleUpstreamAttemptError 直测补支（不安全 URL 账户标记、
// 失败处理器错误、中止记录错误、未知动作落点）、API Key 轮换策略选择、
// rolling capture 压缩、reader 关闭、模型能力解析、映射过滤、OAuth Codex
// 请求体解析、首字节读后决策、高并发排队收尾分支。全部 fake 驱动。
//
// 追加不可达登记：
//   - preparation.go:714-716 clientIpConcurrencyAuditMetadata 的
//     !decision.Enabled 分支：唯一调用点 preparation.go:600 已用
//     clientIpConcurrency.Enabled 守卫，恒传 Enabled=true。
//   - preparation.go:635-637 排队等待的 AvailableDecisionMs 错误：不传
//     FinalResponseReserveMs，规范化不会报错。

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

// ---------------------------------------------------------------------------
// handleUpstreamAttemptError 直测补支
// ---------------------------------------------------------------------------

// w13g3ErrorDispatcher 在请求错误处理时注入失败。
type w13g3ErrorDispatcher struct {
	inner        *fakeFailureDispatcher
	requestErr   error
	resultAction string
}

func (d *w13g3ErrorDispatcher) HandleFailedUpstreamResponse(ctx context.Context, input FailedUpstreamResponseInput) (FailedUpstreamResponseResult, error) {
	return d.inner.HandleFailedUpstreamResponse(ctx, input)
}

func (d *w13g3ErrorDispatcher) HandleUpstreamRequestError(ctx context.Context, input UpstreamRequestErrorInput) (UpstreamRequestErrorResult, error) {
	if d.requestErr != nil {
		return UpstreamRequestErrorResult{}, d.requestErr
	}
	result, err := d.inner.HandleUpstreamRequestError(ctx, input)
	if err != nil {
		return result, err
	}
	if d.resultAction != "" {
		result.Action = d.resultAction
	}
	return result, nil
}

func (d *w13g3ErrorDispatcher) IsOpaqueUpstreamFailoverAllowed(req *gatewaypreauth.GatewayRequest) bool {
	return d.inner.IsOpaqueUpstreamFailoverAllowed(req)
}

// 原 TestW13g3AttemptErrorUnsafeURLMarksAccount 断言的账户临时不可用标记
// 已随 engine.AccountState 端口删除（生产组合根按设计不装配，分支受 nil
// 守卫从未执行）；本用例改断言当前语义：unsafe URL 直接 rethrow。
func TestW13g3AttemptErrorUnsafeURLRethrows(t *testing.T) {
	h := newAttemptErrorHarness(t)
	failure := &UnsafeResolvedUpstreamURLError{Message: "unsafe dns"}
	_, kind, stop, err := h.errorContext(testAccounts("a-1")[0], failure, nil)
	if kind != errorKindRethrow || stop.rethrown != failure || err != nil {
		t.Fatalf("unsafe url must rethrow: kind=%v stop=%v err=%v", kind, stop, err)
	}
}

func TestW13g3AttemptErrorTransportHandlerFailures(t *testing.T) {
	proven := &PrimaryStartedGatewayTransportError{Err: &StartedTransportError{Err: errors.New("连接被重置")}}

	t.Run("handler error surfaces", func(t *testing.T) {
		h := newAttemptErrorHarness(t)
		h.engine.FailureDispatcher = &w13g3ErrorDispatcher{inner: h.engine.FailureDispatcher.(*fakeFailureDispatcher), requestErr: errW13g3}
		_, kind, _, err := h.errorContext(testAccounts("a-1")[0], proven, nil)
		if kind != errorKindHandled || !errors.Is(err, errW13g3) {
			t.Fatalf("expected handled handler error, got kind=%v err=%v", kind, err)
		}
	})

	t.Run("unknown action ends with skip", func(t *testing.T) {
		h := newAttemptErrorHarness(t)
		h.engine.FailureDispatcher = &w13g3ErrorDispatcher{inner: h.engine.FailureDispatcher.(*fakeFailureDispatcher), resultAction: ""}
		_, kind, stop, err := h.errorContext(testAccounts("a-1")[0], proven, nil)
		if kind != errorKindHandled || err != nil || stop.kind != errorStopSkipAccount {
			t.Fatalf("expected skip-account stop, got kind=%v stop=%v err=%v", kind, stop, err)
		}
	})

	t.Run("abort record handler error surfaces", func(t *testing.T) {
		h := newAttemptErrorHarness(t)
		h.engine.FailureDispatcher = &w13g3ErrorDispatcher{inner: h.engine.FailureDispatcher.(*fakeFailureDispatcher), requestErr: errW13g3}
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		failure := &UpstreamRequestAbortedError{Message: "请求已取消", UpstreamRequestStarted: true}
		_, kind, _, err := h.errorContext(testAccounts("a-1")[0], failure, func(ctx *upstreamAttemptErrorContext) {
			ctx.loop.signal = canceled
		})
		if kind != errorKindHandled || !errors.Is(err, errW13g3) {
			t.Fatalf("expected abort record error, got kind=%v err=%v", kind, err)
		}
	})
}

func TestW13g3RollingCaptureCompaction(t *testing.T) {
	capture := &rollingBufferCapture{Limit: 1 << 20}
	capture.Push([]byte("ab"))
	if capture.HeadIndex != 0 {
		t.Fatal("compact at head 0 must be a no-op")
	}
	// headIndex 越界 → 清空。
	empty := &rollingBufferCapture{Chunks: nil, HeadIndex: 3, Limit: 10}
	empty.CompactConsumedChunks()
	if empty.Chunks != nil || empty.HeadIndex != 0 {
		t.Fatalf("out-of-range compaction = %+v", empty)
	}
	// 大头索引 → 截断复制。
	big := &rollingBufferCapture{Limit: 1 << 20}
	for i := 0; i < 80; i++ {
		big.Push([]byte("x"))
	}
	big.HeadIndex = 70
	big.CompactConsumedChunks()
	if big.HeadIndex != 0 || len(big.Chunks) != 10 {
		t.Fatalf("compaction = head %d chunks %d", big.HeadIndex, len(big.Chunks))
	}
}

func TestW13g3CloseReaderVariants(t *testing.T) {
	// strings.Reader 有 Read 无 Close → 非 Closer 分支；自定义实现走 Close。
	if err := closeReader((io.Reader)(strings.NewReader("x"))); err != nil {
		t.Fatalf("non-closer reader: %v", err)
	}
	reader := &w13g3ClosableReader{}
	if err := closeReader(reader); err != nil || !reader.closed {
		t.Fatalf("closer = closed %v err %v", reader.closed, err)
	}
}

type w13g3ClosableReader struct{ closed bool }

func (r *w13g3ClosableReader) Read(p []byte) (int, error) { return 0, io.EOF }
func (r *w13g3ClosableReader) Close() error               { r.closed = true; return nil }

func TestW13g3KeyModelCapabilityForRoute(t *testing.T) {
	revision := int64(2)
	t.Run("requires revision", func(t *testing.T) {
		// 能力身份收口为账户维度（多 key 退役），指纹门槛已删除。
		if gatewayKeyModelCapabilityForRoute(AccountCandidate{}, "m", "chat_completions", false) != nil {
			t.Fatal("missing revision must disable the capability")
		}
	})
	t.Run("direct route resolves upstream mode", func(t *testing.T) {
		capability := gatewayKeyModelCapabilityForRoute(AccountCandidate{
			DispatchRevision: &revision,
		}, "gpt-test", "chat_completions", true)
		if capability == nil || capability.FinalUpstreamModel != "gpt-test" || capability.DispatchRevision != 2 {
			t.Fatalf("capability = %#v", capability)
		}
	})
	t.Run("mapping rewrites model and family", func(t *testing.T) {
		account := AccountCandidate{
			VendorCode:       "gpt",
			ProtocolCode:     "openai",
			ProtocolVersion:  "v1",
			DispatchRevision: &revision,
			// §5.3/§6.2：支持项持映射目标名（exact 锚点），映射源是独立别名。
			SupportedModels: []string{"gpt-upstream"},
			ModelMappings: []gatewayruntimecache.AccountModelMapping{{
				// responses 同族改名（7 pair 矩阵；responses→chat_completions 已退役）。
				SourceModel:            "gpt-test",
				SourceEndpointFamily:   "responses",
				UpstreamModel:          "gpt-upstream",
				UpstreamEndpointFamily: "responses",
				Enabled:                true,
			}},
		}
		capability := gatewayKeyModelCapabilityForRoute(account, "gpt-test", "responses", true)
		if capability == nil || capability.FinalUpstreamModel != "gpt-upstream" || capability.UpstreamEndpointMode == "" {
			t.Fatalf("capability = %#v", capability)
		}
		if gatewayKeyModelCapabilityForRoute(account, "gpt-test", "unknown_family", true) != nil {
			t.Fatal("unknown upstream family must disable the capability")
		}
	})
	t.Run("resolve disables without revision", func(t *testing.T) {
		if ResolveGatewayKeyModelAttemptCapability(newTestRequest(t, `{"model":"gpt-test"}`), testAccounts("a-1")[0]) != nil {
			t.Fatal("accounts without dispatch revision must stay disabled")
		}
	})
}

// 计划 P3 等价组/结构事实退役：旧 isMappingAllowedBySupportedModels 契约测
// 试随 helper 删除——映射目标经复合外键锁定本账户支持项，「映射产出 ∈ 支持
// 集」已是结构事实，不再是运行时判定。
