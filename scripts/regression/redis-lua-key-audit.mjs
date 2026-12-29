// Generate the P0-01 Lua key-surface report from current non-test Go source.
// The report is an inventory aid. It does not execute Redis scripts or claim
// that a caller-provided TTL has a product-level default.

import { readdir, readFile, writeFile } from 'node:fs/promises'
import { join, relative } from 'node:path'
import process from 'node:process'

const repoRoot = process.cwd()
const backendRoot = join(repoRoot, 'backend-go')
const outputPath = join(repoRoot, 'docs', 'reports', 'P0-01-Redis-Lua子键核对-2026-12-29.md')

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

function cleanInline(value, max = 180) {
  const compact = value.replace(/\s+/gu, ' ').trim()
  return compact.length > max ? `${compact.slice(0, max - 1)}…` : compact
}

const rows = []
for (const file of await listGoFiles(backendRoot)) {
  const source = await readFile(file, 'utf8')
  if (!/redis\.call\(/u.test(source)) continue
  const relativePath = relative(repoRoot, file).replaceAll('\\', '/')
  const indexes = [...new Set([...source.matchAll(/KEYS\s*\[\s*(\d+)\s*\]/gu)].map((match) => Number(match[1])))]
    .sort((a, b) => a - b)
  const labels = []
  for (const match of source.matchAll(/local\s+([A-Za-z_][A-Za-z0-9_]*)\s*=\s*KEYS\s*\[\s*(\d+)\s*\]/gu)) {
    labels.push(`KEYS[${match[2]}] → ${match[1]}`)
  }
  for (const line of source.split(/\r?\n/u)) {
    if (/KEYS\s*\[\s*\d+\s*\]\s*=/u.test(line) && !/local\s+/u.test(line)) labels.push(cleanInline(line))
  }
  const dynamic = source.split(/\r?\n/u)
    .filter((line) => /KEYS\s*\[\s*(?:index|i|[A-Za-z_][A-Za-z0-9_]*)\s*\]|string\.gsub\(KEYS|KEYS\s*\[[^\]]+\]\s*\.\.|\.\.\s*(?:ARGV|KEYS)/u.test(line))
    .map(cleanInline)
  const ttl = source.split(/\r?\n/u)
    .filter((line) => /redis\.call\([^\n]*(?:EXPIRE|PEXPIRE|'PX'|'EX'|"PX"|"EX")/u.test(line))
    .map(cleanInline)
  rows.push({ relativePath, indexes, labels: [...new Set(labels)], dynamic: [...new Set(dynamic)], ttl: [...new Set(ttl)] })
}
rows.sort((a, b) => a.relativePath.localeCompare(b.relativePath))

const lines = [
  '# P0-01 Redis Lua 子键核对报告（2026-12-29）',
  '',
  '本报告由 `scripts/regression/redis-lua-key-audit.mjs` 从当前 `backend-go` 非测试 Go 源码生成。它登记每个包含 `redis.call` 的文件、静态可见的 `KEYS[n]` 索引、源码中的 key 别名、动态 key 组合线索以及 TTL / expiration 表达式。它不执行 Redis，也不把 caller 传入的 `ARGV` TTL 擅自解释成产品默认值。',
  '',
  `当前共 ${rows.length} 个 Lua Redis 执行文件。`,
  '',
  '| 文件 | `KEYS[n]` | 源码 key 别名 / 注释 | 动态组合线索 | TTL / expiration 表达式 |',
  '| --- | --- | --- | --- | --- |',
]
for (const row of rows) {
  lines.push(`| \`${row.relativePath}\` | ${row.indexes.length ? row.indexes.map((index) => `\`${index}\``).join(', ') : '动态索引'} | ${row.labels.length ? row.labels.join('<br>') : '未声明别名，按源码索引复核'} | ${row.dynamic.length ? row.dynamic.join('<br>') : '未检出额外动态组合'} | ${row.ttl.length ? row.ttl.join('<br>') : '源码未检出 EXPIRE / PEXPIRE 行'} |`)
}
lines.push('', '## 机器核对', '', '主回归脚本会要求本报告包含当前所有 Lua Redis 执行文件。源码新增或删除 `redis.call` 文件后，必须重新运行本脚本并复核 TTL、容量、动态 suffix 和告警语义。')

if (process.argv.includes('--write')) {
  await writeFile(outputPath, `${lines.join('\n')}\n`, 'utf8')
}
console.log(lines.join('\n'))
