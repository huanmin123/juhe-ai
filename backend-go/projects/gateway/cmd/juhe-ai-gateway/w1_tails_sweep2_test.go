package main

// w1_tails_sweep2_test.go：尾部清扫第二批（仍用 w1t helper / TestW1T 入口，
// 与 w1_tails_sweep_test.go 同一命名空间，按主题拆分控制单文件体量）。
// 覆盖范围（原第 1 条 chain_chat_observation.go 观察臂随 my-chat 会话面退役
// 移除，设计 §8）：
//  1. chain_accounts.go：selector 各 loader 的查询错误/中毒行扫描错误臂。
//  2. chain_ports.go：localSessionAffinity 过期臂。
//  3. chain_account_locks.go：query_only 连接的 UPDATE 错误臂 + 无主键重复行
//     的 CAS 竞争臂（恢复竞争耗尽 / 结算丢栅栏 / 预约丢栅栏）。
//  4. chain_catalog.go：目录源缺表查询错误与坏数值行的解码错误臂。
//  5. chain_runtime.go：空 Secret / 非法驱动的组合失败臂。
// 明确跳过（不可达或需真实 PG）：见最终报告清单。

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

func TestW1TAccountsSelectorLoaderArms(t *testing.T) {
	ctx := context.Background()
	db := seedChainSelectorDB(t)
	t.Cleanup(func() { _ = db.Close() })
	selector, err := newChainAccountsSelector(db, "w1t-secret", time.Now, 20)
	if err != nil {
		t.Fatalf("构造 selector: %v", err)
	}

	t.Run("裸库查询错误臂", func(t *testing.T) {
		// 裸库无 juhe_business/juhe_stats schema，恰好承载「表缺失必须查询
		// 失败」负向臂（原 sqlite 裸文件臂重钉，T67 批）。
		bare := w1uOpenPlainSQLite(t, "w1t-selector-bare")
		bareSelector, err := newChainAccountsSelector(bare, "w1t-secret", time.Now, 20)
		if err != nil {
			t.Fatalf("构造裸库 selector: %v", err)
		}
		if _, err := bareSelector.loadSupportedModelsByAccountIds(ctx, []string{"acc-x"}); err == nil {
			t.Fatal("缺 account_supported_models 表必须查询失败")
		}
		if _, err := bareSelector.loadFreshQualityRows(ctx, []string{"acc-x"}, "2026-01-01T00:00:00.000Z"); err == nil {
			t.Fatal("缺 account_quality_scores 表必须查询失败")
		}
		if _, err := bareSelector.activeResourceAuthorizationsByIDs(ctx, []string{"auth-x"}, "sys-x"); err == nil {
			t.Fatal("缺 resource_authorizations 表必须查询失败")
		}
	})

	t.Run("中毒行扫描错误臂", func(t *testing.T) {
		mustExec := func(query string, args ...any) {
			t.Helper()
			if _, err := db.Exec(fixtureBind(query), args...); err != nil {
				t.Fatalf("seed 中毒行 %q: %v", query, err)
			}
		}
		// 自定义模型与模型映射设计 §5.1 目标形态：装载器直读
		// account_supported_models.upstream_model，中毒臂经 NULL upstream_model
		// 注入（扫描进 string 必失败）。
		mustExec(`INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, created_at) VALUES ('acc-w1t-p1', 'asm-w1t-p1', NULL, 'exact', 'now')`)
		if _, err := selector.loadSupportedModelsByAccountIds(ctx, []string{"acc-w1t-p1"}); err == nil {
			t.Fatal("NULL upstream_model 必须扫描失败")
		}
		// 映射行走 account_entry_mappings → target_supported_model_id 复合外键
		// JOIN account_supported_models（§6.1）：目标支持项行存在、中毒臂注入
		// NULL source_model。
		mustExec(`INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, created_at) VALUES ('acc-w1t-p2', 'asm-w1t-p2', 'w1t-target', 'exact', 'now')`)
		mustExec(`INSERT INTO account_entry_mappings (id, account_id, source_model, source_match_mode, source_endpoint_family, target_connection_id, target_supported_model_id, target_endpoint_family, enabled, created_at, updated_at)
			VALUES ('entmap-w1t-p2', 'acc-w1t-p2', NULL, 'exact', 'chat_completions', NULL, 'asm-w1t-p2', 'chat_completions', 1, 'now', 'now')`)
		if _, err := selector.loadModelMappingsByAccountIds(ctx, []string{"acc-w1t-p2"}); err == nil {
			t.Fatal("NULL source_model 必须扫描失败")
		}
		mustExec(`INSERT INTO account_api_key_runtime_states (account_id, key_fingerprint, key_index, status, cooldown_until, next_probe_at, recovery_started_at)
			VALUES ('acc-w1t-p3', NULL, 0, 'active', NULL, NULL, NULL)`)
		if _, err := selector.loadAPIKeyRuntimeStatesByAccountIds(ctx, []string{"acc-w1t-p3"}); err == nil {
			t.Fatal("NULL key_fingerprint 必须扫描失败")
		}
		mustExec(`INSERT INTO proxy_profiles (id, type, host, port, username, password_encrypted, enabled)
			VALUES ('pp-w1t-p4', 'http', NULL, 8080, NULL, NULL, 1)`)
		if _, err := selector.resolveProxyURLsForProfiles(ctx, []string{"pp-w1t-p4"}); err == nil {
			t.Fatal("NULL host 必须扫描失败")
		}
		// PG 的 REAL 列在写入期即拒绝非数值（22P02），中毒列按列型重钉为
		// TEXT：非数值写入成功、扫描进 float64 时失败（T67 批披露）。
		mustExec(`DROP TABLE IF EXISTS juhe_stats.account_quality_scores`)
		mustExec(`CREATE TABLE juhe_stats.account_quality_scores (
			account_id TEXT PRIMARY KEY, quality_score TEXT, quality_state TEXT,
			ewma_first_token_ms REAL, last_sample_at TEXT NOT NULL)`)
		mustExec(`INSERT INTO account_quality_scores (account_id, quality_score, quality_state, ewma_first_token_ms, last_sample_at)
			VALUES ('acc-w1t-p5', 'oops', 'bad', 120, '2026-09-14T00:00:00.000Z')`)
		if _, err := selector.loadFreshQualityRows(ctx, []string{"acc-w1t-p5"}, "2026-01-01T00:00:00.000Z"); err == nil {
			t.Fatal("quality_score 非数值必须失败")
		}
		mustExec(`CREATE TABLE resource_authorizations (id TEXT PRIMARY KEY, resource_type TEXT, resource_id TEXT,
			resource_owner_system_account_id TEXT, grantee_system_account_id TEXT, status TEXT, expires_at TEXT,
			effective_source_type TEXT, effective_source_team_id TEXT)`)
		mustExec(`INSERT INTO resource_authorizations (id, resource_type, resource_id, resource_owner_system_account_id,
			grantee_system_account_id, status, expires_at, effective_source_type, effective_source_team_id)
			VALUES ('auth-w1t-p9', 'ai_account', NULL, 'sys-owner', 'sys-w1t-g', 'active', NULL, NULL, NULL)`)
		if _, err := selector.activeResourceAuthorizationsByIDs(ctx, []string{"auth-w1t-p9"}, "sys-w1t-g"); err == nil {
			t.Fatal("NULL resource_id 必须扫描失败")
		}
	})

	t.Run("IncludeUnavailable 正常列表不受影响", func(t *testing.T) {
		credentials, credErr := accounts.EncryptJSON("w1t-secret", accounts.Credentials{"api_key": "sk-w1t-extra", "base_url": "http://127.0.0.1:9"})
		if credErr != nil {
			t.Fatalf("加密凭据: %v", credErr)
		}
		if _, err := db.Exec(fixtureBind(`INSERT INTO accounts (id, system_account_id, name, status, schedulable, concurrency_limit, rpm_limit, priority, super_priority_enabled, fallback_enabled, config_revision, dispatch_revision, credentials_encrypted, deleted_at) VALUES ('acc-w1t-extra', 'sys_admin', 'extra', 'active', 1, 0, 0, 0, 0, 0, 1, 1, ?, NULL)`), credentials); err != nil {
			t.Fatalf("seed 额外账户: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO group_accounts VALUES ('acc-w1t-extra', 'sys_admin', 'grp-limit', NULL, 0, 0, 0, 1, '2026-01-01T00:00:00.000Z')`); err != nil {
			t.Fatalf("seed 额外绑定: %v", err)
		}
		// B4 第一批单连接事实源：无连接行账户在 hydration fail closed 丢弃，
		// 额外账户补一条 enabled 连接。
		if _, err := db.Exec(`INSERT INTO account_connections (id, account_id, connection_preset_code, base_url, enabled, created_at, updated_at)
			VALUES ('conn-w1t-extra', 'acc-w1t-extra', 'gpt_openai_v1', 'http://127.0.0.1:9', 1, '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z')`); err != nil {
			t.Fatalf("seed 额外连接: %v", err)
		}
		result, err := selector.ListOpenAIAccountsForGroupResult(ctx, "grp-limit", "sys_admin",
			gatewayruntimecache.OpenAIAccountsForGroupOptions{IncludeUnavailable: true})
		if err != nil {
			t.Fatalf("IncludeUnavailable 列表: %v", err)
		}
		found := false
		for _, account := range result.Accounts {
			if account.ID == "acc-w1t-extra" {
				found = true
			}
		}
		if !found {
			t.Fatalf("IncludeUnavailable 列表必须包含可水合的新增账户，实际 %d 个", len(result.Accounts))
		}
	})
}

// ---------------------------------------------------------------------------
// chain_ports.go：localSessionAffinity 过期臂
// ---------------------------------------------------------------------------

func TestW1TLocalAffinityExpiredArm(t *testing.T) {
	affinity := newLocalSessionAffinity()
	affinity.mu.Lock()
	affinity.keys["k-expired"] = localAffinityEntry{accountID: "acc-w1t-front"}
	affinity.ttls["k-expired"] = time.Now().Add(-time.Minute)
	affinity.mu.Unlock()
	accounts := []gatewaydispatch.AccountCandidate{{ID: "acc-1"}, {ID: "acc-2"}}
	got, err := affinity.OrderAsync(context.Background(), accounts, "k-expired", gatewaydispatch.AffinityOrderingOptions{})
	if err != nil || len(got) != 2 || got[0].ID != "acc-1" || got[1].ID != "acc-2" {
		t.Fatalf("过期记忆 OrderAsync = (%+v, %v), want 原序不重排", got, err)
	}
}

// TestW1TLocalAffinityClaimWithState：进程内降级驱动必须实现
// SessionAffinityClaimStatePort（T308 P2-5），并与 Redis 的“正 lease 才算
// established”对齐：首次 claim false，未成功结算的 claim 占位再次 claim 仍
// false，只有最终成功 Remember 后才为 true；空键保持 ClaimAsync ok=false。
func TestW1TLocalAffinityClaimWithState(t *testing.T) {
	affinity := newLocalSessionAffinity()
	ctx := context.Background()
	scope := gatewaydispatch.AffinityScope{SystemAccountID: "sys", APIKeyID: "key", GroupID: "grp"}
	owner, established, ok := affinity.ClaimWithStateAsync(ctx, "k-t308", "acc-1", scope)
	if owner != "acc-1" || established || !ok {
		t.Fatalf("首次 claim = (%q, established=%v, ok=%v), want (acc-1,false,true)", owner, established, ok)
	}
	owner, established, ok = affinity.ClaimWithStateAsync(ctx, "k-t308", "acc-2", scope)
	if owner != "acc-1" || established || !ok {
		t.Fatalf("未成功占位 claim = (%q, established=%v, ok=%v), want (acc-1,false,true)", owner, established, ok)
	}
	affinity.RememberAsync(ctx, "k-t308", "acc-1", scope)
	owner, established, ok = affinity.ClaimWithStateAsync(ctx, "k-t308", "acc-3", scope)
	if owner != "acc-1" || !established || !ok {
		t.Fatalf("已成功结算的既有会话 claim = (%q, established=%v, ok=%v), want (acc-1,true,true)", owner, established, ok)
	}
	if _, ok := affinity.ClaimAsync(ctx, "", "acc-1", scope); ok {
		t.Fatal("空会话键必须保持 ok=false")
	}
}

// ---------------------------------------------------------------------------
// chain_account_locks.go：query_only 写失败臂 + 无主键重复行 CAS 竞争臂
// ---------------------------------------------------------------------------

// w1tLocksOpenReadWrite 写入锁 schema（无唯一约束，允许重复行；pgtestkit
// 隔离 PG 库，原 sqlite 文件夹具随存储形态退役重钉 PG，search_path 让夹具
// 裸表 DDL 落在生产读取 schema）。
func w1tLocksOpenReadWrite(t *testing.T, name string) *sql.DB {
	t.Helper()
	_ = name
	db := newChainFixturePGDatabase(t)
	for _, statement := range []string{
		`CREATE TABLE accounts (id TEXT PRIMARY KEY, system_account_id TEXT, name TEXT, account_type TEXT,
			status TEXT, schedulable INTEGER DEFAULT 1, cooldown_until TEXT, updated_at TEXT, deleted_at TEXT)`,
		`CREATE TABLE account_lock_states (account_id TEXT, enabled INTEGER, lock_state TEXT,
			lock_death_timeout_seconds INTEGER, lock_retry_interval_seconds INTEGER, incident_id TEXT, generation INTEGER,
			incident_started_at TEXT, deadline_at TEXT, original_status TEXT, provenance TEXT, next_retry_at_ms BIGINT,
			lease_id TEXT, lease_until_ms BIGINT, updated_at TEXT)`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("建锁表: %v", err)
		}
	}
	return db
}

