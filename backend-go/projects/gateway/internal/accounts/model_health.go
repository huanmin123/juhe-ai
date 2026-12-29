package accounts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
	accountstest "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountstest"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest"
	"github.com/huanminabc/juhe-ai/backend-go-platform/modelhealthhourly"
)

// Model health is a current projection. It intentionally does not expose
// request/response bodies or a verification history. Prefix support items are
// omitted because they do not define a finite model list.
type modelHealthResponse struct {
	AccountID      string                 `json:"accountId"`
	ConfigRevision int64                  `json:"configRevision"`
	ExactOnly      bool                   `json:"exactOnly"`
	Summary        modelHealthSummary     `json:"summary"`
	Items          []modelHealthModelItem `json:"items"`
	Page           int                    `json:"page"`
	PageSize       int                    `json:"pageSize"`
	HasMore        bool                   `json:"hasMore"`
}

type modelHealthSummary struct {
	Total      int `json:"total"`
	Normal     int `json:"normal"`
	Abnormal   int `json:"abnormal"`
	Unverified int `json:"unverified"`
}

type modelHealthModelItem struct {
	Model         string            `json:"model"`
	Status        string            `json:"status"`
	LastUsedAt    *string           `json:"lastUsedAt,omitempty"`
	LastSuccessAt *string           `json:"lastSuccessAt,omitempty"`
	Paths         []modelHealthPath `json:"paths"`
}

type modelHealthPath struct {
	UpstreamModel   string `json:"upstreamModel,omitempty"`
	RecoveryStatus  string `json:"recoveryStatus,omitempty"`
	activityKey     ModelActivityPath
	Protocol        string  `json:"protocol"`
	Mode            string  `json:"mode"`
	Status          string  `json:"status"`
	LastCheckedAt   *string `json:"lastCheckedAt,omitempty"`
	LastSuccessAt   *string `json:"lastSuccessAt,omitempty"`
	RetryEligibleAt *string `json:"retryEligibleAt,omitempty"`
	ReasonCode      string  `json:"reasonCode,omitempty"`
	Reason          string  `json:"reason,omitempty"`
}

type modelHealthStateRow struct {
	ClientModel          string
	ClientEndpointFamily string
	FinalUpstreamModel   string
	UpstreamEndpointMode string
	Status               string
	LastCheckedAt        sql.NullString
	LastSuccessAt        sql.NullString
	RetryEligibleAt      sql.NullString
	ReasonCode           sql.NullString
	Reason               sql.NullString
}

// BusinessModelHealthObservation is the terminal fact emitted by a real
// gateway business attempt. It deliberately carries the resolved capability
// path instead of a status code or response body. The current writer accepts
// complete success and trusted transport-incomplete outcomes. Complete HTTP
// business failures remain opaque under the error-semantics contract.
type BusinessModelHealthObservation struct {
	AccountID              string
	SourceAccountID        string
	AuthorizationID        string
	SourceConfigRevision   int64
	SourceDispatchRevision int64
	ClientModel            string
	ClientEndpointFamily   string
	FinalUpstreamModel     string
	UpstreamEndpointMode   string
	ExpectedConfigRevision int64
	Outcome                string
}

// BusinessPathHealth reads the same versioned path as the list and detail APIs.
// The source and the requesting account must still share this credential.
func (s *Store) BusinessPathHealth(ctx context.Context, accountID, sourceID string, rev, sourceRevision int64, clientModel, family, upstream, mode string) (isolated bool, verifiedAt, retiredRevision int64, err error) {
	var status string
	var success sql.NullTime
	err = s.db.QueryRowContext(ctx, s.bind(`SELECT COALESCE(h.status,''), h.last_success_at,
 CASE WHEN h.config_revision<src.config_revision THEN h.config_revision ELSE 0 END
 FROM `+s.table("accounts")+` a
 JOIN `+s.table("accounts")+` src ON src.id=COALESCE(NULLIF(a.authorization_instance_source_account_id,''),a.id)
 LEFT JOIN `+s.table("account_model_health_states")+` h
 ON h.account_id=src.id AND h.config_revision<=src.config_revision
 AND h.client_model=? AND h.client_endpoint_family=? AND h.final_upstream_model=? AND h.upstream_endpoint_mode=?
 WHERE a.id=? AND a.deleted_at IS NULL AND src.id=? AND src.deleted_at IS NULL AND a.config_revision=?
 AND (?::bigint=0 OR src.config_revision=?)
 AND NOT EXISTS (
   SELECT 1 FROM `+s.table("model_quality_targets")+` qt
   WHERE qt.account_id=src.id AND qt.model=? AND qt.protocol=? AND qt.enforced=1)
 AND (a.authorization_instance_source_account_id IS NULL OR EXISTS (
   SELECT 1 FROM `+s.table("resource_authorizations")+` grants
   WHERE grants.id = a.authorization_instance_authorization_id AND grants.status='active'
     AND grants.resource_type='account' AND grants.resource_id=src.id AND grants.grantee_system_account_id=a.system_account_id
     AND (grants.expires_at IS NULL OR grants.expires_at::timestamptz>CURRENT_TIMESTAMP)))`),
		clientModel, family, upstream, mode, accountID, sourceID, rev, sourceRevision, sourceRevision, clientModel, strings.TrimPrefix(family, "stream_")).Scan(&status, &success, &retiredRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return true, 0, 0, nil
	}
	if err != nil {
		return false, 0, 0, err
	}
	// Unchanged paths advance with the source account. An older row is
	// affirmative evidence that this exact path was invalidated, not success.
	if retiredRevision > 0 {
		return false, 0, retiredRevision, nil
	}
	if status == "normal" && success.Valid {
		return false, success.Time.UnixMilli(), 0, nil
	}
	return status == "isolated", 0, 0, nil
}

