// write_handlers.go carries the remaining write family handlers:
// PATCH /{code}/models/{modelId} (the built-in fork with the admin gate and
// operation log plus the global-only custom fork) and DELETE
// /{code}/models/{modelId}. 管理 API 仅管理员可用。
package providers

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
	"github.com/huanminabc/juhe-ai/backend-go-platform/mediapricing"
)

// patchModel serves PATCH /{code}/models/{modelId}: ids outside the
// custom_model_ prefix resolve the built-in provider_model_catalog fork
// first; everything else is a scope='global' custom row. 普通用户一律 403。
func (d *Deps) patchModel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	auth := authsys.AuthContextFrom(r)
	if !isAdminRole(auth.Role) {
		kernel.WriteError(w, http.StatusForbidden, "只有管理员可以维护模型配置")
		return
	}
	body, ok := decodeModelBody(w, r)
	if !ok {
		return
	}
	modelID := r.PathValue("modelId")
	if !strings.HasPrefix(modelID, "custom_model_") {
		builtIn, err := d.Store.findBuiltInModelPatchState(ctx, modelID)
		if err != nil {
			kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
			return
		}
		if builtIn != nil {
			d.patchBuiltInModel(w, r, auth, builtIn, body)
			return
		}
	}
	existing, err := d.Store.findCustomProviderModelByID(ctx, modelID)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	if existing == nil || existing.ProviderCode != r.PathValue("code") {
		kernel.WriteNotFound(w, "自定义模型不存在")
		return
	}
	parsed, ok := parseCustomModelBody(body, customModelParseOptions{
		allowNotes:                  true,
		allowCapabilityDeclarations: true,
		requireExpectedUpdatedAt:    true,
		statusValues:                []string{"draft", "active", "disabled"},
	})
	if !ok {
		kernel.WriteBadRequest(w, "自定义模型参数无效")
		return
	}
	if parsed.hasMediaPricingConflict() {
		kernel.WriteBadRequest(w, "不能同时提交统一媒体价格与旧价格字段")
		return
	}
	if parsed.present["mediaPricing"] && parsed.values.MediaPricing == nil &&
		existing.MediaPricing != nil && existing.Scope == catalogScopeGlobal {
		kernel.WriteBadRequest(w, "目录模型不允许清空统一媒体价格")
		return
	}
	if existing.UpdatedAt != parsed.expectedUpdatedAt {
		kernel.WriteError(w, http.StatusConflict, "模型已被其他操作更新，请刷新后重试")
		return
	}
	fields := make([]string, 0, len(parsed.present))
	for key := range parsed.present {
		fields = append(fields, key)
	}
	next := mergedCustomModelUpsertInput(existing, parsed)
	if requiresCustomModelPatchValidation(parsed) {
		// 已有媒体模板行的目录 mode 可能投影为 chat/空（Gemini
		// generate_content 图像行、无 endpoint modes 的迁移行）：编辑既有
		// 价格/日期时按既有模板放行 kind 推断；新建媒体模板仍严格拒绝。
		if message := validateCustomModelPricingAllowUnknown(existing.ProviderCode, next, existing.MediaPricing != nil); message != "" {
			kernel.WriteBadRequest(w, message)
			return
		}
	}
	cleanup := (*defaultReferenceCleanupInput)(nil)
	if customModelDefaultUsabilityTransitioned(existing, next) {
		input, err := d.Store.defaultReferenceCleanupTargets(ctx, existing.ProviderCode, existing.Model, true)
		if err != nil {
			kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
			return
		}
		cleanup = input
	}
	outcome, err := d.Store.patchCustomProviderModel(ctx, existing, next, fields, parsed.expectedUpdatedAt, cleanup)
	if err != nil {
		kernel.WriteBadRequest(w, err.Error())
		return
	}
	if outcome.Kind == "conflict" {
		kernel.WriteError(w, http.StatusConflict, "模型已被其他操作更新，请刷新后重试")
		return
	}
	// Node patchCustomProviderModelAsync notifies only on the updated kind:
	// no_op (assignments collapsed) and conflict commits stay silent.
	if outcome.Kind == "updated" {
		d.notifyCommittedModelCacheInvalidation(modelCacheSavedReason)
	}
	kernel.WriteOK(w, mutationResultBody(outcome.Record.ID, outcome.Record.ProviderCode, outcome.Record.Model,
		outcome.Record.Status, outcome.Record.UpdatedAt, outcome.ClearedDefaultHealthCheckProviderCodes), "")
}

