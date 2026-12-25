package main

// BUG-0194 方案 B 装配：J1 探针观测 → usagewriter 使用记录。
//
// go-only 形态探针由 jobs 直连上游，Node 时代经 /v1 派发链天然产生的
// account_health_check / cooldown_retest / runtime_recovery_probe 使用记录
// 在此补齐（使用记录页来源筛选、account_health_hourly 原聚合臂与用量统计
// 的数据源）。
//
// 作用域解析与网关请求时语义同构：
//   - 自有账户（无 authorization_instance_authorization_id）→ owner 元组；
//   - 授权实例账户 → account_authorized 元组（ra 资源人/授权 ID/来源对）；
//   - 分组绑定存在且分组授权可解析 → group_authorized 元组；解析不到的
//     作用域留空，由 usagewriter.NormalizeUsageRecordInput 完整性规则
//     整组清空（安全网），保证不会写入半截作用域。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/accounthealth"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagewriter"
)

// probeUsageWriter 是探针观测到使用记录的适配器（业务库作用域解析 + Stream
// 直投，D-142 §5.4：不再 EnqueueDurable PG writer，改 XADD 同一 Stream，同
// payload 契约；探针记录无定价输入，freeze 为空操作）。
type probeUsageWriter struct {
	business *businessDB
	producer *usagewriter.UsageStreamProducer
	clock    usagewriter.Clock
}

// wireProbeUsageRecorder 装配探针使用记录写入面。Stream 投递面未装配（producer
// 为空）时返回错误：用量记录是探针观测的正式持久面，装配失败按降级 warn 由
// 调用方处理（runner 未绑定即跳过补记）。
func (a *workerAssembly) wireProbeUsageRecorder() (accounthealth.ProbeUsageRecorder, error) {
	if a.usageStreamProducer == nil {
		return nil, errors.New("usage Stream 投递面未装配，探针观测无法补记使用记录")
	}
	business, err := openBusinessDB(a, "probe-usage")
	if err != nil {
		return nil, err
	}
	a.addCloser(business.close)
	return &probeUsageWriter{business: business, producer: a.usageStreamProducer, clock: usagewriter.SystemClock{}}, nil
}

// RecordProbeUsage 实现 accounthealth.ProbeUsageRecorder：解析账户归属与
// 作用域五元组，归一化后经 usagewriter 投递。账户已删除时跳过；作用域解析
// 失败（查询错误或 owner 缺失）返回错误且不投递——PG 写入要求 systemAccountId
// 非空，空 owner 记录会毒化整批 flush（2026-11-17 生产事故：一批探针记录
// 在 PG 抖动窗口以空 owner 入队，整批 1000 条被拒、队头永久阻塞，统计聚合
// 停摆 6.5h+）。探针观测本身已由 account_health_outcomes 落库，此处只跳过
// 用量补记，不丢观测。
func (w *probeUsageWriter) RecordProbeUsage(ctx context.Context, observation accounthealth.ProbeUsageObservation) error {
	if w == nil || w.producer == nil {
		return nil
	}
	input := usagewriter.UsageRecordInput{
		TrafficSource: observation.TrafficSource,
		AccountID:     observation.AccountID,
		Endpoint:      observation.Endpoint,
		Model:         observation.Model,
		Success:       observation.Success,
		CreatedAt:     observation.ObservedAt.UTC().Format("2006-01-02T15:04:05.000Z"),
	}
	if observation.StatusCode != 0 {
		statusCode := observation.StatusCode
		input.StatusCode = &statusCode
	}
	if observation.ErrorCode != "" {
		input.ErrorCode = observation.ErrorCode
	}
	if observation.ErrorMessage != "" {
		input.ErrorMessage = observation.ErrorMessage
	}
	// 作用域解析预写短超时（§5.4/§5.5 O 核定项：jobs probe 的 PG 读是水位
	// 乱序余量 O=60s 的覆盖对象，PG 长时阻塞属病态场景——补 5s 短超时使
	// "构造 → XADD"滞留上界收敛在 ~5.5s）。
	scopeCtx, cancel := context.WithTimeout(ctx, probeUsageScopeTimeout)
	resolveErr := w.resolveScope(scopeCtx, observation.AccountID, &input)
	cancel()
	if resolveErr != nil {
		if errors.Is(resolveErr, errProbeUsageAccountGone) {
			return nil
		}
		return resolveErr
	}
	// 记录归一化（稳定 id/createdAt，usage_records 幂等键）：gateway 收尾路
	// 径同款语义（directUsageRecorder 入口第一步）；稳定 id 由 shard ID 工厂
	// 生成（与 BuildWritePlan 生成口径一致）。
	normalized, err := usagewriter.NormalizeUsageRecordInput(input, w.clock, probeUsageIDFactory{clock: w.clock})
	if err != nil {
		return err
	}
	// D-142 语义变化登记（§5.4）：现行"满则报错不丢"改为"XADD 失败丢弃计
	// 数"——探针用量本体已由 account_health_outcomes 落库，用量补记允许丢
	// （代码注释既有口径）；空 owner 毒批教训由"resolveScope 失败不投递 +
	// 消费侧 Isolated 逐条隔离"双重承接。XADD 500ms 超时单次（producer 预
	// 算），熔断沿由 jobs 只读采样器承接。
	if err := w.producer.Deliver(ctx, normalized); err != nil {
		return err
	}
	return nil
}

