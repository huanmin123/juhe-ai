// Package upgradepipeline 实现 `maintenance upgrade` 的编排引擎
// （升级兼容与迁移账本设计 §5/§9）。本包只含与具体迁移无关的机制：步骤
// 契约、账本读写、报告与退出码、执行序列、advisory 锁、输出捕获。28 个具体
// 步骤的注册表在 cmd/juhe-ai-maintenance（upgrade_steps.go）——步骤 Apply
// 复用各一次性命令的既有内部函数，那些函数在 package main，不能被本包 import。
//
// P2 起结构收敛分相（§7.3）：加法相（步骤 10）→ 数据步骤（12）→ 破坏相
// （13）；rollback 判定为语句级——加法相失败 binary-only，破坏相开始执行后
// backup-required。
package upgradepipeline

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
)

// Target 是步骤的作用库（§8.3）。j3a/account_balance 落 juhe_jobs schema、
// j3b 落 juhe_j3b（单库多 schema 事实，§8.3 映射表）。
type Target string

const (
	TargetPrimary        Target = "primary"
	TargetJ3A            Target = "j3a"
	TargetJ3B            Target = "j3b"
	TargetAccountBalance Target = "account_balance"
)

// SchemaForTarget 返回 target 首次 Apply 前需要确保存在的 schema（§8.3：
// CREATE SCHEMA IF NOT EXISTS，已存在时 no-op 不改 owner）。primary 的 schema
// 由 EnsurePostgres 自建，返回空串。
func (t Target) SchemaForTarget() string {
	switch t {
	case TargetJ3A, TargetAccountBalance:
		return "juhe_jobs"
	case TargetJ3B:
		return "juhe_j3b"
	default:
		return ""
	}
}

// Detail 是步骤 Apply 的结果载荷，进入账本 detail_json 与报告。
type Detail map[string]any

// Step 是注册表条目契约（§8.1）。Satisfied 与 Verify 必须与 Apply 的达成
// 判据严格同源——实现上二者共同委托同一个 check 函数（§8.1 注释）。
type Step struct {
	Revision    int64
	ID          string
	Title       string
	Target      Target
	Destructive bool
	// RequiredBeforeStartup 标记「新二进制运行时直接依赖其数据迁移结果」的
	// 破坏性步骤：expand 相不得跳过它后直接放行新二进制（否则新代码会在未
	// 迁移的旧配置/数据上运行）。纯清理型破坏性步骤保持 false，可延后到
	// contract 执行。
	RequiredBeforeStartup bool
	ImplVersion           int
	// Preflight 在 Satisfied 判定之后、MarkRunning 之前执行，只读复算迁移
	// 差异并比对 manifest 哈希；失败不得写账本或业务表，报告保持 binary-only
	// 回退口径（旧二进制可直接启动）。为空表示该步骤不需要前置复算。
	Preflight func(ctx context.Context, env Env) error
	// Satisfied 只看库内事实，独立于账本求值；为真时 upgrade 记账 adopted
	// 而不执行 Apply。
	Satisfied func(ctx context.Context, env Env) (bool, error)
	// Apply 必须幂等：重复执行零写入或写等值结果；中断后可从头重跑。
	Apply func(ctx context.Context, env Env) (Detail, error)
	// Verify 在 Apply 之后执行；不通过则 upgrade 停止（exit 3）。
	Verify func(ctx context.Context, env Env) error
	// DestructiveTargets 声明该步骤 Apply 将要 DROP 的对象（表/列），供
	// print-destructive-targets 合并披露与发布窗定向备份取数。步骤 Apply 是
	// Go 代码，无法像 ensure 清单那样构建期解析，破坏性步骤必须在此声明式
	// 登记（2026-12-08 rev45 起；ensure 清单目标仍由
	// schema.DestructiveTargets() 构建期提取，不在此重复）。
	DestructiveTargets []schema.DestructiveTarget
}

// Env 是步骤执行环境（步骤内自开连接；一次性 CLI 允许连接churn）。
type Env struct {
	PrimaryDSN   string
	Secret       string
	ManifestPath string
}

// Checksum 按 §7.4：sha256(step_id|revision|target|title|destructive)。
// 实现体的漂移由 ImplVersion 检测（§7.4），checksum 不承载该职责。
func (s Step) Checksum() string {
	hash := sha256.New()
	fmt.Fprintf(hash, "%s|%d|%s|%s|%t", s.ID, s.Revision, string(s.Target), s.Title, s.Destructive)
	return "sha256:" + hex.EncodeToString(hash.Sum(nil))
}

// ---------- 报告（§9.3） ----------

type binaryIdentity struct {
	Version        string `json:"version"`
	Commit         string `json:"commit"`
	SchemaRevision int64  `json:"schemaRevision"`
}

// newBinaryIdentity 组装报告中的构建身份（§9.3）：version/commit/schemaRevision
// 三项同源。commit 由命令层从 version.Commit 注入；历史实现对空导致报告
// 恒为 commit:""（2026-11-07 dev 验证发现）。
func newBinaryIdentity(opts Options) binaryIdentity {
	return binaryIdentity{
		Version:        opts.AppVersion,
		Commit:         opts.AppCommit,
		SchemaRevision: int64(contracts.SchemaRevision),
	}
}

type databaseState struct {
	SchemaRevision int64  `json:"schemaRevision"`
	AppliedSteps   int64  `json:"appliedSteps"`
	Digest         string `json:"schemaDigest,omitempty"`
	// ShapeDrift 是 §9.4-6/§9.6 检测结果（T84-3）：库内实际形态指纹与账本
	// 上次记录不一致——手工 DDL 或上次升级中断，升级按当前形态收敛。
	SchemaShapeDrift bool `json:"schemaShapeDrift,omitempty"`
}

type pendingStep struct {
	Revision    int64  `json:"revision"`
	StepID      string `json:"stepId"`
	Title       string `json:"title"`
	Target      string `json:"target"`
	Destructive bool   `json:"destructive"`
	Status      string `json:"status"` // absent | running | outdated-impl
}

type adoptStep struct {
	Revision int64  `json:"revision"`
	StepID   string `json:"stepId"`
	Reason   string `json:"reason"`
}

type executedStep struct {
	Revision   int64  `json:"revision"`
	Status     string `json:"status"` // applied | adopted | failed
	DurationMs int64  `json:"durationMs,omitempty"`
	Error      string `json:"error,omitempty"`
}

