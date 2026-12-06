package main

import (
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamenvelope"
)

// qwen 媒体任务（万相视频 / paraformer 长转写）出站直拼钉值（qwen 服务根
// 直拼统一，替代原 T221 剥根矩阵）：adapter opPath 不含版本段，服务根
// /api/v1 由账户 base_url 版本根承载，经共享 upstreamenvelope.JoinUpstreamURL
// 直拼，无剥根/拼根特例——base_url 配成哪段版本根，最终 URL 就是那段版本根
// + opPath（裸 origin 等错误形态写面不强制拦截，由连接测试/探针暴露）。
func TestChainQwenMediaJoinUpstreamURLDirectConcat(t *testing.T) {
	cases := []struct {
		name, base, path, want string
	}{
		{
			name: "api v1 version root direct concat",
			base: "https://dashscope.aliyuncs.com/api/v1",
			path: "/services/aigc/video-generation/video-synthesis",
			want: "https://dashscope.aliyuncs.com/api/v1/services/aigc/video-generation/video-synthesis",
		},
		{
			name: "trailing slash trimmed",
			base: "https://dashscope.aliyuncs.com/api/v1/",
			path: "/tasks/task-123",
			want: "https://dashscope.aliyuncs.com/api/v1/tasks/task-123",
		},
		{
			// 双服务根形态不剥不并：拼接层对 base/opPath 不做任何版本段归一
			//（网关不改写），错误配置在出站 404 显式暴露。
			name: "double service root kept as-is",
			base: "https://dashscope.aliyuncs.com/api/v1/api/v1",
			path: "/tasks/task-123",
			want: "https://dashscope.aliyuncs.com/api/v1/api/v1/tasks/task-123",
		},
		{
			// Agent Plan 专属端点：base_url 配成显式版本根 /api/plan/v1 即
			// 直拼该版本根。
			name: "agent plan explicit version root kept",
			base: "https://dashscope.aliyuncs.com/api/plan/v1",
			path: "/tasks/task-123",
			want: "https://dashscope.aliyuncs.com/api/plan/v1/tasks/task-123",
		},
		{
			name: "custom proxy prefix is kept",
			base: "https://qwen-proxy.example.com/dashscope",
			path: "/tasks/task-123",
			want: "https://qwen-proxy.example.com/dashscope/tasks/task-123",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := upstreamenvelope.JoinUpstreamURL(tc.base, tc.path)
			if err != nil {
				t.Fatalf("upstreamenvelope.JoinUpstreamURL: %v", err)
			}
			if got != tc.want {
				t.Fatalf("upstreamenvelope.JoinUpstreamURL(%q, %q) = %q, want %q", tc.base, tc.path, got, tc.want)
			}
		})
	}

	// 共享 JoinUpstreamURL 只做非空与 opPath "/" 前缀校验，不做任何服务根
	// 剥离/归一。
	if _, err := upstreamenvelope.JoinUpstreamURL("", "/tasks/task-123"); err == nil {
		t.Fatal("空 base_url 必须报错")
	}
}
