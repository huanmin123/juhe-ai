package main

// worker_ip_policy_hits.go 组合根的 ip 策略命中消费装配（D-142 统计链路
// Redis 流化，设计 docs/functions/网关统计链路Redis流化设计.md §6）：
// gateway 黑名单命中改经 Lua 原子登记 Redis hash
// `juhe-ai:{<ns>}:stats:ip-policy-hits`（usagequeue 域，与 usage Stream 同
// hash tag），gateway 进程内缓冲 + flush + PG 直写退役；本家族每 10s 调度
// ip-policy-hits-consumer 做一次 Lua 原子读删（HGETALL+DEL 同脚本）并按
// 500 chunk upsert 回 juhe_stats.client_ip_policy_hits（语句形状沿用原
// gateway recordHitsPostgres，读写面形状不变约束）。
//
// 允许丢失语义：读删后 PG 写失败即该批丢失（不回灌 Redis），按 job 错误
// 上抛由调度器退避留痕；Redis 读失败同样上抛（登记面继续写，下一轮补齐）。

import (
	"context"

	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/ippolicyhits"
	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/jobsched"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
)

// wireIPPolicyHitsFamily 装配 ip 命中消费家族：读删 Redis 客户端（独立
// ContextTimeoutEnabled 客户端，与 usage-stream/oauth-state 同款约定）+
// 统计库连接池（juhe_stats schema 同库，acquirePool 统一取池）+ 10s 调度
// 任务。装配失败 fail-fast（消费缺席会使命中只进 Redis 不落库）。
func (a *workerAssembly) wireIPPolicyHitsFamily() error {
	client, err := rediscfg.NewUniversalClient(rediscfg.Config{
		URL:                   a.config.RedisURL,
		Mode:                  a.config.RedisMode,
		Password:              a.config.RedisPassword,
		ContextTimeoutEnabled: true,
	})
	if err != nil {
		return err
	}
	a.addCloser(func() error { return client.Close() })
	handle, err := a.acquirePool(a.config.PostgresURL, "ip-policy-hits")
	if err != nil {
		return err
	}
	a.addCloser(handle.Close)
	consumer, err := ippolicyhits.NewConsumer(client, a.config.RedisNamespace, handle.DB(), a.logger)
	if err != nil {
		return err
	}
	a.scheduleWiredJob("ip-policy-hits-consumer", func(taskCtx context.Context, _ jobsched.TaskContext) (jobsched.TaskResult, error) {
		rows, err := consumer.ConsumeOnce(taskCtx)
		if err != nil {
			return jobsched.TaskResult{}, err
		}
		if rows > 0 {
			a.logger.Info("ip 策略命中读删消费完成", "event", "ip_policy_hits_consumed", "rows", rows)
		}
		return jobsched.TaskResult{}, nil
	})
	return nil
}