func w1tLocksInsertState(t *testing.T, db *sql.DB, row chainAccountLockRow) {
	t.Helper()
	if _, err := db.Exec(fixtureBind(`INSERT INTO account_lock_states (account_id, enabled, lock_state, lock_death_timeout_seconds,
			lock_retry_interval_seconds, incident_id, generation, incident_started_at, deadline_at, original_status,
			provenance, next_retry_at_ms, lease_id, lease_until_ms, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, NULL, ?, ?, NULL, ?, ?, ?, '2026-09-14T00:00:00.000Z')`),
		row.accountID, row.enabled, row.lockState, row.deathTimeout, row.retryInterval,
		row.incidentID, row.generation, row.deadlineAt, row.originalStatus,
		row.nextRetryAtMs, row.leaseID, row.leaseUntilMs); err != nil {
		t.Fatalf("seed 锁行(%s): %v", row.accountID, err)
	}
}

func w1tLocksSeedAccount(t *testing.T, db *sql.DB, accountID string) {
	t.Helper()
	if _, err := db.Exec(fixtureBind(`INSERT INTO accounts (id, system_account_id, name, account_type, status, schedulable, updated_at, deleted_at) VALUES (?, 'sys-w1t', 'acc', 'api_key', 'active', 1, '2026-09-14T00:00:00.000Z', NULL)`), accountID); err != nil {
		t.Fatalf("seed 账户(%s): %v", accountID, err)
	}
}

