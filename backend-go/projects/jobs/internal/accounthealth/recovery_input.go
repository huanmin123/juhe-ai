package accounthealth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountidentity"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/exactkeyprobe"
)

// LoadRecoveryAccount 按失败路径的来源账户和上游形态选择连接。多模型账户
// 没有 J1 输入版本也可恢复，且不得借用主检查连接、模型或推进 J1 游标。
func (r *PostgresDirectInputReader) LoadRecoveryAccount(ctx context.Context, accountID, clientFamily, mode, finalModel string) ([]exactkeyprobe.Input, error) {
	face := contracts.ProtocolFaceForMode(mode)
	if mode == contracts.ModeInteractionsJSON || mode == contracts.ModeInteractionsSSE {
		face = "interactions"
	}
	if face == "" || (face != clientFamily && !(clientFamily == "stream_generate_content" && mode == "generate_content_sse")) {
		return nil, nil
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := r.now().UTC()
	var candidate directCandidate
	a := &candidate.account
	var matches int
	err = tx.QueryRowContext(ctx, recoveryAccountSQL, accountID, mode, now.Format(time.RFC3339Nano)).Scan(
		&a.ID, &a.ConfigRevision, &a.DispatchRevision, &a.Provider, &a.Status,
		&a.CredentialsEncrypted, &candidate.proxyPoolID, &a.ConnectionPresetCode,
		&a.ConnectionBaseURL, &a.ProtocolCode, &a.ProtocolVersion, &candidate.binding.GroupID, &matches)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取模型恢复连接失败: %w", err)
	}
	if matches != 1 {
		return nil, errors.New("模型恢复路径匹配多个上游连接")
	}
	profile, ok := directInputProfileIDForPreset(a.ConnectionPresetCode)
	if !ok || profile == "" {
		return nil, errors.New("模型恢复路径缺少可用的协议档案")
	}
	a.ProtocolProfileID, a.EndpointMode, a.HealthModel = profile, mode, finalModel
	a.Schedulable, candidate.binding.Enabled = true, true
	proxies, blocked, err := r.resolvePoolMemberProxies(ctx, tx, []directCandidate{candidate})
	if err != nil {
		return nil, err
	}
	if reason, unavailable := blocked[a.ID]; unavailable {
		return nil, errors.New(reason)
	}
	direct := exactkeyprobe.DirectInput{
		Account: *a, Binding: candidate.binding, InputVersion: a.ConfigRevision,
		IssuedAt: now, ExpiresAt: now.Add(r.inputTTL), TLSPolicy: "j1-direct-upstream-v1",
	}
	if proxy, ok := proxies[a.ID]; ok {
		direct.Proxy = &proxy
	}
	input, err := direct.ToInput(r.credentialSecret, now)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return []exactkeyprobe.Input{input}, nil
}

var recoveryAccountSQL = `
SELECT a.id, a.config_revision, a.dispatch_revision, a.connection_driver_code, a.status,
       a.credentials_encrypted, COALESCE(a.proxy_pool_id, ''), c.connection_preset_code,
       c.base_url, ` + accountidentity.SurfaceProtocolCodeCaseExpr("c") + `,
       ` + accountidentity.SurfaceProtocolVersionCaseExpr("c") + `, binding.group_id, count(*) OVER ()
FROM juhe_business.accounts a
JOIN juhe_business.account_connections c ON c.account_id = a.id AND c.enabled = 1
JOIN juhe_business.account_endpoint_modes m ON m.connection_id = c.id AND m.endpoint_mode = $2
JOIN LATERAL (
  SELECT ga.group_id FROM juhe_business.group_accounts ga
  WHERE ga.account_id = a.id AND ga.system_account_id = a.system_account_id AND ga.enabled = 1
  ORDER BY ga.group_id LIMIT 1
) binding ON TRUE
WHERE a.id = $1 AND a.deleted_at IS NULL AND a.authorization_instance_source_account_id IS NULL
  AND a.background_probe_enabled = 1 AND a.status = 'active' AND a.schedulable = 1
  AND (a.availability_schedule_gate IS NULL OR a.availability_schedule_gate = 1)
  AND (a.account_expires_at IS NULL OR a.account_expires_at > $3)
  AND (a.cooldown_until IS NULL OR a.cooldown_until <= $3)`
