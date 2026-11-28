package oauthmgmt

// 托管 OAuth 授权/刷新端点的唯一真源是 shared/contracts registry
// （connectorOAuthEndpointRows）。本文件只做启动期 fail-fast 派生，
// oauthmgmt 不再维护第二份端点字面量。

import contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"

// mustOAuthEndpoints 返回 driver 的 registry 端点；缺失即包初始化 panic，
// 避免线上运行到授权/刷新时才暴露数据缺口。
func mustOAuthEndpoints(driver string) contracts.ConnectorOAuthInfo {
	info, ok := contracts.ConnectorOAuthEndpoints(driver)
	if !ok {
		panic("oauthmgmt: registry 缺少 driver " + driver + " 的 OAuth 端点")
	}
	return info
}

// GrokSSOTokenURL 是 xAI SSO device flow 的 token 交换端点，与托管 OAuth
// 的刷新端点同值；同样只读 registry，禁止第二份字面量。
var GrokSSOTokenURL = mustOAuthEndpoints(contracts.DriverXAI).RefreshURL