// patchBuiltInModel renders the built-in fork of PATCH: only price fields
// (and expectedUpdatedAt) are mutable; identity, official capabilities,
// status and deletion stay read-only (供应商与上游协议面重构设计 §11.4).
func (d *Deps) patchBuiltInModel(w http.ResponseWriter, r *http.Request, auth *authsys.AuthContext, builtIn *ModelCatalogItem, body map[string]json.RawMessage) {
	if builtIn.ProviderCode != r.PathValue("code") {
		kernel.WriteNotFound(w, "模型不存在")
		return
	}
	if !isAdminRole(auth.Role) {
		kernel.WriteError(w, http.StatusForbidden, "只有管理员可以维护内置模型配置")
		return
	}
	for key := range body {
		if !builtinPatchPriceKeys[key] && key != "expectedUpdatedAt" {
			kernel.WriteBadRequest(w, "内置模型只允许修改价格配置")
			return
		}
	}
	parsed, ok := parseCustomModelBody(body, customModelParseOptions{
		requireExpectedUpdatedAt: true,
	})
	if !ok {
		kernel.WriteBadRequest(w, "内置模型配置参数无效")
		return
	}
	if parsed.hasMediaPricingConflict() {
		kernel.WriteBadRequest(w, "不能同时提交统一媒体价格与旧价格字段")
		return
	}
	if parsed.present["mediaPricing"] && parsed.values.MediaPricing == nil && builtIn.HasMediaPricing {
		kernel.WriteBadRequest(w, "目录模型不允许清空统一媒体价格")
		return
	}
	if builtIn.UpdatedAt != parsed.expectedUpdatedAt {
		kernel.WriteError(w, http.StatusConflict, "模型已被其他操作更新，请刷新后重试")
		return
	}
	submitted := builtInSubmittedFields(parsed)
	patch := configurationChanges(builtIn, submitted)
	if len(patch) == 0 {
		kernel.WriteOK(w, mutationResultBody(builtIn.ID, builtIn.ProviderCode, builtIn.Model, builtIn.Status, builtIn.UpdatedAt, nil), "")
		return
	}
	next := mergedBuiltInItem(builtIn, patch)
	if requiresBuiltInModelPatchValidation(patch) {
		if message := validateBuiltInPriceConfiguration(next); message != "" {
			kernel.WriteBadRequest(w, message)
			return
		}
		if message := validateBuiltInModelCompletenessAllowUnknown(next, builtIn.HasMediaPricing); message != "" {
			kernel.WriteBadRequest(w, message)
			return
		}
	}
	// Price-only patch cannot change status/catalogVisibility/mode/protocols
	// or shutdownDate, so default-usability cleanup never applies here.
	saved, err := d.Store.patchBuiltInModelConfiguration(r.Context(), builtIn, patch, parsed.expectedUpdatedAt, nil)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	if saved == nil {
		kernel.WriteError(w, http.StatusConflict, "模型已被其他操作更新，请刷新后重试")
		return
	}
	// Node patchBuiltInProviderModelConfigurationAsync notifies after the
	// committed update (changes > 0, saved confirmed) and before the route's
	// operation log; the no-change fork above stays silent.
	d.notifyCommittedModelCacheInvalidation(modelCacheConfigurationUpdatedReason)
	d.recordModelConfigurationLog(r, auth, builtIn, next, patch)
	kernel.WriteOK(w, mutationResultBody(saved.ID, saved.ProviderCode, saved.Model, saved.Status, saved.UpdatedAt, nil), "")
}

// recordModelConfigurationLog ports the recordOperationLogAsync call of the
// built-in PATCH route.
func (d *Deps) recordModelConfigurationLog(r *http.Request, auth *authsys.AuthContext, before, after *ModelCatalogItem, patch []builtinPatchField) {
	if d.Sink == nil {
		return
	}
	fields := make([]string, 0, len(patch))
	for _, field := range patch {
		fields = append(fields, field.Name)
	}
	d.Sink.Record(authsys.OperationLogEntry{
		ActorSystemAccountID: auth.SystemAccountID,
		ActorUsername:        auth.Username,
		ActorDisplayName:     auth.DisplayName,
		ActorRole:            auth.Role,
		Mode:                 "write",
		Module:               "providers",
		Action:               "update_model_configuration",
		OperationKey:         "providers.update_model_configuration",
		ResourceType:         "provider_model",
		ResourceID:           before.ID,
		ResourceName:         before.Model,
		Summary:              "更新模型配置：" + after.Model,
		DetailLevel:          "full",
		VisibilityScope:      "admin_only",
		Changes: []authsys.OperationLogChange{{
			Field:  "configuration",
			Label:  "模型配置",
			Before: string(mustJSON(builtInPatchSnapshot(before, fields))),
			After:  string(mustJSON(builtInPatchSnapshot(after, fields))),
		}},
	}, r)
}

