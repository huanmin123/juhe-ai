#!/usr/bin/env bash
# 国内单机生产发布脚本（目标服务器见 .local 资产与 .env，go-only 单机 Docker）。
#
# 防呆设计（对应 2026-09-26 部署事故：shared 模块修复后 gateway 用旧产物上线）：
#   1. 每次发布无条件全量重编译目标二进制（不信任 build/bin 里的既有产物）；
#   2. md5 三点闭环：本地新编译 = 服务器 build/bin = 容器内运行二进制；
#   3. 逐容器等待 healthy 并核对业务就绪与构建身份（BUG-0228 起 compose 为 gateway 配
#      JUHE_AI_OWNER_LEASE_ACQUIRE_WAIT=45s：发布 recreate 窗口新 gateway 在启动期
#      等待前任 F3/F4 租约 TTL（默认 30s）过期后接管，等待计入 healthcheck
#      start_period=75s，healthy 滞后至多约 1 分钟属预期，不再有重启循环）；
#   4. 发布后验证（verify-release.sh，PLAN-20261002T114140718Z）：gateway
#      内存双限（GOMEMLIMIT + mem_limit）为强制断言；usage spool 同源与
#      jobs drain 断言随 2026-11-09 T188（网关直投 PG）删除；2026-12-26
#      D-142 起直投改为 Redis Stream（jobs 消费落库）。原可选"/v1
#      请求 → 审计 + 用量落库"闭环门禁已于 2026-10-03 按用户裁定移除：依赖
#      账户/模型实时可用性无法保证稳定；见 README 发布后验证节。
#   5. 前端漏发门禁（2026-10-08 起，对应 10-07/10-08 多次前端漏发：deploy.sh 只
#      传 Go 二进制，前端 dist 经 Dockerfile.runtime COPY 烤入镜像，本地 dist 不
#      重建时后端发版会把旧前端再次烤进新镜像）：发布前探测线上前端 buildId，
#      前端相对该版本有任何改动（已提交或工作区未提交）即自动 pnpm build + 上传
#      dist，且校验产物 buildId 等于 HEAD、产物内容新于全部前端改动，否则中止。
#   6. 迁移前置核验（2026-10-14 起，只读）：组装镜像前用 maintenance 只读
#      verify 命令核验两条新版 gateway/jobs 启动门禁——capability domain 阶段
#      记录已封存 m2_finalized、调度偏好迁移 stage=completed，任一未就绪立即
#      中止并指向维护窗口文档（此前先 build+up 后才提示迁移，顺序倒置会让
#      新版进程 fail-fast 循环）；maintenance 单独发布不核验（维护窗口的既定
#      顺序是先更 CLI 镜像、后跑迁移，此时门禁未就绪属预期）。
#   7. 部署配置同步（2026-10-14 起）：compose.yml / Caddyfile /
#      Dockerfile.runtime 与远端逐文件 md5 比对，漂移即自动同步上传（tar
#      管道，仅这三个文件，不触碰 .env），上传后复核；失败中止发布。远端
#      compose 的资源契约（gateway mem_limit/GOMEMLIMIT、jobs mem_limit）
#      不再依赖人工记忆补传。
#
# 红线：本机构建（服务器严禁编译，仅 docker compose build 组装镜像），见同目录 README 与
# .local/project-resources/prod/runbooks/国内单机Docker部署与运维.md。
#
# 用法：
#   ./deploy.sh all        发布 gateway + jobs（默认）
#   ./deploy.sh upgrade    停写窗口升级：build → stop → 定向备份（默认）或全量
#                          备份确认 → upgrade --phase=all → 随窗幂等命令
#                          （backfill-usage-scope-prefix / migrate-media-pricing）
#                          → start。库真实 revision == 36 时才执行 revision 37
#                          connector dry-run；阻塞差异按提示编辑
#                          data/app/data/account-connector-*.json 后用
#                          JUHE_AI_DEPLOY_CONNECTOR_MANIFEST=<文件名> 复跑。
#   ./deploy.sh gateway    只发布 gateway
#   ./deploy.sh jobs       只发布 jobs
#   ./deploy.sh maintenance 只发布 maintenance（不 up，等下次 compose run 生效）
set -euo pipefail

# 运行时契约：本脚本使用 Bash 数组、关联数组、[[ ]]、正则和 pipefail，
# BusyBox ash 即使伪装成 bash 也不能执行。这里必须在解析后续数组前 fail-fast。
BASH_MAJOR=$(printf '%s' "${BASH_VERSION:-0}" | sed -n 's/^\([0-9][0-9]*\).*/\1/p')
if [ -z "${BASH_VERSION:-}" ] || [ "${BASH_MAJOR:-0}" -lt 4 ]; then
  echo "[FAIL] deploy.sh 需要 GNU Bash 4+；当前 shell=${BASH_VERSION:-unknown}。请使用 /bin/bash 或 Git Bash 的 bash.exe，不要用 BusyBox ash 冒充 bash。" >&2
  exit 64
fi

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
REPO_ROOT=$(cd "$SCRIPT_DIR/../.." && pwd)
# 目标服务器属实例事实，不入库（BUG-0225）：优先环境变量 JUHE_AI_DEPLOY_SERVER，
# 其次同目录 .env（gitignore）里的同名变量；两者皆缺时 fail-fast。
if [ -z "${JUHE_AI_DEPLOY_SERVER:-}" ] && [ -f "$SCRIPT_DIR/.env" ]; then
  JUHE_AI_DEPLOY_SERVER=$(grep '^JUHE_AI_DEPLOY_SERVER=' "$SCRIPT_DIR/.env" | tail -n 1 | cut -d= -f2- | tr -d '\r"'\' || true)
fi
if [ -z "${JUHE_AI_DEPLOY_SERVER:-}" ]; then
  echo "[FAIL] 缺少 JUHE_AI_DEPLOY_SERVER（ssh 目标，<user>@<IP>）。" >&2
  echo "       从 .local/project-resources/prod/assets/ 服务器资产台账获取并写入 docker/single-server/.env：" >&2
  echo "         echo 'JUHE_AI_DEPLOY_SERVER=<user>@<服务器IP>' >> docker/single-server/.env" >&2
  exit 1
fi
SERVER="$JUHE_AI_DEPLOY_SERVER"
SERVER_DIR=/opt/juhe-ai
SSH="ssh -i $REPO_ROOT/.local/project-resources/prod/assets/ssh/juhe_ai_cn103_ed25519 -o BatchMode=yes -o ConnectTimeout=15"
HEALTH_URL=https://aijh.huanmin.top/__aisys__/health

# P0-03：阶段状态只写入远端 .deploy-state/release-state.json，不写入凭据。
# 预检通过前不启用状态写入，避免失败的前置检查留下半发布状态。
STATE_FILE="$SERVER_DIR/.deploy-state/release-state.json"
STATE_RUN_ID="$(date -u +%Y%m%dT%H%M%SZ)-$$"
STATE_ENABLED=0
CURRENT_PHASE=preflight
STATE_NEXT_PHASE=""
STATE_NEXT_COMMAND=""
STATE_RECOVERY_COMMAND=""
STATE_COMPLETED_PHASES=()

json_escape() {
  printf '%s' "${1:-}" | sed 's/\\/\\\\/g; s/"/\\"/g; s/[[:cntrl:]]/ /g'
}

write_release_state() {
  [ "$STATE_ENABLED" -eq 1 ] || return 0
  local status=$1 phase=$2 next_phase=$3 next_command=$4 recovery=$5 completed now payload
  now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  completed=$(IFS=,; printf '%s' "${STATE_COMPLETED_PHASES[*]}" | sed 's/[^,]*/"&"/g')
  payload=$(printf '{"run_id":"%s","target":"%s","build_version":"%s","commit":"%s","current_phase":"%s","status":"%s","completed_phases":[%s],"next_phase":"%s","next_command":"%s","recovery_command":"%s","updated_at":"%s"}' \
    "$(json_escape "$STATE_RUN_ID")" "$(json_escape "$TARGET")" "$(json_escape "${BUILD_VERSION:-unknown}")" \
    "$(json_escape "${COMMIT:-unknown}")" "$(json_escape "$phase")" "$(json_escape "$status")" \
    "$completed" "$(json_escape "$next_phase")" "$(json_escape "$next_command")" "$(json_escape "$recovery")" "$now")
  if ! printf '%s\n' "$payload" | $SSH "$SERVER" "set -e; mkdir -p '$SERVER_DIR/.deploy-state'; tmp='$SERVER_DIR/.deploy-state/.release-state.json.tmp.$STATE_RUN_ID'; cat > \"\$tmp\"; mv \"\$tmp\" '$STATE_FILE'"; then
    echo "[WARN] 无法写入发布阶段状态文件 $STATE_FILE，保留原始发布错误继续返回。" >&2
    return 1
  fi
}

state_start() {
  CURRENT_PHASE=$1
  STATE_NEXT_PHASE=$2
  STATE_NEXT_COMMAND=$3
  STATE_RECOVERY_COMMAND=$4
  write_release_state running "$CURRENT_PHASE" "$STATE_NEXT_PHASE" "$STATE_NEXT_COMMAND" "$STATE_RECOVERY_COMMAND" || true
}

state_complete() {
  local phase=$1
  local item
  CURRENT_PHASE=$phase
  for item in "${STATE_COMPLETED_PHASES[@]}"; do
    [ "$item" = "$phase" ] && return 0
  done
  STATE_COMPLETED_PHASES+=("$phase")
  write_release_state running "$CURRENT_PHASE" "$STATE_NEXT_PHASE" "$STATE_NEXT_COMMAND" "$STATE_RECOVERY_COMMAND" || true
}

state_failure_trap() {
  local rc=$?
  if [ "$STATE_ENABLED" -eq 1 ] && [ "$rc" -ne 0 ]; then
    write_release_state failed "$CURRENT_PHASE" "$STATE_NEXT_PHASE" "$STATE_NEXT_COMMAND" "$STATE_RECOVERY_COMMAND" || true
  fi
  exit "$rc"
}
trap state_failure_trap EXIT

TARGET="${1:-all}"
# upgrade 模式（升级兼容与迁移账本设计 §11.3）：build → 停写 → 定向备份/全量确认 →
# maintenance upgrade → 拉起；区别于 all 的「build 后直接滚动更新」。
case "$TARGET" in
  # all 含 maintenance：一次性 CLI 的 schema/seed 变更必须随发版落地，否则
  # 发布后 ensure-schema 用旧清单"幂等成功"却漏建新表（2026-10-02/03 两次
  # 同款事故：623/624 语句一致掩盖 chat/j3b 迁移未落地）。maintenance 分支
  # 只编译+上传+重建镜像，不 up（一次性容器 up -d 会等入口退出而挂起）。
  all) TARGETS=(gateway jobs maintenance) ;;
  upgrade) TARGETS=(gateway jobs maintenance); UPGRADE_MODE=1 ;;
  gateway|jobs|maintenance) TARGETS=("$TARGET") ;;
  *) echo "用法: $0 [all|upgrade|gateway|jobs|maintenance]" >&2; exit 1 ;;
