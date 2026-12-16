package modelcheckowner

// timeout_policy_test_helper_test.go 是 owner 包测试共享的模型检测阶段策略
// 夹具：生产值来自 settings 投影，测试用较短但非零的固定值，避免真实等待。

import (
	"context"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprobe"
)

func testTimeoutPolicy() modelcheckprobe.TimeoutPolicy {
	return modelcheckprobe.TimeoutPolicy{
		FirstResponse: 120 * time.Second,
		StreamIdle:    30 * time.Second,
		FirstSemantic: 600 * time.Second,
		NonStream:     600 * time.Second,
	}
}

func testTimeoutPolicySource(context.Context) (modelcheckprobe.TimeoutPolicy, error) {
	return testTimeoutPolicy(), nil
}

func failingTimeoutPolicySource(err error) TimeoutPolicySource {
	return func(context.Context) (modelcheckprobe.TimeoutPolicy, error) {
		return modelcheckprobe.TimeoutPolicy{}, err
	}
}
