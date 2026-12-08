package accountbalance

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// PostgresDirectInputReader reads a repeatable, read-only snapshot of the
// business facts. It never writes juhe_business or opens Node SQLite.
type PostgresDirectInputReader struct {
	db     *sql.DB
	secret string
	ttl    time.Duration
	now    func() time.Time
}

func NewPostgresDirectInputReader(db *sql.DB, secret string, ttl time.Duration, now func() time.Time) (*PostgresDirectInputReader, error) {
	if db == nil || strings.TrimSpace(secret) == "" || ttl <= 0 || ttl > 15*time.Minute {
		return nil, errors.New("J2 PG direct input 配置无效")
	}
	if now == nil {
		now = time.Now
	}
	return &PostgresDirectInputReader{db: db, secret: secret, ttl: ttl, now: now}, nil
}

func (r *PostgresDirectInputReader) CheckContract(ctx context.Context) error {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return fmt.Errorf("J2 PG direct input 开启只读事务失败: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SET LOCAL TRANSACTION READ ONLY"); err != nil {
		return err
	}
	for _, relation := range []string{"juhe_business.accounts", "juhe_business.proxy_profiles"} {
		if _, err := tx.ExecContext(ctx, "SELECT 1 FROM "+relation+" LIMIT 0"); err != nil {
			return fmt.Errorf("J2 PG direct input 缺少 %s: %w", relation, err)
		}
	}
	rows, err := tx.QueryContext(ctx, j2CandidateSQL(candidateReadFirstProbe), r.now().UTC(), 1)
	if err != nil {
		return fmt.Errorf("J2 PG direct input 候选契约预检失败: %w", err)
	}
	_ = rows.Close()
	return tx.Commit()
}

func (r *PostgresDirectInputReader) LoadDue(ctx context.Context, limit int) ([]Candidate, error) {
	return r.load(ctx, limit, candidateReadDue, false)
}

func (r *PostgresDirectInputReader) LoadFirstProbe(ctx context.Context, limit int) ([]Candidate, error) {
	return r.load(ctx, limit, candidateReadFirstProbe, false)
}

// LoadRecovery returns enabled automatic-refresh candidates that lost their
// next_refresh_at schedule. Node treats these as durable recovery work rather
// than leaving them stranded forever after an interrupted write.
func (r *PostgresDirectInputReader) LoadRecovery(ctx context.Context, limit int) ([]Candidate, error) {
	return r.load(ctx, limit, candidateReadRecovery, false)
}

func (r *PostgresDirectInputReader) LoadAccount(ctx context.Context, accountID string) (Candidate, error) {
	if strings.TrimSpace(accountID) == "" {
		return Candidate{}, errors.New("J2 account ID 不能为空")
	}
	rows, err := r.load(ctx, 1, candidateReadDue, true, accountID)
	if err != nil {
		return Candidate{}, err
	}
	if len(rows) != 1 {
		return Candidate{}, sql.ErrNoRows
	}
	return rows[0], nil
}

type candidateReadKind uint8

const (
	candidateReadDue candidateReadKind = iota
	candidateReadFirstProbe
	candidateReadRecovery
)

