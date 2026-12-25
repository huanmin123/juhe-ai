package usagewriter

// Stream 消息 payload 编解码（D-142 设计 §5.1）：序列化与现行
// NormalizeUsageRecordInput 输出同形状（top-level 结构体字段序 + OrderedObject
// 插入序）；解码走递归 token 流解码器——jsonx 现实现只保顶层键序、嵌套对象
// 经 sortedMapKeys 排序且普通 json.Unmarshal 到 any 不产生 OrderedObject
// （T235），嵌套快照（如 headers）往返会变形；本文件修复该边界：解码一律
// 递归保序，对象叶子为 *OrderedObject、数字一律 json.Number，禁止普通
// json.Unmarshal 到 any。

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// streamSnapshotFields 是 any 形态的快照字段（json tag）：解码时脱离普通
// Unmarshal、走递归保序路径；其余字段按结构体类型解码。
var streamSnapshotFields = map[string]bool{
	"requestSnapshot":  true,
	"responseSnapshot": true,
	"pricingSnapshot":  true,
}

// EncodeUsageStreamPayload 序列化流化消息 payload：top-level 用
// encoding/json（结构体字段序确定）；嵌套快照 OrderedObject 经其
// MarshalJSON 按插入序输出；数字按 float64 最短表示。escapeHTML 默认 true，
// 快照内控制字符转义为 \u00xx（PG 不拒绝，毒记录判定只针对顶层文本字段
// 原始 NUL，设计 §5.3）。
func EncodeUsageStreamPayload(input UsageRecordInput) ([]byte, error) {
	return json.Marshal(input)
}

// StripUsageStreamSnapshots 剥离请求/响应快照（256KB 超限兜底，设计 §5.1）：
// 只保留标量与计数字段，usage 统计本体与水位所需 createdAt 不受影响。
func StripUsageStreamSnapshots(input UsageRecordInput) UsageRecordInput {
	stripped := input
	stripped.RequestSnapshot = nil
	stripped.ResponseSnapshot = nil
	return stripped
}

// DecodeUsageStreamPayload 递归保序解码流化消息 payload。流程：
//  1. token 流走 top-level 对象，快照三字段（requestSnapshot/responseSnapshot/
//     pricingSnapshot）捕获原始字节，其余字段按原字节重组为过滤文档；
//  2. 过滤文档经普通 Unmarshal 解出全部类型化字段（类型化字段的顺序/精度
//     无 T235 问题）；
//  3. 快照字段走递归 token 流解码（对象 → *OrderedObject 插入序、数组 →
//     []any、数字 → json.Number 字面文本）；pricingSnapshot 进一步收紧为
//     *CostBreakdown（快照收紧 shared 入口）。
func DecodeUsageStreamPayload(data []byte) (UsageRecordInput, error) {
	var input UsageRecordInput
	filtered, snapshots, err := splitStreamSnapshotFields(data)
	if err != nil {
		return UsageRecordInput{}, err
	}
	if err := json.Unmarshal(filtered, &input); err != nil {
		return UsageRecordInput{}, err
	}
	if raw, ok := snapshots["requestSnapshot"]; ok {
		value, err := decodeOrderedJSONDocument(raw)
		if err != nil {
			return UsageRecordInput{}, fmt.Errorf("解码 requestSnapshot 失败: %w", err)
		}
		input.RequestSnapshot = value
	}
	if raw, ok := snapshots["responseSnapshot"]; ok {
		value, err := decodeOrderedJSONDocument(raw)
		if err != nil {
			return UsageRecordInput{}, fmt.Errorf("解码 responseSnapshot 失败: %w", err)
		}
		input.ResponseSnapshot = value
	}
	if raw, ok := snapshots["pricingSnapshot"]; ok {
		breakdown, err := decodeStreamPricingSnapshot(raw)
		if err != nil {
			return UsageRecordInput{}, fmt.Errorf("解码 pricingSnapshot 失败: %w", err)
		}
		if breakdown != nil {
			input.PricingSnapshot = breakdown
		}
	}
	return input, nil
}