type postflightCheck struct {
	Name string `json:"name"`
	OK   bool   `json:"ok"`
}

type estimateInfo struct {
	ApplySteps                  int `json:"applySteps"`
	ApplyUpperBoundMinutes      int `json:"applyUpperBoundMinutes"`
	StructuralUpperBoundMinutes int `json:"structuralUpperBoundMinutes"`
	TotalUpperBoundMinutes      int `json:"totalUpperBoundMinutes"`
}

type planInfo struct {
	Pending                  []pendingStep `json:"pending"`
	Adopt                    []adoptStep   `json:"adopt"`
	DestructiveDDLStatements int           `json:"destructiveDDLStatements"`
	// SkippedDestructive 列出 expand 相因分相规则跳过、仍需后续 contract
	// 执行的破坏性步骤（T213/非对话媒体批 P0：避免「schema_state 已到最新」
	// 被误读为全部迁移已完成）。RequiredBeforeStartup 命中时直接 blocked，
	// 不会出现在本列表。
	SkippedDestructive []pendingStep `json:"skippedDestructive,omitempty"`
}

type postflightInfo struct {
	OK     bool              `json:"ok"`
	Checks []postflightCheck `json:"checks"`
}

// Report 是 stdout 单行 JSON（§9.3）。字段存在性由 omitempty 与场景装配共同
// 保证；连接不可达/旗标解析失败路径不产出报告（命令层 stderr + exit）。
type Report struct {
	Driver                string         `json:"driver"`
	Phase                 string         `json:"phase,omitempty"`
	OnlineSafe            bool           `json:"onlineSafe"`
	CompatibleBinaryRange string         `json:"compatibleBinaryRange,omitempty"`
	Binary                binaryIdentity `json:"binary"`
	Database              databaseState  `json:"database"`
	Plan                  planInfo       `json:"plan"`
	Estimate              estimateInfo   `json:"estimate"`
	// SecretVerified 是 §9.4-8 KCV 结果（T84-1）：true=库内密文试解密通过；
	// false=无可试解密载体（fresh/无密文行，KCV 跳过披露）或校验失败（此时
	// result=blocked）；nil=本次运行不使用 secret（不要求 secret 的路径）。
	SecretVerified *bool           `json:"secretVerified,omitempty"`
	Executed       []executedStep  `json:"executed,omitempty"`
	Postflight     *postflightInfo `json:"postflight,omitempty"`
	Rollback       string          `json:"rollback"`
	Result         string          `json:"result"`
}

// Result 取值与退出码映射（§9.2/§9.3）：planned/up-to-date/upgraded→0，
// blocked→3，failed→1 或 3。
const (
	ResultPlanned  = "planned"
	ResultUpToDate = "up-to-date"
	ResultUpgraded = "upgraded"
	ResultBlocked  = "blocked"
	ResultFailed   = "failed"
)

// Rollback 等级（§14）：本次运行已发生破坏性写 → backup-required。
const (
	RollbackBinaryOnly     = "binary-only"
	RollbackBackupRequired = "backup-required"
)

// ---------- 退出码（§9.2） ----------

const (
	ExitOK             = 0
	ExitRuntimeFailure = 1
	ExitUsage          = 2
	ExitNeedsHuman     = 3
)

// ---------- 选项与运行 ----------

// UpgradePhase 选择 upgrade 的迁移相（多节点发布设计 §6.1/§6.2）。
type UpgradePhase string

const (
	PhaseAll      UpgradePhase = "all"
	PhaseExpand   UpgradePhase = "expand"
	PhaseContract UpgradePhase = "contract"
)

type Options struct {
	PrimaryDSN         string
	Secret             string
	ManifestPath       string
	DryRun             bool
	StopWriteConfirmed bool
	BackupConfirmed    bool
	Phase              UpgradePhase
	Online             bool
	OldWritersDrained  bool
	StepTimeout        time.Duration // 钳制 1m..4h（命令层钳制后传入）
	AppVersion         string
	AppCommit          string           // 构建 commit（报告 binary.commit；命令层取 version.Commit）
	Now                func() time.Time // 测试注入；nil 用 time.Now
}

// outcome 是 Run 的返回：报告与 stderr 摘要恒备（连接不可达时 report 为 nil，
// 命令层只输出 stderr 摘要），exitCode 按 §9.2。
type outcome struct {
	ExitCode int
	Report   *Report
	Stderr   string
}