func (r *PostgresDirectInputReader) load(ctx context.Context, limit int, kind candidateReadKind, byID bool, ids ...string) ([]Candidate, error) {
	if limit < 1 || limit > 5096 {
		return nil, errors.New("J2 direct input limit 必须在 1..5096")
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SET LOCAL TRANSACTION READ ONLY"); err != nil {
		return nil, err
	}
	now := r.now().UTC()
	query := j2CandidateSQL(kind)
	// Keep scanning past malformed rows. The legacy Node reader scans bounded
	// pages, so a bad credential/config/proxy cannot starve later due work.
	scanLimit := limit * 4
	if scanLimit < 40 {
		scanLimit = 40
	}
	if scanLimit > 5096 {
		scanLimit = 5096
	}
	args := []any{now, scanLimit}
	if byID {
		query = j2CandidateByIDSQL(kind)
		if len(ids) != 1 || strings.TrimSpace(ids[0]) == "" {
			return nil, errors.New("J2 account ID 不能为空")
		}
		args = []any{ids[0]}
		if kind == candidateReadFirstProbe {
			args = append(args, now)
		}
	} else if kind == candidateReadRecovery {
		args = []any{scanLimit}
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("读取 J2 PG 候选失败: %w", err)
	}
	defer rows.Close()
	result := make([]Candidate, 0, limit)
	for rows.Next() {
		candidate, err := r.scanCandidate(rows, now)
		if err != nil {
			// Keep a malformed account from starving every later due row.  The
			// rejection is observable and never converted into a direct request.
			slog.Default().Warn("J2 跳过无效 PG 候选", "error", err)
			continue
		}
		result = append(result, candidate)
		if len(result) >= limit {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

// decodeCandidateCredential unseals a candidate's credential envelope and
// returns the plaintext map plus the effective Key pool. 多 Key 放宽（设计
// docs/functions/AI账户上游余额查询设计.md §3.4）：多 Key 账户照常成为候选，
// 只有零 Key（无法执行）才拒绝；APIKeyCount 由调用方取 len(keys)。
func (r *PostgresDirectInputReader) decodeCandidateCredential(accountID, credentialsText string) (map[string]any, []string, error) {
	plain, err := DecryptV1Envelope(r.secret, credentialsText)
	if err != nil {
		return nil, nil, fmt.Errorf("J2 account=%s 凭据解封失败: %w", accountID, err)
	}
	var credential map[string]any
	if err := json.Unmarshal(plain, &credential); err != nil {
		return nil, nil, fmt.Errorf("J2 account=%s 凭据 JSON 无效: %w", accountID, err)
	}
	keys := EffectiveAPIKeys(credential)
	if len(keys) == 0 {
		return nil, nil, fmt.Errorf("J2 account=%s 缺少有效 API Key", accountID)
	}
	return credential, keys, nil
}

func (r *PostgresDirectInputReader) scanCandidate(rows *sql.Rows, now time.Time) (Candidate, error) {
	var id, systemID, provider, status, credentials, configJSON, fingerprint sql.NullString
	var revision, dispatch int64
	var schedulable, enabled sql.NullInt64
	var next sql.NullString
	var proxyRequired, proxyID, proxyType, proxyHost, proxyUser, proxyPassword sql.NullString
	var proxyPort sql.NullInt64
	var proxyEnabled sql.NullBool
	var proxyPoolID, leaseMemberID, leaseType, leaseHost, leaseUser, leasePassword, leaseHealth sql.NullString
	var leasePort, leaseStreak sql.NullInt64
	var poolEnabled, leaseEnabled, leaseMemberEnabled sql.NullBool
	if err := rows.Scan(&id, &systemID, &revision, &dispatch, &provider, &status, &schedulable, &enabled, &configJSON, &next, &credentials, &fingerprint, &proxyRequired, &proxyID, &proxyType, &proxyHost, &proxyPort, &proxyUser, &proxyPassword, &proxyEnabled,
		&proxyPoolID, &poolEnabled, &leaseMemberID, &leaseType, &leaseHost, &leasePort, &leaseUser, &leasePassword, &leaseEnabled, &leaseHealth, &leaseMemberEnabled, &leaseStreak); err != nil {
		return Candidate{}, fmt.Errorf("解码 J2 PG 候选失败: %w", err)
	}
	if !id.Valid || !systemID.Valid || !credentials.Valid {
		return Candidate{}, errors.New("J2 PG 候选缺少账户、system account 或凭据")
	}
	credential, keys, err := r.decodeCandidateCredential(id.String, credentials.String)
	if err != nil {
		return Candidate{}, err
	}
	baseURL, ok := credential["base_url"].(string)
	if !ok || strings.TrimSpace(baseURL) == "" {
		return Candidate{}, fmt.Errorf("J2 account=%s 缺少 Base URL", id.String)
	}
	var config QueryConfig
	if enabled.Valid && enabled.Int64 == 1 {
		var raw map[string]any
		if err := json.Unmarshal([]byte(configJSON.String), &raw); err != nil {
			return Candidate{}, fmt.Errorf("J2 account=%s 余额配置 JSON 无效: %w", id.String, err)
		}
		config, err = NormalizeConfig(raw)
		if err != nil {
			return Candidate{}, fmt.Errorf("J2 account=%s 余额配置无效: %w", id.String, err)
		}
	} else {
		config = QueryConfig{Adapter: Adapter("builtin"), IntervalMinutes: 5}
	}
	candidate := Candidate{AccountID: id.String, SystemAccountID: systemID.String, InputVersion: dispatch, ConfigRevision: revision, Provider: candidateProvider(provider), Status: status.String, Schedulable: schedulable.Valid && schedulable.Int64 == 1, BalanceEnabled: enabled.Valid && enabled.Int64 == 1, FirstProbe: !enabled.Valid || enabled.Int64 == 0, Recovery: !next.Valid && enabled.Valid && enabled.Int64 == 1, APIKeyCount: len(keys), APIKey: CredentialEnvelope{Kind: "api_key", Ciphertext: credentials.String}, CredentialFingerprint: strings.TrimSpace(fingerprint.String), ConfigJSON: strings.TrimSpace(configJSON.String), ProxyProfileID: strings.TrimSpace(proxyID.String), BaseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"), Config: config, IssuedAt: now, ExpiresAt: now.Add(r.ttl)}
	if next.Valid {
		value, err := time.Parse(time.RFC3339Nano, next.String)
		if err != nil {
			return Candidate{}, fmt.Errorf("J2 account=%s next_refresh_at 非 RFC3339: %w", id.String, err)
		}
		value = value.UTC()
		candidate.NextRefreshAt = &value
	}
	if proxyPoolID.Valid && strings.TrimSpace(proxyPoolID.String) != "" {
		// 池绑定（代理池设计 §7.5/§10.3）：只读任务不补租约；无有效租约、
		// 池停用或成员不可分配时该候选明确失败，绝不直连或用旧成员。
		if proxyID.Valid && strings.TrimSpace(proxyID.String) != "" {
			return Candidate{}, fmt.Errorf("J2 account=%s 代理与代理池同时绑定（数据损坏）", id.String)
		}
		if !poolEnabled.Valid || !poolEnabled.Bool {
			return Candidate{}, fmt.Errorf("J2 account=%s 代理池不存在或已停用", id.String)
		}
		if !leaseMemberID.Valid || strings.TrimSpace(leaseMemberID.String) == "" {
			return Candidate{}, fmt.Errorf("J2 account=%s 代理池租约不可用", id.String)
		}
		if !leaseEnabled.Valid || !leaseEnabled.Bool ||
			!leaseMemberEnabled.Valid || !leaseMemberEnabled.Bool ||
			!leaseStreak.Valid || leaseStreak.Int64 >= 3 ||
			strings.EqualFold(strings.TrimSpace(leaseHealth.String), "dead") {
			return Candidate{}, fmt.Errorf("J2 account=%s 代理池成员不可分配", id.String)
		}
		candidate.ProxyPoolID = strings.TrimSpace(proxyPoolID.String)
		candidate.ProxyMemberProfileID = strings.TrimSpace(leaseMemberID.String)
		candidate.ProxyProfileID = candidate.ProxyMemberProfileID
		proxy, err := r.makeProxy(leaseType.String, leaseHost.String, leasePort.Int64, leaseUser.String, leasePassword.String)
		if err != nil {
			return Candidate{}, fmt.Errorf("J2 account=%s 池成员代理无效: %w", id.String, err)
		}
		candidate.Proxy = proxy
		return candidate, nil
	}
	if proxyRequired.Valid && (!proxyID.Valid || !proxyEnabled.Valid || !proxyEnabled.Bool) {
		return Candidate{}, fmt.Errorf("J2 account=%s 代理配置不存在或已禁用", id.String)
	}
	if proxyID.Valid && proxyEnabled.Valid && proxyEnabled.Bool {
		proxy, err := r.makeProxy(proxyType.String, proxyHost.String, proxyPort.Int64, proxyUser.String, proxyPassword.String)
		if err != nil {
			return Candidate{}, fmt.Errorf("J2 account=%s 代理无效: %w", id.String, err)
		}
		candidate.Proxy = proxy
	}
	return candidate, nil
}

func (r *PostgresDirectInputReader) makeProxy(kind, host string, port int64, user, encryptedPassword string) (*CredentialEnvelope, error) {
	// Node stores legacy socks5 profiles but resolves them through the
	// socks5h path. Keep direct PG readers on the same remote-DNS contract.
	if kind == "socks5" {
		kind = "socks5h"
	}
	if kind != "http" && kind != "https" && kind != "socks5" && kind != "socks5h" {
		return nil, fmt.Errorf("不支持的 proxy 类型=%s", kind)
	}
	if strings.TrimSpace(host) == "" || port < 1 || port > 65535 {
		return nil, errors.New("代理地址无效")
	}
	password := ""
	if encryptedPassword != "" {
		plain, err := DecryptV1Envelope(r.secret, encryptedPassword)
		if err != nil {
			return nil, err
		}
		var value map[string]any
		if err := json.Unmarshal(plain, &value); err != nil {
			return nil, err
		}
		if text, ok := value["password"].(string); ok {
			password = text
		}
	}
	u := &url.URL{Scheme: kind, Host: host + ":" + strconv.FormatInt(port, 10)}
	if user != "" {
		u.User = url.UserPassword(user, password)
	}
	ciphertext, err := NewCredentialEnvelope(r.secret, "proxy_url", map[string]string{"url": u.String()})
	if err != nil {
		return nil, err
	}
	return &ciphertext, nil
}

// candidateProvider 返回余额候选的 provider 标签：直接取
// accounts.connection_driver_code（revision 45 起 vendor_code 列已删，CHECK
// 曾强制两者恒等）。generic_http / 空 vendor 账户已退役并禁止，异常空值保持
// 空串并在下游 fail closed，不再用连接器代码占位。
func candidateProvider(vendorCode sql.NullString) string {
	return strings.TrimSpace(vendorCode.String)
}

func j2CandidateSQL(kind candidateReadKind) string {
	predicate := "a.balance_query_enabled = 1 AND a.balance_query_next_refresh_at IS NOT NULL AND a.balance_query_next_refresh_at::timestamptz <= $1"
	switch kind {
	case candidateReadFirstProbe:
		predicate = "a.balance_query_enabled = 0 AND a.balance_query_config_json = '{}' AND a.balance_query_next_refresh_at IS NOT NULL AND a.balance_query_next_refresh_at::timestamptz <= $1"
	case candidateReadRecovery:
		predicate = "a.balance_query_enabled = 1 AND a.balance_query_next_refresh_at IS NULL"
	}
	orderBy := "a.balance_query_next_refresh_at ASC,a.id ASC"
	if kind == candidateReadRecovery {
		orderBy = "a.id ASC"
	}
	limit := "$2"
	if kind == candidateReadRecovery {
		limit = "$1"
	}
	// 供应商解耦读侧（设计 §9.11 目标列集无 provider_code）：身份列为
	// COALESCE(connection_driver_code,'')（revision 45 起替代 vendor_code，值恒等），
	// 与 jobs cmd 侧 balanceDetectRuntime 同口径；真实厂商账户恒非空。
	return `SELECT a.id,a.system_account_id,a.config_revision,a.dispatch_revision,COALESCE(a.connection_driver_code,''),a.status,a.schedulable,a.balance_query_enabled,a.balance_query_config_json,a.balance_query_next_refresh_at,a.credentials_encrypted,a.credential_fingerprint,a.proxy_profile_id,p.id,p.type,p.host,p.port,p.username,p.password_encrypted,p.enabled,
		COALESCE(a.proxy_pool_id,''),pool.enabled,lease.proxy_profile_id,lease_profile.type,lease_profile.host,lease_profile.port,lease_profile.username,lease_profile.password_encrypted,lease_profile.enabled,COALESCE(lease_profile.pool_health_status,'unknown'),lease_member.enabled,lease_profile.pool_health_failure_streak
		FROM juhe_business.accounts a
		LEFT JOIN juhe_business.proxy_profiles p ON p.id=a.proxy_profile_id
		LEFT JOIN juhe_business.proxy_pools pool ON pool.id=a.proxy_pool_id
		LEFT JOIN juhe_business.account_proxy_leases lease ON lease.account_id=a.id AND lease.pool_id=a.proxy_pool_id
		LEFT JOIN juhe_business.proxy_pool_members lease_member ON lease_member.pool_id=lease.pool_id AND lease_member.proxy_profile_id=lease.proxy_profile_id
		LEFT JOIN juhe_business.proxy_profiles lease_profile ON lease_profile.id=lease.proxy_profile_id
		WHERE a.deleted_at IS NULL AND a.authorization_instance_authorization_id IS NULL AND a.status='active' AND a.schedulable=1 AND (a.availability_schedule_gate IS NULL OR a.availability_schedule_gate = 1) AND ` + predicate + ` ORDER BY ` + orderBy + ` LIMIT ` + limit
}

func j2CandidateByIDSQL(kind candidateReadKind) string {
	query := j2CandidateSQL(kind)
	if kind == candidateReadDue {
		query = strings.Replace(query, "a.balance_query_enabled = 1 AND a.balance_query_next_refresh_at IS NOT NULL AND a.balance_query_next_refresh_at::timestamptz <= $1", "a.balance_query_enabled = 1", 1)
	} else if kind == candidateReadFirstProbe {
		// By-ID first-probe reads bind the account ID to $1 and keep the
		// wall-clock fence on a separate $2 parameter.
		query = strings.Replace(query, "a.balance_query_next_refresh_at::timestamptz <= $1", "a.balance_query_next_refresh_at::timestamptz <= $2", 1)
	}
	query = strings.Replace(query, " ORDER BY ", " AND a.id=$1 ORDER BY ", 1)
	return strings.Replace(strings.Replace(query, " LIMIT $2", " LIMIT 1", 1), " LIMIT $1", " LIMIT 1", 1)
}
