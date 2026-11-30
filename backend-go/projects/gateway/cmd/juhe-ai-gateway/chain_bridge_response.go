package main

import (
	"net/http"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accountmodel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayopenai"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproto"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrerank"
)

// 2026-11-07 跨协议 Responses↔Chat 桥退役：本文件原 B-4 跨族请求/响应转换面
// （chat / anthropic / gemini native 客户端方向的缓冲与流式转换、chat→responses
// 回转、chainBridgeUsageSlot / carrier 的桥接 usage 快照供给链）随桥整体删除；
// 桥接流 usage 快照的唯一写入方在桥路径，gatewayresponse.HandleUpstreamResponse-
// Input.BridgeUsage 供给链一并退役。OAuth / Gemini Code Assist 退场后仅保留
// 重排响应归一；其余响应按原样透传。

// chainBridgeResponseTransformer implements
// gatewaydispatch.UpstreamResponseTransformer.
type chainBridgeResponseTransformer struct{}

// newChainBridgeResponseTransformer builds the composition-root transformer.
func newChainBridgeResponseTransformer() *chainBridgeResponseTransformer {
	return &chainBridgeResponseTransformer{}
}

// TransformUpstreamResponseForAccount implements
// gatewaydispatch.UpstreamResponseTransformer.
func (t *chainBridgeResponseTransformer) TransformUpstreamResponseForAccount(
	input gatewaydispatch.UpstreamResponseTransformInput,
) (*gatewaydispatch.GatewayUpstreamResponse, error) {
	req := input.Req
	response := input.Response
	if req == nil || response == nil || !response.OK() || response.Body == nil {
		return response, nil
	}
	// 重排响应归一（设计 §4.4）：DashScope {output:{results}} 与 Jina/Cohere
	// 直出形态统一为 {results,usage}，并兜底 top_n / return_documents；在
	// 通用映射之前按请求形态短路。
	if req.MethodUpper() == http.MethodPost && gatewayrerank.IsRequestPath(req.PathAndQuery()) {
		return chainRerankNormalizeResponse(req, response)
	}
	return response, nil
}

// chainBridgeResponseMappingOf resolves the account mapping for the request
// through the same resolver the request side uses（协议等价映射 + Gemini
// Code Assist 响应解包共用）。实现收敛到 §6.4 解析的共享投影
// （openAIModelResolutionAccountOf）：精确直连优先于映射，prefix 映射产物
// UpstreamModel 已是替换后的具体出站名。
func chainBridgeResponseMappingOf(req *gatewaypreauth.GatewayRequest, account gatewaydispatch.AccountCandidate) *gatewayproto.ResolvedModelMapping {
	requestedModel := ""
	if model, ok := gatewaypreauth.RequestModel(req); ok {
		requestedModel = model
	}
	if requestedModel == "" {
		return nil
	}
	resolution := gatewayopenai.ResolveAccountModel(openAIModelResolutionAccountOf(account), requestedModel, requestMappingSourceFamilyOf(req))
	if resolution == nil || resolution.MatchKind != accountmodel.MatchKindMapping {
		return nil
	}
	result := &gatewayproto.ResolvedModelMapping{
		SourceModel:            openAIModelMappingSourceOf(account, resolution.MappingIndex),
		SourceMatchMode:        resolution.SourceMatchMode,
		SourceEndpointFamily:   resolution.SourceEndpointFamily,
		UpstreamModel:          resolution.OutboundModel,
		MatchMode:              resolution.MatchMode,
		TargetMatchMode:        resolution.TargetMatchMode,
		UpstreamEndpointFamily: resolution.TargetEndpointFamily,
	}
	// 运行时来源/路由规则是映射行的写入时元数据，共享解析产物只回传
	// MappingIndex；此处按下标解引用，保持响应桥接审计字段与请求侧一致。
	if resolution.MappingIndex >= 0 && resolution.MappingIndex < len(account.ModelMappings) {
		mapping := account.ModelMappings[resolution.MappingIndex]
		if mapping.RuntimeSource != nil {
			result.RuntimeSource = *mapping.RuntimeSource
		}
		if mapping.RuntimeRouteRuleID != nil {
			result.RuntimeRouteRuleID = *mapping.RuntimeRouteRuleID
		}
	}
	return result
}
