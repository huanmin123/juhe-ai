import assert from 'node:assert/strict'
import { chmod, copyFile, mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { execFileSync } from 'node:child_process'
import os from 'node:os'
import path from 'node:path'

const repositoryRoot = path.resolve(import.meta.dirname, '..')
const deployScript = path.join(repositoryRoot, 'docker', 'single-server', 'deploy.sh')
const releasePreflightScript = path.join(repositoryRoot, 'docker', 'single-server', 'release-preflight.sh')
const hostInitScript = path.join(repositoryRoot, 'docker', 'single-server', 'host-init.sh')
const fixtureRoot = await mkdtemp(path.join(os.tmpdir(), 'juhe-maintenance-deploy-test-'))
const localMd5 = 'a'.repeat(32)
const matchingImageMd5 = localMd5
const mismatchedImageMd5 = 'b'.repeat(32)
const driftMd5 = 'c'.repeat(32)

// Windows 下传给 MSYS bash 的路径统一用正斜杠（PATH 之外的 env 值同样适用）。
function toPosix(p) {
  return p.split(path.sep).join('/')
}

function findBash() {
  const candidates = process.platform === 'win32'
    ? [process.env.BASH_EXE, 'E:/Git/bin/bash.exe', 'E:/tools/w64devkit-2.8.0/w64devkit/bin/bash.exe'].filter(Boolean)
    : ['/bin/bash', '/usr/bin/bash']

  for (const candidate of candidates) {
    try {
      const version = execFileSync(candidate, ['--version'], { encoding: 'utf8' })
      assert.match(version, /GNU bash/u, `${candidate} 必须是 GNU Bash，不能误用 ash`)
      return candidate
    } catch {
      // 继续探测已知 Bash 安装位置；最终没有 Bash 时让测试明确失败。
    }
  }
  throw new Error(`找不到可执行 Bash，已检查：${candidates.join(', ')}`)
}

const bash = findBash()

async function makeFixture(name) {
  const root = path.join(fixtureRoot, name)
  const scriptDir = path.join(root, 'docker', 'single-server')
  const mockBin = path.join(root, 'mock-bin')
  await mkdir(scriptDir, { recursive: true })
  for (const project of ['gateway', 'jobs', 'maintenance']) {
    await mkdir(path.join(root, 'backend-go', 'projects', project), { recursive: true })
  }
  await mkdir(mockBin, { recursive: true })
  const contracts = path.join(root, 'backend-go', 'shared', 'contracts')
  await mkdir(contracts, { recursive: true })
  await writeFile(path.join(contracts, 'project.go'), 'const SchemaRevision int64 = 53\n')
  await copyFile(path.join(path.dirname(deployScript), 'release-health.mjs'), path.join(scriptDir, 'release-health.mjs'))
  await copyFile(deployScript, path.join(scriptDir, 'deploy.sh'))
  await chmod(path.join(scriptDir, 'deploy.sh'), 0o755)
  // deploy.sh 以 `bash -s < host-init.sh` 在远端执行主机层自检，fixture 必须携带同目录副本，
  // 否则重定向先于 ssh 失败，脚本永远走不进 mock 的 'bash -s' 分支。
  await copyFile(hostInitScript, path.join(scriptDir, 'host-init.sh'))
  await chmod(path.join(scriptDir, 'host-init.sh'), 0o755)
  await copyFile(releasePreflightScript, path.join(scriptDir, 'release-preflight.sh'))
  await chmod(path.join(scriptDir, 'release-preflight.sh'), 0o755)
  // [6/6] 以 stdin 重定向上传 verify-release.sh，gateway/jobs 目标必须有同目录副本。
  await copyFile(path.join(repositoryRoot, 'docker', 'single-server', 'verify-release.sh'), path.join(scriptDir, 'verify-release.sh'))
  // 部署配置同步（compose.yml / Caddyfile / Dockerfile.runtime）会 md5 本地三件，fixture 同步携带。
  for (const configName of ['compose.yml', 'Caddyfile', 'Dockerfile.runtime']) {
    await copyFile(path.join(repositoryRoot, 'docker', 'single-server', configName), path.join(scriptDir, configName))
  }

  // 所有会触及构建、传输、容器或公网的命令都被本地桩替代。
  const mockCommands = {
    git: [
      '#!/usr/bin/env bash', 'set -euo pipefail',
      'case "$1" in',
      '  rev-parse) echo abc1234 ;;',
      '  describe) echo v1.6.0 ;;',
      '  status|diff|ls-files|cat-file) exit 0 ;;',
      '  *) exit 97 ;;', 'esac'
    ].join('\n'),
    go: [
      '#!/usr/bin/env bash', 'set -euo pipefail', 'out=""',
      'while (($#)); do if [[ "$1" == "-o" ]]; then out="$2"; shift 2; else shift; fi; done',
      '[[ -n "$out" ]]', 'mkdir -p "$(dirname "$out")"', 'printf "mock maintenance binary\\n" > "$out"'
    ].join('\n'),
    md5sum: [
      '#!/usr/bin/env bash', 'set -euo pipefail',
      'printf "%s  %s\\n" "$EXPECTED_MD5" "${1:-mock-image}"'
    ].join('\n'),
    tar: [
      '#!/usr/bin/env bash', 'set -euo pipefail',
      'if [[ "${1:-}" == "czf" ]]; then printf "mock archive\\n"; exit 0; fi',
      'if [[ "${1:-}" == "xzf" ]]; then cat >/dev/null; exit 0; fi',
      'echo "unexpected tar invocation" >&2', 'exit 91'
    ].join('\n'),
    ssh: [
      '#!/usr/bin/env bash', 'set -euo pipefail',
      'while (($#)); do case "$1" in -i|-o) shift 2 ;; *) break ;; esac; done',
      'server="$1"', 'shift', 'remote="$1"',
      'printf "%s\\n" "$remote" >> "$SSH_LOG"',
      'case "$remote" in',
      '  "bash -s" ) cat > "$HOST_INIT_RECEIVED" ;;',
      '  "cd /opt/juhe-ai && set -a && . ./.env && set +a && bash -s -- "* )',
      '    cat >/dev/null',
      '    printf "%s\\n" \'{"check":"release","status":"pass","detail":"mock preflight"}\'; exit 0 ;;',
      '  "set -e; mkdir -p "* ) cat >/dev/null ;;',
      '  "tar xzf - -C /opt/juhe-ai/build/bin && chmod 0755 /opt/juhe-ai/build/bin/juhe-ai-*" ) cat >/dev/null ;;',
      '  "tar xzf - -C /opt/juhe-ai" ) cat >/dev/null ;;',
      '  "md5sum /opt/juhe-ai/build/bin/juhe-ai-"* ) printf "%s  remote\\n" "$EXPECTED_MD5" ;;',
      '  "md5sum /opt/juhe-ai/compose.yml" )',
      '    if [[ "${CONFIG_DRIFT_COMPOSE:-0}" == 1 && ! -f "$CONFIG_QUERY_MARK" ]]; then',
      '      : > "$CONFIG_QUERY_MARK"',
      '      printf "%s  remote\\n" "$CONFIG_DRIFT_MD5"',
      '    else',
      '      printf "%s  remote\\n" "$EXPECTED_MD5"',
      '    fi ;;',
      '  "md5sum /opt/juhe-ai/Caddyfile" | "md5sum /opt/juhe-ai/Dockerfile.runtime" ) printf "%s  remote\\n" "$EXPECTED_MD5" ;;',
      '  "command -v curl >/dev/null" ) exit 0 ;;',
      '  "cd /opt/juhe-ai && set -a && . ./.env && set +a && bash -c "*"maintenance upgrade --dry-run"* ) exit "$DRY_RUN_STATUS" ;;',
      '  "bash -c "*"docker compose config -q"* | "set -e; docker tag "* ) exit 0 ;;',
      '  "cd /opt/juhe-ai && export JUHE_AI_IMAGE_TAG=v1.6.0; docker compose --profile tool run --rm --no-deps --entrypoint md5sum maintenance /usr/local/bin/juhe-ai-go-project" )',
      '    if [[ "${IMAGE_CHECK_STATUS:-0}" != 0 ]]; then printf "%s\\n" "${IMAGE_CHECK_ERROR:-mock image check failed}" >&2; exit "$IMAGE_CHECK_STATUS"; fi',
      '    printf "%s  /usr/local/bin/juhe-ai-go-project\\n" "$IMAGE_MD5"; exit "${IMAGE_STATUS:-0}" ;;',
      '  "bash -c "*"docker compose build"* ) exit "${BUILD_STATUS:-0}" ;;',
      '  "docker exec juhe-ai-go-gateway cat "* ) echo \'{"buildId":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}\' ;;',
      '  "docker exec juhe-ai-postgres psql"*to_regclass* ) echo t ;;',
      '  "docker exec juhe-ai-postgres psql"*schema_revision* ) echo 53 ;;',
      '  "bash -c "*"docker compose stop "* | "bash -c "*"print-destructive-targets"* | "bash -c "*"maintenance upgrade --dsn"* ) exit 0 ;;',
      '  "bash -c "*"backfill-usage-scope-prefix"* | "bash -c "*"migrate-media-pricing"* | "bash -c "*"-init-account-circuit-runtime-index"* | "bash -c "*"docker compose up -d gateway jobs"* ) exit 0 ;;',
      '  "docker inspect"*juhe-ai-go-jobs*"http://127.0.0.1:3305/health" | "docker inspect"*juhe-ai-go-gateway*"http://127.0.0.1:3306/health" )',
      '    body="$HEALTH_BODY"; code=200',
      '    if [[ "$remote" == *3306* ]]; then body="$GATEWAY_BODY"; fi',
      '    if [[ -n "$FIRST_BODY" && ! -f "$HEALTH_MARK" ]]; then body="$FIRST_BODY"; code="$FIRST_HTTP"; : > "$HEALTH_MARK"; fi',
      '    printf "%s\\n%s\\n%s" "$CONTAINER_STATUS" "$body" "$code"; exit "$HEALTH_EXIT" ;;',
      '  "docker exec juhe-ai-go-"*" md5sum "* ) printf "%s  /usr/local/bin/juhe-ai-go-project\\n" "$EXPECTED_MD5" ;;',
      '  "cat > /opt/juhe-ai/verify-release.sh && chmod 0755 /opt/juhe-ai/verify-release.sh" ) cat >/dev/null ;;',
      '  "cd /opt/juhe-ai && bash verify-release.sh" )',
      '    if [[ "${VERIFY_STATUS:-0}" != 0 ]]; then printf "%s\\n" "${VERIFY_ERROR:-mock verify-release failed}" >&2; exit "$VERIFY_STATUS"; fi',
      '    echo "== 结果：PASS =="; exit 0 ;;',
      '  * ) printf "unexpected ssh command: %s\\n" "$remote" >&2; exit 92 ;;', 'esac'
    ].join('\n'),
    curl: [
      '#!/usr/bin/env bash', 'set -euo pipefail',
      'if [[ "${ALLOW_CURL:-0}" != 1 ]]; then printf "curl must not run for maintenance\\n" >&2; exit 93; fi',
      'if [[ "${CURL_STATUS:-0}" != 0 ]]; then exit "$CURL_STATUS"; fi',
      'printf "200"'
    ].join('\n')
  }

  for (const [command, contents] of Object.entries(mockCommands)) {
    const file = path.join(mockBin, command)
    await writeFile(file, contents, { mode: 0o755 })
    await chmod(file, 0o755)
  }

  const bashEnvFile = path.join(root, 'bash-env.sh')
  await writeFile(bashEnvFile, [
    'export PATH="$MOCK_SSH_BIN:/usr/bin:/bin:$NODE_DIR"',
    'sleep() { SECONDS=$((SECONDS + MOCK_ELAPSED)); }',
    ...['git', 'go', 'md5sum', 'tar', 'ssh', 'curl'].map((command) => `${command}() { "$MOCK_SSH_BIN/${command}" "$@"; }`),
    ''
  ].join('\n'))
  return {
    root, script: path.join(scriptDir, 'deploy.sh'), mockBin,
    sshLog: path.join(root, 'ssh.log'),
    receivedHostInit: path.join(root, 'received-host-init.sh'),
    configQueryMark: path.join(root, 'compose-queried'),
    bashEnvFile
  }
}

const build = { version: 'v1.6.0', commit: 'abc1234', schemaRevision: 53 }
const readyJobs = { ...build, ready: true, degraded: false, accountHealthReady: true, workerReady: true }

function checkHealthPayloads() {
  const parser = path.join(path.dirname(deployScript), 'release-health.mjs')
  // 模拟按旧版目标复核回滚。不可把运行实例自报的版本当作期望值。
  const rollback = { ...readyJobs, version: 'v1.5.0', commit: 'deadbea' }
  for (const [patch, http, expected] of [
    [{}, 200, /^READY$/u],
    [{ version: 'v1.6.0' }, 200, /^FAIL .*version/u],
    [{ schemaRevision: '53' }, 200, /^FAIL .*schemaRevision/u],
    [{ ready: 'true' }, 200, /^FAIL ready/u],
    [{ ready: undefined }, 200, /^FAIL ready/u],
    [{ degraded: undefined }, 200, /^FAIL degraded/u],
    [{ degraded: 'false' }, 200, /^FAIL degraded/u],
    [{}, 503, /^WAIT .*503/u],
    [{}, 302, /^WAIT .*302/u]
  ]) {
    const input = 'healthy\n' + JSON.stringify({ ...rollback, ...patch }) + '\n\n' + http
    const result = execFileSync(process.execPath, [parser, 'jobs', rollback.version, rollback.commit, '53'], { input, encoding: 'utf8' })
    assert.match(result.trim(), expected)
  }
}

function runDeploy(fixture, overrides = {}, target = 'maintenance') {
  const shellMockBin = process.platform === 'win32'
    ? execFileSync('E:/Git/usr/bin/cygpath.exe', ['-u', fixture.mockBin], { encoding: 'utf8' }).trim()
    : fixture.mockBin
  const env = {
    PATH: `${shellMockBin}:/usr/bin:/bin`,
    SystemRoot: process.env.SystemRoot,
    TEMP: process.env.TEMP,
    TMP: process.env.TMP,
    BASH_ENV: process.platform === 'win32'
      ? execFileSync('E:/Git/usr/bin/cygpath.exe', ['-u', fixture.bashEnvFile], { encoding: 'utf8' }).trim()
      : fixture.bashEnvFile,
    MOCK_SSH_BIN: process.platform === 'win32'
      ? execFileSync('E:/Git/usr/bin/cygpath.exe', ['-u', fixture.mockBin], { encoding: 'utf8' }).trim()
      : fixture.mockBin,
    JUHE_AI_DEPLOY_SERVER: 'test-user@mock-host',
    SSH_LOG: toPosix(fixture.sshLog),
    HOST_INIT_RECEIVED: toPosix(fixture.receivedHostInit),
    CONFIG_QUERY_MARK: toPosix(fixture.configQueryMark),
    CONFIG_DRIFT_COMPOSE: '0',
    CONFIG_DRIFT_MD5: driftMd5,
    NODE_DIR: process.platform === 'win32'
      ? execFileSync('E:/Git/usr/bin/cygpath.exe', ['-u', path.dirname(process.execPath)], { encoding: 'utf8' }).trim()
      : path.dirname(process.execPath),
    DRY_RUN_STATUS: '0',
    MOCK_ELAPSED: '300',
    HEALTH_MARK: toPosix(path.join(fixture.root, 'first-health')),
    HEALTH_BODY: JSON.stringify(readyJobs),
    GATEWAY_BODY: JSON.stringify({ ...build, ready: true }),
    FIRST_BODY: '',
    FIRST_HTTP: '200',
    HEALTH_EXIT: '0',
    CONTAINER_STATUS: 'healthy',
    VERIFY_STATUS: '0',
    ALLOW_CURL: '0',
    CURL_STATUS: '0',
    EXPECTED_MD5: localMd5,
    IMAGE_MD5: matchingImageMd5,
    BUILD_STATUS: '0',
    IMAGE_CHECK_STATUS: '0',
    IMAGE_STATUS: '0',
    ...overrides
  }
  try {
    const stdout = execFileSync(bash, [fixture.script, target], {
      cwd: fixture.root, env, encoding: 'utf8', timeout: 30_000, stdio: 'pipe'
    })
    return { status: 0, stdout, stderr: '' }
  } catch (error) {
    return {
      status: error.status ?? -1,
      stdout: error.stdout?.toString() ?? '',
      stderr: error.stderr?.toString() ?? error.message
    }
  }
}

async function readSshCommands(fixture) {
  return (await readFile(fixture.sshLog, 'utf8')).trim().split('\n')
}

async function assertHostInitExecuted(fixture, result) {
  const commands = await readSshCommands(fixture)
  assert(commands.some((line) => line === 'bash -s'), `deploy.sh 应尝试经 ssh 'bash -s' 执行 host-init.sh：\n${commands.join('\n')}`)
  const received = await readFile(fixture.receivedHostInit, 'utf8')
  assert.match(received, /主机层优化自检/u, 'ssh 桩收到的 stdin 必须是 host-init.sh 内容')
  assert.doesNotMatch(`${result.stdout}\n${result.stderr}`, /No such file or directory/u, 'host-init.sh 缺失会让 deploy.sh 假失败（重定向先于 ssh 失败）')
}

async function assertMaintenanceOnlyCommands(fixture, result) {
  const commands = await readSshCommands(fixture)
  assert(commands.some((line) => line.includes('docker compose build maintenance')))
  assert(commands.some((line) => line === 'cd /opt/juhe-ai && export JUHE_AI_IMAGE_TAG=v1.6.0; docker compose --profile tool run --rm --no-deps --entrypoint md5sum maintenance /usr/local/bin/juhe-ai-go-project'))
  assert(commands.every((line) => !/docker compose up|docker inspect|docker exec|verify-release\.sh|curl|__aisys__\/health|upgrade --dry-run|verify-(account-capability-domain|scheduling-preferences)/u.test(line)), commands.join('\n'))
  await assertHostInitExecuted(fixture, result)
}

// ---------------------------------------------------------------------------
// host-init.sh 直接执行用例的桩命令集：fallocate/mkswap/swapon/sysctl/systemctl/df
// 在 Windows Git Bash 上不存在或行为不确定，一律以临时 PATH 桩虚拟 root 行为。
// stub-bin 之外的 grep/sed/awk/chmod 等走真实 /usr/bin。
// ---------------------------------------------------------------------------
async function makeHostInitFixture(name) {
  const root = path.join(fixtureRoot, `host-init-${name}`)
  const stubBin = path.join(root, 'stub-bin')
  const stateDir = path.join(root, 'state')
  await mkdir(stubBin, { recursive: true })
  await mkdir(stateDir, { recursive: true })
  const paths = {
    root, stubBin, hostInit: hostInitScript,
    swapFile: path.join(stateDir, 'swapfile'),
    fstab: path.join(stateDir, 'fstab'),
    sysctlConf: path.join(stateDir, '99-juhe-ai.conf'),
    sysctlState: path.join(stateDir, 'sysctl-state'),
    swaponState: path.join(stateDir, 'swapon-state'),
    journaldConf: path.join(stateDir, 'journald.conf'),
    dockerDaemonJson: path.join(stateDir, 'docker-daemon.json'),
    timesyncdConf: path.join(stateDir, 'timesyncd.d', '50-juhe-ai.conf'),
    systemctlState: path.join(stateDir, 'systemctl-state')
  }
  await writeFile(paths.fstab, '', { mode: 0o644 })

  const stubs = {
    swapon: [
      '#!/usr/bin/env bash',
      '# `swapon <file>`（激活）记录到状态文件；`swapon --show` 按状态报告是否已启用',
      'if [ "${1:-}" != "--show" ] && [ -n "${MOCK_SWAPON_STATE:-}" ]; then',
      '  printf "%s\\n" "${1:-}" >> "$MOCK_SWAPON_STATE"',
      'fi',
      'if [ "${1:-}" = "--show" ]; then',
      '  if [ -n "${MOCK_SWAP_ACTIVE:-}" ] || { [ -n "${MOCK_SWAPON_STATE:-}" ] && [ -s "$MOCK_SWAPON_STATE" ]; }; then',
      '    printf "%s file 4G 0 0\\n" "${MOCK_SWAP_FILE:-/swapfile}"',
      '  fi',
      'fi',
      'exit 0'
    ].join('\n'),
    fallocate: [
      '#!/usr/bin/env bash', 'set -euo pipefail',
      '# fallocate -l <size> <file>：创建目标文件即可，测试不校验尺寸',
      'target="${3:?}"', ': > "$target"'
    ].join('\n'),
    mkswap: ['#!/usr/bin/env bash', 'exit 0'].join('\n'),
    sysctl: [
      '#!/usr/bin/env bash', 'set -euo pipefail',
      'STATE_FILE="${MOCK_SYSCTL_STATE:?}"', 'touch "$STATE_FILE"',
      'case "${1:-}" in',
      '  -n)',
      '    key="${2:?}"',
      '    value=$(grep -E "^${key}=" "$STATE_FILE" | tail -n 1 | cut -d= -f2- || true)',
      '    [ -n "$value" ] && printf "%s\\n" "$value" || exit 1',
      '    ;;',
      '  -w)',
      '    kv="${2:?}"', '    key="${kv%%=*}"', '    value="${kv#*=}"',
      '    grep -vE "^${key}=" "$STATE_FILE" > "$STATE_FILE.tmp" || true',
      '    printf "%s=%s\\n" "$key" "$value" >> "$STATE_FILE.tmp"',
      '    mv "$STATE_FILE.tmp" "$STATE_FILE"',
      '    ;;',
      '  -p)',
      '    conf="${2:?}"',
      '    while IFS= read -r line; do',
      '      case "$line" in ""|"#"*) continue ;; esac',
      '      key=$(printf "%s" "$line" | sed -E "s/[[:space:]]*=.*$//" | tr -d "[:space:]")',
      '      value=$(printf "%s" "$line" | sed -E "s/^[^=]*=[[:space:]]*//" | tr -d "[:space:]")',
      '      [ -n "$key" ] || continue',
      '      grep -vE "^${key}=" "$STATE_FILE" > "$STATE_FILE.tmp" || true',
      '      printf "%s=%s\\n" "$key" "$value" >> "$STATE_FILE.tmp"',
      '      mv "$STATE_FILE.tmp" "$STATE_FILE"',
      '    done < "$conf"',
      '    ;;',
      '  *) exit 0 ;;',
      'esac'
    ].join('\n'),
    // systemctl 把调用记录到 MOCK_SYSTEMCTL_STATE（若设置），恒成功——用于断言没有自动重启 docker。
    systemctl: [
      '#!/usr/bin/env bash',
      '[ -n "${MOCK_SYSTEMCTL_STATE:-}" ] && printf "%s\\n" "$*" >> "$MOCK_SYSTEMCTL_STATE"',
      'exit 0'
    ].join('\n'),
    // 2026-12-19 新增两项检查的桩：timedatectl 按 MOCK_NTP_SYNCED 报告同步状态，
    // docker ps -q 按 MOCK_DOCKER_CONTAINERS 报告运行中的容器（MOCK_DOCKER_PS_STATUS 控制退出码），dockerd --validate 恒通过。
    timedatectl: [
      '#!/usr/bin/env bash',
      'case "${MOCK_NTP_SYNCED:-yes}" in __none__) exit 0 ;; esac',
      'printf "%s\\n" "${MOCK_NTP_SYNCED:-yes}"',
      'exit 0'
    ].join('\n'),
    // dockerd --validate 按 MOCK_DOCKERD_VALIDATE_STATUS 返回（默认通过）。
    dockerd: [
      '#!/usr/bin/env bash',
      'case "${1:-}" in --validate) exit "${MOCK_DOCKERD_VALIDATE_STATUS:-0}" ;; esac',
      'exit 0'
    ].join('\n'),
    docker: [
      '#!/usr/bin/env bash',
      'printf "%s" "${MOCK_DOCKER_CONTAINERS:-}"',
      'exit "${MOCK_DOCKER_PS_STATUS:-0}"'
    ].join('\n'),
    df: [
      '#!/usr/bin/env bash',
      '# 仿 `df -m /`：第 2 行第 4 列 = 根分区可用 MB',
      'printf "Filesystem 1M-blocks Used Available Capacity Mounted\\nmock 102400 1024 %s 1%% /\\n" "${MOCK_DF_AVAIL_MB:-100000}"'
    ].join('\n')
  }
  for (const [command, contents] of Object.entries(stubs)) {
    const file = path.join(stubBin, command)
    await writeFile(file, contents, { mode: 0o755 })
    await chmod(file, 0o755)
  }
  // MSYS bash 启动时会在传入 PATH 之前插入 /mingw64/bin:/usr/bin 等（df 这类
  // /usr/bin 真身存在的命令会因此绕过桩），与 runDeploy 同法用 BASH_ENV 在
  // 启动后把桩目录重新置顶。
  const bashEnvFile = path.join(root, 'bash-env.sh')
  await writeFile(bashEnvFile, 'export PATH="$MOCK_STUB_BIN:/usr/bin:/bin"\n')
  return { ...paths, bashEnvFile }
}

function runHostInit(fixture, overrides = {}) {
  const shellStubBin = process.platform === 'win32'
    ? execFileSync('E:/Git/usr/bin/cygpath.exe', ['-u', fixture.stubBin], { encoding: 'utf8' }).trim()
    : fixture.stubBin
  const env = {
    PATH: `${shellStubBin}:/usr/bin:/bin`,
    SystemRoot: process.env.SystemRoot,
    TEMP: process.env.TEMP,
    TMP: process.env.TMP,
    BASH_ENV: process.platform === 'win32'
      ? execFileSync('E:/Git/usr/bin/cygpath.exe', ['-u', fixture.bashEnvFile], { encoding: 'utf8' }).trim()
      : fixture.bashEnvFile,
    MOCK_STUB_BIN: shellStubBin,
    JUHE_AI_SWAP_FILE: toPosix(fixture.swapFile),
    JUHE_AI_FSTAB_FILE: toPosix(fixture.fstab),
    JUHE_AI_SYSCTL_CONF: toPosix(fixture.sysctlConf),
    JUHE_AI_JOURNALD_CONF: toPosix(fixture.journaldConf),
    JUHE_AI_DOCKER_DAEMON_JSON: toPosix(fixture.dockerDaemonJson),
    JUHE_AI_TIMESYNCD_CONF: toPosix(fixture.timesyncdConf),
    MOCK_SYSTEMCTL_STATE: toPosix(fixture.systemctlState),
    MOCK_SYSCTL_STATE: toPosix(fixture.sysctlState),
    MOCK_SWAPON_STATE: toPosix(fixture.swaponState),
    MOCK_SWAP_FILE: toPosix(fixture.swapFile),
    ...overrides
  }
  try {
    const stdout = execFileSync(bash, [fixture.hostInit], {
      cwd: fixture.root, env, encoding: 'utf8', timeout: 30_000
    })
    return { status: 0, stdout, stderr: '' }
  } catch (error) {
    return {
      status: error.status ?? -1,
      stdout: error.stdout?.toString() ?? '',
      stderr: error.stderr?.toString() ?? error.message
    }
  }
}

async function assertHostInitSuccess(result, expectedStatus = 0) {
  assert.equal(result.status, expectedStatus, `host-init.sh 退出码 ${result.status}（期望 ${expectedStatus}）\nstdout:\n${result.stdout}\nstderr:\n${result.stderr}`)
}

try {
  // 语法检查对测试实际复制的同一份部署脚本执行，不触发发布步骤。
  execFileSync(bash, ['-n', deployScript], { stdio: 'pipe' })
  execFileSync(bash, ['-n', hostInitScript], { stdio: 'pipe' })
  checkHealthPayloads()

  const success = await makeFixture('success')
  const successResult = runDeploy(success)
  assert.equal(successResult.status, 0, successResult.stderr)
  assert.match(successResult.stdout, /maintenance 镜像更新并校验完成/u)
  await assertMaintenanceOnlyCommands(success, successResult)

  const mismatch = await makeFixture('md5-mismatch')
  const mismatchResult = runDeploy(mismatch, { IMAGE_MD5: mismatchedImageMd5 })
  assert.equal(mismatchResult.status, 1, mismatchResult.stderr)
  assert.match(mismatchResult.stderr, /maintenance 镜像内二进制与本地新编译不一致/u)
  await assertMaintenanceOnlyCommands(mismatch, mismatchResult)

  const imageCommandFailure = await makeFixture('image-command-failure')
  const commandError = 'mock image md5 command exit 47'
  const failedResult = runDeploy(imageCommandFailure, { IMAGE_CHECK_STATUS: '47', IMAGE_CHECK_ERROR: commandError })
  assert.equal(failedResult.status, 47, failedResult.stderr)
  assert.match(failedResult.stderr, new RegExp(commandError, 'u'))
  await assertMaintenanceOnlyCommands(imageCommandFailure, failedResult)

  const imagePipelineFailure = await makeFixture('image-pipeline-failure')
  const pipelineResult = runDeploy(imagePipelineFailure, { IMAGE_STATUS: '48' })
  assert.equal(pipelineResult.status, 48, pipelineResult.stderr)
  await assertMaintenanceOnlyCommands(imagePipelineFailure, pipelineResult)

  const buildFailure = await makeFixture('build-failure')
  const buildResult = runDeploy(buildFailure, { BUILD_STATUS: '49' })
  assert.equal(buildResult.status, 1, buildResult.stderr)
  assert.match(buildResult.stderr, /服务器侧 docker compose build\/up 失败/u)
  const buildCommands = await readSshCommands(buildFailure)
  assert(buildCommands.every((line) => !/docker compose up|docker compose --profile tool run|docker inspect|docker exec|verify-release\.sh|curl|__aisys__\/health/u.test(line)), buildCommands.join('\n'))
  await assertHostInitExecuted(buildFailure, buildResult)

  // jobs 主路径：迁移前置核验通过 + compose.yml 漂移自动同步 + 滚动更新 + 健康闭环。
  const jobsSuccess = await makeFixture('jobs-success')
  const jobsResult = runDeploy(jobsSuccess, {
    ALLOW_CURL: '1', CONFIG_DRIFT_COMPOSE: '1', MOCK_ELAPSED: '10',
    FIRST_BODY: JSON.stringify({ ...readyJobs, ready: false, accountHealthReady: false })
  }, 'jobs')
  assert.equal(jobsResult.status, 0, jobsResult.stderr)
  assert.match(jobsResult.stdout, /发布完成：jobs/u)
  assert.match(jobsResult.stdout, /迁移前置核验（新版 maintenance 镜像 upgrade --dry-run，只读零写入）/u)
  assert.match(jobsResult.stdout, /compose\.yml 漂移/u)
  assert.match(jobsResult.stdout, /配置同步完成并复核一致：compose\.yml/u)
  const jobsCommands = await readSshCommands(jobsSuccess)
  const dryRun = jobsCommands.find(line => line.includes('maintenance upgrade --dry-run'))
  assert.match(dryRun, /^cd \/opt\/juhe-ai && set -a && \. \.\/\.env && set \+a && bash -c 'set -o pipefail; export JUHE_AI_IMAGE_TAG=v1\.6\.0; docker compose --profile tool build maintenance .* && docker compose --profile tool run --rm --no-deps maintenance upgrade --dry-run --dsn "\$JUHE_AI_POSTGRES_URL"'$/u)
  assert(!dryRun.includes('--driver'))
  assert.match(jobsResult.stdout, /accountHealthReady=false[\s\S]*ready=true/u)
  assert.equal(jobsCommands.filter(line => line.includes('3305/health')).length, 2)
  assert(!jobsCommands.some(line => line.includes('3306/health')))
  assert(jobsCommands.some((line) => line === 'tar xzf - -C /opt/juhe-ai'), 'compose.yml 漂移时必须触发配置上传', jobsCommands.join('\n'))
  assert(jobsCommands.some((line) => /docker compose build jobs/u.test(line)), jobsCommands.join('\n'))
  assert(jobsCommands.some((line) => /docker compose up -d jobs/u.test(line)), jobsCommands.join('\n'))
  assert(jobsCommands.some((line) => line.includes('docker inspect') && line.includes('juhe-ai-go-jobs')), jobsCommands.join('\n'))
  await assertHostInitExecuted(jobsSuccess, jobsResult)

  // 首轮 503 的组件诊断与当前服务身份；其他未发布服务不参与本次版本比较。
  const gateway = await makeFixture('gateway')
  const gatewayResult = runDeploy(gateway, {
    ALLOW_CURL: '1', FIRST_HTTP: '503', MOCK_ELAPSED: '10',
    FIRST_BODY: JSON.stringify({ ...build, ready: false, auditLogReady: false })
  }, 'gateway')
  assert.equal(gatewayResult.status, 0, gatewayResult.stderr)
  assert.match(gatewayResult.stdout, /HTTP=503 ready=false auditLogReady=false[\s\S]*ready=true/u)
  assert(!(await readSshCommands(gateway)).some(line => line.includes('3305/health')))

  const all = await makeFixture('all-degraded')
  const allResult = runDeploy(all, {
    ALLOW_CURL: '1',
    HEALTH_BODY: JSON.stringify({ ...readyJobs, degraded: true, degradedReasons: ['account-circuit-recovery disabled: secret-error'] })
  }, 'all')
  assert.equal(allResult.status, 0, allResult.stderr)
  assert.match(allResult.stdout, /gateway healthy[\s\S]*jobs healthy.*ready=true \[WARN\] degraded=true account-circuit-recovery disabled/u)
  assert.doesNotMatch(allResult.stdout + allResult.stderr, /secret-error/u)
  const allCommands = await readSshCommands(all)
  const verified = allCommands.findIndex(line => line.includes('bash verify-release.sh'))
  assert(verified > 0 && allCommands.findIndex(line => line.includes('docker tag ')) > verified)

  for (const [name, overrides, message] of [
    ['pending', { HEALTH_BODY: JSON.stringify({ ...readyJobs, ready: false, workerReady: false }) }, /超时.*workerReady=false/u],
    ['unhealthy', { CONTAINER_STATUS: 'unhealthy' }, /超时.*container=unhealthy/u],
    ['ssh', { HEALTH_EXIT: '255' }, /超时.*exit=255/u],
    ['invalid', { HEALTH_BODY: 'secret-error' }, /JSON 无效/u],
    ['wrong-commit', { HEALTH_BODY: JSON.stringify({ ...readyJobs, commit: 'secret-error' }) }, /身份不符.*commit/u]
  ]) {
    const fixture = await makeFixture(name)
    const result = runDeploy(fixture, overrides, 'jobs')
    assert.equal(result.status, 1, result.stderr)
    assert.match(result.stderr, message)
    assert.match(result.stderr, /latest 尚未推进/u)
    assert.doesNotMatch(result.stdout + result.stderr, /secret-error|发布完成/u)
    assert(!(await readSshCommands(fixture)).some(line => /docker tag |verify-release\.sh/u.test(line)))
  }

  // 升级已落库时，旧写者可能不兼容。先推进别名，拉起后仍须核验两侧。
  const upgrade = await makeFixture('upgrade')
  const upgradeResult = runDeploy(upgrade, { HEALTH_BODY: JSON.stringify({ ...readyJobs, schemaRevision: 52 }) }, 'upgrade')
  assert.equal(upgradeResult.status, 1, upgradeResult.stderr)
  assert.match(upgradeResult.stderr, /jobs .*schemaRevision[\s\S]*latest 已提前推进.*禁止直接拉起旧写者/u)
  const upgraded = await readSshCommands(upgrade)
  const alias = upgraded.findIndex(line => line.includes('docker tag '))
  assert(alias > 0 && alias < upgraded.findIndex(line => line.includes('docker compose up -d gateway jobs')))
  assert(upgraded.some(line => line.includes('3306/health')))
  assert(upgraded.some(line => line.includes('3305/health')))
  assert(!upgraded.some(line => /verify-release\.sh|upgrade --dry-run/u.test(line)))

  // 现行迁移门禁统一由新镜像 dry-run 判断，blocked 与执行错误均不得进入应用 build/up。
  for (const status of ['3', '1']) {
    const fixture = await makeFixture('dry-run-' + status)
    const result = runDeploy(fixture, { DRY_RUN_STATUS: status }, 'jobs')
    assert.equal(result.status, 1, result.stderr)
    assert.match(result.stderr, /upgrade --dry-run 未就绪[\s\S]*deploy\.sh upgrade/u)
    const commands = await readSshCommands(fixture)
    assert(commands.includes(dryRun))
    assert(commands.every(line => !/docker compose build|docker compose up|docker inspect/u.test(line)))
  }

  // ---- host-init.sh 直接执行（PATH 桩虚拟 root）----
  // 1) 首次创建成功：swap 创建/激活/fstab 持久化、sysctl 写入并应用，全部收敛 exit 0。
  const firstCreate = await makeHostInitFixture('first-create')
  const firstCreateResult = runHostInit(firstCreate)
  await assertHostInitSuccess(firstCreateResult)
  assert.match(firstCreateResult.stdout, /\[FIX\] 创建 4G swapfile/u)
  assert.match(firstCreateResult.stdout, /创建并激活/u)
  assert.match(firstCreateResult.stdout, /\[FIX\] fstab 补写/u)
  assert.match(firstCreateResult.stdout, /\[OK\] 主机层优化全部收敛/u)
  const fstabAfterCreate = await readFile(firstCreate.fstab, 'utf8')
  assert(fstabAfterCreate.includes(`${toPosix(firstCreate.swapFile)} none swap sw 0 0`), fstabAfterCreate)
  const confAfterCreate = await readFile(firstCreate.sysctlConf, 'utf8')
  for (const expected of ['vm.overcommit_memory = 1', 'vm.swappiness = 10', 'vm.min_free_kbytes = 262144', 'vm.watermark_scale_factor = 125']) {
    assert(confAfterCreate.includes(expected), confAfterCreate)
  }
  const stateAfterCreate = await readFile(firstCreate.sysctlState, 'utf8')
  for (const expected of ['vm.overcommit_memory=1', 'vm.swappiness=10', 'vm.min_free_kbytes=262144', 'vm.watermark_scale_factor=125']) {
    assert(stateAfterCreate.includes(expected), stateAfterCreate)
  }
  const secondRunResult = runHostInit(firstCreate)
  await assertHostInitSuccess(secondRunResult)
  assert.match(secondRunResult.stdout, /\[SKIP\] fstab 已有/u)
  assert.match(secondRunResult.stdout, /配置与运行值一致/u)
  assert.doesNotMatch(secondRunResult.stdout, /\[FIX\]/u)

  // 2) swap 已启用但 fstab 缺条目：只补写 fstab，不得误报激活失败，exit 0。
  const swapActiveNoFstab = await makeHostInitFixture('swap-active-no-fstab')
  await writeFile(swapActiveNoFstab.fstab, '/dev/mockdisk none ext4 defaults 0 1\n')
  const swapActiveResult = runHostInit(swapActiveNoFstab, { MOCK_SWAP_ACTIVE: '1' })
  await assertHostInitSuccess(swapActiveResult)
  assert.match(swapActiveResult.stdout, /\[SKIP\] swap 已启用/u)
  assert.match(swapActiveResult.stdout, /\[FIX\] fstab 补写/u)
  assert.doesNotMatch(swapActiveResult.stdout, /swap 激活失败|swap 创建\/启用失败/u)
  const fstabAfterBackfill = await readFile(swapActiveNoFstab.fstab, 'utf8')
  assert(fstabAfterBackfill.includes(`${toPosix(swapActiveNoFstab.swapFile)} none swap sw 0 0`), fstabAfterBackfill)

  // 2b) swap 由其他来源启用（分区/其他文件）：不写 fstab（避免悬空挂载项），exit 0。
  const otherSourceSwap = await makeHostInitFixture('other-source-swap')
  const otherSourceResult = runHostInit(otherSourceSwap, { MOCK_SWAP_ACTIVE: '1', MOCK_SWAP_FILE: '/dev/mockswap' })
  await assertHostInitSuccess(otherSourceResult)
  assert.match(otherSourceResult.stdout, /\[SKIP\] swap 已由其他来源启用/u)
  assert.doesNotMatch(otherSourceResult.stdout, /\[FIX\] fstab 补写/u)
  const fstabOtherSource = await readFile(otherSourceSwap.fstab, 'utf8')
  assert(!fstabOtherSource.includes('swap'), fstabOtherSource)

  // 2c) fstab 只有注释掉的旧 swap 条目：不算已持久化，仍须补写。
  const commentedFstab = await makeHostInitFixture('commented-fstab')
  await writeFile(commentedFstab.fstab, `# ${toPosix(commentedFstab.swapFile)} none swap sw 0 0\n`)
  const commentedResult = runHostInit(commentedFstab, { MOCK_SWAP_ACTIVE: '1' })
  await assertHostInitSuccess(commentedResult)
  assert.match(commentedResult.stdout, /\[FIX\] fstab 补写/u)

  // 2d) 仅有 /swapfile-extra 时，不得把路径前缀当作 /swapfile 条目。
  const prefixCollisionFstab = await makeHostInitFixture('fstab-prefix-collision')
  await writeFile(prefixCollisionFstab.fstab, '/swapfile-extra none swap sw 0 0\n')
  const prefixCollisionResult = runHostInit(prefixCollisionFstab, { MOCK_SWAP_ACTIVE: '1' })
  await assertHostInitSuccess(prefixCollisionResult)
  assert.match(prefixCollisionResult.stdout, /\[FIX\] fstab 补写/u)
  const prefixCollisionAfter = await readFile(prefixCollisionFstab.fstab, 'utf8')
  assert(prefixCollisionAfter.includes('/swapfile none swap sw 0 0'), prefixCollisionAfter)

  // 3) sysctl 值漂移（配置文件与运行值都是 60）：重写配置 + 重新应用后收敛，exit 0。
  const sysctlDrift = await makeHostInitFixture('sysctl-drift')
  await writeFile(sysctlDrift.fstab, `${toPosix(sysctlDrift.swapFile)} none swap sw 0 0\n`)
  await writeFile(sysctlDrift.sysctlConf, 'vm.overcommit_memory = 1\nvm.swappiness = 60\n')
  await writeFile(sysctlDrift.sysctlState, 'vm.overcommit_memory=1\nvm.swappiness=60\n')
  const driftResult = runHostInit(sysctlDrift, { MOCK_SWAP_ACTIVE: '1' })
  await assertHostInitSuccess(driftResult)
  assert.match(driftResult.stdout, /vm\.swappiness 配置已更新为 10/u)
  assert.match(driftResult.stdout, /vm\.swappiness 运行值 60 -> 10 已应用并复核/u)
  const confAfterDrift = await readFile(sysctlDrift.sysctlConf, 'utf8')
  assert(confAfterDrift.includes('vm.swappiness = 10'), confAfterDrift)
  assert(!confAfterDrift.includes('vm.swappiness = 60'), confAfterDrift)
  const stateAfterDrift = await readFile(sysctlDrift.sysctlState, 'utf8')
  assert(stateAfterDrift.includes('vm.swappiness=10'), stateAfterDrift)

  // 4) 磁盘不足：跳过 swap 创建并 FAIL，退出码非 0。
  const diskShortage = await makeHostInitFixture('disk-shortage')
  const diskShortageResult = runHostInit(diskShortage, { MOCK_DF_AVAIL_MB: '900' })
  assert.notEqual(diskShortageResult.status, 0, `磁盘不足必须以非零退出\nstdout:\n${diskShortageResult.stdout}`)
  assert.match(diskShortageResult.stdout, /根分区仅剩 900MB/u)
  assert.match(diskShortageResult.stdout, /存在未收敛项/u)

  // 5) Docker 容器日志轮转：daemon.json 缺失且无运行中容器 → 写入 20m×3 并重启 dockerd，exit 0。
  const dockerLogRotate = await makeHostInitFixture('docker-log-rotate')
  const dockerLogRotateResult = runHostInit(dockerLogRotate)
  await assertHostInitSuccess(dockerLogRotateResult)
  assert.match(dockerLogRotateResult.stdout, /\[FIX\] 已写入容器日志轮转/u)
  assert.match(dockerLogRotateResult.stdout, /重启 dockerd 生效/u)
  const daemonJsonAfterRotate = await readFile(dockerLogRotate.dockerDaemonJson, 'utf8')
  assert(daemonJsonAfterRotate.includes('"max-size": "20m"') && daemonJsonAfterRotate.includes('"max-file": "3"'), daemonJsonAfterRotate)

  // 5b) 已有容器在跑：写入但不重启 dockerd，计未收敛，exit 非 0。
  const dockerLogRotateBusy = await makeHostInitFixture('docker-log-rotate-busy')
  const dockerLogRotateBusyResult = runHostInit(dockerLogRotateBusy, { MOCK_DOCKER_CONTAINERS: 'abc123\n' })
  assert.notEqual(dockerLogRotateBusyResult.status, 0, `有运行中容器时不得自动重启 dockerd，且须计未收敛\nstdout:\n${dockerLogRotateBusyResult.stdout}`)
  assert.match(dockerLogRotateBusyResult.stdout, /未重启 dockerd，配置尚未生效/u)
  const systemctlCallsBusy = await readFile(dockerLogRotateBusy.systemctlState, 'utf8')
  assert(!systemctlCallsBusy.includes('restart docker'), `有运行中容器时不得调用 systemctl restart docker：\n${systemctlCallsBusy}`)

  // 5g) docker ps 失败（守护进程不可达）：状态未知，不得重启 dockerd，exit 非 0。
  const dockerPsBroken = await makeHostInitFixture('docker-ps-broken')
  const dockerPsBrokenResult = runHostInit(dockerPsBroken, { MOCK_DOCKER_PS_STATUS: '1' })
  assert.notEqual(dockerPsBrokenResult.status, 0, `docker ps 失败时须计未收敛
stdout:
${dockerPsBrokenResult.stdout}`)
  assert.match(dockerPsBrokenResult.stdout, /docker ps 失败、无法确认是否有运行中容器：未重启 dockerd/u)
  const systemctlCallsPsBroken = await readFile(dockerPsBroken.systemctlState, 'utf8').catch(() => '')
  assert(!systemctlCallsPsBroken.includes('restart docker'), `docker ps 失败时不得调用 systemctl restart docker：
${systemctlCallsPsBroken}`)

  // 5c) daemon.json 已存在但缺轮转项：只告警不改写，exit 非 0。
  const daemonNoRotate = await makeHostInitFixture('daemon-no-rotate')
  await writeFile(daemonNoRotate.dockerDaemonJson, '{ "registry-mirrors": ["https://mirror.example"] }\n')
  const daemonNoRotateResult = runHostInit(daemonNoRotate)
  assert.notEqual(daemonNoRotateResult.status, 0, `缺轮转项须计未收敛\nstdout:\n${daemonNoRotateResult.stdout}`)
  assert.match(daemonNoRotateResult.stdout, /缺少 log-opts 轮转项/u)
  const daemonJsonNoRotate = await readFile(daemonNoRotate.dockerDaemonJson, 'utf8')
  assert(daemonJsonNoRotate.includes('registry-mirrors') && !daemonJsonNoRotate.includes('max-size'), daemonJsonNoRotate)

  // 5d) 已配置轮转：SKIP，exit 0。
  const daemonRotated = await makeHostInitFixture('daemon-rotated')
  await writeFile(daemonRotated.dockerDaemonJson, '{ "log-opts": { "max-size": "20m", "max-file": "3" } }\n')
  const daemonRotatedResult = runHostInit(daemonRotated)
  await assertHostInitSuccess(daemonRotatedResult)
  assert.match(daemonRotatedResult.stdout, /\[SKIP\] Docker 容器日志轮转已配置/u)

  // 5e) Docker 已安装但 /etc/docker 目录不存在：创建目录并写入，exit 0（不得静默跳过）。
  const dockerDirMissing = await makeHostInitFixture('docker-dir-missing')
  const daemonJsonInMissingDir = path.join(dockerDirMissing.root, 'state', 'no-such-dir', 'daemon.json')
  const dockerDirMissingResult = runHostInit(dockerDirMissing, { JUHE_AI_DOCKER_DAEMON_JSON: toPosix(daemonJsonInMissingDir) })
  await assertHostInitSuccess(dockerDirMissingResult)
  assert.match(dockerDirMissingResult.stdout, /\[FIX\] 已写入容器日志轮转/u)
  assert.doesNotMatch(dockerDirMissingResult.stdout, /跳过容器日志轮转检查/u)
  const daemonJsonInMissingDirAfter = await readFile(daemonJsonInMissingDir, 'utf8')
  assert(daemonJsonInMissingDirAfter.includes('"max-size": "20m"'), daemonJsonInMissingDirAfter)

  // 5f) 写入后 dockerd --validate 不通过：撤回刚写入的文件并计未收敛，exit 非 0。
  const daemonValidateFail = await makeHostInitFixture('daemon-validate-fail')
  const daemonValidateFailResult = runHostInit(daemonValidateFail, { MOCK_DOCKERD_VALIDATE_STATUS: '1' })
  assert.notEqual(daemonValidateFailResult.status, 0, `validate 失败须计未收敛\nstdout:\n${daemonValidateFailResult.stdout}`)
  assert.match(daemonValidateFailResult.stdout, /未通过 dockerd --validate，已撤回/u)
  await assert.rejects(readFile(daemonValidateFail.dockerDaemonJson, 'utf8'), 'validate 失败后不得残留刚写入的 daemon.json')

  // 6) 时钟未同步：写入国内 NTP drop-in 并告警，exit 非 0；重复运行不重复写；同步后 SKIP、exit 0。
  const clockUnsynced = await makeHostInitFixture('clock-unsynced')
  const clockUnsyncedResult = runHostInit(clockUnsynced, { MOCK_NTP_SYNCED: 'no' })
  assert.notEqual(clockUnsyncedResult.status, 0, `时钟未同步须计未收敛\nstdout:\n${clockUnsyncedResult.stdout}`)
  assert.match(clockUnsyncedResult.stdout, /\[FIX\] 已写入 NTP 服务器配置/u)
  assert.match(clockUnsyncedResult.stdout, /系统时钟未同步/u)
  const timesyncdAfterWrite = await readFile(clockUnsynced.timesyncdConf, 'utf8')
  assert(timesyncdAfterWrite.includes('[Time]') && timesyncdAfterWrite.includes('NTP=ntp.aliyun.com ntp.tencent.com'), timesyncdAfterWrite)
  const clockUnsyncedAgain = runHostInit(clockUnsynced, { MOCK_NTP_SYNCED: 'no' })
  assert.notEqual(clockUnsyncedAgain.status, 0, '未重启 timesyncd 前时钟仍未同步，须继续计未收敛')
  assert.match(clockUnsyncedAgain.stdout, /\[SKIP\] NTP 服务器配置已存在/u)
  assert.doesNotMatch(clockUnsyncedAgain.stdout, /\[FIX\] 已写入 NTP/u)
  const clockSyncedResult = runHostInit(clockUnsynced, { MOCK_NTP_SYNCED: 'yes' })
  await assertHostInitSuccess(clockSyncedResult)
  assert.match(clockSyncedResult.stdout, /\[SKIP\] 系统时钟已同步/u)

  // 6b) 读不到同步状态（timedatectl 无输出）：告警并计未收敛，不得当成「未同步」去写配置。
  const clockUnknown = await makeHostInitFixture('clock-unknown')
  const clockUnknownResult = runHostInit(clockUnknown, { MOCK_NTP_SYNCED: '__none__' })
  assert.notEqual(clockUnknownResult.status, 0, '读不到同步状态须计未收敛')
  assert.match(clockUnknownResult.stdout, /无法读取时钟同步状态/u)
  assert.doesNotMatch(clockUnknownResult.stdout, /已写入 NTP 服务器配置/u)
  await assert.rejects(readFile(clockUnknown.timesyncdConf, 'utf8'), '状态未知时不得写 drop-in')

  process.stdout.write('deploy mock regression passed (maintenance, dry-run, gateway, jobs, all, upgrade, rollback identity, readiness and host-init).\n')
} finally {
  const resolvedFixture = path.resolve(fixtureRoot)
  assert(path.isAbsolute(resolvedFixture), '临时 fixture 必须使用绝对路径清理')
  assert(resolvedFixture.startsWith(path.resolve(os.tmpdir()) + path.sep), '拒绝清理临时目录之外的路径')
  await rm(resolvedFixture, { force: true, recursive: true })
}