// Run 执行 §9.4 序列（P1 形态：EnsureAll 单次）。
func Run(ctx context.Context, opts Options, steps []Step) outcome {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	phase := opts.Phase
	onlineSafe := phase == PhaseExpand && opts.Online
	if phase == "" {
		phase = PhaseAll
	}
	switch phase {
	case PhaseAll, PhaseExpand, PhaseContract:
	default:
		return outcome{ExitCode: ExitUsage, Stderr: "upgrade phase 必须是 all|expand|contract"}
	}
	steps = sortStepsByRevision(steps)
	phaseSteps := filterStepsForPhase(steps, phase)
	if err := validateRegistry(steps); err != nil {
		return outcome{ExitCode: ExitRuntimeFailure, Stderr: err.Error()}
	}
	report := &Report{
		Driver:     "postgres",
		Phase:      string(phase),
		OnlineSafe: phase == PhaseExpand && opts.Online,
		Binary:     newBinaryIdentity(opts),
		Plan: planInfo{
			Pending:                  []pendingStep{},
			Adopt:                    []adoptStep{},
			DestructiveDDLStatements: schema.PostgresDestructiveStatementCount(),
		},
		Estimate: estimateInfo{StructuralUpperBoundMinutes: 60},
		Rollback: RollbackBinaryOnly,
	}
	warnNotes := "" // 非致命 WARN（§9.4-6 形态漂移等）：并入全部出口的 stderr。
	fail := func(result string, code int, message string, withReport bool) outcome {
		report.Result = result
		out := outcome{ExitCode: code, Stderr: warnNotes + message}
		if withReport {
			out.Report = report
		}
		return out
	}

	// 2. 连接 primary（不可达：无报告，stderr 摘要 + exit 1）。
	db, err := sql.Open("pgx", opts.PrimaryDSN)
	if err == nil {
		err = db.PingContext(ctx)
	}
	if err != nil {
		return outcome{ExitCode: ExitRuntimeFailure,
			Stderr: fmt.Sprintf("主库连接不可达: %v", err)}
	}
	defer db.Close()

	// failRefresh 在失败出口前重读 schema_state 投影（T254）：升级中途已推进的
	// 进度必须如实进入报告 database.schemaRevision，不能停留在运行起点值。
	failRefresh := func(result string, code int, message string) outcome {
		if state, stateErr := ReadSchemaState(ctx, db); stateErr == nil {
			report.Database.SchemaRevision = state.Revision
		}
		return fail(result, code, message, true)
	}

	// raiseMinReadable 在破坏性步骤产生/确认破坏性形态前把
	// min_readable_binary_revision 单调抬到本批 SchemaRevision（T254）；行不存在
	// （fresh 库尚无完成态行）时 no-op——此时账本已足以阻断任何二进制启动。
	raiseMinReadable := func() error {
		raised, raiseErr := RaiseMinReadableBinaryRevision(ctx, db, int64(contracts.SchemaRevision))
		if raiseErr != nil {
			return raiseErr
		}
		if raised {
			report.CompatibleBinaryRange = fmt.Sprintf("%d..%d",
				int64(contracts.SchemaRevision), int64(contracts.SchemaRevision))
		}
		return nil
	}

	// 3. advisory 锁（§9.5）：会话级，全程持有；2s 快失败。
	unlock, err := acquireUpgradeLock(ctx, db)
	if err != nil {
		return fail(ResultFailed, ExitRuntimeFailure, err.Error(), true)
	}
	defer unlock()

	// 4. 读账本（表或行缺失按 0 处理；账本 DDL 的创建延迟到确认门禁之后——
	// §9.4-7 dry-run 与缺确认路径全程零写入）。
	state, err := ReadSchemaState(ctx, db)
	if err != nil {
		return fail(ResultFailed, ExitRuntimeFailure, err.Error(), true)
	}
	rows, err := ReadMigrations(ctx, db)
	if err != nil {
		return fail(ResultFailed, ExitRuntimeFailure, err.Error(), true)
	}
	// T84-2（§7.4）：账本 checksum 读取侧闭环——账本行与本二进制注册表同
	// revision 的 checksum 不一致即「同 revision 步骤被改名/改目标」的篡改或
	// 意外改动，blocked 交人工处置，禁止静默覆盖吞掉证据。
	if err := verifyLedgerChecksums(rows, steps); err != nil {
		return fail(ResultBlocked, ExitNeedsHuman, err.Error(), true)
	}
	dbRevision := state.Revision
	stepMax := int64(0)
	appliedSteps := int64(0)
	for revision, row := range rows {
		if revision > stepMax {
			stepMax = revision
		}
		if row.Status == "applied" {
			appliedSteps++
		}
	}
	report.Database = databaseState{
		SchemaRevision: dbRevision,
		AppliedSteps:   appliedSteps,
		Digest:         schema.PostgresSchemaDigest(),
	}
	stateMinReadable := state.MinReadableBinaryRevision
	if stateMinReadable == 0 {
		stateMinReadable = dbRevision
	}
	report.CompatibleBinaryRange = fmt.Sprintf("%d..%d", stateMinReadable, contracts.SchemaRevision)
	env := Env{PrimaryDSN: opts.PrimaryDSN, Secret: opts.Secret, ManifestPath: opts.ManifestPath}

	// T84-3（§9.4-6/§9.6）：库内实际形态指纹比对（只读，计划期执行）。账本
	// 上次记录为 actual 口径时与当前库形态比对——不一致 = 手工 DDL 或上次
	// 升级中断；WARN 不阻断（升级本就按当前形态收敛，§9.6 自改用户提示）。
	// 旧口径值（代码 DDL 清单哈希，无前缀）跳过比对，写新值后完成口径迁移。
	if state.Digest != "" && schema.ShapeDigestIsActualShape(state.Digest) && dbRevision > 0 {
		actual, digestErr := schema.PostgresActualShapeDigest(ctx, db)
		if digestErr != nil {
			return fail(ResultFailed, ExitRuntimeFailure, "库形态指纹计算失败: "+digestErr.Error(), true)
		}
		if actual != state.Digest {
			report.Database.SchemaShapeDrift = true
			warnNotes += "[WARN] 库结构形态与账本上次记录不一致（手工 DDL 或上次升级中断）；本次升级将按当前形态收敛，请确认手工改动是否需保留。\n"
		}
	}

	// 5. 方向校验：库领先于二进制（state 或账本任一）即 blocked。
	if dbRevision > int64(contracts.SchemaRevision) || stepMax > int64(contracts.SchemaRevision) {
		return fail(ResultBlocked, ExitNeedsHuman,
			"数据库结构版本高于本二进制（dbRevision="+fmtInt(dbRevision)+
				", stepMax="+fmtInt(stepMax)+", binary="+fmtInt(int64(contracts.SchemaRevision))+
				"）：请升级二进制后再执行 upgrade", true)
	}

	// 5.1 expand 分相不得静默：跳过破坏性步骤时把清单写入报告并 WARN；
	// 其中「新二进制运行时直接依赖」的数据迁移（RequiredBeforeStartup）在
	// expand 中直接 blocked——否则 schema_state 随加法相推进到最新，启动门禁
	// 会误判迁移全部完成，新二进制在未迁移数据上运行（T213 revision 25 单 IP
	// 并发限制即此类：跳过会让所有 Key 落默认 -1，旧分组限制静默失效）。
	destructivePending, err := pendingDestructiveSteps(ctx, env, steps, rows)
	if err != nil {
		return fail(ResultFailed, ExitRuntimeFailure, err.Error(), true)
	}
	if phase == PhaseExpand && len(destructivePending) > 0 {
		skipped := make([]pendingStep, 0, len(destructivePending))
		blocking := make([]string, 0, len(destructivePending))
		for _, step := range destructivePending {
			status := "absent"
			if row, exists := rows[step.Revision]; exists {
				status = "outdated-impl"
				if row.Status == "running" {
					status = "running"
				}
			}
			skipped = append(skipped, pendingStep{
				Revision: step.Revision, StepID: step.ID, Title: step.Title,
				Target: string(step.Target), Destructive: step.Destructive, Status: status,
			})
			if step.RequiredBeforeStartup {
				blocking = append(blocking, fmt.Sprintf("revision %d %s", step.Revision, step.ID))
			}
		}
		report.Plan.SkippedDestructive = skipped
		if len(blocking) > 0 {
			return fail(ResultBlocked, ExitNeedsHuman,
				"expand 不能跳过启动前必需的数据迁移："+strings.Join(blocking, "；")+
					"。请改用 upgrade --phase=all（停写 + 备份）在同一窗口完成。", true)
		}
		ids := make([]string, 0, len(skipped))
		for _, item := range skipped {
			ids = append(ids, fmt.Sprintf("revision %d %s", item.Revision, item.StepID))
		}
		warnNotes += fmt.Sprintf("[WARN] expand 跳过 %d 个破坏性步骤（%s），需由后续 upgrade --phase=contract 执行；schema_state 推进只代表加法相完成，不代表全部迁移完成。\n",
			len(skipped), strings.Join(ids, "；"))
	}

	// 6. 计划（只读求值，不写账本）。只列本 phase 的步骤。
	pending := []stepWithRow{}
	for _, step := range phaseSteps {
		row, exists := rows[step.Revision]
		status := "absent"
		if exists {
			if row.Status == "applied" && row.ImplVersion >= step.ImplVersion {
				continue // 已完成
			}
			if row.Status == "running" {
				status = "running"
			} else {
				status = "outdated-impl"
			}
		}
		report.Plan.Pending = append(report.Plan.Pending, pendingStep{
			Revision: step.Revision, StepID: step.ID, Title: step.Title,
			Target: string(step.Target), Destructive: step.Destructive, Status: status,
		})
		pending = append(pending, stepWithRow{step: step})
	}
	needsApply := false
	adopted := map[int64]bool{}
	for _, item := range pending {
		satisfied, err := item.step.Satisfied(ctx, env)
		if err != nil {
			return fail(ResultFailed, ExitRuntimeFailure,
				fmt.Sprintf("步骤 %s Satisfied 求值失败: %v", item.step.ID, err), true)
		}
		if satisfied {
			adopted[item.step.Revision] = true
			report.Plan.Adopt = append(report.Plan.Adopt, adoptStep{
				Revision: item.step.Revision, StepID: item.step.ID, Reason: "satisfied"})
		} else {
			needsApply = true
		}
	}
	// §9.3：pending 与 adopt 互斥（pending 只列「将执行 Apply」的步骤）。
	filtered := report.Plan.Pending[:0]
	for _, item := range report.Plan.Pending {
		if !adopted[item.Revision] {
			filtered = append(filtered, item)
		}
	}
	report.Plan.Pending = filtered
	report.Estimate = estimateInfo{
		ApplySteps:                  needsApplyCount(pending, report.Plan.Adopt),
		ApplyUpperBoundMinutes:      needsApplyCount(pending, report.Plan.Adopt) * minutes(opts.StepTimeout),
		StructuralUpperBoundMinutes: 60,
		TotalUpperBoundMinutes:      needsApplyCount(pending, report.Plan.Adopt)*minutes(opts.StepTimeout) + 60,
	}

	// 7. dry-run：输出计划并退出（只读）。all 保持旧 blocked/3 语义；
	// expand/contract 输出本 phase 计划并返回 planned/0，供发布预演。
	if opts.DryRun {
		if phase == PhaseAll && (dbRevision < int64(contracts.SchemaRevision) || stepMax > int64(contracts.SchemaRevision)) {
			return fail(ResultBlocked, ExitNeedsHuman, "存在待执行升级步骤（dry-run 预演）", true)
		}
		return fail(ResultPlanned, ExitOK, "", true)
	}

	// 8. 确认门禁（§9.1）：
	//   all      → 停写 + 备份 + secret；
	//   expand   → 备份 + secret；未声明 --online 时还要停写；
	//   contract → 旧实例已下线 + 备份 + secret；库未 expand 完成时拒绝。
	needsStructural := dbRevision < int64(contracts.SchemaRevision)
	switch phase {
	case PhaseExpand:
		if needsApply || needsStructural {
			if !opts.BackupConfirmed {
				return fail(ResultBlocked, ExitUsage,
					"expand 需要 --backup-confirmed（先完成可恢复备份）", true)
			}
			if !opts.Online && !opts.StopWriteConfirmed {
				return fail(ResultBlocked, ExitUsage,
					"expand 未声明 --online 时需要 --stop-write-confirmed（停止 gateway/jobs）", true)
			}
			if opts.Secret == "" {
				return fail(ResultBlocked, ExitUsage,
					"expand 需要 --secret（或 JUHE_AI_SECRET）供 seed 与凭据类步骤使用", true)
			}
		}
	case PhaseContract:
		if needsStructural {
			return fail(ResultBlocked, ExitNeedsHuman,
				"contract 前库尚未 expand 到本版本：请先执行 upgrade --phase=expand", true)
		}
		if needsApply {
			if !opts.OldWritersDrained || !opts.BackupConfirmed {
				return fail(ResultBlocked, ExitUsage,
					"contract 需要 --old-writers-drained 与 --backup-confirmed（旧 gateway/jobs 已全部下线且备份可恢复）", true)
			}
			if opts.Secret == "" {
				return fail(ResultBlocked, ExitUsage,
					"contract 需要 --secret（或 JUHE_AI_SECRET）", true)
			}
		}
	default:
		if needsApply || needsStructural {
			if !opts.StopWriteConfirmed || !opts.BackupConfirmed {
				return fail(ResultBlocked, ExitUsage,
					"存在待执行升级步骤：需要 --stop-write-confirmed 与 --backup-confirmed（先停止 gateway/jobs 并完成可恢复备份）", true)
			}
			if opts.Secret == "" {
				return fail(ResultBlocked, ExitUsage,
					"存在待执行升级步骤：需要 --secret（或 JUHE_AI_SECRET）供 seed 与凭据类步骤使用", true)
			}
		}
	}

	// 8.5 secret KCV（§9.4-8，T84-1）：确认门禁之后、任何写入（加法相/
	// EnsureLedger/seed）之前，取库内现有密文试解密。条件与本运行要求 secret
	// 的门禁范围一致（needsApply||needsStructural；contract 的 needsStructural
	// 恒 false 已被上方 blocked 拦截，故该条件即各分支 secret 必填条件的并集）。
	if needsApply || needsStructural {
		verified, kcvErr := verifySecretAgainstDatabase(ctx, db, opts.Secret)
		report.SecretVerified = &verified
		if kcvErr != nil {
			return fail(ResultBlocked, ExitNeedsHuman, kcvErr.Error(), true)
		}
	}

	// 9. 已最新短路：只读核验（本 phase 步骤 + 语句计数）。contract 不短路：
	// 即使破坏性步骤已 applied，仍要执行 EnsureDestructive（破坏性 DDL 不在
	// 步骤注册表里）并推进 min_readable_binary_revision。
	// T84-4（§7.4 裁决）：核验通过后对本 phase 的 adopted 步骤补写账本记账
	//（impl_version 漂移期间每次短路都幂等刷新，账本与二进制最终收敛）；
	// 短路的零写入承诺仅指业务表，账本记账行除外。短路前提（所有步骤
	// applied+impl_version 足够）不成立才不会走到这里，EnsureLedger 只是
	// 兜底历史库账本缺失的形态。
	if !needsApply && phase != PhaseContract && dbRevision == int64(contracts.SchemaRevision) && stepMax <= int64(contracts.SchemaRevision) {
		post := verifyAllSteps(ctx, env, phaseSteps, opts.StepTimeout)
		report.Postflight = &post
		if !post.OK {
			return fail(ResultFailed, ExitNeedsHuman, "up-to-date 核验未通过（见报告 postflight）", true)
		}
		if err := EnsureLedger(ctx, db); err != nil {
			return fail(ResultFailed, ExitRuntimeFailure, err.Error(), true)
		}
		for _, item := range pending {
			// T254：破坏性步骤的 adopt 同样是在确认破坏性形态，必须先持久化
			// min_readable 抬升（§9.4.1）。
			if item.step.Destructive {
				if err := raiseMinReadable(); err != nil {
					return failRefresh(ResultFailed, ExitRuntimeFailure, err.Error())
				}
			}
			if err := MarkAdopted(ctx, db, item.step, phase, onlineSafe, opts.AppVersion, now()); err != nil {
				return failRefresh(ResultFailed, ExitRuntimeFailure, err.Error())
			}
			report.Executed = append(report.Executed, executedStep{Revision: item.step.Revision, Status: "adopted"})
		}
		report.Result = ResultUpToDate
		return outcome{ExitCode: ExitOK, Stderr: warnNotes, Report: report}
	}

	// 10. 结构收敛·加法相（建表/补列/补种；§7.3）。
	// expand/all 执行；contract 只处理破坏相，不再重放加法。
	// 加法相失败：破坏性 DDL 未执行，rollback 保持 binary-only（换回旧二进制即可）。
	additiveResult := schema.PGResult{}
	if phase != PhaseContract {
		var additiveErr error
		if phase == PhaseExpand && opts.Online {
			additiveResult, additiveErr = schema.EnsurePostgresFilteredOnline(ctx, db, schema.EnsureAdditive)
		} else {
			additiveResult, additiveErr = schema.EnsurePostgresFiltered(ctx, db, schema.EnsureAdditive)
		}
		if additiveErr != nil {
			return fail(ResultFailed, ExitRuntimeFailure, "ensure-schema 加法相失败: "+additiveErr.Error(), true)
		}
	}

	// 11. seed（幂等补种内置行；secret 已在第 8 步校验存在）。contract 不补种。
	if phase != PhaseContract {
		if _, err := schema.SeedPostgresDefaults(ctx, db, schema.SeedOptions{Secret: opts.Secret}); err != nil {
			return fail(ResultFailed, ExitRuntimeFailure, "seed 失败: "+err.Error(), true)
		}
	}

	// 12. 逐步骤（revision 升序）：Satisfied→adopt；否则 running→Apply→Verify→applied。
	// 账本 DDL 在此创建（确认门禁已通过；§9.4-7 dry-run/缺确认路径零写入）。
	if err := EnsureLedger(ctx, db); err != nil {
		return fail(ResultFailed, ExitRuntimeFailure, err.Error(), true)
	}
	// 12.1 T254（升级兼容与迁移账本设计 §9.4.1）：确认门禁、KCV、EnsureLedger
	// 之后、步骤执行之前，把 schema_state.schema_revision 快进到账本 applied
	// 最高值。上限初始化即取「第一个未完成破坏性步骤 revision-1」——expand 相
	// 虽然不执行破坏性步骤，其非破坏步骤也不得把投影推过未完成的破坏性步骤，
	// 否则 contract/all 中断后 stepMax > dbRevision 的中断信号会被抹掉。
	projectionLimit := fastForwardCeiling(steps, rows, int64(contracts.SchemaRevision))
	if target := minInt64(appliedMaxRevision(rows), projectionLimit); target > dbRevision {
		changed, advanceErr := AdvanceSchemaRevision(ctx, db, target)
		if advanceErr != nil {
			return failRefresh(ResultFailed, ExitRuntimeFailure, advanceErr.Error())
		}
		if changed {
			report.Database.SchemaRevision = target
		}
	}
	projectionRevision := report.Database.SchemaRevision

	// advanceProjection 在 adopt/applied 成功后把投影推进到该步骤 revision，
	// 但不超过运行内破坏性上限（初始化封顶 + 遇到破坏性步骤时二次下调）。
	advanceProjection := func(step Step) error {
		target := minInt64(step.Revision, projectionLimit)
		if target <= projectionRevision {
			return nil
		}
		changed, advanceErr := AdvanceSchemaRevision(ctx, db, target)
		if advanceErr != nil {
			return advanceErr
		}
		if changed {
			projectionRevision = target
			report.Database.SchemaRevision = target
		}
		return nil
	}

	for _, item := range pending {
		step := item.step
		satisfiedCtx, satisfiedCancel := context.WithTimeout(ctx, opts.StepTimeout)
		satisfied, err := step.Satisfied(satisfiedCtx, env)
		satisfiedCancel()
		if err != nil {
			return failRefresh(ResultFailed, ExitRuntimeFailure,
				fmt.Sprintf("步骤 %s Satisfied 求值失败: %v", step.ID, err))
		}
		if satisfied {
			if step.Destructive {
				// T254：adopt 破坏性步骤同样是在确认破坏性形态——运行内投影
				// 上限压到该 revision 之前，并先把 min_readable 抬到本批 revision。
				projectionLimit = minInt64(projectionLimit, step.Revision-1)
				if err := raiseMinReadable(); err != nil {
					return failRefresh(ResultFailed, ExitRuntimeFailure,
						fmt.Sprintf("步骤 %s 前抬升 min_readable_binary_revision 失败: %v", step.ID, err))
				}
			}
			if err := MarkAdopted(ctx, db, step, phase, onlineSafe, opts.AppVersion, now()); err != nil {
				return failRefresh(ResultFailed, ExitRuntimeFailure, err.Error())
			}
			report.Executed = append(report.Executed, executedStep{Revision: step.Revision, Status: "adopted"})
			if err := advanceProjection(step); err != nil {
				return failRefresh(ResultFailed, ExitRuntimeFailure,
					fmt.Sprintf("步骤 %s 后推进 schema_state 投影失败: %v", step.ID, err))
			}
			// T84-9（§9.3）：报告以执行期为准——计划期 pending、执行期翻转
			// satisfied 的步骤（加法相/seed 改变了求值事实）从 Plan.Pending
			// 挪入 Plan.Adopt，保持 pending/adopt 互斥与 Executed 口径一致；
			// 计划期已 satisfied 的（adopted 命中）计划侧已正确归类，不重复追加。
			if !adopted[step.Revision] {
				adopted[step.Revision] = true
				report.Plan.Adopt = append(report.Plan.Adopt, adoptStep{
					Revision: step.Revision, StepID: step.ID, Reason: "satisfied-at-execution"})
				filtered := report.Plan.Pending[:0]
				for _, item := range report.Plan.Pending {
					if item.Revision != step.Revision {
						filtered = append(filtered, item)
					}
				}
				report.Plan.Pending = filtered
			}
			continue
		}
		// Preflight 只读复算（manifest 哈希/差异核对）必须在 MarkRunning 之前：
		// 失败时账本不产生 running 行、业务表零写入，旧二进制可直接启动。
		if step.Preflight != nil {
			preflightCtx, preflightCancel := context.WithTimeout(ctx, opts.StepTimeout)
			preflightErr := step.Preflight(preflightCtx, env)
			preflightCancel()
			if preflightErr != nil {
				return failRefresh(ResultFailed, ExitRuntimeFailure,
					fmt.Sprintf("步骤 %s Preflight 失败（未写账本/未改数据）: %v", step.ID, preflightErr))
			}
		}
		// 破坏性步骤即将产生不可逆写：rollback 口径先于执行翻转为
		// backup-required（§9.3 破坏性步骤的写 → backup-required；否则后续
		// 步骤失败时报告会误称「换回旧二进制即可」而旧二进制已无法启动）。
		if step.Destructive {
			report.Rollback = RollbackBackupRequired
			// T254：破坏性步骤成功后不得把本次运行的投影推进到该 revision 或
			// 更高——上限压到 revision-1，保留 stepMax > dbRevision 中断信号。
			projectionLimit = minInt64(projectionLimit, step.Revision-1)
		}
		started := now()
		if err := MarkRunning(ctx, db, step, phase, onlineSafe, opts.AppVersion, started); err != nil {
			return failRefresh(ResultFailed, ExitRuntimeFailure, err.Error())
		}
		// T254：产生破坏性形态前先把 min_readable 抬到本批 SchemaRevision
		// （MarkRunning 已落破坏性中断标记，此处失败同样保持可识别中断态）。
		if step.Destructive {
			if err := raiseMinReadable(); err != nil {
				return failRefresh(ResultFailed, ExitRuntimeFailure,
					fmt.Sprintf("步骤 %s 前抬升 min_readable_binary_revision 失败: %v", step.ID, err))
			}
		}
		stepErr := executeStep(ctx, db, step, env, opts, report, started, now)
		if stepErr != nil {
			return failRefresh(ResultFailed, exitCodeForStepError(stepErr), stepErr.Error())
		}
		if err := advanceProjection(step); err != nil {
			return failRefresh(ResultFailed, ExitRuntimeFailure,
				fmt.Sprintf("步骤 %s 后推进 schema_state 投影失败: %v", step.ID, err))
		}
	}

	// 13. 结构收敛·破坏相（删列/删表）：contract/all 执行；expand 不执行。
	// 进入本相即 backup-required（语句级口径：部分执行亦然，§14）。
	destructiveResult := schema.PGResult{}
	if phase != PhaseExpand {
		report.Rollback = RollbackBackupRequired
		// T254：破坏相 DDL 同样产生破坏性形态。进入本相先把 min_readable
		// 抬到本批 SchemaRevision 并持久化——本相部分执行后失败时，旧二进制
		// 必须由启动门禁拒绝（§9.4.1）。
		if err := raiseMinReadable(); err != nil {
			return failRefresh(ResultFailed, ExitRuntimeFailure,
				"破坏相开始前抬升 min_readable_binary_revision 失败: "+err.Error())
		}
		var destructiveErr error
		destructiveResult, destructiveErr = schema.EnsurePostgresFiltered(ctx, db, schema.EnsureDestructive)
		if destructiveErr != nil {
			return failRefresh(ResultFailed, ExitRuntimeFailure, "ensure-schema 破坏相失败: "+destructiveErr.Error())
		}
		// 本相步骤已全部 applied、破坏相 DDL 已收敛：清除账本残留的破坏性/
		// contract 中断标记（含历史中断库重跑时 pending 为空、未经 MarkApplied
		// 的残留行），否则 schemagate 会在 contract 完成后继续拦截所有二进制。
		if _, clearErr := ClearCompletedDestructiveMarkers(ctx, db); clearErr != nil {
			return failRefresh(ResultFailed, ExitRuntimeFailure, clearErr.Error())
		}
	}
	// 14. postflight：本 phase 步骤 Check + 语句计数 + 账本一致性。
	verifySteps := steps
	if phase == PhaseExpand {
		verifySteps = phaseSteps
	}
	post := verifyAllSteps(ctx, env, verifySteps, opts.StepTimeout)
	totalStatements, destructiveStatements := schema.PostgresStatementCounts()
	if destructiveStatements != report.Plan.DestructiveDDLStatements || totalStatements <= 0 {
		post.OK = false
		post.Checks = append(post.Checks, postflightCheck{Name: "statement-counts", OK: false})
	}
	// 执行侧完整性：按 phase 校验实际执行条数，防相间过滤漏语句（§9.4-14）。
	switch phase {
	case PhaseExpand:
		if additiveResult.StatementCount != totalStatements-destructiveStatements {
			post.OK = false
			post.Checks = append(post.Checks, postflightCheck{Name: "executed-statement-counts", OK: false})
		}
	case PhaseContract:
		if destructiveResult.StatementCount != destructiveStatements {
			post.OK = false
			post.Checks = append(post.Checks, postflightCheck{Name: "executed-statement-counts", OK: false})
		}
	default:
		if additiveResult.StatementCount+destructiveResult.StatementCount != totalStatements {
			post.OK = false
			post.Checks = append(post.Checks, postflightCheck{Name: "executed-statement-counts", OK: false})
		}
	}
	afterRows, err := ReadMigrations(ctx, db)
	if err != nil {
		return failRefresh(ResultFailed, ExitRuntimeFailure, err.Error())
	}
	for _, step := range verifySteps {
		if row, exists := afterRows[step.Revision]; !exists || row.Status != "applied" {
			post.OK = false
			post.Checks = append(post.Checks, postflightCheck{Name: "ledger-" + step.ID, OK: false})
		}
	}
	report.Postflight = &post
	if !post.OK {
		return failRefresh(ResultFailed, ExitNeedsHuman, "postflight 未就绪（见报告 postflight）")
	}

	// 15. 写 schema_state，输出报告。expand 保持旧二进制可读；contract/all 推进。
	minReadable := int64(contracts.SchemaRevision)
	if phase == PhaseExpand {
		minReadable = state.MinReadableBinaryRevision
		if minReadable == 0 {
			minReadable = dbRevision
		}
	}
	// T84-3：schema_state.schema_digest 改存 B 口径（库内实际形态指纹）——
	// 它是下次升级 §9.4-6 比对的基准；计算失败不阻断（保留 A 口径旧值，
	// 前缀判定会跳过比对，下次升级重试口径迁移）。
	actualDigest, digestErr := schema.PostgresActualShapeDigest(ctx, db)
	if digestErr != nil {
		actualDigest = schema.PostgresSchemaDigest()
	}
	if err := WriteSchemaState(ctx, db, int64(contracts.SchemaRevision), minReadable, true, actualDigest, opts.AppVersion, now()); err != nil {
		return failRefresh(ResultFailed, ExitRuntimeFailure, err.Error())
	}
	report.CompatibleBinaryRange = fmt.Sprintf("%d..%d", minReadable, contracts.SchemaRevision)
	report.Database.SchemaRevision = int64(contracts.SchemaRevision)
	report.Result = ResultUpgraded
	return outcome{ExitCode: ExitOK, Stderr: warnNotes, Report: report}
}