func w1tLocksQueryOnly(t *testing.T, rw *sql.DB) *chainAccountLocks {
	t.Helper()
	// 单连接池 + 会话级 default_transaction_read_only：读操作照常、写操作以
	// read-only transaction 错误失败（PG 等价 sqlite PRAGMA query_only 的
	// 只读连接臂；单连接保证 SET 对后续全部语句生效）。
	rw.SetMaxOpenConns(1)
	if _, err := rw.Exec(`SET default_transaction_read_only = 1`); err != nil {
		t.Fatalf("设置 read-only 会话: %v", err)
	}
	locks, err := newChainAccountLocks(rw, nil)
	if err != nil {
		t.Fatalf("构造锁端口: %v", err)
	}
	locks.now = func() time.Time { return time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC) }
	return locks
}

func TestW1TAccountLocksReadOnlyWriteArms(t *testing.T) {
	ctx := context.Background()
	future := "2027-01-01T00:00:00.000Z"
	past := "2026-01-01T00:00:00.000Z"

	build := func(t *testing.T, name string, seed func(t *testing.T, db *sql.DB)) *chainAccountLocks {
		t.Helper()
		db := w1tLocksOpenReadWrite(t, name)
		seed(t, db)
		return w1tLocksQueryOnly(t, db)
	}
	requireWriteErr := func(t *testing.T, name string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: query_only 连接上的写操作必须失败", name)
		}
	}

	t.Run("恢复自愈 UPDATE 失败", func(t *testing.T) {
		locks := build(t, "locks-ro-find", func(t *testing.T, db *sql.DB) {
			w1tLocksSeedAccount(t, db, "acc-ro-find")
			w1tLocksInsertState(t, db, chainAccountLockRow{accountID: "acc-ro-find", enabled: 1,
				lockState: "DEAD_CONFIRMED", deathTimeout: 300, retryInterval: 5, generation: 7})
		})
		_, err := locks.FindStateAsync(ctx, "acc-ro-find")
		requireWriteErr(t, "FindStateAsync", err)
	})

	t.Run("RecordFailure UPDATE 失败", func(t *testing.T) {
		locks := build(t, "locks-ro-fail", func(t *testing.T, db *sql.DB) {
			w1tLocksSeedAccount(t, db, "acc-ro-fail")
			w1tLocksInsertState(t, db, chainAccountLockRow{accountID: "acc-ro-fail", enabled: 1,
				lockState: "LOCKED_IDLE", deathTimeout: 300, retryInterval: 5, generation: 3})
		})
		requireWriteErr(t, "RecordFailureAsync", locks.RecordFailureAsync(ctx, "acc-ro-fail", "boom", nil))
	})

	t.Run("结算 UPDATE 失败", func(t *testing.T) {
		locks := build(t, "locks-ro-settle", func(t *testing.T, db *sql.DB) {
			w1tLocksSeedAccount(t, db, "acc-ro-settle")
			w1tLocksInsertState(t, db, chainAccountLockRow{accountID: "acc-ro-settle", enabled: 1,
				lockState: "ENGAGED", deathTimeout: 300, retryInterval: 5, generation: 4,
				incidentID: sql.NullString{String: "acc-ro-settle:4:t", Valid: true},
				deadlineAt: sql.NullString{String: past, Valid: true}})
		})
		requireWriteErr(t, "SettleDeadlineAsync", locks.SettleDeadlineAsync(ctx, "acc-ro-settle", time.Now().UnixMilli(), nil))
	})

	t.Run("预约租约 UPDATE 失败", func(t *testing.T) {
		locks := build(t, "locks-ro-acquire", func(t *testing.T, db *sql.DB) {
			w1tLocksSeedAccount(t, db, "acc-ro-acquire")
			w1tLocksInsertState(t, db, chainAccountLockRow{accountID: "acc-ro-acquire", enabled: 1,
				lockState: "ENGAGED", deathTimeout: 300, retryInterval: 5, generation: 2,
				incidentID: sql.NullString{String: "acc-ro-acquire:2:t", Valid: true},
				deadlineAt: sql.NullString{String: future, Valid: true}})
		})
		if _, err := locks.AcquireRetryLeaseAsync(ctx, "acc-ro-acquire", 3_000); err == nil {
			t.Fatal("query_only 连接上的预约 UPDATE 必须失败")
		}
	})

	t.Run("消费租约 UPDATE 失败", func(t *testing.T) {
		locks := build(t, "locks-ro-consume", func(t *testing.T, db *sql.DB) {
			w1tLocksSeedAccount(t, db, "acc-ro-consume")
			fixed := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)
			w1tLocksInsertState(t, db, chainAccountLockRow{accountID: "acc-ro-consume", enabled: 1,
				lockState: "ENGAGED", deathTimeout: 300, retryInterval: 5, generation: 5,
				incidentID:    sql.NullString{String: "acc-ro-consume:5:t", Valid: true},
				deadlineAt:    sql.NullString{String: future, Valid: true},
				nextRetryAtMs: sql.NullInt64{Int64: fixed.Add(-time.Minute).UnixMilli(), Valid: true},
				leaseID:       sql.NullString{String: "lk-w1t", Valid: true},
				leaseUntilMs:  sql.NullInt64{Int64: fixed.Add(time.Hour).UnixMilli(), Valid: true}})
		})
		if _, err := locks.ConsumeRetryLeaseAsync(ctx, "acc-ro-consume", "lk-w1t"); err == nil {
			t.Fatal("query_only 连接上的消费 UPDATE 必须失败")
		}
	})

	t.Run("释放租约 UPDATE 失败", func(t *testing.T) {
		locks := build(t, "locks-ro-release", func(t *testing.T, db *sql.DB) {
			w1tLocksSeedAccount(t, db, "acc-ro-release")
			w1tLocksInsertState(t, db, chainAccountLockRow{accountID: "acc-ro-release", enabled: 1,
				lockState: "ENGAGED", deathTimeout: 300, retryInterval: 5, generation: 6,
				incidentID:   sql.NullString{String: "acc-ro-release:6:t", Valid: true},
				deadlineAt:   sql.NullString{String: future, Valid: true},
				leaseID:      sql.NullString{String: "lk-w1t-r", Valid: true},
				leaseUntilMs: sql.NullInt64{Int64: time.Now().Add(time.Hour).UnixMilli(), Valid: true}})
		})
		_, err := locks.ReleaseRetryLeaseAsync(ctx, gatewaydispatch.ReleaseRetryLeaseInput{
			AccountID: "acc-ro-release", LeaseID: "lk-w1t-r", ScheduleNextRetry: true, GlobalDelayMs: 3_000,
		})
		requireWriteErr(t, "ReleaseRetryLeaseAsync", err)
	})

	t.Run("放弃预约 UPDATE 失败", func(t *testing.T) {
		locks := build(t, "locks-ro-abandon", func(t *testing.T, db *sql.DB) {
			w1tLocksSeedAccount(t, db, "acc-ro-abandon")
		})
		requireWriteErr(t, "AbandonRetryReservationAsync", locks.AbandonRetryReservationAsync(ctx,
			gatewaydispatch.AccountLockRetryLease{AccountID: "acc-ro-abandon", LeaseID: "lk-w1t-a"}))
	})
}

