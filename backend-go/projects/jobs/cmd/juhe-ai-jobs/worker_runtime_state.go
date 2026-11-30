package main

// 跨进程运行态共享基础设施（计划
// docs/plans/计划-20261106T024618000Z-网关与jobs跨进程共享状态改造.md §B1/§B2）：
// 一个懒构造的 Redis 客户端承载 jobs 侧全部跨进程状态域——账户/API Key 运行态
// 版本栅栏（B3/B4）、settings 版本（B5）、代理池健康快照与 retention 孤儿删除共用
// 同一连接池，避免每个家族各开一个池。
//
// 键空间沿用与 gateway runtime 读取端一致的 <RedisNamespace>:oauth 域，不新增
// 环境变量、不改变无 Redis 部署的既有内存语义（测试夹具与本地最小装配不受影响；
// 生产 gateway/jobs 的 Redis 是必填运行态）。

import (
	"context"
	"fmt"

	"github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-platform/crossprocessstate"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
)

// runtimeStateBumper 适配账户健康/API Key 运行态版本栅栏写入端口（B3/B4）：
// 状态 PG 提交后递增共享序号，gateway runtime 缓存下一次读重载。
type runtimeStateBumper struct {
	client *crossprocessstate.Client
}

// BumpAccountState implements accounthealth.AccountStateVersionBumper.
func (b runtimeStateBumper) BumpAccountState(ctx context.Context, accountID string) error {
	_, err := b.client.BumpSeqVersion(ctx, crossprocessstate.EntityGatewayStateVersion, "account:"+accountID)
	return err
}

// BumpAPIKeyState implements accountops.APIKeyStateVersionBumper.
func (b runtimeStateBumper) BumpAPIKeyState(ctx context.Context, apiKeyID string) error {
	_, err := b.client.BumpSeqVersion(ctx, crossprocessstate.EntityGatewayStateVersion, "apikey:"+apiKeyID)
	return err
}

// crossProcessState 构造跨进程状态客户端；未配置 Redis 时返回
// (nil, nil, nil)，调用方保持既有内存/进程内语义。Redis URL 非法时 fail-fast，
// 不静默退回掩盖配置错误。结果按 assembly 缓存，全部任务族共享同一客户端。
func (a *workerAssembly) crossProcessState() (*crossprocessstate.Client, redis.UniversalClient, error) {
	if a.crossProcessResolved {
		return a.crossProcessClient, a.crossProcessRedis, a.crossProcessErr
	}
	a.crossProcessResolved = true
	if a.config.RedisURL == "" {
		return nil, nil, nil
	}
	client, err := rediscfg.NewUniversalClient(rediscfg.Config{URL: a.config.RedisURL, ContextTimeoutEnabled: true})
	if err != nil {
		a.crossProcessErr = fmt.Errorf("创建跨进程状态 Redis 客户端失败: %w", err)
		return nil, nil, a.crossProcessErr
	}
	state, err := crossprocessstate.NewRedis(client, rediscfg.DomainNamespace(a.config.RedisNamespace, rediscfg.DomainOAuth))
	if err != nil {
		_ = client.Close()
		a.crossProcessErr = err
		return nil, nil, a.crossProcessErr
	}
	a.addCloser(func() error { return client.Close() })
	a.crossProcessClient = state
	a.crossProcessRedis = client
	return state, client, nil
}