// WriteBusinessModelHealth records the current model path fact for a real
// gateway request. It uses a row lock on the account revision so a concurrent
// account edit cannot race a late terminal observation and overwrite the new
// configuration's health state.
func (s *Store) WriteBusinessModelHealth(ctx context.Context, input BusinessModelHealthObservation) (string, error) {
	if input.Outcome != "complete_success" && input.Outcome != "upstream_not_complete" {
		return accounttest.HealthWritebackSkippedUnknown, nil
	}
	accountID := strings.TrimSpace(input.AccountID)
	clientModel := strings.TrimSpace(input.ClientModel)
	clientFamily := strings.TrimSpace(input.ClientEndpointFamily)
	upstreamModel := strings.TrimSpace(input.FinalUpstreamModel)
	upstreamMode := strings.TrimSpace(input.UpstreamEndpointMode)
	if accountID == "" || clientModel == "" || clientFamily == "" || upstreamModel == "" || upstreamMode == "" || input.ExpectedConfigRevision < 1 {
		return accounttest.HealthWritebackSkippedUnknown, nil
	}
	// A shared row lock fences account edits without serializing independent
	// paths behind a separate read, write and commit round trip.
	now := isoMillis(s.now())
	status, outcome := "isolated", "failure"
	var reasonCode any = "business_upstream_transport_failure"
	var reason any = "真实业务请求未完成"
	lastSuccessAt := any(nil)
	lastFailureAt := any(now)
	if input.Outcome == "complete_success" {
		status, outcome, reasonCode, reason = "normal", "success", nil, nil
		lastSuccessAt, lastFailureAt = now, nil
	}
	current, args := s.businessHealthAccount(input, accountID)
	query := fmt.Sprintf(`WITH current_account AS (%s)
    INSERT INTO %s
		(account_id, client_model, client_endpoint_family, final_upstream_model, upstream_endpoint_mode,
		 config_revision, status, last_outcome, last_checked_at, last_success_at, last_failure_at,
		 retry_eligible_at, reason_code, reason, updated_at)
		SELECT id, ?, ?, ?, ?, config_revision, ?, ?, ?, ?, ?, NULL, ?, ?, ?
        FROM current_account WHERE true
		ON CONFLICT (account_id, client_model, client_endpoint_family, final_upstream_model, upstream_endpoint_mode)
		DO UPDATE SET config_revision = EXCLUDED.config_revision, status = EXCLUDED.status,
		 last_outcome = EXCLUDED.last_outcome, last_checked_at = EXCLUDED.last_checked_at,
		 last_success_at = COALESCE(EXCLUDED.last_success_at, CASE WHEN account_model_health_states.config_revision = EXCLUDED.config_revision THEN account_model_health_states.last_success_at END),
		 last_failure_at = COALESCE(EXCLUDED.last_failure_at, CASE WHEN account_model_health_states.config_revision = EXCLUDED.config_revision THEN account_model_health_states.last_failure_at END),
		 retry_eligible_at = EXCLUDED.retry_eligible_at, reason_code = EXCLUDED.reason_code,
		 reason = EXCLUDED.reason, updated_at = EXCLUDED.updated_at
         WHERE account_model_health_states.config_revision <> EXCLUDED.config_revision
            OR account_model_health_states.status <> 'isolated'
            OR EXCLUDED.status = 'isolated'`, current, s.table("account_model_health_states"))
	if input.Outcome == "complete_success" {
		query = modelhealthhourly.WithBusinessSuccess(query)
	}
	args = append(args, clientModel, clientFamily, upstreamModel, upstreamMode,
		status, outcome, now, lastSuccessAt, lastFailureAt, reasonCode, reason, now)
	result, err := s.db.ExecContext(ensureCtx(ctx), s.bind(query), args...)
	if err != nil {
		return "", err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return "", err
	}
	if rows == 0 {
		return accounttest.HealthWritebackSkippedStale, nil
	}
	return accounttest.HealthWritebackApplied, nil
}

