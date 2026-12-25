package usagewriter

import "encoding/json"

// 快照收紧（D-142 设计 §5.1）：PricingSnapshot 从 any 收紧为 typed
// *CostBreakdown。原 gateway 侧 convertUsageRecordInput
// （chain_usage_writer.go）逻辑下沉 shared 供两侧调用——gateway 生产侧在
// XADD 前收紧，消费侧解码时对 pricingSnapshot 原始字节收紧为同型。

// TightenUsageRecordPricing 把已冻结的 PricingSnapshot 从 any 收紧为
// *CostBreakdown（writer 落库路径只识别该类型）。已是 *CostBreakdown 时零
// 拷贝直通；形状不匹配时经 JSON 往返转换，往返失败保留原值不丢记录（与
// 原 gateway convertUsageRecordInput 语义逐字一致）。error 恒 nil，仅为
// 交付接口形状保留。
func TightenUsageRecordPricing(input UsageRecordInput) (UsageRecordInput, error) {
	converted := input
	if converted.PricingSnapshot != nil {
		if _, ok := converted.PricingSnapshot.(*CostBreakdown); !ok {
			raw, err := json.Marshal(converted.PricingSnapshot)
			if err == nil {
				var breakdown CostBreakdown
				if err := json.Unmarshal(raw, &breakdown); err == nil {
					converted.PricingSnapshot = &breakdown
				}
			}
		}
	}
	return converted, nil
}
