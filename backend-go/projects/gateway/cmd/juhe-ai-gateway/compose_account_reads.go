package main

// compose_account_reads.go — 账户管理面读伴随切片的组合根移交装配（审计
// verdict-ak / verdict-ap / verdict-aa 三个 TRULY_MISSING / 风险注记补齐）：
//
//	AuthorizationStatsSource → authz.Store（internal/authz/stats_loader.go，
//	                           Node loadResourceAuthorizationStatsByResourceIdsAsync）
//
// 端口容忍 nil（账户切片保持零值/空 items 降级）。API Key 运行明细读取器
//（APIKeyRuntimeDetailsReader → accountkeystates）已随多 key 机制退役删除。

import (
	"context"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authz"
)

// authorizationStatsSourceAdapter bridges the authz stats loader to the
// accounts port (both slices own their DTO shapes; the composition root does
// the field-wise translation — the same role the loader's own projection plays
// in Node).
type authorizationStatsSourceAdapter struct{ store *authz.Store }

func (a authorizationStatsSourceAdapter) ResourceAuthorizationStatsByResourceIds(ctx context.Context, resourceType string, resourceIDs []string) (map[string]accounts.AuthorizationStats, error) {
	loaded, err := a.store.ResourceAuthorizationStatsByResourceIds(ctx, resourceType, resourceIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]accounts.AuthorizationStats, len(loaded))
	for id, stats := range loaded {
		out[id] = accounts.AuthorizationStats{
			AuthorizationCount:     stats.AuthorizationCount,
			AuthorizationTeamCount: stats.AuthorizationTeamCount,
		}
	}
	return out, nil
}

// wireAccountReadCompanions wires the account read companion.
func wireAccountReadCompanions(accountStore *accounts.Store, authzStore *authz.Store) {
	// 授权统计 loader：accounts 列表三字段投影（Node
	// account-summary.repository.ts:1608-1610）。
	accountStore.SetAuthorizationStatsSource(authorizationStatsSourceAdapter{store: authzStore})
}