func (d *Deps) modelHealth(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	access := requestScope(r)
	if strings.HasPrefix(r.URL.Path, "/__aisys__/api/my-accounts/") {
		access = selfScope(r)
	}
	response, err := d.Store.ReadModelHealth(r.Context(), r.PathValue("id"), access, r.URL.Query())
	if err != nil {
		if err == errModelHealthNotFound {
			kernel.WriteError(w, http.StatusNotFound, "账户不存在")
			return
		}
		if validation, ok := err.(*ValidationError); ok {
			kernel.WriteBadRequest(w, validation.Message)
			return
		}
		kernel.WriteErrorCause(r, w, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	setNoStoreHeaders(w)
	kernel.WriteOK(w, response, "")
}

var errModelHealthNotFound = sql.ErrNoRows

// ReadModelHealth reads the visible account's exact model support items and
// joins current facts for the source account when the row is an authorized
// instance. It is kept on Store so the list summary can reuse the same rules.
func (s *Store) ReadModelHealth(ctx context.Context, accountID string, access AccessScope, query url.Values) (*modelHealthResponse, error) {
	ctx = ensureCtx(ctx)
	id := strings.TrimSpace(accountID)
	if id == "" {
		return nil, errModelHealthNotFound
	}
	// Do not route a detail read through the account list projection. ListPage
	// also builds family candidates and hydrates usage, tags, proxy state,
	// authorization stats and model-health summaries. That work is unrelated to
	// this detail response and made a single modal request hit the 15s client
	// timeout on production-sized data. This narrow lookup keeps the same owner /
	// authorized-instance visibility boundary while loading only fields used by
	// modelHealthDetailSource and the response decoration below.
	item, err := s.readModelHealthAccount(ctx, id, access)
	if err != nil {
		return nil, err
	}
	// Family containers have no model paths of their own.
	if item.RowType == "family" {
		return nil, errModelHealthNotFound
	}

	source, err := s.modelHealthDetailSource(ctx, item, &access)
	if err != nil {
		return nil, err
	}
	factID, configRevision := source.id, source.revision
	states, err := s.loadModelHealthStates(ctx, factID, configRevision)
	if err != nil {
		return nil, err
	}
	own := factID == id && item.AuthorizationInstanceSourceAccountID == nil && item.AccountAuthorizationID == nil
	items := make([]modelHealthModelItem, 0, len(source.models))
	for _, model := range source.models {
		paths := make([]modelHealthPath, 0, len(source.paths[model]))
		for _, selection := range source.paths[model] {
			key := selection.key
			pathProtocol, upstreamModel, upstreamMode, mode := key.family, key.upstream, key.mode, selection.mode
			state, observed := states[key]
			path := modelHealthPath{Protocol: pathProtocol, Mode: mode, Status: "unverified"}
			if own && upstreamModel != model {
				path.UpstreamModel = upstreamModel
			}
			if observed {
				path.Status = normalizeModelHealthStatus(state.Status)
				path.LastCheckedAt = nullableStateText(state.LastCheckedAt)
				path.LastSuccessAt = nullableStateText(state.LastSuccessAt)
				if own && path.Status == "isolated" {
					path.activityKey = ModelActivityPath{model, pathProtocol, upstreamModel, upstreamMode}
					if !item.BackgroundProbeEnabled {
						path.RecoveryStatus = "disabled"
					} else if state.RetryEligibleAt.Valid {
						if until, e := time.Parse(time.RFC3339Nano, state.RetryEligibleAt.String); e == nil && until.After(s.now()) {
							path.RecoveryStatus = "verifying"
						}
					}
				}
				path.ReasonCode = nullableStateString(state.ReasonCode)
				path.Reason = nullableStateString(state.Reason)
			}
			paths = append(paths, path)
		}
		status := aggregateModelHealth(paths)
		items = append(items, modelHealthModelItem{Model: model, Status: status, Paths: paths, LastSuccessAt: latestModelSuccess(paths)})
	}

	response := &modelHealthResponse{AccountID: id, ConfigRevision: configRevision, ExactOnly: true, Items: items}
	for _, item := range items {
		response.Summary.Total++
		switch item.Status {
		case "normal":
			response.Summary.Normal++
		case "partial", "isolated":
			response.Summary.Abnormal++
		default:
			response.Summary.Unverified++
		}
	}
	pageNo, pageSize, err := normalizeModelHealthPage(query)
	if err != nil {
		return nil, err
	}
	keyword := strings.ToLower(strings.TrimSpace(query.Get("keyword")))
	statusFilter := strings.ToLower(strings.TrimSpace(query.Get("status")))
	filtered := make([]modelHealthModelItem, 0, len(items))
	for _, current := range items {
		if keyword != "" && !strings.Contains(strings.ToLower(current.Model), keyword) {
			continue
		}
		if !modelHealthStatusMatches(current.Status, statusFilter) {
			continue
		}
		filtered = append(filtered, current)
	}
	start := (pageNo - 1) * pageSize
	if start >= len(filtered) {
		response.Items = []modelHealthModelItem{}
		response.Page, response.PageSize = pageNo, pageSize
		return response, nil
	}
	end := minInt(start+pageSize, len(filtered))
	response.Items = filtered[start:end]
	response.Page, response.PageSize = pageNo, pageSize
	response.HasMore = end < len(filtered)
	if own && s.modelActivity != nil {
		if err := s.populateActivity(ctx, id, configRevision, response.Items); err != nil {
			return nil, err
		}
	}
	return response, nil
}

func (s *Store) readModelHealthAccount(ctx context.Context, id string, access AccessScope) (ListItem, error) {
	args := []any{id}
	where := `a.id = ? AND a.deleted_at IS NULL
		AND (a.authorization_instance_authorization_id IS NULL OR authz.status IN ('active', 'paused', 'expired'))`
	if !access.CanAccessAll() {
		scoped := access.ManageableID()
		if scoped == "" {
			scoped = access.ViewerID
		}
		if scoped == "" {
			return ListItem{}, errModelHealthNotFound
		}
		readable := s.authorizedReadableIDs(ctx, access)
		ids := authorizedIDList(readable)
		if len(ids) == 0 {
			where += " AND a.system_account_id = ?"
			args = append(args, scoped)
		} else {
			where += " AND (a.system_account_id = ? OR a.id IN (" + placeholders(len(ids)) + "))"
			args = append(args, scoped)
			args = append(args, anySlice(ids)...)
		}
	}
	var item ListItem
	var sourceID, authorizationID, capabilityDomain, protocolFace, systemAccountID sql.NullString
	var configRevision int64
	var backgroundProbeEnabled int
	err := s.db.QueryRowContext(ctx, s.bind(`SELECT a.id, a.config_revision,
		COALESCE(a.capability_domain, 'chat'), COALESCE(a.protocol_face, ''),
		COALESCE(a.background_probe_enabled, 1), a.system_account_id,
		a.authorization_instance_source_account_id,
		a.authorization_instance_authorization_id
		FROM `+s.table("accounts")+` a
		LEFT JOIN `+s.table("resource_authorizations")+` authz
			ON authz.id = a.authorization_instance_authorization_id
		WHERE `+where), args...).Scan(
		&item.ID, &configRevision, &capabilityDomain, &protocolFace,
		&backgroundProbeEnabled, &systemAccountID, &sourceID, &authorizationID)
	if errors.Is(err, sql.ErrNoRows) {
		return ListItem{}, errModelHealthNotFound
	}
	if err != nil {
		return ListItem{}, err
	}
	item.ConfigRevision = configRevision
	item.CapabilityDomain = capabilityDomain.String
	item.ProtocolFace = protocolFace.String
	item.BackgroundProbeEnabled = backgroundProbeEnabled == 1
	item.AuthorizationInstanceSourceAccountID = nullPtrString(sourceID)
	item.AccountAuthorizationID = nullPtrString(authorizationID)
	item.OwnerSystemAccountID = systemAccountID.String
	item.AccessType = "owner"
	return item, nil
}

func (s *Store) modelHealthDetailSource(ctx context.Context, item ListItem, access *AccessScope) (*healthSource, error) {
	id := item.ID
	if item.CapabilityDomain == "chat" {
		if src := item.AuthorizationInstanceSourceAccountID; src != nil && *src != "" {
			id = *src
		}
		sources, err := loadHealthSources(ctx, s.db, []string{id}, "", false)
		if err != nil {
			return nil, err
		}
		if sources[id] == nil {
			return nil, errModelHealthNotFound
		}
		return sources[id], nil
	}
	// Other domains retain their existing connection-test projection.
	manual, err := s.FindManualTestOptionsContext(ctx, id, access)
	if err != nil {
		return nil, err
	}
	factID := id
	if manual != nil && strings.TrimSpace(manual.FactAccountID) != "" {
		factID = strings.TrimSpace(manual.FactAccountID)
	}
	configRevision := item.ConfigRevision
	if factID != id {
		if err := s.db.QueryRowContext(ctx, s.bind(`SELECT config_revision FROM `+s.table("accounts")+` WHERE id = ?`), factID).Scan(&configRevision); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, errModelHealthNotFound
			}
			return nil, err
		}
	}

	models, err := s.exactHealthModels(ctx, factID)
	if err != nil {
		return nil, err
	}
	protocol := strings.TrimSpace(item.ProtocolFace)
	if protocol == "" && manual != nil {
		protocol = strings.TrimSpace(manual.ProtocolCode)
	}
	modes := []string{}
	if manual != nil {
		modes = append(modes, manual.SupportedEndpointModes...)
	}
	if len(modes) == 0 && strings.TrimSpace(item.HealthCheckEndpointMode) != "" {
		modes = append(modes, strings.TrimSpace(item.HealthCheckEndpointMode))
	}
	modes = uniqueSortedStrings(modes)
	if len(modes) == 0 {
		modes = []string{""}
	}

	source := &healthSource{id: factID, revision: configRevision, models: models, paths: map[string][]healthPathSelection{}}
	for _, model := range models {
		modelModes := modes
		if manual != nil {
			if capabilities, capabilityErr := s.AccountManualTestModelCapabilities(ctx, manual, model); capabilityErr == nil && capabilities != nil && len(capabilities.TestEndpointModes) > 0 {
				modelModes = uniqueSortedStrings(capabilities.TestEndpointModes)
			}
		}
		for _, mode := range modelModes {
			pathProtocol, upstreamModel, _, upstreamMode := resolveHealthPath(manual, model, mode, protocol)
			key := modelHealthStateKey{model: model, family: pathProtocol, upstream: upstreamModel, mode: upstreamMode}
			source.paths[model] = append(source.paths[model], healthPathSelection{mode: mode, key: key})
		}
	}
	return source, nil
}

