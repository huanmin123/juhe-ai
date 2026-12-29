#!/usr/bin/env bash
# T432 / P0-03：deploy.sh 构建身份分支回归。
# 从 deploy.sh 抽取同源构建身份代码，在临时目录中用 git 桩运行，不创建仓库 tag。
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
DEPLOY_SH="$SCRIPT_DIR/../docker/single-server/deploy.sh"
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
BIN="$WORK/bin"
mkdir -p "$BIN"

cat > "$BIN/git" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
case "${1:-}" in
  rev-parse)
    case "${2:-}" in
      --short) printf '%s\n' abc1234 ;;
      -q) [ "${MOCK_TAG_EXISTS:-0}" = 1 ] ;;
      refs/tags/*^{commit}) printf '%s\n' "${MOCK_TAG_COMMIT:-abc1234}" ;;
      *) printf '%s\n' abc1234 ;;
    esac
    ;;
  describe)
    if [ "${MOCK_HEAD_TAG:-}" ]; then printf '%s\n' "$MOCK_HEAD_TAG"; else exit 0; fi
    ;;
  status)
    [ "${MOCK_DIRTY:-0}" = 1 ] && printf ' M backend-go/shared/contracts/project.go\n'
    ;;
  tag)
    printf '%s\n' "tag $*" >> "${MOCK_GIT_LOG:?}"
    ;;
  *) exit 97 ;;
esac
STUB
chmod +x "$BIN/git"

IDENTITY_BLOCK=$(sed -n '/^COMMIT=$(git rev-parse --short HEAD)$/,/^GO_LDFLAGS=/p' "$DEPLOY_SH" | sed '$d')
[ -n "$IDENTITY_BLOCK" ] || { echo '[FAIL] 未抽取构建身份代码块' >&2; exit 1; }

run_case() {
  local name=$1 expected_status=$2 expected_version=$3
  shift 3
  local output status
  set +e
  output=$(env PATH="$BIN:/usr/bin:/bin" MOCK_GIT_LOG="$WORK/$name.log" "$@" bash -c "$IDENTITY_BLOCK; printf 'BUILD_VERSION=%s\n' \"\$BUILD_VERSION\"" 2>&1)
  status=$?
  set -e
  if [ "$status" -ne "$expected_status" ]; then
    printf '[FAIL] %s status=%s expected=%s\n%s\n' "$name" "$status" "$expected_status" "$output" >&2
    exit 1
  fi
  if [ -n "$expected_version" ]; then
    printf '%s\n' "$output" | grep -q "BUILD_VERSION=$expected_version" || { echo "[FAIL] $name version 不符" >&2; printf '%s\n' "$output" >&2; exit 1; }
  fi
}

run_case clean-dev 0 dev-abc1234 env -u JUHE_AI_RELEASE_VERSION -u ALLOW_DIRTY_BUILD MOCK_DIRTY=0 MOCK_HEAD_TAG=
run_case dirty-dev 0 dev-abc1234-dirty env -u JUHE_AI_RELEASE_VERSION -u ALLOW_DIRTY_BUILD MOCK_DIRTY=1 MOCK_HEAD_TAG=
run_case clean-semver 0 v2.3.4 env JUHE_AI_RELEASE_VERSION=v2.3.4 MOCK_DIRTY=0 MOCK_HEAD_TAG= MOCK_TAG_EXISTS=0
run_case dirty-semver-blocked 1 '' env JUHE_AI_RELEASE_VERSION=v2.3.4 MOCK_DIRTY=1 MOCK_HEAD_TAG= ALLOW_DIRTY_BUILD=0
run_case invalid-semver 1 '' env JUHE_AI_RELEASE_VERSION=v2 MOCK_DIRTY=0 MOCK_HEAD_TAG=
run_case conflicting-tag 1 '' env JUHE_AI_RELEASE_VERSION=v2.3.4 MOCK_DIRTY=0 MOCK_HEAD_TAG= MOCK_TAG_EXISTS=1 MOCK_TAG_COMMIT=deadbee

grep -q 'tag v2.3.4 HEAD' "$WORK/clean-semver.log" || { echo '[FAIL] clean semver 未验证本地 tag 分支' >&2; exit 1; }
echo 'deploy build identity regression passed: clean/dirty/dev/semver/invalid/conflicting-tag branches'
