package accountscore

import (
	"context"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcrypto"
)

// Credentials mirrors AccountCredentials: an open record of credential fields.
type Credentials map[string]any

// ModelMapping mirrors AccountModelMapping. 自定义模型与模型映射设计 §6（2026-11-26
// 目标态）：TargetSupportedModel 是映射右侧的唯一入参载体——按支持项名字解析为
// account_entry_mappings.target_supported_model_id（同事务内先同步本账户最终支持
// 项，再按名字回填 ID）；SourceMatchMode 承载左侧 exact/prefix 语法；TargetEndpointFamily
// 是目标协议族的新字段名。UpstreamModel / UpstreamEndpointFamily 仅由导入 v1
// 历史协议分支写入，写路径 normalize 时以新字段优先、旧字段兜底镜像；管理 API
// 载荷只接受新字段。目标连接由账户唯一启用连接在写侧解析，映射载荷不含连接键。
type ModelMapping struct {
	SourceModel          string `json:"sourceModel"`
	SourceMatchMode      string `json:"sourceMatchMode,omitempty"`
	SourceEndpointFamily string `json:"sourceEndpointFamily"`
	TargetSupportedModel string `json:"targetSupportedModel,omitempty"`
	TargetEndpointFamily string `json:"targetEndpointFamily,omitempty"`
	// TargetMatchMode 是读库投影的目标支持项 match_mode（exact / prefix），
	// 不进入管理 API 载荷；目标模式由 target_supported_model_id 锁定的
	// 支持项决定。
	TargetMatchMode        string `json:"-"`
	UpstreamModel          string `json:"upstreamModel,omitempty"`
	UpstreamEndpointFamily string `json:"upstreamEndpointFamily,omitempty"`
	Enabled                *bool  `json:"enabled,omitempty"`
}

// SupportedModelInput mirrors the management API supportedModels element
// （自定义模型与模型映射设计 §5/§11.2）：model 是上游原名（可含末尾单星通配），
// matchMode 为 exact / prefix。
type SupportedModelInput struct {
	Model     string `json:"model"`
	MatchMode string `json:"matchMode"`
}

// 支持项/映射模式枚举（自定义模型与模型映射设计 §5.2）。
const (
	// SupportMatchModeExact 是字面相等匹配模式。
	SupportMatchModeExact = "exact"
	// SupportMatchModePrefix 是末尾单星前缀匹配模式。
	SupportMatchModePrefix = "prefix"
)

// AuthorizedAccountReader is the narrow cross-package port of the authz
// slice's authorized-instance projection
// (authz.Store.AuthorizedReadableAccountIDs). It maps the readable
// authorization instance account ids for one viewer.
type AuthorizedAccountReader interface {
	AuthorizedReadableAccountIDs(ctx context.Context, viewerSystemAccountID string) (map[string]bool, error)
}

// EncryptJSON delegates to the shared platform accountcrypto envelope (the
// single AES-256-GCM v1 copy shared with the apikeys slice and jobs
// accountops). Existing Node accounts.credentials_encrypted rows decrypt
// byte-for-byte through DecryptJSON.
func EncryptJSON(secret string, value any) (string, error) {
	return accountcrypto.EncryptJSON(secret, value)
}

// DecryptJSON delegates to the shared platform accountcrypto envelope: only
// the v1 envelope is accepted and the GCM tag is verified before JSON
// decoding.
func DecryptJSON(secret string, envelope string, target any) error {
	return accountcrypto.DecryptJSON(secret, envelope, target)
}