esac

DEPLOY_RETRY_COMMAND="bash docker/single-server/deploy.sh $TARGET"
case "$TARGET" in
  all|upgrade) DEFAULT_RECOVERY_COMMAND="cd $SERVER_DIR && docker compose up -d gateway jobs" ;;
  gateway|jobs) DEFAULT_RECOVERY_COMMAND="cd $SERVER_DIR && docker compose up -d $TARGET" ;;
  maintenance)
    DEFAULT_RECOVERY_COMMAND="cd $SERVER_DIR && docker compose --profile tool run --rm --no-deps maintenance --help"
    ;;
esac

cd "$REPO_ROOT"

if [ "$TARGET" != maintenance ]; then
  # 在上传或停写之前确认本机构建身份来源、限时工具和远端回环探测依赖。
  if ! SCHEMA_REVISION=$(timeout -s KILL 10 node "$SCRIPT_DIR/release-health.mjs" --revision); then
    echo "[FAIL] 无法读取 contracts.SchemaRevision，请检查构建机的 GNU timeout、Node.js 和版本常量。" >&2
    exit 1
  fi
  if ! $SSH "$SERVER" "command -v curl >/dev/null"; then
    echo "[FAIL] 无法确认服务器 curl 可用，不能执行回环就绪验收。" >&2
    exit 1
  fi
fi

# ---------------------------------------------------------------------------
# P0-03 发布前只读预检：必须在 host-init、构建、上传和停写之前完成。
# maintenance 目标仍执行 shell/Docker/Compose/内存/磁盘/backup 检查，
# WAL/schema 由 release-preflight.sh 标记为 skip，因为该目标不启动常驻服务。
# ---------------------------------------------------------------------------
echo "== [0/6] 发布前只读 preflight =="
PREFLIGHT_CMD="cd $SERVER_DIR && set -a && . ./.env && set +a && bash -s -- '$SERVER_DIR' '$TARGET' '${SCHEMA_REVISION:-}' '0'"
if ! $SSH "$SERVER" "$PREFLIGHT_CMD" < "$SCRIPT_DIR/release-preflight.sh"; then
  echo "[FAIL] 发布前 preflight 未通过；未执行 host-init、构建、上传、停写或服务变更。" >&2
  exit 1
fi
STATE_ENABLED=1
if ! write_release_state running preflight_passed artifacts_uploaded "$DEPLOY_RETRY_COMMAND" "$DEFAULT_RECOVERY_COMMAND"; then
  echo "[FAIL] 无法建立发布状态文件，停止后续发布以保留可恢复性。" >&2
  exit 1
fi
state_complete preflight_passed

# ---------------------------------------------------------------------------
# 主机层优化自检（BUG-0313，2026-10-14 起，幂等；2026-12-19 增两项）：swap 兜底 /
# 防冻结 sysctl / journald 容量上限 / Docker 容器日志轮转 / 系统时钟同步检查。每次发布自动执行一次，已收敛的机器秒级跳过；单项失败仅
# 告警不阻塞发布（与二进制发布正交，见 host-init.sh 头注）。新机初始化除本步
# 外的完整序列见 docs/deploy/部署指南.md 第 1、2 节。
# ---------------------------------------------------------------------------
echo "== 前置：主机层优化自检（幂等，BUG-0313）=="
if ! $SSH "$SERVER" 'bash -s' < "$SCRIPT_DIR/host-init.sh"; then
  echo "[WARN] 主机层优化存在未收敛项（上方输出），不影响本次发布；新机初始化请先单独修复重跑。" >&2
fi

# ---------------------------------------------------------------------------
# 前端漏发门禁（2026-10-08 起）。
#
# 判据：线上正在提供服务的前端版本 = gateway 容器内
# /app/frontend/dist/build-info.json 的 buildId（容器内 dist 才是真实服务的
# 产物；宿主 build/frontend-dist 只是下次 compose build 的输入，二者可能不一致）。
# 前端范围（frontend/）相对该 commit 有任何差异——已提交的提交或工作区未提交
# 改动——即视为"前端有改动"，本次发布必须携带新前端，否则发布中止。
#
# 满足判据时脚本自动执行：pnpm build（产物 buildId 必须等于当前 HEAD）→
# 服务器旧目录备份 frontend-dist.bak-<时间戳> → 上传 → 产物内容必须新于全部
# 前端源文件（防止 build 期间又有新改动写入）。前端 dist 由 Dockerfile.runtime
# COPY 进镜像，本步骤只负责让服务器 build/frontend-dist 成为新产物，真正生效
# 仍依赖后续 gateway 镜像重建；因此本门禁只在本次发布会重建 gateway 镜像时
# 执行（jobs / maintenance 单独发布不触碰前端）。
# ---------------------------------------------------------------------------
FRONTEND_REBUILD=0
if [[ " ${TARGETS[*]} " == *" gateway "* ]]; then
  echo "== [0/6] 前端漏发门禁 =="
  # 停写窗口形态（B4① 起窗口序列先 stop gateway/jobs 再发布）：容器停止/重建中
  # docker exec 不可用——远端命令尾缀 || true 防 pipefail 中止，LIVE_BUILD_ID 为空
  # 时回退读服务器 build/frontend-dist/build-info.json（上次发布上传、与容器内
  # dist 同源的产物）；两处都读不到才判定无法判定并中止。
  LIVE_BUILD_ID=$($SSH "$SERVER" "docker exec juhe-ai-go-gateway cat /app/frontend/dist/build-info.json 2>/dev/null || true" \
    | sed -n 's/.*"buildId"[[:space:]]*:[[:space:]]*"\([0-9a-f]\{40\}\)".*/\1/p')
  if [ -z "$LIVE_BUILD_ID" ]; then
    LIVE_BUILD_ID=$($SSH "$SERVER" "cat $SERVER_DIR/build/frontend-dist/build-info.json 2>/dev/null || true" \
      | sed -n 's/.*"buildId"[[:space:]]*:[[:space:]]*"\([0-9a-f]\{40\}\)".*/\1/p')
  fi
  if [ -z "$LIVE_BUILD_ID" ]; then
    echo "[FAIL] 无法读取线上前端 buildId（gateway 容器内 /app/frontend/dist/build-info.json）。" >&2
    echo "       前端版本未知时不能判定是否漏发，发布中止；确认容器状态后重试。" >&2
    exit 1
  fi
  if ! git cat-file -e "$LIVE_BUILD_ID^{commit}" 2>/dev/null; then
    echo "[FAIL] 线上前端 buildId $LIVE_BUILD_ID 在本地仓库不存在（未 fetch 或产物来自其他仓库），无法做差异判定，发布中止。" >&2
    exit 1
  fi
  # 三段并集：线上版本以来已提交的差异、已跟踪文件的未提交差异、未跟踪新文件
  # （git diff 不列未跟踪文件——漏掉它就会把"新增前端文件"误判为无改动）。
  FRONTEND_DIFF=$(git diff --name-only "$LIVE_BUILD_ID" -- frontend/ \
    && git diff --name-only HEAD -- frontend/ \
    && git ls-files --others --exclude-standard -- frontend/)
  FRONTEND_DIFF=$(printf '%s\n' "$FRONTEND_DIFF" | sed '/^$/d' | sort -u)
  if [ -n "$FRONTEND_DIFF" ]; then
    echo "  线上前端 $LIVE_BUILD_ID 落后于本地前端改动，本次发布将重建并上传前端："
    printf '    %s\n' $FRONTEND_DIFF
    if [ ! -x frontend/node_modules/.bin/vite ]; then
      echo "[FAIL] frontend/node_modules 缺失，先在 frontend/ 执行 pnpm install 再发布。" >&2
      exit 1
    fi
    # 产物内容校验的时间基线取构建开始前：构建后落盘的源文件改动不会被误判，
    # 构建期间发生的源文件改动会被检出并中止。
    FRONTEND_BASELINE=$(mktemp)
    (cd frontend && pnpm build)
    echo "== [0/6] 前端产物校验 =="
    DIST_BUILD_ID=$(sed -n 's/.*"buildId"[[:space:]]*:[[:space:]]*"\([0-9a-f]\{40\}\)".*/\1/p' frontend/dist/build-info.json)
    HEAD_COMMIT=$(git rev-parse HEAD)
    if [ "$DIST_BUILD_ID" != "$HEAD_COMMIT" ]; then
      echo "[FAIL] 前端产物 buildId=$DIST_BUILD_ID 与当前 HEAD=$HEAD_COMMIT 不一致（构建期间 HEAD 被移动，或设置了 VITE_JUHE_AI_BUILD_ID 覆盖）。" >&2
      echo "       产物不能代表当前代码，发布中止；确认后重跑。" >&2
      exit 1
    fi
    # mtime 在 Windows 工作区与容器化构建间会有秒级抖动，给 2 秒容忍。
    # tsconfig.tsbuildinfo 是 vue-tsc 增量构建缓存（gitignored 构建产物），
    # 每次构建必被改写，不属于源文件改动（2026-10-08 首次触发误报修复）。
    if find frontend -path frontend/dist -prune -o -path frontend/node_modules -prune -o -path frontend/tsconfig.tsbuildinfo -prune -o -type f -newer "$FRONTEND_BASELINE" -print | grep -q .; then
      echo "[FAIL] 前端源文件在构建期间被修改，产物可能未包含最新改动：" >&2
      find frontend -path frontend/dist -prune -o -path frontend/node_modules -prune -o -path frontend/tsconfig.tsbuildinfo -prune -o -type f -newer "$FRONTEND_BASELINE" -print >&2
      echo "       发布中止；待改动稳定后重跑（脚本会重新构建）。" >&2
      rm -f "$FRONTEND_BASELINE"
      exit 1
    fi
    rm -f "$FRONTEND_BASELINE"
    mkdir -p docker/single-server/build
    rm -rf docker/single-server/build/frontend-dist
    cp -r frontend/dist docker/single-server/build/frontend-dist
    echo "== [0/6] 上传前端到 $SERVER:$SERVER_DIR/build/frontend-dist（旧目录备份）=="
    tar czf - -C docker/single-server/build frontend-dist \
      | $SSH "$SERVER" "set -e; cd $SERVER_DIR/build && mv frontend-dist frontend-dist.bak-\$(date +%m%d-%H%M%S) && tar xzf -"
    SERVER_DIST_ID=$($SSH "$SERVER" "sed -n 's/.*\"buildId\"[[:space:]]*:[[:space:]]*\"\([0-9a-f]\{40\}\)\".*/\1/p' $SERVER_DIR/build/frontend-dist/build-info.json")
    if [ "$SERVER_DIST_ID" != "$HEAD_COMMIT" ]; then
      echo "[FAIL] 服务器前端产物 buildId=$SERVER_DIST_ID 与本地 HEAD=$HEAD_COMMIT 不一致，上传可能不完整，发布中止。" >&2
      exit 1
    fi
    FRONTEND_REBUILD=1
    echo "  前端产物已上传并通过校验（buildId=$SERVER_DIST_ID），将随本次 gateway 镜像重建生效"
  else
    echo "  前端相对线上版本 $LIVE_BUILD_ID 无改动，沿用现有前端产物"
  fi
