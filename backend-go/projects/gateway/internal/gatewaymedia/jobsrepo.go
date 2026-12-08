// jobsrepo.go 是 media_jobs 表的网关侧仓储（媒体设计 §8.2：id 对外、
// account_id 账户亲和列——provider_code / provider_protocol_profile_id 供应商
// 维度列已随 B4 存储迁移批退役，读面供应商经 connection_driver_code 水合（水合列别名 vendor_code，revision 45 起账户 vendor_code 列已删）、
// 状态机/终态回填字段）。SQL 风格沿 chainAccountsSelector 先例：
// juhe_business schema 限定 + PG $n 绑定。本文件只承载
// 行存取与 JSON 列编解码，不触 chain/HTTP 执行（链上层 chain_media_video.go
// 消费）。
//
// progress 不持久化：media_jobs DDL（maintenance pg_schema_business_tables.go
// / sqlite_schema_business.go，W1 已建）无 progress 列；轮询响应的 progress
// 直接取上游归一 IR 的即时值回显，列表与终态行省略该字段。
package gatewaymedia

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/mediapricing"
)

// MediaJobRetentionTTL 是任务行保留时长（媒体设计 §8.2 清理任务：TTL 过期置
// expired / 删行；openai content 上游时效约 1 小时、GCS 签名 URL 约 2 天，
// 7 天覆盖全部在册厂商的产物时效余量）。
const MediaJobRetentionTTL = 7 * 24 * time.Hour

