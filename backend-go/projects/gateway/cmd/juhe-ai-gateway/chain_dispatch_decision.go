package main

// W1b：网关调度决策日志接线。候选准备完成时，gatewaydispatch 引擎经
// SetDispatchDecisionObserver（进程级观察槽，chain_compose.go 组合根装配）
// 发出 DispatchDecisionEvent；本文件把事件投影为一条 slog 结构化日志
// gateway_dispatch_decision——每请求（含每次重派）至多一条，级别 info，
// skippedTop 截断防大分组日志爆炸。
//
// panic-safe 契约：观察回调整体 recover（与 chain_obs_wiring.go 的观测
// adapter 同契约），观测故障只告警、绝不影响主链路。

import (
	"log/slog"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
)

// chainDispatchDecisionSkippedTopCap 是决策日志 skippedTop 的条数上限
// （与引擎侧摘要列表截断同量级；双层各自保护审计与日志两个出口）。
const chainDispatchDecisionSkippedTopCap = 20

// 摘要可能已经截断。日志既透传该事实，也对直接构造的事件独立限长。
func dispatchDecisionLogTop[T any](fields map[string]any, flag string, items []T, truncated bool) []T {
	if len(items) > chainDispatchDecisionSkippedTopCap {
		items = items[:chainDispatchDecisionSkippedTopCap]
		truncated = true
	}
	if truncated {
		fields[flag] = true
	}
	return items
}

// chainDispatchDecisionObserver 把引擎决策事件投影到 slog。
type chainDispatchDecisionObserver struct {
	logger *slog.Logger
}

// newChainDispatchDecisionObserver 构造观察回调（nil logger 回落 slog.
// Default()，与 newSlogObservability 同风格）。
func newChainDispatchDecisionObserver(logger *slog.Logger) func(gatewaydispatch.DispatchDecisionEvent) {
	if logger == nil {
		logger = slog.Default()
	}
	observer := &chainDispatchDecisionObserver{logger: logger}
	return observer.observe
}

func (o *chainDispatchDecisionObserver) observe(event gatewaydispatch.DispatchDecisionEvent) {
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Warn("网关调度决策日志回调异常，已保留主链路",
				"event", "gateway_dispatch_decision_observer_panic",
				"recover", recovered)
		}
	}()
	summary := event.Summary
	fields := map[string]any{
		"event":              "gateway_dispatch_decision",
		"traceId":            event.TraceID,
		"groupId":            event.GroupID,
		"apiKeyId":           event.APIKeyID,
		"candidateTotal":     summary.CandidateTotal,
		"eligibleCount":      summary.EligibleCount,
		"modelRankAvailable": summary.ModelRankAvailable,
		"durationMs":         event.DurationMs,
	}
	if event.SystemAccountID != "" {
		fields["systemAccountId"] = event.SystemAccountID
	}
	if event.TrafficSource != "" {
		fields["trafficSource"] = event.TrafficSource
	}
	// outcome/exitReason：准备窗口结局（ready | fallback | completed 及
	// fallback 的既有 Reason）。空值省略与 skipped 字段同风格（直接构造
	// 事件的旧调用方无此字段时不出现）。
	if event.Outcome != "" {
		fields["outcome"] = event.Outcome
	}
	if event.ExitReason != "" {
		fields["exitReason"] = event.ExitReason
	}
	if summary.SelectedAccountID != "" {
		fields["selectedAccountId"] = summary.SelectedAccountID
		fields["selectedAccountStage"] = "prepared"
	}
	// preFilterSkipped：窗口之前能力/模型过滤的逐账户跳过明细（W1b 续）。
	if summary.PreFilterSkippedCount > 0 {
		fields["preFilterSkippedCount"] = summary.PreFilterSkippedCount
		preFilterTop := dispatchDecisionLogTop(fields, "preFilterSkippedTruncated", summary.PreFilterSkipped, summary.PreFilterSkippedTrunc)
		top := make([]map[string]any, 0, len(preFilterTop))
		for _, skip := range preFilterTop {
			top = append(top, map[string]any{"id": skip.AccountID, "reason": skip.Reason})
		}
		fields["preFilterSkipped"] = top
	}
	// skippedTop：摘要 skipped 的截断投影（引擎侧已按 ID 稳定排序，截断
	// 窗口确定可回放）。
	skippedTop := dispatchDecisionLogTop(fields, "skippedTopTruncated", summary.Skipped, summary.SkippedTruncated)
	if len(skippedTop) > 0 {
		top := make([]map[string]any, 0, len(skippedTop))
		for _, skip := range skippedTop {
			top = append(top, map[string]any{"id": skip.AccountID, "reason": skip.Reason})
		}
		fields["skippedTop"] = top
		fields["skippedCount"] = max(summary.SkippedCount, len(summary.Skipped))
	}
	if len(summary.Busy) > 0 {
		fields["busyAccountIds"] = dispatchDecisionLogTop(fields, "busyTruncated", summary.Busy, summary.BusyTruncated)
	}
	if len(summary.Suppressed) > 0 {
		fields["suppressedAccountIds"] = dispatchDecisionLogTop(fields, "suppressedTruncated", summary.Suppressed, summary.SuppressedTruncated)
	}
	if len(summary.Degraded) > 0 {
		fields["degradedAccountIds"] = dispatchDecisionLogTop(fields, "degradedTruncated", summary.Degraded, summary.DegradedTruncated)
	}
	if len(summary.Avoided) > 0 {
		fields["avoidedAccountIds"] = dispatchDecisionLogTop(fields, "avoidedTruncated", summary.Avoided, summary.AvoidedTruncated)
	}
	// 没有已知 EWMA 时也可能有热质量排序明细，不能据此推断准备首选或实际出站。
	if summary.SpeedThresholdMs > 0 || len(summary.CandidateOrder) > 0 {
		if summary.SpeedThresholdMs > 0 {
			if summary.SpeedBaseEwmaMs != nil {
				fields["speedBaseEwmaMs"] = *summary.SpeedBaseEwmaMs
			}
			fields["speedThresholdMs"] = summary.SpeedThresholdMs
		}
		if summary.CacheRateStale {
			fields["cacheRateStale"] = true
		}
		if summary.CacheRateEnabled {
			fields["cacheRateEnabled"] = true
		}
		candidateTop := dispatchDecisionLogTop(fields, "candidateOrderTruncated", summary.CandidateOrder, summary.CandidateOrderTruncated)
		if len(candidateTop) > 0 {
			fields["candidateOrderStage"] = "hot_quality"
		}
		top := make([]map[string]any, 0, len(candidateTop))
		for _, candidate := range candidateTop {
			entry := map[string]any{
				"id":             candidate.AccountID,
				"cacheQuantum":   candidate.CacheQuantum,
				"speedQualified": candidate.SpeedQualified,
			}
			if candidate.CacheHitRate != nil {
				entry["cacheHitRate"] = *candidate.CacheHitRate
			}
			top = append(top, entry)
		}
		fields["candidateOrder"] = top
	}
	o.logger.Info("gateway_dispatch_decision", fieldsArgs(fields)...)
}