fi

state_start artifacts_uploaded artifacts_uploaded "$DEPLOY_RETRY_COMMAND" "$DEFAULT_RECOVERY_COMMAND"
echo "== [1/6] 全量重编译（linux/amd64，不信任既有产物）=="
# 构建身份（升级兼容与迁移账本设计 §6.2、D-053）：发布版本由操作者在发布时
# 显式给参（JUHE_AI_RELEASE_VERSION=v<主>.<次>.<补>），脚本据此打本地 tag 并注入
# 构建身份 / 镜像 tag；干净树不再自动打日期 tag。脏树拒绝发布版本注入
# （ALLOW_DIRTY_BUILD=1 显式豁免并追加 -dirty 后缀，仅限演练）；无版本参的
# 干净树按 dev-<sha> 注入并告警。与前端 buildId==HEAD 门禁同型。
COMMIT=$(git rev-parse --short HEAD)
BUILD_TIME=$(date -u +%Y-%m-%dT%H:%M:%SZ)
XP=github.com/huanminabc/juhe-ai/backend-go-platform/version
RELEASE_TAG=$(git describe --tags --exact-match 2>/dev/null || true)
if [ -n "$RELEASE_TAG" ]; then
  if [ -n "${JUHE_AI_RELEASE_VERSION:-}" ] && [ "$JUHE_AI_RELEASE_VERSION" != "$RELEASE_TAG" ]; then
    echo "[FAIL] HEAD 已命中 tag $RELEASE_TAG，与 JUHE_AI_RELEASE_VERSION=$JUHE_AI_RELEASE_VERSION 不一致：构建身份以 HEAD tag 为准。先去掉版本参，或确认后改用与 HEAD tag 一致的版本号。" >&2
    exit 1
  fi
  if [ -n "$(git status --porcelain)" ]; then
    if [ "${ALLOW_DIRTY_BUILD:-0}" != "1" ]; then
      echo "[FAIL] 工作树有未提交改动且 HEAD 命中 tag $RELEASE_TAG：拒绝以发布版本号注入（提交或清理后重试；确需脏树构建请 ALLOW_DIRTY_BUILD=1，版本将追加 -dirty 后缀）。" >&2
      exit 1
    fi
    BUILD_VERSION="$RELEASE_TAG-dirty"
  else
    BUILD_VERSION="$RELEASE_TAG"
  fi
elif [ -n "${JUHE_AI_RELEASE_VERSION:-}" ]; then
  # D-053：生产发布显式 semver 版本。tag 只在发布窗打、只打一个，本地留存；
  # push 须维护者单独授权。历史日期 tag（vYYYY.MM.DD）与干净树自动打 tag 已退役。
  if ! [[ "$JUHE_AI_RELEASE_VERSION" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$ ]]; then
    echo "[FAIL] JUHE_AI_RELEASE_VERSION=\"$JUHE_AI_RELEASE_VERSION\" 不是合法 semver（v<主>.<次>.<补>，可带 -后缀）；见 D-053。" >&2
    exit 1
  fi
  if [ -n "$(git status --porcelain)" ]; then
    if [ "${ALLOW_DIRTY_BUILD:-0}" != "1" ]; then
      echo "[FAIL] 工作树有未提交改动：拒绝以发布版本 $JUHE_AI_RELEASE_VERSION 注入（发布必须来自干净树；ALLOW_DIRTY_BUILD=1 将追加 -dirty 后缀，仅限演练）。" >&2
      exit 1
    fi
    BUILD_VERSION="$JUHE_AI_RELEASE_VERSION-dirty"
  else
    if git rev-parse -q --verify "refs/tags/$JUHE_AI_RELEASE_VERSION" >/dev/null 2>&1; then
      # 同名 tag 已存在：指向 HEAD 才允许幂等沿用；指向其他提交（首跑失败后
      # 前向修复重跑同版本号的典型路径）必须改版本号或显式清掉旧 tag，脚本
      # 不自动移动 tag——版本 tag 是不可变的回滚锚点（D-053）。
      TAG_COMMIT=$(git rev-parse "refs/tags/$JUHE_AI_RELEASE_VERSION^{commit}")
      HEAD_COMMIT=$(git rev-parse HEAD)
      if [ "$TAG_COMMIT" != "$HEAD_COMMIT" ]; then
        echo "[FAIL] tag $JUHE_AI_RELEASE_VERSION 已存在且指向 $TAG_COMMIT（当前 HEAD 为 $HEAD_COMMIT）。二选一：换一个新版本号重跑；或确认该版本从未发布上线后执行 git tag -d $JUHE_AI_RELEASE_VERSION 再重跑（脚本不自动移动 tag）。" >&2
        exit 1
      fi
      echo "  发布版本 tag：$JUHE_AI_RELEASE_VERSION 已存在且指向 HEAD，幂等沿用（本地 tag，未 push；push 须单独授权）"
    else
      if ! git tag "$JUHE_AI_RELEASE_VERSION" HEAD; then
        echo "[FAIL] 打发布 tag $JUHE_AI_RELEASE_VERSION 失败（git 异常）。" >&2
        exit 1
      fi
      echo "  发布版本 tag：$JUHE_AI_RELEASE_VERSION（本地 tag，未 push；push 须单独授权）"
    fi
    BUILD_VERSION="$JUHE_AI_RELEASE_VERSION"
  fi
else
  # T84-10 口径保留：HEAD 命中 tag 时构建身份取 tag；否则 dev-<sha>。
  if [ -n "$(git status --porcelain)" ]; then
    BUILD_VERSION="dev-${COMMIT}-dirty"
  else
    BUILD_VERSION="dev-${COMMIT}"
    echo "  WARN：干净树但未设置 JUHE_AI_RELEASE_VERSION，构建身份为 dev-${COMMIT}；生产发布请显式给版本号（D-053）。"
  fi
fi
# Docker image tag 必须匹配 [A-Za-z0-9_][A-Za-z0-9_.-]{0,127}；git tag 允许的
# `/`、`+` 等字符会让 compose build 以晦涩错误失败，也让注入的 shell 变量不
# 安全。发布版本直接作为镜像 tag，入口处 fail-fast 并给出可操作文案。
if [[ ! "$BUILD_VERSION" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$ ]]; then
  echo "[FAIL] 构建版本 \"$BUILD_VERSION\" 不是合法 Docker tag（只允许字母/数字/下划线/点/短横线，且不能以点或短横线开头）；请改用合法 semver（JUHE_AI_RELEASE_VERSION）或不设该参走 dev-<sha>。" >&2
  exit 1
fi
GO_LDFLAGS="-s -w -X ${XP}.Version=$BUILD_VERSION -X ${XP}.Commit=$COMMIT -X ${XP}.BuildTime=$BUILD_TIME"
echo "  构建身份 version=$BUILD_VERSION commit=$COMMIT"
# 镜像 tag 注入（T84-10）：compose 的 image 使用
# juhe-ai-single-server:${JUHE_AI_IMAGE_TAG:-latest}-<role>。此前脚本从未导出该
# 变量，所有发布都覆盖 latest，README 声称的「deploy.sh 注入 tag 版本号」并不
# 存在，镜像无法按版本追溯/回滚。这里把同一 BUILD_VERSION 注入此后每一次远端
# compose 调用（dry-run/build/stop/run/up），保证构建、校验、运行看到同一镜像；
# 不写入服务器 .env，避免把发布版本固化成实例配置。
REMOTE_COMPOSE_ENV="export JUHE_AI_IMAGE_TAG=$BUILD_VERSION;"

