package accounts

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

// M09 route handlers: batch-edit-context, batch-update, import preview/confirm
// and export (Node account-batch-edit.routes.ts, account-import.routes.ts and
// account-export.routes.ts). The import/export handlers render every pipeline
// error as 400 with the pipeline message (the Node catch blocks); the batch
// handlers keep the typed 404/400/409 mapping. The my-* surface pins the scope
// to the caller (forceSelfAccessScope), including for admins.

// requestScopeFor mirrors the surface pair: admin routes read the scope query,
// my-* routes are force-self-scoped even for admins.
func requestScopeFor(r *http.Request, selfOnly bool) AccessScope {
	if selfOnly {
		return selfScope(r)
	}
	return requestScope(r)
}

func (d *Deps) batchEditContextHandler(selfOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		d.runBatchEditContext(w, r, requestScopeFor(r, selfOnly))
	}
}

func (d *Deps) batchUpdateHandler(selfOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		d.runBatchUpdate(w, r, requestScopeFor(r, selfOnly))
	}
}

func (d *Deps) importPreviewHandler(selfOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		d.runImportPreview(w, r, requestScopeFor(r, selfOnly))
	}
}

func (d *Deps) importConfirmHandler(selfOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		d.runImportConfirm(w, r, requestScopeFor(r, selfOnly))
	}
}

func (d *Deps) exportHandler(selfOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		d.runExportAccounts(w, r, requestScopeFor(r, selfOnly))
	}
}

func (d *Deps) runBatchEditContext(w http.ResponseWriter, r *http.Request, access AccessScope) {
	if !scopeQueryOK(r) {
		kernel.WriteBadRequest(w, "系统账号 ID 不能为空")
		return
	}
	var body map[string]any
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	accountIDs, fields, message := batchEditContextBody(body)
	if message != "" {
		kernel.WriteBadRequest(w, message)
		return
	}
	items, err := d.Store.LoadBatchEditContext(r.Context(), accountIDs, fields, access)
	if err != nil {
		d.writeError(w, err)
		return
	}
	setNoStoreHeaders(w)
	kernel.WriteOK(w, items, "")
}

func (d *Deps) runBatchUpdate(w http.ResponseWriter, r *http.Request, access AccessScope) {
	if !scopeQueryOK(r) {
		kernel.WriteBadRequest(w, "系统账号 ID 不能为空")
		return
	}
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	var body map[string]any
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	input, message := batchUpdateBody(body)
	if message != "" {
		kernel.WriteBadRequest(w, message)
		return
	}
	result, err := d.Store.BatchUpdate(r.Context(), input, access)
	if err != nil {
		d.writeError(w, err)
		return
	}
	if d.Sink != nil && len(result.ChangedFields) > 0 {
		owner := result.OwnerSystemAccountID
		d.Sink.Record(authsys.OperationLogEntry{
			ActorSystemAccountID:          auth.SystemAccountID,
			ActorUsername:                 auth.Username,
			ActorDisplayName:              auth.DisplayName,
			ActorRole:                     auth.Role,
			OperationScopeSystemAccountID: owner,
			Mode:                          operationMode(access),
			Module:                        "accounts",
			Action:                        "batch_update",
			OperationKey:                  "accounts.batch_update",
			ResourceType:                  "account_batch",
			ResourceID:                    result.BatchID,
			ResourceName:                  fmt.Sprintf("%d 个 AI 账户", len(result.Items)),
			Summary:                       fmt.Sprintf("批量更新 %d 个 AI 账户", len(result.Items)),
			Changes: []authsys.OperationLogChange{
				safeChange("batchUpdateFields", "批量覆盖字段", []string{}, result.ChangedFields),
			},
			// BUG-0172 T1②：per-account targets 随本入口落库——批量更新触及
			// N 个账户，操作日志此前只记聚合 changes/viewers，无逐账户审计
			// 线索。形状对齐 Go sink 既有契约（authsys.OperationLogTarget，
			// groups 删除入口同款 "affected" relation）；BatchUpdateItem 只带
			// ID 不带名称，TargetName 留空由详情页按 ID 解析。原「sink
			// limitation」注释已过时（authsys/app.go:66-69 sink 支持 Targets）。
			Targets: batchUpdateTargets(result.Items, owner),
			Viewers: []authsys.OperationLogViewer{
				{SystemAccountID: owner, Reason: "resource_owner"},
			},
		}, r)
	}
	// 批量翻转后台自动探测的专用审计事件（总开关设计 §10）：单账户 PATCH 在
	// routes.go 落 account_background_probe_disabled/enabled，批量扩展写链在
	// 提交并执行运行态清理后逐账户透出同一事件与明细，这里按账户落日志。
	if d.Sink != nil && len(result.BackgroundProbeAudits) > 0 {
		d.recordBatchBackgroundProbeAudits(auth, access, result, r)
	}
	setNoStoreHeaders(w)
	kernel.WriteOK(w, result, "")
}

