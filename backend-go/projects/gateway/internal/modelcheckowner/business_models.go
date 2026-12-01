package modelcheckowner

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accountmodel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprofile"
)

// configuredModelResolution is the immutable model/family decision that must
// be copied into a Runtime Target before a probe is issued.  Keeping the
// endpoint families next to the model prevents a later caller from treating a
// cross-family mapping as a pure model rename.
type configuredModelResolution struct {
	UpstreamModel          string
	SourceEndpointFamily   modelcheckprofile.EndpointFamily
	UpstreamEndpointFamily modelcheckprofile.EndpointFamily
}

// resolveConfiguredUpstreamModelMapping 是 J3b 健康检查的模型解析入口。v27
// 契约（自定义模型与模型映射设计 §5/§6）：account_supported_models 自持
// (upstream_model, match_mode)，请求名与出站名同一名字空间；映射行的目标经
// (account_id, target_supported_model_id) 复合外键锁定为本账户支持项，目标
// upstream_model 原名（prefix 带末尾星号）经 JOIN 直接读出。解析语义唯一
// 委托 accountmodel.Resolve（与 /v1 网关运行时同一函数源）：按探针 profile
// 的源协议族逐族探测，取第一个命中并把 Resolution 投影为探针目标；族对
// 校验（含 Gemini stream_generate_content→generate_content 归一）全部在
// accountmodel 内完成，本包不保留第二套矩阵。
//
// 账户未声明请求模型（支持项与映射均未命中，含目录外与目录内模型、退役
// 跨族映射行被 accountmodel 按不可准入跳过）→ 返回零值 nil（fail closed）。
// profileSupportsModel 只是调用方的目录门，不再是这里的准入条件；目录外但
// exact 支持项声明的模型照常可解析。映射目标名合法性（出站具体名、family
// pair、恒等改写）同样由 accountmodel 的行准入承担，非法行不使命中失败而
// 是跳过，最终仍收敛为未命中。
func resolveConfiguredUpstreamModelMapping(ctx context.Context, db *sql.DB, accountID string, profile modelcheckprofile.ProtocolProfile, model string) (configuredModelResolution, error) {
	if db == nil || strings.TrimSpace(accountID) == "" || strings.TrimSpace(model) == "" {
		return configuredModelResolution{}, nil
	}
	supportQuery := "SELECT upstream_model,match_mode FROM juhe_business.account_supported_models WHERE account_id=$1"
	rows, err := db.QueryContext(ctx, supportQuery, accountID)
	if err != nil {
		return configuredModelResolution{}, fmt.Errorf("read J3b account supported models: %w", err)
	}
	defer rows.Close()
	exactSupports := make([]string, 0)
	prefixSupports := make([]string, 0)
	for rows.Next() {
		var name, mode string
		if err := rows.Scan(&name, &mode); err != nil {
			return configuredModelResolution{}, fmt.Errorf("scan J3b account supported model: %w", err)
		}
		name = strings.TrimSpace(name)
		normalizedMode, modeOK := accountmodel.NormalizeMatchMode(strings.TrimSpace(mode))
		if name == "" || !modeOK {
			// 模式词表外的行不参与解析（生产 CHECK 保证不会出现，夹具/漂移
			// 数据按 fail closed 收敛为未声明）。
			continue
		}
		if normalizedMode == accountmodel.MatchModePrefix {
			prefixSupports = append(prefixSupports, name)
		} else {
			exactSupports = append(exactSupports, name)
		}
	}
	if err := rows.Err(); err != nil {
		return configuredModelResolution{}, fmt.Errorf("iterate J3b account supported models: %w", err)
	}
	// v27 数据契约：每个资源账户至少一个 exact 锚点；纯 prefix（通配）账户
	// 属数据异常，探针解析直接 fail closed，不参与映射兜底。
	if len(exactSupports) == 0 {
		return configuredModelResolution{}, nil
	}
	// aem.enabled 是整型列；TRUE 字面量在 PG 上会触发 42883（整数 = 布尔，
	// BUG-0205）。INNER JOIN 复合外键保证映射目标必须是本账户支持项，停用
	// 行不参与解析。
	mappingQuery := "SELECT aem.source_model,aem.source_match_mode,aem.source_endpoint_family,sm.upstream_model,sm.match_mode,aem.target_endpoint_family,aem.enabled FROM juhe_business.account_entry_mappings aem JOIN juhe_business.account_supported_models sm ON sm.account_id=aem.account_id AND sm.id=aem.target_supported_model_id WHERE aem.account_id=$1 AND aem.enabled=1"
	mappingRows, err := db.QueryContext(ctx, mappingQuery, accountID)
	if err != nil {
		return configuredModelResolution{}, fmt.Errorf("read J3b account model mapping: %w", err)
	}
	defer mappingRows.Close()
	mappings := make([]accountmodel.Mapping, 0)
	for mappingRows.Next() {
		var sourceModel, sourceMode, sourceFamily, targetModel, targetMode, targetFamily string
		var enabled int
		if err := mappingRows.Scan(&sourceModel, &sourceMode, &sourceFamily, &targetModel, &targetMode, &targetFamily, &enabled); err != nil {
			return configuredModelResolution{}, fmt.Errorf("scan J3b account model mapping: %w", err)
		}
		mappings = append(mappings, accountmodel.Mapping{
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
		return configuredModelResolution{}, fmt.Errorf("iterate J3b account model mapping: %w", err)
	}
	families := modelcheckprofile.SourceEndpointFamilies(profile)
	if len(families) == 0 {
		// 未知协议画像兜底（旧语义保留）：用空 family 直探一次——exact 直连
		// 不依赖 family 仍可用；映射源族为空会被 accountmodel 行准入拒绝，
		// 符合 fail closed。
		families = []modelcheckprofile.EndpointFamily{""}
	}
	for _, family := range families {
		resolution, ok := accountmodel.Resolve(strings.TrimSpace(model), string(family), exactSupports, prefixSupports, mappings)
		if !ok {
			continue
		}
		return configuredModelResolution{
			UpstreamModel:          resolution.OutboundModel,
			SourceEndpointFamily:   modelcheckprofile.EndpointFamily(resolution.SourceEndpointFamily),
			UpstreamEndpointFamily: modelcheckprofile.EndpointFamily(resolution.TargetEndpointFamily),
		}, nil
	}
	return configuredModelResolution{}, nil
}

func profileSupportsModel(profile modelcheckprofile.ProtocolProfile, model string) bool {
	if profile.AllowAnyModel {
		return strings.TrimSpace(model) != ""
	}
	for _, candidate := range profile.Models {
		if candidate == model {
			return true
		}
	}
	return false
}

// catalogExternalEndpointModeCheckable reports whether an account endpoint
// mode can execute the protocol-consistency subset for a catalog-external
// supported model. A mode whose protocol already equals the profile protocol
// keeps the historical admission for every family. A cross-protocol mode is
// admitted only inside the OpenAI Responses/Chat pair, where the probe suite
// natively implements both request families; images/interactions shapes have
// no text probe at all and cross-family shapes (for example messages_json on
// an OpenAI profile) would disagree with the profile-derived credential
// headers, so both stay closed.
func catalogExternalEndpointModeCheckable(profileProtocol, modeProtocol modelcheckprofile.Protocol) bool {
	if profileProtocol == modeProtocol {
		return true
	}
	profileOpenAI := profileProtocol == modelcheckprofile.ProtocolOpenAIResponses || profileProtocol == modelcheckprofile.ProtocolOpenAIChat
	modeOpenAI := modeProtocol == modelcheckprofile.ProtocolOpenAIResponses || modeProtocol == modelcheckprofile.ProtocolOpenAIChat
	return profileOpenAI && modeOpenAI
}