# latest 别名（T84-10 兼容面）：现有 .env 模板与大量运维手册命令仍使用
# `docker compose`（未显式带 JUHE_AI_IMAGE_TAG，compose 会取 latest）。版本化构建
# 只产生 <BUILD_VERSION>-<role>，不会自动更新 latest；若不维护别名，发布后手工
# compose 会启动旧 latest 或找不到镜像。常规发布在全部验证通过后推进别名；
# upgrade 在迁移及随窗命令成功后提前推进，避免中断恢复启动旧写者。
tag_latest_image_aliases() {
  local cmd="set -e"
  local p
  for p in "$@"; do
    cmd="$cmd; docker tag juhe-ai-single-server:${BUILD_VERSION}-${p} juhe-ai-single-server:latest-${p}"
  done
  if ! $SSH "$SERVER" "$cmd"; then
    echo "[FAIL] latest 镜像别名更新失败：版本化镜像未受影响，但手工 compose 会继续使用旧 latest。" >&2
    echo "       修复后手工执行：for p in $*; do docker tag juhe-ai-single-server:${BUILD_VERSION}-\$p juhe-ai-single-server:latest-\$p; done" >&2
    exit 1
  fi
  echo "  latest 别名已指向本次版本：$BUILD_VERSION"
}
BUILD_BIN=docker/single-server/build/bin
mkdir -p "$BUILD_BIN"
declare -A LOCAL_MD5
for p in "${TARGETS[@]}"; do
  (cd "backend-go/projects/$p" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -trimpath -ldflags "$GO_LDFLAGS" -o "../../../$BUILD_BIN/juhe-ai-$p" "./cmd/juhe-ai-$p")
  LOCAL_MD5[$p]=$(md5sum "$BUILD_BIN/juhe-ai-$p" | awk '{print $1}')
  echo "  juhe-ai-$p  ${LOCAL_MD5[$p]}"
done

