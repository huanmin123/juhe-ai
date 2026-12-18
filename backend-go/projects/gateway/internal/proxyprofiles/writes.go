package proxyprofiles

// Write half of the proxy family: create, management patch (updated_at CAS +
// connection-change test reset + D1 poolIds differential membership writes)
// and guarded delete. Node createProxyAsync / patchProxyForManagementAsync /
// deleteProxyForManagementAsync with the 2026-12-18 代理池关系反转 additions.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/apikeys"
)

const (
	// proxyRevisionLayout is the microsecond revision text shared with
	// revisionSelectExpression (to_char US readback).
	proxyRevisionLayout = "2006-01-02T15:04:05.000000Z"
	// proxyPoolMemberLimit is the D1 per-pool member cap (≤50).
	proxyPoolMemberLimit = 50
	// proxyMemberPriorityTempOffset is the two-phase priority normalization
	// offset (mirrors proxypools priorityTempOffset; avoids transient
	// UNIQUE(pool_id, priority) conflicts).
	proxyMemberPriorityTempOffset = 10000
	// maxProxyPatchLockRetries bounds the rare pool-membership lock refresh
	// retry loop (see patchOnce).
	maxProxyPatchLockRetries = 5
)

// proxyInput carries the parsed create/patch body (strict field set).
type proxyInput struct {
	Name              *string
	Description       *string // nil = absent; pointer-to-"" cleared to NULL upstream
	HasDescription    bool
	Type              *string
	Host              *string
	Port              *int
	Username          *string
	HasUsername       bool
	Password          *string
	HasPassword       bool
	Enabled           *bool
	PoolIDs           []string
	HasPoolIDs        bool
	ExpectedUpdatedAt string
	// poolIDsInvalid marks a route-layer poolIds shape rejection so the
	// handler can emit the coded 400 (D1).
	poolIDsInvalid bool
}

// normalize validates the shared field normalizers (Node zod schema plus the
// repository normalizers). The route layer maps typed failures onto 400.
func (input *proxyInput) normalize() error {
	if input.Name != nil {
		name := strings.TrimSpace(*input.Name)
		if name == "" {
			return ErrNameRequired
		}
		input.Name = &name
	}
	if input.HasDescription {
		if input.Description != nil {
			text := strings.TrimSpace(*input.Description)
			if len([]rune(text)) > 200 {
				// Node zod: max(200) -> schema 400 代理参数无效 (route renders
				// a generic message); surfaced here as a typed error.
				return ErrDescriptionInvalid
			}
			input.Description = &text
		}
	}
	if input.Type != nil {
		switch *input.Type {
		case "http", "https", "socks5", "socks5h":
		default:
			return ErrTypeInvalid
		}
	}
	if input.Host != nil {
		host := strings.TrimSpace(*input.Host)
		if host == "" {
			return ErrHostRequired
		}
		input.Host = &host
	}
	if input.Port != nil && (*input.Port < 1 || *input.Port > 65535) {
		return ErrPortInvalid
	}
	if input.HasUsername && input.Username != nil {
		text := strings.TrimSpace(*input.Username)
		input.Username = &text
	}
	if input.HasPassword {
		if input.Password == nil {
			return ErrPasswordString
		}
		if strings.TrimSpace(*input.Password) == "" {
			return ErrPasswordRequired
		}
	}
	return nil
}

// normalizePoolIDList trims/rejects blank and duplicate ids (D1: duplicate id
// 归入非法 poolIds). An empty slice is a valid target set (clear all on PATCH).
func normalizePoolIDList(ids []string) ([]string, error) {
	if len(ids) == 0 {
		return []string{}, nil
	}
	out := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			return nil, &PoolMemberInvalidError{}
		}
		seen[id] = true
		out = append(out, id)
	}
	return out, nil
}

// encryptPassword seals the password with the Node-compatible AES-GCM
// envelope (proxy.repository.ts encryptJson({password})).
func (s *Store) encryptPassword(password string) (string, error) {
	return apikeys.EncryptJSON(s.secret, map[string]string{"password": password})
}

