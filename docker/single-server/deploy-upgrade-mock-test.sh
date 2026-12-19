#!/usr/bin/env bash
# T184 干跑回归：验证 deploy.sh upgrade 模式远端命令串——
#   1. UPGRADE_CMD 带 cd $SERVER_DIR（2026-11-08 生产实录：缺 cd 致 ./.env 不存在）；
#   2. STOP_CMD 的 pipefail 三态（stop 失败不被 tail 吞掉）；
#   3. BACKUP_VERIFY_CMD 非交互全量备份旁路的引号链与三态行为（无 dump 失败 /
#      新 dump 通过 / pg_restore 失败中止）；
#   4. TARGETED_BACKUP_CMD 定向最小备份（2026-12-07 备份策略：默认只备份待销毁
#      目标，零现存目标零备份放行；to_regclass 过滤 / pg_dump -Fc -t / pg_restore
#      -l 核验 / 失败中止）。
# 不连真实服务器：CMD 定义用 sed 从 deploy.sh 同源抽取（防复制漂移），
# ssh/docker 为 stub，直接以本地 bash -c 模拟远端 `bash -c '...'` 单引号包裹
# 形态执行，专门覆盖「内嵌双引号/$()/无单引号」的展开链。
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
DEPLOY_SH="$SCRIPT_DIR/deploy.sh"
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

# ---------- 同源抽取 CMD 定义（去前导缩进，SERVER_DIR/BUILD_VERSION 本地预置） ----------
SERVER_DIR="$WORK/opt/juhe-ai"
BUILD_VERSION=mock-upgrade-version
eval "$(sed -n '/^REMOTE_COMPOSE_ENV=/p' "$DEPLOY_SH")"
[ -n "${REMOTE_COMPOSE_ENV:-}" ] || { echo "[FAIL] 未抽到镜像版本前缀"; exit 1; }
export DEPLOY_MOCK_VERSION="$BUILD_VERSION"
export DEPLOY_MOCK_CONTAINER="$WORK/container"
mkdir -p "$DEPLOY_MOCK_CONTAINER/tmp"
eval "$(sed -n 's/^ *BACKUP_VERIFY_CMD="/BACKUP_VERIFY_CMD="/p' "$DEPLOY_SH")"
eval "$(sed -n 's/^ *STOP_CMD="/STOP_CMD="/p' "$DEPLOY_SH")"
eval "$(sed -n 's/^ *TARGETED_BACKUP_CMD="/TARGETED_BACKUP_CMD="/p' "$DEPLOY_SH")"
# deploy.sh 在 upgrade 命令后按需追加 --manifest-in（CONNECTOR_MANIFEST_NAME 非空）；
# 本回归只验证基础命令串的 cd/引号链，取第一处定义并预置空 manifest。
CONNECTOR_MANIFEST_NAME=""
eval "$(sed -n 's/^ *UPGRADE_CMD="/UPGRADE_CMD="/p' "$DEPLOY_SH" | head -n 1)"
[ -n "${BACKUP_VERIFY_CMD:-}" ] || { echo "[FAIL] 未从 deploy.sh 抽到 BACKUP_VERIFY_CMD"; exit 1; }
[ -n "${STOP_CMD:-}" ] || { echo "[FAIL] 未从 deploy.sh 抽到 STOP_CMD"; exit 1; }
[ -n "${TARGETED_BACKUP_CMD:-}" ] || { echo "[FAIL] 未从 deploy.sh 抽到 TARGETED_BACKUP_CMD"; exit 1; }
[ -n "${UPGRADE_CMD:-}" ] || { echo "[FAIL] 未从 deploy.sh 抽到 UPGRADE_CMD"; exit 1; }
# 单引号红线：远端命令串经 bash -c '<单引号包裹>' 执行，含单引号即断链。
for name in BACKUP_VERIFY_CMD STOP_CMD TARGETED_BACKUP_CMD UPGRADE_CMD; do
  val="$(eval "printf '%s' \"\$$name\"")"
  case "$val" in
    *"'"*) echo "[FAIL] $name 含单引号（远端 bash -c '<…>' 包裹会断裂）"; exit 1 ;;
  esac
