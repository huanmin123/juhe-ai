package gatewaydispatch

import "sync/atomic"

// 同一次尝试的响应头、兼容回退和流式正文共享一次首字判断。
// 头部计时器不等其他决策；正文可在异步回调中等待头部已启动的结果。
type attemptFirstByteDecision struct {
	triggered atomic.Bool
	done      chan struct{}
	action    FirstByteDeadlineAction
}

func (d *attemptFirstByteDecision) handler(decide FirstByteDeadlineHandler) FirstByteDeadlineHandler {
	if d.done == nil {
		d.done = make(chan struct{})
	}
	return func(input FirstByteDeadlineDecisionInput) FirstByteDeadlineAction {
		if d.triggered.CompareAndSwap(false, true) {
			defer close(d.done)
			d.action = decide(input)
			return d.action
		}
		if input.OnCutoverResult == nil && input.Transport == "stream" {
			<-d.done
			return d.action
		}
		return FirstByteDeadlineActionContinue
	}
}
