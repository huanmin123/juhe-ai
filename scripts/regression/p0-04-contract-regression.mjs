import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'

const root = path.resolve(import.meta.dirname, '..', '..')
const design = await readFile(path.join(root, 'docs', 'deploy', 'Redis-PG故障演练与readiness验收设计.md'), 'utf8')
const worker = await readFile(path.join(root, 'backend-go', 'projects', 'jobs', 'cmd', 'juhe-ai-jobs', 'worker_assembly.go'), 'utf8')
const main = await readFile(path.join(root, 'backend-go', 'projects', 'jobs', 'cmd', 'juhe-ai-jobs', 'main.go'), 'utf8')
const consumer = await readFile(path.join(root, 'backend-go', 'projects', 'jobs', 'internal', 'usagestream', 'consumer.go'), 'utf8')
const deploy = await readFile(path.join(root, 'docs', 'deploy', '部署指南.md'), 'utf8')

for (const term of [
  'Redis 短暂不可达',
  'Redis Stream backlog / pending',
  'PostgreSQL 短暂不可达',
  '连接池耗尽',
  '长事务 / 锁等待',
  'jobs leader / scheduled lease 丢失',
  'readiness 关键能力缺失',
  'workerUsageStreamStats',
  'degradedReasons',
  'result=pass',
  'result: pass|fail|blocked'
]) assert.match(design, new RegExp(term.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')), `演练设计缺少 ${term}`)

assert.match(worker, /criticalDisabledJobs[\s\S]*account-circuit-recovery/u)
assert.match(worker, /statusPayload\["workerUsageStreamStats"\]/u)
assert.match(main, /"ready"/u)
assert.match(main, /"degraded"/u)
assert.match(consumer, /usage_stream_consumer_backlog_alert/u)
assert.match(deploy, /XLEN\/lag\/pending/u)

console.log('P0-04 contract regression passed: fault matrix, readiness/degraded semantics, lease fencing and stream observability are registered')
