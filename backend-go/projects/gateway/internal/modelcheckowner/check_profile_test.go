package modelcheckowner

import (
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprofile"
)

// TestBusinessCheckProfileForModeXAIFaces locks the face-aware catalog
// selection added for xAI (T285②): the same registry profile
// profile_xai_openai_v1 serves both Chat Completions and Responses, and the
// account's health_check_endpoint_mode picks the matching catalog row.
func TestBusinessCheckProfileForModeXAIFaces(t *testing.T) {
	chat, profileID, ok := businessCheckProfileForMode("xai", "xai_openai_v1", "chat_sse")
	if !ok || profileID != "profile_xai_openai_v1" || chat.Protocol != modelcheckprofile.ProtocolOpenAIChat {
		t.Fatalf("xai chat face = %+v id=%q ok=%v", chat, profileID, ok)
	}
	responses, profileID, ok := businessCheckProfileForMode("xai", "xai_openai_v1", "responses_sse")
	if !ok || profileID != "profile_xai_openai_v1" || responses.Protocol != modelcheckprofile.ProtocolOpenAIResponses {
		t.Fatalf("xai responses face = %+v id=%q ok=%v", responses, profileID, ok)
	}
	if chat.DefaultModel != "grok-4.7" || responses.DefaultModel != "grok-4.7" {
		t.Fatalf("xai default model drifted: chat=%q responses=%q", chat.DefaultModel, responses.DefaultModel)
	}

	// 目录未按协议分行时回退旧档案（GLM Responses 面仍按 chat 档案做跨协议
	// 一致性探测），不得因 FindForEndpointMode miss 而丢候选。
	glm, _, ok := businessCheckProfileForMode("glm", "glm_general_openai_v1", "responses_sse")
	if !ok || glm.Protocol != modelcheckprofile.ProtocolOpenAIChat {
		t.Fatalf("glm responses fallback = %+v ok=%v", glm, ok)
	}

	if _, _, ok := businessCheckProfileForMode("xai", "xai_openai_v1", "images_json"); !ok {
		t.Fatal("non-checkable mode must still fall back to the legacy profile")
	}
	if _, _, ok := businessCheckProfileForMode("xai", "unknown_preset", "chat_sse"); ok {
		t.Fatal("unknown preset must fail closed")
	}
}
