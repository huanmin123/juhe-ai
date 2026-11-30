package main

// Kimi（moonshot）接入批：账号 secret 装配必须由唯一连接 preset 派生协议档案
// 身份。目标 schema 起 accounts.provider_protocol_profile_id 列已退役，
// chainCandidateRow 的过渡字段恒零值；若派生缺失，Anthropic 面的 Bearer
// 认证会回落 X-Api-Key，缓存计价覆盖也不会命中（Kimi账号接入「凭据与认证」）。

import (
	"context"
	"database/sql"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

func TestMoonshotSecretDerivesProfileFromConnectionPreset(t *testing.T) {
	const secret = "moonshot-secret"
	credentials, err := accounts.EncryptJSON(secret, map[string]any{"api_key": "sk-moonshot"})
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	cases := []struct {
		name       string
		preset     string
		protocol   string
		baseURL    string
		wantProfile string
	}{
		{
			name:       "anthropic",
			preset:     "moonshot_anthropic_v1",
			protocol:   "anthropic",
			baseURL:    "https://api.moonshot.cn/anthropic/v1",
			wantProfile: "profile_moonshot_anthropic_v1",
		},
		{
			name:       "openai",
			preset:     "moonshot_openai_v1",
			protocol:   "openai",
			baseURL:    "https://api.moonshot.cn/v1",
			wantProfile: "profile_moonshot_openai_v1",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			selector := &chainAccountsSelector{secret: secret}
			row := &chainCandidateRow{
				ID:                   "acc-moonshot-" + tc.name,
				SystemAccountID:      "sys-owner",
				Name:                 "Kimi " + tc.name,
				Status:               "active",
				VendorCode:           sql.NullString{String: "moonshot", Valid: true},
				ConnectionDriverCode: sql.NullString{String: "moonshot", Valid: true},
				ProtocolCode:         sql.NullString{String: tc.protocol, Valid: true},
				ProtocolVersion:      sql.NullString{String: "v1", Valid: true},
				CredentialsEncrypted: sql.NullString{String: credentials, Valid: true},
				ConnectionBaseURL:    sql.NullString{String: tc.baseURL, Valid: true},
				ConnectionPresetCode: sql.NullString{String: tc.preset, Valid: true},
			}
			access := &chainAccountAccess{accountAccessType: chainAccountAccessOwner}
			secretOut, err := selector.openAIAccountSecretFromRow(context.Background(), row, &gatewayruntimecache.GroupUsageAccessMetadata{}, access, chainSecretOptions{})
			if err != nil || secretOut == nil {
				t.Fatalf("secret 投影失败: %v", err)
			}
			if secretOut.ProviderProtocolProfileID != tc.wantProfile {
				t.Fatalf("providerProtocolProfileId = %q, want %q（preset %s 派生）",
					secretOut.ProviderProtocolProfileID, tc.wantProfile, tc.preset)
			}
			if secretOut.ProtocolCode != tc.protocol || secretOut.ProtocolVersion != "v1" {
				t.Fatalf("协议 = %q/%q, want %q/v1", secretOut.ProtocolCode, secretOut.ProtocolVersion, tc.protocol)
			}
			if len(secretOut.APIKeys) != 1 || secretOut.APIKeys[0] != "sk-moonshot" {
				t.Fatalf("APIKeys = %v, want 单 Key", secretOut.APIKeys)
			}
		})
	}
}
