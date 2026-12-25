package gatewayusage

import (
	"reflect"
	"strings"
	"unicode/utf8"
)

// 快照边界辅助（record-queue.service.ts snapshot bounding）。原 JSON-like
// 字节估算器（EstimateJSONLikeBytes/EstimateUsageRecordBytes，queue-size.ts
// 镜像）随 D-142 统计链路 Redis 流化退役：FinalizationQueue 字节预算删除后
// 无生产调用方（设计 docs/functions/网关统计链路Redis流化设计.md §4）。

// identitySet tracks container identity by data pointer (the WeakSet
// adaptation; interface keys would panic on slice/map values).
type identitySet struct {
	items []identityItem
}

type identityItem struct {
	kind    reflect.Kind
	pointer uintptr
}

func newIdentitySet() *identitySet { return &identitySet{} }

func (s *identitySet) add(value any) bool {
	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	// w14g 修复：调用方（boundSnapshotValue 的对象/数组臂）对 *OrderedObject /
	// 指针结构同样调用本集合，但此前只登记 Slice/Map，导致指针容器的循环引用
	// 保护失效并可能无限递归。补充 Ptr，保持文档承诺的“按数据指针跟踪容器身份”。
	case reflect.Slice, reflect.Map, reflect.Ptr:
		pointer := rv.Pointer()
		for _, item := range s.items {
			if item.kind == rv.Kind() && item.pointer == pointer {
				return true
			}
		}
		s.items = append(s.items, identityItem{kind: rv.Kind(), pointer: pointer})
	}
	return false
}

// jsonFieldName resolves the JSON object key for a struct field (empty keep
// flag for skipped fields).
func jsonFieldName(field reflect.StructField) (string, bool) {
	tag := field.Tag.Get("json")
	if tag == "-" {
		return "", false
	}
	name := tag
	if comma := strings.Index(tag, ","); comma >= 0 {
		name = tag[:comma]
	}
	if name == "" {
		name = field.Name
	}
	return name, true
}

// exportFieldValue unwraps pointer/interface fields for recursive bounding
// (nil degrades to JSON null).
func exportFieldValue(field reflect.Value) any {
	if !field.IsValid() {
		return nil
	}
	if field.Kind() == reflect.Ptr {
		if field.IsNil() {
			return nil
		}
		return field.Elem().Interface()
	}
	if field.Kind() == reflect.Interface {
		if field.IsNil() {
			return nil
		}
		return field.Interface()
	}
	return field.Interface()
}

// sliceStringByUTF8Bytes mirrors sliceStringByUtf8Bytes: cut at rune
// granularity so no character exceeds maxBytes.
func sliceStringByUTF8Bytes(value string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	bytes := 0
	index := 0
	for index < len(value) {
		charBytes := runeUTF8ByteLength(value[index])
		if charBytes > len(value)-index {
			charBytes = len(value) - index
		}
		if bytes+charBytes > maxBytes {
			break
		}
		bytes += charBytes
		index += charBytes
	}
	return value[:index]
}

// runeUTF8ByteLength mirrors codePointUtf8ByteLength from the leading byte.
func runeUTF8ByteLength(leading byte) int {
	switch {
	case leading < 0x80:
		return 1
	case leading < 0xE0:
		return 2
	case leading < 0xF0:
		return 3
	default:
		return 4
	}
}

// boundedStringByteLength mirrors boundedStringByteLength: exact UTF-8
// length for reasonably sized strings, len*4 upper bound beyond that.
func boundedStringByteLength(value string, maxBytes int) int {
	if maxBytes <= 0 {
		return 0
	}
	var length int
	if utf8.RuneCountInString(value) <= exactSnapshotStringByteLengthMaxChars {
		length = len(value)
	} else {
		length = len(value) * 4
	}
	if length > maxBytes {
		return maxBytes
	}
	return length
}

const exactSnapshotStringByteLengthMaxChars = 16 * 1024