func TestW1TAccountLocksDuplicateRowCASArms(t *testing.T) {
	ctx := context.Background()
	future := "2027-01-01T00:00:00.000Z"
	past := "2026-01-01T00:00:00.000Z"

	newLocks := func(t *testing.T, name string) (*sql.DB, *chainAccountLocks) {
		t.Helper()
		db := w1tLocksOpenReadWrite(t, name)
		locks, err := newChainAccountLocks(db, nil)
		if err != nil {
			t.Fatalf("构造锁端口: %v", err)
		}
		locks.now = func() time.Time { return time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC) }
		return db, locks
	}

	t.Run("恢复 CAS 双行命中后按恢复态返回", func(t *testing.T) {
		db, locks := newLocks(t, "locks-dup-find")
		w1tLocksSeedAccount(t, db, "acc-dup-find")
		for i := 0; i < 2; i++ {
			w1tLocksInsertState(t, db, chainAccountLockRow{accountID: "acc-dup-find", enabled: 1,
				lockState: "DEAD_CONFIRMED", deathTimeout: 300, retryInterval: 5, generation: 7})
		}
		row, err := locks.findState(ctx, "acc-dup-find")
		if err != nil || row == nil {
			t.Fatalf("恢复 findState = (%v, %v), want 无错误返回", row, err)
		}
		if row.lockState != "LOCKED_IDLE" {
			t.Fatalf("CAS 双命中后返回 lockState = %q, want LOCKED_IDLE（恢复投影）", row.lockState)
		}
	})

	t.Run("结算 CAS 双行命中放弃状态迁移", func(t *testing.T) {
		db, locks := newLocks(t, "locks-dup-settle")
		w1tLocksSeedAccount(t, db, "acc-dup-settle")
		for i := 0; i < 2; i++ {
			w1tLocksInsertState(t, db, chainAccountLockRow{accountID: "acc-dup-settle", enabled: 1,
				lockState: "ENGAGED", deathTimeout: 300, retryInterval: 5, generation: 4,
				incidentID:     sql.NullString{String: "acc-dup-settle:4:t", Valid: true},
				deadlineAt:     sql.NullString{String: past, Valid: true},
				originalStatus: sql.NullString{String: "active", Valid: true}})
		}
		if err := locks.SettleDeadlineAsync(ctx, "acc-dup-settle", time.Now().UnixMilli(),
			&gatewaydispatch.AccountLockObservation{Generation: 4, IncidentID: "acc-dup-settle:4:t"}); err != nil {
			t.Fatalf("双行结算 SettleDeadlineAsync = %v, want nil", err)
		}
		var lockState string
		if err := db.QueryRow(`SELECT lock_state FROM account_lock_states WHERE account_id = 'acc-dup-settle' LIMIT 1`).Scan(&lockState); err != nil {
			t.Fatalf("回读锁态: %v", err)
		}
		if lockState != "ENGAGED" {
			t.Fatalf("双行命中后 lock_state = %q, want 保持 ENGAGED", lockState)
		}
	})

	t.Run("预约 CAS 双行命中拒绝放行", func(t *testing.T) {
		db, locks := newLocks(t, "locks-dup-acquire")
		w1tLocksSeedAccount(t, db, "acc-dup-acquire")
		for i := 0; i < 2; i++ {
			w1tLocksInsertState(t, db, chainAccountLockRow{accountID: "acc-dup-acquire", enabled: 1,
				lockState: "ENGAGED", deathTimeout: 300, retryInterval: 5, generation: 2,
				incidentID:    sql.NullString{String: "acc-dup-acquire:2:t", Valid: true},
				deadlineAt:    sql.NullString{String: future, Valid: true},
				nextRetryAtMs: sql.NullInt64{Int64: time.Now().Add(-time.Minute).UnixMilli(), Valid: true}})
		}
		lease, err := locks.AcquireRetryLeaseAsync(ctx, "acc-dup-acquire", 3_000)
		if err != nil {
			t.Fatalf("双行预约 AcquireRetryLeaseAsync = %v", err)
		}
		if lease.Allowed || lease.WaitMs < 1 || lease.LeaseID != "" {
			t.Fatalf("双行命中 lease = %+v, want 拒绝且无租约 ID", lease)
		}
	})
}