// Create mirrors createProxyAsync plus D1 poolIds: one transaction locks the
// target pools in id order (also validating existence), inserts the profile,
// appends member rows (weight=1/enabled=true/priority=max+1, empty pool=0)
// and touches the pools' updated_at. Duplicate names surface as 409.
func (s *Store) Create(ctx context.Context, input proxyInput, systemAccountID string) (ProfileSummary, error) {
	poolIDs, err := normalizePoolIDList(input.PoolIDs)
	if err != nil {
		return ProfileSummary{}, err
	}
	profile := ProfileSummary{
		ID:         s.newID("proxy"),
		Name:       derefOrEmpty(input.Name),
		Type:       derefOrEmpty(input.Type),
		Host:       derefOrEmpty(input.Host),
		Port:       derefInt(input.Port),
		Username:   input.Username,
		Enabled:    input.Enabled == nil || *input.Enabled,
		TestStatus: testStatusUnknown,
		Pools:      []PoolSummary{},
	}
	if input.HasDescription && input.Description != nil {
		description := *input.Description
		profile.Description = &description
	}
	now := s.now().UTC().Format(proxyRevisionLayout)
	profile.UpdatedAt = now
	var passwordEncrypted any
	if input.HasPassword && input.Password != nil {
		sealed, err := s.encryptPassword(*input.Password)
		if err != nil {
			return ProfileSummary{}, err
		}
		passwordEncrypted = sealed
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProfileSummary{}, err
	}
	defer tx.Rollback()
	var memberStats map[string]poolMemberStats
	if len(poolIDs) > 0 {
		locked, err := s.lockPools(ctx, tx, poolIDs)
		if err != nil {
			return ProfileSummary{}, err
		}
		for _, poolID := range poolIDs {
			if !locked[poolID] {
				return ProfileSummary{}, &PoolNotFoundError{}
			}
		}
		memberStats, err = s.loadPoolMemberStats(ctx, tx, poolIDs)
		if err != nil {
			return ProfileSummary{}, err
		}
		for _, poolID := range poolIDs {
			if statsFor(memberStats, poolID).count+1 > proxyPoolMemberLimit {
				return ProfileSummary{}, &PoolMemberLimitError{}
			}
		}
	}
	query := `
		INSERT INTO ` + s.table("proxy_profiles") + ` (id, system_account_id, name, description, type, host, port, username, password_encrypted, enabled, test_status, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	var enabledValue any = s.enabledDBValue(profile.Enabled)
	_, err = tx.ExecContext(ctx, s.bind(query),
		profile.ID, systemAccountID, profile.Name, nullIfEmpty(profile.Description), profile.Type, profile.Host,
		profile.Port, nullIfEmpty(profile.Username), passwordEncrypted, enabledValue, profile.TestStatus, now, now)
	if err != nil {
		if isProxyNameDuplicate(err) {
			return ProfileSummary{}, &DuplicateNameError{Name: profile.Name}
		}
		return ProfileSummary{}, err
	}
	if len(poolIDs) > 0 {
		for _, poolID := range poolIDs {
			priority := statsFor(memberStats, poolID).maxPriority + 1
			if err := s.insertPoolMember(ctx, tx, poolID, profile.ID, priority, now); err != nil {
				return ProfileSummary{}, err
			}
		}
		if err := s.touchPools(ctx, tx, poolIDs, now); err != nil {
			return ProfileSummary{}, err
		}
	}
	pools, err := s.loadProfilePools(ctx, tx, profile.ID)
	if err != nil {
		return ProfileSummary{}, err
	}
	profile.Pools = pools
	if err := tx.Commit(); err != nil {
		return ProfileSummary{}, err
	}
	// 代理池设计 §10.2 / D1：档案写入提交后补 gateway runtime 失效；触碰池
	// 时同时发布 pool 失效。
	s.notifyRuntimeUpdated()
	if len(poolIDs) > 0 {
		s.notifyPoolRuntimeUpdated()
	}
	return profile, nil
}

// patchOutcome mirrors ProxyProfileManagementPatchOutcome.
type patchOutcome struct {
	Mutation        ProfileMutationResult
	Name            string
	Before          map[string]any
	After           map[string]any
	PasswordChanged bool
	// RuntimeChanged mirrors plan.runtimeChanged: any change that affects the
	// gateway runtime proxy cache (connection fields, password, enabled or
	// pool membership).
	RuntimeChanged bool
}

// ProfileMutationResult mirrors ProxyProfileMutationResult. D1: every PATCH
// response (changed true/false) carries pools and the latest updatedAt.
type ProfileMutationResult struct {
	ID        string         `json:"id"`
	UpdatedAt string         `json:"updatedAt"`
	Changed   bool           `json:"changed"`
	Values    map[string]any `json:"values"`
	Pools     []PoolSummary  `json:"pools"`
}

// Patch mirrors patchProxyForManagement: CAS on updated_at, empty patches are
// no-ops (changed:false), connection changes reset the test state. D1
// poolIds: layered lock order pool(id ASC) FOR UPDATE -> profile FOR UPDATE
// CAS -> member/lease writes -> touched pool updated_at GREATEST bump.
func (s *Store) Patch(ctx context.Context, id string, input proxyInput) (*patchOutcome, error) {
	poolPatchRequested := input.HasPoolIDs || len(input.PoolIDs) > 0
	var targetPoolIDs []string
	if poolPatchRequested {
		normalized, err := normalizePoolIDList(input.PoolIDs)
		if err != nil {
			return nil, err
		}
		targetPoolIDs = normalized
	}
	for attempt := 0; ; attempt++ {
		outcome, retry, err := s.patchOnce(ctx, id, input, poolPatchRequested, targetPoolIDs)
		if err != nil || !retry {
			return outcome, err
		}
		if attempt >= maxProxyPatchLockRetries {
			return nil, errors.New("代理所属代理池并发变更，请重试")
		}
	}
}

// patchOnce runs one PATCH transaction. retry=true means a membership row for
// this profile appeared in a pool outside the pre-locked set (a concurrent
// pool editor committed between the pre-read and the profile lock); rollback
// and retry so every touched pool is locked before the profile row.
func (s *Store) patchOnce(ctx context.Context, id string, input proxyInput, poolPatchRequested bool, targetPoolIDs []string) (*patchOutcome, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()

	lockedPoolIDs := map[string]bool{}
	if poolPatchRequested {
		currentPoolIDs, err := s.loadProfilePoolIDs(ctx, tx, id)
		if err != nil {
			return nil, false, err
		}
		unionSet := map[string]bool{}
		for _, poolID := range currentPoolIDs {
			unionSet[poolID] = true
		}
		for _, poolID := range targetPoolIDs {
			unionSet[poolID] = true
		}
		union := sortedPoolIDs(unionSet)
		lockedPoolIDs, err = s.lockPools(ctx, tx, union)
		if err != nil {
			return nil, false, err
		}
		for _, poolID := range targetPoolIDs {
			if !lockedPoolIDs[poolID] {
				return nil, false, &PoolNotFoundError{}
			}
		}
	}

	current, err := s.loadProfileRowQuerier(ctx, tx, id, " FOR UPDATE")
	if err != nil {
		return nil, false, err
	}
	if current == nil {
		return nil, false, nil
	}
	currentUpdatedAt := normalizeProxyRevision(current.updatedAt)
	if currentUpdatedAt != normalizeProxyRevision(input.ExpectedUpdatedAt) {
		return nil, false, ErrConflict
	}

	before := map[string]any{}
	after := map[string]any{}
	values := map[string]any{}
	assignments := []struct {
		column string
		value  any
	}{}
	connectionChanged := false
	passwordChanged := false
	name := current.name
	equals := func(currentValue, nextValue any) bool { return currentValue == nextValue }

	runtimeChanged := false
	add := func(key, column string, currentValue, nextValue any, affectsConnection bool) {
		before[key] = currentValue
		after[key] = nextValue
		if equals(currentValue, nextValue) {
			return
		}
		assignments = append(assignments, struct {
			column string
			value  any
		}{column, nextValue})
		values[key] = nextValue
		if affectsConnection {
			connectionChanged = true
			runtimeChanged = true
		}
	}
	if input.Name != nil {
		name = *input.Name
		add("name", "name", current.name, *input.Name, false)
	}
	if input.HasDescription {
		var currentDesc any
		if current.description != nil {
			currentDesc = *current.description
		}
		var nextDesc any
		if input.Description != nil {
			nextDesc = *input.Description
		}
		add("description", "description", currentDesc, nextDesc, false)
	}
	if input.Type != nil {
		add("type", "type", current.typeCode, *input.Type, true)
	}
	if input.Host != nil {
		add("host", "host", current.host, *input.Host, true)
	}
	if input.Port != nil {
		add("port", "port", current.port, *input.Port, true)
	}
	if input.HasUsername {
		var currentUsername any
		if current.username != nil {
			currentUsername = *current.username
		}
		var nextUsername any
		if input.Username != nil {
			nextUsername = *input.Username
		}
		add("username", "username", currentUsername, nextUsername, true)
	}
	if input.HasPassword {
		nextPassword := *input.Password
		currentPassword := ""
		if current.passwordEncrypted != "" {
			var decrypted struct {
				Password any `json:"password"`
			}
			if err := apikeys.DecryptJSON(s.secret, current.passwordEncrypted, &decrypted); err == nil {
				if text, ok := decrypted.Password.(string); ok {
					currentPassword = text
				}
			}
		}
		if currentPassword != "" {
			before["password"] = "[已设置]"
		} else {
			before["password"] = nil
		}
		after["password"] = "[已设置]"
		if currentPassword != nextPassword {
			sealed, err := s.encryptPassword(nextPassword)
			if err != nil {
				return nil, false, err
			}
			assignments = append(assignments, struct {
				column string
				value  any
			}{"password_encrypted", sealed})
			connectionChanged = true
			passwordChanged = true
		}
	}
	if input.Enabled != nil {
		add("enabled", "enabled", current.enabled, *input.Enabled, false)
		if current.enabled != *input.Enabled {
			// The assignment just appended carries the JSON value (bool); the
			// bound database value is dialect-shaped (Node
			// buildProxyManagementPatchPlan proxy.repository.ts:978).
			assignments[len(assignments)-1].value = s.enabledDBValue(*input.Enabled)
			// Node: enabled flips set runtimeChanged only (no test reset).
			runtimeChanged = true
		}
	}

	// D1 差量写成员：交集保留 weight/priority/enabled；新增 append 尾部；
	// 移除先删租约再删成员行并归一剩余 priority。
	poolsChanged := false
	adds := []string{}
	removes := []string{}
	beforePools := []PoolSummary{}
	if poolPatchRequested {
		currentPoolIDs, err := s.loadProfilePoolIDs(ctx, tx, id)
		if err != nil {
			return nil, false, err
		}
		for _, poolID := range currentPoolIDs {
			if !lockedPoolIDs[poolID] {
				// Concurrent pool editor attached this profile between the
				// pre-read and the profile lock; retry with the refreshed set
				// locked first.
				return nil, true, nil
			}
		}
		beforePools, err = s.loadProfilePools(ctx, tx, id)
		if err != nil {
			return nil, false, err
		}
		currentSet := map[string]bool{}
		for _, poolID := range currentPoolIDs {
			currentSet[poolID] = true
		}
		targetSet := map[string]bool{}
		for _, poolID := range targetPoolIDs {
			targetSet[poolID] = true
			if !currentSet[poolID] {
				adds = append(adds, poolID)
			}
		}
		for _, poolID := range currentPoolIDs {
			if !targetSet[poolID] {
				removes = append(removes, poolID)
			}
		}
		sort.Strings(adds)
		sort.Strings(removes)
		poolsChanged = len(adds) > 0 || len(removes) > 0
		if len(adds) > 0 {
			stats, err := s.loadPoolMemberStats(ctx, tx, adds)
			if err != nil {
				return nil, false, err
			}
			for _, poolID := range adds {
				if statsFor(stats, poolID).count+1 > proxyPoolMemberLimit {
					return nil, false, &PoolMemberLimitError{}
				}
			}
		}
		if poolsChanged {
			runtimeChanged = true
		}
	}

	if len(assignments) == 0 && !poolsChanged {
		finalPools := beforePools
		if !poolPatchRequested {
			finalPools, err = s.loadProfilePools(ctx, tx, id)
			if err != nil {
				return nil, false, err
			}
		}
		return &patchOutcome{
			Mutation: ProfileMutationResult{
				ID:        id,
				UpdatedAt: currentUpdatedAt,
				Changed:   false,
				Values:    map[string]any{},
				Pools:     finalPools,
			},
			Name:   name,
			Before: before,
			After:  after,
		}, false, nil
	}

	if connectionChanged {
		assignments = append(assignments,
			struct {
				column string
				value  any
			}{"test_status", testStatusUnknown},
			struct {
				column string
				value  any
			}{"latency_ms", nil},
			struct {
				column string
				value  any
			}{"outbound_ip", nil},
			struct {
				column string
				value  any
			}{"outbound_region", nil},
			struct {
				column string
				value  any
			}{"last_test_message", nil},
			struct {
				column string
				value  any
			}{"last_tested_at", nil},
		)
		values["testStatus"] = testStatusUnknown
		values["latencyMs"] = nil
		values["outboundIp"] = nil
		values["outboundRegion"] = nil
		values["lastTestMessage"] = nil
		values["lastTestedAt"] = nil
		// 代理池设计 §6.2：连接变更重置池健康投影，旧连接的检测结果不得
		// 继续决定新连接的分配状态；Redis 成员健康键在提交后 best-effort
		// 删除（见下方提交成功路径）。
		assignments = append(assignments,
			struct {
				column string
				value  any
			}{"pool_health_status", poolHealthResetStatus},
			struct {
				column string
				value  any
			}{"pool_health_failure_streak", poolHealthResetStreak},
			struct {
				column string
				value  any
			}{"pool_health_checked_at", nil},
		)
		values["poolHealthStatus"] = poolHealthResetStatus
		values["poolHealthFailureStreak"] = poolHealthResetStreak
		values["poolHealthCheckedAt"] = nil
	} else if input.Enabled != nil && *input.Enabled && !current.enabled {
		// 代理池设计 §6.2/§7.2：停用代理不探测；重新启用时把检测时间清空，
		// 让下一轮池健康任务立即调度（状态与 streak 保留既有检测事实）。
		assignments = append(assignments,
			struct {
				column string
				value  any
			}{"pool_health_checked_at", nil},
		)
		values["poolHealthCheckedAt"] = nil
	}

	// 微秒形态与 revisionSelectExpression 的 to_char US 读回逐字一致。
	updatedAtCandidate := s.now().UTC().Format(proxyRevisionLayout)
	if poolsChanged {
		if len(removes) > 0 {
			if err := s.removeProfileFromPools(ctx, tx, id, removes, updatedAtCandidate); err != nil {
				return nil, false, err
			}
		}
		if len(adds) > 0 {
			stats, err := s.loadPoolMemberStats(ctx, tx, adds)
			if err != nil {
				return nil, false, err
			}
			for _, poolID := range adds {
				priority := statsFor(stats, poolID).maxPriority + 1
				if err := s.insertPoolMember(ctx, tx, poolID, id, priority, updatedAtCandidate); err != nil {
					return nil, false, err
				}
			}
		}
	}
	setClauses := make([]string, 0, len(assignments)+1)
	params := make([]any, 0, len(assignments)+3)
	for _, assignment := range assignments {
		setClauses = append(setClauses, assignment.column+" = ?")
		params = append(params, assignment.value)
	}
	// Node bumps the timestamp when the same-millisecond collision occurs;
	// the PG GREATEST + timestamptz expression mirrors that exactly. 仅
	// poolIds 差量变更时 assignments 为空，仍推进 updated_at（D1）。
	setClauses = append(setClauses, "updated_at = GREATEST(updated_at + INTERVAL '1 millisecond', CAST(? AS timestamptz))")
	params = append(params, updatedAtCandidate)
	params = append(params, id, currentUpdatedAt)
	updateQuery := `
		UPDATE ` + s.table("proxy_profiles") + `
		SET ` + strings.Join(setClauses, ", ") + `
		WHERE id = ? AND updated_at = ` + s.revisionCastPlaceholder()
	result, err := tx.ExecContext(ctx, s.bind(updateQuery), params...)
	if err != nil {
		if isProxyNameDuplicate(err) {
			return nil, false, &DuplicateNameError{Name: name}
		}
		return nil, false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return nil, false, err
	}
	if affected == 0 {
		return nil, false, ErrConflict
	}
	// D1：被触碰池 = 目标触碰池（含交集）+ 移出池；无 poolIds 的 PATCH 不碰
	// 池行。no-op 分支已在上面提前返回，不产生触碰与失效。
	touchedPools := []string{}
	if poolPatchRequested {
		touchedPools = sortedPoolIDList(append(append([]string{}, targetPoolIDs...), removes...)...)
	}
	if len(touchedPools) > 0 {
		if err := s.touchPools(ctx, tx, touchedPools, updatedAtCandidate); err != nil {
			return nil, false, err
		}
	}
	updated, err := s.loadProfileRowQuerier(ctx, tx, id, "")
	if err != nil || updated == nil {
		return nil, false, err
	}
	var finalPools []PoolSummary
	if poolsChanged {
		finalPools, err = s.loadProfilePools(ctx, tx, id)
		if err != nil {
			return nil, false, err
		}
	} else if poolPatchRequested {
		finalPools = beforePools
	} else {
		finalPools, err = s.loadProfilePools(ctx, tx, id)
		if err != nil {
			return nil, false, err
		}
	}
	if poolPatchRequested {
		before["pools"] = poolSummaryText(beforePools)
		after["pools"] = poolSummaryText(finalPools)
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	// 代理池设计 §10.2 / D1：档案写入提交后补 gateway runtime 失效；触碰池
	// 时同时发布 pool 失效；移除成员后 best-effort 清理成员健康键。
	s.notifyRuntimeUpdated()
	if len(touchedPools) > 0 {
		s.notifyPoolRuntimeUpdated()
	}
	if connectionChanged || len(removes) > 0 {
		s.resetMemberHealth(id)
	}
	return &patchOutcome{
		Mutation: ProfileMutationResult{
			ID:        id,
			UpdatedAt: normalizeProxyRevision(updated.updatedAt),
			Changed:   true,
			Values:    values,
			Pools:     finalPools,
		},
		Name:            name,
		Before:          before,
		After:           after,
		PasswordChanged: passwordChanged,
		RuntimeChanged:  runtimeChanged,
	}, false, nil
}

// Delete mirrors deleteProxyForManagementAsync: profile load, pool member
// reference guard and the delete run in ONE transaction (Node SQLite
// beginImmediateDatabaseTransaction / PG client.transaction with SELECT ...
// FOR UPDATE). D1/§4.5: the profile FOR UPDATE lock also serializes against
// profile poolIds writes; the legacy direct-account reference branch retired
// with accounts.proxy_profile_id (revision 51).
func (s *Store) Delete(ctx context.Context, id string) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	current, err := s.loadProfileRowQuerier(ctx, tx, id, s.rowLockClause())
	if err != nil {
		return "", err
	}
	if current == nil {
		return "", nil
	}
	// 代理池设计 §4.5/§8.6：代理档案仍被任一池成员引用时 409
	// proxy_pool_member_reference_conflict，先解除成员关系才能删除。
	var memberPoolID string
	memberErr := tx.QueryRowContext(ctx, s.bind(`
		SELECT pool_id
		FROM `+s.table("proxy_pool_members")+`
		WHERE proxy_profile_id = ?
		LIMIT 1
	`), id).Scan(&memberPoolID)
	if memberErr == nil {
		return "", &PoolMemberReferenceError{}
	}
	if !errors.Is(memberErr, sql.ErrNoRows) {
		return "", memberErr
	}
	result, err := tx.ExecContext(ctx, s.bind(`DELETE FROM `+s.table("proxy_profiles")+` WHERE id = ?`), id)
	if err != nil {
		return "", err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return "", err
	}
	if affected != 1 {
		return "", nil
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	// 代理池设计 §10.2：档案删除后补上 gateway runtime 失效；§7.4 成员
	// 删除清理成员健康键（best-effort，失败靠 TTL）。
	s.notifyRuntimeUpdated()
	s.resetMemberHealth(id)
	return current.name, nil
}

// ---------------------------------------------------------------------------
// D1 pool membership / lock / priority helpers.
// ---------------------------------------------------------------------------

type poolMemberStats struct {
	count       int
	maxPriority int
}

func statsFor(stats map[string]poolMemberStats, poolID string) poolMemberStats {
	if value, ok := stats[poolID]; ok {
		return value
	}
	return poolMemberStats{maxPriority: -1}
}

// lockPools acquires proxy_pools row locks in id ASC order (layered lock order
// layer 1; D1). Missing ids are simply absent from the returned set so callers
// can distinguish target-not-found from current-membership pools.
func (s *Store) lockPools(ctx context.Context, tx *sql.Tx, poolIDs []string) (map[string]bool, error) {
	locked := map[string]bool{}
	if len(poolIDs) == 0 {
		return locked, nil
	}
	ordered := append([]string{}, poolIDs...)
	sort.Strings(ordered)
	query := `
		SELECT id
		FROM ` + s.table("proxy_pools") + `
		WHERE id IN (` + placeholders(len(ordered)) + `)
		ORDER BY id ASC
		FOR UPDATE`
	rows, err := tx.QueryContext(ctx, s.bind(query), idsToAny(ordered)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var poolID string
		if err := rows.Scan(&poolID); err != nil {
			return nil, err
		}
		locked[poolID] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return locked, nil
}

func (s *Store) loadProfilePoolIDs(ctx context.Context, querier rowsQuerier, profileID string) ([]string, error) {
	rows, err := querier.QueryContext(ctx, s.bind(`
		SELECT pool_id
		FROM `+s.table("proxy_pool_members")+`
		WHERE proxy_profile_id = ?
		ORDER BY pool_id ASC
	`), profileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	poolIDs := []string{}
	for rows.Next() {
		var poolID string
		if err := rows.Scan(&poolID); err != nil {
			return nil, err
		}
		poolIDs = append(poolIDs, poolID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return poolIDs, nil
}

func (s *Store) loadPoolMemberStats(ctx context.Context, querier rowsQuerier, poolIDs []string) (map[string]poolMemberStats, error) {
	stats := map[string]poolMemberStats{}
	if len(poolIDs) == 0 {
		return stats, nil
	}
	ordered := append([]string{}, poolIDs...)
	sort.Strings(ordered)
	query := `
		SELECT pool_id, COUNT(*), COALESCE(MAX(priority), -1)
		FROM ` + s.table("proxy_pool_members") + `
		WHERE pool_id IN (` + placeholders(len(ordered)) + `)
		GROUP BY pool_id`
	rows, err := querier.QueryContext(ctx, s.bind(query), idsToAny(ordered)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var poolID string
		var count, maxPriority int64
		if err := rows.Scan(&poolID, &count, &maxPriority); err != nil {
			return nil, err
		}
		stats[poolID] = poolMemberStats{count: int(count), maxPriority: int(maxPriority)}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return stats, nil
}

func (s *Store) insertPoolMember(ctx context.Context, tx *sql.Tx, poolID, profileID string, priority int, now string) error {
	query := `
		INSERT INTO ` + s.table("proxy_pool_members") + ` (pool_id, proxy_profile_id, priority, weight, enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`
	_, err := tx.ExecContext(ctx, s.bind(query), poolID, profileID, priority, 1, true, now, now)
	return err
}

// removeProfileFromPools deletes the removed (pool, profile) leases first,
// then the member rows (composite FK order), then normalizes each pool's
// remaining priorities to contiguous 0..n-1 with the two-phase temp offset.
func (s *Store) removeProfileFromPools(ctx context.Context, tx *sql.Tx, profileID string, poolIDs []string, now string) error {
	if len(poolIDs) == 0 {
		return nil
	}
	ordered := append([]string{}, poolIDs...)
	sort.Strings(ordered)
	deleteLeases := `
		DELETE FROM ` + s.table("account_proxy_leases") + `
		WHERE proxy_profile_id = ? AND pool_id IN (` + placeholders(len(ordered)) + `)`
	if _, err := tx.ExecContext(ctx, s.bind(deleteLeases), append([]any{profileID}, idsToAny(ordered)...)...); err != nil {
		return err
	}
	deleteMembers := `
		DELETE FROM ` + s.table("proxy_pool_members") + `
		WHERE proxy_profile_id = ? AND pool_id IN (` + placeholders(len(ordered)) + `)`
	if _, err := tx.ExecContext(ctx, s.bind(deleteMembers), append([]any{profileID}, idsToAny(ordered)...)...); err != nil {
		return err
	}
	for _, poolID := range ordered {
		if err := s.normalizePoolPriorities(ctx, tx, poolID, now); err != nil {
			return err
		}
	}
	return nil
}

// normalizePoolPriorities renumbers the remaining members of a pool to
// 0..n-1 in their prior priority order using the pool-side two-phase temp
// offset so UNIQUE(pool_id, priority) never collides transiently.
func (s *Store) normalizePoolPriorities(ctx context.Context, tx *sql.Tx, poolID, now string) error {
	rows, err := tx.QueryContext(ctx, s.bind(`
		SELECT proxy_profile_id, priority
		FROM `+s.table("proxy_pool_members")+`
		WHERE pool_id = ?
		ORDER BY priority ASC, proxy_profile_id ASC
	`), poolID)
	if err != nil {
		return err
	}
	memberIDs := []string{}
	for rows.Next() {
		var profileID string
		var priority int64
		if err := rows.Scan(&profileID, &priority); err != nil {
			rows.Close()
			return err
		}
		memberIDs = append(memberIDs, profileID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(memberIDs) == 0 {
		return nil
	}
	shiftQuery := `
		UPDATE ` + s.table("proxy_pool_members") + `
		SET priority = priority + ?
		WHERE pool_id = ?`
	if _, err := tx.ExecContext(ctx, s.bind(shiftQuery), proxyMemberPriorityTempOffset, poolID); err != nil {
		return err
	}
	caseClauses := make([]string, 0, len(memberIDs))
	params := make([]any, 0, len(memberIDs)*2+2)
	for index, profileID := range memberIDs {
		caseClauses = append(caseClauses, "WHEN ? THEN ?::integer")
		params = append(params, profileID, index)
	}
	normalizeQuery := `
		UPDATE ` + s.table("proxy_pool_members") + `
		SET priority = CASE proxy_profile_id ` + strings.Join(caseClauses, " ") + ` END,
			updated_at = ?
		WHERE pool_id = ?`
	params = append(params, now, poolID)
	_, err = tx.ExecContext(ctx, s.bind(normalizeQuery), params...)
	return err
}

// touchPools advances the touched pools' updated_at with the same GREATEST
// expression as the pool editor PATCH so concurrent pool editor saves fail
// their existing CAS (proxy_pool_revision_conflict, D1).
func (s *Store) touchPools(ctx context.Context, tx *sql.Tx, poolIDs []string, at string) error {
	if len(poolIDs) == 0 {
		return nil
	}
	ordered := append([]string{}, poolIDs...)
	sort.Strings(ordered)
	query := `
		UPDATE ` + s.table("proxy_pools") + `
		SET updated_at = GREATEST(updated_at + INTERVAL '1 millisecond', CAST(? AS timestamptz))
		WHERE id IN (` + placeholders(len(ordered)) + `)`
	params := append([]any{at}, idsToAny(ordered)...)
	_, err := tx.ExecContext(ctx, s.bind(query), params...)
	return err
}

func sortedPoolIDs(ids map[string]bool) []string {
	out := make([]string, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func sortedPoolIDList(ids ...string) []string {
	set := map[string]bool{}
	for _, id := range ids {
		if id != "" {
			set[id] = true
		}
	}
	return sortedPoolIDs(set)
}

// poolSummaryText renders the operation-log 所属池变更摘要 (pool name + id
// list, D1).
func poolSummaryText(pools []PoolSummary) string {
	if len(pools) == 0 {
		return ""
	}
	parts := make([]string, 0, len(pools))
	for _, pool := range pools {
		parts = append(parts, pool.Name+"（"+pool.ID+"）")
	}
	return strings.Join(parts, "、")
}

// ---------------------------------------------------------------------------
// Profile row plumbing.
// ---------------------------------------------------------------------------

type profileRow struct {
	id                string
	name              string
	description       *string
	typeCode          string
	host              string
	port              int
	username          *string
	passwordEncrypted string
	enabled           bool
	testStatus        string
	updatedAt         string
}

// rowQuerier abstracts the single-row query entry shared by *sql.DB and
// *sql.Tx (both satisfy it).
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// rowLockClause is the PG row lock appended to the delete-critical-section
// profile load (Node SELECT ... FOR UPDATE).
func (s *Store) rowLockClause() string {
	return " FOR UPDATE"
}

func (s *Store) loadProfileRow(ctx context.Context, id string) (*profileRow, error) {
	return s.loadProfileRowQuerier(ctx, s.db, id, "")
}

func (s *Store) loadProfileRowQuerier(ctx context.Context, querier rowQuerier, id string, lockClause string) (*profileRow, error) {
	var row profileRow
	var description, username sql.NullString
	var updatedAt any
	var passwordEncrypted sql.NullString
	var enabled any
	var port any
	query := `
		SELECT id, name, description, type, host, port, username, password_encrypted, enabled, test_status, ` +
		s.revisionSelectExpression() + `
		FROM ` + s.table("proxy_profiles") + `
		WHERE id = ?` + lockClause
	err := querier.QueryRowContext(ctx, s.bind(query), id).Scan(
		&row.id, &row.name, &description, &row.typeCode, &row.host, &port, &username,
		&passwordEncrypted, &enabled, &row.testStatus, &updatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	row.description = nullStringPtr(description)
	row.username = nullStringPtr(username)
	row.passwordEncrypted = passwordEncrypted.String
	row.enabled = boolFromValue(enabled)
	row.port = int(fromAnyInt(port))
	row.updatedAt = toTextValue(updatedAt)
	return &row, nil
}

func (s *Store) scanProfile(rows rowScanner) (ProfileSummary, error) {
	var (
		profile                           ProfileSummary
		description, username, outboundIP sql.NullString
		outboundRegion, lastTestMessage   sql.NullString
		lastTestedAt                      sql.NullString
		latencyMs                         sql.NullInt64
		enabled                           any
	)
	err := rows.Scan(&profile.ID, &profile.Name, &description, &profile.Type, &profile.Host, &profile.Port,
		&username, &enabled, &profile.TestStatus, &latencyMs, &outboundIP, &outboundRegion,
		&lastTestMessage, &lastTestedAt, &profile.UpdatedAt)
	if err != nil {
		return ProfileSummary{}, err
	}
	profile.Description = nullStringPtr(description)
	profile.Username = nullStringPtr(username)
	profile.Enabled = boolFromValue(enabled)
	profile.TestStatus = normalizeTestStatus(profile.TestStatus)
	if latencyMs.Valid {
		value := latencyMs.Int64
		profile.LatencyMs = &value
	}
	profile.OutboundIp = nullStringPtr(outboundIP)
	profile.OutboundRegion = nullStringPtr(outboundRegion)
	profile.LastTestMessage = nullStringPtr(lastTestMessage)
	if lastTestedAt.Valid {
		value := lastTestedAt.String
		profile.LastTestedAt = &value
	}
	profile.UpdatedAt = normalizeProxyRevision(profile.UpdatedAt)
	profile.Pools = []PoolSummary{}
	return profile, nil
}

func normalizeProxyRevision(value string) string {
	return strings.TrimSpace(value)
}

func nullIfEmpty(value *string) any {
	if value == nil {
		return nil
	}
	if strings.TrimSpace(*value) == "" {
		return nil
	}
	return *value
}

func derefOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func derefInt(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}

func boolFromValue(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case int64:
		return typed == 1
	case float64:
		return typed != 0
	case []byte:
		return string(typed) == "1"
	default:
		return false
	}
}

func fromAnyInt(value any) int64 {
	switch typed := value.(type) {
	case int64:
		return typed
	case float64:
		return int64(typed)
	case []byte:
		var parsed int64
		_ = json.Unmarshal(typed, &parsed)
		return parsed
	default:
		return 0
	}
}

func toTextValue(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case []byte:
		return string(typed)
	case time.Time:
		return typed.UTC().Format(proxyRevisionLayout)
	default:
		return ""
	}
}

// enabledDBValue shapes the bound boolean: PG columns are
// `enabled boolean` and take the bool directly (Node createProxyAsync
// proxy.repository.ts:558 passes proxy.enabled; buildProxyManagementPatchPlan
// line 978 binds `next` on PG).
func (s *Store) enabledDBValue(enabled bool) any {
	return enabled
}

// revisionSelectExpression textifies updated_at on PG so the revision scans
// back as text (Node proxyManagementPatchSelectColumns proxy.repository.ts:887-889
// and proxySummarySelectColumns line 450 use the same to_char US pattern).
func (s *Store) revisionSelectExpression() string {
	return `to_char(updated_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') AS updated_at`
}

// revisionCastPlaceholder wraps the CAS parameter on PG (Node
// patchProxyForManagementAsync proxy.repository.ts:856:
// `updated_at = CAST(? AS timestamptz)`).
func (s *Store) revisionCastPlaceholder() string {
	return "CAST(? AS timestamptz)"
}
