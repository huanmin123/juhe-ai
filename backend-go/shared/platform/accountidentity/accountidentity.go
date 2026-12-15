// Package accountidentity 派生已退役的 accounts.protocol_code /
// protocol_version 列值（供应商与上游协议面重构设计 §9.11，schema revision 38）。
//
// 协议身份不再落库：账户的有效连接（account_connections.protocol_surface_code，
// connection preset registry 编译期注册值）是唯一协议事实。授权实例账户自身
// 没有连接行，读面通过 resource_account_id 投影——有效账户 id 表达式为
// EffectiveAccountIDSQL。surface → (protocol_code, protocol_version) 映射与
// gateway protocol_context.surfaceProtocolContext 同源：openai_v1 →
// (openai, v1)、anthropic_v1 → (anthropic, v1)、gemini_v1beta → (gemini,
// v1beta)；纯媒体 preset surface 为空（媒体 adapter 上游面恒 OpenAI 形态，
// 媒体设计 §9）与无连接行的兜底一致回落 openai 族。
//
// 本包只生成 SQL 文本片段（表达式为包内固定字面量拼接，无注入面）；调用方
// 负责把片段放进自己的投影/谓词并扫描。
//
// 2026-12-02 起（账户去供应商化与多协议支持）：通用账户可有多条连接（每个
// 协议族一条），账户级派生协议 = **测试协议**所属连接的 surface；连接选择
// 顺序为 health_check_connection_id 优先、其次 id 升序，与检查三件套同源。
package accountidentity

// connectionsTable 是派生子查询读取的连接表（juhe_business 唯一业务 schema，
// 与各 Store.table 的限定口径一致）。
const connectionsTable = "juhe_business.account_connections"

// connAlias 是派生子查询内的连接表别名（避开调用方常见的 conn/hc/shc 等别名）。
const connAlias = "protocol_surface_conn"

// EffectiveAccountIDSQL 返回读面有效账户 id 表达式：授权实例投影到来源账户
// （设计 §9.4「所有读取通过 resource_account_id 投影」的现行读口径），普通
// 资源账户取自身。alias 为 accounts 表在调用方查询里的别名或表名限定符，
// 必须非空：派生子查询里的连接表自带 id 列，无限定引用会让裸 id 错误绑定到
// 连接行。
func EffectiveAccountIDSQL(alias string) string {
	if alias == "" {
		alias = "accounts"
	}
	return "COALESCE(" + alias + ".authorization_instance_source_account_id, " + alias + ".id)"
}

// ProtocolCodeSQL 返回派生 legacy accounts.protocol_code 值的 SQL 标量表达式
// （多行安全：无连接行时回落 'openai'）。effectiveAccountIDExpr 为有效账户
// id 的标量 SQL 表达式，见 EffectiveAccountIDSQL。
func ProtocolCodeSQL(effectiveAccountIDExpr string) string {
	return surfaceFallback("CASE "+connAlias+".protocol_surface_code"+
		" WHEN 'anthropic_v1' THEN 'anthropic'"+
		" WHEN 'gemini_v1beta' THEN 'gemini'"+
		" ELSE 'openai' END", effectiveAccountIDExpr, "openai")
}

// KnownProtocolCodeSQL 返回选中连接的已知协议族；连接缺失或 surface 未知时
// 返回空串，让需要保留历史未知协议语义的读面决定如何处理。
func KnownProtocolCodeSQL(effectiveAccountIDExpr string) string {
	return surfaceFallback("CASE "+connAlias+".protocol_surface_code"+
		" WHEN 'openai_v1' THEN 'openai'"+
		" WHEN 'anthropic_v1' THEN 'anthropic'"+
		" WHEN 'gemini_v1beta' THEN 'gemini'"+
		" ELSE '' END", effectiveAccountIDExpr, "")
}

