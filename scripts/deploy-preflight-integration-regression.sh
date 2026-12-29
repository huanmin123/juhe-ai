#!/usr/bin/env bash
# P0-03：deploy.sh 集成门禁回归。
# 只让远端 preflight 失败，验证 host-init/build/upload/stop/up 均未开始。
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
FIXTURE="$WORK/repo"
mkdir -p "$FIXTURE/docker/single-server" "$FIXTURE/mock-bin"
cp "$SCRIPT_DIR/../docker/single-server/deploy.sh" "$FIXTURE/docker/single-server/deploy.sh"
cp "$SCRIPT_DIR/../docker/single-server/release-preflight.sh" "$FIXTURE/docker/single-server/release-preflight.sh"
chmod +x "$FIXTURE/docker/single-server/deploy.sh" "$FIXTURE/docker/single-server/release-preflight.sh"

cat > "$FIXTURE/mock-bin/ssh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
while (($#)); do
  case "$1" in -i|-o) shift 2 ;; *) break ;; esac
done
server="$1"
remote="$2"
printf '%s\n' "$remote" >> "${DEPLOY_INTEGRATION_LOG:?}"
case "$remote" in
  *"bash -s --"*) cat >/dev/null; exit 1 ;;
  *) echo "unexpected remote side effect before preflight: $remote" >&2; exit 2 ;;
esac
STUB
chmod +x "$FIXTURE/mock-bin/ssh"

export DEPLOY_INTEGRATION_LOG="$WORK/remote.log"
set +e
PATH="$FIXTURE/mock-bin:/usr/bin:/bin" JUHE_AI_DEPLOY_SERVER=test-user@test-host \
  bash "$FIXTURE/docker/single-server/deploy.sh" maintenance >"$WORK/stdout" 2>"$WORK/stderr"
status=$?
set -e
[ "$status" -ne 0 ] || { echo '[FAIL] preflight 失败时 deploy.sh 不应通过' >&2; exit 1; }
grep -q '发布前 preflight 未通过' "$WORK/stderr" || { cat "$WORK/stderr" >&2; exit 1; }
! grep -Eq 'host-init|docker compose build|docker compose up|docker compose stop|go build|tar ' "$DEPLOY_INTEGRATION_LOG" || {
  echo '[FAIL] preflight 失败后出现副作用命令' >&2
  cat "$DEPLOY_INTEGRATION_LOG" >&2
  exit 1
}

echo 'deploy preflight integration regression passed: failed preflight blocks host-init/build/upload/stop/up'