// splitStreamSnapshotFields 拆分 top-level 对象：快照字段捕获原始字节，
// 其余字段按原字节重组为紧凑过滤文档（保留原始值字节，类型化字段解码不受
// 键序影响）。非对象文档报错（payload 契约固定为对象）。
func splitStreamSnapshotFields(data []byte) ([]byte, map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	token, err := decoder.Token()
	if err != nil {
		return nil, nil, err
	}
	if token == nil {
		return nil, nil, errors.New("payload 为 null，缺少 top-level 对象")
	}
	if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return nil, nil, errors.New("payload 不是 JSON 对象")
	}
	snapshots := map[string]json.RawMessage{}
	var filtered bytes.Buffer
	filtered.WriteByte('{')
	first := true
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return nil, nil, err
		}
		key, _ := keyToken.(string)
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return nil, nil, err
		}
		if streamSnapshotFields[key] {
			snapshots[key] = raw
			continue
		}
		if !first {
			filtered.WriteByte(',')
		}
		first = false
		keyJSON, err := json.Marshal(key)
		if err != nil {
			return nil, nil, err
		}
		filtered.Write(keyJSON)
		filtered.WriteByte(':')
		filtered.Write(raw)
	}
	filtered.WriteByte('}')
	if _, err := decoder.Token(); err != nil { // consume '}'
		return nil, nil, err
	}
	// 尾随内容检测与 gatewaysecpol 同款：多余 token（含非法字符报错）一律
	// 不接受，err==io.EOF 才是干净结束。
	if _, err := decoder.Token(); err == nil {
		return nil, nil, errors.New("payload 存在尾随内容")
	} else if err != io.EOF {
		return nil, nil, err
	}
	return filtered.Bytes(), snapshots, nil
}

// decodeStreamPricingSnapshot 把 pricingSnapshot 原始字节收紧为 *CostBreakdown：
// 非对象（null/数组/标量）一律返回 nil 快照（与收紧入口"形状不匹配保留
// 原值"不同——解码侧没有原值可保留，nil 表示无快照，消费侧按缺失快照走
// 既有 NULL 列语义）。
func decodeStreamPricingSnapshot(raw json.RawMessage) (*CostBreakdown, error) {
	if isStreamJSONNull(raw) {
		return nil, nil
	}
	var breakdown CostBreakdown
	if err := json.Unmarshal(raw, &breakdown); err != nil {
		return nil, err
	}
	return &breakdown, nil
}

// isStreamJSONNull 判定原始字节是否为 JSON null（价格快照缺失形态）。
func isStreamJSONNull(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "null"
}

// decodeOrderedJSONDocument 递归保序解码一份完整 JSON 文档：对象 →
// *OrderedObject（插入序）、数组 → []any、数字 → json.Number 字面文本、
// 字符串/布尔/nil 原生。尾随非空白内容报错（与 JSON.parse 一致）。
func decodeOrderedJSONDocument(raw []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	value, err := decodeOrderedJSONValue(decoder)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err == nil {
		return nil, errors.New("JSON 文档存在尾随内容")
	} else if err != io.EOF {
		return nil, err
	}
	return value, nil
}

// decodeOrderedJSONValue 是递归 token 流解码核心（形态参照
// gatewaysecpol/orderedjson.go 的 parseOrderedJSON，产出共享 OrderedObject）。
func decodeOrderedJSONValue(decoder *json.Decoder) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	return decodeOrderedJSONFromToken(decoder, token)
}

func decodeOrderedJSONFromToken(decoder *json.Decoder, token json.Token) (any, error) {
	switch typed := token.(type) {
	case json.Delim:
		switch typed {
		case '{':
			object := NewOrderedObject()
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return nil, err
				}
				key, _ := keyToken.(string)
				value, err := decodeOrderedJSONValue(decoder)
				if err != nil {
					return nil, err
				}
				object.Set(key, value)
			}
			if _, err := decoder.Token(); err != nil { // consume '}'
				return nil, err
			}
			return object, nil
		case '[':
			items := []any{}
			for decoder.More() {
				value, err := decodeOrderedJSONValue(decoder)
				if err != nil {
					return nil, err
				}
				items = append(items, value)
			}
			if _, err := decoder.Token(); err != nil { // consume ']'
				return nil, err
			}
			return items, nil
		default:
			return nil, errors.New("意外的 JSON 分隔符")
		}
	case nil:
		return nil, nil
	default:
		// string / json.Number / bool 由 Token 直接给出。
		return typed, nil
	}
}
