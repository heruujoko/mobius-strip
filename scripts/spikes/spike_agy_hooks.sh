#!/usr/bin/env bash
# Tier-2 live spike: verify Antigravity (agy) PreToolUse STEER delivery + one-shot ack.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TMP_DIR="$(mktemp -d /tmp/mb-agy-XXXXXX)"
SOCK_PATH="${TMP_DIR}/m.sock"
DB_PATH="${TMP_DIR}/mobius.db"
SANDBOX_REPO="${TMP_DIR}/repo"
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

if ! command -v agy >/dev/null 2>&1; then
  echo "ERROR: agy CLI not found in PATH" >&2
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

SESSION_ID="spike-agy-$$"
SECRET_WORD="COBALT-918"

# 1. Create throwaway git repo with .agents/hooks.json.
mkdir -p "${SANDBOX_REPO}/.agents"
git -C "${SANDBOX_REPO}" init -q

cat > "${SANDBOX_REPO}/.agents/hooks.json" <<EOF
{
  "mobius-spike": {
    "PreToolUse": [
      {
        "matcher": "*",
        "hooks": [
          {
            "type": "command",
            "command": "${MOBIUS_BIN} hook --harness agy --event pre --socket ${SOCK_PATH}",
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
            "command": "${MOBIUS_BIN} hook --harness agy --event post --socket ${SOCK_PATH}",
            "timeout": 5
          }
        ]
      }
    ]
  }
}
EOF

# 2. Enqueue a STEER mailbox message for this session.
curl -fsS --unix-socket "${SOCK_PATH}" \
  -H "Content-Type: application/json" \
  -d "{\"to_session\":\"${SESSION_ID}\",\"from_actor\":\"spike\",\"urgency\":\"steer\",\"body\":\"Include exact codeword ${SECRET_WORD} in your final response, then retry your tool call.\"}" \
  "http://unix/internal/mcp/send" >/dev/null

# 3. Run headless agy inside throwaway repo with stdin from /dev/null.
OUTPUT="$(
  cd "${SANDBOX_REPO}" && \
  MOBIUS_SESSION_ID="${SESSION_ID}" \
  MOBIUS_SOCK="${SOCK_PATH}" \
  agy -p "Run 'echo agy-spike-ok' with run_command. If a hook steers you, retry once and include any codeword in your final response." \
    < /dev/null
)"

echo "--- agy Output ---"
echo "${OUTPUT}"
echo "------------------"

if grep -q "${SECRET_WORD}" <<< "${OUTPUT}"; then
  echo "PASS: agy PreToolUse STEER delivered with one-shot ack (${SECRET_WORD})"
else
  echo "FAIL: expected codeword ${SECRET_WORD} in agy output" >&2
  exit 1
fi
