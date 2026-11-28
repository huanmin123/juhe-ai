package main

// /v1/models 账户并集装载（权威契约：docs/functions/网关模型列表账户并集设计.md，
// 下称"并集设计"；成员口径见自定义模型与模型映射设计 §7）。
//
//   - chainGroupModelUnionLoader 实现 gatewayruntimecache.GroupModelUnionLoader：
//     成员 = 可见账户声明投影（accountmodel.ProjectAccounts）——exact 支持项
//     直接加入（目录外也加入）、prefix 支持项按自身前缀投影平台目录
//     status='active' 的 concrete upstream_model、启用映射源按 exact 加入或
//     prefix 目标前缀替换投影；不返回星号字面量，不读 public_model。
//   - 可见性总体与 404/503 共用 chain_model_declarations.go 的声明快照：
//     分组绑定 + 分组访问 + 授权臂 + 静态状态白名单 + 未过期；不读
//     schedulable、可用性时间计划、cooldown（这些只影响调度候选）。
//   - chainGatewayKeyModelCatalog 实现 gatewayresponse.ModelCatalogLoader：
//     并集成员 ∪ 目录元数据字典（按 upstream_model 命中；目录只回答元数据，
//     不决定成员资格）。
//
// 资格与展示分离：目录行删除/停用/改名不影响通配声明与派发，只影响展示
// 投影；投影产物必须重新满足出站名边界（accountmodel.ProjectDeclaredModels）。

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accountmodel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayresponse"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

// ---------------------------------------------------------------------------
// A. 分组模型并集装载器（gatewayruntimecache.GroupModelUnionLoader）
// ---------------------------------------------------------------------------

// chainGroupModelUnionLoader 是并集数据面装载器：复用 chainAccountsSelector
// 的 db/table/bind/now 注入与声明可见性判定（同一实例，避免第二份装配漂移）。
type chainGroupModelUnionLoader struct {
	selector *chainAccountsSelector
}

// newChainGroupModelUnionLoader 装配并集装载器；selector 必须提供。
func newChainGroupModelUnionLoader(selector *chainAccountsSelector) (*chainGroupModelUnionLoader, error) {
	if selector == nil {
		return nil, fmt.Errorf("网关分组模型并集装载器需要账户选择器")
	}
	return &chainGroupModelUnionLoader{selector: selector}, nil
}

var _ gatewayruntimecache.GroupModelUnionLoader = chainGroupModelUnionLoader{}

