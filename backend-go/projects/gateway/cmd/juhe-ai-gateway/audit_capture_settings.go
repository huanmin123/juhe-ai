package main

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/auditlog"
	"github.com/huanminabc/juhe-ai/backend-go-platform/safego"
)

// 与 settings 的 60s 缓存周期一致。单轮最多占一个刷新周期。
const auditCaptureRefreshInterval = time.Minute

type auditCaptureReader interface {
	ReadCaptureSettings(context.Context, auditlog.Config) (auditlog.CaptureSettings, error)
	Close() error
}

func composeAuditCaptureSettings(cfg runtimeConfig, auditConfig auditlog.Config) (func() *auditlog.CaptureSettings, func(), error) {
	if !cfg.ChainEnabled || !cfg.AuditLogEnabled {
		return nil, nil, nil
	}
	return startAuditCaptureRefresh(auditlog.NewBusinessSettingsReader(auditConfig), auditConfig)
}

// 首读成功后才发布快照。一个 goroutine 串行读取，关停先打断在途查询再释放专用连接。
func startAuditCaptureRefresh(reader auditCaptureReader, cfg auditlog.Config) (func() *auditlog.CaptureSettings, func(), error) {
	ctx, cancel := context.WithCancel(context.Background())
	var current atomic.Pointer[auditlog.CaptureSettings]
	refresh := func() error {
		readCtx, done := context.WithTimeout(ctx, auditCaptureRefreshInterval)
		defer done()
		next, err := reader.ReadCaptureSettings(readCtx, cfg)
		if err != nil {
			return err
		}
		current.Store(&next)
		return nil
	}
	closeReader := func() {
		if err := reader.Close(); err != nil {
			slog.Error("关闭审计捕获设置读取连接失败", "error", err)
		}
	}
	if err := refresh(); err != nil {
		cancel()
		closeReader()
		return nil, nil, err
	}
	stopped := make(chan struct{})
	go func() {
		defer safego.Recover("juhe-ai-gateway.auditCaptureRefresh")
		defer close(stopped)
		defer closeReader()
		ticker := time.NewTicker(auditCaptureRefreshInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := refresh(); err != nil && ctx.Err() == nil {
					slog.Error("刷新审计捕获设置失败，保留上一轮快照", "event", "audit_capture_settings_refresh_failed", "error", err)
				}
			}
		}
	}()
	return current.Load, func() {
		cancel()
		<-stopped
	}, nil
}
