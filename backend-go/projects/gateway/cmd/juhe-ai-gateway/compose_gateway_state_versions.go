package main

// runtime 缓存运行态版本读取适配：账户/API Key 的跨进程运行态序号经共享 Redis
// 一次 MGET 读取（OAuth 凭据版本维度已随 OAuth 账户退场删除）。

import (
	"context"

	"github.com/huanminabc/juhe-ai/backend-go-platform/crossprocessstate"
)

// gatewayRuntimeVersions 适配 gatewayruntimecache.RuntimeVersionReader。
type gatewayRuntimeVersions struct {
	client *crossprocessstate.Client
}

// RuntimeVersions implements gatewayruntimecache.RuntimeVersionReader.
func (v gatewayRuntimeVersions) RuntimeVersions(ctx context.Context, stateAccountIDs []string, apiKeyID string) (map[string]int64, int64, error) {
	refs := make([]crossprocessstate.VersionRef, 0, len(stateAccountIDs)+1)
	for _, id := range stateAccountIDs {
		refs = append(refs, crossprocessstate.VersionRef{Entity: crossprocessstate.EntityGatewayStateVersion, ID: "account:" + id})
	}
	if apiKeyID != "" {
		refs = append(refs, crossprocessstate.VersionRef{Entity: crossprocessstate.EntityGatewayStateVersion, ID: "apikey:" + apiKeyID})
	}
	readCtx, cancel := crossprocessstate.ReadContext(ctx)
	defer cancel()
	versions, err := v.client.VersionsMulti(readCtx, refs)
	if err != nil {
		return nil, 0, err
	}
	state := make(map[string]int64, len(stateAccountIDs))
	for _, id := range stateAccountIDs {
		state[id] = versions[crossprocessstate.VersionRef{Entity: crossprocessstate.EntityGatewayStateVersion, ID: "account:" + id}]
	}
	apiKeyVersion := int64(0)
	if apiKeyID != "" {
		apiKeyVersion = versions[crossprocessstate.VersionRef{Entity: crossprocessstate.EntityGatewayStateVersion, ID: "apikey:" + apiKeyID}]
	}
	return state, apiKeyVersion, nil
}
