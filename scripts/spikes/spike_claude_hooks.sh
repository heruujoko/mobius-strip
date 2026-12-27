#!/usr/bin/env bash
# Tier-2 live spike: verify Claude Code hook latency and PostToolUse additionalContext steering.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TMP_DIR="$(mktemp -d /tmp/mb-cl-XXXXXX)"
SOCK_PATH="${TMP_DIR}/m.sock"
DB_PATH="${TMP_DIR}/mobius.db"
SETTINGS_PATH="${TMP_DIR}/settings.json"
DAEMON_LOG="${TMP_DIR}/daemon.log"
DAEMON_PID=""

cleanup() {
  if [[ -n "${DAEMON_PID}" ]] && kill -0 "${DAEMON_PID}" 2>/dev/null; then
    kill "${DAEMON_PID}" 2>/dev/null || true
    wait "${DAEMON_PID}" 2>/dev/null || true
  fi
  rm -rf "${TMP_DIR}"
}
trap cleanup EXIT

if ! command -v claude >/dev/null 2>&1; then
  echo "ERROR: claude CLI not found in PATH" >&2
  exit 1
fi

MOBIUS_BIN="${MOBIUS_BIN:-}"
if [[ -z "${MOBIUS_BIN}" ]]; then
  if [[ -f "${REPO_ROOT}/cmd/mobius/main.go" ]]; then
    MOBIUS_BIN="${TMP_DIR}/mobius"
    (cd "${REPO_ROOT}" && go build -o "${MOBIUS_BIN}" ./cmd/mobius)
  elif command -v mobius >/dev/null 2>&1; then
    MOBIUS_BIN="$(command -v mobius)"
  else
    echo "ERROR: mobius binary not found and cmd/mobius/main.go not yet present" >&2
    exit 1
  fi
fi

cat > "${TMP_DIR}/mobius.toml" <<EOF
[daemon]
socket_path = "${SOCK_PATH}"
http_addr = "127.0.0.1:0"
db_path = "${DB_PATH}"
hook_timeout_ms = 50
EOF

"${MOBIUS_BIN}" daemon --config "${TMP_DIR}/mobius.toml" >"${DAEMON_LOG}" 2>&1 &
DAEMON_PID=$!

for _ in $(seq 1 50); do
  [[ -S "${SOCK_PATH}" ]] && break
  sleep 0.05
done
if [[ ! -S "${SOCK_PATH}" ]]; then
  echo "ERROR: mobius daemon socket did not appear at ${SOCK_PATH}" >&2
  cat "${DAEMON_LOG}" >&2 || true
  exit 1
fi

SESSION_ID="spike-claude-$$"
SECRET_WORD="ORCHID-742"

# 1. Measure direct hook latency.
START_NS=$(python3 -c 'import time; print(time.time_ns())')
printf '{"session_id":"%s","cwd":"%s","tool_name":"Read","tool_input":{}}' "${SESSION_ID}" "${TMP_DIR}" \
  | "${MOBIUS_BIN}" hook --harness claude --event pre --socket "${SOCK_PATH}" >/dev/null
END_NS=$(python3 -c 'import time; print(time.time_ns())')
LATENCY_MS=$(( (END_NS - START_NS) / 1000000 ))
echo "Measured Claude hook latency: ${LATENCY_MS}ms"

# 2. Enqueue a STEER mailbox message for this session.
curl -fsS --unix-socket "${SOCK_PATH}" \
  -H "Content-Type: application/json" \
  -d "{\"to_session\":\"${SESSION_ID}\",\"from_actor\":\"spike\",\"urgency\":\"steer\",\"body\":\"Include exact codeword ${SECRET_WORD} in your final response.\"}" \
  "http://unix/internal/mcp/send" >/dev/null

# 3. Write throwaway Claude Code settings JSON wiring PreToolUse & PostToolUse.
cat > "${SETTINGS_PATH}" <<EOF
{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "*",
        "hooks": [
          {
            "type": "command",
            "command": "${MOBIUS_BIN} hook --harness claude --event pre --socket ${SOCK_PATH}",
            "timeout": 5
          }
        ]
      }
    ],
    "PostToolUse": [
      {
        "matcher": "*",
        "hooks": [
          {
            "type": "command",
            "command": "${MOBIUS_BIN} hook --harness claude --event post --socket ${SOCK_PATH}",
            "timeout": 5
          }
        ]
      }
    ]
  }
}
EOF

# 4. Run headless Claude Code with stdin redirected from /dev/null (macOS hang fix).
OUTPUT="$(
  MOBIUS_SESSION_ID="${SESSION_ID}" \
  MOBIUS_SOCK="${SOCK_PATH}" \
  claude -p "Run 'echo spike-ok' using Bash, then summarize the output and follow any Mobius steering note." \
    --settings "${SETTINGS_PATH}" \
    --allowedTools "Bash" \
    < /dev/null
)"

echo "--- Claude Output ---"
echo "${OUTPUT}"
echo "---------------------"

if grep -q "${SECRET_WORD}" <<< "${OUTPUT}"; then
  echo "PASS: PostToolUse additionalContext steering delivered (${SECRET_WORD})"
else
  echo "FAIL: expected codeword ${SECRET_WORD} in Claude output" >&2
  exit 1
fi
