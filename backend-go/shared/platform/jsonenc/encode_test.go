package jsonenc

import (
	"testing"
)

func TestEncodeJSON(t *testing.T) {
	got := EncodeJSON(map[string]int{"a": 1})
	if got != `{"a":1}` {
		t.Fatalf("encode=%s", got)
	}
}

func TestEncodeJSONUnserializableReturnsEmpty(t *testing.T) {
	if got := EncodeJSON(map[string]any{"f": func() {}}); got != "" {
		t.Fatalf("不可序列化载荷应返回空串（忽略错误语义）: %s", got)
	}
}