func resolveHealthPath(manual *accountstest.ManualTestContext, model, mode, fallbackProtocol string) (clientFamily, upstreamModel, upstreamFamily, upstreamMode string) {
	clientFamily = accountstest.HealthProtocolForMode(mode, fallbackProtocol)
	upstreamModel = strings.TrimSpace(model)
	upstreamFamily = clientFamily
	upstreamMode = strings.TrimSpace(mode)
	if manual == nil || upstreamModel == "" || clientFamily == "" {
		return clientFamily, upstreamModel, upstreamFamily, upstreamMode
	}
	source := manualTestModeSourceForHealth(manual)
	if mapping := accountstest.ResolveTestAccountModelMapping(source, upstreamModel, clientFamily); mapping != nil {
		if strings.TrimSpace(mapping.UpstreamModel) != "" {
			upstreamModel = strings.TrimSpace(mapping.UpstreamModel)
		}
		if strings.TrimSpace(mapping.UpstreamEndpointFamily) != "" {
			upstreamFamily = strings.TrimSpace(mapping.UpstreamEndpointFamily)
		}
		upstreamMode = modelHealthModeForFamily(upstreamFamily, mode)
	}
	return clientFamily, upstreamModel, upstreamFamily, upstreamMode
}

func modelHealthModeForFamily(family, sourceMode string) string {
	streaming := strings.HasSuffix(strings.TrimSpace(sourceMode), "_sse")
	switch strings.TrimSpace(family) {
	case "chat_completions":
		if streaming {
			return "chat_sse"
		}
		return "chat_json"
	case "responses":
		if streaming {
			return "responses_sse"
		}
		return "responses_json"
	case "messages":
		if streaming {
			return "messages_sse"
		}
		return "messages_json"
	case "generate_content", "stream_generate_content":
		if streaming {
			return "generate_content_sse"
		}
		return "generate_content_json"
	default:
		return strings.TrimSpace(sourceMode)
	}
}

