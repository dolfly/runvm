#!/bin/sh
# runvm-mcp.sh — minimal harness to drive a locally built runvm over its HTTP
# MCP endpoint. One instance per verification run, always on the loopback.
#
# Requires: ./bin/runvm (from `make build-plain` or `make build`), curl.
# State: a `.runvm-mcp.state` file (PORT, PID and DIR) next to this script.
#
# Commands:
#   start [--port N] [--policy allow|ask] [--dir D]
#        start `runvm http` on 127.0.0.1, print PORT, PID and DIR, write state.
#        --dir D sets RUNVM_RESOURCES_DIR and RUNVM_DATA_DIR (default: a
#        disposable dir under ${TMPDIR:-/tmp}).
#   rpc '<json>'          one JSON-RPC request to the running server.
#   resource '<uri>'      read a runvm:// resource (text) via resources/read.
#   healthz               GET /healthz.
#   doctor                run `runvm doctor` (self-check; no server needed).
#   stop                  stop the server this harness started.

set -eu

here="$(cd "$(dirname "$0")" && pwd)"
state="$here/.runvm-mcp.state"
bin="${RUNVM_BIN:-$here/../../bin/runvm}"

usage() {
  sed -n '2,20p' "$0"
  exit "${1:-0}"
}

free_port() {
  # Ask the OS for a free loopback port, closing it before runvm re-binds.
  python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()' 2>/dev/null \
    || printf '%s' "$((20000 + ($$ % 20000)))"
}

# start [--port N] [--policy allow|ask] [--dir D]
start() {
  port=""
  policy="allow"
  dir=""
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --port) port="$2"; shift 2 ;;
      --policy) policy="$2"; shift 2 ;;
      --dir) dir="$2"; shift 2 ;;
      *) echo "start: unknown arg $1" >&2; exit 2 ;;
    esac
  done
  [ -x "$bin" ] || { echo "start: $bin not built (run: make build-plain)" >&2; exit 1; }
  [ -z "$dir" ] && dir="$(mktemp -d "${TMPDIR:-/tmp}/runvm-verify-XXXXXX")"
  [ -z "$port" ] && port="$(free_port)"
  # Loopback needs no token; the policy default is lifted to `allow` so the
  # write path (runvm_write) runs in one shot instead of minting an approval.
  RUNVM_RESOURCES_DIR="$dir/resources" \
  RUNVM_DATA_DIR="$dir/data" \
  RUNVM_POLICY_DEFAULT="$policy" \
    "$bin" http -addr "127.0.0.1:$port" >"$dir/server.log" 2>&1 &
  pid=$!
  # Wait for the readiness line before declaring the server up.
  i=0
  while [ "$i" -lt 100 ]; do
    if grep -q 'MCP over HTTP' "$dir/server.log" 2>/dev/null; then
      break
    fi
    if ! kill -0 "$pid" 2>/dev/null; then
      echo "start: server exited early" >&2
      cat "$dir/server.log" >&2
      exit 1
    fi
    sleep 0.1
    i=$((i + 1))
  done
  grep -q 'MCP over HTTP' "$dir/server.log" || { echo "start: server did not become ready" >&2; cat "$dir/server.log" >&2; exit 1; }
  printf 'PORT=%s\nPID=%s\nDIR=%s\n' "$port" "$pid" "$dir" > "$state"
  echo "PORT=$port PID=$pid DIR=$dir"
}

load() {
  [ -f "$state" ] || { echo "not started (run: $0 start)" >&2; exit 1; }
  . "$state"
}

rpc() {
  load
  curl -fsS -X POST "http://127.0.0.1:$PORT/mcp" \
    -H 'Content-Type: application/json' \
    -d "$1"
  echo
}

resource() {
  rpc "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"resources/read\",\"params\":{\"uri\":\"$1\"}}"
}

healthz() {
  load
  curl -fsS "http://127.0.0.1:$PORT/healthz"
  echo
}

doctor() {
  "$bin" doctor
}

stop() {
  load || exit 0
  # Kill only the PID this harness started (never by name).
  [ -n "${PID:-}" ] && kill "$PID" 2>/dev/null || true
  rm -f "$state"
  echo "stopped pid=$PID dir=$DIR"
}

cmd="${1:-}"
shift 2>/dev/null || true
case "$cmd" in
  start) start "$@" ;;
  rpc) rpc "$@" ;;
  resource) resource "$@" ;;
  healthz) healthz ;;
  doctor) doctor ;;
  stop) stop ;;
  help|-h|--help) usage 0 ;;
  *) usage 2 ;;
esac
