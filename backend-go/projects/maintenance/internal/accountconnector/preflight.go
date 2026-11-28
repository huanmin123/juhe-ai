package accountconnector

// Preflight：升级管线 MarkRunning 之前的只读复算（计划 §5.3 manifest 入口与
// 复核、设计 §13.1 第 3 步）。失败时步骤不写账本、不写业务表，旧二进制可直接
// 启动；报告回退口径保持 binary-only。
//
// probeWithManifest 是 Preflight 与 Apply 事务内复核共用的同一预检函数：
// scan → buildPlan(nil) 基线哈希 → manifest 头部/哈希复核 → buildPlan(manifest)
// 决策复验 → 决策后阻塞键哈希复核 → validateDecisions。

import (
	"context"
	"database/sql"
	"fmt"
)

// Preflight 只读复算差异并校验 manifest：
//
//  1. 无决策基线复算当前阻塞差异键与哈希；
//  2. manifest.DiffHash 与基线哈希不一致 → 错误（停写窗口内配置写后必须重跑
//     dry-run 重新决策）；
//  3. 带决策复验全部决策交互（改名目标/锚点/决策后仍无法解析的映射等）；
//  4. 决策后阻塞键必须不增（新增说明 manifest 相对决策态过期，重跑 dry-run；
//     决策合法消化既有差异——如锚点兼任检查模型锚点——是允许的收敛）；
//  5. 逐项决策完整性校验（未知键/非法动作/未决策阻塞差异）→ 错误。
//
// 全程零写入：业务表与升级账本都不落任何行。
func Preflight(ctx context.Context, db *sql.DB, manifest Manifest) (Report, error) {
	_, _, report, err := probeWithManifest(ctx, db, manifest)
	return report, err
}

// probeWithManifest 在只读状态下完成 scan + 复核，全部通过时返回带决策的
// 迁移计划、扫描事实与终态报告；任何一步失败都零写入。Preflight（管线预检）
// 与 Apply（迁移事务内、落写前的最终复核）共用。
func probeWithManifest(ctx context.Context, db queryer, manifest Manifest) (*plan, *scanResult, Report, error) {
	scanned, err := scan(ctx, db)
	if err != nil {
		return nil, nil, Report{}, err
	}
	migrationPlan, report, err := probeWithScanned(scanned, manifest)
	if err != nil {
		return nil, nil, report, err
	}
	return migrationPlan, scanned, report, nil
}

// probeWithScanned 是 probeWithManifest 的纯内存段（buildPlan 不触 queryer，
// 可直接以扫描事实构造做无 DB 单测）：基线哈希复核 → 带决策复验 → 决策后
// 哈希复核 → 决策完整性校验。
func probeWithScanned(scanned *scanResult, manifest Manifest) (*plan, Report, error) {
	// 基线（无决策）复算：阻塞差异键清单是 manifest.DiffHash 的比对基准。
	_, baseline, err := buildPlan(context.Background(), nil, scanned, nil)
	if err != nil {
		return nil, Report{}, fmt.Errorf("无决策基线复算失败: %w", err)
	}
	sortReport(&baseline)
	baseline.DiffHash = DiffHashOf(blockingKeys(baseline))
	if manifest.Version != ManifestVersion || manifest.SchemaRevision != Revision {
		return nil, baseline, fmt.Errorf("manifest version=%d schemaRevision=%d 不符（期望 version=%d schemaRevision=%d）",
			manifest.Version, manifest.SchemaRevision, ManifestVersion, Revision)
	}
	if manifest.DiffHash == "" {
		return nil, baseline, fmt.Errorf("manifest 缺少 diffHash；请以 dry-run 产出并人工确认后重试")
	}
	if manifest.DiffHash != baseline.DiffHash {
		return nil, baseline, fmt.Errorf("manifest diffHash 与 dry-run 复算不一致（manifest=%s，复算=%s）；停写窗口前配置变化后必须重跑 dry-run",
			manifest.DiffHash, baseline.DiffHash)
	}
	// 带决策复验：决策目标合法性、改名/锚点交互、决策后仍无法解析的映射全部
	// 在此暴露（buildPlan 内决策非法直接返回错误，调用方零写入）。
	migrationPlan, report, err := buildPlan(context.Background(), nil, scanned, &manifest)
	if err != nil {
		sortReport(&report)
		return nil, report, err
	}
	sortReport(&report)
	// 决策后哈希复核：合法决策不得新增阻塞键。决策消化既有差异是合法收敛
	// （空账户 add_exact_anchor 使 health-check 在决策后可解析——该差异在基线
	// 里永远存在且无动作可处置，强等校验会让锚点流程无法通过预检），但决策
	// 引入新阻塞差异（如改名后暴露新的源名遮蔽）说明 manifest 相对决策态
	// 已过期，必须重跑 dry-run 重新决策。
	baselineKeys := map[string]bool{}
	for _, key := range blockingKeys(baseline) {
		baselineKeys[key] = true
	}
	added := []string{}
	for _, key := range blockingKeys(report) {
		if !baselineKeys[key] {
			added = append(added, key)
		}
	}
	if len(added) > 0 {
		return nil, report, fmt.Errorf("决策引入了新的阻塞差异 %v；合法决策只确认/消化既有差异，必须重跑 dry-run 重新决策", added)
	}
	report.DiffHash = DiffHashOf(blockingKeys(report))
	if err := validateDecisions(&report, &manifest); err != nil {
		return nil, report, err
	}
	return migrationPlan, report, nil
}

// validateDecisions 校验 manifest 决策覆盖：未知键、非法动作、未决策阻塞差异。
func validateDecisions(report *Report, manifest *Manifest) error {
	if manifest.Version != ManifestVersion {
		return fmt.Errorf("manifest version = %d, want %d", manifest.Version, ManifestVersion)
	}
	if manifest.SchemaRevision != Revision {
		return fmt.Errorf("manifest schemaRevision = %d, want %d", manifest.SchemaRevision, Revision)
	}
	byKey := map[string]DiffItem{}
	for _, item := range report.Items {
		byKey[item.Key] = item
	}
	addressed := map[string]bool{}
	for _, decision := range manifest.Items {
		item, known := byKey[decision.OldKey]
		if !known {
			if decision.Action == ActionBlock {
				// dry-run 生成的 block 是占位项而非决策：其差异可被其他决策
				// 合法消化（如锚点使派生的 health-check 差异消失）。若差异仍
				// 阻塞，下方完整性循环会以「未决策」拦截，不在此误报过期。
				continue
			}
			return fmt.Errorf("manifest 决策指向未知差异键 %q（差异已变化时必须重跑 dry-run）", decision.OldKey)
		}
		if decision.AccountID != item.AccountID {
			return fmt.Errorf("manifest 决策 %s accountId=%q 与差异 %q 不一致", decision.OldKey, decision.AccountID, item.AccountID)
		}
		if decision.Action == ActionBlock {
			continue
		}
		addressed[decision.OldKey] = true
	}
	for _, item := range report.Items {
		if !item.Blocking || addressed[item.Key] {
			continue
		}
		return fmt.Errorf("阻塞差异未决策：%s（%s，%s）；存在未决策阻塞差异时 Apply 拒绝执行且零写入",
			item.Key, item.Kind, item.Detail)
	}
	return nil
}
