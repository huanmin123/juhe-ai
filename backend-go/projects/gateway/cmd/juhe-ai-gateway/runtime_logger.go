package main

// BUG-0195：gateway 文件日志写侧装配。runtimeConfig.LogDir 非空时 slog 输出
// 经 TeeWriter 同时进 stdout 与按大小滚动的 JSONL 文件（生产 current=
// juhe-ai.<instanceID>.log，轮转名 <base>.<UTC时间戳>.<token>.log；零值
// runtimeConfig 仍保留 legacy juhe-ai.log 测试/兼容口径）；目录为空（2026-09-28
// 起 LogDir 由组合根派生，仅 JUHE_AI_LOG_DIR=disabled 显式关闭才会为空）或文件
// sink 打开失败时降级 stdout-only，进程不因文件路故障拒绝启动。2026-11-09 起
// 运行日志不再入库 PG；写侧在进程启动与每次轮转后按 JUHE_AI_LOG_RETENTION_DAYS
// 清理日志目录内全部过期 .log（按 mtime、跨实例、本实例 current 除外），
// JUHE_AI_LOG_MAX_FILES 仅约束本实例 rotated 保留个数（原 jobs F1 清理职责
// 收归写侧）。

import (
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/processlog"
)

// gatewayRuntimeLogFileName 生成 server 实例本地日志文件名（外部采集按该名识别）
// `juhe-ai.<instanceID>.log`（沿用历史 F1 的 server instance 命名模式），
// 多 gateway 共享日志目录时各写各的文件；实例段清洗为
// [A-Za-z0-9][A-Za-z0-9._-]{0,63}，非法字符折叠为 `_`，空值回落 gateway。
func gatewayRuntimeLogFileName(instanceID string) string {
	safe := sanitizeRuntimeLogInstanceID(instanceID)
	return "juhe-ai." + safe + ".log"
}

func sanitizeRuntimeLogInstanceID(instanceID string) string {
	trimmed := strings.TrimSpace(instanceID)
	var builder strings.Builder
	for _, char := range trimmed {
		switch {
		case char >= 'a' && char <= 'z',
			char >= 'A' && char <= 'Z',
			char >= '0' && char <= '9',
			char == '.', char == '_', char == '-':
			builder.WriteRune(char)
		default:
			builder.WriteByte('_')
		}
	}
	safe := strings.Trim(builder.String(), "._-")
	if safe == "" {
		return "gateway"
	}
	first := safe[0]
	if !((first >= 'a' && first <= 'z') || (first >= 'A' && first <= 'Z') || (first >= '0' && first <= '9')) {
		safe = "gateway-" + safe
	}
	if len(safe) > 64 {
		safe = strings.TrimRight(safe[:64], "._-")
		if safe == "" {
			return "gateway"
		}
	}
	return safe
}

// newRuntimeLogger 依据 runtimeCfg 装配进程最终 slog logger 与文件 sink。
// 返回的 logger 恒非 nil；sink 仅在文件路可用时非 nil（调用方负责 Close）。
// 三条路径（disabled/ready/unavailable）都给出可用 logger，err 保留给未来
// 不可恢复装配错误，当前恒为 nil。
// 启动诊断事件始终经由 stdout-only bootstrap logger 发出（在切换多路
// logger 之前），文件路异常时诊断事件仍可从 stdout 观察。
//
// 文件路自 2026-11-09 起经 AsyncWriter 有界异步落盘：日志目录换成 NFS/NAS
// 或底层盘卡死时，请求协程不会被文件 Write 拖住；队列满丢弃日志（非业务
// 数据，允许取舍），stdout 路保持同步即时输出。
func newRuntimeLogger(cfg runtimeConfig, stdout io.Writer, level slog.Level) (*slog.Logger, *processlog.AsyncWriter, error) {
	bootstrap := slog.New(slog.NewJSONHandler(stdout, &slog.HandlerOptions{Level: level}))
	if cfg.LogDir == "" {
		bootstrap.Info("JUHE_AI_LOG_DIR 显式关闭（disabled），文件日志禁用",
			"event", "runtime_log_file_sink_disabled")
		return bootstrap, nil, nil
	}
	fileName := processlog.CurrentLogFileName
	if strings.TrimSpace(cfg.LogInstanceID) != "" {
		fileName = gatewayRuntimeLogFileName(cfg.LogInstanceID)
	}
	sink, err := processlog.NewFileSink(cfg.LogDir, processlog.FileSinkOptions{
		FileName:     fileName,
		MaxFileBytes: int64(cfg.LogMaxFileMB) << 20,
		MaxFiles:     cfg.LogMaxFiles,
		Retention:    time.Duration(cfg.LogRetentionDays) * 24 * time.Hour,
	})
	if err != nil {
		bootstrap.Error("运行日志文件 sink 打开失败，降级 stdout-only（运行日志不落盘）",
			"event", "runtime_log_file_sink_unavailable",
			"directory", cfg.LogDir, "error", err.Error())
		return bootstrap, nil, nil
	}
	asyncSink := processlog.NewAsyncWriter(sink, 0)
	logger := slog.New(slog.NewJSONHandler(processlog.NewTeeWriter(stdout, asyncSink), &slog.HandlerOptions{Level: level}))
	bootstrap.Info("运行日志文件 sink 就绪",
		"event", "runtime_log_file_sink_ready",
		"directory", cfg.LogDir, "currentFile", sink.CurrentPath(), "maxFileMB", cfg.LogMaxFileMB)
	return logger, asyncSink, nil
}
