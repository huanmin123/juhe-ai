#!/usr/bin/env bash
# 发布前远端只读预检。
#
# 参数：release-preflight.sh <server_dir> <target> <expected_revision> <full_backup_required>
# 输出：NDJSON。最后一行 check=release，status=pass|fail。
# 本脚本不得创建文件、停止服务、重启容器或执行 maintenance 写操作。
set -u
set -o pipefail

SERVER_DIR=${1:-/opt/juhe-ai}
TARGET=${2:-all}
EXPECTED_REVISION=${3:-}
FULL_BACKUP_REQUIRED=${4:-0}
FAILURES=0

sanitize_detail() {
  printf '%s' "${1:-}" | tr '\r\n"' '   ' | cut -c1-240
}

emit() {
  local check=$1 status=$2 detail=${3:-}
  printf '{"check":"%s","status":"%s","detail":"%s"}\n' \
    "$check" "$status" "$(sanitize_detail "$detail")"
}

pass() { emit "$1" pass "${2:-}"; }
fail() { emit "$1" fail "${2:-}"; FAILURES=$((FAILURES + 1)); }

size_to_bytes() {
  local value=${1:-} number suffix
  number=${value%[KMGTP]B}
  suffix=${value#"$number"}
  case "$suffix" in
    B|'') printf '%s\n' "$number" ;;
    KB|K) printf '%s\n' $((number * 1024)) ;;
    MB|M) printf '%s\n' $((number * 1024 * 1024)) ;;
    GB|G) printf '%s\n' $((number * 1024 * 1024 * 1024)) ;;
    TB|T) printf '%s\n' $((number * 1024 * 1024 * 1024 * 1024)) ;;
    *) return 1 ;;
  esac
}

# 1. 远端 shell
if [ -n "${BASH_VERSION:-}" ] && [ "${BASH_VERSINFO[0]:-0}" -ge 4 ]; then
  pass shell "GNU Bash ${BASH_VERSION}"
else
  fail shell "需要 GNU Bash 4+，当前=${BASH_VERSION:-unknown}"
fi

# 2. Docker daemon
if command -v docker >/dev/null 2>&1 && docker info --format '{{.ServerVersion}}' >/dev/null 2>&1; then
  docker_version=$(docker info --format '{{.ServerVersion}}' 2>/dev/null || printf 'unknown')
  pass docker "server=$docker_version"
else
  fail docker 'Docker daemon 不可访问'
fi

# 3. Compose 和插值
if docker compose version >/dev/null 2>&1; then
  if (cd "$SERVER_DIR" && docker compose config -q >/dev/null 2>&1); then
    compose_version=$(docker compose version --short 2>/dev/null || printf 'unknown')
    pass compose "version=$compose_version"
  else
    fail compose 'docker compose config -q 失败'
  fi
else
  fail compose 'docker compose 不可用'
fi

# 4. 可用内存。单机部署至少保留 1.5 GiB 页缓存余量。
mem_kib=$(awk '/^MemAvailable:/ {print $2; exit}' /proc/meminfo 2>/dev/null || true)
if [ -z "${mem_kib:-}" ] && command -v free >/dev/null 2>&1; then
  mem_kib=$(free -k 2>/dev/null | awk '/^Mem:/ {print $7; exit}' || true)
fi
if [ "${mem_kib:-}" ] && [ "$mem_kib" -ge 1572864 ]; then
  pass memory "MemAvailable=$((mem_kib / 1024))MiB"
else
  fail memory "MemAvailable=${mem_kib:-unknown}KiB，小于 1536MiB"
fi

# 5. 发布目录所在文件系统空间
disk_mb=$(df -Pm "$SERVER_DIR" 2>/dev/null | awk 'NR==2 {print $4}')
if [ "${disk_mb:-}" ] && [ "$disk_mb" -ge 2048 ]; then
  pass disk "available=${disk_mb}MB"
else
  fail disk "可用空间=${disk_mb:-unknown}MB，小于 2048MB"
fi

# 6. WAL 只读检查。maintenance 只发布一次性镜像，不依赖运行中的 PG。
if [ "$TARGET" = maintenance ]; then
  emit wal skip 'maintenance-only 不触碰运行中的数据库'
else
  wal_info=$(docker exec juhe-ai-postgres psql -U juhe_ai -d juhe_ai -Atc \
    "select coalesce(sum(size),0)::bigint || '|' || current_setting('max_wal_size') || '|' || current_setting('wal_compression') from pg_ls_waldir();" \
    2>/dev/null | tr -d '\r' | head -n 1 || true)
  wal_bytes=${wal_info%%|*}
  wal_rest=${wal_info#*|}
  wal_limit=${wal_rest%%|*}
  wal_compression=${wal_rest#*|}
  wal_limit_bytes=$(size_to_bytes "$wal_limit" 2>/dev/null || true)
  if [ "${wal_bytes:-}" ] && [ "${wal_bytes//[0-9]/}" = '' ] &&
     [ "${wal_limit_bytes:-}" ] && [ "$wal_limit_bytes" -gt 0 ] &&
     [ "$wal_bytes" -lt $((wal_limit_bytes * 80 / 100)) ]; then
    pass wal "usage=${wal_bytes}B limit=$wal_limit compression=${wal_compression:-unknown}"
  else
    fail wal "WAL 查询失败或使用量达到上限 80%，raw=${wal_info:-empty}"
  fi
fi

# 7. 备份目录。真正的 dump 可读性仍由停写后的现有 backup gate 再次校验。
if [ -d "$SERVER_DIR/backup" ] && [ -w "$SERVER_DIR/backup" ]; then
  if [ "$FULL_BACKUP_REQUIRED" = 1 ]; then
    latest_backup=$(find "$SERVER_DIR/backup" -maxdepth 1 -type f -name 'juhe_ai-pre-upgrade-*.dump' -printf '%T@ %s %p\n' 2>/dev/null | sort -nr | head -n 1 || true)
    if [ -n "$latest_backup" ]; then
      pass backup "full-backup candidate present; restore readability checked after stop-write"
    else
      fail backup '显式全量备份旁路未发现 juhe_ai-pre-upgrade-*.dump'
    fi
  else
    pass backup 'backup/ 存在且可写，升级后按定向备份策略核验'
  fi
else
  fail backup 'backup/ 不存在或不可写'
fi

# 8. schema revision 可读性。具体兼容关系继续由 maintenance dry-run 决定。
if [ "$TARGET" = maintenance ]; then
  emit schema skip 'maintenance-only 不启动常驻服务'
else
  schema_revision=$(docker exec juhe-ai-postgres psql -U juhe_ai -d juhe_ai -Atc \
    "select greatest(coalesce((select schema_revision from juhe_business.schema_state where id = 1),0), coalesce((select max(revision) from juhe_business.schema_migrations where status = 'applied'),0));" \
    2>/dev/null | tr -d '[:space:]' || true)
  if [ "${schema_revision:-}" ] && [ "${schema_revision//[0-9]/}" = '' ]; then
    if [ -n "$EXPECTED_REVISION" ]; then
      pass schema "current=$schema_revision expected=$EXPECTED_REVISION"
    else
      pass schema "current=$schema_revision"
    fi
  else
    fail schema '无法读取非负整数 schema revision'
  fi
fi

if [ "$FAILURES" -eq 0 ]; then
  emit release pass "target=$TARGET"
  exit 0
fi
emit release fail "target=$TARGET failures=$FAILURES"
exit 1
