package gatewaydispatch

// 通用中转账户的请求级协议覆写（2026-12-02 账户去供应商化与多协议支持计划
// §6.1）：账户级 ProtocolCode/ProtocolVersion/BaseURL/SupportedEndpointModes
// 来自测试协议连接，只作缺省；实际派发按入站请求协议族解析，覆盖候选能力
// 判定、endpoint mode 门、出站认证头、出站 URL 构造与协议模型键。覆写后仍以
// 各连接 account_endpoint_modes 并集做 mode 门，未声明的协议面不会被放行。

import (
	"strings"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
)

// GatewayRequestProtocolFamily 返回入站请求的协议族（openai / anthropic /
// gemini）；无法判定时返回空串（调用方保留账户级缺省协议，不误改）。
// 与客户端错误协议同源（gatewaypreauth.GatewayProtocolClientErrorProtocolForRequest）。
func GatewayRequestProtocolFamily(req *gatewaypreauth.GatewayRequest) string {
	if req == nil {
		return ""
	}
	protocol, err := gatewaypreauth.GatewayProtocolClientErrorProtocolForRequest(req)
	if err != nil {
		return ""
	}
	switch protocol {
	case gatewaypreauth.GatewayErrorProtocolAnthropic:
		return contracts.ProtocolFamilyAnthropic
	case gatewaypreauth.GatewayErrorProtocolGemini:
		return contracts.ProtocolFamilyGemini
	default:
		return contracts.ProtocolFamilyOpenAI
	}
}

// ApplyGatewayRequestProtocolOverride 返回按入站请求协议族覆写后的候选切片：
// 只有通用中转账户（ConnectionDriverCode = generic）且存在该族连接时替换
// ProtocolCode/ProtocolVersion/ProviderProtocolProfileID/BaseURL/
// SupportedEndpointModes；其余候选原样保留。返回切片可能与入参共享底层数组
// 的副本，调用方不应依赖地址相等。
func ApplyGatewayRequestProtocolOverride(req *gatewaypreauth.GatewayRequest, accounts []AccountCandidate) []AccountCandidate {
	family := GatewayRequestProtocolFamily(req)
	if family == "" || len(accounts) == 0 {
		return accounts
	}
	overridden := accounts
	copied := false
	for index, account := range accounts {
		if strings.TrimSpace(account.ConnectionDriverCode) != contracts.VendorGeneric {
			continue
		}
		connection, ok := account.ProtocolConnections[family]
		if !ok || strings.TrimSpace(connection.BaseURL) == "" {
			// 该族未声明：保留账户级测试协议事实，交给能力判定的协议门拒绝。
			continue
		}
		if !copied {
			overridden = append([]AccountCandidate(nil), accounts...)
			copied = true
		}
		account.ProtocolCode = connection.ProtocolCode
		account.ProtocolVersion = connection.ProtocolVersion
		if connection.ProviderProtocolProfileID != "" {
			account.ProviderProtocolProfileID = connection.ProviderProtocolProfileID
		}
		account.BaseURL = connection.BaseURL
		if connection.EndpointModes != nil {
			account.SupportedEndpointModes = append([]string(nil), connection.EndpointModes...)
		}
		overridden[index] = account
	}
	return overridden
}