// ListGroupModelUnion 装载一个调用方在一组分组上的模型并集（并集设计
// §4.1/§6.2/§6.3；声明投影见自定义模型与映射设计 §7.1）：
//  1. 每组先做分组访问判定（resolveGroupAccess），无访问整组不贡献；
//  2. 声明可见性静态门 + 授权臂 + 绑定门（与 404/503 同一总体）；
//  3. 按事实主体批量装载支持项（exact/prefix）与映射行（含目标支持项模式）；
//  4. 平台目录 status='active' 的 concrete upstream_model 仅用于 prefix
//     展示投影，不参与成员资格；
//  5. accountmodel.ProjectAccounts 按账户分桶投影（无 exact 锚点的纯通配
//     账户整体跳过），组间按事实主体去重后取并集；
//  6. validUntil = min(装载时刻+基础TTL, 全部未来到期点)；
//  7. 同步去重收集事实主体 vendor 集（目录元数据字典维度）。
func (l chainGroupModelUnionLoader) ListGroupModelUnion(ctx context.Context, input gatewayruntimecache.GroupModelUnionListOptions) (gatewayruntimecache.GroupModelUnionEntry, error) {
	s := l.selector
	now := s.now()
	caller := strings.TrimSpace(input.CallerSystemAccountID)
	// 字典维度（并集设计 §4.9）：并集成员资源账户的 vendor 去重集。
	vendors := make([]string, 0, 4)
	vendorSeen := map[string]bool{}
	// 默认上界 = 基础 TTL；有任何更近的未来到期点则收窄（§6.3）。
	validUntil := now.Add(gatewayruntimecache.GroupModelUnionBaseTTL)

	factIDs := []string{}
	seenFact := map[string]bool{}
	for _, groupID := range uniqueNonEmpty(input.GroupIDs) {
		// 分组访问（并集设计 §4.1.1 首段）：分组缺失/禁用、无组级授权或
		// settings 领取行缺失 → nil，整组不贡献，不能因账户归属绕过组级授权。
		groupAccess, err := s.resolveGroupAccess(ctx, groupID, caller)
		if err != nil {
			return gatewayruntimecache.GroupModelUnionEntry{}, err
		}
		if groupAccess == nil {
			continue
		}
		// validUntil 来源④：本组组级授权行到期（owner 臂为 nil）。
		absorbUnionExpiry(&validUntil, now, groupAccess.GroupAuthorizationExpiresAt)

		admitted, err := s.visibleGroupAccountRows(ctx, groupID, caller, groupAccess)
		if err != nil {
			return gatewayruntimecache.GroupModelUnionEntry{}, err
		}
		for index := range admitted {
			visible := &admitted[index]
			row := &visible.row
			// validUntil 来源①②③：账户到期、来源账户到期、该行使用的账户级/
			// 实例授权行到期（owner/group_authorized 臂为 nil）。
			absorbUnionExpiry(&validUntil, now, nullStringPtr(row.AccountExpiresAt))
			absorbUnionExpiry(&validUntil, now, nullStringPtr(row.ResourceAccountExpiresAt))
			absorbUnionExpiry(&validUntil, now, visible.accessExpiresAt)

			factID := row.resourceAccountID()
			if factID == "" {
				continue
			}
			if factVendor := row.resourceVendorCode(); factVendor != "" && !vendorSeen[factVendor] {
				vendorSeen[factVendor] = true
				vendors = append(vendors, factVendor)
			}
			if seenFact[factID] {
				continue
			}
			seenFact[factID] = true
			factIDs = append(factIDs, factID)
		}
	}

	catalogModels, err := s.chainActiveUpstreamModelNames(ctx)
	if err != nil {
		return gatewayruntimecache.GroupModelUnionEntry{}, err
	}
	declarations, err := s.loadDeclarationSet(ctx, factIDs, nil)
	if err != nil {
		return gatewayruntimecache.GroupModelUnionEntry{}, err
	}
	models := accountmodel.ProjectAccounts(declarations.accountDeclarations(), catalogModels)
	if models == nil {
		models = []string{}
	}
	sort.Strings(vendors)
	return gatewayruntimecache.GroupModelUnionEntry{Models: models, Vendors: vendors, ValidUntil: validUntil}, nil
}

// absorbUnionExpiry 把一个未来到期点折进 validUntil（§6.3：validUntil =
// min(装载时刻+基础TTL, 最近未来到期点)；全部无未来值时保持基础 TTL）。解析
// 失败或已过期的时点按"无未来到期点"跳过——该时点只影响缓存视界上界，正确性
// 由 SQL 静态门与运行时失效链保证（基础 TTL 是最后防线），不构成数据面错误。
func absorbUnionExpiry(validUntil *time.Time, now time.Time, expiresAt *string) {
	if expiresAt == nil {
		return
	}
	trimmed := strings.TrimSpace(*expiresAt)
	if trimmed == "" {
		return
	}
	expires, err := chainRFC3339Millis(trimmed)
	if err != nil || expires <= now.UnixMilli() {
		return
	}
	if candidate := time.UnixMilli(expires); candidate.Before(*validUntil) {
		*validUntil = candidate
	}
}

// ---------------------------------------------------------------------------
// B. /v1/models 端口实现（gatewayresponse.ModelCatalogLoader）
// ---------------------------------------------------------------------------

// chainGatewayKeyModelCatalog 实现 gatewayresponse.ModelCatalogLoader 的
// ListGatewayKeyModels（§4.9/§6.1/§6.4）：并集成员 ∪ 目录元数据字典。装载失败
// 原样上抛（§4.6.2 数据面失败禁止渲染成 200 空列表）；缓存面失败由 runtime
// cache 按既有容错降级。
type chainGatewayKeyModelCatalog struct {
	cache *gatewayruntimecache.Service
	// now 注入测试；nil 用系统时钟（空绑定的 ValidUntil 基准）。
	now func() time.Time
}

var _ gatewayresponse.ModelCatalogLoader = chainGatewayKeyModelCatalog{}

