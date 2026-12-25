package usagewriter

import (
	"context"
	"strings"
	"testing"
	"time"
)

// ---- 快照边界（boundSnapshot* 家族）----

type woSnapshotStruct struct {
	Visible  string            `json:"visible"`
	Ignored  string            `json:"-"`
	hidden   string            // 未导出字段跳过
	NilPtr   *int              `json:"nilPtr"`
	SetPtr   *string           `json:"setPtr"`
	Mapping  map[string]any    `json:"mapping"`
	Moment   time.Time         `json:"moment"`
	AnyNil   any               `json:"anyNil"`
	AnyValue any               `json:"anyValue"`
	Nested   *woNestedSnapshot `json:"nested"`
}

type woNestedSnapshot struct {
	Name string `json:"name"`
}

type woStringerInt int

func (woStringerInt) String() string { return "stringer-text" }

type woPlainInt int

func TestBoundUsageRecordSnapshotStructFields(t *testing.T) {
	// 契约：结构体快照按 JSON 名和声明序展开；nil 指针/接口字段与
	// 未导出、`json:"-"` 字段像 Node undefined 一样跳过。
	set := "set"
	input := woSnapshotStruct{
		Visible:  "v",
		Ignored:  "i",
		hidden:   "h",
		SetPtr:   &set,
		Mapping:  map[string]any{"b": 1, "a": 2},
		Moment:   time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		AnyValue: 42,
		Nested:   &woNestedSnapshot{Name: "n"},
	}
	bounded, ok := BoundUsageRecordSnapshot(input).(*OrderedObject)
	if !ok {
		t.Fatalf("结构体快照应绑定为 OrderedObject，实际: %T", BoundUsageRecordSnapshot(input))
	}
	if got := strings.Join(bounded.Keys(), ","); got != "visible,setPtr,mapping,moment,anyValue,nested" {
		t.Fatalf("字段键序/过滤不符，实际: %s", got)
	}
	mapping, ok := bounded.Get("mapping").(*OrderedObject)
	if !ok {
		t.Fatalf("map 字段应绑定为 OrderedObject，实际: %T", bounded.Get("mapping"))
	}
	if got := strings.Join(mapping.Keys(), ","); got != "a,b" {
		t.Fatalf("map 键应排序保证确定性，实际: %s", got)
	}
	if bounded.Get("moment") != "2026-01-02T03:04:05.000Z" {
		t.Fatalf("时间字段应格式化为毫秒 ISO，实际: %v", bounded.Get("moment"))
	}
	nested, ok := bounded.Get("nested").(*OrderedObject)
	if !ok || nested.Get("name") != "n" {
		t.Fatalf("嵌套结构体应递归展开，实际: %#v", bounded.Get("nested"))
	}
}

func TestBoundUsageRecordSnapshotScalarAndFallbacks(t *testing.T) {
	if BoundUsageRecordSnapshot(nil) != nil {
		t.Fatalf("nil 快照应返回 nil")
	}
	// []byte 走缓冲描述对象而不是字符串。
	buffer, ok := BoundUsageRecordSnapshot([]byte("xyz")).(*OrderedObject)
	if !ok || buffer.Get("_buffer") != true || buffer.Get("bytes") != 3 || buffer.Get("truncated") != false {
		t.Fatalf("[]byte 应绑定为缓冲描述对象，实际: %#v", buffer)
	}
	// 非 JSON 基元的非结构体类型走 displayString 兜底。
	if got := BoundUsageRecordSnapshot(woStringerInt(7)); got != "stringer-text" {
		t.Fatalf("Stringer 应使用 String() 文本，实际: %v", got)
	}
	if got := BoundUsageRecordSnapshot(woPlainInt(42)); got != "42" {
		t.Fatalf("非 Stringer 应使用 %%v 文本，实际: %v", got)
	}
}

func TestBoundUsageRecordSnapshotCircularAndDepth(t *testing.T) {
	// map/slice 循环引用：identitySet 命中后返回 [circular] 标记，不死循环。
	circularMap := map[string]any{}
	circularMap["self"] = circularMap
	if got := BoundUsageRecordSnapshot(circularMap).(*OrderedObject).Get("self"); got != "[circular]" {
		t.Fatalf("map 循环引用应标记 [circular]，实际: %#v", got)
	}
	// identitySet 修复后追踪 *OrderedObject 指针身份（对齐 Node WeakSet），
	// 对象循环引用直接收敛为 [circular]；此前靠深度上限终止属行为缺陷。
	circular := NewOrderedObject()
	circular.Set("self", circular)
	root := BoundUsageRecordSnapshot(circular).(*OrderedObject)
	if got := root.Get("self"); got != "[circular]" {
		t.Fatalf("对象循环引用应标记 [circular]，实际: %#v", got)
	}
	// 深度超过 6 层触发 [depth_truncated]：沿 child 链下钻，直到遇到字符串标记。
	deep := NewOrderedObject()
	cursor := deep
	for i := 0; i < 10; i++ {
		next := NewOrderedObject()
		cursor.Set("child", next)
		cursor = next
	}
	level := BoundUsageRecordSnapshot(deep).(*OrderedObject)
	var marker any
	for i := 0; i < 10; i++ {
		marker = level.Get("child")
		child, isObject := marker.(*OrderedObject)
		if !isObject {
			break
		}
		level = child
	}
	if marker != "[depth_truncated]" {
		t.Fatalf("10 层内应触发深度截断，实际: %#v", marker)
	}
}

func TestPostgresShardStoreDefaultsAndEmptyBatch(t *testing.T) {
	store := NewPostgresShardStore(PostgresShardStoreConfig{})
	if store == nil {
		t.Fatalf("构造器应返回实例")
	}
	// 空批次直接返回 0，不触碰数据库连接。
	inserted, err := store.WriteBatch(context.Background(), WritePlan{})
	if err != nil || inserted != 0 {
		t.Fatalf("空批次应返回 (0,nil)，实际: (%d,%v)", inserted, err)
	}
}

// ---- Writer：ID 工厂注入 / Drain / 固定退避 / Start 守卫 ----