// ProtocolVersionSQL 返回派生 legacy accounts.protocol_version 值的 SQL 标量
// 表达式（多行安全：无连接行时回落 'v1'）。
func ProtocolVersionSQL(effectiveAccountIDExpr string) string {
	return surfaceFallback("CASE "+connAlias+".protocol_surface_code"+
		" WHEN 'gemini_v1beta' THEN 'v1beta'"+
		" ELSE 'v1' END", effectiveAccountIDExpr, "v1")
}

// HealthCheckPresetCodeSQL 返回健康检查连接 preset code 的 SQL 标量表达式
// （列表档案身份投影，gateway 列表 T254 与 jobs 投影同源口径）：账户行不持久化
// profile ID，由 health_check_connection_id 指向的连接行 connection_preset_code
// 经 registry 反解（调用方扫描后用 contracts.PresetProfileID 映射；未注册
// preset / 连接行缺失投影空串，不回落 vendor 默认）。healthCheckConnectionIDExpr
// 为账户行 health_check_connection_id 的限定表达式（如 "accounts.health_check_connection_id"）。
func HealthCheckPresetCodeSQL(healthCheckConnectionIDExpr string) string {
	return "COALESCE((SELECT profile_connection.connection_preset_code" +
		" FROM " + connectionsTable + " profile_connection" +
		" WHERE profile_connection.id = " + healthCheckConnectionIDExpr + "), '')"
}

// SurfaceProtocolCodeCaseExpr / SurfaceProtocolVersionCaseExpr 返回对「已连接
// 的连接行别名」求值的 surface CASE 表达式（调用方查询已 JOIN
// account_connections 时的零成本投影；别名行缺失/为 NULL 时回落 openai 族）。
func SurfaceProtocolCodeCaseExpr(connAlias string) string {
	return "CASE " + connAlias + ".protocol_surface_code" +
		" WHEN 'anthropic_v1' THEN 'anthropic'" +
		" WHEN 'gemini_v1beta' THEN 'gemini'" +
		" ELSE 'openai' END"
}

func SurfaceProtocolVersionCaseExpr(connAlias string) string {
	return "CASE " + connAlias + ".protocol_surface_code" +
		" WHEN 'gemini_v1beta' THEN 'v1beta'" +
		" ELSE 'v1' END"
}

// surfaceFallback 把 surface CASE 表达式包成单行标量子查询 + 无行兜底。
// revision 38 收口批补漏（T246 夹具清扫验证发现）：noRowFallback 按派生域取
// 值——protocol_code 回落 'openai'、protocol_version 回落 'v1'（与两 SQL 的
// doc 契约一致）；此前 version 表达式误用同一 'openai' 兜底。
//
// 2026-12-02 账户去供应商化批：连接选择顺序改为「health_check_connection_id
// 指向的连接优先，其次 id 升序」。多协议通用账户每个协议族一条连接，账户级
// 派生协议必须与检查三件套（health_check_connection_id / endpoint_mode /
// model）同源，否则 J1/J3b 会以「protocol_code 与 profile 不一致」fail closed，
// accountprobe 还会选错认证头。health_check_connection_id 是账户列而非连接
// 列：授权实例行该列为 NULL（读面投影来源账户），因此这里对 effectiveAccountID
// 再取一次账户行的健康连接 id，保持本函数签名不变、对资源账户与授权实例同一
// 语义；无健康连接（存量异常行）时比较恒假，退化为 id 升序，与改造前一致。
func surfaceFallback(selectExpr, effectiveAccountIDExpr, noRowFallback string) string {
	healthCheckConnectionIDExpr := "(SELECT identity_account.health_check_connection_id" +
		" FROM juhe_business.accounts identity_account" +
		" WHERE identity_account.id = " + effectiveAccountIDExpr + ")"
	return "COALESCE((SELECT " + selectExpr +
		" FROM " + connectionsTable + " " + connAlias +
		" WHERE " + connAlias + ".account_id = " + effectiveAccountIDExpr +
		" ORDER BY (" + connAlias + ".id = COALESCE(" + healthCheckConnectionIDExpr + ", '')) DESC, " +
		connAlias + ".id ASC LIMIT 1), '" + noRowFallback + "')"
}
