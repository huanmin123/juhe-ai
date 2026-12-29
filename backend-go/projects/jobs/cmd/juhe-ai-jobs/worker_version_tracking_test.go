package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// The system_settings writer is a cross-process exception in juhe_business.
// This test pins its unique-key idempotency and full-value replacement so a
// repeated jobs refresh cannot create duplicate facts or retain stale JSON.
func TestUpsertUpstreamClientVersionAutoOverridesIsIdempotent(t *testing.T) {
	db := pgtestkit.New(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, `
CREATE SCHEMA IF NOT EXISTS juhe_business;
CREATE TABLE juhe_business.system_settings (
	 system_account_id TEXT NOT NULL,
	 key TEXT NOT NULL,
	 value_json TEXT NOT NULL,
	 updated_at TEXT NOT NULL,
	 PRIMARY KEY (system_account_id, key)
)`)
		return err
	})
	business := &businessDB{db: db}
	first := map[string]string{"gpt": "1.0", "grok": "2.0"}
	if err := upsertUpstreamClientVersionAutoOverrides(context.Background(), business, first); err != nil {
		t.Fatalf("首次写入失败: %v", err)
	}
	second := map[string]string{"gpt": "1.1"}
	if err := upsertUpstreamClientVersionAutoOverrides(context.Background(), business, second); err != nil {
		t.Fatalf("重复写入失败: %v", err)
	}
	var got string
	if err := db.QueryRow(`SELECT value_json FROM juhe_business.system_settings WHERE system_account_id = 'sys_admin' AND key = 'upstreamClientVersionAutoOverrides'`).Scan(&got); err != nil {
		t.Fatalf("读取 upsert 结果失败: %v", err)
	}
	var decoded map[string]string
	if err := json.Unmarshal([]byte(got), &decoded); err != nil {
		t.Fatalf("结果不是 JSON: %v", err)
	}
	if len(decoded) != 1 || decoded["gpt"] != "1.1" {
		t.Fatalf("重复 upsert 未完整替换旧值: %s", got)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM juhe_business.system_settings WHERE system_account_id = 'sys_admin' AND key = 'upstreamClientVersionAutoOverrides'`).Scan(&count); err != nil {
		t.Fatalf("读取行数失败: %v", err)
	}
	if count != 1 {
		t.Fatalf("唯一键事实应只有一行，得到 %d", count)
	}
}