func builtInPatchSnapshot(item *ModelCatalogItem, fields []string) map[string]any {
	snapshot := map[string]any{}
	for _, field := range fields {
		snapshot[field] = builtInCurrentValue(item, field)
	}
	return snapshot
}

// builtinPatchPriceKeys is the built-in PATCH field whitelist: identity,
// official capability declarations, status/visibility and deletion stay
// read-only; only price configuration (including mediaPricing) is mutable.
var builtinPatchPriceKeys = map[string]bool{
	"inputUsdPer1M":               true,
	"outputUsdPer1M":              true,
	"cachedInputUsdPer1M":         true,
	"cacheWriteUsdPer1M":          true,
	"cacheWrite1hUsdPer1M":        true,
	"cacheStorageUsdPer1MPerHour": true,
	"serviceTierPrices":           true,
	"imageInputUsdPer1M":          true,
	"imageOutputUsdPer1M":         true,
	"audioInputUsdPer1M":          true,
	"audioOutputUsdPer1M":         true,
	"outputUsdPerImage":           true,
	"mediaPricing":                true,
}

// builtInSubmittedFields converts the parsed price-only body into the
// submitted patch field list (JSON value semantics preserved).
func builtInSubmittedFields(parsed *customModelParsedInput) []builtinPatchField {
	fields := []builtinPatchField{}
	values := parsed.values
	for key := range parsed.present {
		if !builtinPatchPriceKeys[key] {
			continue
		}
		switch key {
		case "inputUsdPer1M":
			fields = append(fields, builtinPatchField{Name: key, Value: jsonNullable(values.InputUsdPer1M)})
		case "outputUsdPer1M":
			fields = append(fields, builtinPatchField{Name: key, Value: jsonNullable(values.OutputUsdPer1M)})
		case "cachedInputUsdPer1M":
			fields = append(fields, builtinPatchField{Name: key, Value: jsonNullable(values.CachedInputUsdPer1M)})
		case "cacheWriteUsdPer1M":
			fields = append(fields, builtinPatchField{Name: key, Value: jsonNullable(values.CacheWriteUsdPer1M)})
		case "cacheWrite1hUsdPer1M":
			fields = append(fields, builtinPatchField{Name: key, Value: jsonNullable(values.CacheWrite1hUsdPer1M)})
		case "cacheStorageUsdPer1MPerHour":
			fields = append(fields, builtinPatchField{Name: key, Value: jsonNullable(values.CacheStorageUsdPer1MPerHour)})
		case "serviceTierPrices":
			fields = append(fields, builtinPatchField{Name: key, Value: serviceTierPricesToAny(values.ServiceTierPrices)})
		case "imageInputUsdPer1M":
			fields = append(fields, builtinPatchField{Name: key, Value: jsonNullable(values.ImageInputUsdPer1M)})
		case "imageOutputUsdPer1M":
			fields = append(fields, builtinPatchField{Name: key, Value: jsonNullable(values.ImageOutputUsdPer1M)})
		case "audioInputUsdPer1M":
			fields = append(fields, builtinPatchField{Name: key, Value: jsonNullable(values.AudioInputUsdPer1M)})
		case "audioOutputUsdPer1M":
			fields = append(fields, builtinPatchField{Name: key, Value: jsonNullable(values.AudioOutputUsdPer1M)})
		case "outputUsdPerImage":
			fields = append(fields, builtinPatchField{Name: key, Value: jsonNullable(values.OutputUsdPerImage)})
		case "mediaPricing":
			var value any
			if values.MediaPricing != nil {
				value = mediaPricingCanonicalString(values.MediaPricing)
			}
			fields = append(fields, builtinPatchField{Name: key, Value: value})
		}
	}
	return fields
}

// jsonNullable widens a pointer into the JSON value space (nil = null).
func jsonNullable[T any](value *T) any {
	if value == nil {
		return nil
	}
	return *value
}

