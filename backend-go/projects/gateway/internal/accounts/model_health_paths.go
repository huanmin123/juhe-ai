package accounts

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountstest"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountidentity"
	"github.com/huanminabc/juhe-ai/backend-go-platform/capabilitydomain"
)

type healthQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type healthConnection struct {
	ID, Preset, Protocol, Version string
	Modes                         []string
}

type healthPathSelection struct {
	mode       string
	key        modelHealthStateKey
	connection *healthConnection
}

type healthSource struct {
	id, owner, provider string
	revision            int64
	connections         []healthConnection
	mappings            []accountscore.ModelMapping
	models              []string
	paths               map[string][]healthPathSelection
	observations        map[modelHealthStateKey]string
}

func (a *healthSource) manual(c *healthConnection) *ManualTestContext {
	profile, _ := contracts.PresetProfileID(c.Preset)
	return &ManualTestContext{
		ID: a.id, FactAccountID: a.id, OwnerSystemAccountID: a.owner, ProviderCode: a.provider,
		ProviderProtocolProfileID: profile, ProtocolCode: c.Protocol, ProtocolVersion: c.Version,
		CapabilityDomain: "chat", SupportedEndpointModes: c.Modes, SupportedModels: a.models, ModelMappings: a.mappings,
	}
}

