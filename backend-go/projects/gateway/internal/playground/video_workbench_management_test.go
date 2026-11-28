package playground

import (
	"encoding/json"
	"testing"
)

func TestDecodeWorkbenchManagementRequestRejectsUnknownFields(t *testing.T) {
	var req struct {
		Name *string `json:"name"`
	}
	if err := decodeWorkbenchManagementRequest([]byte(`{"name":"A","unexpected":true}`), &req); err == nil {
		t.Fatal("expected unknown field rejection")
	}
}

func TestValidateWorkbenchSetPatch(t *testing.T) {
	tests := []struct {
		name  string
		body  string
		valid bool
	}{
		{name: "single field", body: `{"name":"A"}`, valid: true},
		{name: "empty object", body: `{}`},
		{name: "null field", body: `{"brief":null}`},
		{name: "non-string field", body: `{"script":5}`},
		{name: "order field", body: `{"shotIds":["a","b"]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal([]byte(tt.body), &fields); err != nil {
				t.Fatal(err)
			}
			got := validateWorkbenchSetPatch(fields) == nil
			if got != tt.valid {
				t.Fatalf("validateWorkbenchSetPatch() valid = %v, want %v", got, tt.valid)
			}
		})
	}
}
