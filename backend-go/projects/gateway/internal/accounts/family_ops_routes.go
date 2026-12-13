package accounts

// 父行族级操作路由（设计 §6.3/§13.5）：lock/unlock、status、traffic-migration。

import (
	"errors"
	"net/http"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

// recordFamilyOperation 统一父行族级操作日志（复审 M4）：PATCH/DELETE/lock/
// status/traffic-migration 之前没有审计记录，和普通账户写面不一致。owner 为
// 资源所属系统账号（来自父表），viewer 走 resource_owner。
func (d *Deps) recordFamilyOperation(r *http.Request, access AccessScope, action, operationKey, familyID, familyName, owner, summary string, changes []authsys.OperationLogChange, targets []authsys.OperationLogTarget) {
	if d.Sink == nil {
		return
	}
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		return
	}
	viewers := []authsys.OperationLogViewer{}
	if owner != "" {
		viewers = append(viewers, authsys.OperationLogViewer{SystemAccountID: owner, Reason: "resource_owner"})
	}
	d.Sink.Record(authsys.OperationLogEntry{
		ActorSystemAccountID:          auth.SystemAccountID,
		ActorUsername:                 auth.Username,
		ActorDisplayName:              auth.DisplayName,
		ActorRole:                     auth.Role,
		OperationScopeSystemAccountID: owner,
		Mode:                          operationMode(access),
		Module:                        "accounts",
		Action:                        action,
		OperationKey:                  operationKey,
		ResourceType:                  "account_family",
		ResourceID:                    familyID,
		ResourceName:                  familyName,
		Summary:                       summary,
		Changes:                       changes,
		Targets:                       targets,
		Viewers:                       viewers,
	}, r)
}

func (d *Deps) familyLockHandler(enabled bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		access := requestScope(r)
		familyID := r.PathValue("id")
		detail, err := d.Store.SetFamilyLock(r.Context(), access, familyID, enabled)
		if err != nil {
			d.writeFamilyError(w, err)
			return
		}
		action, verb := "unlock", "关闭"
		if enabled {
			action, verb = "lock", "开启"
		}
		d.recordFamilyOperation(r, access, action, "accounts."+action, familyID, detail.Name, detail.OwnerSystemAccountID,
			verb+"族级锁死："+detail.Name,
			[]authsys.OperationLogChange{{Field: "lockEnabled", Label: "族级锁死", AfterValue: enabled}},
			[]authsys.OperationLogTarget{{TargetType: "account_family", TargetID: familyID, TargetName: detail.Name,
				TargetOwnerSystemAccountID: detail.OwnerSystemAccountID, Relation: "updated"}})
		setNoStoreHeaders(w)
		kernel.WriteOK(w, detail, "")
	}
}

func (d *Deps) familyStatusHandler(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	if len(body) != 1 {
		kernel.WriteBadRequest(w, "整族启停参数无效")
		return
	}
	status, ok := body["status"].(string)
	if !ok {
		kernel.WriteBadRequest(w, "status 必须是字符串")
		return
	}
	access := requestScope(r)
	familyID := r.PathValue("id")
	result, err := d.Store.SetFamilyStatus(r.Context(), access, familyID, status)
	if err != nil {
		d.writeFamilyError(w, err)
		return
	}
	verb := "停用"
	if status == "active" {
		verb = "启用"
	}
	d.recordFamilyOperation(r, access, "update", "accounts.update", familyID, result.familyName, result.ownerSystemAccountID,
		verb+"整族："+result.familyName,
		[]authsys.OperationLogChange{{Field: "status", Label: "状态", AfterValue: status}},
		[]authsys.OperationLogTarget{{TargetType: "account_family", TargetID: familyID, TargetName: result.familyName,
			TargetOwnerSystemAccountID: result.ownerSystemAccountID, Relation: "updated"}})
	setNoStoreHeaders(w)
	kernel.WriteOK(w, result, "")
}

func (d *Deps) familyTrafficHandler(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if !kernel.DecodeJSON(w, r, &body) {
		return
	}
	input, message := parseTrafficMigrationBody(body)
	if message != "" {
		kernel.WriteBadRequest(w, message)
		return
	}
	access := requestScope(r)
	result, err := d.Store.MigrateFamilyTraffic(r.Context(), access, r.PathValue("id"), input)
	if err != nil {
		d.writeFamilyError(w, err)
		return
	}
	// 运行时会话交接（与单账户 traffic-migration 同口径）：对每个已成功迁出
	// 的子账户调用迁移器并汇总会话数；已接线迁移器失败是显式 400 出口，绝不
	// 静默丢弃计数；未接线时保持 0。
	if migrator := d.Store.wiredTrafficRuntimeMigrator(); migrator != nil {
		for _, memberResult := range result.members {
			count, migrateErr := migrator.MigrateOpenAIAccountTrafficRuntime(r.Context(), buildRuntimeMigrationInput(memberResult, input, access))
			if migrateErr != nil {
				kernel.WriteBadRequest(w, migrateErr.Error())
				return
			}
			result.MigratedSessionCount += count
		}
	}
	targetName := ""
	sourceStatus := string(input.SourceStatus)
	if len(result.members) > 0 {
		targetName = result.members[0].TargetAccount.Name
		sourceStatus = result.members[0].SourceStatus
	}
	d.recordFamilyOperation(r, access, "traffic_migration", "accounts.traffic_migration", result.FamilyID,
		result.familyName, result.ownerSystemAccountID,
		"迁移整族流量："+result.familyName,
		[]authsys.OperationLogChange{{Field: "targetAccount", Label: "目标账户", After: targetName},
			{Field: "sourceStatus", Label: "源账户状态", After: sourceStatus}},
		[]authsys.OperationLogTarget{{TargetType: "account_family", TargetID: result.FamilyID, TargetName: result.familyName,
			TargetOwnerSystemAccountID: result.ownerSystemAccountID, Relation: "updated"}})
	setNoStoreHeaders(w)
	kernel.WriteOK(w, result, "")
}

func (d *Deps) writeFamilyError(w http.ResponseWriter, err error) {
	var notFound *FamilyNotFoundError
	if errors.As(err, &notFound) {
		kernel.WriteError(w, http.StatusNotFound, notFound.Error())
		return
	}
	var migrationFailure *trafficMigrationFailure
	if errors.As(err, &migrationFailure) {
		kernel.WriteBadRequest(w, migrationFailure.message)
		return
	}
	if errors.Is(err, errTrafficSameAccount) {
		kernel.WriteBadRequest(w, err.Error())
		return
	}
	d.writeError(w, err)
}
