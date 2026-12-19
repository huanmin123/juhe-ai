package aipublic

import (
	"context"
	"net/http"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

func TestFamilyPublicConnectionPatch(t *testing.T) {
	for _, body := range []map[string]any{
		{"apiKey": "new-key"}, {"baseUrl": "https://new.example"},
		{"baseUrl": "https://new.example", "apiKey": "new-key"}, {"notes": "updated"},
	} {
		body["accountId"] = "account"
		parsed, issue := parseAccountUpdateBody(body)
		if issue != "" {
			t.Fatal(issue)
		}
		input := parsed.connectionPatch()
		_, key := body["apiKey"]
		_, url := body["baseUrl"]
		if (input.BaseURL != nil) != url || input.CredentialsPresent != key || input.CredentialsPatch != key {
			t.Fatal("公开面应仅提交请求指定的连接字段")
		}
		if key && (len(input.Credentials) != 1 || input.Credentials["api_key"] != body["apiKey"]) {
			t.Fatal("仅修改 Key 时不能携带旧凭据")
		}
	}
}

func TestFamilyPublicUpdatePG(t *testing.T) {
	env := newAIPublicEnv(t)
	env.seedProvider("gpt", true)
	scopes := []string{"juhe_ai_public:account_add:write", "juhe_ai_public:account_update:write"}
	token := env.seedSource("ext_family", "token_family", "juis_token_familyupdate1234", "active", "active", scopes, "[]", "", "")
	status, payload, _ := env.doAuth(http.MethodPost, Prefix+"/account/add",
		`{"targetUsername":"familyuser","targetGroupName":"familygroup","providerCode":"gpt","providerProtocolProfileId":"profile_gpt_openai_v1","name":"plain","baseUrl":"https://a.example","apiKey":"sk-original","supportedModels":["gpt-4o-mini"],"healthCheckModel":"gpt-4o-mini"}`, token)
	if status != http.StatusCreated {
		t.Fatalf("setup: %d %v", status, payload["message"])
	}
	plain := payload["data"].(map[string]any)["account"].(map[string]any)["id"].(string)
	store, err := accounts.NewStore(env.db, "test-crypto-secret", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	scope := accounts.AccessScope{ViewerID: w14dOwnerIDByUsername(t, env, "familyuser")}
	basic, err := store.FindEditBasicDetail(ctx, plain, scope)
	if err != nil || basic == nil || basic.BoundGroupID == nil {
		t.Fatalf("plain: %v", err)
	}
	face, model := "chat_completions", "gpt-4o-mini"
	result, err := store.CreateBatchFamily(ctx, accounts.CreateInput{
		ProviderCode: "gpt", Name: "parent", ProtocolFamily: "openai", ProtocolFace: &face,
		GroupID: basic.BoundGroupID, BaseURL: "https://a.example", CapabilityDomain: "chat",
		SupportedModelItems: []accountscore.SupportedModelInput{{Model: model, MatchMode: "exact"}},
		HealthCheckModel:    &model, Status: accountscore.AccountCreationStatusInput("active"),
	}, []string{"sk-child-1", "sk-child-2"}, scope)
	if err != nil {
		t.Fatal(err)
	}
	child := result.Accounts[0].ID
	update := func(id, change string, want int) {
		t.Helper()
		status, payload, _ := env.doAuth(http.MethodPost, Prefix+"/account/update",
			`{"accountId":"`+id+`",`+change+`}`, token)
		if status != want {
			t.Fatalf("update: %d %v", status, payload["message"])
		}
	}
	update(child, `"apiKey":"sk-new-child"`, http.StatusOK)
	update(child, `"baseUrl":"https://other.example"`, http.StatusBadRequest)
	update(plain, `"baseUrl":"https://new.example"`, http.StatusOK)
	update(plain, `"apiKey":"sk-new-plain"`, http.StatusOK)
	for _, tc := range []struct{ id, key, url string }{{child, "sk-new-child", "https://a.example"}, {plain, "sk-new-plain", "https://new.example"}} {
		detail, err := store.FindEditBasicDetail(ctx, tc.id, scope)
		if err != nil || detail == nil || detail.Credentials["api_key"] != tc.key || detail.Credentials["base_url"] != tc.url {
			t.Fatalf("unexpected credentials for %s: %v", tc.id, err)
		}
	}
}
