package usagewriter

// Stream payload 编解码单测（D-142 设计 §12#2：payload 往返单测——OrderedObject
// 键序、json.Number 精度、PricingSnapshot 收紧存活，T235 对齐）。

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestDecodeUsageStreamPayloadPreservesNestedOrderAndNumberLiterals(t *testing.T) {
	// 源 payload 带未排序键序嵌套对象与长精度数字字面量（float64 Encode 产
	// 不出的字面量只能从字节构造，覆盖解码侧 T235/精度修复）。
	payload := []byte(`{"traceId":"t1","requestSnapshot":{"zebra":"last","alpha":{"m":0.30000000000000004,"b":1}},"statusCode":500,"responseSnapshot":{"headers":{"X-B":"2","X-A":"1"}}}`)

	decoded, err := DecodeUsageStreamPayload(payload)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	request, ok := decoded.RequestSnapshot.(*OrderedObject)
	if !ok {
		t.Fatalf("requestSnapshot type = %T, want *OrderedObject", decoded.RequestSnapshot)
	}
	if strings.Join(request.Keys(), ",") != "zebra,alpha" {
		t.Fatalf("nested key order = %v, want [zebra alpha]（不得经 sortedMapKeys 排序）", request.Keys())
	}
	inner, ok := request.Get("alpha").(*OrderedObject)
	if !ok {
		t.Fatalf("nested object type = %T, want *OrderedObject", request.Get("alpha"))
	}
	number, ok := inner.Get("m").(json.Number)
	if !ok || number.String() != "0.30000000000000004" {
		t.Fatalf("nested number = %#v, want json.Number(\"0.30000000000000004\")", inner.Get("m"))
	}

	// 回写（作为输入再次编码）必须逐字节保留键序与数字字面量。整体字节
	// 等价只在"源 payload 本身由 Encode 产出"时成立（结构体非 omitempty
	// 字段恒输出），此处断言快照段逐字节存活（T235 修复判定）。
	rebuilt, err := EncodeUsageStreamPayload(decoded)
	if err != nil {
		t.Fatalf("re-encode: %v", err)
	}
	for _, segment := range []string{
		`"requestSnapshot":{"zebra":"last","alpha":{"m":0.30000000000000004,"b":1}}`,
		`"responseSnapshot":{"headers":{"X-B":"2","X-A":"1"}}`,
	} {
		if !bytes.Contains(rebuilt, []byte(segment)) {
			t.Fatalf("snapshot segment drifted on round trip:\n got %s\nwant segment %s", rebuilt, segment)
		}
	}
}

func TestStreamPayloadRoundTripByteEqual(t *testing.T) {
	snapshot := NewOrderedObject().
		Set("method", "POST").
		Set("headers", NewOrderedObject().Set("Content-Type", "application/json").Set("X-Trace", "abc"))
	failureSnapshot := NewOrderedObject().
		Set("bodyText", strings.Repeat("x", 16)).
		Set("statusCode", 502)
	input := UsageRecordInput{
		ID:              "20261226-0001",
		TraceID:         "trace-1",
		TrafficSource:   TrafficSourceGateway,
		SystemAccountID: "sys-1",
		Model:           "gpt-4o",
		Success:         false,
		StatusCode:      intPtr(502),
		PricingSnapshot: &CostBreakdown{
			Currency:     "USD",
			Multiplier:   1.5,
			InputCostUsd: floatPtr(0.00125),
			LineItems: []CostLineItem{{
				Key: "input", Kind: "tokens", Quantity: 1250, UnitPriceUsd: 0.000001, CostUsd: 0.00125,
			}},
			PricingStatus:            "exact",
			ServiceTierPricingSource: TierSourceDefault,
		},
		RequestSnapshot:  snapshot,
		ResponseSnapshot: failureSnapshot,
		CreatedAt:        "2026-12-26T00:00:00.000Z",
	}

	payload, err := EncodeUsageStreamPayload(input)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	decoded, err := DecodeUsageStreamPayload(payload)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}

	// PricingSnapshot 收紧存活：any → typed *CostBreakdown，字段一致。
	breakdown, ok := decoded.PricingSnapshot.(*CostBreakdown)
	if !ok {
		t.Fatalf("pricingSnapshot type = %T, want *CostBreakdown", decoded.PricingSnapshot)
	}
	if breakdown.Multiplier != 1.5 || breakdown.Currency != "USD" || breakdown.PricingStatus != "exact" {
		t.Fatalf("pricing breakdown drifted: %+v", breakdown)
	}
	if len(breakdown.LineItems) != 1 || breakdown.LineItems[0].Quantity != 1250 {
		t.Fatalf("line items drifted: %+v", breakdown.LineItems)
	}
	// 快照保持插入序对象。
	if request, ok := decoded.RequestSnapshot.(*OrderedObject); !ok || strings.Join(request.Keys(), ",") != "method,headers" {
		t.Fatalf("requestSnapshot order/type drifted: %#v", decoded.RequestSnapshot)
	}
	// 整体再编码逐字节一致（结构体字段序 + 快照插入序往返不变）。
	again, err := EncodeUsageStreamPayload(decoded)
	if err != nil {
		t.Fatalf("re-encode: %v", err)
	}
	if !bytes.Equal(again, payload) {
		t.Fatalf("round trip drifted:\n got %s\nwant %s", again, payload)
	}
}

