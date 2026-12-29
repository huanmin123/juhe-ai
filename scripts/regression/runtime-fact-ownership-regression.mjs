#!/usr/bin/env node

// P0-01 baseline guard. It checks storage-domain registration, business-table
// coverage and direct Redis constructor-file coverage. It does not claim to
// parse SQL or replace the later table-level owner manifest required by T443.

import { readdir, readFile, stat } from 'node:fs/promises'
import { join, relative } from 'node:path'
import process from 'node:process'

const repoRoot = process.cwd()
const matrixPath = join(repoRoot, 'docs', 'architecture', '运行事实与所有权矩阵.md')
const registryPath = join(repoRoot, 'docs', 'architecture', '运行事实与所有权矩阵.yaml')
const redisConstructorManifestPath = join(repoRoot, 'docs', 'architecture', 'Redis key构造清单.md')
const redisLuaAuditReportPath = join(repoRoot, 'docs', 'reports', 'P0-01-Redis-Lua子键核对-2026-12-29.md')
const businessContractPath = join(repoRoot, 'backend-go', 'shared', 'contracts', 'business_schema.go')
const businessDDLPath = join(repoRoot, 'backend-go', 'projects', 'maintenance', 'internal', 'schema', 'pg_schema_business_tables.go')
const sourceRoots = [
  join(repoRoot, 'backend-go', 'projects', 'gateway'),
  join(repoRoot, 'backend-go', 'projects', 'jobs'),
  join(repoRoot, 'backend-go', 'projects', 'maintenance'),
  join(repoRoot, 'backend-go', 'shared'),
]

const requiredSchemas = ['juhe_business', 'juhe_usage', 'juhe_stats', 'juhe_dataset', 'juhe_jobs', 'juhe_j3b']
const requiredRedisDomains = ['usagequeue', 'circuit', 'j3b', 'quota-and-concurrency', 'runtime-cache-and-invalidation', 'session-and-hot-quality']
const requiredFields = ['authority:', 'owner:', 'recovery:', 'idempotency:', 'observability:', 'loss_count:', 'operations:', 'status:']
const sqlSchemaPattern = /\b(?:INSERT\s+INTO|UPDATE|DELETE\s+FROM|FROM|JOIN)\s+(juhe_[a-z0-9_]+)\s*\./giu

async function listGoFiles(root) {
  const entries = await readdir(root, { withFileTypes: true })
  const files = []
  for (const entry of entries) {
    if (entry.name === 'node_modules' || entry.name === '.git') continue
    const path = join(root, entry.name)
    if (entry.isDirectory()) files.push(...await listGoFiles(path))
    else if (entry.isFile() && entry.name.endsWith('.go') && !entry.name.endsWith('_test.go')) files.push(path)
  }
  return files
}

function fail(message) {
  throw new Error(`runtime fact ownership regression: ${message}`)
}

const [matrix, registry, businessContract, businessDDL, redisConstructorManifest, redisLuaAuditReport] = await Promise.all([
  readFile(matrixPath, 'utf8'),
  readFile(registryPath, 'utf8'),
  readFile(businessContractPath, 'utf8'),
  readFile(businessDDLPath, 'utf8'),
  readFile(redisConstructorManifestPath, 'utf8'),
  readFile(redisLuaAuditReportPath, 'utf8'),
])

for (const schema of requiredSchemas) {
  if (!matrix.includes(`\`${schema}\``)) fail(`矩阵未登记 schema ${schema}`)
  if (!registry.includes(`schema: ${schema}`)) fail(`YAML 未登记 schema ${schema}`)
}

