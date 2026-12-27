package groups

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
	"github.com/huanminabc/juhe-ai/backend-go-platform/modeldemand"
)

type modelRecoveryStore interface {
	Snapshot(context.Context, string) (modeldemand.GroupSnapshot, error)
	SetPriority(context.Context, string, string, string, bool) error
}

type recoveryPriority struct {
	Model    string `json:"model"`
	Family   string `json:"family"`
	Priority *bool  `json:"priority"`
}

// Group use grants do not grant access to the owner's recovery ledger.
func (d *Deps) modelRecovery(w http.ResponseWriter, r *http.Request, access AccessScope) {
	ctx := r.Context()
	group, err := d.Store.loadGroupFacts(ctx, d.Store.db, r.PathValue("id"))
	var codeErr *CodeError
	if err != nil && !(errors.As(err, &codeErr) && codeErr.Status == http.StatusNotFound) {
		d.writeMutationError(w, err)
		return
	}
	owner := access.manageableID()
	if err != nil || (owner == "" && !access.IsAdmin) || (owner != "" && owner != group.systemAccountID) {
		kernel.WriteError(w, http.StatusNotFound, "分组不存在")
		return
	}
	if group.groupKind != GroupKindStandard {
		d.writeMutationError(w, codeError(400, CodeGroupKindConflict, "仅普通分组支持模型恢复"))
		return
	}
	var input recoveryPriority
	if r.Method == http.MethodPatch {
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF ||
			strings.TrimSpace(input.Model) == "" || strings.TrimSpace(input.Family) == "" || input.Priority == nil {
			kernel.WriteBadRequest(w, "请指定模型、入口协议族和优先恢复标记")
			return
		}
	}
	if d.ModelRecovery == nil {
		kernel.WriteErrorCause(r, w, http.StatusServiceUnavailable, "模型恢复服务暂时不可用", errors.New("model recovery ledger unavailable"))
		return
	}
	snapshot, err := d.ModelRecovery.Snapshot(ctx, group.id)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusServiceUnavailable, "模型恢复状态暂不可用", err)
		return
	}
	if r.Method != http.MethodPatch {
		var refillAt *time.Time
		if snapshot.EmergencyRefillAtMs > 0 {
			next := time.UnixMilli(snapshot.EmergencyRefillAtMs).UTC()
			refillAt = &next
		}
		kernel.WriteOK(w, map[string]any{
			"standbyRemaining":   snapshot.StandbyRemaining,
			"emergencyRemaining": snapshot.EmergencyRemaining,
			"emergencyRunning":   snapshot.EmergencyRunning,
			"emergencyRefillAt":  refillAt,
			"priority":           snapshot.Priority, "targets": snapshot.Targets,
		}, "")
		return
	}
	// Keep the ability to unmark a target after its demand has expired. Do not
	// allow arbitrary model names to create persistent priority entries.
	before := slices.Contains(snapshot.Priority, modeldemand.Target{Model: input.Model, Family: input.Family})
	if *input.Priority && !before && !slices.ContainsFunc(snapshot.Targets, func(t modeldemand.TargetStatus) bool {
		return t.Model == input.Model && t.Family == input.Family
	}) {
		kernel.WriteError(w, http.StatusConflict, "模型恢复目标已变更，请刷新后重试")
		return
	}
	if before != *input.Priority {
		if err := d.ModelRecovery.SetPriority(ctx, group.id, input.Model, input.Family, *input.Priority); err != nil {
			kernel.WriteErrorCause(r, w, http.StatusServiceUnavailable, "优先恢复标记保存失败，请刷新后重试", err)
			return
		}
		if d.Sink != nil {
			auth := authsys.AuthContextFrom(r)
			d.Sink.Record(authsys.OperationLogEntry{
				ActorSystemAccountID: auth.SystemAccountID, ActorUsername: auth.Username,
				ActorDisplayName: auth.DisplayName, ActorRole: auth.Role,
				OperationScopeSystemAccountID: group.systemAccountID, Mode: operationMode(access),
				Module: "groups", Action: "update", OperationKey: "groups.update",
				ResourceType: "group", ResourceID: group.id, ResourceName: group.name,
				Summary: "更新分组优先恢复标记：" + group.name,
				Changes: []authsys.OperationLogChange{
					{Field: "model", Label: "模型", After: input.Model},
					{Field: "family", Label: "入口协议族", After: input.Family},
					{Field: "priority", Label: "优先恢复", BeforeValue: before, AfterValue: *input.Priority},
				},
				Viewers: []authsys.OperationLogViewer{{SystemAccountID: group.systemAccountID, Reason: "resource_owner"}},
			}, r)
		}
	}
	kernel.WriteOK(w, input, "")
}
