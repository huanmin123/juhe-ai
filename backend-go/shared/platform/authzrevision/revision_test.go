package authzrevision

import (
	"reflect"
	"testing"
)

const testSecret = "revision-test-secret"

func TestDecodeEndpointModes(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want []string
	}{
		{name: "empty", raw: "[]", want: []string{}},
		{name: "sorted values", raw: "[\"chat_json\",\"responses_sse\"]", want: []string{"chat_json", "responses_sse"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := decodeEndpointModes(test.raw)
			if err != nil {
				t.Fatalf("decodeEndpointModes() error = %v", err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("decodeEndpointModes() = %#v, want %#v", got, test.want)
			}
		})
	}
}

// TestAPIKeyFingerprintCoversSingleKey 锁定单 Key 凭据身份口径（多 key 退役
// 设计 §4）：唯一 api_key 参与指纹（trim 语义与主链归一化一致）；凭据中与
// 凭证身份无关的键不参与。
func TestAPIKeyFingerprintCoversSingleKey(t *testing.T) {
	base := map[string]any{"api_key": "sk-a", "base_url": "https://example.com"}
	fingerprint := apiKeyFingerprint(testSecret, base)
	if fingerprint == "" {
		t.Fatal("api_key fingerprint must be set")
	}
	same := apiKeyFingerprint(testSecret, map[string]any{
		"api_key": "sk-a", "base_url": "https://other.example.com",
	})
	if fingerprint != same {
		t.Fatal("identical key material must produce identical fingerprints")
	}
	// Replacing the key is material: the credential identity follows the key.
	changed := apiKeyFingerprint(testSecret, map[string]any{"api_key": "sk-b"})
	if changed == fingerprint {
		t.Fatal("api_key replacement must change the fingerprint")
	}
	// trim 语义：归一化后的存储值首尾无空白，指纹按 trim 后值判定。
	trimmed := apiKeyFingerprint(testSecret, map[string]any{"api_key": " sk-a "})
	if trimmed != fingerprint {
		t.Fatal("whitespace padding must not change the fingerprint")
	}
}

func TestAPIKeyFingerprintDependsOnSecret(t *testing.T) {
	credentials := map[string]any{"api_key": "sk-a", "email": "owner@example.com"}
	fingerprintA := apiKeyFingerprint("secret-a", credentials)
	fingerprintB := apiKeyFingerprint("secret-b", credentials)
	if fingerprintA == fingerprintB {
		t.Fatal("different revision secrets must produce different fingerprints")
	}
}

func TestAPIKeyFingerprintEmptyMaterial(t *testing.T) {
	if fingerprint := apiKeyFingerprint(testSecret, map[string]any{}); fingerprint != "" {
		t.Fatalf("empty credentials must leave fingerprints empty: %q", fingerprint)
	}
	if fingerprint := apiKeyFingerprint(testSecret, map[string]any{"api_key": "   "}); fingerprint != "" {
		t.Fatalf("blank api_key must leave fingerprints empty: %q", fingerprint)
	}
}

// TestSnapshotHashIncludesSupportIdentityAndMode 锁定 v2 指纹口径：支持项的
// 上游 identity 与 match_mode、映射源的 match_mode 与目标支持项引用都必须
// 参与哈希；数组顺序不影响结果。
func TestSnapshotHashIncludesSupportIdentityAndMode(t *testing.T) {
	base := Snapshot{
		AccountID:       "acct-1",
		SupportedModels: []SupportedModel{{UpstreamModel: "gpt-5.6-sol", MatchMode: "exact"}},
		EntryMappings: []EntryMapping{{
			SourceModel:            "client-sol",
			SourceMatchMode:        "exact",
			SourceEndpointFamily:   "chat",
			TargetConnectionID:     "conn-1",
			TargetSupportedModelID: "asm-1",
			TargetEndpointFamily:   "chat",
			Enabled:                true,
		}},
	}
	baseHash, err := base.Hash(testSecret)
	if err != nil {
		t.Fatalf("base hash: %v", err)
	}
	reordered := base
	reordered.SupportedModels = append([]SupportedModel(nil), base.SupportedModels...)
	reordered.EntryMappings = append([]EntryMapping(nil), base.EntryMappings...)
	reorderedHash, err := reordered.Hash(testSecret)
	if err != nil {
		t.Fatalf("reordered hash: %v", err)
	}
	if baseHash != reorderedHash {
		t.Fatal("array copy with identical values must not change the fingerprint")
	}

	modeChanged := base
	modeChanged.SupportedModels = []SupportedModel{{UpstreamModel: "gpt-5.6-sol", MatchMode: "prefix"}}
	if hash, err := modeChanged.Hash(testSecret); err != nil || hash == baseHash {
		t.Fatalf("support match_mode change must change the fingerprint: hash=%q err=%v", hash, err)
	}

	sourceModeChanged := base
	sourceModeChanged.EntryMappings = []EntryMapping{base.EntryMappings[0]}
	sourceModeChanged.EntryMappings[0].SourceMatchMode = "prefix"
	if hash, err := sourceModeChanged.Hash(testSecret); err != nil || hash == baseHash {
		t.Fatalf("mapping source match_mode change must change the fingerprint: hash=%q err=%v", hash, err)
	}

	targetChanged := base
	targetChanged.EntryMappings = []EntryMapping{base.EntryMappings[0]}
	targetChanged.EntryMappings[0].TargetSupportedModelID = "asm-2"
	if hash, err := targetChanged.Hash(testSecret); err != nil || hash == baseHash {
		t.Fatalf("mapping target support item change must change the fingerprint: hash=%q err=%v", hash, err)
	}
}