// pendingDestructiveSteps 返回账本未完成且完成态谓词未满足的破坏性步骤
// （与分相过滤无关：expand 虽不执行它们，仍要显式呈现被跳过的清单）。
//
// 账本存在但非干净 applied（running/outdated-impl）的行一律算待执行：
// 上次 all/contract 若在数据已提交、MarkApplied 之前中断，Satisfied 会是
// true，但 running+destructive 残留会让 schemagate 拒绝所有二进制。expand
// 必须把该形态视为未完成；RequiredBeforeStartup 步骤据此 blocked，尚未
// 收尾的破坏步骤由后续 all/contract 接管。
func pendingDestructiveSteps(ctx context.Context, env Env, steps []Step, rows map[int64]MigrationRow) ([]Step, error) {
	var pending []Step
	for _, step := range steps {
		if !step.Destructive {
			continue
		}
		if row, exists := rows[step.Revision]; exists {
			if row.Status == "applied" && row.ImplVersion >= step.ImplVersion {
				continue
			}
			pending = append(pending, step)
			continue
		}
		if step.Satisfied != nil {
			satisfied, err := step.Satisfied(ctx, env)
			if err != nil {
				if step.RequiredBeforeStartup {
					return nil, fmt.Errorf("步骤 %s Satisfied 求值失败: %w", step.ID, err)
				}
				// 非启动前必需步骤：expand 本就不执行，无法判定即按未完成
				// 呈现给 contract 复核，避免临时查询错误拖死整个 expand。
				pending = append(pending, step)
				continue
			}
			if satisfied {
				continue
			}
		}
		pending = append(pending, step)
	}
	return pending, nil
}