// Load all enabled connections, exact declarations, mappings and current facts
// in one snapshot. No credentials or diagnostic payloads enter the read model.
// The caller has already resolved the visible rows to their physical sources.
func loadHealthSources(ctx context.Context, db healthQueryer, ids []string, filter string, summary bool) (map[string]*healthSource, error) {
	result := map[string]*healthSource{}
	if len(ids) == 0 {
		return result, nil
	}
	facts := "'[]'::jsonb"
	if summary {
		facts = `(SELECT jsonb_agg(jsonb_build_array(h.client_model,h.client_endpoint_family,h.final_upstream_model,h.upstream_endpoint_mode,h.status))
			FROM juhe_business.account_model_health_states h
			WHERE h.account_id=a.id AND h.config_revision=a.config_revision AND (wanted.model='' OR h.client_model=wanted.model OR h.final_upstream_model=wanted.model)
			AND EXISTS (SELECT 1 FROM juhe_business.account_supported_models x WHERE x.account_id=a.id AND x.match_mode='exact' AND x.upstream_model=h.final_upstream_model))`
	}
	rows, err := db.QueryContext(ctx, accountscore.SQLBind(`
		SELECT a.id,a.system_account_id,COALESCE(a.connection_driver_code,''),a.config_revision,
			(SELECT jsonb_agg(x.upstream_model ORDER BY x.upstream_model)
			 FROM juhe_business.account_supported_models x WHERE x.account_id=a.id AND x.match_mode='exact'),
			(SELECT jsonb_agg(jsonb_build_object('id',c.id,'preset',c.connection_preset_code,
			 'protocol',`+accountidentity.SurfaceProtocolCodeCaseExpr("c")+`,'version',`+accountidentity.SurfaceProtocolVersionCaseExpr("c")+`,
			 'modes',(SELECT jsonb_agg(m.endpoint_mode ORDER BY m.endpoint_mode) FROM juhe_business.account_endpoint_modes m WHERE m.connection_id=c.id))
			 ORDER BY (c.id=a.health_check_connection_id) DESC,c.id)
			 FROM juhe_business.account_connections c WHERE c.account_id=a.id AND c.enabled=1),
			(SELECT jsonb_agg(jsonb_build_object('sourceModel',m.source_model,'sourceMatchMode',m.source_match_mode,
			 'sourceEndpointFamily',m.source_endpoint_family,'targetSupportedModel',x.upstream_model,'targetEndpointFamily',m.target_endpoint_family))
			 FROM juhe_business.account_entry_mappings m JOIN juhe_business.account_supported_models x
			 ON x.account_id=m.account_id AND x.id=m.target_supported_model_id
			 WHERE m.account_id=a.id AND m.enabled=1 AND (wanted.model='' OR m.source_model=wanted.model OR m.source_match_mode='prefix')),
			`+facts+`
		FROM juhe_business.accounts a CROSS JOIN (SELECT ?::text AS model) wanted
		WHERE a.id IN (`+accountscore.Placeholders(len(ids))+`) AND a.deleted_at IS NULL AND a.capability_domain='chat'`),
		append([]any{filter}, accountscore.AnySlice(ids)...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	requested := map[string]map[string]bool{}
	for rows.Next() {
		a := &healthSource{paths: map[string][]healthPathSelection{}, observations: map[modelHealthStateKey]string{}}
		var models, connections, mappings, observations []byte
		if err := rows.Scan(&a.id, &a.owner, &a.provider, &a.revision, &models, &connections, &mappings, &observations); err != nil {
			return nil, err
		}
		var statuses [][5]string
		for _, field := range []struct {
			raw    []byte
			target any
		}{{models, &a.models}, {connections, &a.connections}, {mappings, &a.mappings}, {observations, &statuses}} {
			if len(field.raw) > 0 {
				if err := json.Unmarshal(field.raw, field.target); err != nil {
					return nil, err
				}
			}
		}
		observed := map[string]bool{}
		for _, r := range statuses {
			observed[r[0]] = true
			status := normalizeModelHealthStatus(r[4])
			a.observations[modelHealthStateKey{r[0], r[1], r[2], r[3]}] = status
			// The page is keyed by exact supported upstream models, while a
			// health fact keeps the client model that actually arrived at the
			// gateway. Mirror mapped facts onto the upstream key so list and
			// detail summaries resolve the same path.
			if r[2] != "" {
				observed[r[2]] = true
				normalizedKey := modelHealthStateKey{r[2], r[1], r[2], r[3]}
				if _, exists := a.observations[normalizedKey]; !exists || r[0] == r[2] {
					a.observations[normalizedKey] = status
				}
			}
		}
		result[a.id] = a
		a.provider = accountscore.NormalizeProviderToken(a.provider)
		for _, model := range a.models {
			if filter != "" && filter != model {
				continue
			}
			a.paths[model] = nil
			// A summary with no matching facts is unverified regardless of
			// the number of paths. Avoid expanding cold models on list pages.
			if summary && !observed[model] {
				continue
			}
			if requested[a.provider] == nil {
				requested[a.provider] = map[string]bool{}
			}
			requested[a.provider][model] = true
			seen := map[string]bool{}
			for i := range a.connections {
				c := &a.connections[i]
				manual := a.manual(c)
				for _, mode := range c.Modes {
					if seen[mode] || !capabilitydomain.IsModelTestEndpointMode(mode) {
						continue
					}
					family, upstream, _, upstreamMode := resolveHealthPath(manual, model, mode, "")
					requested[a.provider][upstream] = true
					key := modelHealthStateKey{model, family, upstream, upstreamMode}
					a.paths[model] = append(a.paths[model], healthPathSelection{mode, key, c})
					seen[mode] = true
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	catalog, err := accountstest.ModelHealthCatalog(ctx, db, requested)
	if err != nil {
		return nil, err
	}
	for _, a := range result {
		for model, paths := range a.paths {
			if len(paths) == 0 {
				continue
			}
			allowed := map[*healthConnection][]string{}
			valid := paths[:0]
			for _, p := range paths {
				modes, ok := allowed[p.connection]
				if !ok {
					modes, err = accountstest.ModelHealthModes(a.manual(p.connection).ModeSource(), model, catalog[a.provider])
					if err != nil {
						return nil, err
					}
					allowed[p.connection] = modes
				}
				if containsString(modes, p.mode) {
					valid = append(valid, p)
				}
			}
			sort.Slice(valid, func(i, j int) bool { return valid[i].mode < valid[j].mode })
			a.paths[model] = valid
		}
	}
	return result, nil
}

// ModelHealthAvailability is shared by the account summary and AI health
// monitor. A missing path is unverified, never proof of full isolation.
func ModelHealthAvailability(ctx context.Context, db healthQueryer, ids []string, model string) (map[string]map[string]string, error) {
	sources, err := loadHealthSources(ctx, db, ids, model, true)
	if err != nil {
		return nil, err
	}
	out := make(map[string]map[string]string, len(sources))
	for id, a := range sources {
		statuses := map[string]string{}
		for model, paths := range a.paths {
			items := make([]modelHealthPath, 0, len(paths))
			for _, p := range paths {
				items = append(items, modelHealthPath{Status: a.observations[p.key]})
			}
			statuses[model] = aggregateModelHealth(items)
		}
		out[id] = statuses
	}
	return out, nil
}

func (s *Store) healthModelContext(ctx context.Context, sourceID, model, mode string) (*ManualTestContext, string, error) {
	sources, err := loadHealthSources(ctx, s.db, []string{sourceID}, model, false)
	if err != nil {
		return nil, "", err
	}
	if a := sources[sourceID]; a != nil {
		for _, p := range a.paths[model] {
			if p.mode == mode {
				manual := a.manual(p.connection)
				manual.HealthCheckEndpointMode = mode
				manual.HealthCheckModel = model
				return manual, p.connection.ID, nil
			}
		}
	}
	return nil, "", nil
}