echo "== [2/6] 上传到 $SERVER:$SERVER_DIR/build/bin =="
tar czf - -C "$BUILD_BIN" ${TARGETS[@]/#/juhe-ai-} \
  | $SSH "$SERVER" "tar xzf - -C $SERVER_DIR/build/bin && chmod 0755 $SERVER_DIR/build/bin/juhe-ai-*"

echo "== [3/6] 服务器侧 md5 比对（上传完整性）=="
for p in "${TARGETS[@]}"; do
  SERVER_MD5=$($SSH "$SERVER" "md5sum $SERVER_DIR/build/bin/juhe-ai-$p" | awk '{print $1}')
  if [ "$SERVER_MD5" != "${LOCAL_MD5[$p]}" ]; then
    echo "  [FAIL] juhe-ai-$p 上传后 md5 不一致: 本地 ${LOCAL_MD5[$p]} vs 服务器 $SERVER_MD5" >&2
    exit 1
  fi
  echo "  juhe-ai-$p  OK"
done

# ---------------------------------------------------------------------------
# 部署配置同步（2026-10-14 起）：compose.yml / Caddyfile / Dockerfile.runtime
# 此前只在初装时上传，发布脚本不校验远端副本——远端 compose 的资源契约变更
# （gateway mem_limit=3g / GOMEMLIMIT=2300MiB、jobs mem_limit=1g 等）只能靠
# 人工记忆补传（部署指南旧表述"deploy.sh 只上传二进制"自证）。本步逐文件
# 比对本地与远端 md5（仿上方三点校验），不一致即自动同步上传：tar 管道只传
# 这三个文件（不触碰 .env），上传后复核，失败中止发布。
# ---------------------------------------------------------------------------
echo "== 部署配置同步检查（compose.yml / Caddyfile / Dockerfile.runtime）=="
CONFIG_FILES=(compose.yml Caddyfile Dockerfile.runtime)
CONFIG_DRIFTED=()
for f in "${CONFIG_FILES[@]}"; do
  LOCAL_CFG_MD5=$(md5sum "$SCRIPT_DIR/$f" | awk '{print $1}')
  REMOTE_CFG_MD5=$($SSH "$SERVER" "md5sum $SERVER_DIR/$f" 2>/dev/null | awk '{print $1}') || REMOTE_CFG_MD5=""
  if [ "$LOCAL_CFG_MD5" != "$REMOTE_CFG_MD5" ]; then
    CONFIG_DRIFTED+=("$f")
    echo "  $f 漂移：本地 $LOCAL_CFG_MD5 vs 远端 ${REMOTE_CFG_MD5:-<文件缺失>}"
  fi
done
if [ ${#CONFIG_DRIFTED[@]} -gt 0 ]; then
  echo "  漂移文件：${CONFIG_DRIFTED[*]}，自动同步上传（仅上述清单内文件，不触碰 .env）"
  tar czf - -C "$SCRIPT_DIR" "${CONFIG_FILES[@]}" | $SSH "$SERVER" "tar xzf - -C $SERVER_DIR"
  for f in "${CONFIG_FILES[@]}"; do
    LOCAL_CFG_MD5=$(md5sum "$SCRIPT_DIR/$f" | awk '{print $1}')
    REMOTE_CFG_MD5=$($SSH "$SERVER" "md5sum $SERVER_DIR/$f" 2>/dev/null | awk '{print $1}') || REMOTE_CFG_MD5=""
    if [ "$LOCAL_CFG_MD5" != "$REMOTE_CFG_MD5" ]; then
      echo "  [FAIL] $f 同步上传后 md5 仍不一致: 本地 $LOCAL_CFG_MD5 vs 远端 ${REMOTE_CFG_MD5:-<文件缺失>}" >&2
      echo "         远端目录可能不可写或上传通道异常，发布中止；手工检查 $SERVER_DIR 后重试。" >&2
      exit 1
    fi
  done
  echo "  配置同步完成并复核一致：${CONFIG_DRIFTED[*]}"
else
  echo "  compose.yml / Caddyfile / Dockerfile.runtime 远端副本与本地一致"
fi
state_complete artifacts_uploaded

# ---------------------------------------------------------------------------
# 迁移前置核验（2026-10-14 起，只读零写入）：新版 gateway/jobs 启动门禁要求
# capability domain 阶段记录已封存 m2_finalized（AI 账户能力域 M2）与调度偏好
# 迁移 stage=completed（P2），任一缺失都会 fail-fast 循环。此前流程先
# build+up、发布后才提示跑迁移，顺序倒置。这里在组装镜像前用 maintenance 的
# 只读 verify 命令核验（未就绪分别 exit 3/2，均按失败处理）。maintenance 的
# verify 路径无 env 回退，--dsn 必须显式传参（--driver 旗标已随 SQLite 退役删除）：非交互 SSH 命令先
# source 服务器 .env，DSN 以远端展开的 "$JUHE_AI_POSTGRES_URL" 传入（与
# README「拓扑」节一次性命令同源；deploy.sh 本地变量用 $SERVER_DIR 前缀区分）。
# maintenance 单独发布不核验：维护窗口的既定顺序是先更 CLI 镜像、后跑迁移
# （README「更新发布」节），此时门禁未就绪属预期，前置核验会让窗口流程死锁。
# upgrade 模式同样不核验（2026-10-30 复审实锤）：其唯一工作场景就是「库落后/
# 升级中断」，dry-run 必然 blocked/3，硬性核验会让 `./deploy.sh upgrade` 在
# 入口处自我死锁（提示去执行的正是当前命令）；upgrade 窗口内的真实升级由
# 下方 UPGRADE_CMD 承担，其失败自有二选一指引。2026-10-30 起核验判断以
# `upgrade --dry-run` 取代两条写死 verify（设计 §11.3）：门禁未就绪（库落后
# 于本二进制 / 有中断在途 / 需要手工步骤）一律 blocked/3，按失败处理并指引
# deploy.sh upgrade。必须用新版 maintenance 镜像（先 build），旧镜像看不见
# 新 revision 步骤。
# ---------------------------------------------------------------------------
if [ "$TARGET" != "maintenance" ] && [ "${UPGRADE_MODE:-0}" != "1" ]; then
  echo "== 迁移前置核验（新版 maintenance 镜像 upgrade --dry-run，只读零写入）=="
  # 2026-10-30 起以 upgrade --dry-run 取代两条写死的 verify 判断（设计 §11.3）：
  # 门禁未就绪（库落后于本二进制 / 有中断在途 / 需要手工步骤）一律 blocked/3，
  # 按失败处理并指引 deploy.sh upgrade。必须用新版 maintenance 镜像（先 build），
  # 旧镜像看不见新 revision 步骤。
  BUILD_FIRST="docker compose --profile tool build maintenance 2>&1 | tail -1"
  DRY_RUN="docker compose --profile tool run --rm --no-deps maintenance upgrade --dry-run --dsn \"\$JUHE_AI_POSTGRES_URL\""
  if ! $SSH "$SERVER" "cd $SERVER_DIR && set -a && . ./.env && set +a && bash -c 'set -o pipefail; $REMOTE_COMPOSE_ENV $BUILD_FIRST && $DRY_RUN'"; then
    echo "[FAIL] upgrade --dry-run 未就绪（blocked）：库落后于本次发布或上次升级中断，新版 gateway/jobs 启动会 fail-fast 循环，发布中止。" >&2
    echo "       先执行 ./deploy.sh upgrade 完成停写窗口升级（备份确认内置），或按报告提示处理后再重新发布。" >&2
    exit 1
  fi
  echo "  前置核验通过（dry-run planned/up-to-date）"
fi

echo "== [4/6] 服务器组装镜像并滚动更新 =="
# maintenance 只重建镜像不 up：一次性 CLI 容器 up -d 会等待入口进程退出而
# 挂起（2026-10-03 实测）；常驻进程照常滚动。
UP_TARGETS=()
for p in "${TARGETS[@]}"; do
  [ "$p" = "maintenance" ] || UP_TARGETS+=("$p")
done
# 远端构建/启动失败必须传播（本地 set -euo pipefail 管不到远端 shell）：远端
# login shell 默认无 pipefail 时，`build | tail` 管道退出码由 tail 决定，build
# 失败仍返回 0 且 && 会继续用旧镜像 up 滚动重启生产容器（假成功）。显式 bash -c
# + pipefail 让真实退出码经 ssh 返回本地，tail 摘要输出体验不变。
REMOTE_CMD="set -o pipefail; cd $SERVER_DIR && $REMOTE_COMPOSE_ENV docker compose build ${TARGETS[*]} 2>&1 | tail -1"

# 部署配置预检（2026-11-07）：先用服务器上的生产 compose 版本校验
# compose.yml/.env 插值（含 extra_hosts 映射形式），失败立即中止——此时
# 尚未构建、未停容器，生产状态不变；避免配置不兼容在停写/重建之后才暴露。
PREFLIGHT_CMD="cd $SERVER_DIR && $REMOTE_COMPOSE_ENV docker compose config -q"
if ! $SSH "$SERVER" "bash -c '$PREFLIGHT_CMD'"; then
  echo "[FAIL] 服务器 compose 配置校验失败（docker compose 版本不兼容或 .env 缺项）；未构建、未改动容器。" >&2
  exit 1
fi

if [ "${UPGRADE_MODE:-0}" = "1" ]; then
  # ---- upgrade 模式（§11.3）：build → revision 37 dry-run → 停写 → 备份确认 →
  #      upgrade → 拉起 ----
  # build 与停写拆成两步：revision 37 的 account-connector dry-run 必须在停写前、
  # 用本次新组装的 maintenance 镜像执行（旧镜像没有该子命令），而 build 本身
  # 不改变运行态。
  if ! $SSH "$SERVER" "bash -c '$REMOTE_CMD'"; then
    echo "[FAIL] 服务器侧 compose build 失败，发布中止（未停写，服务状态未变）。" >&2
    exit 1
  fi

  # -------------------------------------------------------------------------
  # revision 37 账户连接器迁移：停写窗口前紧贴 dry-run（计划 P6/设计 §13.1）。
  # -------------------------------------------------------------------------
  # upgrade 步骤 account-connector-free-model-names（RequiredBeforeStartup）要求
  # --manifest-in。规则：全新库（无 business schema_state）跳过 dry-run 由
  # upgrade 按 fresh DDL adopt；库已在 37 则跳过；0<revision<36 必须先以独立
  # 窗口完成 27-36 并验证到 36（不得与本迁移同窗口叠加）；恰好 36 时执行只读
  # dry-run 产出 manifest，阻塞差异要求人工逐项决策后经
  # JUHE_AI_DEPLOY_CONNECTOR_MANIFEST=<data/app/data 下文件名> 复跑。
  CONNECTOR_MANIFEST_NAME=""
  SCHEMA_STATE_PRESENT=$($SSH "$SERVER" "docker exec juhe-ai-postgres psql -U juhe_ai -d juhe_ai -tAc \"select coalesce(to_regclass('juhe_business.schema_state') is not null, false)\"" 2>/dev/null | tr -d '[:space:]' || true)
  case "$SCHEMA_STATE_PRESENT" in
    f)
      # 无账本不等于全新库：pre-ledger 旧形状库、以及单独跑过 --ensure-schema
      # 的新形状库都没有 schema_state，但前者必须停写前拒绝，后者可直接按
      # fresh adopt。判据取 revision 37 目标形状的列事实 + 关键约束/触发器
      # （与 accountconnector 的旧/新形状谓词同向）：旧列仍在、新列缺失或关键
      # 对象不在，就不是可 adopt 的新形状。数据契约与其余索引/函数不在 SQL 中
      # 重复判定，由 upgrade 的 Satisfied/Preflight 兜底。
      BUSINESS_TABLE_COUNT=$($SSH "$SERVER" "docker exec juhe-ai-postgres psql -U juhe_ai -d juhe_ai -tAc \"select count(*) from pg_class c join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'juhe_business' and c.relkind in ('r', 'p')\"" 2>/dev/null | tr -d '[:space:]' || true)
      case "$BUSINESS_TABLE_COUNT" in
        ''|*[!0-9]*)
          echo "[FAIL] juhe_business.schema_state 不存在，且无法统计 juhe_business 业务表数量（'${BUSINESS_TABLE_COUNT:-<empty>}'）；未停写。" >&2
          exit 1
          ;;
      esac
      if [ "$BUSINESS_TABLE_COUNT" -eq 0 ]; then
        CURRENT_REVISION=0
        echo "  业务库无 juhe_business.schema_state 且无业务表（全新库）：跳过 account-connector dry-run，upgrade 按 fresh DDL adopt。"
      else
        NEW_SHAPE_SQL="select (
          exists (select 1 from information_schema.columns where table_schema = 'juhe_business' and table_name = 'accounts' and column_name = 'health_check_supported_model_id')
          and not exists (select 1 from information_schema.columns where table_schema = 'juhe_business' and table_name = 'accounts' and column_name = 'health_check_model')
          and exists (select 1 from information_schema.columns where table_schema = 'juhe_business' and table_name = 'account_supported_models' and column_name = 'upstream_model')
          and not exists (select 1 from information_schema.columns where table_schema = 'juhe_business' and table_name = 'account_supported_models' and column_name = 'model_id')
          and exists (select 1 from information_schema.columns where table_schema = 'juhe_business' and table_name = 'account_entry_mappings' and column_name = 'target_supported_model_id')
          and not exists (select 1 from information_schema.columns where table_schema = 'juhe_business' and table_name = 'account_entry_mappings' and column_name = 'target_model_id')
          and not exists (select 1 from information_schema.columns where table_schema = 'juhe_business' and table_name = 'vendors' and column_name = 'default_supported_models_json')
          and not exists (select 1 from information_schema.columns where table_schema = 'juhe_business' and table_name = 'models' and column_name = 'system_account_id')
          and to_regclass('juhe_business.account_supported_models_next') is null
          and to_regclass('juhe_business.account_entry_mappings_next') is null
          and exists (select 1 from pg_constraint c join pg_class t on t.oid = c.conrelid join pg_namespace n on n.oid = t.relnamespace where n.nspname = 'juhe_business' and c.conname = 'account_supported_models_pkey')
          and exists (select 1 from pg_constraint c join pg_class t on t.oid = c.conrelid join pg_namespace n on n.oid = t.relnamespace where n.nspname = 'juhe_business' and c.conname = 'account_supported_models_account_upstream_key')
          and exists (select 1 from pg_constraint c join pg_class t on t.oid = c.conrelid join pg_namespace n on n.oid = t.relnamespace where n.nspname = 'juhe_business' and c.conname = 'account_entry_mappings_source_natural_key')
          and exists (select 1 from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'juhe_business' and c.relname = 'accounts' and t.tgname = 'accounts_health_check_supported_model_guard')
          and to_regclass('juhe_business.account_circuit_reconcile_cursors') is not null
          and to_regclass('juhe_business.account_health_probe_request_outbox') is not null
          and exists (select 1 from pg_indexes where schemaname = 'juhe_business' and indexname = 'idx_account_health_probe_request_outbox_pending')
          and not exists (select 1 from pg_indexes where schemaname = 'juhe_business' and indexname = 'account_api_key_runtime_states_account_fingerprint')
          and (select count(*) from pg_constraint where connamespace = 'juhe_business'::regnamespace and confdeltype = 'r' and conname in ('resource_authorization_grants_grantee_system_account_id_fkey','resource_authorization_grants_grantee_team_id_fkey','resource_authorization_sources_authorization_id_fkey','resource_authorization_sources_source_team_id_fkey','resource_authorizations_grantee_system_account_id_fkey','system_team_members_system_account_id_fkey')) = 6
        )"
        NEW_SHAPE_PRESENT=$($SSH "$SERVER" "docker exec juhe-ai-postgres psql -U juhe_ai -d juhe_ai -tAc \"$NEW_SHAPE_SQL\"" 2>/dev/null | tr -d '[:space:]' || true)
        case "$NEW_SHAPE_PRESENT" in
          t)
            CURRENT_REVISION=0
            echo "  业务库无 juhe_business.schema_state，但已是 revision 37 目标形状（$BUSINESS_TABLE_COUNT 张表，典型为单独跑过 --ensure-schema）：跳过 account-connector dry-run，upgrade 按 fresh adopt。"
            ;;
          f)
            echo "[FAIL] juhe_business 无 schema_state 且形状落后于 revision 37（pre-ledger/旧形状库，$BUSINESS_TABLE_COUNT 张表），不是全新库；须先人工核对该库实际 revision 并补齐到 36，不能按 fresh adopt。未停写。" >&2
            exit 1
            ;;
          *)
            echo "[FAIL] 无 schema_state 库的形状探测失败（'${NEW_SHAPE_PRESENT:-<empty>}'）；未停写。" >&2
            exit 1
            ;;
        esac
      fi
      ;;
    t)
      # 闸门 revision 读数以逐 revision 账本（schema_migrations applied 最高值）与
      # schema_state 投影取最大值：T254 起投影在升级过程中随账本 applied 推进
      #（破坏性步骤中断时停在破坏前），取最大值同时兼容历史滞后库与中断续跑
      # 窗口（2026-11-29 生产实证：账本 36、投影 26，旧读数假性 <36 中止一轮）。
      # 相邻两版兼容政策下断点续跑是常态路径，闸门必须读真实进度。
      # $$ 为 psql dollar-quote 字面量（本地双引号内转义，远端单引号内不被展开）。
      CURRENT_REVISION=$($SSH "$SERVER" "docker exec juhe-ai-postgres psql -U juhe_ai -d juhe_ai -tAc 'select greatest((select schema_revision from juhe_business.schema_state where id = 1), (select coalesce(max(revision), 0) from juhe_business.schema_migrations where status = \$\$applied\$\$))'" 2>/dev/null | tr -d '[:space:]' || true)
      case "$CURRENT_REVISION" in
        ''|*[!0-9]*)
          echo "[FAIL] 无法读取当前 schema revision（schema_state/schema_migrations 查询失败：'${CURRENT_REVISION:-<empty>}'）；未停写。" >&2
          exit 1
          ;;
      esac
      ;;
    *)
      echo "[FAIL] 无法查询 juhe_business.schema_state 是否存在（juhe-ai-postgres 不可用或 psql 失败：'${SCHEMA_STATE_PRESENT:-<empty>}'）；未停写。" >&2
      exit 1
      ;;
  esac
  if [ "$CURRENT_REVISION" -ge 37 ]; then
    echo "  当前 revision $CURRENT_REVISION ≥ 37：revision 37 已应用，跳过 account-connector dry-run。"
  elif [ "$CURRENT_REVISION" -eq 0 ]; then
    : # 全新库/ensure-only 新形状：connector dry-run 不适用，upgrade 按 fresh adopt。
  elif [ "$CURRENT_REVISION" -lt 36 ]; then
    echo "[FAIL] 当前 revision $CURRENT_REVISION < 36：revision 37 账户连接器迁移要求先以独立窗口完成 revision 27-36 并验证到 36，不得同窗口叠加；未停写。" >&2
    exit 1
  else
    if [ -n "${JUHE_AI_DEPLOY_CONNECTOR_MANIFEST:-}" ]; then
      CONNECTOR_MANIFEST_NAME="$JUHE_AI_DEPLOY_CONNECTOR_MANIFEST"
      case "$CONNECTOR_MANIFEST_NAME" in
        ''|.*|*..*|*[!A-Za-z0-9._-]*)
          echo "[FAIL] JUHE_AI_DEPLOY_CONNECTOR_MANIFEST 只接受 data/app/data 下的文件名（仅 A-Za-z0-9._-，不以 . 开头、不含 ..）；未停写。" >&2
          exit 1
          ;;
      esac
      if ! $SSH "$SERVER" "test -s '$SERVER_DIR/data/app/data/$CONNECTOR_MANIFEST_NAME'"; then
        echo "[FAIL] 指定的 manifest 不存在或为空：$SERVER_DIR/data/app/data/$CONNECTOR_MANIFEST_NAME；未停写。" >&2
        exit 1
      fi
      echo "  复用操作者确认的 manifest：$CONNECTOR_MANIFEST_NAME（upgrade Preflight 会复算差异哈希）"
    else
      CONNECTOR_MANIFEST_NAME="account-connector-$(date +%Y%m%d-%H%M%S).json"
      echo "== revision 37 账户连接器 dry-run（只读，manifest: $CONNECTOR_MANIFEST_NAME）=="
      CONNECTOR_DRYRUN_CMD="cd $SERVER_DIR && set -a && . ./.env && set +a && $REMOTE_COMPOSE_ENV docker compose --profile tool run --rm --no-deps maintenance migrate-account-connector --dry-run --dsn \"\$JUHE_AI_POSTGRES_URL\" --manifest-out \"/app/backend/data/$CONNECTOR_MANIFEST_NAME\""
      set +e
      CONNECTOR_DRYRUN_OUT=$($SSH "$SERVER" "bash -c '$CONNECTOR_DRYRUN_CMD'" 2>&1)
      CONNECTOR_DRYRUN_STATUS=$?
      set -e
      if [ "$CONNECTOR_DRYRUN_STATUS" -eq 3 ]; then
        # exit 3 = 库已不是旧形状（已迁移/fresh 新形状）。典型来源：上次
        # upgrade 在 Apply 提交后、账本或 schema_state 推进前中断——revision
        # 仍 36 但形状已新。该情形由 upgrade 的 Satisfied 判定直接 adopt，
        # 不需要 manifest；硬失败会让文档承诺的「重跑 deploy.sh upgrade 断点
        # 续跑」永远走不通。
        # 但 exit 3 只证明形状新，不等于 Satisfied：账本 revision 37 若仍为
        # running（上次 Apply 提交后 Verify/记账失败），upgrade 会走 Preflight
        # 且因无 manifest 在停写后失败，而 dry-run 永远只返回 3、产不出
        # manifest。故只在账本为 none/applied 时按 adopt 继续。
        CONNECTOR_LEDGER_STATUS=$($SSH "$SERVER" "docker exec juhe-ai-postgres psql -U juhe_ai -d juhe_ai -tAc \"select coalesce((select status from juhe_business.schema_migrations where revision = 37), 'none')\"" 2>/dev/null | tr -d '[:space:]' || true)
        case "$CONNECTOR_LEDGER_STATUS" in
          none|applied)
            CONNECTOR_MANIFEST_NAME=""
            printf '%s\n' "$CONNECTOR_DRYRUN_OUT" >&2
            echo "  dry-run 报告库已是新形状（exit 3，账本 revision 37=${CONNECTOR_LEDGER_STATUS}）：upgrade 将按 Satisfied adopt 该步骤，跳过 manifest。"
            ;;
          running)
            echo "[FAIL] dry-run 报告库已是新形状，但账本 revision 37 仍为 running（上次 Apply 提交后 Verify/记账未收尾）；按 adopt 继续会在停写后因无 manifest 失败。先查 schema_migrations.detail_json 与 accountconnector.Verify 失败项，修复数据契约违规后重跑；未停写。" >&2
            exit 1
            ;;
          *)
            echo "[FAIL] dry-run 报告库已是新形状，但无法读取 revision 37 账本状态（'${CONNECTOR_LEDGER_STATUS:-<empty>}'）；未停写。" >&2
            exit 1
            ;;
        esac
      elif [ "$CONNECTOR_DRYRUN_STATUS" -ne 0 ]; then
        printf '%s\n' "$CONNECTOR_DRYRUN_OUT" >&2
        echo "[FAIL] account-connector dry-run 失败；未停写、未改动数据。" >&2
        exit 1
      else
        BLOCKING_COUNT=$(printf '%s\n' "$CONNECTOR_DRYRUN_OUT" | sed -n 's/.*"blockingCount": *\([0-9]\{1,\}\).*/\1/p' | head -n 1)
        if [ -z "$BLOCKING_COUNT" ]; then
          printf '%s\n' "$CONNECTOR_DRYRUN_OUT" >&2
          echo "[FAIL] 无法解析 dry-run 输出的 blockingCount；按失败处理，未停写。" >&2
          exit 1
        fi
        if [ "$BLOCKING_COUNT" -ne 0 ]; then
          echo "[FAIL] dry-run 存在 $BLOCKING_COUNT 条阻塞差异，必须人工逐项决策后才能进入停写窗口；未停写。" >&2
          echo "       1) 在服务器编辑 $SERVER_DIR/data/app/data/$CONNECTOR_MANIFEST_NAME：把 block 项改为 map_to/set_prefix/add_exact_anchor/discard/keep_existing/replace_target" >&2
          echo "       1b) 批量决策（T255）：cd $SERVER_DIR && docker compose --profile tool run --rm --no-deps maintenance migrate-account-connector --decide-manifest --manifest-in /app/backend/data/$CONNECTOR_MANIFEST_NAME --decision entry-map=discard（批量允许表：entry-map/public-map=discard、nk-conflict=keep_existing；其余 kind 按 1) 逐项编辑）" >&2
          echo "       2) 重新执行：JUHE_AI_DEPLOY_CONNECTOR_MANIFEST=$CONNECTOR_MANIFEST_NAME ./deploy.sh upgrade" >&2
          exit 1
        fi
        DIFF_HASH=$(printf '%s\n' "$CONNECTOR_DRYRUN_OUT" | sed -n 's/.*"diffHash": *"\(sha256:[0-9a-f]*\)".*/\1/p' | head -n 1)
        echo "  dry-run 无阻塞差异（diffHash=${DIFF_HASH:-未知}），manifest 已写入 data/app/data/$CONNECTOR_MANIFEST_NAME。"
      fi
    fi
  fi

  state_start services_stopped backup_verified "$DEPLOY_RETRY_COMMAND" "cd $SERVER_DIR && docker compose start gateway jobs"
  # pipefail 必须保留：stop 失败时若只看 tail 退出码会假成功，随后仍以
  # --stop-write-confirmed 执行 Destructive 迁移，等于对着运行中的 writer 停写。
  STOP_CMD="set -o pipefail; cd $SERVER_DIR && $REMOTE_COMPOSE_ENV docker compose stop -t 30 gateway jobs 2>&1 | tail -1"
  if ! $SSH "$SERVER" "bash -c '$STOP_CMD'"; then
    echo "[FAIL] 服务器侧停写失败，发布中止（未执行升级，gateway/jobs 仍在运行）。" >&2
    exit 1
  fi
  state_complete services_stopped

  # 备份策略（2026-12-07 用户裁决：能不备份就不备份）：日常安全网 = 203 每日
  # 04:10 主动拉取的核心业务备份（7 份轮转），发布窗默认只对本次升级的待销毁
  # 目标（maintenance print-destructive-targets，随新镜像读 DestructiveTargets）
  # 做定向最小备份——to_regclass 过滤出库内现存表，pg_dump -Fc -t 逐表转储并
  # 经 pg_restore -l 核验；无现存目标即零备份直接放行。全量整库备份退化为显式
  # 授权通道：JUHE_AI_DEPLOY_FULL_BACKUP=1 时保留原 24h dump 校验/交互确认门。
  # 命令串不得出现单引号（$SSH 以 bash -c '<单引号包裹>' 执行）。
  state_start backup_verified migration_applied "$DEPLOY_RETRY_COMMAND" "cd $SERVER_DIR && docker compose start gateway jobs"
  echo "== 停写窗口备份策略（能不备份就不备份）=="
  echo "  安全网：203 每日 04:10 核心业务备份（账户/授权/路由/配置纳入，usage/stats 流水排除，7 份轮转）；本次升级默认只做定向最小备份。"
  if [ "${JUHE_AI_DEPLOY_FULL_BACKUP:-0}" = "1" ]; then
    echo "  全量备份模式（JUHE_AI_DEPLOY_FULL_BACKUP=1 显式授权）：整库 pg_dump 覆盖备份义务，建议命令："
    echo "    ssh $SERVER 'docker exec juhe-ai-postgres pg_dump -U juhe_ai -Fc juhe_ai > /opt/juhe-ai/backup/juhe_ai-pre-upgrade-\$(date +%Y%m%d-%H%M).dump'"
    if [ "${JUHE_AI_DEPLOY_BACKUP_CONFIRMED:-0}" = "1" ]; then
      # 非交互旁路（T184）：无人值守/管道场景 stdin 已被前置 ssh 吸走，交互 read
      # 会无限悬挂。旁路不降安全门槛——改为远端客观校验：backup/ 下最新的
      # juhe_ai-pre-upgrade-*.dump 须在 24h 内、非零大小，且经容器内 pg_restore -l
      # 可读（docker cp 进临时路径，postgres 镜像自带 pg_restore；宿主未必有客户端）。
      BACKUP_VERIFY_CMD="cd $SERVER_DIR && set -o pipefail; B=\$(ls -t backup/juhe_ai-pre-upgrade-*.dump 2>/dev/null | head -1); [ -n \"\$B\" ] && [ -s \"\$B\" ] && [ \$(( \$(date +%s) - \$(stat -c %Y \"\$B\") )) -lt 86400 ] && docker cp \"\$B\" juhe-ai-postgres:/tmp/deploy-backup-verify.dump >/dev/null && docker exec juhe-ai-postgres pg_restore -U juhe_ai -l /tmp/deploy-backup-verify.dump >/dev/null && docker exec juhe-ai-postgres rm -f /tmp/deploy-backup-verify.dump"
      if $SSH "$SERVER" "bash -c '$BACKUP_VERIFY_CMD'"; then
        echo "  非交互旁路：远端备份客观校验通过（存在、24h 内、pg_restore -l 可读）。"
      else
        echo "[FAIL] 非交互旁路校验失败：backup/ 下没有 24h 内可读的 juhe_ai-pre-upgrade-*.dump。请先完成备份（命令见上），或带有效备份重跑；gateway/jobs 保持停止，可手动 docker compose start gateway jobs 恢复。" >&2
        exit 1
      fi
    else
      printf "  已完成并验证可恢复备份？输入 YES 继续（其他输入中止，gateway/jobs 保持停止）："
      read -r ANSWER || ANSWER=""
      if [ "$ANSWER" != "YES" ]; then
        echo "[FAIL] 未确认备份，升级中止；gateway/jobs 保持停止，可手动 docker compose start gateway jobs 恢复。" >&2
        exit 1
      fi
    fi
  else
    # 镜像前缀以分号结束，须先执行，避免 if ! 只判断 export 的状态。
    TARGETED_BACKUP_CMD="cd $SERVER_DIR && set -a && . ./.env && set +a && set -o pipefail || exit 1; $REMOTE_COMPOSE_ENV TF=\$(mktemp) || exit 1; if ! docker compose --profile tool run --rm -T maintenance print-destructive-targets --dsn \"\$JUHE_AI_POSTGRES_URL\" > \"\$TF\"; then rm -f \"\$TF\"; echo \"[FAIL] print-destructive-targets 查询失败（含 --dsn 存在性过滤失败），定向备份中止；gateway/jobs 保持停止，可手动 docker compose start gateway jobs 恢复。\" >&2; exit 1; fi; N=0; TABLES=\"\"; while read -r S T C; do [ -n \"\$S\" ] && [ -n \"\$T\" ] || continue; N=\$((N+1)); TABLES=\"\$TABLES -t \$S.\$T\"; done < \"\$TF\"; rm -f \"\$TF\"; if [ \"\$N\" -eq 0 ]; then echo \"  定向备份策略：本次升级无现存待销毁目标，零备份直接放行（安全网：203 每日 04:10 核心业务备份）。\"; exit 0; fi; D=backup/juhe_ai-pre-upgrade-targeted-\$(date +%Y%m%d-%H%M).dump; echo \"  定向最小备份 \$N 张待销毁表 → \$D（全量备份须 JUHE_AI_DEPLOY_FULL_BACKUP=1 显式授权）\"; if ! docker exec juhe-ai-postgres pg_dump -U juhe_ai -Fc \$TABLES juhe_ai > \"\$D\" || [ ! -s \"\$D\" ]; then echo \"[FAIL] 定向 pg_dump 失败；gateway/jobs 保持停止，可手动 docker compose start gateway jobs 恢复。\" >&2; exit 1; fi; if ! docker cp \"\$D\" juhe-ai-postgres:/tmp/deploy-targeted-verify.dump >/dev/null || ! docker exec juhe-ai-postgres pg_restore -U juhe_ai -l /tmp/deploy-targeted-verify.dump >/dev/null || ! docker exec juhe-ai-postgres rm -f /tmp/deploy-targeted-verify.dump; then echo \"[FAIL] 定向备份 pg_restore -l 核验失败；gateway/jobs 保持停止，可手动 docker compose start gateway jobs 恢复。\" >&2; exit 1; fi; echo \"  定向备份完成并经 pg_restore -l 核验可读。\""
    if ! $SSH "$SERVER" "bash -c '$TARGETED_BACKUP_CMD'"; then
      echo "[FAIL] 定向备份失败（见上方远端输出）；gateway/jobs 保持停止，可手动 docker compose start gateway jobs 恢复，或改用 JUHE_AI_DEPLOY_FULL_BACKUP=1 走全量通道。" >&2
      exit 1
    fi
  fi
  state_complete backup_verified

  echo "== 执行 maintenance upgrade（账本编排；失败即中止且不拉起）=="
  state_start migration_applied services_started "$DEPLOY_RETRY_COMMAND" "$DEPLOY_RETRY_COMMAND"
  UPGRADE_CMD="cd $SERVER_DIR && set -a && . ./.env && set +a && $REMOTE_COMPOSE_ENV docker compose --profile tool run --rm maintenance upgrade --dsn \"\$JUHE_AI_POSTGRES_URL\" --secret \"\$JUHE_AI_SECRET\" --stop-write-confirmed --backup-confirmed"
  if [ -n "$CONNECTOR_MANIFEST_NAME" ]; then
    UPGRADE_CMD="$UPGRADE_CMD --manifest-in \"/app/backend/data/$CONNECTOR_MANIFEST_NAME\""
  fi
  if ! $SSH "$SERVER" "bash -c '$UPGRADE_CMD'"; then
    echo "[FAIL] upgrade 失败：gateway/jobs 保持停止。二选一：" >&2
    echo "       ① 重跑本命令前向续跑（账本断点，推荐）：./deploy.sh upgrade" >&2
    echo "       ② 恢复升级前备份后重试。" >&2
    exit 1
  fi

  echo "== 统计滚动前缀回填（停写窗口；upgrade 后、启动新二进制前）=="
  PREFIX_BACKFILL_CMD="cd $SERVER_DIR && set -a && . ./.env && set +a && $REMOTE_COMPOSE_ENV docker compose --profile tool run --rm maintenance backfill-usage-scope-prefix --dsn \"\$JUHE_AI_POSTGRES_URL\" --stop-write-confirmed"
  if ! $SSH "$SERVER" "bash -c '$PREFIX_BACKFILL_CMD'"; then
    echo "[FAIL] 统计前缀回填失败：gateway/jobs 保持停止。修复后重跑 backfill-usage-scope-prefix（见 docs/deploy/部署指南.md）；也可恢复升级前备份重试。" >&2
    exit 1
  fi

  echo "== 媒体统一价格存量换算（revision 26，幂等；upgrade 后、启动新二进制前）=="
  # 非对话媒体统一计费设计 §9.2/§9.3：manual-override 存量行的一次性换算。
  # 必须在 upgrade 之后（media_pricing_json 列已由加法相建出）与 gateway/jobs
  # 拉起之前执行；命令自身要求停写/备份确认并持有升级编排锁。无法自动换算的
  # 行保持 NULL 并在 manifest 的 manual_review 中列出，不阻断发布。
  MEDIA_MIGRATE_MANIFEST="/app/backend/data/media-pricing-\$(date +%Y%m%d-%H%M%S).json"
  MEDIA_MIGRATE_CMD="cd $SERVER_DIR && set -a && . ./.env && set +a && $REMOTE_COMPOSE_ENV docker compose --profile tool run --rm maintenance migrate-media-pricing --dsn \"\$JUHE_AI_POSTGRES_URL\" --stop-write-confirmed --backup-confirmed --manifest-out \"$MEDIA_MIGRATE_MANIFEST\""
  if ! $SSH "$SERVER" "bash -c '$MEDIA_MIGRATE_CMD'"; then
    echo "[FAIL] 媒体统一价格存量换算失败：gateway/jobs 仍保持停止。修复后重跑 migrate-media-pricing（见 docs/deploy/部署指南.md §9.4 第 5 步随窗幂等命令），成功后再拉起；也可恢复升级前备份重试。" >&2
    exit 1
  fi
  state_complete migration_applied

  echo "== 推进 latest 镜像别名（upgrade 成功即推进，防中断恢复用旧镜像）=="
  # T207 收口批实录（2026-11-13）：upgrade 中途失败（init/索引阻塞等）退出后
  # latest-* 仍指旧版本，操作者按提示手动 `docker compose up -d`（无
  # JUHE_AI_IMAGE_TAG，取 latest）会用旧二进制 fail-fast。别名在 upgrade 落库
  # 成功后立即推进——此后任何时点的手动/脚本拉起都拿到本次镜像；版本 tag 仍是
  # 不可变回滚锚点。失败仅告警不阻断（服务可用性优先，末尾成功路径会重试）。
  if ! tag_latest_image_aliases "${TARGETS[@]}"; then
    echo "[WARN] latest 别名推进失败：手动恢复前先执行 for p in ${TARGETS[*]}; do docker tag juhe-ai-single-server:${BUILD_VERSION}-\$p juhe-ai-single-server:latest-\$p; done" >&2
  fi

  echo "== 重建账户电路运行态索引（Redis namespace 变更后必需）=="
  INIT_CMD="set -a && . ./.env && set +a && $REMOTE_COMPOSE_ENV docker compose run --rm gateway -init-account-circuit-runtime-index"
  if ! $SSH "$SERVER" "bash -c 'cd $SERVER_DIR && set -o pipefail; $INIT_CMD'"; then
    echo "[FAIL] 电路索引重建失败：gateway 启动会 fail-fast。修复后重跑该命令再拉起。" >&2
    echo "       latest-* 别名已推进到本次版本，手动 docker compose up -d gateway jobs 即为新镜像。" >&2
    exit 1
  fi

  state_start services_started ready_verified "cd $SERVER_DIR && docker compose up -d gateway jobs" "cd $SERVER_DIR && docker compose start gateway jobs"
  RESUME_CMD="$REMOTE_COMPOSE_ENV docker compose up -d gateway jobs 2>&1 | tail -1"
  if ! $SSH "$SERVER" "bash -c 'cd $SERVER_DIR && set -o pipefail; $RESUME_CMD'"; then
    echo "[FAIL] 升级完成但拉起失败：ssh 到服务器 cd $SERVER_DIR 手动 docker compose up -d gateway jobs。" >&2
    exit 1
  fi
  state_complete services_started
  echo "== [4/6] 停写窗口升级完成，gateway/jobs 已拉起 =="