// mergedBuiltInItem applies the diffed price patch onto the current row for
// the validation reads ({...builtIn, ...configurationPatch}). Non-price
// fields are outside the built-in PATCH contract and never reach this merge.
func mergedBuiltInItem(current *ModelCatalogItem, patch []builtinPatchField) *ModelCatalogItem {
	next := *current
	for _, field := range patch {
		switch field.Name {
		case "inputUsdPer1M":
			next.InputUsdPer1M = pointerFromJSON[float64](field.Value)
		case "outputUsdPer1M":
			next.OutputUsdPer1M = pointerFromJSON[float64](field.Value)
		case "cachedInputUsdPer1M":
			next.CachedInputUsdPer1M = pointerFromJSON[float64](field.Value)
		case "cacheWriteUsdPer1M":
			next.CacheWriteUsdPer1M = pointerFromJSON[float64](field.Value)
		case "cacheWrite1hUsdPer1M":
			next.CacheWrite1hUsdPer1M = pointerFromJSON[float64](field.Value)
		case "cacheStorageUsdPer1MPerHour":
			next.CacheStorageUsdPer1MPerHour = pointerFromJSON[float64](field.Value)
		case "serviceTierPrices":
			next.ServiceTierPrices = normalizeServiceTierPricesValue(serviceTierPricesFromAny(field.Value))
		case "imageInputUsdPer1M":
			next.ImageInputUsdPer1M = pointerFromJSON[float64](field.Value)
		case "imageOutputUsdPer1M":
			next.ImageOutputUsdPer1M = pointerFromJSON[float64](field.Value)
		case "audioInputUsdPer1M":
			next.AudioInputUsdPer1M = pointerFromJSON[float64](field.Value)
		case "audioOutputUsdPer1M":
			next.AudioOutputUsdPer1M = pointerFromJSON[float64](field.Value)
		case "outputUsdPerImage":
			next.OutputUsdPerImage = pointerFromJSON[float64](field.Value)
		case "mediaPricing":
			if text, ok := field.Value.(string); ok && strings.TrimSpace(text) != "" {
				if parsed, err := mediapricing.Parse([]byte(text)); err == nil {
					if canonical, canonicalErr := parsed.CanonicalJSON(); canonicalErr == nil {
						next.MediaPricing = canonical
						next.HasMediaPricing = true
					}
				}
			} else {
				next.MediaPricing = nil
				next.HasMediaPricing = false
			}
		}
	}
	return &next
}

func pointerFromJSON[T int64 | float64 | string](value any) *T {
	typed, ok := value.(T)
	if !ok {
		return nil
	}
	return &typed
}

func stringSliceFromJSON(value any) []string {
	items, ok := value.([]any)
	if !ok {
		return []string{}
	}
	output := make([]string, 0, len(items))
	for _, item := range items {
		if text, ok := item.(string); ok {
			output = append(output, text)
		}
	}
	return output
}

// validateBuiltInPriceConfiguration validates the cross-field rules of a
// price-only built-in patch. Official capabilities (mode, supported tiers and
// reasoning efforts) are read-only here, so the legacy mode projection must
// not be reinterpreted through the custom-model mode vocabulary; only tier
// price membership is re-checked against the declared supported tiers.
func validateBuiltInPriceConfiguration(next *ModelCatalogItem) string {
	return validateServiceTierPriceKeys(nil, next.SupportedServiceTiers, next.ServiceTierPrices)
}

// requiresCustomModelPatchValidation ports requiresCustomModelPatchValidation.
func requiresCustomModelPatchValidation(parsed *customModelParsedInput) bool {
	if parsed.status == "active" {
		return true
	}
	for key := range parsed.present {
		if providerModelValidationFields[key] {
			return true
		}
	}
	return false
}

// requiresBuiltInModelPatchValidation reports whether the price patch needs
// capability/completeness validation. The built-in PATCH whitelist contains
// only price keys, all of which participate in pricing validation.
func requiresBuiltInModelPatchValidation(patch []builtinPatchField) bool {
	for _, field := range patch {
		if builtinPatchPriceKeys[field.Name] {
			return true
		}
	}
	return false
}

// customModelDefaultUsabilityTransitioned ports
// providerModelDefaultUsabilityTransitionedToUnavailable for custom records:
// next is the merged record, custom rows carry catalogVisible = true.
func customModelDefaultUsabilityTransitioned(current *customProviderModelRecord, next customProviderModelUpsertInput) bool {
	before := providerModelIsUsableAsDefault(current.Status, boolPtr(true), current.ShutdownDate, current.Mode, current.SupportedAPIProtocols)
	afterStatus := next.Status
	if afterStatus == "" {
		afterStatus = current.Status
	}
	after := providerModelIsUsableAsDefault(afterStatus, boolPtr(true), next.ShutdownDate, next.Mode, next.SupportedAPIProtocols)
	return before && !after
}