func TestDecodeUsageStreamPayloadScalarsAndOmits(t *testing.T) {
	payload := []byte(`{"traceId":"t","success":true,"piiHits":{"email":2},"stream":null,"modelMappingApplied":true,"inputTokens":128,"costUsd":0.5,"compactionExpected":false,"securityPolicyApplied":true}`)
	decoded, err := DecodeUsageStreamPayload(payload)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !decoded.Success || !decoded.SecurityPolicyApplied || decoded.CompactionExpected {
		t.Fatalf("bool fields drifted: %+v", decoded)
	}
	if decoded.PIIHits["email"] != 2 {
		t.Fatalf("piiHits drifted: %+v", decoded.PIIHits)
	}
	if decoded.Stream != nil || decoded.StatusCode != nil {
		t.Fatalf("null pointers must stay nil: stream=%v statusCode=%v", decoded.Stream, decoded.StatusCode)
	}
	if decoded.ModelMappingApplied == nil || !*decoded.ModelMappingApplied {
		t.Fatalf("modelMappingApplied drifted: %v", decoded.ModelMappingApplied)
	}
	if decoded.InputTokens == nil || *decoded.InputTokens != 128 {
		t.Fatalf("inputTokens drifted: %v", decoded.InputTokens)
	}
	if decoded.CostUsd == nil || *decoded.CostUsd != 0.5 {
		t.Fatalf("costUsd drifted: %v", decoded.CostUsd)
	}
}

func TestDecodeUsageStreamPricingSnapshotNullAndEmpty(t *testing.T) {
	decoded, err := DecodeUsageStreamPayload([]byte(`{"traceId":"t","pricingSnapshot":null}`))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if decoded.PricingSnapshot != nil {
		t.Fatalf("pricingSnapshot null must decode to nil, got %#v", decoded.PricingSnapshot)
	}
	if _, err := DecodeUsageStreamPayload([]byte(`{}`)); err != nil {
		t.Fatalf("empty object: %v", err)
	}
}

func TestDecodeUsageStreamPayloadMalformed(t *testing.T) {
	for _, payload := range []string{
		`{"traceId":"t"`,
		`[1,2,3]`,
		`"scalar"`,
		`null`,
		`{"traceId":"t"} trailing`,
	} {
		if _, err := DecodeUsageStreamPayload([]byte(payload)); err == nil {
			t.Fatalf("payload %q must fail decode", payload)
		}
	}
}

func TestStripUsageStreamSnapshots(t *testing.T) {
	input := UsageRecordInput{
		TraceID:          "t",
		RequestSnapshot:  NewOrderedObject().Set("method", "POST"),
		ResponseSnapshot: NewOrderedObject().Set("bodyText", "boom"),
		CreatedAt:        "2026-12-26T00:00:00.000Z",
	}
	stripped := StripUsageStreamSnapshots(input)
	if stripped.RequestSnapshot != nil || stripped.ResponseSnapshot != nil {
		t.Fatal("snapshots must be stripped")
	}
	if stripped.TraceID != "t" || stripped.CreatedAt != input.CreatedAt {
		t.Fatal("scalars and createdAt must survive stripping")
	}
	// 原 input 不被就地修改。
	if input.RequestSnapshot == nil || input.ResponseSnapshot == nil {
		t.Fatal("strip must not mutate the source input")
	}
}

func TestTightenUsageRecordPricing(t *testing.T) {
	// 已收紧：零拷贝直通。
	direct := &CostBreakdown{Multiplier: 2}
	tightened, err := TightenUsageRecordPricing(UsageRecordInput{PricingSnapshot: direct})
	if err != nil {
		t.Fatalf("tighten: %v", err)
	}
	if tightened.PricingSnapshot != direct {
		t.Fatal("typed snapshot must pass through unchanged")
	}
	// 形状兼容的 map：经 JSON 往返收紧。
	loose := map[string]any{"multiplier": json.Number("1.5"), "pricingStatus": "exact"}
	tightened, err = TightenUsageRecordPricing(UsageRecordInput{PricingSnapshot: loose})
	if err != nil {
		t.Fatalf("tighten loose: %v", err)
	}
	breakdown, ok := tightened.PricingSnapshot.(*CostBreakdown)
	if !ok {
		t.Fatalf("loose snapshot type = %T, want *CostBreakdown", tightened.PricingSnapshot)
	}
	if breakdown.Multiplier != 1.5 || breakdown.PricingStatus != "exact" {
		t.Fatalf("loose tighten drifted: %+v", breakdown)
	}
	// 形状不匹配：保留原值不丢记录。
	incompatible := map[string]any{"lineItems": "not-an-array"}
	tightened, err = TightenUsageRecordPricing(UsageRecordInput{PricingSnapshot: incompatible})
	if err != nil {
		t.Fatalf("tighten incompatible: %v", err)
	}
	if _, ok := tightened.PricingSnapshot.(*CostBreakdown); ok {
		t.Fatal("incompatible shape must keep original value")
	}
}
