package authzgovernance_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/authzgovernance"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcrypto"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

const (
	testSecret    = "authz-migration-test-secret"
	testCreatedAt = "2026-01-01T00:00:00Z"
)

func prepareAuthzSchema(t *testing.T) *sql.DB {
	t.Helper()
	return pgtestkit.New(t, func(ctx context.Context, db *sql.DB) error {
		if _, err := schema.EnsurePostgres(ctx, db); err != nil {
			return err
		}
		// 本包夹具直接插入账户行、不建支持项；检查模型 NULL 关系触发器属于
		// 账户写路径契约（P2 建户事务负责先插支持项再回填），与治理迁移无关。
		// 仅在夹具库停用，避免历史形状种子被新写路径约束阻断。
		if _, err := db.ExecContext(ctx, `ALTER TABLE juhe_business.accounts DISABLE TRIGGER accounts_health_check_supported_model_guard`); err != nil {
			return err
		}
		seedLegacyGovernanceShape(ctx, t, db)
		seedAuthzFixtures(ctx, t, db)
		return nil
	})
}

// seedLegacyGovernanceShape 在 EnsurePostgres 的现行形状之上补齐 revision 28
// expand 期的治理对象。rev31/rev32/rev33 批已把这些对象从 schema 定义层删除，
// 但本包迁移内核（Apply）与 Satisfied 退役短路仍以 rev28 期形状为运行前提
// ——真实升级路径里它们只存在于 rev28 时代存量库（rev28 执行时 rev31+ 尚未
// 跑）。夹具按历史 expand DDL 原样复现；sources returned_at/returned_by 两列
// 与归还动作链随 rev33 退役且迁移内核不引用，不补。
func seedLegacyGovernanceShape(ctx context.Context, t *testing.T, db *sql.DB) {
	t.Helper()
	exec := func(query string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query); err != nil {
			t.Fatalf("legacy governance shape failed: %v\n%s", err, query)
		}
	}
	// 现行 6 值 status CHECK 换回 rev28 期旧词表（夹具要插入 superseded /
	// dormant / needs_review / returned 等 legacy 状态）。
	exec(`ALTER TABLE juhe_business.resource_authorization_grants
		DROP CONSTRAINT IF EXISTS resource_authorization_grants_status_check`)
	exec(`ALTER TABLE juhe_business.resource_authorization_grants
		ADD CONSTRAINT resource_authorization_grants_status_check
		CHECK (status IN ('pending_owner_approval','pending','pending_team_approval','pending_member_acceptance','active','paused','expired','revoked','returned','declined')) NOT VALID`)
	exec(`ALTER TABLE juhe_business.resource_authorizations
		DROP CONSTRAINT IF EXISTS resource_authorizations_status_check`)
	exec(`ALTER TABLE juhe_business.resource_authorizations
		ADD CONSTRAINT resource_authorizations_status_check
		CHECK (status IN ('pending','active','needs_review','paused','expired','revoked','returned','declined')) NOT VALID`)
	exec(`ALTER TABLE juhe_business.resource_authorization_sources
		DROP CONSTRAINT IF EXISTS resource_authorization_sources_status_check`)
	exec(`ALTER TABLE juhe_business.resource_authorization_sources
		ADD CONSTRAINT resource_authorization_sources_status_check
		CHECK (status IN ('pending','active','dormant','needs_review','revoked','returned','declined','expired','superseded')) NOT VALID`)
	// rev32 之前 system_team_members 仍带 status 支撑列（legacy 通知查询按
	// 在册成员过滤时引用；现行 schema 已随硬删除裁决移除）。
	exec(`ALTER TABLE juhe_business.system_team_members
		ADD COLUMN IF NOT EXISTS status text NOT NULL DEFAULT 'active'`)
	// revision 45 起 fresh 建表无 vendor_code 列（连接身份唯一载体为
	// connection_driver_code）；rev28 期存量形状仍带该列与一致性 CHECK，
	// 夹具补回（与历史 expand 期形状一致，fixtures 两列恒等同值）。
	exec(`ALTER TABLE juhe_business.accounts ADD COLUMN IF NOT EXISTS vendor_code text`)
	exec(`ALTER TABLE juhe_business.accounts
		DROP CONSTRAINT IF EXISTS accounts_vendor_driver_consistency_check`)
	exec(`ALTER TABLE juhe_business.accounts
		ADD CONSTRAINT accounts_vendor_driver_consistency_check
		CHECK (vendor_code IS NOT NULL AND connection_driver_code = vendor_code)`)
	// rev28 加列（类型与 2026-11-21 expand DDL 一致）。
	for _, ddl := range []string{
		`ALTER TABLE juhe_business.resource_authorization_grants ADD COLUMN IF NOT EXISTS acceptance_mode text NOT NULL DEFAULT 'legacy'`,
		`ALTER TABLE juhe_business.resource_authorization_grants ADD COLUMN IF NOT EXISTS accepted_at text`,
		`ALTER TABLE juhe_business.resource_authorization_grants ADD COLUMN IF NOT EXISTS accepted_by text`,
		`ALTER TABLE juhe_business.resource_authorization_grants ADD COLUMN IF NOT EXISTS team_approved_at text`,
		`ALTER TABLE juhe_business.resource_authorization_grants ADD COLUMN IF NOT EXISTS team_approved_by text`,
		`ALTER TABLE juhe_business.resource_authorization_grants ADD COLUMN IF NOT EXISTS owner_approved_at text`,
		`ALTER TABLE juhe_business.resource_authorization_grants ADD COLUMN IF NOT EXISTS owner_approved_by text`,
		`ALTER TABLE juhe_business.resource_authorization_grants ADD COLUMN IF NOT EXISTS pending_expires_at text`,
		`ALTER TABLE juhe_business.resource_authorization_grants ADD COLUMN IF NOT EXISTS expired_from_status text`,
		`ALTER TABLE juhe_business.resource_authorization_grants ADD COLUMN IF NOT EXISTS legacy_basis text`,
		`ALTER TABLE juhe_business.resource_authorization_grants ADD COLUMN IF NOT EXISTS legacy_review_deadline text`,
		`ALTER TABLE juhe_business.resource_authorizations ADD COLUMN IF NOT EXISTS status_reason text`,
		`ALTER TABLE juhe_business.resource_authorizations ADD COLUMN IF NOT EXISTS status_changed_at text`,
		`ALTER TABLE juhe_business.resource_authorizations ADD COLUMN IF NOT EXISTS acceptance_mode text NOT NULL DEFAULT 'legacy'`,
		`ALTER TABLE juhe_business.resource_authorization_sources ADD COLUMN IF NOT EXISTS acceptance_mode text NOT NULL DEFAULT 'legacy'`,
		`ALTER TABLE juhe_business.resource_authorization_sources ADD COLUMN IF NOT EXISTS needs_review_at text`,
		`ALTER TABLE juhe_business.resource_authorization_sources ADD COLUMN IF NOT EXISTS needs_review_reason text`,
		`ALTER TABLE juhe_business.resource_authorization_sources ADD COLUMN IF NOT EXISTS needs_review_detail_json text`,
		`ALTER TABLE juhe_business.resource_authorization_sources ADD COLUMN IF NOT EXISTS accepted_source_revision text`,
		`ALTER TABLE juhe_business.resource_authorization_sources ADD COLUMN IF NOT EXISTS observed_source_revision text`,
		`ALTER TABLE juhe_business.resource_authorization_sources ADD COLUMN IF NOT EXISTS accepted_source_revision_version integer`,
		`ALTER TABLE juhe_business.resource_authorization_sources ADD COLUMN IF NOT EXISTS revision_version integer NOT NULL DEFAULT 1`,
		`ALTER TABLE juhe_business.resource_authorization_sources ADD COLUMN IF NOT EXISTS pending_expires_at text`,
		`ALTER TABLE juhe_business.resource_authorization_sources ADD COLUMN IF NOT EXISTS expired_from_status text`,
		`ALTER TABLE juhe_business.group_authorization_settings ADD COLUMN IF NOT EXISTS snapshot_revision text`,
		`ALTER TABLE juhe_business.group_authorization_settings ADD COLUMN IF NOT EXISTS snapshot_mode text NOT NULL DEFAULT 'normal'`,
		`ALTER TABLE juhe_business.group_authorization_settings ADD COLUMN IF NOT EXISTS enabled integer NOT NULL DEFAULT 1`,
	} {
		exec(ddl)
	}
	// rev28 期退役 CHECK（Apply 终局 validateConstraints 要求全部在位）。
	for _, ddl := range []string{
		`ALTER TABLE juhe_business.resource_authorization_grants
			DROP CONSTRAINT IF EXISTS resource_authorization_grants_acceptance_mode_check`,
		`ALTER TABLE juhe_business.resource_authorization_grants
			ADD CONSTRAINT resource_authorization_grants_acceptance_mode_check
			CHECK (acceptance_mode IN ('recipient','legacy')) NOT VALID`,
		`ALTER TABLE juhe_business.resource_authorization_grants
			DROP CONSTRAINT IF EXISTS resource_authorization_grants_pending_expiry_check`,
		`ALTER TABLE juhe_business.resource_authorization_grants
			ADD CONSTRAINT resource_authorization_grants_pending_expiry_check
			CHECK (status NOT IN ('pending_owner_approval','pending','pending_team_approval') OR pending_expires_at IS NOT NULL) NOT VALID`,
		`ALTER TABLE juhe_business.resource_authorization_sources
			DROP CONSTRAINT IF EXISTS resource_authorization_sources_dormant_check`,
		`ALTER TABLE juhe_business.resource_authorization_sources
			ADD CONSTRAINT resource_authorization_sources_dormant_check
			CHECK (source_type = 'manual' OR status <> 'dormant') NOT VALID`,
		`ALTER TABLE juhe_business.resource_authorization_sources
			DROP CONSTRAINT IF EXISTS resource_authorization_sources_pending_expiry_check`,
		`ALTER TABLE juhe_business.resource_authorization_sources
			ADD CONSTRAINT resource_authorization_sources_pending_expiry_check
			CHECK (status <> 'pending' OR pending_expires_at IS NOT NULL) NOT VALID`,
		`ALTER TABLE juhe_business.group_authorization_settings
			DROP CONSTRAINT IF EXISTS group_authorization_settings_snapshot_mode_check`,
		`ALTER TABLE juhe_business.group_authorization_settings
			ADD CONSTRAINT group_authorization_settings_snapshot_mode_check
			CHECK (snapshot_mode IN ('normal','legacy_oversized')) NOT VALID`,
	} {
		exec(ddl)
	}
	// rev28 期退役表：group 快照与通知表是 Apply 写入目标；cooldowns 表是
	// Satisfied 退役短路的判定对象（缺席即按直发+领取形态短路）。形状按历史
	// expand DDL 收窄到本包迁移路径实际读写的列（外键由夹具数据的业务一致性
	// 保证，不重复建）。
	exec(`CREATE TABLE IF NOT EXISTS juhe_business.resource_authorization_group_accounts (
		authorization_id text NOT NULL,
		account_id text NOT NULL,
		source_revision text NOT NULL,
		revision_version integer NOT NULL DEFAULT 1,
		accepted_at text NOT NULL,
		updated_at text NOT NULL,
		PRIMARY KEY (authorization_id, account_id)
	)`)
	exec(`CREATE TABLE IF NOT EXISTS juhe_business.authorization_notifications (
		id text PRIMARY KEY,
		system_account_id text NOT NULL,
		type text NOT NULL,
		grant_id text,
		source_id text,
		payload_json text,
		dedupe_key text NOT NULL,
		read_at text,
		created_at text NOT NULL,
		UNIQUE (dedupe_key)
	)`)
	exec(`CREATE TABLE IF NOT EXISTS juhe_business.resource_authorization_offer_cooldowns (
		id text PRIMARY KEY,
		grantor_system_account_id text NOT NULL,
		grantee_type text NOT NULL,
		grantee_system_account_id text,
		grantee_team_id text,
		member_system_account_id text,
		resource_type text NOT NULL,
		resource_id text NOT NULL,
		until_at text NOT NULL,
		reason text,
		created_at text NOT NULL
	)`)
}

