package accountscore

// List query contracts shared between the facade list surface and the
// accountstransfer subdomain (REFACTOR-0005 阶段 C 下沉)：CollectExportIDs 的
// 分页取 id 面经 Deps 端口复用同一 ListOptions 契约，门面保留类型别名，
// list.go 的规范化/查询执行零改动。

// ListSort is one AccountListSort entry.
type ListSort struct {
	Field string
	Order string // asc | desc
}

// ListOptions mirrors AccountListOptions.
type ListOptions struct {
	Sorts    []ListSort
	IDs      []string
	Page     int
	PageSize int
	Keyword  string
	// ExactName 是内部调用的精确名称过滤（findDuplicateAccount 的重名判定）：
	// 非空时追加 accounts.name = ?，与 Keyword 的包含匹配互不复用。
	ExactName string
	// ModelPrefix 是「模型系列」前缀过滤参数（账户列表模型系列筛选与
	// vendor_code 退役设计 §3.1，替代退役的 ProviderCode 等值筛选）：空 / all
	// = 不过滤；十家厂商 code 经 vendorinfer 展开为前缀集合，其余值按字面
	// 前缀匹配，命中 = 账户支持模型里存在以该前缀开头的名字（§3.2/§3.3）。
	ModelPrefix               string
	ProviderProtocolProfileID string
	GroupID                   string
	TagIDs                    []string
	Type                      string
	Status                    string
	Schedulable               string // all | enabled | disabled | cooling
	// Domain 是 capability_domain 列表过滤参数（M1 读通道）：chat | video |
	// audio | image，空串 = 不过滤。非法值由路由面 400 拒绝（共享契约），
	// 规范化层再兜底为不过滤。
	Domain string
}

// AccountListSortFields mirrors the allowed list sort field set（供应商排序键
// providerCode 随 vendor_code 退役删除，账户列表模型系列筛选与 vendor_code
// 退役设计 §4.1）。
var AccountListSortFields = map[string]bool{
	"priority": true, "superPriority": true, "fallback": true, "name": true,
	"type": true, "systemAccount": true, "concurrency": true,
	"status": true, "accountExpiresAt": true, "lastUsedAt": true,
}