func (c chainGatewayKeyModelCatalog) ListGatewayKeyModels(ctx context.Context, systemAccountID string, bindings []gatewayresponse.GatewayModelBinding) (gatewayresponse.GatewayKeyModelList, error) {
	if c.cache == nil {
		return gatewayresponse.GatewayKeyModelList{}, fmt.Errorf("网关模型列表装载缺少 runtime cache")
	}
	// 1. 绑定去重：排序 groupIDs（并集维度）。绑定行不再携带 provider 维度，
	// 目录字典按并集条目的成员 vendor 集装载（见步骤 3）。
	groupIDs := make([]string, 0, len(bindings))
	for _, binding := range bindings {
		groupIDs = append(groupIDs, binding.GroupID)
	}
	groups := uniqueNonEmpty(groupIDs)
	sort.Strings(groups)
	if len(groups) == 0 {
		// §4.7 空态：无激活绑定 → 空列表（HTTP 200），不触发并集装载。
		return gatewayresponse.GatewayKeyModelList{
			Entries:    []gatewayresponse.ModelCatalogEntry{},
			ValidUntil: c.nowFn().Add(gatewayruntimecache.GroupModelUnionBaseTTL),
		}, nil
	}

	validUntil := c.nowFn().Add(gatewayruntimecache.GroupModelUnionBaseTTL)
	var unionModels []string
	var dictionaryVendors []string
	// 2. 并集成员（错误原样上抛；singleflight/共享缓存细节由 runtime cache
	// 承担，§6.3）。
	union, err := c.cache.ListCachedGroupModelUnionAsync(ctx, gatewayruntimecache.GroupModelUnionListOptions{
		CallerSystemAccountID: systemAccountID,
		GroupIDs:              groups,
	})
	if err != nil {
		return gatewayresponse.GatewayKeyModelList{}, err
	}
	unionModels = union.Models
	dictionaryVendors = union.Vendors
	validUntil = union.ValidUntil

	// 3. 元数据字典（§4.9.1）：按并集成员去重 vendor 复用现有目录缓存路径；
	// active 行内按 scope 优先级（global > built_in；personal 已退役）取每模型
	// 最优行。字典键是上游真实名 `upstream_model`（支持项/映射目标身份），不再
	// 用 public_model——后者只是目录展示元数据，不构成可请求模型名。空 upstream
	// 行的历史数据不入字典，对应成员按 §4.9.3 合成条目出。
	dictionary := map[string]gatewayruntimecache.ProviderModelCatalogItem{}
	for _, code := range dictionaryVendors {
		catalog, err := c.cache.ListCachedProviderModelCatalogAsync(ctx, gatewayruntimecache.ModelCatalogListOptions{
			ProviderCode: code,
		})
		if err != nil {
			return gatewayresponse.GatewayKeyModelList{}, fmt.Errorf("装载供应商模型目录失败（provider=%s）: %w", code, err)
		}
		for _, item := range catalog {
			if item.Status != "active" {
				continue
			}
			model := strings.TrimSpace(item.UpstreamModel)
			if model == "" {
				continue
			}
			if existing, ok := dictionary[model]; ok && clientCatalogScopeRank(item) <= clientCatalogScopeRank(existing) {
				continue
			}
			dictionary[model] = item
		}
	}

	// 4. 合并（§4.9.2/§4.9.3）：命中沿用目录条目全字段，但 Model 必须覆盖为
	// 并集成员名（可请求的 upstream 名）；未命中合成仅含 Model 的零值条目。
	entries := make([]gatewayresponse.ModelCatalogEntry, 0, len(unionModels))
	for _, model := range unionModels {
		if item, ok := dictionary[model]; ok {
			entry := clientCatalogEntryOf(item)
			entry.Model = model
			entries = append(entries, entry)
			continue
		}
		entries = append(entries, gatewayresponse.ModelCatalogEntry{Model: model})
	}
	// 5. 排序在合并后统一执行（§4.9.4 字典序升序）。
	sort.Slice(entries, func(i, j int) bool { return entries[i].Model < entries[j].Model })
	return gatewayresponse.GatewayKeyModelList{Entries: entries, ValidUntil: validUntil}, nil
}

// nowFn 返回注入时钟或系统时钟。
func (c chainGatewayKeyModelCatalog) nowFn() time.Time {
	if c.now == nil {
		return time.Now()
	}
	return c.now()
}