func seedAuthzFixtures(ctx context.Context, t *testing.T, db *sql.DB) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("seed fixture failed: %v\n%s", err, query)
		}
	}
	exec(`ALTER TABLE juhe_business.resource_authorization_sources
		DROP CONSTRAINT IF EXISTS resource_authorization_sources_accepted_revision_check`)
	exec(`INSERT INTO juhe_business.vendors (id, code, name, enabled, created_at, updated_at)
		VALUES ('vendor-gpt', 'gpt', 'GPT', 1, $1, $1)`, testCreatedAt)
	for _, id := range []string{"sys-owner", "sys-grantee"} {
		exec(`INSERT INTO juhe_business.system_accounts
			(id, username, display_name, role, status, password_hash, created_at, updated_at)
			VALUES ($1, $1, $1, 'user', 'active', 'x', $2, $2)`, id, testCreatedAt)
	}
	sealedCredentials, err := accountcrypto.EncryptJSON(testSecret, map[string]any{"api_key": "sk-owner"})
	if err != nil {
		t.Fatalf("seal fixture credentials: %v", err)
	}
	exec(`INSERT INTO juhe_business.accounts
		(id, system_account_id, vendor_code, connection_driver_code, name, account_type, status, credentials_encrypted, capability_domain, protocol_face, created_at, updated_at)
		VALUES ('acc-owner', 'sys-owner', 'gpt', 'gpt',
		 'owner account', 'api_key', 'active', $2, 'chat', 'chat_completions', $1, $1)`, testCreatedAt, sealedCredentials)
	exec(`INSERT INTO juhe_business.groups
		(id, system_account_id, name, enabled, group_kind, created_at, updated_at)
		VALUES ('grp-owner', 'sys-owner', 'owner group', 1, 'standard', $1, $1)`, testCreatedAt)
	exec(`INSERT INTO juhe_business.group_accounts
		(system_account_id, group_id, account_id, enabled, created_at, updated_at)
		VALUES ('sys-owner', 'grp-owner', 'acc-owner', 1, $1, $1)`, testCreatedAt)
	exec(`INSERT INTO juhe_business.resource_authorizations
		(id, resource_type, resource_id, resource_owner_system_account_id, grantee_system_account_id,
		 status, created_by, created_at, updated_at)
		VALUES ('rt-group', 'group', 'grp-owner', 'sys-owner', 'sys-grantee',
		 'active', 'sys-owner', $1, $1)`, testCreatedAt)
	exec(`INSERT INTO juhe_business.resource_authorizations
		(id, resource_type, resource_id, resource_owner_system_account_id, grantee_system_account_id,
		 status, created_by, created_at, updated_at)
		VALUES ('rt-account', 'account', 'acc-owner', 'sys-owner', 'sys-grantee',
		 'active', 'sys-owner', $1, $1)`, testCreatedAt)
	exec(`INSERT INTO juhe_business.resource_authorization_grants
		(id, resource_type, resource_id, resource_owner_system_account_id, grantee_type,
		 grantee_system_account_id, status, created_by, created_at, updated_at)
		VALUES ('grant-group', 'group', 'grp-owner', 'sys-owner', 'system_account',
		 'sys-grantee', 'active', 'sys-owner', $1, $1)`, testCreatedAt)
	exec(`INSERT INTO juhe_business.resource_authorization_grants
		(id, resource_type, resource_id, resource_owner_system_account_id, grantee_type,
		 grantee_system_account_id, status, created_by, created_at, updated_at)
		VALUES ('grant-account', 'account', 'acc-owner', 'sys-owner', 'system_account',
		 'sys-grantee', 'active', 'sys-owner', $1, $1)`, testCreatedAt)
	exec(`INSERT INTO juhe_business.resource_authorization_sources
		(id, authorization_id, source_type, status, created_by, created_at, updated_at)
		VALUES ('src-group', 'rt-group', 'manual', 'active', 'sys-owner', $1, $1)`, testCreatedAt)
	exec(`INSERT INTO juhe_business.resource_authorization_sources
		(id, authorization_id, source_type, status, created_by, created_at, updated_at)
		VALUES ('src-account', 'rt-account', 'manual', 'active', 'sys-owner', $1, $1)`, testCreatedAt)
	// Recreate the expand-phase NOT VALID constraint so Apply can validate it.
	exec(`ALTER TABLE juhe_business.resource_authorization_sources
		ADD CONSTRAINT resource_authorization_sources_accepted_revision_check
		CHECK (status NOT IN ('active','dormant') OR (accepted_source_revision IS NOT NULL AND accepted_source_revision_version IS NOT NULL)) NOT VALID`)
}

