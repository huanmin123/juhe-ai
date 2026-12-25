package gatewayclientip

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Policy types mirror ClientIpPolicyType.
const (
	PolicyTypeBlacklist = "blacklist"
	PolicyTypeAllowlist = "allowlist"
)

// Shared cache names mirror the Node createAppCache / createSharedJsonCache
// names so the Redis key layout stays auditable next to the Node deployment.
const (
	policyByIPCacheName     = "gateway:client-ip-policy-by-ip"
	policySnapshotCacheName = "gateway:client-ip-policy-snapshot"
)

// ActiveClientIPPolicy mirrors ActiveClientIpPolicy
// (storage/client-ip-policy.repository.ts).
type ActiveClientIPPolicy struct {
	ID             string  `json:"id"`
	IPHash         string  `json:"ipHash"`
	PolicyType     string  `json:"policyType"`
	AggregateIPKey string  `json:"aggregateIpKey"`
	ClientIP       string  `json:"clientIp"`
	Reason         *string `json:"reason,omitempty"`
	ExpiresAt      *string `json:"expiresAt,omitempty"`
}

// PolicySource is the read-only stats-database seam behind
// listActiveClientIpPoliciesAsync / findActiveClientIpPolicyByHashAsync.
// D-142（设计 §6）：命中写面 recordClientIpPolicyHitsAsync 随进程内缓冲退役，
// PolicySource 瘦身为只读——*SQLPolicySource implements it against the
// shared PostgreSQL pool (juhe_stats schema, $n binding)。
type PolicySource interface {
	ListActiveClientIPPolicies(ctx context.Context) ([]ActiveClientIPPolicy, error)
	FindActiveClientIPPolicyByHash(ctx context.Context, ipHash string) (*ActiveClientIPPolicy, error)
}

// StatsWriterOperation names mirror the BackgroundStatsWriteOperation types
// this family bridges to the stats writer. D-142：命中写分支
// record_client_ip_policy_hits 随缓冲退役删除，只保留两个读分支。
const (
	StatsWriterOpListActiveClientIPPolicies     = "list_active_client_ip_policies"
	StatsWriterOpFindActiveClientIPPolicyByHash = "find_active_client_ip_policy_by_hash"
)

// StatsWriterBridge mirrors requestStatsWriter: server/worker processes
// forward the policy reads to the stats-writer owner instead of touching the
// database directly (shouldUseStatsWriterBridge). D-142：只承载读操作。
type StatsWriterBridge interface {
	RequestStatsWriter(ctx context.Context, operation string, payload StatsWriterPayload) (StatsWriterPayload, error)
}

// StatsWriterPayload carries the bridge request/response payloads:
// "policies" for list, "policy" + "ipHash" for find.
type StatsWriterPayload struct {
	IPHash   string                 `json:"ipHash,omitempty"`
	Policies []ActiveClientIPPolicy `json:"policies,omitempty"`
	Policy   *ActiveClientIPPolicy  `json:"policy,omitempty"`
}

// requestStatsWriterTimeout mirrors the fixed 1000ms budget the Node family
// passes to requestStatsWriter.
const requestStatsWriterTimeout = 1000 * time.Millisecond

// SQLPolicySource is the read-only policy source
// (storage/client-ip-policy.repository.ts): db is the PostgreSQL pool handle
// reaching juhe_stats through schema qualification and $n placeholder
// binding. D-142（§6）：时区字段与命中 upsert 写面退役——statDate 由 gateway
// 登记面（policyhits_redis.go 快照时区源）解析，jobs 读删消费侧 upsert。
type SQLPolicySource struct {
	db  *sql.DB
	now func() time.Time
}

// NewSQLPolicySource builds the source over the PostgreSQL pool handle.
func NewSQLPolicySource(db *sql.DB, now func() time.Time) (*SQLPolicySource, error) {
	if db == nil {
		return nil, errors.New("gatewayclientip SQLPolicySource requires a stats database")
	}
	if now == nil {
		now = time.Now
	}
	return &SQLPolicySource{db: db, now: now}, nil
}

func (s *SQLPolicySource) table(name string) string {
	return "juhe_stats." + name
}

