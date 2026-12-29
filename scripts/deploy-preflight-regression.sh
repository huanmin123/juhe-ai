#!/usr/bin/env bash
# P0-03：release-preflight.sh 的隔离回归。
# 只使用临时目录和命令桩，不连接服务器，不触碰仓库或生产配置。
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
PREFLIGHT="$SCRIPT_DIR/../docker/single-server/release-preflight.sh"
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
SERVER_DIR="$WORK/opt/juhe-ai"
BIN="$WORK/bin"
mkdir -p "$SERVER_DIR/backup" "$BIN"

cat > "$BIN/docker" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
echo "docker $*" >> "${PREFLIGHT_LOG:?}"
case "${1:-}" in
  info)
    printf '27.3.1\n'
    ;;
  compose)
    case "${2:-}" in
      version) printf '2.29.7\n' ;;
      config) if [ "${PREFLIGHT_FAIL_COMPOSE:-0}" = 1 ]; then exit 1; fi ;;
      *) exit 0 ;;
    esac
    ;;
  exec)
    if [[ "$*" == *pg_ls_waldir* ]]; then
      printf '%s\n' "${PREFLIGHT_WAL_INFO:-100|2GB|on}"
    else
      printf '%s\n' "${PREFLIGHT_SCHEMA_REVISION:-53}"
    fi
    ;;
  *) exit 1 ;;
esac
STUB
chmod +x "$BIN/docker"

cat > "$BIN/df" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf 'Filesystem 1024-blocks Used Available Capacity Mounted\n'
printf 'mock 10000000 1 %s 1%% /\n' "${PREFLIGHT_DISK_MB:-9000}"
STUB
chmod +x "$BIN/df"

cat > "$BIN/free" <<'STUB'
#!/usr/bin/env bash
printf '              total used free shared buff/cache available\n'
printf 'Mem: 8192 100 4096 0 100 7792000\n'
STUB
chmod +x "$BIN/free"

export PATH="$BIN:/usr/bin:/bin"
export PREFLIGHT_LOG="$WORK/preflight.log"

run() {
  local output status
  set +e
  output=$(bash "$PREFLIGHT" "$SERVER_DIR" all 53 0 2>&1)
  status=$?
  set -e
  printf '%s\n' "$output"
  return "$status"
}

PASS_OUTPUT=$(run)
printf '%s\n' "$PASS_OUTPUT" | grep -q '"check":"release","status":"pass"'
printf '%s\n' "$PASS_OUTPUT" | grep -q '"check":"wal","status":"pass"'
printf '%s\n' "$PASS_OUTPUT" | grep -q '"check":"schema","status":"pass"'

PREFLIGHT_FAIL_COMPOSE=1
export PREFLIGHT_FAIL_COMPOSE
if run >/dev/null; then
  echo '[FAIL] compose 配置失败时 preflight 不应通过' >&2
  exit 1
fi
unset PREFLIGHT_FAIL_COMPOSE

PREFLIGHT_WAL_INFO='1900000000|2GB|on'
export PREFLIGHT_WAL_INFO
if run >/dev/null; then
  echo '[FAIL] WAL 达到 80% 时 preflight 不应通过' >&2
  exit 1
fi
unset PREFLIGHT_WAL_INFO

PREFLIGHT_DISK_MB=1024
export PREFLIGHT_DISK_MB
if run >/dev/null; then
  echo '[FAIL] 磁盘不足时 preflight 不应通过' >&2
  exit 1
fi

if grep -Eq 'docker .* (build|stop|up|run)' "$PREFLIGHT_LOG"; then
  echo '[FAIL] 只读 preflight 不得调用 build/stop/up/run' >&2
  cat "$PREFLIGHT_LOG" >&2
  exit 1
fi

echo 'deploy preflight regression passed: Bash/Docker/Compose/memory/disk/WAL/backup/schema gates and no-side-effect failures'
