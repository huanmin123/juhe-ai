package modelcheckowner

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accountmodel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

// configuredModelResolution is the immutable model/family decision that must
// be copied into a Runtime Target before a probe is issued.  Keeping the
// endpoint families next to the model prevents a later caller from treating a
// cross-family mapping as a pure model rename.
type configuredModelResolution struct {
	UpstreamModel          string
	SourceEndpointFamily   modelcheckprotocol.EndpointFamily
	UpstreamEndpointFamily modelcheckprotocol.EndpointFamily
}

// accountModelDeclarations 是一次读出的账户模型声明事实（v27 契约：
// account_supported_models 自持 (upstream_model, match_mode)；映射行目标经
// 复合外键锁定为本账户支持项，目标 upstream_model 原名经 JOIN 直接读出）。
// exact-only 准入与候选列表共用同一份读取，避免逐模型重复查询。
type accountModelDeclarations struct {
	ExactSupports  []string
	PrefixSupports []string
	Mappings       []accountmodel.Mapping
}

// loadAccountModelDeclarations 读取账户支持项与映射行。模式词表外的行不参与
// 解析（生产 CHECK 保证不会出现，夹具/漂移数据按 fail closed 收敛）。
func loadAccountModelDeclarations(ctx context.Context, db *sql.DB, accountID string) (accountModelDeclarations, error) {
	if db == nil || strings.TrimSpace(accountID) == "" {
		return accountModelDeclarations{}, nil
	}
	declarations := accountModelDeclarations{ExactSupports: []string{}, PrefixSupports: []string{}, Mappings: []accountmodel.Mapping{}}
	supportQuery := "SELECT upstream_model,match_mode FROM juhe_business.account_supported_models WHERE account_id=$1"
	rows, err := db.QueryContext(ctx, supportQuery, accountID)
	if err != nil {
		return accountModelDeclarations{}, fmt.Errorf("read J3b account supported models: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, mode string
		if err := rows.Scan(&name, &mode); err != nil {
			return accountModelDeclarations{}, fmt.Errorf("scan J3b account supported model: %w", err)
		}
		name = strings.TrimSpace(name)
		normalizedMode, modeOK := accountmodel.NormalizeMatchMode(strings.TrimSpace(mode))
		if name == "" || !modeOK {
			continue
		}
		if normalizedMode == accountmodel.MatchModePrefix {
			declarations.PrefixSupports = append(declarations.PrefixSupports, name)
		} else {
			declarations.ExactSupports = append(declarations.ExactSupports, name)
		}
	}
	if err := rows.Err(); err != nil {
		return accountModelDeclarations{}, fmt.Errorf("iterate J3b account supported models: %w", err)
	}
	// aem.enabled 是整型列；TRUE 字面量在 PG 上会触发 42883（整数 = 布尔，
	// BUG-0205）。INNER JOIN 复合外键保证映射目标必须是本账户支持项，停用
	// 行不参与解析。
	mappingQuery := "SELECT aem.source_model,aem.source_match_mode,aem.source_endpoint_family,sm.upstream_model,sm.match_mode,aem.target_endpoint_family,aem.enabled FROM juhe_business.account_entry_mappings aem JOIN juhe_business.account_supported_models sm ON sm.account_id=aem.account_id AND sm.id=aem.target_supported_model_id WHERE aem.account_id=$1 AND aem.enabled=1"
	mappingRows, err := db.QueryContext(ctx, mappingQuery, accountID)
	if err != nil {
		return accountModelDeclarations{}, fmt.Errorf("read J3b account model mapping: %w", err)
	}
	defer mappingRows.Close()
	for mappingRows.Next() {
		var sourceModel, sourceMode, sourceFamily, targetModel, targetMode, targetFamily string
		var enabled int
		if err := mappingRows.Scan(&sourceModel, &sourceMode, &sourceFamily, &targetModel, &targetMode, &targetFamily, &enabled); err != nil {
			return accountModelDeclarations{}, fmt.Errorf("scan J3b account model mapping: %w", err)
		}
		declarations.Mappings = append(declarations.Mappings, accountmodel.Mapping{
			SourceModel:          strings.TrimSpace(sourceModel),
			SourceMatchMode:      strings.TrimSpace(sourceMode),
			SourceEndpointFamily: strings.TrimSpace(sourceFamily),
			TargetModel:          strings.TrimSpace(targetModel),
			TargetMatchMode:      strings.TrimSpace(targetMode),
			TargetEndpointFamily: strings.TrimSpace(targetFamily),
			Enabled:              enabled == 1,
		})
	}
	if err := mappingRows.Err(); err != nil {
		return accountModelDeclarations{}, fmt.Errorf("iterate J3b account model mapping: %w", err)
	}
	return declarations, nil
}

// exactMappingSourceHit 报告请求模型是否被某条启用 exact 源映射行精确命中
// （名字面相等；族侧准入与 family pair 校验由 accountmodel 的行准入承担）。
// exact 支持项之外、经由映射源精确别名可达的请求名同样构成 exact 命中；
// prefix 源/前缀支持项命中不构成 exact 命中。
func (d accountModelDeclarations) exactMappingSourceHit(requestedModel, requestedFamily string) bool {
	for index := range d.Mappings {
		mapping := &d.Mappings[index]
		if !mapping.Enabled || mapping.SourceEndpointFamily != requestedFamily {
			continue
		}
		sourceMode, ok := accountmodel.NormalizeMatchMode(mapping.SourceMatchMode)
		if !ok || sourceMode != accountmodel.MatchModeExact {
			continue
		}
		if mapping.SourceModel == requestedModel {
			return true
		}
	}
	return false
}

// resolveExactMapping 是 exact-only 的解析核心：请求模型必须构成 exact 命中
// （exact 支持项字面成员，或经该协议族下启用 exact 源映射行可达），prefix
// 支持项/prefix 映射源命中永不产出解析结果。解析语义唯一委托
// accountmodel.Resolve/ResolveMapping（与 /v1 网关运行时同一函数源）：源/目标
// 族对校验（含 Gemini stream_generate_content→generate_content 归一）全部在
// accountmodel 内完成，本包不保留第二套矩阵。
//
// 返回 ok=false 表示请求模型不构成 exact 命中或映射不可解析（fail closed）。
func (d accountModelDeclarations) resolveExactMapping(protocol modelcheckprotocol.Protocol, model string) (configuredModelResolution, bool) {
	requested := strings.TrimSpace(model)
	if requested == "" {
		return configuredModelResolution{}, false
	}
	// v27 数据契约：每个资源账户至少一个 exact 锚点；纯 prefix（通配）账户
	// 属数据异常，探针解析直接 fail closed。
	if len(d.ExactSupports) == 0 {
		return configuredModelResolution{}, false
	}
	families := modelcheckprotocol.SourceEndpointFamilies(protocol)
	if len(families) == 0 {
		// 未知协议不是可检测目标（准入已拒绝），这里保持 fail closed。
		return configuredModelResolution{}, false
	}
	exactSet := make(map[string]struct{}, len(d.ExactSupports))
	for _, item := range d.ExactSupports {
		exactSet[item] = struct{}{}
	}
	for _, family := range families {
		requestedFamily := string(family)
		if _, directHit := exactSet[requested]; directHit {
			// exact 支持项直连：Resolve 第一步即命中，出站名 = 请求名本体。
			resolution, ok := accountmodel.Resolve(requested, requestedFamily, d.ExactSupports, d.PrefixSupports, d.Mappings)
			if ok {
				return configuredModelResolution{
					UpstreamModel:          resolution.OutboundModel,
					SourceEndpointFamily:   modelcheckprotocol.EndpointFamily(resolution.SourceEndpointFamily),
					UpstreamEndpointFamily: modelcheckprotocol.EndpointFamily(resolution.TargetEndpointFamily),
				}, true
			}
		}
		if !d.exactMappingSourceHit(requested, requestedFamily) {
			continue
		}
		// exact 源映射别名：只喂 exact 源映射行给 ResolveMapping（prefix 源
		// 行被排除，prefix 命中不可能出现），出站名 = 映射目标支持项名。
		exactSourceMappings := make([]accountmodel.Mapping, 0, len(d.Mappings))
		for index := range d.Mappings {
			sourceMode, ok := accountmodel.NormalizeMatchMode(d.Mappings[index].SourceMatchMode)
			if ok && sourceMode == accountmodel.MatchModeExact {
				exactSourceMappings = append(exactSourceMappings, d.Mappings[index])
			}
		}
		resolution, ok := accountmodel.ResolveMapping(requested, requestedFamily, d.ExactSupports, exactSourceMappings)
		if ok {
			return configuredModelResolution{
				UpstreamModel:          resolution.OutboundModel,
				SourceEndpointFamily:   modelcheckprotocol.EndpointFamily(resolution.SourceEndpointFamily),
				UpstreamEndpointFamily: modelcheckprotocol.EndpointFamily(resolution.TargetEndpointFamily),
			}, true
		}
	}
	return configuredModelResolution{}, false
}

// resolveConfiguredUpstreamModelMapping 是 J3b 模型检测的模型解析与 exact-only
// 准入入口。检测协议由账户健康检查 endpoint mode 派生（调用方先经
// businessCheckProtocol 准入），源/目标 endpoint family 由该协议派生
// （modelcheckprotocol.SourceEndpointFamilies，Gemini 同族归一保留）。
//
// 准入契约（模型检测设计 §5.1）：目标模型必须是账户 exact 命中——exact
// 支持项字面成员或经启用 exact 源映射行可达；prefix 通配项（支持项或映射源）
// 永不作为检测目标。未命中/不可解析返回零值（fail closed），调用方给出中文
// 拒绝错误。
func resolveConfiguredUpstreamModelMapping(ctx context.Context, db *sql.DB, accountID string, protocol modelcheckprotocol.Protocol, model string) (configuredModelResolution, error) {
	declarations, err := loadAccountModelDeclarations(ctx, db, accountID)
	if err != nil {
		return configuredModelResolution{}, err
	}
	resolution, ok := declarations.resolveExactMapping(protocol, model)
	if !ok {
		return configuredModelResolution{}, nil
	}
	return resolution, nil
}

// exactSupportedModelNames 返回账户 exact 支持项具体名（去重、字典序）。
// prefix 通配项不是可探测目标，永不进入候选。
func exactSupportedModelNames(declarations accountModelDeclarations) []string {
	seen := make(map[string]struct{}, len(declarations.ExactSupports))
	models := make([]string, 0, len(declarations.ExactSupports))
	for _, model := range declarations.ExactSupports {
		if model == "" {
			continue
		}
		if _, ok := seen[model]; ok {
			continue
		}
		seen[model] = struct{}{}
		models = append(models, model)
	}
	sortStrings(models)
	return models
}

func sortStrings(values []string) {
	sort.Strings(values)
}