// bind mirrors the pg placeholder rewrite of internal/ipstats.
func (s *SQLPolicySource) bind(query string) string {
	var out strings.Builder
	index := 1
	for i := 0; i < len(query); i++ {
		if query[i] == '?' {
			out.WriteString("$" + fmt.Sprintf("%d", index))
			index++
		} else {
			out.WriteByte(query[i])
		}
	}
	return out.String()
}

const activePolicySelectColumns = `policies.id, policies.ip_hash, policies.policy_type, policies.reason, policies.expires_at,
		registry.aggregate_ip_key, registry.client_ip`

func (s *SQLPolicySource) scanPolicies(rows *sql.Rows) ([]ActiveClientIPPolicy, error) {
	defer rows.Close()
	policies := []ActiveClientIPPolicy{}
	for rows.Next() {
		var (
			policy    ActiveClientIPPolicy
			reason    sql.NullString
			expiresAt sql.NullString
		)
		if err := rows.Scan(&policy.ID, &policy.IPHash, &policy.PolicyType, &reason, &expiresAt,
			&policy.AggregateIPKey, &policy.ClientIP); err != nil {
			return nil, err
		}
		if reason.Valid {
			policy.Reason = &reason.String
		}
		if expiresAt.Valid {
			policy.ExpiresAt = &expiresAt.String
		}
		policies = append(policies, policy)
	}
	return policies, rows.Err()
}

// ListActiveClientIPPolicies mirrors listActiveClientIpPolicies: the active
// rows joined with the registry, filtered to unexpired instants.
func (s *SQLPolicySource) ListActiveClientIPPolicies(ctx context.Context) ([]ActiveClientIPPolicy, error) {
	rows, err := s.db.QueryContext(ctx, s.bind(`
		SELECT `+activePolicySelectColumns+`
		FROM `+s.table("client_ip_policies")+` policies
		INNER JOIN `+s.table("client_ip_registry")+` registry ON registry.ip_hash = policies.ip_hash
		WHERE policies.status = 'active'`))
	if err != nil {
		return nil, err
	}
	policies, err := s.scanPolicies(rows)
	if err != nil {
		return nil, err
	}
	nowMs := s.now().UnixMilli()
	filtered := make([]ActiveClientIPPolicy, 0, len(policies))
	for _, policy := range policies {
		active, err := isActiveClientIPPolicyAt(policy, nowMs)
		if err != nil {
			return nil, err
		}
		if active {
			filtered = append(filtered, policy)
		}
	}
	return filtered, nil
}

// FindActiveClientIPPolicyByHash mirrors findActiveClientIpPolicyByHash.
// Malformed hashes read as missing, matching the Node normalizeIpHash guard.
func (s *SQLPolicySource) FindActiveClientIPPolicyByHash(ctx context.Context, inputIPHash string) (*ActiveClientIPPolicy, error) {
	ipHash := NormalizeIPHashForRuntime(inputIPHash)
	if ipHash == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, s.bind(`
		SELECT `+activePolicySelectColumns+`
		FROM `+s.table("client_ip_policies")+` policies
		INNER JOIN `+s.table("client_ip_registry")+` registry ON registry.ip_hash = policies.ip_hash
		WHERE policies.ip_hash = ?
			AND policies.status = 'active'
		LIMIT 1`), ipHash)
	if err != nil {
		return nil, err
	}
	policies, err := s.scanPolicies(rows)
	if err != nil {
		return nil, err
	}
	if len(policies) == 0 {
		return nil, nil
	}
	active, err := isActiveClientIPPolicyAt(policies[0], s.now().UnixMilli())
	if err != nil {
		return nil, err
	}
	if !active {
		return nil, nil
	}
	return &policies[0], nil
}

// isActiveClientIPPolicyAt mirrors isActiveClientIpPolicyAt: expiresAt
// malformed throws like the Node repository.
func isActiveClientIPPolicyAt(policy ActiveClientIPPolicy, nowMs int64) (bool, error) {
	if policy.ExpiresAt == nil {
		return true, nil
	}
	expiresAtMs, ok := rfc3339Millis(*policy.ExpiresAt)
	if !ok {
		return false, errors.New("Client-IP 策略 expiresAt 必须是带 Z 或数值 offset 的 RFC3339 时间")
	}
	return expiresAtMs > nowMs, nil
}
