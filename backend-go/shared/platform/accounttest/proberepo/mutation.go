package proberepo

import (
	"context"
	crand "crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accountidentity"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountquality"
	"github.com/huanminabc/juhe-ai/backend-go-platform/schedulejitter"
)

// 本文件移植：
//   - mark_account_precheck_temporary_unavailable（db-service-handlers 的
//     precheckTemporaryUnavailableSkipReason 顺序 + markAccountTemporaryUnavailable
//     的 dispatch_revision/status 围栏写入）；
//   - account_api_key_runtime_states 的到期候选 claim
//     （listAccountApiKeyRuntimeStatesDueForProbe + claimAccountApiKeyRuntimeProbeCandidates）；
//   - recordAccountApiKeyRuntimeSuccess / recordAccountApiKeyRuntimeFailure /
//     deferAccountApiKeyRuntimeProbe（fence + config_revision CAS）。

// precheck 与候选扫描常量（Node account-api-key-runtime-state.repository.ts）。
const (
	initialProbeBackoffSeconds = 3
	maxProbeBackoffSeconds     = 60 * 60
	// probeClaimLeaseSeconds 对齐 Node probeClaimLeaseSeconds = 600。
	probeClaimLeaseSeconds = 10 * time.Minute
	// probeCandidateScanLimit 对齐 Node
	// runtimeConfig.background.accountApiKeyProbeCandidateScanLimit（默认 10_000）。
	probeCandidateScanLimit = 10_000
)

// MarkPrecheckTemporaryUnavailable 实现 accountquality.PrecheckMutation。
func (s *Store) MarkPrecheckTemporaryUnavailable(ctx context.Context, input accountquality.PrecheckMutationInput) (accountquality.PrecheckMutationResult, error) {
	startedAtMS := int64(0)
	if text := strings.TrimSpace(input.PrecheckStartedAt); text != "" {
		parsed, err := instantMS(text)
		if err != nil {
			return skipped("invalid_precheck_fence"), nil
		}
		startedAtMS = parsed
	} else {
		return skipped("invalid_precheck_fence"), nil
	}
	if input.ExpectedDispatchRevision < 1 {
		return skipped("invalid_precheck_fence"), nil
	}
	state, err := s.loadPrecheckState(ctx, input.AccountID)
	if err != nil {
		return accountquality.PrecheckMutationResult{}, err
	}
	if state == nil {
		return skipped("account_missing"), nil
	}
	if state.status == "disabled" || state.status == "error" {
		return skipped("hard_unavailable"), nil
	}
	if state.dispatchRevision != input.ExpectedDispatchRevision {
		return skipped("stale_dispatch_revision"), nil
	}
	if state.status != input.ExpectedStatus {
		return skipped("stale_account_status"), nil
	}
	if state.lastHealthSuccessAt != "" {
		healthMS, err := instantMS(state.lastHealthSuccessAt)
		if err != nil {
			return skipped("invalid_runtime_state"), nil
		}
		if healthMS >= startedAtMS {
			return skipped("newer_health_success"), nil
		}
	}
	if state.updatedAt != "" {
		updatedMS, err := instantMS(state.updatedAt)
		if err != nil {
			return skipped("invalid_runtime_state"), nil
		}
		if updatedMS > startedAtMS && state.updatedAt != state.lastUsedAt {
			return skipped("stale_account_updated"), nil
		}
	}
	// 冷却恢复锚点（cooldown_until + 观察起点 + generation）与网关传输失败
	// 路径（markAccountCooldown）同构：temporary_unavailable 的恢复探测只认
	// 这组五元 fence，缺失会把账户永久隔离在 J1 候选之外（BUG-0282）。
	now := s.now()
	nowText := now.UTC().Format(rfc3339Milli)
	cooldownUntil := now.Add(3 * time.Second).UTC().Format(rfc3339Milli)
	generation := "cooldown:" + newUUIDv4()
	query := fmt.Sprintf(`
    UPDATE %s
    SET status = 'temporary_unavailable',
        schedulable = 1,
        last_error_code = 'precheck_temporary_unavailable',
        last_error_message = ?,
        last_error_trace_id = NULL,
        cooldown_until = ?,
        cooldown_retest_failure_count = 0,
        cooldown_retest_observation_started_at = ?,
        cooldown_retest_generation = ?,
        cooldown_retest_last_at = NULL,
        cooldown_retest_last_status_code = NULL,
        stream_failure_count = 0,
        stream_failure_window_started_at = NULL,
        dispatch_revision = dispatch_revision + 1,
        updated_at = ?
    WHERE id = ?
      AND deleted_at IS NULL
      AND dispatch_revision = ?
      AND status = ?
  `, s.table("accounts"))
	result, err := s.db.ExecContext(ctx, s.bind(query),
		input.Reason, cooldownUntil, nowText, generation, nowText,
		input.AccountID, input.ExpectedDispatchRevision, input.ExpectedStatus)
	if err != nil {
		return accountquality.PrecheckMutationResult{}, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return accountquality.PrecheckMutationResult{}, err
	}
	if changed > 0 {
		// 相邻 B4 缺口：precheck 写 accounts.status 后同样要触发 gateway
		// 重载；按来源 + 授权实例展开，失败只告警。
		affected, affectedErr := s.affectedAccountIdsBySourceAccount(ctx, input.AccountID)
		if affectedErr != nil {
			slog.Warn("precheck 状态版本栅栏受影响账户展开失败，仅 bump 源账户",
				"event", "precheck_state_version_affected_expand_failed",
				"accountId", input.AccountID, "error", affectedErr)
		}
		if affectedErr != nil || len(affected) == 0 {
			affected = []string{input.AccountID}
		}
		s.bumpAccountStateVersions(ctx, affected)
		return accountquality.PrecheckMutationResult{Updated: true}, nil
	}
	return skipped("stale_dispatch_revision"), nil
}

