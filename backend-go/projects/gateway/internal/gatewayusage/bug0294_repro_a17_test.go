// BUG-0294 / A17 指针容器循环引用回归（由最小复现定性载体转正）。
//
// 档案：docs/bug/问题-0294-迁移期行为存疑按现状断言未建档清点.md A17。
// 原注释：wj_usage_pure_test.go:114（「OrderedObject 自引用会使 identitySet 失效
// （只按 slice/map 指针跟踪容器），visitJSONLikeValue 对 *OrderedObject 无限递归
// 直至栈溢出；Node WeakSet 对普通对象生效，不会栈溢出」）。
//
// 复核结论：注释过期（描述的旧行为已不存在，已被 w14g 批次修复），本批回正注释。
// 证据：
//   - size.go identitySet.add 现登记 reflect.Slice / reflect.Map /
//     reflect.Ptr 三类容器指针（行内注释自述 w14g 修复指针容器循环引用保护失效）；
//   - 本回归把自引用 *OrderedObject 输入 BoundUsageRecordSnapshot（快照边界
//     生产路径），实现有限终止并产出 "[circular]" 占位，无栈溢出。原载体
//     EstimateJSONLikeBytes（FinalizationQueue 字节预算估算器）随 D-142
//     统计链路 Redis 流化退役，回归改走存活的 identitySet 消费路径；
//   - shared/platform/usagewriter/size.go 的同族实现已同步同一修复。
//
// 红形态说明：若该修复回退，本测试将以测试二进制栈溢出崩溃的方式变红
// （Go 栈溢出不可 recover），因此不写「断言会失败」的红测试。
package gatewayusage

import "testing"

// TestBug0294A17OrderedObjectSelfReferenceTerminates 回归指针容器循环引用：
// identitySet 按 Ptr 指针截断，快照边界有限终止并产出 [circular] 占位。
func TestBug0294A17OrderedObjectSelfReferenceTerminates(t *testing.T) {
	obj := NewOrderedObject()
	obj.Set("self", obj)

	bounded, ok := BoundUsageRecordSnapshot(obj).(*OrderedObject)
	if !ok {
		t.Fatalf("自引用 OrderedObject 边界产物类型 = %T，期望 *OrderedObject", BoundUsageRecordSnapshot(obj))
	}
	if got := bounded.Get("self"); got != "[circular]" {
		t.Fatalf("自引用字段边界产物 = %v，期望 \"[circular]\"（有限终止）", got)
	}

	// 经 map 间接引用同一指针容器同样必须有限终止（同一 identitySet 实例内去重）。
	wrapper := map[string]any{"inner": obj}
	indirect, ok := BoundUsageRecordSnapshot(wrapper).(*OrderedObject)
	if !ok {
		t.Fatalf("map 间接自引用边界产物类型 = %T，期望 *OrderedObject", BoundUsageRecordSnapshot(wrapper))
	}
	inner, ok := indirect.Get("inner").(*OrderedObject)
	if !ok {
		t.Fatalf("map 间接自引用内层类型 = %T，期望 *OrderedObject", indirect.Get("inner"))
	}
	if got := inner.Get("self"); got != "[circular]" {
		t.Fatalf("经 map 间接自引用边界产物 = %v，期望 \"[circular]\"", got)
	}
}