else
  if [ "$TARGET" = maintenance ]; then
    state_start artifacts_uploaded ready_verified "$DEPLOY_RETRY_COMMAND" "$DEFAULT_RECOVERY_COMMAND"
  else
    state_start services_started ready_verified "cd $SERVER_DIR && docker compose up -d ${UP_TARGETS[*]}" "$DEFAULT_RECOVERY_COMMAND"
  fi
  if [ ${#UP_TARGETS[@]} -gt 0 ]; then
    REMOTE_CMD="$REMOTE_CMD && docker compose up -d ${UP_TARGETS[*]} 2>&1 | tail -2"
  fi
  if ! $SSH "$SERVER" "bash -c '$REMOTE_CMD'"; then
    echo "[FAIL] 服务器侧 docker compose build/up 失败（上方为 tail 摘要），发布已中止，未继续后续步骤。" >&2
    echo "       完整错误：ssh 到服务器 cd $SERVER_DIR 后手动执行对应 compose 命令查看。" >&2
    exit 1
  fi
  if [ "$TARGET" != maintenance ]; then
    state_complete services_started
  fi
fi

if [ "$TARGET" = "maintenance" ]; then
  # 一次性 CLI 的镜像校验独立于常驻进程：维护窗口内 jobs 必须保持停止。
  # 覆盖 entrypoint 并禁止启动依赖，只读取新镜像二进制，不执行迁移。
  echo "== [5/6] maintenance 镜像内二进制闭环校验 =="
  CONTAINER_MD5=$($SSH "$SERVER" "cd $SERVER_DIR && $REMOTE_COMPOSE_ENV docker compose --profile tool run --rm --no-deps --entrypoint md5sum maintenance /usr/local/bin/juhe-ai-go-project" | awk '{print $1}')
  if [ "$CONTAINER_MD5" != "${LOCAL_MD5[maintenance]}" ]; then
    echo "[FAIL] maintenance 镜像内二进制与本地新编译不一致: 本地 ${LOCAL_MD5[maintenance]} vs 镜像 $CONTAINER_MD5" >&2
    exit 1
  fi
  echo "== [6/6] maintenance 镜像更新并校验完成；回填完成、恢复 gateway/jobs 后执行运行验证 =="
  tag_latest_image_aliases "${TARGETS[@]}"
  state_start ready_verified completed "$DEFAULT_RECOVERY_COMMAND" "$DEFAULT_RECOVERY_COMMAND"
  state_complete ready_verified
  CURRENT_PHASE=completed
  STATE_NEXT_PHASE=""
  STATE_NEXT_COMMAND=""
  STATE_RECOVERY_COMMAND=""
  write_release_state completed completed "" "" "" || true
  exit 0
fi

wait_release_ready() {
  local role=$1 port=3305 deadline=$((SECONDS + 300)) remaining result probe rc
  [ "$role" != gateway ] || port=3306
  # BUG-0301：精确比对 inspect 状态。curl 不带 -f，让 gateway 503 的组件状态也能参与诊断。
  probe="docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}no-healthcheck{{end}}' juhe-ai-go-$role && curl -q -s --noproxy '*' --max-time 5 -w '\n%{http_code}' http://127.0.0.1:$port/health"
  while (( (remaining = deadline - SECONDS) > 0 )); do
    # pipefail 保证即使收到完整正文，SSH/curl 非零退出也绝不放行。
    if result=$(timeout -s KILL "$((remaining < 20 ? remaining : 20))" $SSH "$SERVER" "$probe" 2>/dev/null |
        node "$SCRIPT_DIR/release-health.mjs" "$role" "$BUILD_VERSION" "$COMMIT" "$SCHEMA_REVISION"); then
      case "$result" in
        READY|READY\ *)
          if (( SECONDS >= deadline )); then result="就绪响应超过时限"; break; fi
          echo "  $role healthy，version=$BUILD_VERSION commit=$COMMIT schemaRevision=$SCHEMA_REVISION ready=true${result#READY}"
          return 0 ;;
        WAIT\ *) result=${result#WAIT } ;;
        *) echo "  [FAIL] $role 就绪验收失败：$result" >&2; return 1 ;;
      esac
    else
      rc=$?
      case "$rc" in
        255) result="SSH 连接失败" ;;
        124|137) result="探测命令超时或被终止" ;;
        7) result="curl 无法连接回环健康端口" ;;
        28) result="curl 请求超时" ;;
        *) result="探测失败（docker inspect/curl 或本地解析）" ;;
      esac
      result="$result exit=$rc"
    fi
    echo "  $role 等待就绪：$result"
    remaining=$((deadline - SECONDS))
    if (( remaining > 0 )); then sleep "$((remaining < 10 ? remaining : 10))"; fi
  done
  echo "  [FAIL] $role 5 分钟就绪验收超时：$result" >&2
  return 1
}