func manualTestModeSourceForHealth(manual *accountstest.ManualTestContext) accountstest.ManualTestModeSource {
	if manual == nil {
		return accountstest.ManualTestModeSource{}
	}
	return accountstest.ManualTestModeSource{
		AccountID:                 manual.ID,
		ProviderCode:              manual.ProviderCode,
		ProviderProtocolProfileID: manual.ProviderProtocolProfileID,
		ProtocolCode:              manual.ProtocolCode,
		ProtocolVersion:           manual.ProtocolVersion,
		HealthCheckEndpointMode:   manual.HealthCheckEndpointMode,
		SupportedEndpointModes:    append([]string(nil), manual.SupportedEndpointModes...),
		SupportedModels:           append([]string(nil), manual.SupportedModels...),
		ModelMappings:             append([]accountscore.ModelMapping(nil), manual.ModelMappings...),
	}
}

func (s *Store) exactHealthModels(ctx context.Context, accountID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT upstream_model FROM `+s.table("account_supported_models")+` WHERE account_id = ? AND match_mode = 'exact' ORDER BY upstream_model ASC`), accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	models := []string{}
	seen := map[string]bool{}
	for rows.Next() {
		var model string
		if err := rows.Scan(&model); err != nil {
			return nil, err
		}
		model = strings.TrimSpace(model)
		if model != "" && !seen[model] {
			seen[model] = true
			models = append(models, model)
		}
	}
	return models, rows.Err()
}

type modelHealthStateKey struct{ model, family, upstream, mode string }

func (s *Store) loadModelHealthStates(ctx context.Context, accountID string, revision int64) (map[modelHealthStateKey]modelHealthStateRow, error) {
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT client_model, client_endpoint_family, final_upstream_model, upstream_endpoint_mode, status, last_checked_at, last_success_at, retry_eligible_at, reason_code, reason FROM `+s.table("account_model_health_states")+` WHERE account_id = ? AND config_revision = ?`), accountID, revision)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := map[modelHealthStateKey]modelHealthStateRow{}
	for rows.Next() {
		var row modelHealthStateRow
		if err := rows.Scan(&row.ClientModel, &row.ClientEndpointFamily, &row.FinalUpstreamModel, &row.UpstreamEndpointMode, &row.Status, &row.LastCheckedAt, &row.LastSuccessAt, &row.RetryEligibleAt, &row.ReasonCode, &row.Reason); err != nil {
			return nil, err
		}
		key := modelHealthStateKey{row.ClientModel, row.ClientEndpointFamily, row.FinalUpstreamModel, row.UpstreamEndpointMode}
		states[key] = row
		// Detail paths are keyed by the exact supported upstream model, while
		// health facts retain the client model that entered the gateway. Keep a
		// normalized alias so mapped facts resolve identically to list summaries.
		if row.FinalUpstreamModel != "" && row.FinalUpstreamModel != row.ClientModel {
			normalized := modelHealthStateKey{row.FinalUpstreamModel, row.ClientEndpointFamily, row.FinalUpstreamModel, row.UpstreamEndpointMode}
			if _, exists := states[normalized]; !exists {
				states[normalized] = row
			}
		}
	}
	return states, rows.Err()
}

