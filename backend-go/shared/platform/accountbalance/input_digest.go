package accountbalance

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// CredentialBalanceIdentity 计算凭据 JSON 的余额逻辑身份：base_url（余额
// 端点直接由它构造）+ 账户唯一 api_key。credential_fingerprint 只覆盖
// sha256(trimmed source secret)，base_url 换绑不推进它——审核轮（BUG-0286
// 收尾）补齐本身份。账户多 key 退役（2026-12-10）：原「EffectiveAPIKeys 全池
// 拼接」收口为唯一 Key（单 Key 凭据的池拼接与本实现逐字节一致，存量摘要
// 不失效）。两侧共用同一解密后凭据 map：J2 执行核用执行时解封的 payload，
// gateway 读端用 DecryptJSON 解密 accounts.credentials_encrypted 的 payload，
// 提取函数唯一（EffectiveAPIKeys），不做结构化再序列化。
func CredentialBalanceIdentity(credentials map[string]any) string {
	baseURL, _ := credentials["base_url"].(string)
	keys := EffectiveAPIKeys(credentials)
	apiKey := ""
	if len(keys) == 1 {
		apiKey = keys[0]
	}
	canonical := strings.Join([]string{
		"v1",
		strings.TrimSpace(baseURL),
		apiKey,
	}, "\x1f")
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:8])
}

// BalanceInputDigest 计算余额查询的输入身份摘要：只覆盖决定"这条余额是谁
// 的、以什么配置查出来的"字段——provider、凭据指纹（credential_fingerprint，
// 主键材料变化必然变化）、balance_query_config_json 原文（适配器/自定义
// 指针）、凭据逻辑身份（base_url + 账户唯一 api_key，CredentialBalanceIdentity）、
// proxy_pool_id + 有效租约成员档案 ID（池绑定：代理池设计 §10.3——池绑定
// 账户的查询出口是租约成员，租约迁移到另一成员视为不同输入并重置刷新代次；
// 无池绑定两段为空串，= 直连）。账户仅允许绑定代理池或空，摘要不再含直接
// 代理段。刻意不纳入 config_revision（全账户级版本，任何编辑——改名/备注/
// 状态等非余额字段——都会推进）与 intervalMinutes 之外的调度语义。代理档案
// 行内字段编辑（host/port/密码）不改变本摘要：账户行与租约成员未动，与原
// config_revision 判据的覆盖面对称，J2 下一轮查询自然刷新。
//
// 版本 v3（2026-12-18 代理池关系反转）：规范串移除直接代理段并定死池/有效
// 成员段；全部存量 v2 快照摘要一次性失效（读端按不匹配处理 = 不显示快照），
// 下一轮查询（≤5 分钟）自愈；与既有「换绑定立即失效」语义同型，无额外清理
// 动作。
//
// 消费契约（BUG-0286，用户裁决"任何修改都打掉缓存是全局性缺陷"）：J2/自动
// 探测/手动刷新三个写入方在快照负载内落 inputDigest；gateway 列表 hydrate
// 对账户当前列值现算同一摘要并与之匹配。非余额相关编辑不再打断余额显示；
// 换 Key（主 Key 或池内成员）/ 改 base_url / 改适配器配置 / 换绑池 / 租约
// 迁移成员仍然立即失效（摘要变化），下一轮查询（≤5 分钟）自愈。configJSON
// 两侧都取 balance_query_config_json 列原文（trim 后），单一事实源是数据库
// 列值，不做结构化再序列化（避免键序/默认值填充造成字节漂移）。
func BalanceInputDigest(providerCode, credentialFingerprint, configJSON, credentialIdentity, proxyPoolID, proxyMemberProfileID string) string {
	canonical := strings.Join([]string{
		"v3",
		strings.TrimSpace(providerCode),
		strings.TrimSpace(credentialFingerprint),
		strings.TrimSpace(configJSON),
		strings.TrimSpace(credentialIdentity),
		strings.TrimSpace(proxyPoolID),
		strings.TrimSpace(proxyMemberProfileID),
	}, "\x1f")
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:8])
}
