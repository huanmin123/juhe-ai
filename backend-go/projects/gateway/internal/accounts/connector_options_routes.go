package accounts

// connector-options 只读投影路由（自定义模型与模型映射设计 §11.1/§304、
// 接口契约与权限矩阵 `GET /__aisys__/api/accounts/connector-options`）：
// 连接器显示清单与凭据字段的唯一来源是 shared/contracts 的 registry 投影，
// 本文件只做域参数校验与登录门，不维护第二份连接器映射，不返回任何凭据值
// 或内部注册表对象（词表/操作模板/凭据 schema 键等均在投影载荷之外）。

import (
	"net/http"
	"strings"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

// mountConnectorOptionsRoute 在管理面路由块挂载投影端点。单一路由服务管理
// 面与个人面（设计 §304：登录用户可读，两面共用）：RequireSession 覆盖
// admin 与普通用户，域过滤是唯一的查询维度。静态路径段先于 /accounts/{id}
// 匹配（Go 1.22 ServeMux 静态优先），注册位置仅保持与既有静态读相邻。
func (d *Deps) mountConnectorOptionsRoute(k *kernel.Kernel, prefix string) {
	k.Register("GET "+prefix+"/accounts/connector-options", d.Auth.RequireSession(true)(http.HandlerFunc(d.connectorOptions)))
}

// connectorOptions 服务 GET /__aisys__/api/accounts/connector-options?domain=。
// 投影内容是 registry 的全局连接器声明，不随调用方作用域变化：registry 全部连接器
// （十家真实厂商 + generic）对全部可建户作用域开放（个人面 /my-accounts 创建与管理面共用同一 registry
// 组合校验），写链在保存时按 registry 校验连接器组合/凭据/OAuth 来源。投影
// 层也不过滤 `vendors.enabled`（写侧保存时拒绝已停用供应商；目录 seed 当前
// 只置 enabled=1，无运行期停用入口）；如未来需要按作用域或供应商启停收窄
// 清单，收窄点在此追加而不是另开路由。
func (d *Deps) connectorOptions(w http.ResponseWriter, r *http.Request) {
	auth := authsys.AuthContextFrom(r)
	if auth == nil {
		kernel.WriteError(w, http.StatusUnauthorized, "请先登录")
		return
	}
	// domain 必填且必须是注册表六值能力域之一；未知域按契约 400，不静默
	// 退化为全量清单。
	domain := strings.TrimSpace(r.URL.Query().Get("domain"))
	if !contracts.IsValidConnectorDomain(domain) {
		kernel.WriteBadRequest(w, "连接器域参数无效")
		return
	}
	setNoStoreHeaders(w)
	kernel.WriteOK(w, contracts.ConnectorOptionsForDomain(domain), "")
}
