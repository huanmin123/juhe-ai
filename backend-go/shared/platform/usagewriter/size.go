package usagewriter

import (
	"reflect"
	"strings"
	"unicode/utf8"
)

// JSON-like byte estimation mirroring backend/src/shared/queue-size.ts and
// the snapshot bounding helpers of record-queue.service.ts (same
// implementation as gateway/internal/gatewayusage/size.go).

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
	// Ptr 覆盖 *OrderedObject 等指针容器（Node WeakSet 追踪任意对象；
	// 缺少 Ptr 时自引用 OrderedObject 会无限递归）。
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