// builtinDefaultUsabilityTransitioned is gone: built-in PATCH is price-only,
// so status/catalogVisibility/mode/protocols/shutdownDate cannot transition.
func boolPtr(value bool) *bool { return &value }

// mergedCustomModelUpsertInput builds the merged next input
// ({...existing, ...submittedPatch, defaultReasoningEffort: null, scope}).
func mergedCustomModelUpsertInput(existing *customProviderModelRecord, parsed *customModelParsedInput) customProviderModelUpsertInput {
	next := customProviderModelUpsertInput{
		ProviderCode:                existing.ProviderCode,
		Model:                       existing.Model,
		Scope:                       existing.Scope,
		Status:                      existing.Status,
		Mode:                        existing.Mode,
		SupportedAPIProtocols:       existing.SupportedAPIProtocols,
		SupportedServiceTiers:       existing.SupportedServiceTiers,
		SupportedReasoningEfforts:   existing.SupportedReasoningEfforts,
		SupportedToolsByProtocol:    existing.SupportedToolsByProtocol,
		InputModalities:             existing.InputModalities,
		OutputModalities:            existing.OutputModalities,
		DefaultReasoningEffort:      nil,
		ReleaseDate:                 existing.ReleaseDate,
		ShutdownDate:                existing.ShutdownDate,
		ContextWindowTokens:         existing.ContextWindowTokens,
		MaxInputTokens:              existing.MaxInputTokens,
		MaxOutputTokens:             existing.MaxOutputTokens,
		InputUsdPer1M:               existing.InputUsdPer1M,
		OutputUsdPer1M:              existing.OutputUsdPer1M,
		CachedInputUsdPer1M:         existing.CachedInputUsdPer1M,
		CacheWriteUsdPer1M:          existing.CacheWriteUsdPer1M,
		CacheWrite1hUsdPer1M:        existing.CacheWrite1hUsdPer1M,
		CacheStorageUsdPer1MPerHour: existing.CacheStorageUsdPer1MPerHour,
		ServiceTierPrices:           existing.ServiceTierPrices,
		ImageInputUsdPer1M:          existing.ImageInputUsdPer1M,
		ImageOutputUsdPer1M:         existing.ImageOutputUsdPer1M,
		AudioInputUsdPer1M:          existing.AudioInputUsdPer1M,
		AudioOutputUsdPer1M:         existing.AudioOutputUsdPer1M,
		OutputUsdPerImage:           existing.OutputUsdPerImage,
		MediaPricing:                existing.MediaPricing.Clone(),
		PricingNotes:                existing.PricingNotes,
		CapabilityNotes:             existing.CapabilityNotes,
		Notes:                       existing.Notes,
	}
	applyParsedCustomModelFields(&next, parsed)
	next.DefaultReasoningEffort = nil
	return next
}

func stringValueOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// deleteModel serves DELETE /{code}/models/{modelId}: the transactional
// default-reference cleanup for scope='global' custom rows. 支持项/映射不阻断
// 删除（自定义模型与模型映射设计 §11.3：旧「模型已绑定 AI 账户」409 随
// revision 37 改造删除，支持项经 catalog_model_id ON DELETE SET NULL 引用目录
// 行、映射目标指向支持项行）；历史引用守卫在现行 schema 无命中（用量/审计存
// model/upstream_model 文本，无表以 models.id 外键引用目录行）。
func (d *Deps) deleteModel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	auth := authsys.AuthContextFrom(r)
	if !isAdminRole(auth.Role) {
		kernel.WriteError(w, http.StatusForbidden, "只有管理员可以维护模型配置")
		return
	}
	existing, err := d.Store.findCustomProviderModelByID(ctx, r.PathValue("modelId"))
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	if existing == nil || existing.ProviderCode != r.PathValue("code") {
		kernel.WriteNotFound(w, "自定义模型不存在")
		return
	}
	cleanup, err := d.Store.defaultReferenceCleanupTargets(ctx, existing.ProviderCode, existing.Model, true)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	deleted, err := d.Store.deleteCustomProviderModel(ctx, existing.ID, cleanup)
	if err != nil {
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	// Node deleteCustomProviderModelAsync notifies only when the delete
	// removed a row (changes > 0).
	if deleted {
		d.notifyCommittedModelCacheInvalidation(modelCacheDeletedReason)
	}
	kernel.WriteOK(w, map[string]any{"deleted": deleted}, "")
}
