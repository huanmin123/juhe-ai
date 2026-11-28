package gatewayrouting

import (
	"context"
	"strings"
	"testing"
)

// Shared fixtures for the normal/目标组路由 tests (super-group expansion and
// the standard target paths).

func routeTestBinding(id, groupID string, priority int64) GroupBindingRow {
	return GroupBindingRow{
		ID: id, APIKeyID: "key1", SystemAccountID: "owner1",
		GroupID: groupID, Priority: priority, Status: RowStatusActive,
		GroupEnabled: 1,
	}
}

func routeTestAPIKey(mode string, bindings ...GroupBindingRow) *APIKeyRow {
	return &APIKeyRow{
		ID: "key1", SystemAccountID: "owner1",
		RouteStrategyMode: mode,
		Status:            RowStatusActive,
		GroupBindings:     bindings,
	}
}

func routeTestAccess() GroupUsageAccessMetadata {
	return GroupUsageAccessMetadata{GroupAccessType: GroupAccessTypeOwner}
}

func routeTestRequest(model string) RequestView {
	return RequestView{Method: "POST", OriginalURL: "/v1/chat/completions", BodyModel: model}
}

// staticDeclarationVisibility 是 §8 声明可见性端口的测试替身：按配置返回
// 声明命中/未命中，并记录每次判定的输入（分组展开与端点族断言）。
type staticDeclarationVisibility struct {
	declared bool
	err      error
	calls    []declarationCall
}

type declarationCall struct {
	systemAccountID      string
	groupIDs             []string
	requestedModel       string
	sourceEndpointFamily string
}

func (f *staticDeclarationVisibility) ModelDeclaredForGroups(_ context.Context, systemAccountID string, groupIDs []string, requestedModel, sourceEndpointFamily string) (bool, error) {
	f.calls = append(f.calls, declarationCall{
		systemAccountID:      systemAccountID,
		groupIDs:             append([]string(nil), groupIDs...),
		requestedModel:       requestedModel,
		sourceEndpointFamily: sourceEndpointFamily,
	})
	return f.declared, f.err
}

// runRouteTest resolves the route with the shared fake runtime cache and the
// pass-through capability probe unless a scripted one is given. 终态分类默认
// 视为“存在可见声明”（503）；404 用例自行装配 false 替身。
func runRouteTest(t *testing.T, cache *fakeRuntimeCache, capability AccountCapabilityFilter, apiKey *APIKeyRow, request RequestView) NormalGatewayModelRouteResult {
	t.Helper()
	if capability == nil {
		capability = PassthroughCapabilityFilter{}
	}
	service := NewNormalModelRouteService(cache, capability)
	service.SetDeclarationVisibility(&staticDeclarationVisibility{declared: true})
	result, err := service.ResolveNormalGatewayModelRoute(context.Background(), ResolveNormalGatewayModelRouteInput{
		Request:      request,
		APIKeyRecord: apiKey,
	})
	if err != nil {
		t.Fatalf("ResolveNormalGatewayModelRoute returned error: %v", err)
	}
	return result
}

// segmentSummary renders segments as "group:acc1,acc2" for order assertions.
func segmentSummary(segments []NormalRouteGroupSegment) []string {
	parts := make([]string, 0, len(segments))
	for _, segment := range segments {
		parts = append(parts, segment.GroupID+":"+strings.Join(accountIDs(segment.Accounts), ","))
	}
	return parts
}