func latestModelSuccess(paths []modelHealthPath) *string {
	var latest time.Time
	var result *string
	for _, path := range paths {
		if path.LastSuccessAt == nil {
			continue
		}
		if stamp, err := time.Parse(time.RFC3339Nano, *path.LastSuccessAt); err == nil && stamp.After(latest) {
			latest, result = stamp, path.LastSuccessAt
		}
	}
	return result
}

func aggregateModelHealth(paths []modelHealthPath) string {
	if len(paths) == 0 {
		return "unverified"
	}
	normal, isolated, unverified := false, false, false
	for _, path := range paths {
		switch path.Status {
		case "normal":
			normal = true
		case "isolated":
			isolated = true
		default:
			unverified = true
		}
	}
	switch {
	case !normal && !isolated:
		return "unverified"
	case normal && !isolated:
		return "normal"
	case !normal && isolated && !unverified:
		return "isolated"
	default:
		return "partial"
	}
}

func normalizeModelHealthStatus(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "normal", "isolated":
		return strings.ToLower(strings.TrimSpace(value))
	default:
		return "unverified"
	}
}

func modelHealthStatusMatches(status, filter string) bool {
	switch filter {
	case "", "all":
		return true
	case "normal":
		return status == "normal"
	case "abnormal":
		return status == "partial" || status == "isolated"
	case "unverified":
		return status == "unverified"
	default:
		return false
	}
}

func normalizeModelHealthPage(query url.Values) (int, int, error) {
	page, pageSize := 1, 100
	parse := func(key string, fallback int, max int) (int, error) {
		value := strings.TrimSpace(query.Get(key))
		if value == "" {
			return fallback, nil
		}
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 || parsed > max {
			return 0, &ValidationError{Message: key + " 必须是合法的正整数"}
		}
		return parsed, nil
	}
	var err error
	if page, err = parse("page", 1, 1000000); err != nil {
		return 0, 0, err
	}
	if pageSize, err = parse("pageSize", 100, 200); err != nil {
		return 0, 0, err
	}
	status := strings.ToLower(strings.TrimSpace(query.Get("status")))
	if status != "" && status != "all" && status != "normal" && status != "abnormal" && status != "unverified" {
		return 0, 0, &ValidationError{Message: "status 必须是 all、normal、abnormal 或 unverified"}
	}
	return page, pageSize, nil
}

func nullableStateText(value sql.NullString) *string {
	if !value.Valid || strings.TrimSpace(value.String) == "" {
		return nil
	}
	text := value.String
	return &text
}

func nullableStateString(value sql.NullString) string {
	if !value.Valid {
		return ""
	}
	return strings.TrimSpace(value.String)
}

func uniqueSortedStrings(values []string) []string {
	seen := map[string]bool{}
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" && !seen[value] {
			seen[value] = true
			result = append(result, value)
		}
	}
	sort.Strings(result)
	return result
}

// hydrateModelHealthSummaries is the batch list projection. It reads only
// exact support names and current facts, so a list page never requests one
// detail endpoint per account. Family rows and non-chat accounts stay omitted.
func (s *Store) hydrateModelHealthSummaries(ctx context.Context, items []ListItem) error {
	ids := make([]string, 0, len(items))
	indices := map[string][]int{}
	for i, item := range items {
		if item.RowType == "family" || strings.ToLower(strings.TrimSpace(item.CapabilityDomain)) != "chat" {
			continue
		}
		sourceID := item.ID
		if src := item.AuthorizationInstanceSourceAccountID; src != nil && strings.TrimSpace(*src) != "" {
			sourceID = strings.TrimSpace(*src)
		}
		if _, ok := indices[sourceID]; !ok {
			ids = append(ids, sourceID)
		}
		indices[sourceID] = append(indices[sourceID], i)
	}
	statuses, err := ModelHealthAvailability(ctx, s.db, ids, "")
	if err != nil {
		// During the additive upgrade the list can omit this optional projection.
		// The detail endpoint remains strict about storage errors.
		if isMissingModelHealthStateTable(err) {
			return nil
		}
		return err
	}
	for id, models := range statuses {
		summary := &modelHealthSummary{Total: len(models)}
		for _, status := range models {
			switch status {
			case "normal":
				summary.Normal++
			case "partial", "isolated":
				summary.Abnormal++
			default:
				summary.Unverified++
			}
		}
		for _, index := range indices[id] {
			items[index].ModelHealthSummary = summary
		}
	}
	return nil
}