state_start ready_verified completed "cd $SERVER_DIR && bash verify-release.sh" "$DEFAULT_RECOVERY_COMMAND"
echo "== [5/6] 容器健康、构建身份、业务就绪与运行二进制校验 =="
for p in "${UP_TARGETS[@]}"; do
  if ! wait_release_ready "$p"; then
    if [ "${UPGRADE_MODE:-0}" = 1 ]; then
      echo "  升级已执行，latest 已提前推进。先核对库兼容性，禁止直接拉起旧写者。" >&2
    else
      echo "  服务已拉起，latest 尚未推进。按部署指南 §9 核实兼容性后修复或用上一发布版本回滚。" >&2
    fi
    exit 1
  fi
  CONTAINER_MD5=$($SSH "$SERVER" "docker exec juhe-ai-go-$p md5sum /usr/local/bin/juhe-ai-go-project" | awk '{print $1}')
  if [ "$CONTAINER_MD5" != "${LOCAL_MD5[$p]}" ]; then
    echo "  [FAIL] $p 容器内二进制与本地新编译不一致: 本地 ${LOCAL_MD5[$p]} vs 容器 $CONTAINER_MD5" >&2
    exit 1
  fi
  echo "  $p healthy，容器内二进制 md5 闭环一致"
  # 前端闭环：本次发布重建了前端时，容器内实际提供服务的前端必须就是刚上传的产物
  # （宿主目录更新但镜像未重烤 = 线上依旧是旧前端，正是本门禁要消灭的漏发形态）。
  if [ "$p" = "gateway" ] && [ "$FRONTEND_REBUILD" = "1" ]; then
    CONTAINER_DIST_ID=$($SSH "$SERVER" "docker exec juhe-ai-go-gateway cat /app/frontend/dist/build-info.json" \
      | sed -n 's/.*"buildId"[[:space:]]*:[[:space:]]*"\([0-9a-f]\{40\}\)".*/\1/p')
    if [ "$CONTAINER_DIST_ID" != "$(git rev-parse HEAD)" ]; then
      echo "  [FAIL] gateway 容器内前端 buildId=$CONTAINER_DIST_ID 与本次构建的 HEAD 不一致，前端未随镜像生效。" >&2
      echo "         回滚：服务器 build/frontend-dist.bak-* 恢复后重新 docker compose build gateway && up -d gateway。" >&2
      exit 1
    fi
    echo "  gateway 容器内前端 buildId 闭环一致（$CONTAINER_DIST_ID）"
  fi