func (d *Deps) runImportPreview(w http.ResponseWriter, r *http.Request, access AccessScope) {
	if !scopeQueryOK(r) {
		kernel.WriteBadRequest(w, "系统账号 ID 不能为空")
		return
	}
	var body map[string]any
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	request, ok := parseImportBody(body)
	if !ok {
		kernel.WriteBadRequest(w, "账户导入参数无效")
		return
	}
	result, err := d.Store.PreviewImport(r.Context(), request.Data, request.SourceMode, request.Options, access)
	if err != nil {
		kernel.WriteBadRequest(w, pipelineErrorMessage(err, "账户导入预览失败"))
		return
	}
	setNoStoreHeaders(w)
	kernel.WriteOK(w, result, "")
}

func (d *Deps) runImportConfirm(w http.ResponseWriter, r *http.Request, access AccessScope) {
	if !scopeQueryOK(r) {
		kernel.WriteBadRequest(w, "系统账号 ID 不能为空")
		return
	}
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	var body map[string]any
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	request, ok := parseImportBody(body)
	if !ok {
		kernel.WriteBadRequest(w, "账户导入参数无效")
		return
	}
	result, err := d.Store.ExecuteImport(r.Context(), request.Data, request.SourceMode, request.Options, access)
	if err != nil {
		kernel.WriteBadRequest(w, pipelineErrorMessage(err, "账户导入失败"))
		return
	}
	if d.Sink != nil {
		owner := scopeOwnerID(access)
		d.Sink.Record(authsys.OperationLogEntry{
			ActorSystemAccountID:          auth.SystemAccountID,
			ActorUsername:                 auth.Username,
			ActorDisplayName:              auth.DisplayName,
			ActorRole:                     auth.Role,
			OperationScopeSystemAccountID: owner,
			Mode:                          operationMode(access),
			Module:                        "accounts",
			Action:                        "import",
			OperationKey:                  "accounts.import",
			ResourceType:                  "account",
			ResourceName:                  "AI 账户导入",
			Summary: fmt.Sprintf("从 %s 导入 AI 账户：创建 %d 个，跳过 %d 个，失败 %d 个",
				result.Source.Mode, result.Summary.Accounts.Create,
				result.Summary.Accounts.Skip+result.Source.Skipped, result.Summary.Accounts.Failed),
			Changes: []authsys.OperationLogChange{
				safeChange("accountCreated", "创建账户数", nil, result.Summary.Accounts.Create),
				safeChange("accountSkipped", "跳过账户数", nil, result.Summary.Accounts.Skip),
				safeChange("accountFailed", "失败账户数", nil, result.Summary.Accounts.Failed),
				safeChange("proxyCreated", "创建代理数", nil, result.Summary.Proxies.Create),
				safeChange("groupCreated", "创建分组数", nil, result.Summary.Groups.Create),
			},
			Viewers: []authsys.OperationLogViewer{
				{SystemAccountID: owner, Reason: "resource_owner"},
			},
		}, r)
	}
	setNoStoreHeaders(w)
	kernel.WriteOK(w, result, "")
}

