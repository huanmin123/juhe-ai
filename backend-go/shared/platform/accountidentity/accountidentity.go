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
func surfaceFallback(selectExpr, effectiveAccountIDExpr, noRowFallback string) string {
	return "COALESCE((SELECT " + selectExpr +
		" FROM " + connectionsTable + " " + connAlias +
		" WHERE " + connAlias + ".account_id = " + effectiveAccountIDExpr +
		" ORDER BY " + connAlias + ".id ASC LIMIT 1), '" + noRowFallback + "')"
}