// ---------------------------------------------------------------------------
// chain_catalog.go：目录源缺表 / 坏数值行臂
// ---------------------------------------------------------------------------

func TestW1TCatalogSourceQueryArms(t *testing.T) {
	ctx := context.Background()
	options := gatewayruntimecache.ModelCatalogListOptions{ProviderCode: "gpt", IncludeInactive: true}

	t.Run("models 表缺失", func(t *testing.T) {
		// 裸库无 juhe_business schema，恰好承载「缺 models 表必须查询失败」
		//（原 sqlite 裸文件臂重钉，T67 批）。
		source, err := newChainCatalogSource(w1uOpenPlainSQLite(t, "w1t-cat-bare"))
		if err != nil {
			t.Fatalf("构造目录源: %v", err)
		}
		if _, err := source.ListProviderModelCatalog(ctx, options); err == nil {
			t.Fatal("缺 models 表必须查询失败")
		}
	})

	t.Run("models 表缺失（种子库删表）", func(t *testing.T) {
		db := w1uOpenSeededBusinessDB(t)
		// bootstrap 在 models 上建有视图等依赖对象，随表一并删（一次性测试库）。
		if _, err := db.Exec(`DROP TABLE juhe_business.models CASCADE`); err != nil {
			t.Fatalf("删 models: %v", err)
		}
		source, err := newChainCatalogSource(db)
		if err != nil {
			t.Fatalf("构造目录源: %v", err)
		}
		if _, err := source.ListProviderModelCatalog(ctx, options); err == nil {
			t.Fatal("缺 models 表必须查询失败")
		}
	})

	t.Run("内置目录坏数值行解码失败", func(t *testing.T) {
		db := w1uOpenSeededBusinessDB(t)
		// PG 的 integer 列在写入期即拒绝非数值（22P02），按列型重钉为
		// TEXT：非数值写入成功、行投影 JSON 解码进 int64 时失败（T67 批披露）。
		if _, err := db.Exec(`ALTER TABLE juhe_business.models ALTER COLUMN context_window_tokens TYPE text USING context_window_tokens::text`); err != nil {
			t.Fatalf("重钉 context_window_tokens 列型: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO juhe_business.models (id, vendor_code, public_model, upstream_model, scope, status, catalog_visible, context_window_tokens, source, created_at, updated_at)
			VALUES ('w1t-cat-poison', 'gpt', 'w1t-m-poison', 'w1t-m-poison', 'builtin', 'active', TRUE, 'not-a-number', 'builtin', '2026-09-14T00:00:00.000Z', '2026-09-14T00:00:00.000Z')`); err != nil {
			t.Fatalf("seed 坏数值目录行: %v", err)
		}
		source, err := newChainCatalogSource(db)
		if err != nil {
			t.Fatalf("构造目录源: %v", err)
		}
		if _, err := source.ListProviderModelCatalog(ctx, options); err == nil {
			t.Fatal("context_window_tokens 非数值必须解码失败")
		}
	})

	t.Run("自定义目录坏数值行解码失败", func(t *testing.T) {
		db := w1uOpenSeededBusinessDB(t)
		if _, err := db.Exec(`ALTER TABLE juhe_business.models ALTER COLUMN context_window_tokens TYPE text USING context_window_tokens::text`); err != nil {
			t.Fatalf("重钉 context_window_tokens 列型: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO juhe_business.models (id, vendor_code, public_model, upstream_model, scope, status, context_window_tokens, created_at, updated_at)
			VALUES ('w1t-cpm-poison', 'gpt', 'w1t-m-poison', 'w1t-m-poison', 'global', 'active', 'not-a-number', '2026-09-14T00:00:00.000Z', '2026-09-14T00:00:00.000Z')`); err != nil {
			t.Fatalf("seed 坏数值自定义行: %v", err)
		}
		source, err := newChainCatalogSource(db)
		if err != nil {
			t.Fatalf("构造目录源: %v", err)
		}
		_, listErr := source.ListProviderModelCatalog(ctx, options)
		if listErr == nil {
			t.Fatal("custom context_window_tokens 非数值必须解码失败")
		}
		// 真实解码断言（T242）：错误必须来自坏数值行的 scan/convert，而不是
		// 目录查询引用了不存在的列（如已删除的 models.system_account_id）——
		// 后者同样返回 error，只看 err != nil 会把缺列回归误当解码覆盖。
		if strings.Contains(listErr.Error(), "does not exist") || strings.Contains(listErr.Error(), "42703") {
			t.Fatalf("目录查询缺列，不是坏数值解码失败：%v", listErr)
		}
		if !strings.Contains(listErr.Error(), "contextWindowTokens") && !strings.Contains(listErr.Error(), "context_window_tokens") {
			t.Fatalf("错误必须指向坏数值列 context_window_tokens：%v", listErr)
		}
	})
}

func TestW1TBalanceRefresherEmptySecretArms(t *testing.T) {
	ctx := context.Background()
	db := w1tProxyDB(t, `INSERT INTO proxy_profiles (id, type, host, port) VALUES ('p-w1t-plain', 'socks5', '10.0.0.8', 1080)`)

	// resolveProxyURLEnvelope：空 secret 构建 proxy_url 信封失败上抛。
	if _, err := resolveProxyURLEnvelope(ctx, db, "", "p-w1t-plain"); err == nil {
		t.Fatal("空 secret 的代理信封构建必须报错")
	}

	// TestDraft：空 secret 构建 api_key 信封失败上抛（在配置校验之后）。
	refresher := &gatewayManualBalanceRefresher{db: db, secret: "", now: time.Now}
	if _, err := refresher.TestDraft(ctx, accounts.BalanceDraftProbeInput{
		Credentials: accounts.Credentials{"api_key": "sk-w1t", "base_url": "http://127.0.0.1:9"},
		Config:      map[string]any{"adapter": "builtin", "intervalMinutes": 5},
	}); err == nil {
		t.Fatal("空 secret 的草稿探测信封构建必须报错")
	}
}

// ---------------------------------------------------------------------------
// chain_runtime.go：组合失败臂补充
// ---------------------------------------------------------------------------

func TestW1TRuntimeComposeSecretAndDriverArms(t *testing.T) {
	t.Run("空 Secret 组合失败", func(t *testing.T) {
		composed := &composition{
			db:      w1uOpenPlainSQLite(t, "w1t-rt-sec-b"),
			statsDB: w1uOpenPlainSQLite(t, "w1t-rt-sec-s"),
		}
		cfg := runtimeConfig{Secret: "", DispatchAccountCandidateLimit: 20}
		if _, err := composeChainRuntimeServices(composed, cfg, w1tSettingValue); err == nil {
			t.Fatal("空 Secret 的组合必须失败（会话身份/凭据解封需要 Secret）")
		}
	})

	t.Run("坏 state redis URL 组合失败", func(t *testing.T) {
		composed := &composition{
			db:      w1uOpenPlainSQLite(t, "w1t-rt-drv-b"),
			statsDB: w1uOpenPlainSQLite(t, "w1t-rt-drv-s"),
		}
		cfg := runtimeConfig{
			Secret: "w1t-runtime-secret", RedisURL: "redis://[::w1t-bad-url",
			DispatchAccountCandidateLimit: 20,
		}
		if _, err := composeChainRuntimeServices(composed, cfg, w1tSettingValue); err == nil {
			t.Fatal("坏 state redis URL 的组合必须失败")
		}
	})
}