func (d *Deps) runExportAccounts(w http.ResponseWriter, r *http.Request, access AccessScope) {
	if !scopeQueryOK(r) {
		kernel.WriteBadRequest(w, "系统账号 ID 不能为空")
		return
	}
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	var body map[string]any
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	parsed, ok := parseExportBody(body)
	if !ok {
		kernel.WriteBadRequest(w, fmt.Sprintf("账户导出参数无效，单次最多导出 %d 个账户", accountExportMaxAccounts))
		return
	}
	var result *ExportResult
	var err error
	if parsed.ByIDs {
		result, err = d.Store.ExportAccounts(r.Context(), ExportOptions{
			AccountIDs: parsed.AccountIDs, FamilyIDs: parsed.FamilyIDs,
		}, access)
	} else {
		var accountIDs []string
		accountIDs, err = d.Store.CollectExportIDs(r.Context(), parsed.Filters, access)
		if err == nil && len(accountIDs) == 0 {
			err = &ValidationError{Message: "当前筛选条件下没有匹配的 AI 账户"}
		}
		if err == nil {
			// 筛选导出按主列表口径命中父行（rowType=family，ID 前缀 afam_）：
			// 父行必须转入 FamilyIDs 走嵌套导出，不能当账户 ID 平铺（父子账户
			// 设计 §10.4）。子账户不会出现在筛选结果里。
			plainAccountIDs := make([]string, 0, len(accountIDs))
			familyIDs := make([]string, 0, len(accountIDs))
			for _, id := range accountIDs {
				if strings.HasPrefix(id, "afam_") {
					familyIDs = append(familyIDs, id)
					continue
				}
				plainAccountIDs = append(plainAccountIDs, id)
			}
			matched := len(accountIDs)
			result, err = d.Store.ExportAccounts(r.Context(), ExportOptions{
				AccountIDs: plainAccountIDs, FamilyIDs: familyIDs, MatchedAccounts: &matched,
			}, access)
		}
	}
	if err != nil {
		kernel.WriteBadRequest(w, pipelineErrorMessage(err, "导出账户失败"))
		return
	}
	if d.Sink != nil {
		owner := scopeOwnerID(access)
		changes := []authsys.OperationLogChange{
			safeChange("accountExported", "导出账户数", nil, result.Summary.Accounts),
			safeChange("proxyExported", "导出代理数", nil, result.Summary.Proxies),
			safeChange("accountSkipped", "跳过账户数", nil, result.Summary.SkippedAccounts),
			// BUG-0238 决策 a：导出保留明文凭据（迁移语义），审计条目必须
			// 留痕凭据导出本身——Sensitive 标记走灰显，After 只描述规模。
			{
				Field:     "credentials",
				Label:     "凭据",
				Sensitive: true,
				After:     fmt.Sprintf("已导出 %d 个账户的明文凭据", result.Summary.Accounts),
			},
		}
		if result.Summary.MatchedAccounts != nil {
			changes = append(changes, safeChange("accountMatched", "匹配账户数", nil, *result.Summary.MatchedAccounts))
		}
		entry := authsys.OperationLogEntry{
			ActorSystemAccountID:          auth.SystemAccountID,
			ActorUsername:                 auth.Username,
			ActorDisplayName:              auth.DisplayName,
			ActorRole:                     auth.Role,
			OperationScopeSystemAccountID: owner,
			Mode:                          operationMode(access),
			Module:                        "accounts",
			Action:                        "export",
			OperationKey:                  "accounts.export",
			ResourceType:                  "account",
			ResourceName:                  "AI 账户导出",
			Summary:                       fmt.Sprintf("导出账户凭据：%d 个账户", result.Summary.Accounts),
			Changes:                       changes,
		}
		// Node records admin exports admin_only without viewers; user exports
		// carry the owner viewer.
		if !access.IsAdmin {
			entry.Viewers = []authsys.OperationLogViewer{
				{SystemAccountID: owner, Reason: "resource_owner"},
			}
		}
		d.Sink.Record(entry, r)
	}
	setNoStoreHeaders(w)
	kernel.WriteOK(w, result, "")
}

// pipelineErrorMessage mirrors the import/export catch blocks: any pipeline
// error renders as 400 with the error message.
func pipelineErrorMessage(err error, fallback string) string {
	if err == nil {
		return fallback
	}
	message := strings.TrimSpace(err.Error())
	if message == "" {
		return fallback
	}
	return message
}

// batchUpdateTargets 把批量更新的逐账户结果映射为操作日志 targets（Go sink
// 契约形状，Relation 语义对齐 groups 入口的 "affected"）。
func batchUpdateTargets(items []BatchUpdateItem, owner string) []authsys.OperationLogTarget {
	targets := make([]authsys.OperationLogTarget, 0, len(items))
	for _, item := range items {
		targets = append(targets, authsys.OperationLogTarget{
			TargetType:                 "account",
			TargetID:                   item.ID,
			TargetOwnerSystemAccountID: owner,
			Relation:                   "affected",
		})
	}
	return targets
}

// recordBatchBackgroundProbeAudits 逐账户落批量探活翻转的专用审计事件
// （总开关设计 §10）：事件名、摘要、明细与单账户 routes.go 同源；批量在
// 提交并执行提交后运行态清理后产出明细，因此能记录归一化与清理结果。
func (d *Deps) recordBatchBackgroundProbeAudits(auth *authsys.AuthContext, access AccessScope, result *BatchUpdateResult, r *http.Request) {
	for _, audit := range result.BackgroundProbeAudits {
		if audit.Event == "" {
			continue
		}
		changes := make([]authsys.OperationLogChange, 0, len(audit.Details))
		for _, detail := range audit.Details {
			changes = append(changes, safeChange(detail.Field, accountPatchChangeLabel(detail.Field), detail.Before, detail.After))
		}
		action := "account_background_probe_disabled"
		summary := "关闭 AI 账户后台自动探测：" + audit.AccountName
		if audit.Event == "enabled" {
			action = "account_background_probe_enabled"
			summary = "开启 AI 账户后台自动探测：" + audit.AccountName
		}
		d.Sink.Record(authsys.OperationLogEntry{
			ActorSystemAccountID:          auth.SystemAccountID,
			ActorUsername:                 auth.Username,
			ActorDisplayName:              auth.DisplayName,
			ActorRole:                     auth.Role,
			OperationScopeSystemAccountID: audit.OwnerSystemAccountID,
			Mode:                          operationMode(access),
			Module:                        "accounts",
			Action:                        action,
			OperationKey:                  "accounts." + action,
			ResourceType:                  "account",
			ResourceID:                    audit.AccountID,
			ResourceName:                  audit.AccountName,
			Summary:                       summary,
			Changes:                       changes,
			Viewers: []authsys.OperationLogViewer{
				{SystemAccountID: audit.OwnerSystemAccountID, Reason: "resource_owner"},
			},
		}, r)
	}
}
