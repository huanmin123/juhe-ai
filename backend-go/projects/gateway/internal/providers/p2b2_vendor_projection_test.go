package providers

// P2b2（自定义模型与模型映射设计 §11.5 + registry 默认名收编）vendors 投影
// 离线回归：default_supported_models_json 列已随 revision 37 删除，vendor 行
// 不再查询该列，DefaultSupportedModels 投影改由 contracts registry 的
// connector × domain（chat）默认 exact 具体名承载；no_default 组合返回空数组
// （wire 恒数组）。

import (
	"strings"
	"testing"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
)

// TestP2B2VendorRowColumnsDropDefaultModelsJSON 钉住 vendors 投影列集：不再
// 含 default_supported_models_json（列已删，查询即报 undefined column）。
func TestP2B2VendorRowColumnsDropDefaultModelsJSON(t *testing.T) {
	if strings.Contains(vendorRowColumns, "default_supported_models_json") {
		t.Fatalf("vendors 投影不得再引用已删列：%s", vendorRowColumns)
	}
}

// TestP2B2ConnectorVendorDefaultModelsChatProjection 钉住 chat 域投影：gpt
// 返回 registry 矩阵序 9 个默认 exact 具体名；no_default 组合（volcengine /
// qwen chat）返回空数组（与旧 parseJSONArray 缺省形状一致）。
func TestP2B2ConnectorVendorDefaultModelsChatProjection(t *testing.T) {
	want, _ := contracts.ConnectorDefaultExactModelNames(contracts.VendorGPT, contracts.DomainChat)
	got := connectorVendorDefaultModels(contracts.VendorGPT)
	if len(got) != len(want) || len(got) == 0 {
		t.Fatalf("gpt 投影应等于 registry chat 默认名：%v", got)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("gpt 投影应保持矩阵序 %d：%q != %q", index, got[index], want[index])
		}
	}

	for _, vendor := range []string{contracts.VendorVolcengine, contracts.VendorQwen} {
		got := connectorVendorDefaultModels(vendor)
		if got == nil || len(got) != 0 {
			t.Fatalf("%s chat 无默认，投影应为空数组：%#v", vendor, got)
		}
	}
}
