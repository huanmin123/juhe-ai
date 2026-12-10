package proberepo

// w12h 补充 arms：Store 各入口在关闭句柄/缺表下的错误传播矩阵，覆盖
// mutation/reader 中的查询与扫描错误分支。

import (
	"context"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountquality"
)

// 每个入口在关闭句柄上必须返回错误（驱动层错误传播矩阵）。
func TestW12HStoreClosedHandleMatrix(t *testing.T) {
	h := openTestDBPostgres(t)
	if err := h.db.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	queries := []struct {
		name string
		run  func() error
	}{
		{"FindAccountForTest", func() error {
			_, err := h.store.FindAccountForTest(ctx, "w12h-a")
			return err
		}},
		{"LoadAccountForTest", func() error {
			_, err := h.store.LoadAccountForTest(ctx, "w12h-a")
			return err
		}},
		{"FindAccountForGroup", func() error {
			_, err := h.store.FindAccountForGroup(ctx, "g", "w12h-a", "sys")
			return err
		}},
		{"LoadAccountForGroup", func() error {
			_, err := h.store.LoadAccountForGroup(ctx, "g", "w12h-a", "sys")
			return err
		}},
		{"LoadAccountForGroupFull", func() error {
			_, err := h.store.LoadAccountForGroupFull(ctx, "w12h-a")
			return err
		}},
		{"LoadProbeView", func() error {
			_, err := h.store.LoadProbeView(ctx, accountquality.ProbeRequest{AccountID: "w12h-a"})
			return err
		}},
		{"LoadAccountMetadataByIds", func() error {
			_, err := h.store.LoadAccountMetadataByIds(ctx, []string{"w12h-a"})
			return err
		}},
		{"ValidateCoreTables", func() error {
			return h.store.ValidateCoreTables(ctx)
		}},
	}
	for _, query := range queries {
		if err := query.run(); err == nil {
			t.Fatalf("%s 在关闭句柄上必须失败", query.name)
		}
	}
}

// 缺表（未建 schema）时读写入口的失败面。
func TestW12HStoreMissingSchemaArms(t *testing.T) {
	h := openBareTestDBPostgres(t)
	ctx := context.Background()
	if err := h.store.ValidateCoreTables(ctx); err == nil {
		t.Fatal("未建 schema 时 ValidateCoreTables 必须失败")
	}
	if _, err := h.store.LoadAccountForTest(ctx, "w12h-a"); err == nil {
		t.Fatal("未建 schema 时 LoadAccountForTest 必须失败")
	}
	if _, err := h.store.LoadAccountMetadataByIds(ctx, []string{"w12h-a"}); err == nil {
		t.Fatal("未建 schema 时 LoadAccountMetadataByIds 必须失败")
	}
	// ListDueForProbe / RecordKeySuccess / DeferKeyProbe / RecordKeyFailure 的
	// 缺表臂已随账户多 key 退役删除（2026-12-10）。
}

// TestW12HMutationHelperArms 与 w12hFailingResult 已随账户多 key 退役删除
// （2026-12-10）：rowsToResult/changedFalse/normalizeObservedAt/
// normalizeTraceID/normalizeProbeDeferSeconds 等 key 级复测 helper 一并退役。

// NewStore 输入校验保留（ListDueForProbe limit 钳制臂随 key 级扫描退役）。
func TestW12HNewStoreValidationAndListDueClamp(t *testing.T) {
	if _, err := NewStore(Config{}); err == nil {
		t.Fatal("nil DB 必须报错")
	}
}
