package recordmaintenance

import (
	"errors"
	"testing"
	"time"
)

// ---- OpenStore 与列探测 ----

func TestIsDuplicateColumnErrorVariants(t *testing.T) {
	if isDuplicateColumnError(nil) {
		t.Fatalf("nil 不应匹配")
	}
	if isDuplicateColumnError(errors.New("some other failure")) {
		t.Fatalf("其他错误不应匹配")
	}
	if !isDuplicateColumnError(errors.New("Duplicate Column name: x")) {
		t.Fatalf("大小写不敏感匹配 duplicate column")
	}
}

// ---- Drainer 配置回退 ----

func TestDrainerConfigFallbacks(t *testing.T) {
	drainer := &Drainer{}
	if drainer.flushInterval() != DefaultFlushIntervalMs*time.Millisecond {
		t.Fatalf("默认 flush 间隔不符: %v", drainer.flushInterval())
	}
	if drainer.retryDelay() != DefaultRetryDelay {
		t.Fatalf("默认重试延迟不符: %v", drainer.retryDelay())
	}
	if drainer.batchSize() != DefaultBatchSize {
		t.Fatalf("默认批次大小不符: %d", drainer.batchSize())
	}
	if drainer.logger() == nil {
		t.Fatalf("默认 logger 应被填充")
	}
	custom := &Drainer{BatchSize: 7, FlushInterval: time.Second, RetryDelay: 2 * time.Second}
	if custom.batchSize() != 7 || custom.flushInterval() != time.Second || custom.retryDelay() != 2*time.Second {
		t.Fatalf("自定义配置应生效")
	}
}