// MediaJobRecord 是 media_jobs 一行的编解码载体。JSON 列以结构化字段承载：
// RequestSnapshot 仅轻量参数元数据（媒体设计 §8.1.4 零资源存储：不含 base64
// 资源字段）+ 创建时冻结的记账 scope 五元组（终态 usage 行身份维度，§10），
// Artifact 只存上游定位指针（ContentURL），Error/Usage 为终态回填面；
// CostUsd 是终态计费回填列（M2：轮询终态时按 OutputVideoSeconds × 秒价
// 算出随 UpdateTerminal 落行；非终态行保持 0）。
type MediaJobRecord struct {
	ID       string
	Kind     MediaJobKind
	APIKeyID string
	// APIKeyName 是 api_keys.name 的读面水合值（LEFT JOIN api_keys；Key 已删除
	// 时为空串；历史免 Key 直调存量行本就无 Key 身份）。任务行本身只持久化
	// api_key_id，用户面展示必须用名称而不是内部 ID。
	APIKeyName string
	// OwnerSystemAccountID 是任务归属系统账户（历史免 Key 直调计划引入该列，
	// 该内部通道已随真实 Key 派发退役）。现行为创建 API Key 的属主系统账户
	// （存量行曾写注入的会话 owner，经 maintenance ensure 从 api_keys 回填）。
	// APIKeyID 恒为创建 Key（免 Key 直调存量行为空串），保留为历史审计列
	// （外部 /v1 任务面仍按它做 Key 级隔离），归属的属主判定不再依赖它。
	OwnerSystemAccountID string
	AccountID            string
	// AccountName 是 accounts.name 的读面水合值（与 VendorCode 同一 LEFT JOIN；
	// 账户已删除时为空串）。详情面展示名称而不是内部 ID。
	AccountName string
	// VendorCode 是账户行连接身份的读面水合值（LEFT JOIN accounts，列别名 vendor_code 值源 connection_driver_code；B4①
	// 起 media_jobs 不再持久化 provider_code / provider_protocol_profile_id
	// 列——列名是 provider 维度但语义已是 vendor，且对 gpt 账户持久化的是
	// legacy token "openai"）。创建响应的内存行由派发账户直接赋值；不落库。
	VendorCode      string
	UpstreamJobID   string
	Status          MediaJobStatus
	RequestSnapshot MediaJobRequestSnapshot
	Artifact        MediaJobArtifact
	Error           *MediaJobError
	Usage           MediaJobUsage
	CostUsd         float64
	ParamsApplied   []string
	ParamsIgnored   []string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// MediaJobRequestSnapshot 是 request_snapshot_json 的轻量参数元数据（零资源
// 存储：model/prompt/seconds/size/n 等，不存 input_reference 等资源字段）。
// Account/Group scope 字段是创建时从派发上下文（UsageContext + 账户视图
// BoundGroupID 覆盖语义）一次性冻结的记账五元组：任务终态在轮询请求上驱动
// （usage 行身份维度），轮询时派发上下文已不可得，故随行携带（纯元数据，
// 不违零资源存储原则）。
type MediaJobRequestSnapshot struct {
	// Model 是客户端请求里的模型名（统计与展示语义，沿 usage.model）。
	Model string `json:"model,omitempty"`
	// TargetUpstreamModel 是创建时实际发往上游的具体模型名（映射/ canonical
	// 改写后的出站名）。JSON 键按设计契约固定为 snake_case
	// `target_upstream_model`（迁移器与外部核对脚本同键）。历史在途任务没有
	// 该字段，读取时回退 Model（旧行 Model 即出站名，见
	// EffectiveTargetUpstreamModel）。
	TargetUpstreamModel string   `json:"target_upstream_model,omitempty"`
	Prompt              string   `json:"prompt,omitempty"`
	Seconds             *float64 `json:"seconds,omitempty"`
	Size                string   `json:"size,omitempty"`
	N                   int      `json:"n,omitempty"`
	FPS                 *int     `json:"fps,omitempty"`
	Seed                *int64   `json:"seed,omitempty"`
	// Language 是长转写任务的语言提示（M3f，kind=audio_transcription 行；
	// 纯参数元数据）。input_url 不入快照（资源定位指针，沿 video 行不存
	// InputReference 的零存储裁决）。
	Language string `json:"language,omitempty"`
	// MetadataApplied 是唯一扩展通道 metadata 的键名摘要（不含值，设计
	// §5.1 回显）：创建时随快照冻结，任务面/列表的 job 对象回显同一份数据
	//（终态后原始请求不可得）。
	MetadataApplied []string `json:"metadataApplied,omitempty"`
	// MediaPricing / ResolutionTier 是统一媒体计费在创建时冻结的价格快照
	// （非对话媒体统一计费设计 §6.1/AC-018）：终态按此结算，不受中途改价
	// 影响；历史在途任务无此快照时回退当前目录价。MediaPricing 只存模板
	// 元数据（baseUsd/档位倍率），不含任何资源内容。
	MediaPricing   *mediapricing.Pricing `json:"mediaPricing,omitempty"`
	ResolutionTier string                `json:"resolutionTier,omitempty"`
	// ModelMatchMode 是创建请求命中的声明模式（exact/prefix；直连与映射源
	// 共用）。历史快照为空 = NULL。
	ModelMatchMode string `json:"modelMatchMode,omitempty"`
	// PricingModel / PricingStatus / PricingStatusReason 是受理时冻结的
	// 四级计价结论（exact/series/brand/free/unpriced/catalog_error）。终态
	// 按实际计量重新结算金额；catalog_error 允许终态重试一次。
	PricingModel        string `json:"pricingModel,omitempty"`
	PricingStatus       string `json:"pricingStatus,omitempty"`
	PricingStatusReason string `json:"pricingStatusReason,omitempty"`
	// Account scope 五元组（account_access_type=account_authorized 时
	// accountAuthorizationID 必填，否则归一化清空整组——NormalizeUsageRecordInput 规则）。
	AccountAccessType                string `json:"accountAccessType,omitempty"`
	AccountAuthorizationID           string `json:"accountAuthorizationId,omitempty"`
	AccountAuthorizationSourceType   string `json:"accountAuthorizationSourceType,omitempty"`
	AccountAuthorizationSourceTeamID string `json:"accountAuthorizationSourceTeamId,omitempty"`
	// Group scope 五元组（groupAccess=authorized 时 groupAuthorizationID 必填）。
	GroupID                        string `json:"groupId,omitempty"`
	GroupOwnerSystemAccountID      string `json:"groupOwnerSystemAccountId,omitempty"`
	GroupAccessType                string `json:"groupAccessType,omitempty"`
	GroupAuthorizationID           string `json:"groupAuthorizationId,omitempty"`
	GroupAuthorizationSourceType   string `json:"groupAuthorizationSourceType,omitempty"`
	GroupAuthorizationSourceTeamID string `json:"groupAuthorizationSourceTeamId,omitempty"`
}

// EffectiveTargetUpstreamModel 返回本次任务实际出站名：新任务读
// target_upstream_model，历史行回退 model（旧快照只有出站名一列）。
func (s MediaJobRequestSnapshot) EffectiveTargetUpstreamModel() string {
	if target := strings.TrimSpace(s.TargetUpstreamModel); target != "" {
		return target
	}
	return s.Model
}

// ErrMediaJobNotFound 是归属查询单行未命中（GetByIDAndAPIKey / GetByOwnerAndID
// ：不存在或非本人任务）的哨兵错误；链上层按 404 语义渲染，不区分两种情况
// （归属信息不泄露）。
var ErrMediaJobNotFound = errors.New("媒体任务不存在")

// MediaJobsRepo 是 media_jobs 的行仓储。
type MediaJobsRepo struct {
	db  *sql.DB
	now func() time.Time
}

// NewMediaJobsRepo 构造仓储（juhe_business schema 限定 + $n 方言绑定）。
// now 注入时间源（测试可固定）。
func NewMediaJobsRepo(db *sql.DB, now func() time.Time) *MediaJobsRepo {
	if now == nil {
		now = time.Now
	}
	return &MediaJobsRepo{db: db, now: now}
}

func (r *MediaJobsRepo) table() string {
	return "juhe_business.media_jobs"
}

// bind 把 ? 占位改写为 PG $n（与 chainAccountsSelector.bind 同构）。
func (r *MediaJobsRepo) bind(query string) string {
	var out strings.Builder
	index := 1
	for i := 0; i < len(query); i++ {
		if query[i] == '?' {
			out.WriteString("$" + fmt.Sprint(index))
			index++
		} else {
			out.WriteByte(query[i])
		}
	}
	return out.String()
}

// Insert 落一行新任务（受理凭据确立后：2xx + 上游 job id）。ID 由调用方生成
// （对外 id，不用上游 id，媒体设计 §8.2）。
//
// 创建响应即 completed 时调用方已先算好终态 usage/cost，随 INSERT 一次落行
// （设计 §14.4 #2：不依赖 UpdateTerminal 的非终态 WHERE 补写）。
// 受理后落库失败按同请求最多重试 3 次（约 50/200/500ms，仅连接/序列化/
// 资源类可重试 DB 错误；设计 §14.4 #3），仍失败返回原错误由链上层记
// media_job_insert_failed。唯一键冲突视为幂等成功（上一次 INSERT 可能已
// 提交但连接中断）。
func (r *MediaJobsRepo) Insert(ctx context.Context, record MediaJobRecord) error {
	if err := validateMediaJobCost(record.CostUsd); err != nil {
		return err
	}
	now := r.now().UTC()
	snapshotJSON, err := json.Marshal(record.RequestSnapshot)
	if err != nil {
		return fmt.Errorf("编码媒体任务请求快照失败: %w", err)
	}
	artifactJSON, err := json.Marshal(record.Artifact)
	if err != nil {
		return fmt.Errorf("编码媒体任务产物定位失败: %w", err)
	}
	errorJSON, err := marshalMediaJobError(record.Error)
	if err != nil {
		return err
	}
	usageJSON, err := marshalMediaJobUsage(record.Usage)
	if err != nil {
		return err
	}
	applied := marshalStringList(record.ParamsApplied)
	ignored := marshalStringList(record.ParamsIgnored)
	insert := func() error {
		_, err := r.db.ExecContext(ctx, r.bind(`INSERT INTO `+r.table()+` (
			id, kind, api_key_id, owner_system_account_id, account_id,
			upstream_job_id, status, request_snapshot_json, artifact_json, error_json, usage_json,
			cost_usd, params_applied_json, params_ignored_json, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			record.ID, string(record.Kind), record.APIKeyID, record.OwnerSystemAccountID, record.AccountID,
			record.UpstreamJobID, string(record.Status),
			string(snapshotJSON), string(artifactJSON), errorJSON, usageJSON, record.CostUsd,
			applied, ignored, mediaJobTimeLayout(now), mediaJobTimeLayout(now))
		if err != nil {
			return fmt.Errorf("写入媒体任务行失败: %w", err)
		}
		return nil
	}
	err = insert()
	if err == nil || isMediaJobDuplicateKeyError(err) {
		return nil
	}
	if !isRetryableMediaJobInsertError(err) {
		return err
	}
	for _, delay := range []time.Duration{50 * time.Millisecond, 200 * time.Millisecond, 500 * time.Millisecond} {
		if !sleepMediaJobInsertRetry(ctx, delay) {
			return err
		}
		err = insert()
		if err == nil || isMediaJobDuplicateKeyError(err) {
			return nil
		}
		if !isRetryableMediaJobInsertError(err) {
			return err
		}
	}
	return err
}

// validateMediaJobCost 拒绝负值/NaN/Inf 成本（与 UpdateTerminal 同口径）。
func validateMediaJobCost(costUsd float64) error {
	if costUsd < 0 || math.IsNaN(costUsd) || math.IsInf(costUsd, 0) {
		return fmt.Errorf("媒体任务成本非法: %v", costUsd)
	}
	return nil
}

// sleepMediaJobInsertRetry 等待重试间隔；ctx 取消返回 false（不再重试）。
func sleepMediaJobInsertRetry(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// mediaJobSQLState 提取驱动错误的 SQLSTATE（pgx/pgconn 的 PgError 实现）。
type mediaJobSQLState interface {
	SQLState() string
}

// isMediaJobDuplicateKeyError 识别唯一键冲突（SQLSTATE 23505）：同 id 的
// INSERT 已生效，重试视为幂等成功。
func isMediaJobDuplicateKeyError(err error) bool {
	var stateErr mediaJobSQLState
	return errors.As(err, &stateErr) && stateErr.SQLState() == "23505"
}

// isRetryableMediaJobInsertError 识别可重试的连接/序列化/资源类错误：
// SQLSTATE 08（连接）、40（事务回滚/死锁）、53（资源不足）、57（运维干预）；
// database/sql 的 ErrBadConn 与网络超时同样可重试。上下文取消/超时不重试。
func isRetryableMediaJobInsertError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, driver.ErrBadConn) {
		return true
	}
	var stateErr mediaJobSQLState
	if errors.As(err, &stateErr) {
		state := stateErr.SQLState()
		if len(state) >= 2 {
			switch state[:2] {
			case "08", "40", "53", "57":
				return true
			}
		}
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

// UpdateStatus 推进非终态行的轮询状态（含取消置 cancelled）。WHERE 限定
// 当前行仍处非终态（queued/in_progress）：终态行不再被任何非终态写入
// 覆盖（防终态回退——并发轮询/清理与取消竞争时，先落的终态恒胜出）。
// 返回受影响行数：0 表示行已终态（或不存在），本写入未生效；调用方据此
// 决定后续动作（取消面 0 行仍是上游已确认的 204，轮询面 0 行跳过副作用）。
func (r *MediaJobsRepo) UpdateStatus(ctx context.Context, id string, status MediaJobStatus) (int64, error) {
	result, err := r.db.ExecContext(ctx, r.bind(`UPDATE `+r.table()+` SET status = ?, updated_at = ? WHERE id = ? AND status IN ('queued','in_progress')`),
		string(status), mediaJobTimeLayout(r.now().UTC()), id)
	if err != nil {
		return 0, fmt.Errorf("更新媒体任务状态失败: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("读取媒体任务状态更新行数失败: %w", err)
	}
	return affected, nil
}

// UpdateTerminal 终态回填（completed/failed/cancelled/expired）：终态状态、
// 错误摘要、产物定位、usage 终值与终态成本一次落行。costUsd 由链上层按
// usage 终值（OutputVideoSeconds × 秒价）经 pricing 引擎算出传入：completed
// 无秒（usage_missing）或目录未命中传 0（不虚计）；failed/cancelled 恒 0。
// WHERE 限定当前行仍处非终态（NOT IN 终态集）：终态只落一次——并发轮询
// 同 job 双双到达终态（或清理 job 置 expired 与网关终态竞争）时恰好一个
// 写入生效。返回受影响行数：1 = 本次终态确立（调用方仅在此分支入队 usage
// 与计费）；0 = 行已被并发方终态化，本次是重复终态，不得再入队（否则
// 同 job 产生两条 usage 行）。
func (r *MediaJobsRepo) UpdateTerminal(ctx context.Context, id string, status MediaJobStatus, jobError *MediaJobError, artifact MediaJobArtifact, usage MediaJobUsage, costUsd float64) (int64, error) {
	errorJSON, err := marshalMediaJobError(jobError)
	if err != nil {
		return 0, err
	}
	artifactJSON, err := json.Marshal(artifact)
	if err != nil {
		return 0, fmt.Errorf("编码媒体任务终态产物定位失败: %w", err)
	}
	usageJSON, err := marshalMediaJobUsage(usage)
	if err != nil {
		return 0, err
	}
	if costUsd < 0 || math.IsNaN(costUsd) || math.IsInf(costUsd, 0) {
		return 0, fmt.Errorf("媒体任务终态成本非法: %v", costUsd)
	}
	result, err := r.db.ExecContext(ctx, r.bind(`UPDATE `+r.table()+` SET status = ?, error_json = ?, artifact_json = ?, usage_json = ?, cost_usd = ?, updated_at = ? WHERE id = ? AND status NOT IN ('completed','failed','cancelled','expired')`),
		string(status), errorJSON, string(artifactJSON), usageJSON, costUsd, mediaJobTimeLayout(r.now().UTC()), id)
	if err != nil {
		return 0, fmt.Errorf("回填媒体任务终态失败: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("读取媒体任务终态回填行数失败: %w", err)
	}
	return affected, nil
}

// UpdateTerminalRequestSnapshot 把终态重试成功后的计价结论/模板写回请求快照
// （目标契约 §83：受理时 catalog_error，终态按同一 resolver 重试成功则结算并
// 更新快照）。只更新 request_snapshot_json，不改终态/成本列；行必须已是终态
// （正常情况下刚由 UpdateTerminal 写入），避免覆盖在途状态。
func (r *MediaJobsRepo) UpdateTerminalRequestSnapshot(ctx context.Context, id string, snapshot MediaJobRequestSnapshot) error {
	snapshotJSON, err := json.Marshal(snapshot)
	if err != nil {
		return fmt.Errorf("编码媒体任务请求快照失败: %w", err)
	}
	_, err = r.db.ExecContext(ctx, r.bind(`UPDATE `+r.table()+` SET request_snapshot_json = ?, updated_at = ? WHERE id = ? AND status IN ('completed','failed','cancelled','expired')`),
		string(snapshotJSON), mediaJobTimeLayout(r.now().UTC()), id)
	if err != nil {
		return fmt.Errorf("更新媒体任务请求快照失败: %w", err)
	}
	return nil
}

// GetByIDAndAPIKey 按 id + 归属 API Key 取行（外部 /v1 任务面 Key 级隔离，
// 媒体设计 §8.2）。未命中（不存在或非本 Key）返回 ErrMediaJobNotFound。
func (r *MediaJobsRepo) GetByIDAndAPIKey(ctx context.Context, id, apiKeyID string) (*MediaJobRecord, error) {
	rows, err := r.query(ctx, `WHERE mj.id = ? AND mj.api_key_id = ?`, id, apiKeyID, 1, 0)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ErrMediaJobNotFound
	}
	return rows[0], nil
}

// GetManagementByID 按 id 取单行全量（管理面详情端点消费：无归属过滤，
// 行解码与列表查询同源）。未命中返回 ErrMediaJobNotFound。
func (r *MediaJobsRepo) GetManagementByID(ctx context.Context, id string) (*MediaJobRecord, error) {
	rows, err := r.query(ctx, `WHERE mj.id = ?`, id, 1, 0)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ErrMediaJobNotFound
	}
	return rows[0], nil
}

// ListByAPIKey 按归属 API Key 倒序分页（外部 GET /v1/video/generations 列表消费，Key 级
// 隔离；kind 过滤由 ListByAPIKeyAndKind 承载——/v1/video/generations 与 /v1/audio/jobs
// 列表互不混行，M3f 起按 kind 泛化）。
func (r *MediaJobsRepo) ListByAPIKey(ctx context.Context, apiKeyID string, limit, offset int) ([]*MediaJobRecord, error) {
	return r.listByAPIKeyWhere(ctx, apiKeyID, "", limit, offset)
}

// ListByAPIKeyAndKind 按归属 API Key + 任务种类倒序分页（外部 GET /v1/video/generations
// 与 GET /v1/audio/jobs 列表消费：kind 空串 = 不过滤）。
func (r *MediaJobsRepo) ListByAPIKeyAndKind(ctx context.Context, apiKeyID string, kind MediaJobKind, limit, offset int) ([]*MediaJobRecord, error) {
	return r.listByAPIKeyWhere(ctx, apiKeyID, string(kind), limit, offset)
}

func (r *MediaJobsRepo) listByAPIKeyWhere(ctx context.Context, apiKeyID, kind string, limit, offset int) ([]*MediaJobRecord, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	if strings.TrimSpace(kind) == "" {
		return r.query(ctx, `WHERE mj.api_key_id = ?`, apiKeyID, limit, offset)
	}
	return r.query(ctx, `WHERE mj.api_key_id = ? AND mj.kind = ?`, apiKeyID, kind, limit, offset)
}

// ListExpired 取超过保留 TTL 的行（清理 job 消费：置 expired / 删行；清理
// 任务属下一任务，本仓储只提供查询）。created_at 早于 before 的行命中。
func (r *MediaJobsRepo) ListExpired(ctx context.Context, before time.Time, limit int) ([]*MediaJobRecord, error) {
	if limit <= 0 {
		limit = 100
	}
	return r.query(ctx, `WHERE mj.created_at < ?`, mediaJobTimeLayout(before.UTC()), limit, 0)
}

// MediaJobListQuery 是管理面任务列表的查询参数（GET /__aisys__/api/media-jobs
// 消费；空串 = 不过滤）。OwnerSystemAccountID 是按任务归属系统账户
// （media_jobs.owner_system_account_id）的过滤：管理面按用户筛选与用户面钉死
// 调用者共用同一条件（历史免 Key 直调计划起直接按 owner 列判定，不经
// api_keys join 推导）。
type MediaJobListQuery struct {
	Status               string
	Kind                 string
	APIKeyID             string
	AccountID            string
	OwnerSystemAccountID string
	Limit                int
	Offset               int
}

// ListManagement 管理面分页查询（状态/种类/归属 Key/归属账户/属主用户过滤 +
// 倒序 created_at），返回行集与同条件总数（分页 envelope 的 total）。
func (r *MediaJobsRepo) ListManagement(ctx context.Context, query MediaJobListQuery) ([]*MediaJobRecord, int, error) {
	if query.Limit <= 0 || query.Limit > 100 {
		query.Limit = 20
	}
	if query.Offset < 0 {
		query.Offset = 0
	}
	where, args := r.mediaJobManagementWhere(query)
	total := 0
	if err := r.db.QueryRowContext(ctx, r.bind(`SELECT COUNT(*) FROM `+r.table()+` mj `+where), args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计媒体任务行失败: %w", err)
	}
	rows, err := r.query(ctx, where, append(args, query.Limit, query.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

// GetByOwnerAndID 按 id + 归属属主取单行（用户面详情消费：owner 是当前登录
// 用户，直接按 media_jobs.owner_system_account_id 判定——不经 api_keys join
// 推导（历史免 Key 直调计划确立的归属口径，该内部通道已退役）；跨属主与
// 未命中同样返回 ErrMediaJobNotFound，不泄露存在性）。
func (r *MediaJobsRepo) GetByOwnerAndID(ctx context.Context, id, ownerSystemAccountID string) (*MediaJobRecord, error) {
	owner := strings.TrimSpace(ownerSystemAccountID)
	if owner == "" {
		return nil, ErrMediaJobNotFound
	}
	rows, err := r.query(ctx, `WHERE mj.id = ? AND mj.owner_system_account_id = ?`, id, owner, 1, 0)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ErrMediaJobNotFound
	}
	return rows[0], nil
}

// mediaJobManagementWhere 构造管理面过滤 WHERE 片段（参数顺序与占位一致；
// 列名带 mj 别名——查询已 LEFT JOIN accounts，accounts 同名列不限定会歧义）。
func (r *MediaJobsRepo) mediaJobManagementWhere(query MediaJobListQuery) (string, []any) {
	conditions := []string{}
	args := []any{}
	if status := strings.TrimSpace(query.Status); status != "" {
		conditions = append(conditions, "mj.status = ?")
		args = append(args, status)
	}
	if kind := strings.TrimSpace(query.Kind); kind != "" {
		conditions = append(conditions, "mj.kind = ?")
		args = append(args, kind)
	}
	if apiKeyID := strings.TrimSpace(query.APIKeyID); apiKeyID != "" {
		conditions = append(conditions, "mj.api_key_id = ?")
		args = append(args, apiKeyID)
	}
	if accountID := strings.TrimSpace(query.AccountID); accountID != "" {
		conditions = append(conditions, "mj.account_id = ?")
		args = append(args, accountID)
	}
	if owner := strings.TrimSpace(query.OwnerSystemAccountID); owner != "" {
		conditions = append(conditions, "mj.owner_system_account_id = ?")
		args = append(args, owner)
	}
	if len(conditions) == 0 {
		return "", nil
	}
	return "WHERE " + strings.Join(conditions, " AND "), args
}

// query 是共用的行读取（WHERE 片段 + 分页；倒序 created_at DESC, id DESC 稳定
// 排序）。args 尾部两个整数是 LIMIT / OFFSET（管理面查询与归属过滤共用）。
// LEFT JOIN accounts 水合连接驱动/name（B4① 拆除 provider_code 列后读面
// 唯一身份来源；revision 45 起 vendor_code 列已删，别名 vendor_code 的值源
// 换 connection_driver_code，CHECK 曾强制两者恒等；详情展示账户名称）；LEFT JOIN api_keys 水合 Key 名称（用户
// 面展示名称而非内部 ID）。账户/Key 删除后任务行仍存在，LEFT JOIN 空值回空
// 串。JSON 列解码失败按坏行跳过（行级容错：单行损坏不拖垮列表/轮询）。
func (r *MediaJobsRepo) query(ctx context.Context, where string, args ...any) ([]*MediaJobRecord, error) {
	stmt := `SELECT mj.id, mj.kind, mj.api_key_id, mj.owner_system_account_id, mj.account_id,
		COALESCE(acc.connection_driver_code, '') AS vendor_code, COALESCE(acc.name, '') AS account_name,
		COALESCE(ak.name, '') AS api_key_name,
		mj.upstream_job_id, mj.status, mj.request_snapshot_json, mj.artifact_json, mj.error_json, mj.usage_json, mj.cost_usd,
		mj.params_applied_json, mj.params_ignored_json, mj.created_at, mj.updated_at
		FROM ` + r.table() + ` mj
		LEFT JOIN ` + r.accountsTable() + ` acc ON acc.id = mj.account_id
		LEFT JOIN ` + r.apiKeysTable() + ` ak ON ak.id = mj.api_key_id
		` + where + ` ORDER BY mj.created_at DESC, mj.id DESC LIMIT ? OFFSET ?`
	return r.scanRows(ctx, r.bind(stmt), args...)
}

// accountsTable 是 vendor/名称水合 JOIN 的 accounts 表名（与 media_jobs 同
// schema 限定）。
func (r *MediaJobsRepo) accountsTable() string {
	return "juhe_business.accounts"
}

// apiKeysTable 是 Key 名称水合 JOIN 的 api_keys 表名（与 media_jobs 同
// schema 限定）。
func (r *MediaJobsRepo) apiKeysTable() string {
	return "juhe_business.api_keys"
}

// scanRows 执行语句并解码行集（query/selectRows 共用）。
func (r *MediaJobsRepo) scanRows(ctx context.Context, stmt string, args ...any) ([]*MediaJobRecord, error) {
	dbRows, err := r.db.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, fmt.Errorf("查询媒体任务行失败: %w", err)
	}
	defer dbRows.Close()
	var out []*MediaJobRecord
	for dbRows.Next() {
		var (
			record                                           MediaJobRecord
			kind, status                                     string
			snapshotJSON, artifactJSON, errorJSON, usageJSON string
			appliedJSON, ignoredJSON, createdAt, updatedAt   string
		)
		if err := dbRows.Scan(&record.ID, &kind, &record.APIKeyID, &record.OwnerSystemAccountID, &record.AccountID,
			&record.VendorCode, &record.AccountName, &record.APIKeyName,
			&record.UpstreamJobID, &status, &snapshotJSON, &artifactJSON, &errorJSON, &usageJSON,
			&record.CostUsd,
			&appliedJSON, &ignoredJSON, &createdAt, &updatedAt); err != nil {
			return nil, fmt.Errorf("读取媒体任务行失败: %w", err)
		}
		record.Kind = MediaJobKind(kind)
		record.Status = MediaJobStatus(status)
		if err := json.Unmarshal([]byte(snapshotJSON), &record.RequestSnapshot); err != nil {
			continue
		}
		if err := json.Unmarshal([]byte(artifactJSON), &record.Artifact); err != nil {
			continue
		}
		if strings.TrimSpace(errorJSON) != "" && errorJSON != "{}" {
			var jobError MediaJobError
			if err := json.Unmarshal([]byte(errorJSON), &jobError); err == nil && (jobError.Code != "" || jobError.Message != "") {
				record.Error = &jobError
			}
		}
		if err := unmarshalMediaJobUsage(usageJSON, &record.Usage); err != nil {
			continue
		}
		record.ParamsApplied = unmarshalStringList(appliedJSON)
		record.ParamsIgnored = unmarshalStringList(ignoredJSON)
		record.CreatedAt = parseMediaJobTime(createdAt)
		record.UpdatedAt = parseMediaJobTime(updatedAt)
		out = append(out, &record)
	}
	if err := dbRows.Err(); err != nil {
		return nil, fmt.Errorf("遍历媒体任务行失败: %w", err)
	}
	return out, nil
}

// marshalMediaJobError 编码终态错误摘要（空错误 → "{}"）。
func marshalMediaJobError(jobError *MediaJobError) (string, error) {
	if jobError == nil {
		return "{}", nil
	}
	encoded, err := json.Marshal(jobError)
	if err != nil {
		return "", fmt.Errorf("编码媒体任务错误摘要失败: %w", err)
	}
	return string(encoded), nil
}

// marshalMediaJobUsage 编码 usage_json：结构化字段（output_video_seconds /
// audio_input_seconds）+ Raw 原样保留（厂商原生用量字段，openai 无）。
func marshalMediaJobUsage(usage MediaJobUsage) (string, error) {
	payload := map[string]any{}
	// 先铺 Raw，再由结构化字段覆盖：Raw 里同名的历史/厂商键不得遮蔽网关
	// 已归一的事实（unmarshal 会删除这些保留键，这里仍显式保证优先级）。
	for key, value := range usage.Raw {
		payload[key] = value
	}
	if usage.OutputVideoSeconds != nil {
		payload["output_video_seconds"] = *usage.OutputVideoSeconds
	}
	if usage.AudioInputSeconds != nil {
		payload["audio_input_seconds"] = *usage.AudioInputSeconds
	}
	if usage.ResolutionTier != "" {
		payload["resolution_tier"] = usage.ResolutionTier
	}
	if len(payload) == 0 {
		return "{}", nil
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("编码媒体任务用量失败: %w", err)
	}
	return string(encoded), nil
}

func unmarshalMediaJobUsage(raw string, usage *MediaJobUsage) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return nil
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return err
	}
	if seconds, ok := payload["output_video_seconds"].(float64); ok {
		value := seconds
		usage.OutputVideoSeconds = &value
		delete(payload, "output_video_seconds")
	}
	if seconds, ok := payload["audio_input_seconds"].(float64); ok {
		value := seconds
		usage.AudioInputSeconds = &value
		delete(payload, "audio_input_seconds")
	}
	if tier, ok := payload["resolution_tier"].(string); ok {
		usage.ResolutionTier = tier
		delete(payload, "resolution_tier")
	}
	if len(payload) > 0 {
		usage.Raw = payload
	}
	return nil
}

func marshalStringList(values []string) string {
	if len(values) == 0 {
		return "[]"
	}
	encoded, _ := json.Marshal(values)
	return string(encoded)
}

func unmarshalStringList(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[]" || trimmed == "null" {
		return nil
	}
	var values []string
	if err := json.Unmarshal([]byte(trimmed), &values); err != nil {
		return nil
	}
	return values
}

// mediaJobTimeLayout / parseMediaJobTime：毫秒 RFC3339 UTC 文本（与链侧
// nowIso 同构）的文本列编解码。
func mediaJobTimeLayout(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func parseMediaJobTime(value string) time.Time {
	if parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(value)); err == nil {
		return parsed
	}
	return time.Time{}
}
