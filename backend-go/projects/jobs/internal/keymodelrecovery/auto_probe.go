package keymodelrecovery

import (
	"context"
	"net/http"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/exactkeyprobe"
	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamhttp"
)

// autoProbe 只验证已隔离的上游路径。HTTP 交换结束与模型获得完整成功证据
// 分别传回，并发释放和健康写回各自判断。
func autoProbe(ctx context.Context, state State, input exactkeyprobe.Input, guard *upstreamhttp.DialGuard, secret string) (outcome Outcome, dispatched, upstreamCompleted bool) {
	observation := exactkeyprobe.ProbeRecovery(ctx, input, state.FinalUpstreamModel, state.UpstreamEndpointMode, exactkeyprobe.ProbeOptions{
		Secret: secret, Timeout: ProbeTimeout, MaxResponseBytes: 256 * 1024, DialGuard: guard,
	})
	result := observation.Result
	switch {
	// 拒绝连接等传输错误可能发生在写请求头之前。仅有错误分类
	// 不能证明上游收到过请求，按无证据收尾，不隔离或推进故障档。
	case !observation.Dispatched || ctx.Err() == context.Canceled || result.Outcome == exactkeyprobe.OutcomeTaskFailed:
		outcome = Unknown
	case result.Outcome == exactkeyprobe.OutcomeSuccess && observation.UpstreamCompleted:
		outcome = CompleteSuccess
	case result.Outcome == exactkeyprobe.OutcomeHTTPFailure && (result.StatusCode < http.StatusOK || result.StatusCode >= http.StatusMultipleChoices):
		outcome = Unknown
	default:
		outcome = UpstreamNotComplete
	}
	return outcome, observation.Dispatched, observation.UpstreamCompleted
}