func TestApplyLegacyGovernanceBackfillOnPostgres(t *testing.T) {
	db := prepareAuthzSchema(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	before, err := authzgovernance.Satisfied(ctx, db, testSecret)
	if err != nil {
		t.Fatalf("Satisfied before migration: %v", err)
	}
	if before {
		t.Fatal("fresh legacy fixture must not satisfy revision 28 before migration")
	}

	result, err := authzgovernance.Apply(ctx, db, authzgovernance.Options{
		Secret: testSecret,
		Now:    time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if result.SourcesMapped != 2 || result.SourcesRevisionBackfilled != 2 {
		t.Fatalf("unexpected source backfill result: %+v", result)
	}
	if result.GrantsLegacyMarked != 2 || result.LegacyNotifications != 2 {
		t.Fatalf("unexpected grant/notification result: %+v", result)
	}
	if result.GroupSnapshotsCreated < 1 || result.GroupSettingsBackfilled != 1 {
		t.Fatalf("unexpected group snapshot result: %+v", result)
	}

	var acceptanceMode string
	var acceptedAt sql.NullString
	var legacyReviewDeadline sql.NullString
	var sourceRevision sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT acceptance_mode, accepted_at,
			legacy_review_deadline, source_revision
		FROM juhe_business.resource_authorization_grants WHERE id = 'grant-group'`).
		Scan(&acceptanceMode, &acceptedAt, &legacyReviewDeadline, &sourceRevision); err != nil {
		t.Fatalf("read migrated grant: %v", err)
	}
	if acceptanceMode != "legacy" || !acceptedAt.Valid || !legacyReviewDeadline.Valid || !sourceRevision.Valid {
		t.Fatalf("grant legacy fields not backfilled: mode=%s accepted=%v deadline=%v revision=%v",
			acceptanceMode, acceptedAt, legacyReviewDeadline, sourceRevision)
	}

	var sourceGrantID string
	var sourceAcceptedRevision sql.NullString
	var sourceAcceptedVersion sql.NullInt64
	var sourceRevisionVersion int
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(grant_id, ''), accepted_source_revision,
			accepted_source_revision_version, revision_version
		FROM juhe_business.resource_authorization_sources WHERE id = 'src-group'`).
		Scan(&sourceGrantID, &sourceAcceptedRevision, &sourceAcceptedVersion, &sourceRevisionVersion); err != nil {
		t.Fatalf("read migrated source: %v", err)
	}
	if sourceGrantID != "grant-group" || !sourceAcceptedRevision.Valid || !sourceAcceptedVersion.Valid || sourceRevisionVersion < 1 {
		t.Fatalf("source revision fields not backfilled: grant=%s revision=%v version=%v revisionVersion=%d",
			sourceGrantID, sourceAcceptedRevision, sourceAcceptedVersion, sourceRevisionVersion)
	}

	var accountSourceGrantID string
	var accountSourceRevision sql.NullString
	var accountAcceptedVersion sql.NullInt64
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(grant_id, ''), accepted_source_revision,
			accepted_source_revision_version
		FROM juhe_business.resource_authorization_sources WHERE id = 'src-account'`).
		Scan(&accountSourceGrantID, &accountSourceRevision, &accountAcceptedVersion); err != nil {
		t.Fatalf("read migrated account source: %v", err)
	}
	if accountSourceGrantID != "grant-account" || !accountSourceRevision.Valid || !accountAcceptedVersion.Valid {
		t.Fatalf("account source revision fields not backfilled: grant=%s revision=%v version=%v",
			accountSourceGrantID, accountSourceRevision, accountAcceptedVersion)
	}

	var enabled int
	var snapshotMode string
	var snapshotRevision sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT enabled, snapshot_mode, snapshot_revision
		FROM juhe_business.group_authorization_settings WHERE authorization_id = 'rt-group'`).
		Scan(&enabled, &snapshotMode, &snapshotRevision); err != nil {
		t.Fatalf("read group settings: %v", err)
	}
	if enabled != 1 || snapshotMode != "normal" || !snapshotRevision.Valid {
		t.Fatalf("legacy active group must keep enabled=1 with snapshot: enabled=%d mode=%s revision=%v",
			enabled, snapshotMode, snapshotRevision)
	}
	var snapshotAccounts int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM juhe_business.resource_authorization_group_accounts
		WHERE authorization_id = 'rt-group'`).Scan(&snapshotAccounts); err != nil {
		t.Fatalf("count snapshot accounts: %v", err)
	}
	if snapshotAccounts != 1 {
		t.Fatalf("snapshot account count = %d, want 1", snapshotAccounts)
	}

	var notifications int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM juhe_business.authorization_notifications
		WHERE type = 'legacy_review_required' AND system_account_id = 'sys-grantee'`).Scan(&notifications); err != nil {
		t.Fatalf("count notifications: %v", err)
	}
	if notifications != 2 {
		t.Fatalf("legacy review notification count = %d, want 2", notifications)
	}

	after, err := authzgovernance.Satisfied(ctx, db, testSecret)
	if err != nil {
		t.Fatalf("Satisfied after migration: %v", err)
	}
	if !after {
		t.Fatal("migrated fixture must satisfy revision 28")
	}
	if err := authzgovernance.Verify(ctx, db, testSecret); err != nil {
		t.Fatalf("Verify after migration: %v", err)
	}

	// Idempotency: a second apply must not duplicate snapshots or notifications.
	if _, err := authzgovernance.Apply(ctx, db, authzgovernance.Options{
		Secret: testSecret,
		Now:    time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("second Apply: %v", err)
	}
	var snapshotRows, notificationRows int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM juhe_business.resource_authorization_group_accounts
		WHERE authorization_id = 'rt-group'`).Scan(&snapshotRows); err != nil {
		t.Fatalf("count snapshot rows after second apply: %v", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM juhe_business.authorization_notifications
		WHERE type = 'legacy_review_required' AND system_account_id = 'sys-grantee'`).Scan(&notificationRows); err != nil {
		t.Fatalf("count notifications after second apply: %v", err)
	}
	if snapshotRows != 1 || notificationRows != 2 {
		t.Fatalf("second apply duplicated rows: snapshots=%d notifications=%d", snapshotRows, notificationRows)
	}
}