type probeUsageScopeRow struct {
	providerCode            sql.NullString
	systemAccountID         sql.NullString
	instanceAuthorizationID sql.NullString
	resourceOwner           sql.NullString
	authorizationStatus     sql.NullString
	effectiveSourceTeamID   sql.NullString
}

// errProbeUsageAccountGone 标记探针账户已删除/不存在：按既有承诺跳过补记
// （不产生使用记录、不产生告警噪音）。
var errProbeUsageAccountGone = errors.New("probe usage account gone")

// resolveScope 按账户行 + 授权实例 + 分组绑定补齐作用域五元组。返回
// errProbeUsageAccountGone 表示账户已删除（调用方跳过）；其它错误为查询
// 失败或 owner 缺失（调用方失败本轮，绝不入队无 owner 记录——空
// systemAccountId 会被 PG 写入整批拒绝并永久阻塞队列）。分组作用域查询
// 失败维持可空语义（归一化整组清空，PG 不要求组字段）。
func (w *probeUsageWriter) resolveScope(ctx context.Context, accountID string, input *usagewriter.UsageRecordInput) error {
	var row probeUsageScopeRow
	err := w.business.db.QueryRowContext(ctx, w.business.bind(`SELECT COALESCE(a.connection_driver_code, ''), a.system_account_id,
			a.authorization_instance_authorization_id,
			ra.resource_owner_system_account_id, ra.status, ra.effective_source_team_id
		FROM `+w.business.table("accounts")+` a
		LEFT JOIN `+w.business.table("resource_authorizations")+` ra ON ra.id = a.authorization_instance_authorization_id
		WHERE a.id = ? AND a.deleted_at IS NULL`), accountID).Scan(
		&row.providerCode, &row.systemAccountID, &row.instanceAuthorizationID,
		&row.resourceOwner, &row.authorizationStatus, &row.effectiveSourceTeamID)
	if errors.Is(err, sql.ErrNoRows) {
		return errProbeUsageAccountGone
	}
	if err != nil {
		return fmt.Errorf("解析探针用量账户作用域失败（accountID=%s）: %w", accountID, err)
	}
	if strings.TrimSpace(row.systemAccountID.String) == "" {
		return fmt.Errorf("探针用量账户作用域缺少 systemAccountId（accountID=%s），跳过补记", accountID)
	}
	if input.ProviderCode == "" {
		input.ProviderCode = row.providerCode.String
	}
	input.SystemAccountID = row.systemAccountID.String
	if row.instanceAuthorizationID.Valid && row.instanceAuthorizationID.String != "" {
		input.AccountOwnerSystemAccountID = row.resourceOwner.String
		input.AccountAccessType = usagewriter.AccountAccessTypeAccountAuthorized
		input.AccountAuthorizationID = row.instanceAuthorizationID.String
		if row.effectiveSourceTeamID.Valid && row.effectiveSourceTeamID.String != "" {
			input.AccountAuthorizationSourceType = usagewriter.AuthorizationSourceTypeTeam
			input.AccountAuthorizationSourceTeamID = row.effectiveSourceTeamID.String
		} else {
			input.AccountAuthorizationSourceType = usagewriter.AuthorizationSourceTypeManual
		}
	} else {
		input.AccountOwnerSystemAccountID = row.systemAccountID.String
		input.AccountAccessType = usagewriter.AccountAccessTypeOwner
	}

	var groupID, groupOwner, groupAuthzID, groupTeamID sql.NullString
	// 分组授权过期过滤与读侧同口径（statreads/accountusage.go 的
	// rfc3339Millis）：expires_at 以 RFC3339 毫秒 UTC 文本
	// （2006-01-02T15:04:05.000Z）存储，同格式字典序比较，NULL 视为不过期。
	now := w.clock.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	err = w.business.db.QueryRowContext(ctx, w.business.bind(`SELECT ga.group_id, g.system_account_id,
			ra.id, ra.effective_source_team_id
		FROM `+w.business.table("group_accounts")+` ga
		JOIN `+w.business.table("groups")+` g ON g.id = ga.group_id
		LEFT JOIN `+w.business.table("resource_authorizations")+` ra
			ON ra.resource_type = 'group' AND ra.resource_id = ga.group_id
			AND ra.grantee_system_account_id = ?
			AND ra.status = 'active'
			AND (ra.expires_at IS NULL OR ra.expires_at > ?)
		WHERE ga.account_id = ? AND ga.enabled = 1
		ORDER BY ga.updated_at DESC, ga.group_id ASC LIMIT 1`),
		row.systemAccountID.String, now, accountID).Scan(&groupID, &groupOwner, &groupAuthzID, &groupTeamID)
	if err != nil || groupID.String == "" || groupOwner.String == "" || !groupAuthzID.Valid || groupAuthzID.String == "" {
		return nil
	}
	input.GroupID = groupID.String
	input.GroupOwnerSystemAccountID = groupOwner.String
	input.GroupAccessType = usagewriter.GroupAccessTypeAuthorized
	input.GroupAuthorizationID = groupAuthzID.String
	if groupTeamID.Valid && groupTeamID.String != "" {
		input.GroupAuthorizationSourceType = usagewriter.AuthorizationSourceTypeTeam
		input.GroupAuthorizationSourceTeamID = groupTeamID.String
	} else {
		input.GroupAuthorizationSourceType = usagewriter.AuthorizationSourceTypeManual
	}
	return nil
}

// probeUsageScopeTimeout 是探针用量作用域解析（PG 读）的预写短超时（D-142
// 设计 §5.4/§5.5 实施项：水位乱序余量 O=60s 覆盖 "构造 → XADD" 滞留，PG 长
// 时阻塞属病态场景，不得以更大 O 掩盖）。
const probeUsageScopeTimeout = 5 * time.Second

// probeUsageIDFactory 生成探针用量记录的稳定 id（usage_records 幂等键；shard
// 路由口径与 usagewriter.GenerateUsageRecordID / DefaultUsageShardCount 一致）。
type probeUsageIDFactory struct{ clock usagewriter.Clock }

func (f probeUsageIDFactory) GenerateUsageRecordID(createdAt string) string {
	id, err := usagewriter.GenerateUsageRecordID(f.clock, createdAt, usagewriter.NewRandomUUID(), usagewriter.DefaultUsageShardCount)
	if err != nil {
		// 生成失败交由消费侧 BuildWritePlan 兜底生成（记录不丢）。
		return ""
	}
	return id
}
