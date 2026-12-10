package accountbalance

// Adapter identifies a frozen J2 balance protocol. It is intentionally kept
// local to jobs; balance refresh is not a gateway protocol.
type Adapter string

const (
	AdapterSub2API       Adapter = "sub2api"
	AdapterNewAPI        Adapter = "newapi"
	AdapterOpenAIBilling Adapter = "openai_billing"
	AdapterLiteLLM       Adapter = "litellm"
	AdapterUserBalance   Adapter = "user_balance"
)

type Status string

const (
	StatusPending     Status = "pending"
	StatusRefreshing  Status = "refreshing"
	StatusFresh       Status = "fresh"
	StatusUnlimited   Status = "unlimited"
	StatusUnsupported Status = "unsupported"
	StatusFailed      Status = "failed"
)

type RawUnit string

const (
	RawUnitUSD   RawUnit = "usd"
	RawUnitCNY   RawUnit = "cny"
	RawUnitQuota RawUnit = "quota"
)

type Basis string

const (
	BasisAPIKeyQuota  Basis = "api_key_quota"
	BasisBudget       Basis = "budget"
	BasisSubscription Basis = "subscription"
	BasisWallet       Basis = "wallet"
	BasisCustom       Basis = "custom"
)

// Snapshot is the jobs-owned balance result. Amounts are canonical decimal
// strings; using strings avoids float rounding across Node/Go boundaries.
//
// 账户多 key 退役（2026-12-10）：原多 Key 合并专用字段（KeyCount/
// QueriedKeyCount/Scope/Aggregation/KeyBalances）与 Node AccountBalanceScope /
// AccountBalanceAggregation 口径契约随 api_keys 凭据池整体删除；历史快照负载
// 里的同名 JSON 字段读入时被忽略（struct 只匹配已知键），展示面不再出现。
type Snapshot struct {
	Status Status `json:"status"`
	// InputDigest 是余额输入身份摘要（BalanceInputDigest）：gateway 读端
	// 以账户当前列值现算同一摘要做显示匹配，替代全局 config_revision 相等
	// 判定（BUG-0286）。J2 写端在 persistInput 统一打点。
	InputDigest               string  `json:"inputDigest,omitempty"`
	RemainingUSD              string  `json:"remainingUsd,omitempty"`
	RawRemaining              string  `json:"rawRemaining,omitempty"`
	RawUnit                   RawUnit `json:"rawUnit,omitempty"`
	Basis                     Basis   `json:"basis,omitempty"`
	ErrorMessage              string  `json:"errorMessage,omitempty"`
	LastAttemptAt             string  `json:"lastAttemptAt,omitempty"`
	LastSuccessAt             string  `json:"lastSuccessAt,omitempty"`
	ConsecutiveTransientFails int     `json:"consecutiveTransientFailures,omitempty"`
	LastTransientErrorMessage string  `json:"lastTransientErrorMessage,omitempty"`
	LastTransientFailureAt    string  `json:"lastTransientFailureAt,omitempty"`
}

type BillingStatus struct {
	RawUnit  RawUnit
	Divisor  string
	Snapshot *Snapshot
}
