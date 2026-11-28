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

func TestDraftMatchesVersionInput(t *testing.T) {
	makeInput := func(text, assetID string, duration int) VideoWorkbenchInput {
		return VideoWorkbenchInput{
			APIKeyID:    "key_1",
			ModelID:     "model",
			PromptParts: []VideoWorkbenchPromptPart{{Type: "text", Text: text}, {Type: "asset", AssetID: assetID}},
			Params:      VideoWorkbenchParams{Duration: duration, AspectRatio: "16:9", Resolution: "720p"},
			Inputs:      VideoWorkbenchMedia{ReferenceAssetIDs: []string{assetID}},
		}
	}
	draft := makeInput("画面", "a1", 5)
	// 版本启动后的富化快照：HTTP 层补 ReturnLastFrame，落库前补 AssetSnapshots。
	enriched := makeInput("画面", "a1", 5)
	enriched.Params.ReturnLastFrame = true
	enriched.AssetSnapshots = []VideoWorkbenchAssetSnapshot{{ID: "a1", Role: "image"}}
	if !draftMatchesVersionInput(draft, enriched) {
		t.Fatal("enriched fields (returnLastFrame/assetSnapshots) must not break the equality")
	}
	if !draftMatchesVersionInput(enriched, draft) {
		t.Fatal("equality must be symmetric")
	}
	if draftMatchesVersionInput(makeInput("另一段画面", "a1", 5), enriched) {
		t.Fatal("prompt edits must break the equality")
	}
	if draftMatchesVersionInput(makeInput("画面", "a2", 5), enriched) {
		t.Fatal("asset reference edits must break the equality")
	}
	if draftMatchesVersionInput(makeInput("画面", "a1", 8), enriched) {
		t.Fatal("param edits must break the equality")
	}
	if draftMatchesVersionInput(VideoWorkbenchInput{}, enriched) {
		t.Fatal("empty draft must not match a version input")
	}
}