func isMissingModelHealthStateTable(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "account_model_health_states") &&
		(strings.Contains(message, "does not exist") || strings.Contains(message, "undefined table"))
}

// WriteHealthVerification is the queue writeback port. It is deliberately
// current-state-only and performs a configuration-revision compare before the
// upsert, so a late result cannot overwrite a newer account configuration.
func (s *Store) WriteHealthVerification(ctx context.Context, input accounttest.HealthVerificationWriteback) (string, error) {
	accountID := strings.TrimSpace(input.AccountID)
	model := strings.TrimSpace(input.Model)
	mode := strings.TrimSpace(input.EndpointMode)
	if accountID == "" || model == "" || mode == "" || input.ExpectedConfigRevision < 1 {
		return accounttest.HealthWritebackSkippedUnknown, nil
	}
	tx := input.Tx
	if tx == nil {
		var err error
		tx, err = s.db.BeginTx(ctx, nil)
		if err != nil {
			return "", err
		}
		defer tx.Rollback()
	}
	var currentRevision, dispatchRevision int64
	var backgroundEnabled bool
	var protocol string
	var authorizationSource sql.NullString
	err := tx.QueryRowContext(ctx, s.bind(`SELECT config_revision, COALESCE(protocol_face, ''), authorization_instance_source_account_id,
		dispatch_revision, background_probe_enabled = 1 FROM `+s.table("accounts")+` WHERE id = ? AND deleted_at IS NULL FOR UPDATE`), accountID).
		Scan(&currentRevision, &protocol, &authorizationSource, &dispatchRevision, &backgroundEnabled)
	if errors.Is(err, sql.ErrNoRows) {
		return accounttest.HealthWritebackSkippedStale, nil
	}
	if err != nil {
		return "", err
	}
	if authorizationSource.Valid && strings.TrimSpace(authorizationSource.String) != "" || currentRevision != input.ExpectedConfigRevision {
		return accounttest.HealthWritebackSkippedStale, nil
	}
	if !input.Observed {
		return accounttest.HealthWritebackSkippedUnknown, nil
	}
	// 任务入队已按该版本校验可测协议。在账户行锁内使用同一事务重建映射，
	// 避免每个在途任务持有连接时又从连接池申请第二条连接。
	mappings, err := s.testService().LoadTestAccountModelMappings(ctx, tx, accountID, model)
	if err != nil {
		return "", err
	}
	models, err := s.testService().LoadTestAccountExactSupportedModels(ctx, tx, accountID)
	if err != nil {
		return "", err
	}
	if !containsString(models, model) {
		return accounttest.HealthWritebackSkippedStale, nil
	}
	manual := &accountstest.ManualTestContext{SupportedModels: models, ModelMappings: mappings}
	protocol, upstreamModel, upstreamFamily, upstreamMode := resolveHealthPath(manual, model, mode, protocol)
	if protocol == "" || upstreamModel == "" || upstreamFamily == "" || upstreamMode == "" {
		return accounttest.HealthWritebackSkippedUnknown, nil
	}
	observedAt := s.now()
	now := isoMillis(observedAt)
	status := "isolated"
	outcome := "failure"
	lastSuccessAt := any(nil)
	lastFailureAt := any(now)
	reasonCode := any("verification_failure")
	reason := any("验证时上游响应未完成")
	if input.Success {
		status = "normal"
		outcome = "success"
		lastSuccessAt = now
		lastFailureAt = nil
		reasonCode = nil
		reason = nil
	}
	query := fmt.Sprintf(`INSERT INTO %s
		(account_id, client_model, client_endpoint_family, final_upstream_model, upstream_endpoint_mode,
		 config_revision, status, last_outcome, last_checked_at, last_success_at, last_failure_at,
		 retry_eligible_at, reason_code, reason, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?, ?)
		ON CONFLICT (account_id, client_model, client_endpoint_family, final_upstream_model, upstream_endpoint_mode)
		DO UPDATE SET config_revision = EXCLUDED.config_revision, status = EXCLUDED.status,
		 last_outcome = EXCLUDED.last_outcome, last_checked_at = EXCLUDED.last_checked_at,
		 last_success_at = COALESCE(EXCLUDED.last_success_at, CASE WHEN account_model_health_states.config_revision = EXCLUDED.config_revision THEN account_model_health_states.last_success_at END),
		 last_failure_at = COALESCE(EXCLUDED.last_failure_at, CASE WHEN account_model_health_states.config_revision = EXCLUDED.config_revision THEN account_model_health_states.last_failure_at END),
		 retry_eligible_at = EXCLUDED.retry_eligible_at, reason_code = EXCLUDED.reason_code,
		 reason = EXCLUDED.reason, updated_at = EXCLUDED.updated_at`, s.table("account_model_health_states"))
	if input.TaskID != "" {
		var stale bool
		err = tx.QueryRowContext(ctx, s.bind(`SELECT EXISTS (
        SELECT 1 FROM `+s.table("account_model_health_states")+` h
        JOIN `+s.table("account_test_tasks")+` t ON t.id=? AND t.account_id=h.account_id
        WHERE h.account_id=? AND h.client_model=? AND h.client_endpoint_family=?
          AND h.final_upstream_model=? AND h.upstream_endpoint_mode=? AND h.config_revision=?
          AND h.last_failure_at >= t.created_at)`), input.TaskID, accountID, model, protocol, upstreamModel, upstreamMode, input.ExpectedConfigRevision).Scan(&stale)
		if err != nil {
			return "", err
		}
		if stale {
			return accounttest.HealthWritebackSkippedStale, nil
		}
	}
	// 只在同版本首次进入隔离时排普通复测。已休眠路径的 Redis 快照可能
	// 已回收，因此必须以 PG 旧状态判断，不能以 Redis 是否存在判断。
	var wasIsolated bool
	var retiredRevision int64
	if input.StageTransition != nil && (input.Success || backgroundEnabled) {
		var priorRevision int64
		var priorStatus string
		err = tx.QueryRowContext(ctx, s.bind(`SELECT config_revision, status FROM `+s.table("account_model_health_states")+`
			WHERE account_id=? AND client_model=? AND client_endpoint_family=? AND final_upstream_model=?
			  AND upstream_endpoint_mode=?`),
			accountID, model, protocol, upstreamModel, upstreamMode).Scan(&priorRevision, &priorStatus)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		wasIsolated = priorRevision == currentRevision && priorStatus == "isolated"
		if priorRevision < currentRevision {
			retiredRevision = priorRevision
		}
	}
	_, err = tx.ExecContext(ctx, s.bind(query), accountID, model, protocol, upstreamModel, upstreamMode, input.ExpectedConfigRevision, status, outcome, now, lastSuccessAt, lastFailureAt, reasonCode, reason, now)
	if err != nil {
		return "", err
	}
	fact := modelhealthhourly.Fact{
		AccountID: accountID, ClientModel: model, ClientEndpointFamily: protocol,
		FinalUpstreamModel: upstreamModel, UpstreamEndpointMode: upstreamMode,
		ObservedAt: now, Status: "available",
	}
	if !input.Success {
		fact.Status, fact.ReasonCode, fact.Reason = "unavailable", "verification_failure", "验证时上游响应未完成"
	}
	if err := modelhealthhourly.Record(ctx, tx, fact); err != nil {
		return "", err
	}
	if input.Tx == nil {
		if err = tx.Commit(); err != nil {
			return "", err
		}
	}
	if input.StageTransition != nil && (input.Success && wasIsolated || !input.Success && backgroundEnabled && !wasIsolated) {
		input.StageTransition(accounttest.HealthVerificationTransition{
			TaskID: input.TaskID, AccountID: accountID, ClientModel: model, ClientEndpointFamily: protocol,
			FinalUpstreamModel: upstreamModel, UpstreamEndpointMode: upstreamMode,
			ConfigRevision: input.ExpectedConfigRevision, RetiredConfigRevision: retiredRevision,
			DispatchRevision: dispatchRevision, ObservedAtMs: observedAt.UnixMilli(), Success: input.Success,
		})
	}
	return accounttest.HealthWritebackApplied, nil
}

// SetHealthWriteback marks a health task canceled before a worker has started
// it. Running tasks may later attempt the same marker with a start-time fence.
func (s *Store) SetHealthWriteback(ctx context.Context, taskID, outcome string, expectedStartedAt *string) error {
	if outcome != accounttest.HealthWritebackApplied &&
		outcome != accounttest.HealthWritebackSkippedUnknown &&
		outcome != accounttest.HealthWritebackSkippedStale &&
		outcome != accounttest.HealthWritebackSkippedCanceled {
		return errors.New("未知健康写回结果")
	}
	ctx = ensureCtx(ctx)
	query := `UPDATE ` + s.table("account_test_tasks") + `
		SET health_writeback = ?, updated_at = ?
		WHERE id = ? AND purpose = ?`
	args := []any{outcome, isoMillis(s.now()), strings.TrimSpace(taskID), accounttest.HealthVerificationPurpose}
	if expectedStartedAt != nil {
		query += ` AND started_at = ?`
		args = append(args, *expectedStartedAt)
	}
	_, err := s.db.ExecContext(ctx, s.bind(query), args...)
	return err
}

func boundHealthReason(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 512 {
		return value[:512]
	}
	return value
}