// appliedMaxRevision 返回账本 applied 行的最高 revision（无 applied 行返回 0，
// 与 fresh/空账本同口径）。
func appliedMaxRevision(rows map[int64]MigrationRow) int64 {
	var max int64
	for revision, row := range rows {
		if row.Status == "applied" && revision > max {
			max = revision
		}
	}
	return max
}

// fastForwardCeiling 返回本次运行投影推进允许到达的最高 revision（T254，
// §9.4.1）：第一个未完成破坏性步骤的 revision-1。它既是 fast-forward 的上限，
// 也是 advanceProjection 的初始上限——expand 相不执行破坏性步骤，也不得让
// 其非破坏步骤把投影推过未完成的破坏性步骤（否则 stepMax > dbRevision 的
// 中断信号丢失）。已完成（applied 且 impl_version 足够）的破坏性步骤不再
// 拦截；没有未完成破坏性步骤时上限为 SchemaRevision。
func fastForwardCeiling(steps []Step, rows map[int64]MigrationRow, schemaRevision int64) int64 {
	for _, step := range steps {
		if !step.Destructive {
			continue
		}
		if row, exists := rows[step.Revision]; exists && row.Status == "applied" && row.ImplVersion >= step.ImplVersion {
			continue
		}
		return step.Revision - 1
	}
	return schemaRevision
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

// filterStepsForPhase 按迁移相过滤步骤：expand 只含非破坏步骤，contract 只含
// 破坏步骤，all 返回全量。
func filterStepsForPhase(steps []Step, phase UpgradePhase) []Step {
	if phase == PhaseAll {
		return steps
	}
	filtered := make([]Step, 0, len(steps))
	for _, step := range steps {
		if (phase == PhaseContract) == step.Destructive {
			filtered = append(filtered, step)
		}
	}
	return filtered
}

// stepWithRow 是计划求值的待执行步骤载体（行信息在 P1 仅供 pending 呈现）。
type stepWithRow struct {
	step Step
}

func needsApplyCount(pending []stepWithRow, adopted []adoptStep) int {
	count := len(pending) - len(adopted)
	if count < 0 {
		count = 0
	}
	return count
}

// verifyAllSteps 对全部步骤跑 Check（Satisfied 与 Verify 同源）。
func verifyAllSteps(ctx context.Context, env Env, steps []Step, stepTimeout time.Duration) postflightInfo {
	post := postflightInfo{OK: true, Checks: []postflightCheck{}}
	for _, step := range steps {
		verifyCtx, cancel := context.WithTimeout(ctx, stepTimeout)
		err := step.Verify(verifyCtx, env)
		cancel()
		if err != nil {
			post.OK = false
			post.Checks = append(post.Checks, postflightCheck{Name: step.ID, OK: false})
			continue
		}
		post.Checks = append(post.Checks, postflightCheck{Name: step.ID, OK: true})
	}
	return post
}

// executeStep 执行单步：Apply（带超时）→ Verify；失败写 detail_json 并返回
// 错误（Apply 失败 → ExitRuntimeFailure；Verify 失败 → ExitNeedsHuman）。
func executeStep(ctx context.Context, db *sql.DB, step Step, env Env, opts Options, report *Report, started time.Time, now func() time.Time) error {
	applyCtx, cancel := context.WithTimeout(ctx, opts.StepTimeout)
	defer cancel()
	detail, applyErr := step.Apply(applyCtx, env)
	duration := now().Sub(started).Milliseconds()
	if applyErr != nil {
		recordErr := RecordStepFailure(ctx, db, step, detail, applyErr)
		report.Executed = append(report.Executed, executedStep{
			Revision: step.Revision, Status: "failed", DurationMs: duration, Error: applyErr.Error(),
		})
		if recordErr != nil {
			return fmt.Errorf("步骤 %s Apply 失败: %v；detail_json 写入亦失败: %w", step.ID, applyErr, recordErr)
		}
		return fmt.Errorf("步骤 %s Apply 失败: %w", step.ID, applyErr)
	}
	verifyCtx, verifyCancel := context.WithTimeout(ctx, opts.StepTimeout)
	defer verifyCancel()
	if err := step.Verify(verifyCtx, env); err != nil {
		verifyErr := fmt.Errorf("%w: 步骤 %s 未通过: %v", errVerifyFailed, step.ID, err)
		recordErr := RecordStepFailure(ctx, db, step, detail, verifyErr)
		report.Executed = append(report.Executed, executedStep{
			Revision: step.Revision, Status: "failed", DurationMs: duration, Error: verifyErr.Error(),
		})
		if recordErr != nil {
			// 双 %w 保留 errVerifyFailed 与 recordErr 两条包装链（Go 1.20+），
			// 退出码分类不得因 detail_json 写入失败而退化（H4 复审修复）。
			return fmt.Errorf("%w；detail_json 写入亦失败: %w", verifyErr, recordErr)
		}
		return verifyErr
	}
	if err := MarkApplied(ctx, db, step, duration, opts.AppVersion, now()); err != nil {
		return fmt.Errorf("步骤 %s 账本写入失败: %w", step.ID, err)
	}
	report.Executed = append(report.Executed, executedStep{
		Revision: step.Revision, Status: "applied", DurationMs: duration,
	})
	return nil
}

// exitCodeForStepError 区分 Apply 失败（exit 1）与 Verify 失败（exit 3）。
func exitCodeForStepError(err error) int {
	if errors.Is(err, errVerifyFailed) {
		return ExitNeedsHuman
	}
	return ExitRuntimeFailure
}

// errVerifyFailed 是 Verify 失败的标记错误（errors.Is 语义）。
var errVerifyFailed = errors.New("verify failed")

func sortStepsByRevision(steps []Step) []Step {
	sorted := append([]Step(nil), steps...)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j].Revision < sorted[j-1].Revision; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	return sorted
}