type precheckState struct {
	status              string
	dispatchRevision    int64
	lastHealthSuccessAt string
	updatedAt           string
	lastUsedAt          string
}

func (s *Store) loadPrecheckState(ctx context.Context, accountID string) (*precheckState, error) {
	query := fmt.Sprintf(`
    SELECT status, dispatch_revision, last_health_success_at, updated_at, last_used_at
    FROM %s WHERE id = ? AND deleted_at IS NULL LIMIT 1
  `, s.table("accounts"))
	var (
		status              sql.NullString
		dispatchRevision    sql.NullInt64
		lastHealthSuccessAt sql.NullString
		updatedAt           sql.NullString
		lastUsedAt          sql.NullString
	)
	if err := s.db.QueryRowContext(ctx, s.bind(query), accountID).
		Scan(&status, &dispatchRevision, &lastHealthSuccessAt, &updatedAt, &lastUsedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &precheckState{
		status:              status.String,
		dispatchRevision:    dispatchRevision.Int64,
		lastHealthSuccessAt: lastHealthSuccessAt.String,
		updatedAt:           updatedAt.String,
		lastUsedAt:          lastUsedAt.String,
	}, nil
}

func skipped(reason string) accountquality.PrecheckMutationResult {
	return accountquality.PrecheckMutationResult{Updated: false, SkippedReason: reason}
}

// ListDueForProbe 实现 accountquality.CooldownCandidateSource。
func (s *Store) ListDueForProbe(ctx context.Context, limit int) ([]accountquality.CooldownProbeCandidate, error) {
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}
	now := s.now().UTC().Format(rfc3339Milli)
	// 三个时间比较统一 `::timestamptz` 转型（W27① 修复）：next_probe_at/
	// probe_claimed_until/account_expires_at 均为 text 列（存量 RFC3339 文本），
	// 直接文本绑定只对同格式行成立，转型对格式差异稳健且杜绝 pgx 对 time.Time
	// 参数的 Go time.String() 文本编码回退（候选扫描恒空的根因）。
	// revision 38（设计 §9.11）：accounts.protocol_code / protocol_version 列
	// 已退役，改由 accountidentity 派生片段投影（实例投影到来源账户连接）。
	query := fmt.Sprintf(`
    SELECT states.account_id, states.key_fingerprint, states.key_index, states.status, states.next_probe_at,
      states.updated_at, states.recovery_started_at, states.last_error_code,
      accounts.name AS account_name, COALESCE(accounts.vendor_code, '') AS provider_code,
      `+accountidentity.ProtocolCodeSQL(accountidentity.EffectiveAccountIDSQL("accounts"))+` AS protocol_code,
      `+accountidentity.ProtocolVersionSQL(accountidentity.EffectiveAccountIDSQL("accounts"))+` AS protocol_version,
      accounts.account_type, accounts.credentials_encrypted, accounts.config_revision,
      states.probe_claim_token, states.probe_claimed_until
    FROM %s states
    JOIN %s accounts ON accounts.id = states.account_id
    WHERE states.status IN ('unverified', 'temporary_unavailable', 'rate_limited')
      AND states.next_probe_at IS NOT NULL
      AND states.next_probe_at::timestamptz <= ?::timestamptz
      AND (states.probe_claimed_until IS NULL OR states.probe_claimed_until::timestamptz <= ?::timestamptz)
      AND accounts.deleted_at IS NULL
      AND accounts.status IN ('active', 'rate_limited', 'temporary_unavailable')
      AND accounts.schedulable = 1
      AND accounts.background_probe_enabled = 1
      -- 时间计划闸门（时间计划闸门与账户状态解耦设计 §5.3）：时段外不投递
      -- Key 级冷却复测的真实上游请求。闸门由排程同步维护，NULL = 无计划。
      AND (accounts.availability_schedule_gate IS NULL OR accounts.availability_schedule_gate = 1)
      AND (accounts.account_expires_at IS NULL OR accounts.account_expires_at::timestamptz > ?::timestamptz)
    ORDER BY states.next_probe_at ASC, states.updated_at ASC, states.account_id ASC, states.key_index ASC
    LIMIT ?
  `, s.table("account_api_key_runtime_states"), s.table("accounts"))
	rows, err := s.db.QueryContext(ctx, s.bind(query), s.instantParam(now), s.instantParam(now), s.instantParam(now), probeCandidateScanLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var scanned []accountquality.CooldownProbeCandidate
	for rows.Next() {
		var (
			accountID, keyFingerprint, status, nextProbeAt, stateUpdatedAt sql.NullString
			keyIndex                                                       sql.NullInt64
			recoveryStartedAt, lastErrorCode                               sql.NullString
			accountName, providerCode, protocolCode, protocolVersion       sql.NullString
			accountType, credentialsEncrypted                              sql.NullString
			configRevision                                                 sql.NullInt64
			probeClaimToken, probeClaimedUntil                             sql.NullString
		)
		if err := rows.Scan(&accountID, &keyFingerprint, &keyIndex, &status, &nextProbeAt,
			&stateUpdatedAt, &recoveryStartedAt, &lastErrorCode,
			&accountName, &providerCode, &protocolCode, &protocolVersion,
			&accountType, &credentialsEncrypted, &configRevision,
			&probeClaimToken, &probeClaimedUntil); err != nil {
			return nil, err
		}
		credentials, err := s.DecryptCredentials(credentialsEncrypted.String)
		if err != nil {
			continue
		}
		if !s.IsAccountAPIKeyPoolIsolationEnabled(providerCode.String, protocolCode.String, protocolVersion.String, accountType.String, credentials) {
			continue
		}
		var matched *KeyEntry
		entries := s.AccountAPIKeyEntries(credentials)
		for index := range entries {
			if entries[index].Fingerprint == keyFingerprint.String {
				matched = &entries[index]
				break
			}
		}
		if matched == nil {
			continue
		}
		if !configRevision.Valid || configRevision.Int64 < 1 {
			continue
		}
		keyIndexValue := matched.Index
		if keyIndex.Valid {
			keyIndexValue = int(keyIndex.Int64)
		}
		scanned = append(scanned, accountquality.CooldownProbeCandidate{
			AccountID:             accountID.String,
			AccountName:           accountName.String,
			KeyFingerprint:        keyFingerprint.String,
			KeyIndex:              keyIndexValue,
			APIKey:                matched.Key,
			Status:                status.String,
			NextProbeAt:           nextProbeAt.String,
			StateUpdatedAt:        stateUpdatedAt.String,
			AccountConfigRevision: configRevision.Int64,
			ProbeClaimToken:       probeClaimToken.String,
			ProbeClaimedUntil:     probeClaimedUntil.String,
			RecoveryStartedAt:     recoveryStartedAt.String,
			LastErrorCode:         lastErrorCode.String,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return s.claimProbeCandidates(ctx, scanned, limit, now)
}

func nowText(value string) string { return value }

// claimProbeCandidates 等价 claimAccountApiKeyRuntimeProbeCandidates：逐条 CAS
// 写入 claim token/租约，竞争失败的条目丢弃。
func (s *Store) claimProbeCandidates(ctx context.Context, candidates []accountquality.CooldownProbeCandidate, limit int, now string) ([]accountquality.CooldownProbeCandidate, error) {
	claimedUntilTime, err := time.Parse(time.RFC3339Nano, now)
	if err != nil {
		return nil, err
	}
	claimedUntil := claimedUntilTime.Add(probeClaimLeaseSeconds).UTC().Format(rfc3339Milli)
	claimed := make([]accountquality.CooldownProbeCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if len(claimed) >= limit {
			break
		}
		token := "account_api_key_probe_claim_" + randomToken(12)
		query := fmt.Sprintf(`
      UPDATE %s
      SET probe_claim_token = ?, probe_claimed_until = ?
      WHERE account_id = ?
        AND key_fingerprint = ?
        AND status = ?
        AND next_probe_at = ?
        AND (probe_claimed_until IS NULL OR probe_claimed_until <= ?)
    `, s.table("account_api_key_runtime_states"))
		result, err := s.db.ExecContext(ctx, s.bind(query),
			token, claimedUntil,
			candidate.AccountID, candidate.KeyFingerprint, candidate.Status, candidate.NextProbeAt, now)
		if err != nil {
			return nil, err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return nil, err
		}
		if changed != 1 {
			continue
		}
		candidate.ProbeClaimToken = token
		candidate.ProbeClaimedUntil = claimedUntil
		claimed = append(claimed, candidate)
	}
	return claimed, nil
}

func randomToken(length int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	buffer := make([]byte, length)
	for index := range buffer {
		buffer[index] = alphabet[rand.Intn(len(alphabet))]
	}
	return string(buffer)
}

// ReleaseProbeClaim 释放本进程此前 claim 的冷却复测租约（T207 C6）：
// compare-delete——只有 probe_claim_token 仍为本进程 claim 写入值时清空
// token 与租约，已被其他进程重新 claim（token 不匹配）或行已变化时不命中，
// 返回是否命中本进程的 claim。冷却复测的异常路径（探针调用异常、无诊断
// 结果）在返回前调用，避免本次空跑占住 probeClaimLeaseSeconds（600s）租约
// 期间该 Key 无法被任何进程复测；正常路径的 RecordKeySuccess/RecordKeyFailure/
// DeferKeyProbe 写入时已顺带清空 claim，不需要本方法。
func (s *Store) ReleaseProbeClaim(ctx context.Context, accountID string, keyFingerprint string, claimToken string) (bool, error) {
	if strings.TrimSpace(accountID) == "" || strings.TrimSpace(keyFingerprint) == "" || strings.TrimSpace(claimToken) == "" {
		return false, errors.New("probe claim 释放参数无效")
	}
	query := fmt.Sprintf(`
    UPDATE %s
    SET probe_claim_token = NULL, probe_claimed_until = NULL
    WHERE account_id = ?
      AND key_fingerprint = ?
      AND probe_claim_token = ?
  `, s.table("account_api_key_runtime_states"))
	result, err := s.db.ExecContext(ctx, s.bind(query), accountID, keyFingerprint, claimToken)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return changed == 1, nil
}

// RecordKeySuccess 实现 accountquality.CooldownMutation（record_account_api_key_success）。
func (s *Store) RecordKeySuccess(ctx context.Context, input accountquality.KeySuccessInput) (accountquality.KeyMutationResult, error) {
	if input.Expected.Status == "error" {
		return changedFalse("manual_restore_required"), nil
	}
	target, fence, err := s.resolveTarget(ctx, input.AccountID, input.KeyFingerprint, input.KeyIndex, input.Expected)
	if err != nil {
		return accountquality.KeyMutationResult{}, err
	}
	if target == nil {
		return changedFalse("not_api_key_pool_account"), nil
	}
	// fence.invalidReason 非空时 resolveTarget 必已返回 nil target，上方分支已覆盖，
	// 单独检查不可达（w12h 授权删除）。
	now := s.now().UTC().Format(rfc3339Milli)
	observedAt := normalizeObservedAt(input.ObservedAt, now)
	if fence.provided {
		query := fmt.Sprintf(`
      UPDATE %s
      SET system_account_id = ?, key_index = ?, status = 'active',
          consecutive_failures = 0, success_count = success_count + 1,
          cooldown_until = NULL, next_probe_at = NULL, probe_backoff_seconds = 0,
          recovery_started_at = NULL,
          last_attempt_at = ?, last_success_at = ?,
          last_error_code = NULL, last_error_message = NULL, last_trace_id = NULL,
          probe_claim_token = NULL, probe_claimed_until = NULL,
          updated_at = ?
      WHERE account_id = ? AND key_fingerprint = ?
        AND status NOT IN ('disabled', 'error')
        AND (last_attempt_at IS NULL OR last_attempt_at <= ?)%s%s
    `, s.table("account_api_key_runtime_states"), fence.sql, s.configFenceSQL(input.Expected.AccountConfigRevision))
		params := []any{
			target.systemAccountID, target.keyIndex, observedAt, observedAt, now,
			target.accountID, target.keyFingerprint, observedAt,
		}
		params = append(params, fence.params...)
		params = append(params, s.configFenceParams(input.Expected.AccountConfigRevision)...)
		result, err := s.db.ExecContext(ctx, s.bind(query), params...)
		if err != nil {
			return accountquality.KeyMutationResult{}, err
		}
		return s.keyMutationResultWithDirty(ctx, result, target.accountID, fence.provided)
	}
	query := fmt.Sprintf(`
    INSERT INTO %s (
      id, system_account_id, account_id, key_fingerprint, key_index,
      status, failure_count, consecutive_failures, success_count,
      cooldown_until, next_probe_at, probe_backoff_seconds, recovery_started_at,
      last_attempt_at, last_success_at, last_error_code, last_error_message,
      last_trace_id, created_at, updated_at
    )
    VALUES (?, ?, ?, ?, ?, 'active', 0, 0, 1, NULL, NULL, 0, NULL, ?, ?, NULL, NULL, NULL, ?, ?)
    ON CONFLICT(account_id, key_fingerprint) DO UPDATE SET
      system_account_id = excluded.system_account_id,
      key_index = excluded.key_index,
      status = 'active',
      consecutive_failures = 0,
      success_count = account_api_key_runtime_states.success_count + 1,
      cooldown_until = NULL,
      next_probe_at = NULL,
      probe_backoff_seconds = 0,
      recovery_started_at = NULL,
      last_attempt_at = excluded.last_attempt_at,
      last_success_at = excluded.last_success_at,
      last_error_code = NULL,
      last_error_message = NULL,
      last_trace_id = NULL,
      probe_claim_token = NULL,
      probe_claimed_until = NULL,
      updated_at = excluded.updated_at
    WHERE account_api_key_runtime_states.status NOT IN ('disabled', 'error')
      AND (account_api_key_runtime_states.last_attempt_at IS NULL OR account_api_key_runtime_states.last_attempt_at <= excluded.last_attempt_at)
  `, s.table("account_api_key_runtime_states"))
	result, err := s.db.ExecContext(ctx, s.bind(query),
		"account_api_key_runtime_state_"+randomToken(16), target.systemAccountID, target.accountID, target.keyFingerprint, target.keyIndex,
		observedAt, observedAt, now, now)
	if err != nil {
		return accountquality.KeyMutationResult{}, err
	}
	return s.keyMutationResultWithDirty(ctx, result, target.accountID, fence.provided)
}

// RecordKeyFailure 实现 accountquality.CooldownMutation（record_account_api_key_failure）。
func (s *Store) RecordKeyFailure(ctx context.Context, input accountquality.KeyFailureInput) (accountquality.KeyMutationResult, error) {
	// error 是人工恢复终态（与 RecordKeySuccess 同口径）：失败观察不得把
	// 人工置 error 的 Key 改写回 rate_limited/temporary_unavailable。
	if input.Expected.Status == "error" {
		return changedFalse("manual_restore_required"), nil
	}
	target, fence, err := s.resolveTarget(ctx, input.AccountID, input.KeyFingerprint, input.KeyIndex, input.Expected)
	if err != nil {
		return accountquality.KeyMutationResult{}, err
	}
	if target == nil {
		return changedFalse("not_api_key_pool_account"), nil
	}
	// fence.invalidReason 非空时 resolveTarget 必已返回 nil target，上方分支已覆盖，
	// 单独检查不可达（w12h 授权删除）。
	existing, err := s.loadRuntimeRow(ctx, target.accountID, target.keyFingerprint)
	if err != nil {
		return accountquality.KeyMutationResult{}, err
	}
	if existing != nil && existing.status == "disabled" {
		return changedFalse("key_disabled"), nil
	}
	if existing != nil && existing.status == "error" {
		return changedFalse("manual_restore_required"), nil
	}
	if fence.provided && existing == nil {
		return changedFalse("stale_probe_state"), nil
	}
	now := s.now().UTC().Format(rfc3339Milli)
	observedAt := normalizeObservedAt(input.ObservedAt, now)
	// 首次失败的 Key 还没有 runtime 行（existing == nil），回退从 0 开始的
	// backoff，不能直接解引用。
	previousBackoff := 0
	if existing != nil {
		previousBackoff = existing.backoffSeconds()
	}
	nextBackoff := nextProbeBackoffSeconds(previousBackoff)
	status := normalizeFailureStatus(input.Status)
	cooldownUntil := strings.TrimSpace(input.CooldownUntil)
	nextProbeAt := passiveProbeRetryAt(nextBackoff, s.now)
	if cooldownUntil != "" && status == "rate_limited" {
		nextProbeAt = passiveProbeNotBeforeAt(cooldownUntil, s.now)
	}
	persistedCooldownUntil := cooldownUntil
	if persistedCooldownUntil == "" {
		persistedCooldownUntil = nextProbeAt
	}
	errorCode := input.ErrorCode
	if errorCode == "" {
		switch input.QuotaRecoveryMode {
		case "explicit_reset":
			errorCode = accountquality.QuotaRecoveryExplicitErrorCode
		case "generic":
			errorCode = accountquality.QuotaRecoveryGenericErrorCode
		default:
			errorCode = fmt.Sprintf("http_%d", input.StatusCode)
		}
	}
	errorMessage := sanitizeRuntimeMessage(firstNonEmptyStr(input.ErrorMessage, fmt.Sprintf("上游返回 HTTP %d", input.StatusCode)))
	recoveryStartedAt := quotaRecoveryStartedAt(input.QuotaRecoveryMode, existing, observedAt, input.BreakQuotaRecoveryWindow)

	// PG 唯一形态：cooldown_until 为 text 列，比较两侧显式 ::timestamptz。
	genericGuard := `
      AND NOT (
        ? = 'generic'
        AND last_error_code IN (?, ?)
        AND cooldown_until IS NOT NULL
        AND cooldown_until::timestamptz > ?::timestamptz
      )`
	genericParams := []any{input.QuotaRecoveryMode, accountquality.QuotaRecoveryExplicitErrorCode, accountquality.QuotaRecoveryGenericErrorCode, observedAt}
	recoverySQL := "COALESCE(recovery_started_at, ?)"
	recoveryParams := []any{now}
	switch {
	case input.BreakQuotaRecoveryWindow:
		recoverySQL = "?"
		recoveryParams = []any{recoveryStartedAt}
	case input.QuotaRecoveryMode != "":
		recoverySQL = "?"
		recoveryParams = []any{recoveryStartedAt}
	}

	if existing != nil {
		query := fmt.Sprintf(`
      UPDATE %s
      SET system_account_id = ?, key_index = ?, status = ?,
          failure_count = failure_count + 1, consecutive_failures = consecutive_failures + 1,
          cooldown_until = ?, next_probe_at = ?, probe_backoff_seconds = ?,
          recovery_started_at = %s,
          last_attempt_at = ?, last_failure_at = ?, last_error_code = ?, last_error_message = ?, last_trace_id = ?,
          probe_claim_token = NULL, probe_claimed_until = NULL,
          updated_at = ?
      WHERE account_id = ? AND key_fingerprint = ?
        AND status NOT IN ('disabled', 'error')
        AND (last_attempt_at IS NULL OR last_attempt_at < ?)%s%s%s
    `, s.table("account_api_key_runtime_states"), recoverySQL, genericGuard, fence.sql, s.configFenceSQL(input.Expected.AccountConfigRevision))
		params := []any{
			target.systemAccountID, target.keyIndex, status,
			persistedCooldownUntil, nextProbeAt, nextBackoff,
		}
		params = append(params, recoveryParams...)
		params = append(params,
			observedAt, observedAt, errorCode, errorMessage, normalizeTraceID(input.TraceID), now,
			target.accountID, target.keyFingerprint, observedAt)
		params = append(params, genericParams...)
		params = append(params, fence.params...)
		params = append(params, s.configFenceParams(input.Expected.AccountConfigRevision)...)
		result, err := s.db.ExecContext(ctx, s.bind(query), params...)
		if err != nil {
			return accountquality.KeyMutationResult{}, err
		}
		return s.keyMutationResultWithDirty(ctx, result, target.accountID, true)
	}
	// 插入臂同样需要冲突守卫：读后并发插入的 error/disabled 行不得被失败
	// 观察改写。冲突分支的恢复窗口语义与上方 UPDATE 臂一致（非配额模式沿用
	// 既有 recovery_started_at，配额模式/破窗写本次计算值）。
	conflictRecoverySQL := "excluded.recovery_started_at"
	if input.QuotaRecoveryMode == "" && !input.BreakQuotaRecoveryWindow {
		conflictRecoverySQL = "COALESCE(account_api_key_runtime_states.recovery_started_at, excluded.recovery_started_at)"
	}
	conflictGenericGuard := `
      AND NOT (
        ? = 'generic'
        AND account_api_key_runtime_states.last_error_code IN (?, ?)
        AND account_api_key_runtime_states.cooldown_until IS NOT NULL
        AND account_api_key_runtime_states.cooldown_until::timestamptz > ?::timestamptz
      )`
	query := fmt.Sprintf(`
    INSERT INTO %s (
      id, system_account_id, account_id, key_fingerprint, key_index,
      status, failure_count, consecutive_failures, success_count,
      cooldown_until, next_probe_at, probe_backoff_seconds, recovery_started_at,
      last_attempt_at, last_failure_at, last_error_code, last_error_message,
      last_trace_id, created_at, updated_at
    )
    VALUES (?, ?, ?, ?, ?, ?, 1, 1, 0, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
    ON CONFLICT(account_id, key_fingerprint) DO UPDATE SET
      system_account_id = excluded.system_account_id,
      key_index = excluded.key_index,
      status = excluded.status,
      failure_count = account_api_key_runtime_states.failure_count + 1,
      consecutive_failures = account_api_key_runtime_states.consecutive_failures + 1,
      cooldown_until = excluded.cooldown_until,
      next_probe_at = excluded.next_probe_at,
      probe_backoff_seconds = excluded.probe_backoff_seconds,
      recovery_started_at = %s,
      last_attempt_at = excluded.last_attempt_at,
      last_failure_at = excluded.last_failure_at,
      last_error_code = excluded.last_error_code,
      last_error_message = excluded.last_error_message,
      last_trace_id = excluded.last_trace_id,
      probe_claim_token = NULL,
      probe_claimed_until = NULL,
      updated_at = excluded.updated_at
    WHERE account_api_key_runtime_states.status NOT IN ('disabled', 'error')
      AND (account_api_key_runtime_states.last_attempt_at IS NULL OR account_api_key_runtime_states.last_attempt_at < excluded.last_attempt_at)%s
  `, s.table("account_api_key_runtime_states"), conflictRecoverySQL, conflictGenericGuard)
	params := []any{
		"account_api_key_runtime_state_" + randomToken(16), target.systemAccountID, target.accountID, target.keyFingerprint, target.keyIndex,
		status, persistedCooldownUntil, nextProbeAt, nextBackoff, recoveryStartedAt,
		observedAt, observedAt, errorCode, errorMessage, normalizeTraceID(input.TraceID), now, now,
	}
	params = append(params, genericParams...)
	result, err := s.db.ExecContext(ctx, s.bind(query), params...)
	if err != nil {
		return accountquality.KeyMutationResult{}, err
	}
	return s.keyMutationResultWithDirty(ctx, result, target.accountID, false)
}

// DeferKeyProbe 实现 accountquality.CooldownMutation（defer_account_api_key_probe）。
func (s *Store) DeferKeyProbe(ctx context.Context, input accountquality.KeyDeferInput) (accountquality.KeyMutationResult, error) {
	target, fence, err := s.resolveTarget(ctx, input.AccountID, input.KeyFingerprint, input.KeyIndex, input.Expected)
	if err != nil {
		return accountquality.KeyMutationResult{}, err
	}
	if target == nil {
		return changedFalse("not_api_key_pool_account"), nil
	}
	if strings.TrimSpace(input.Expected.NextProbeAt) == "" {
		return changedFalse("missing_expected_probe_at"), nil
	}
	// fence.invalidReason 非空时 resolveTarget 必已返回 nil target，上方分支已覆盖，
	// 单独检查不可达（w12h 授权删除）。
	now := s.now().UTC().Format(rfc3339Milli)
	observedAt := normalizeObservedAt(input.ObservedAt, now)
	nextProbeAt := passiveProbeRetryAt(normalizeProbeDeferSeconds(input.DelaySeconds), s.now)
	recoverySQL := "recovery_started_at"
	if input.BreakQuotaRecoveryWindow {
		recoverySQL = "NULL"
	}
	query := fmt.Sprintf(`
    UPDATE %s
    SET next_probe_at = ?, last_attempt_at = ?,
        probe_claim_token = NULL, probe_claimed_until = NULL,
        recovery_started_at = %s,
        updated_at = ?
    WHERE account_id = ? AND key_fingerprint = ?
      AND (last_attempt_at IS NULL OR last_attempt_at <= ?)%s%s
  `, s.table("account_api_key_runtime_states"), recoverySQL, fence.sql, s.configFenceSQL(input.Expected.AccountConfigRevision))
	params := []any{nextProbeAt, observedAt, now, target.accountID, target.keyFingerprint, observedAt}
	params = append(params, fence.params...)
	params = append(params, s.configFenceParams(input.Expected.AccountConfigRevision)...)
	result, err := s.db.ExecContext(ctx, s.bind(query), params...)
	if err != nil {
		return accountquality.KeyMutationResult{}, err
	}
	return rowsToResult(result, true)
}

// ---- 共享辅助 ----

type runtimeTarget struct {
	systemAccountID string
	accountID       string
	keyFingerprint  string
	keyIndex        int
}

type probeFence struct {
	provided      bool
	sql           string
	params        []any
	invalidReason string
}

// resolveTarget 等价 accountApiKeyRuntimeTarget + expectedProbeStateFence 的
// 输入校验：账户必须是池隔离 api_key 账户，且指纹仍在当前凭据池内
// （Node 经 account.selectedApiKeyFingerprint 传入，Go 显式传参）。
func (s *Store) resolveTarget(ctx context.Context, accountID, keyFingerprint string, keyIndex int, expected accountquality.KeyMutationExpected) (*runtimeTarget, probeFence, error) {
	fence := probeFence{}
	if expected.Status != "" {
		fence.provided = true
		fence.sql += "\n      AND status = ?"
		fence.params = append(fence.params, expected.Status)
	}
	if expected.NextProbeAt != "" {
		normalized, err := canonicalInstant(expected.NextProbeAt)
		if err != nil {
			fence.provided = true
			fence.invalidReason = "invalid_expected_probe_at"
			return nil, fence, nil
		}
		fence.provided = true
		fence.sql += "\n      AND next_probe_at = ?"
		fence.params = append(fence.params, normalized)
	}
	if expected.StateUpdatedAt != "" {
		normalized, err := canonicalInstant(expected.StateUpdatedAt)
		if err != nil {
			fence.provided = true
			fence.invalidReason = "invalid_expected_state_updated_at"
			return nil, fence, nil
		}
		fence.provided = true
		fence.sql += "\n      AND updated_at = ?"
		fence.params = append(fence.params, normalized)
	}
	if expected.ProbeClaimToken != "" {
		fence.provided = true
		fence.sql += "\n      AND probe_claim_token = ?"
		fence.params = append(fence.params, expected.ProbeClaimToken)
	}
	if expected.AccountConfigRevision < 0 || (expected.AccountConfigRevision > 0 && expected.AccountConfigRevision < 1) {
		fence.provided = true
		fence.invalidReason = "invalid_expected_account_config_revision"
		return nil, fence, nil
	}
	if expected.AccountConfigRevision >= 1 {
		fence.provided = true
	}
	trimmedFingerprint := strings.TrimSpace(keyFingerprint)
	if trimmedFingerprint == "" {
		return nil, fence, nil
	}
	row, err := s.LoadAccountForGroupFull(ctx, accountID)
	if err != nil {
		return nil, fence, err
	}
	if row == nil || row.Type != "api_key" || len(row.APIKeyEntries) < 2 {
		return nil, fence, nil
	}
	foundIndex := -1
	for _, entry := range row.APIKeyEntries {
		if entry.Fingerprint == trimmedFingerprint {
			foundIndex = entry.Index
			break
		}
	}
	if foundIndex < 0 {
		return nil, fence, nil
	}
	resolvedIndex := foundIndex
	if keyIndex >= 0 && row.Type == "api_key" {
		// Node：Number.isInteger(selectedApiKeyIndex) ? selectedApiKeyIndex : 0。
		resolvedIndex = keyIndex
	}
	return &runtimeTarget{
		systemAccountID: row.AccountOwnerSystemAccountID,
		accountID:       row.ID,
		keyFingerprint:  trimmedFingerprint,
		keyIndex:        resolvedIndex,
	}, fence, nil
}

func (s *Store) configFenceSQL(configRevision int64) string {
	if configRevision < 1 {
		return ""
	}
	return fmt.Sprintf(`
      AND EXISTS (
        SELECT 1
        FROM %s probe_account
        WHERE probe_account.id = account_id
          AND probe_account.deleted_at IS NULL
          AND probe_account.config_revision = ?
      )`, s.table("accounts"))
}

func (s *Store) configFenceParams(configRevision int64) []any {
	if configRevision < 1 {
		return nil
	}
	return []any{configRevision}
}

type runtimeRow struct {
	status            string
	recoveryStartedAt string
	lastErrorCode     string
	backoffSecondsVal int
}

func (r *runtimeRow) backoffSeconds() int { return r.backoffSecondsVal }

func (s *Store) loadRuntimeRow(ctx context.Context, accountID, keyFingerprint string) (*runtimeRow, error) {
	query := fmt.Sprintf(`
    SELECT status, recovery_started_at, last_error_code, probe_backoff_seconds
    FROM %s WHERE account_id = ? AND key_fingerprint = ? LIMIT 1
  `, s.table("account_api_key_runtime_states"))
	var (
		status            sql.NullString
		recoveryStartedAt sql.NullString
		lastErrorCode     sql.NullString
		probeBackoff      sql.NullInt64
	)
	if err := s.db.QueryRowContext(ctx, s.bind(query), accountID, keyFingerprint).
		Scan(&status, &recoveryStartedAt, &lastErrorCode, &probeBackoff); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &runtimeRow{
		status:            status.String,
		recoveryStartedAt: recoveryStartedAt.String,
		lastErrorCode:     lastErrorCode.String,
		backoffSecondsVal: int(probeBackoff.Int64),
	}, nil
}

func rowsToResult(result sql.Result, fenceProvided bool) (accountquality.KeyMutationResult, error) {
	changed, err := result.RowsAffected()
	if err != nil {
		return accountquality.KeyMutationResult{}, err
	}
	if changed > 0 {
		return accountquality.KeyMutationResult{Changed: true}, nil
	}
	if fenceProvided {
		return changedFalse("stale_probe_state"), nil
	}
	return accountquality.KeyMutationResult{Changed: false}, nil
}

func changedFalse(reason string) accountquality.KeyMutationResult {
	return accountquality.KeyMutationResult{Changed: false}
}

func normalizeObservedAt(value, fallback string) string {
	observedMS, err := instantMS(value)
	if err != nil {
		return fallback
	}
	// fallback 恒为 rfc3339Milli 格式化产物，解析必成功（守卫不可达，w12h 授权删除）。
	fallbackMS, _ := instantMS(fallback)
	if observedMS < fallbackMS {
		return formatMillis(observedMS)
	}
	return fallback
}

func formatMillis(ms int64) string {
	return time.UnixMilli(ms).UTC().Format(rfc3339Milli)
}

func canonicalInstant(value string) (string, error) {
	parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(value))
	if err != nil {
		return "", err
	}
	return parsed.UTC().Format(rfc3339Milli), nil
}

func normalizeFailureStatus(status string) string {
	if status == "rate_limited" || status == "error" {
		return status
	}
	return "temporary_unavailable"
}

func nextProbeBackoffSeconds(previous int) int {
	if previous > 0 {
		return int(math.Min(maxProbeBackoffSeconds, float64(previous*2)))
	}
	return initialProbeBackoffSeconds
}

func normalizeProbeDeferSeconds(value int) int {
	if value < initialProbeBackoffSeconds {
		return initialProbeBackoffSeconds
	}
	if value > maxProbeBackoffSeconds {
		return maxProbeBackoffSeconds
	}
	return value
}

// passiveJitterWindowMS 等价 passiveScheduleJitterWindowMs。
// 实现收敛到 shared/platform/schedulejitter（全输入域等价，含 interval<1
// 钳制与 ms 整除语义）。
func passiveJitterWindowMS(intervalMS int64) int64 {
	return int64(schedulejitter.Window(time.Duration(intervalMS)*time.Millisecond) / time.Millisecond)
}

// newUUIDv4 生成 UUIDv4 形状的随机串（与 gateway chain_error_policy_effects
// 的 cooldown generation 同构，Node randomUUID 的最小投影）。
func newUUIDv4() string {
	var bytes [16]byte
	if _, err := crand.Read(bytes[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	bytes[6] = (bytes[6] & 0x0f) | 0x40
	bytes[8] = (bytes[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", bytes[0:4], bytes[4:6], bytes[6:8], bytes[8:10], bytes[10:16])
}

// passiveScheduleDelayMS 等价 passiveScheduleDelayMs（对称抖动，零偏移取 1）。
func passiveScheduleDelayMS(intervalMS int64) int64 {
	windowMS := passiveJitterWindowMS(intervalMS)
	offset := int64(0)
	if windowMS > 0 {
		unit := rand.Float64()
		offset = int64(math.Min(float64(windowMS), math.Floor(unit*float64(windowMS*2+1))-float64(windowMS)))
		if offset == 0 {
			offset = 1
		}
	}
	delay := intervalMS + offset
	if delay < 1 {
		delay = 1
	}
	return delay
}

// passiveProbeRetryAt 等价 passiveProbeRetryAt。
func passiveProbeRetryAt(delaySeconds int, now func() time.Time) string {
	intervalMS := int64(normalizeProbeDeferSeconds(delaySeconds)) * 1000
	return now().Add(time.Duration(passiveScheduleDelayMS(intervalMS)) * time.Millisecond).UTC().Format(rfc3339Milli)
}

// passiveProbeNotBeforeAt 等价 passiveProbeNotBeforeAt。
func passiveProbeNotBeforeAt(deadlineAt string, now func() time.Time) string {
	nowTime := now()
	deadlineMS, err := instantMS(deadlineAt)
	if err != nil {
		return deadlineAt
	}
	nowMS := nowTime.UnixMilli()
	if deadlineMS <= nowMS {
		return formatMillis(deadlineMS)
	}
	intervalMS := deadlineMS - nowMS
	windowMS := passiveJitterWindowMS(intervalMS)
	offset := int64(0)
	if windowMS > 0 {
		unit := rand.Float64()
		offset = int64(math.Min(float64(windowMS), math.Floor(unit*float64(windowMS*2+1))-float64(windowMS)))
		if offset == 0 {
			offset = 1
		}
	}
	absOffset := offset
	if absOffset < 0 {
		absOffset = -absOffset
	}
	return formatMillis(nowMS + intervalMS + absOffset)
}

func quotaRecoveryStartedAt(mode string, existing *runtimeRow, observedAt string, breakWindow bool) any {
	if breakWindow {
		return nil
	}
	if mode == "explicit_reset" {
		return nil
	}
	if mode == "generic" {
		previousMode := ""
		if existing != nil {
			previousMode = quotaModeFromErrorCode(existing.lastErrorCode)
		}
		if existing != nil && previousMode == "generic" && (existing.status == "rate_limited" || existing.status == "error") {
			if existing.recoveryStartedAt != "" {
				return existing.recoveryStartedAt
			}
			return observedAt
		}
		return observedAt
	}
	if existing != nil && existing.recoveryStartedAt != "" {
		return existing.recoveryStartedAt
	}
	return observedAt
}

func quotaModeFromErrorCode(errorCode string) string {
	switch errorCode {
	case accountquality.QuotaRecoveryExplicitErrorCode:
		return "explicit_reset"
	case accountquality.QuotaRecoveryGenericErrorCode:
		return "generic"
	default:
		return ""
	}
}

func sanitizeRuntimeMessage(value string) string {
	collapsed := strings.Join(strings.Fields(value), " ")
	collapsed = strings.TrimSpace(collapsed)
	if len(collapsed) > 1000 {
		runes := []rune(collapsed)
		collapsed = string(runes[:1000])
	}
	if collapsed == "" {
		return "上游请求失败"
	}
	return collapsed
}

func normalizeTraceID(value string) any {
	text := strings.TrimSpace(value)
	if text == "" {
		return nil
	}
	if len(text) > 200 {
		return text[:200]
	}
	return text
}

func firstNonEmptyStr(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