const contractTables = [...businessContract.matchAll(/^\s*"([a-z0-9_]+)":\s*\{/gmu)].map((match) => match[1])
for (const table of contractTables) {
  if (!registry.includes(table)) fail(`YAML owner manifest 未登记 business table ${table}`)
}

const ddlTables = [...businessDDL.matchAll(/CREATE TABLE IF NOT EXISTS (?:juhe_business\.)?([a-z0-9_]+)/giu)].map((match) => match[1].toLowerCase())
const tableManifestSection = registry.split(/^table_owner_manifest:\s*$/mu)[1]?.split(/^process_and_files:\s*$/mu)[0] ?? ''
const columnOwnerChecks = {
  accounts: ['name', 'credential_mask', 'health_check_connection_id', 'health_check_supported_model_id', 'health_check_endpoint_mode', 'last_used_at', 'balance_query_next_refresh_at', 'deleted_data_cleared_at', 'circuit_projection_revision'],
  api_keys: ['availability_schedule_gate', 'availability_schedule_next_check_at'],
  proxy_profiles: ['test_status', 'latency_ms', 'last_test_message', 'last_tested_at', 'outbound_ip', 'outbound_region'],
}
for (const [table, columns] of Object.entries(columnOwnerChecks)) {
  const block = [...tableManifestSection.matchAll(new RegExp(`    - table: ${table}\\n([\\s\\S]*?)(?=\\n    - table:|\\n  external_tables:|$)`, 'gu'))][0]?.[1] ?? ''
  for (const column of columns) {
    if (!block.includes(column)) fail(`列级 owner manifest 未登记 ${table}.${column}`)
  }
}
for (const table of new Set(ddlTables)) {
  if (!tableManifestSection.includes(`- ${table}`) && !tableManifestSection.includes(`table: ${table}`)) {
    fail(`maintenance business DDL table 未进入 owner manifest: ${table}`)
  }
}

for (const domain of requiredRedisDomains) {
  if (!registry.includes(`id: ${domain}`)) fail(`YAML 未登记 Redis domain ${domain}`)
}

const domainSection = registry.split(/^redis_domains:\s*$/mu)[0]
const registryBlocks = domainSection.split(/^  - id: /mu).slice(1)
for (const block of registryBlocks) {
  const id = block.split(/\r?\n/u, 1)[0].trim()
  if (!id) fail('发现没有 id 的 registry block')
  for (const field of requiredFields) {
    if (!block.includes(`\n    ${field}`)) fail(`${id} 缺少 ${field}`)
  }
}

const redisSection = registry.split(/^redis_domains:\s*$/mu)[1]?.split(/^process_and_files:\s*$/mu)[0] ?? ''
const redisBlocks = redisSection.split(/^  - id: /mu).slice(1)
for (const block of redisBlocks) {
  const id = block.split(/\r?\n/u, 1)[0].trim()
  for (const field of requiredFields) {
    if (!block.includes(`\n    ${field}`)) fail(`Redis ${id} 缺少 ${field}`)
  }
}

// Every direct Redis namespace constructor must be tied to one manifest entry.
// This catches new key families entering code without an owner/TTL evidence
// review. It deliberately checks constructor files rather than trying to
// infer dynamically composed Lua subkeys.
const redisManifestSection = registry.split(/^redis_key_manifest:\s*$/mu)[1]?.split(/^redis_lua_surface_manifest:\s*$/mu)[0] ?? ''
const redisKeyBlocks = redisManifestSection.split(/^    - id: /mu).slice(1)
for (const block of redisKeyBlocks) {
  const id = block.split(/\r?\n/u, 1)[0].trim()
  if (!block.includes('\n      review_status:')) fail(`Redis key family ${id} 缺少 review_status`)
}
const manifestEvidence = new Set([...redisManifestSection.matchAll(/backend-go\/[^[\],\s]+/gu)].map((match) => match[0]))
const redisLuaSection = registry.split(/^redis_lua_surface_manifest:\s*$/mu)[1]?.split(/^dynamic_table_boundary_manifest:\s*$/mu)[0] ?? ''
const redisLuaManifestPaths = new Set([...redisLuaSection.matchAll(/^    - path: (backend-go\/[^\s]+)$/gmu)].map((match) => match[1]))

const seenSchemas = new Set()
const seenBusinessTables = new Set()
const seenDatasetTables = new Set()
const seenDynamicBusinessTables = new Set()
const files = (await Promise.all(sourceRoots.map(listGoFiles))).flat()
const redisConstructorFiles = []
const redisLuaFiles = []
const dynamicTableBoundarySection = registry.split(/^dynamic_table_boundary_manifest:\s*$/mu)[1]?.split(/^runtime_writer_inventory:\s*$/mu)[0] ?? ''
const dynamicBoundaryEntries = (dynamicTableBoundarySection.match(/^    - id:/gmu) ?? []).length
if (dynamicBoundaryEntries === 0) fail('dynamic_table_boundary_manifest 没有条目')
const runtimeWriterSection = registry.split(/^runtime_writer_inventory:\s*$/mu)[1]?.split(/^write_fence_manifest:\s*$/mu)[0] ?? ''
const runtimeWriterEntries = (runtimeWriterSection.match(/^  - table:/gmu) ?? []).length
if (runtimeWriterEntries === 0) fail('runtime_writer_inventory 没有条目')
for (const match of runtimeWriterSection.matchAll(/backend-go\/[^[\],\s]+/gu)) {
  const packagePath = join(repoRoot, ...match[0].split('/'))
  try {
    await stat(packagePath)
  } catch {
    fail(`runtime_writer_inventory package 路径不存在: ${match[0]}`)
  }
}
const backupSection = registry.split(/^backup_scope:\s*$/mu)[1]?.split(/^process_and_files:\s*$/mu)[0] ?? ''
for (const field of ['database:', 'retained_data:', 'excluded_schemas:', 'excluded_business_tables:', 'recovery_evidence:']) {
  if (!backupSection.includes(`\n  ${field}`)) fail(`backup_scope 缺少 ${field}`)
}
let backupExclusionEntries = 0
try {
  const backupScript = await readFile(join(repoRoot, '.local', 'project-resources', 'prod', 'backup', 'juhe-ai-prod-backup.sh'), 'utf8')
  const excludedTables = [...backupScript.matchAll(/--exclude-table-data='juhe_business\.([a-z0-9_]+)'/giu)].map((match) => match[1].toLowerCase())
  backupExclusionEntries = excludedTables.length
  for (const table of excludedTables) {
    if (!backupSection.includes(table)) fail(`backup_scope 未登记私有 EXCLUDES 表 ${table}`)
  }
} catch (error) {
  if (error?.code !== 'ENOENT') throw error
  // .local is intentionally private and may not exist in a clean checkout.
}
const fenceSection = registry.split(/^write_fence_manifest:\s*$/mu)[1]?.split(/^table_owner_manifest:\s*$/mu)[0] ?? ''
const fenceEntries = (fenceSection.match(/^    - table:/gmu) ?? []).length
if (fenceEntries === 0) fail('write_fence_manifest 没有条目')
for (const match of fenceSection.matchAll(/backend-go\/[^[\],\s]+/gu)) {
  const evidencePath = join(repoRoot, ...match[0].split('/'))
  try {
    await readFile(evidencePath, 'utf8')
  } catch {
    fail(`write_fence_manifest evidence 文件不存在: ${match[0]}`)
  }
}
const fenceScenarioSection = registry.split(/^fence_scenario_manifest:\s*$/mu)[1]?.split(/^table_owner_manifest:\s*$/mu)[0] ?? ''
const fenceScenarioEntries = fenceScenarioSection.split(/^    - id:\s*/mu).slice(1)
if (fenceScenarioEntries.length !== fenceEntries) fail(`fence_scenario_manifest 条目数 ${fenceScenarioEntries.length} 与 write_fence_manifest ${fenceEntries} 不一致`)
for (const block of fenceScenarioEntries) {
  for (const field of ['table:', 'concurrency:', 'old_owner_fencing:', 'idempotency:', 'recovery:', 'test_files:', 'command:', 'result:']) {
    if (!block.includes(`\n      ${field}`)) fail(`fence_scenario_manifest 缺少 ${field}`)
  }
  for (const match of block.matchAll(/backend-go\/[^[\],\s]+/gu)) {
    try {
      await readFile(join(repoRoot, ...match[0].split('/')), 'utf8')
    } catch {
      fail(`fence_scenario_manifest test 文件不存在: ${match[0]}`)
    }
  }
}
for (const file of files) {
  const relativePath = relative(repoRoot, file).replaceAll('\\', '/')
  if (relativePath.endsWith('backend-go/shared/platform/rediscfg/factory.go') || relativePath.endsWith('backend-go/shared/platform/rediscfg/sanitize.go')) continue
  const source = await readFile(file, 'utf8')
  if (/redis\.call\(/u.test(source)) {
    redisLuaFiles.push(relativePath)
    if (!redisLuaManifestPaths.has(relativePath)) fail(`Lua Redis surface file 未进入 redis_lua_surface_manifest: ${relativePath}`)
    if (!redisLuaAuditReport.includes(`\`${relativePath}\``)) fail(`Lua Redis surface file 未进入子键核对报告: ${relativePath}`)
  }
  if (/\b(?:rediscfg\.)?(?:NamespacedKey|TaggedNamespacedKey)\s*\(/u.test(source)) {
    redisConstructorFiles.push(relativePath)
    if (!manifestEvidence.has(relativePath)) fail(`Redis key constructor file 未进入 redis_key_manifest evidence: ${relativePath}`)
    if (!redisConstructorManifest.includes(`\`${relativePath}\``)) fail(`Redis key 构造清单未登记 constructor 文件: ${relativePath}`)
  }
}
if (!redisLuaAuditReport.includes(`当前共 ${redisLuaFiles.length} 个 Lua Redis 执行文件`)) {
  fail(`Lua 子键核对报告数量与源码不一致，源码 ${redisLuaFiles.length} 个`)
}

const dynamicBoundaryChecks = [
  ['backend-go/projects/jobs/internal/cleanuprepo/deleteaccount.go', /s\.table\(table\)/u],
  ['backend-go/projects/jobs/internal/cleanuprepo/dataretention.go', /db\.Table\(schema, tableName\)/u],
  ['backend-go/projects/jobs/internal/circuitstore/controlplane.go', /r\.table\(ReconcileCursorTable\)/u],
  ['backend-go/projects/jobs/internal/recordmaintenance/queue.go', /s\.Table\(\)/u],
  ['backend-go/projects/jobs/internal/statsagg/upserts.go', /StatsTable\(bucket\.TableName\)/u],
]
for (const [relativePath, pattern] of dynamicBoundaryChecks) {
  const source = await readFile(join(repoRoot, ...relativePath.split('/')), 'utf8')
  if (pattern.test(source) && !dynamicTableBoundarySection.includes(`path: ${relativePath}`)) {
    fail(`动态表名边界未登记: ${relativePath}`)
  }
}

const observabilityEvidenceChecks = [
  ['backend-go/projects/gateway/internal/gatewayquota/apikeyquota.go', ['api_key_quota_shared_cache_set_failed', 'api_key_quota_shared_cache_clear_failed']],
  ['backend-go/projects/gateway/internal/gatewayquota/inflight.go', ['gateway_api_key_inflight_quota_release_failed']],
  ['backend-go/projects/gateway/internal/gatewayproxyhealth/modelsratelimit.go', ['authenticated_models_rate_limit_unavailable']],
  ['backend-go/projects/gateway/internal/gatewayproxyhealth/userrequestlimitcoordinator.go', ['gateway_user_request_limit_redis_sync_failed', 'gateway_user_request_limit_capacity_exhausted']],
  ['backend-go/projects/gateway/internal/gatewayhotquality/attempt_lifecycle.go', ['gateway_hot_quality_attempt_record_failed', 'gateway_hot_quality_terminal_record_failed']],
  ['backend-go/projects/gateway/internal/gatewayhotquality/redis_store.go', ['keyCreationRefusals', 'attemptCapacityRefusals', 'terminalQualityKeyMisses']],
  ['backend-go/projects/gateway/internal/gatewayrouting/routeselector.go', ['redis_route_counter_fallback']],
  ['backend-go/projects/gateway/internal/gatewaycallertier/recorder.go', ['queue_full', 'store_mutate', 'tier_read']],
  ['backend-go/projects/gateway/internal/inval/inval.go', ['inval_publish_version_failed']],
  ['backend-go/projects/gateway/internal/gatewayobs/redis_store.go', ['gateway_handle_close_failed']],
  ['backend-go/projects/gateway/internal/gatewayobs/service.go', ['gateway_routing_observability_write_failed']],
  ['backend-go/projects/gateway/internal/securitypolicies/protection.go', ['gateway_security_policy_hit_incr_failed']],
  ['backend-go/projects/gateway/internal/securitypolicies/protection_flush.go', ['gateway_security_policy_protection_flush_failed']],
  ['backend-go/projects/gateway/internal/securitypolicies/routes.go', ['gateway_security_policy_protection_key_delete_failed']],
  ['backend-go/projects/gateway/internal/gatewayproxyhealth/runtimestate.go', ['gateway_runtime_state_cleanup_failed']],
]
let observabilityEvidenceCount = 0
for (const [relativePath, terms] of observabilityEvidenceChecks) {
  const source = await readFile(join(repoRoot, ...relativePath.split('/')), 'utf8')
  for (const term of terms) {
    if (!source.includes(term)) fail(`observability evidence 未找到 ${term}: ${relativePath}`)
    observabilityEvidenceCount += 1
  }
}
for (const file of files) {
  const source = await readFile(file, 'utf8')
  for (const match of source.matchAll(sqlSchemaPattern)) {
    const schema = match[1].toLowerCase()
    // Environment names such as JUHE_AI_CONCURRENCY_GLOBAL_MAX can look like
    // a qualified identifier inside comments. They are not PostgreSQL schemas.
    if (schema.startsWith('juhe_ai_')) continue
    seenSchemas.add(schema)
  }
  for (const match of source.matchAll(/\bjuhe_dataset\.([a-z0-9_]+)/giu)) {
    seenDatasetTables.add(match[1].toLowerCase())
  }
  for (const match of source.matchAll(/\b(?:INSERT\s+INTO|UPDATE|DELETE\s+FROM|FROM|JOIN|ALTER\s+TABLE|CREATE\s+TABLE|DROP\s+TABLE|to_regclass\s*\()\s*(?:IF\s+(?:NOT\s+)?EXISTS\s+)?juhe_business\.([a-z0-9_]+)/giu)) {
    seenBusinessTables.add(match[1].toLowerCase())
  }
  // jobs' s.table/r.table helpers are business-schema qualified. Gateway has
  // similarly named helpers for stats tables, so keep this dynamic check on
  // the jobs project where the helper's schema contract is explicit.
  const sourcePath = relative(repoRoot, file).replaceAll('\\', '/')
  if (sourcePath.startsWith('backend-go/projects/jobs/') && !sourcePath.endsWith('/cleanuprepo/modelcheckretention.go')) {
    for (const match of source.matchAll(/\b(?:s|r)\.table\(\s*["']([a-z0-9_]+)["']\s*\)/giu)) {
      seenDynamicBusinessTables.add(match[1].toLowerCase())
    }
    for (const match of source.matchAll(/\b(?:db|business)\.Table\(\s*["']juhe_business["']\s*,\s*["']([a-z0-9_]+)["']\s*\)/giu)) {
      seenDynamicBusinessTables.add(match[1].toLowerCase())
    }
  }
}

const unregistered = [...seenSchemas].filter((schema) => !requiredSchemas.includes(schema))
if (unregistered.length > 0) {
  const names = unregistered.sort().join(', ')
  fail(`源码出现未登记 PostgreSQL schema ${names}`)
}

const datasetManifestSection = registry.split(/^dataset_table_manifest:\s*$/mu)[1]?.split(/^transitional_or_legacy_tables:\s*$/mu)[0] ?? ''
const datasetManifestEntries = datasetManifestSection.split(/^    - table:\s*/mu).slice(1)
for (const block of datasetManifestEntries) {
  const table = block.split(/\r?\n/u, 1)[0].trim()
  for (const field of ['family:', 'owner:', 'authority:', 'loss_policy:', 'retention:', 'evidence:']) {
    if (!block.includes(`\n      ${field}`)) fail(`dataset table ${table} 缺少 ${field}`)
  }
}
if (datasetManifestEntries.length === 0) fail('dataset_table_manifest 没有逐表条目')
for (const table of seenDatasetTables) {
  if (!datasetManifestSection.includes(`table: ${table}`) && !datasetManifestSection.includes(`- ${table}`)) {
    fail(`源码出现未登记 juhe_dataset table ${table}`)
  }
}

const transitionalManifestSection = registry.split(/^transitional_or_legacy_tables:\s*$/mu)[1]?.split(/^process_and_files:\s*$/mu)[0] ?? ''
for (const table of seenBusinessTables) {
  if (!tableManifestSection.includes(`- ${table}`) && !tableManifestSection.includes(`table: ${table}`) && !transitionalManifestSection.includes(`- ${table}`) && !transitionalManifestSection.includes(`table: ${table}`)) {
    fail(`源码出现未登记 juhe_business table ${table}`)
  }
}
for (const table of seenDynamicBusinessTables) {
  if (!tableManifestSection.includes(`- ${table}`) && !tableManifestSection.includes(`table: ${table}`) && !transitionalManifestSection.includes(`- ${table}`) && !transitionalManifestSection.includes(`table: ${table}`)) {
    fail(`动态 table() 入口出现未登记 juhe_business table ${table}`)
  }
}

console.log(`runtime fact ownership regression passed: ${registryBlocks.length} PostgreSQL registry blocks, ${contractTables.length} contract tables, ${new Set(ddlTables).size} business DDL tables, ${redisBlocks.length} Redis domains, ${redisConstructorFiles.length} Redis constructor files, ${redisLuaFiles.length} Lua Redis surface files, ${dynamicBoundaryEntries} dynamic table boundary entries, ${observabilityEvidenceCount} observability evidence terms, ${runtimeWriterEntries} runtime writer entries, ${fenceEntries} write fence entries, ${seenBusinessTables.size} explicit business tables, ${seenDynamicBusinessTables.size} dynamic table() tables, ${seenDatasetTables.size} dataset tables, ${backupExclusionEntries} private backup EXCLUDES tables, ${seenSchemas.size} SQL schemas`)