// validateRegistry 钉住注册表不变量：revision 唯一、step_id 唯一、ImplVersion≥1、
// 字段完整（§8.4-3：低序不得依赖高序产物由评审与 golden 保证，引擎只查形状）。
func validateRegistry(steps []Step) error {
	seen := map[int64]string{}
	seenID := map[string]int64{}
	for i, step := range steps {
		if step.Revision <= 0 {
			return fmt.Errorf("步骤 %s revision 必须为正", step.ID)
		}
		if step.ImplVersion < 1 {
			return fmt.Errorf("步骤 %s ImplVersion 必须 ≥1", step.ID)
		}
		if step.ID == "" || step.Title == "" || step.Satisfied == nil || step.Apply == nil || step.Verify == nil {
			return fmt.Errorf("步骤 #%d 字段不完整", i)
		}
		if other, dup := seen[step.Revision]; dup {
			return fmt.Errorf("revision %d 重复: %s / %s", step.Revision, other, step.ID)
		}
		if other, dup := seenID[step.ID]; dup {
			return fmt.Errorf("step_id %q 重复: revision %d / %d", step.ID, other, step.Revision)
		}
		seen[step.Revision] = step.ID
		seenID[step.ID] = step.Revision
	}
	return nil
}

// verifyLedgerChecksums 校验账本行 checksum 与本二进制注册表一致（§7.4，
// T84-2）：checksum=sha256(step_id|revision|target|title|destructive)，
// 不一致即「同 revision 步骤被改名/改目标」。只校验账本中存在且注册表覆盖
// 的 revision；账本超出注册表的行由方向校验（stepMax > binary → blocked）
// 既有口径覆盖。fresh 库（无行）为空操作。
func verifyLedgerChecksums(rows map[int64]MigrationRow, steps []Step) error {
	checksums := make(map[int64]string, len(steps))
	for _, step := range steps {
		checksums[step.Revision] = step.Checksum()
	}
	for revision, row := range rows {
		want, ok := checksums[revision]
		if !ok || row.Checksum == want {
			continue
		}
		return fmt.Errorf(
			"账本 checksum 不一致（revision=%d 账本步骤=%s checksum=%s，本二进制期望=%s）：同 revision 步骤定义已被改名/改目标，请人工核对账本与二进制版本后处置",
			revision, row.StepID, row.Checksum, want)
	}
	return nil
}

func minutes(d time.Duration) int {
	m := int(d / time.Minute)
	if m < 1 {
		m = 1
	}
	return m
}

func fmtInt(value int64) string {
	return fmt.Sprintf("%d", value)
}
