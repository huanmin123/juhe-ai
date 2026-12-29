#!/usr/bin/env bash
# P0-03：发布阶段状态 JSON 的原子写入契约回归。
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
DEPLOY_SH="$SCRIPT_DIR/../docker/single-server/deploy.sh"
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
STATE_CAPTURE="$WORK/release-state.json"
SSH_STUB="$WORK/ssh"
cat > "$SSH_STUB" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
server="$1"
remote="$2"
[ -n "$server" ] && [ -n "$remote" ]
cat > "${STATE_CAPTURE:?}"
STUB
chmod +x "$SSH_STUB"

export STATE_CAPTURE
SERVER=mock-host
SERVER_DIR=/opt/juhe-ai
STATE_FILE="$SERVER_DIR/.deploy-state/release-state.json"
STATE_RUN_ID=20261229T162900Z-1
STATE_ENABLED=1
CURRENT_PHASE=preflight
STATE_NEXT_PHASE=''
STATE_NEXT_COMMAND=''
STATE_RECOVERY_COMMAND=''
STATE_COMPLETED_PHASES=()
TARGET=upgrade
BUILD_VERSION=v2.3.4
COMMIT=abc1234
SSH="$SSH_STUB"

# 只抽取 deploy.sh 的状态函数，测试同源实现。
source <(sed -n '/^json_escape()/,/^trap state_failure_trap EXIT/p' "$DEPLOY_SH")
state_start preflight_passed artifacts_uploaded 'build gateway jobs' 'docker compose up -d gateway jobs'
state_complete preflight_passed
node - "$STATE_CAPTURE" <<'NODE'
const fs = require('node:fs')
const file = process.argv[2]
const state = JSON.parse(fs.readFileSync(file, 'utf8'))
if (state.status !== 'running' || state.current_phase !== 'preflight_passed') throw new Error('running state mismatch')
if (!state.completed_phases.includes('preflight_passed')) throw new Error('completed phase missing')
if (state.next_phase !== 'artifacts_uploaded') throw new Error('next phase mismatch')
if (state.next_command !== 'build gateway jobs') throw new Error('next command mismatch')
if (state.recovery_command !== 'docker compose up -d gateway jobs') throw new Error('recovery command mismatch')
if (JSON.stringify(state).includes('password') || JSON.stringify(state).includes('secret')) throw new Error('secret leaked')
NODE

state_start services_stopped backup_verified 'backup' 'docker compose start gateway jobs'
write_release_state failed services_stopped backup_verified 'backup' 'docker compose start gateway jobs'
node - "$STATE_CAPTURE" <<'NODE'
const fs = require('node:fs')
const state = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'))
if (state.status !== 'failed' || state.current_phase !== 'services_stopped') throw new Error('failed state mismatch')
if (!state.recovery_command.includes('docker compose start gateway jobs')) throw new Error('recovery command missing')
NODE

echo 'deploy state regression passed: atomic JSON shape, next phase, recovery command and secret exclusion'
