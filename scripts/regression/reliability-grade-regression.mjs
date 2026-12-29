#!/usr/bin/env node

// P0-02 文档契约回归。它只检查可靠性等级和禁止语义是否仍在当前权威文档中，
// 不连接数据库、Redis 或生产环境，也不替代 P0-04 故障演练。

import { readFile } from 'node:fs/promises'
import { join } from 'node:path'

const root = process.cwd()
const paths = {
  design: join(root, 'docs', 'functions', 'usage额度成本审计可靠性分级设计.md'),
  stream: join(root, 'docs', 'functions', '网关统计链路Redis流化设计.md'),
  decision: join(root, 'docs', 'decisions', 'D-142-统计链路Redis流化解耦.md'),
  pricing: join(root, 'docs', 'functions', '模型价格与用量统计口径.md'),
  audit: join(root, 'docs', 'functions', '原始审计日志设计.md'),
  operation: join(root, 'docs', 'functions', '操作日志设计.md'),
}

const documents = Object.fromEntries(await Promise.all(
  Object.entries(paths).map(async ([name, path]) => [name, await readFile(path, 'utf8')]),
))

function requireText(document, text, label) {
  if (!document.includes(text)) {
    throw new Error(`reliability-grade regression: ${label} 缺少 ${text}`)
  }
}

requireText(documents.design, '当前产品沿用非结算统计路线', '设计结论')
requireText(documents.design, 'usage 不承担财务结算事实', 'usage 结算边界')
requireText(documents.design, 'api_keys.quota_limits_json', '额度配置事实')
requireText(documents.design, 'cost_breakdown_snapshot_json', '成本快照')
requireText(documents.design, '原始审计是 A1 排障能力', '原始审计等级')
requireText(documents.design, 'operationlog.Producer', '操作日志丢失边界')
requireText(documents.design, 'scripts/regression/reliability-grade-regression.mjs', '自检入口')

requireText(documents.stream, '允许异常丢失', 'D-142 统计丢失语义')
requireText(documents.stream, 'gateway_usage_xadd_dropped', 'usage XADD 丢失指标')
requireText(documents.stream, 'pending 源', 'usage pending 指标')
requireText(documents.stream, 'trimmed 计数', 'usage trim 指标')
requireText(documents.decision, '统计/计费类数据允许丢失', 'D-142 用户裁决')
requireText(documents.decision, 'Redis Stream 为"允许丢失统计域"的显式例外', 'D-142 载体边界')

requireText(documents.pricing, '即使未来需要引入用量对账、赔付或计费修正，也必须另立需求', '成本升级门')
requireText(documents.pricing, '本地美元成本只用于系统额度控制', '供应商成本边界')
requireText(documents.audit, '队列有界，进程崩溃时未提交的记录可能丢失', '审计队列边界')
requireText(documents.operation, '队列满时丢弃该条并报告累计丢弃数', '操作日志队列边界')

console.log('reliability grade regression passed: Route A, quota/cost boundary, usage loss signals, and audit loss semantics are present')