done

CODE=$(curl -fsS --ssl-no-revoke -o /dev/null -w '%{http_code}' --max-time 15 "$HEALTH_URL" || true)
if [ "$CODE" != "200" ]; then
  echo "[FAIL] 公网健康检查 $HEALTH_URL 返回 $CODE（期望 200）" >&2
  exit 1
fi
echo "== [6/6] 发布后验证（容器状态 + 健康检查）=="
$SSH "$SERVER" "cat > $SERVER_DIR/verify-release.sh && chmod 0755 $SERVER_DIR/verify-release.sh" < "$SCRIPT_DIR/verify-release.sh"
if ! $SSH "$SERVER" "cd $SERVER_DIR && bash verify-release.sh"; then
  echo "[FAIL] 发布后验证未通过（脚本输出见上；分诊要点：容器状态 / 健康检查 / 关键 env）。" >&2
  echo "       发布产物本身已完成 build+up，按验证输出定位问题后重跑：ssh 到服务器 cd $SERVER_DIR && bash verify-release.sh" >&2
  exit 1
fi

tag_latest_image_aliases "${TARGETS[@]}"

state_complete ready_verified
CURRENT_PHASE=completed
STATE_NEXT_COMMAND=""
STATE_RECOVERY_COMMAND=""
write_release_state completed completed "" "" "" || true

echo "== 发布完成：${TARGETS[*]}，公网健康 $CODE，发布后验证通过 =="
echo "提示：存量库上的 maintenance --ensure-schema / seed 必须在停写窗口内、拉起前执行（deploy.sh upgrade 已按此顺序内置账本 upgrade）；发布后勿在写者运行时补跑，漂移核验用只读 maintenance upgrade --dry-run 或 /health schemaRevision。含删列等破坏性收敛的 ensure 步骤同样只在停写窗内执行——窗口纪律见 docs/deploy/部署指南.md §9.2。"