func TestApplyBlocksAmbiguousLegacySourcesOnPostgres(t *testing.T) {
	db := prepareAuthzSchema(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	// A second grant for the same group/grantee whose lifecycle overlaps the
	// orphan source makes grant_id unmatchable; the migration must block
	// instead of guessing.
	if _, err := db.ExecContext(ctx, `INSERT INTO juhe_business.resource_authorization_grants
		(id, resource_type, resource_id, resource_owner_system_account_id, grantee_type,
		 grantee_system_account_id, status, created_by, created_at, ended_at, updated_at)
		VALUES ('grant-group-dup', 'group', 'grp-owner', 'sys-owner', 'system_account',
		 'sys-grantee', 'expired', 'sys-owner', '2025-01-01T00:00:00Z', '2026-06-01T00:00:00Z', $1)`,
		testCreatedAt); err != nil {
		t.Fatalf("insert overlapping grant: %v", err)
	}

	_, err := authzgovernance.Apply(ctx, db, authzgovernance.Options{Secret: testSecret})
	if !errors.Is(err, authzgovernance.ErrNeedsReview) {
		t.Fatalf("ambiguous source must return ErrNeedsReview, got %v", err)
	}

	var grantID sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT grant_id FROM juhe_business.resource_authorization_sources
		WHERE id = 'src-group'`).Scan(&grantID); err != nil {
		t.Fatalf("read source after blocked migration: %v", err)
	}
	if grantID.Valid {
		t.Fatalf("blocked migration must roll back grant_id backfill, got %q", grantID.String)
	}
	var settings int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM juhe_business.group_authorization_settings
		WHERE authorization_id = 'rt-group'`).Scan(&settings); err != nil {
		t.Fatalf("count settings after blocked migration: %v", err)
	}
	if settings != 0 {
		t.Fatalf("blocked migration must not write group settings, got %d", settings)
	}
}