done

# ---------- stub 环境 ----------
mkdir -p "$WORK/bin" "$SERVER_DIR/backup" "$SERVER_DIR/opt"
printf 'JUHE_AI_POSTGRES_URL=postgres://fake\nJUHE_AI_SECRET=fake-secret\n' > "$SERVER_DIR/.env"
cat > "$WORK/bin/docker" << 'STUB'
#!/usr/bin/env bash
# stub 参数：$1=子命令（cp/exec/compose），$2 起为参数（bash 不把脚本名计入 $1）
LOG=${DEPLOY_MOCK_LOG:?}
echo "docker $*" >> "$LOG"
case "$1" in
  cp)
    src="$2"; dst="$3"
    # 容器 cp 语义：dst 形如 container:/path，stub 剥掉前缀落到本地路径
    dst="${dst#*:}"
    cp "$src" "$DEPLOY_MOCK_CONTAINER$dst" && exit 0
    exit 1 ;;
  exec)
    # 形态：exec juhe-ai-postgres psql|pg_dump|pg_restore|rm ...
    sub="$3"
    case "$sub" in
      psql)
        # 存在性过滤已随 2026-12-07 备份策略移入 maintenance
        # print-destructive-targets --dsn（Go 侧参数化 to_regclass），定向链不再
        # 直连 psql；保留分支仅为兜底日志。
        echo "mock: unexpected psql call" >&2
        exit 9 ;;
      pg_dump)
        # DEPLOY_MOCK_FAIL_PG_DUMP=1 模拟 pg_dump 失败；否则按
        # DEPLOY_MOCK_DUMP_MAGIC（默认 PGDMP）输出 fake dump 到 stdout。
        if [ "${DEPLOY_MOCK_FAIL_PG_DUMP:-0}" = "1" ]; then
          echo "mock: pg_dump failed" >&2
          exit 1
        fi
        printf '%s fake toc bytes for targeted verify 0123456789abcdef\n' "${DEPLOY_MOCK_DUMP_MAGIC:-PGDMP}"
        exit 0 ;;
      pg_restore)
        f=""
        for a in "$@"; do case "$a" in /tmp/*) f="$a";; esac; done
        f="$DEPLOY_MOCK_CONTAINER$f"
        [ -s "$f" ] || exit 4
        head -c 5 "$f" | grep -q "PGDMP" || exit 5
        exit 0 ;;
      rm)
        f=""
        for a in "$@"; do case "$a" in /tmp/*) f="$a";; esac; done
        rm -f "$DEPLOY_MOCK_CONTAINER$f"; exit 0 ;;
    esac
    exit 0 ;;
  compose)
    # 子命令按参数扫描取（deploy.sh 实际形态是 compose --profile tool run …，
    # $2 是 --profile，不能按位置判断）。
    mode=""
    for a in "$@"; do case "$a" in run|stop) mode="$a";; esac; done
    if [ "${DEPLOY_MOCK_FAIL_STOP:-0}" = "1" ] && [ "$mode" = "stop" ]; then
      echo "mock: compose stop failed" >&2
      exit 1
    fi
    if [ "$mode" = "run" ]; then
      [ "${JUHE_AI_IMAGE_TAG:-}" = "$DEPLOY_MOCK_VERSION" ] || exit 7
      # 形态：--profile tool run --rm -T maintenance print-destructive-targets
      if [ "${DEPLOY_MOCK_FAIL_TARGETS:-0}" = "1" ]; then
        echo "mock: compose run maintenance failed" >&2
        exit 3
      fi
      [ -n "${DEPLOY_MOCK_TARGETS:-}" ] && echo "$DEPLOY_MOCK_TARGETS"
      exit 0
    fi
    exit 0 ;;
esac
exit 0
STUB
chmod +x "$WORK/bin/docker"
export PATH="$WORK/bin:$PATH"
export DEPLOY_MOCK_LOG="$WORK/docker.log"

# 远端执行形态：与 deploy.sh 相同的 `bash -c '<CMD>'` 单引号包裹。
remote() { bash -c "$1"; }

fail() { echo "[FAIL] $1" >&2; exit 1; }
pass() { echo "[PASS] $1"; }

# ---------- 用例 1：UPGRADE_CMD 的 cd 生效（.env 可读= cwd 正确） ----------
# .env 在 $SERVER_DIR 下；若 cd 缺失则 `. ./.env` 失败（cwd=测试工作目录，无 .env）。
if (cd "$WORK" && remote "$UPGRADE_CMD" >/dev/null 2>&1); then
  # 远端语义里 . ./.env 的变量是否真的进入命令链：grep 日志确认 compose stub 被调用
  grep -q "compose --profile tool run --rm maintenance upgrade" "$DEPLOY_MOCK_LOG" 2>/dev/null \
    || fail "UPGRADE_CMD 未到达 compose 调用"
  pass "UPGRADE_CMD：cd $SERVER_DIR 生效，./.env 读取成功并到达 upgrade 调用"
else
  fail "UPGRADE_CMD 执行失败（cd 缺失或引号链断裂）"
fi

# ---------- 用例 1b：STOP_CMD 的 stop 失败必须传播（pipefail） ----------
if ! (cd "$WORK" && remote "$STOP_CMD" >/dev/null 2>&1); then
  fail "STOP_CMD 在 stop 成功时不应返回非零"
fi
if (cd "$WORK" && export DEPLOY_MOCK_FAIL_STOP=1 && remote "$STOP_CMD" >/dev/null 2>&1); then
  fail "stop 失败被 tail 吞掉（缺少 set -o pipefail）"
fi
pass "STOP_CMD：docker compose stop 失败经 pipefail 传播为脚本失败"

# ---------- 用例 2：全量旁路无 dump → 校验失败 ----------
rm -f "$SERVER_DIR"/backup/*.dump 2>/dev/null || true
if remote "$BACKUP_VERIFY_CMD" >/dev/null 2>&1; then
  fail "无 dump 时旁路校验不应通过"
fi
pass "全量旁路：无 juhe_ai-pre-upgrade-*.dump 时校验失败中止"

# ---------- 用例 3：24h 内有效 dump → 校验通过（cp + pg_restore stub + 清理） ----------
printf 'PGDMP' > "$SERVER_DIR/backup/juhe_ai-pre-upgrade-20261108-0000.dump"
:; truncate -s 64 "$SERVER_DIR/backup/juhe_ai-pre-upgrade-20261108-0000.dump" 2>/dev/null || true
printf 'PGDMP fake toc bytes for mock verify 0123456789abcdef' > "$SERVER_DIR/backup/juhe_ai-pre-upgrade-20261108-0000.dump"
: > "$DEPLOY_MOCK_LOG"
if remote "$BACKUP_VERIFY_CMD" >/dev/null 2>&1; then
  grep -q "pg_restore -U juhe_ai -l /tmp/deploy-backup-verify.dump" "$DEPLOY_MOCK_LOG" \
    || fail "旁路未执行容器内 pg_restore -l 校验"
  grep -q "rm -f /tmp/deploy-backup-verify.dump" "$DEPLOY_MOCK_LOG" \
    || fail "旁路未清理容器内临时校验文件"
  pass "全量旁路：有效 dump 走 cp → pg_restore -l → 清理全链"
else
  fail "有效 dump 时旁路校验应通过"
fi

# ---------- 用例 4：pg_restore 校验失败（非 PGDMP 魔数）→ 中止 ----------
printf 'NOTPG' > "$SERVER_DIR/backup/juhe_ai-pre-upgrade-20261108-0000.dump"
if remote "$BACKUP_VERIFY_CMD" >/dev/null 2>&1; then
  fail "pg_restore 校验失败时旁路不应通过"
fi
pass "全量旁路：dump 不可读（魔数不符）时校验失败中止"

# ---------- 用例 5：定向备份，零现存目标 → 零备份直接放行 ----------
# DEPLOY_MOCK_TARGETS 模拟 print-destructive-targets --dsn 过滤后的 stdout
# （空格分隔 `schema table` 行）；存在性过滤本身由 Go 侧测试覆盖。
rm -f "$SERVER_DIR"/backup/*.dump 2>/dev/null || true
export DEPLOY_MOCK_TARGETS=""
: > "$DEPLOY_MOCK_LOG"
if ! (cd "$WORK" && remote "$TARGETED_BACKUP_CMD" >/dev/null 2>&1); then
  fail "零现存目标时定向备份应放行（exit 0）"
fi
ls "$SERVER_DIR"/backup/juhe_ai-pre-upgrade-targeted-*.dump >/dev/null 2>&1 \
  && fail "零现存目标不应产出定向 dump"
grep -q "maintenance print-destructive-targets --dsn postgres://fake" "$DEPLOY_MOCK_LOG" || fail "未查询目标"
grep -q "pg_dump" "$DEPLOY_MOCK_LOG" && fail "零现存目标不应调用 pg_dump"
pass "定向备份：无现存待销毁目标 → 零备份放行"

# 载入环境或创建目标文件失败，均不得开始查询或按零目标放行。
: > "$DEPLOY_MOCK_LOG"
if (cd "$WORK" && remote "${TARGETED_BACKUP_CMD/.\/.env/.\/.missing-env}" >/dev/null 2>&1); then
  fail "环境加载失败时不应放行"
fi
if (cd "$WORK" && remote "mktemp() { return 1; }; $TARGETED_BACKUP_CMD" >/dev/null 2>&1); then
  fail "临时文件创建失败时不应放行"
fi
[ ! -s "$DEPLOY_MOCK_LOG" ] || fail "准备失败不应调用 docker"
pass "定向备份：环境或临时文件准备失败立即中止"

# ---------- 用例 6：两张现存目标 → 定向 dump 全链 ----------
export DEPLOY_MOCK_TARGETS=$'juhe_stats usage_scope_range_windows\njuhe_stats usage_range_window_requests'
: > "$DEPLOY_MOCK_LOG"
if ! (cd "$WORK" && remote "$TARGETED_BACKUP_CMD" >/dev/null 2>&1); then
  fail "现存目标时定向备份应成功"
fi
DUMP_FILE=$(ls "$SERVER_DIR"/backup/juhe_ai-pre-upgrade-targeted-*.dump 2>/dev/null | head -1 || true)
[ -n "$DUMP_FILE" ] && [ -s "$DUMP_FILE" ] || fail "定向 dump 文件未产出或为空"
head -c 5 "$DUMP_FILE" | grep -q "PGDMP" || fail "定向 dump 内容不是 pg_dump stub 输出"
PDUMP_LINE=$(grep "pg_dump -U juhe_ai -Fc" "$DEPLOY_MOCK_LOG" | head -1)
grep -q -- "-t juhe_stats.usage_scope_range_windows" <<< "$PDUMP_LINE" || fail "pg_dump 缺第 1 张待销毁表"
grep -q -- "-t juhe_stats.usage_range_window_requests" <<< "$PDUMP_LINE" || fail "pg_dump 缺第 2 张待销毁表"
grep -q "pg_restore -U juhe_ai -l /tmp/deploy-targeted-verify.dump" "$DEPLOY_MOCK_LOG" \
  || fail "定向备份未执行 pg_restore -l 核验"
grep -q "rm -f /tmp/deploy-targeted-verify.dump" "$DEPLOY_MOCK_LOG" \
  || fail "定向备份未清理容器内临时核验文件"
pass "定向备份：现存目标 → pg_dump -Fc -t 全表 → pg_restore -l 核验 → 清理全链"

# ---------- 用例 7：目标部分已 DROP（--dsn 过滤后单目标）→ 只备份现存表 ----------
# to_regclass 过滤在 Go 侧完成，这里验证单目标行的 pg_dump 组装。
export DEPLOY_MOCK_TARGETS=$'juhe_stats usage_range_window_requests'
: > "$DEPLOY_MOCK_LOG"
if ! (cd "$WORK" && remote "$TARGETED_BACKUP_CMD" >/dev/null 2>&1); then
  fail "单目标定向备份应成功"
fi
PDUMP_LINE=$(grep "pg_dump -U juhe_ai -Fc" "$DEPLOY_MOCK_LOG" | head -1)
grep -q -- "-t juhe_stats.usage_range_window_requests" <<< "$PDUMP_LINE" || fail "现存表未被备份"
grep -q -- "-t juhe_stats.usage_scope_range_windows" <<< "$PDUMP_LINE" \
  && fail "已 DROP 表不应进入 pg_dump"
pass "定向备份：过滤后单目标只备份现存表"

# ---------- 用例 8：print-destructive-targets 查询失败 → 中止 ----------
export DEPLOY_MOCK_FAIL_TARGETS=1
if (cd "$WORK" && remote "$TARGETED_BACKUP_CMD" >/dev/null 2>&1); then
  fail "目标查询失败时不应放行（会把查询失败误判为零目标）"
fi
pass "定向备份：print-destructive-targets 失败 → 中止而非零备份放行"

# ---------- 用例 9：pg_dump 失败 → 中止 ----------
unset DEPLOY_MOCK_FAIL_TARGETS
export DEPLOY_MOCK_FAIL_PG_DUMP=1
if (cd "$WORK" && remote "$TARGETED_BACKUP_CMD" >/dev/null 2>&1); then
  fail "pg_dump 失败时不应放行"
fi
pass "定向备份：pg_dump 失败 → 中止"

# ---------- 用例 9b：目标查询（含 --dsn 存在性过滤）失败 → 中止 ----------
# 用例 9 的失败 pg_dump 会经重定向留下空 dump 文件，先清理避免误判。
unset DEPLOY_MOCK_FAIL_PG_DUMP
export DEPLOY_MOCK_FAIL_TARGETS=1
export DEPLOY_MOCK_TARGETS=$'juhe_stats usage_scope_range_windows'
rm -f "$SERVER_DIR"/backup/*.dump 2>/dev/null || true
: > "$DEPLOY_MOCK_LOG"
if (cd "$WORK" && remote "$TARGETED_BACKUP_CMD" >/dev/null 2>&1); then
  fail "目标查询失败时不应放行（会把查询失败误判为零目标）"
fi
ls "$SERVER_DIR"/backup/juhe_ai-pre-upgrade-targeted-*.dump >/dev/null 2>&1 \
  && fail "目标查询失败不应产出定向 dump"
pass "定向备份：目标查询失败 → 中止而非零备份放行"

# ---------- 用例 10：dump 不可读（pg_restore 核验魔数不符）→ 中止 ----------
unset DEPLOY_MOCK_FAIL_TARGETS DEPLOY_MOCK_FAIL_PG_DUMP
export DEPLOY_MOCK_DUMP_MAGIC=NOTPG
if (cd "$WORK" && remote "$TARGETED_BACKUP_CMD" >/dev/null 2>&1); then
  fail "pg_restore 核验失败时不应放行"
fi
pass "定向备份：dump 核验（pg_restore -l）失败 → 中止"

echo "== T184 干跑回归全部通过 =="
