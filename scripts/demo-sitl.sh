#!/bin/sh
set -eu

if [ -z "${BBNAV_BIN:-}" ]; then
  if [ -z "${BBSTACK_DIR:-}" ] || [ ! -d "$BBSTACK_DIR" ]; then
    echo "demo:sitl requires BBSTACK_DIR pointing to a boxbotix/bbstack checkout (pinned @ 327a2f1549f6e274d1e0d1c8db49c453cfb7ab5b)." >&2
    echo "For a standalone pure-Go swarm without Rust, run 'task demo:mock-sitl'. See docs/BBSTACK_SITL.md." >&2
    exit 1
  fi
  (cd "$BBSTACK_DIR" && cargo build --release -p bbnav)
  BBNAV_BIN="${CARGO_TARGET_DIR:-$BBSTACK_DIR/target}/release/bbnav"
fi

UI_DIR="${UI_DIR:-ui/build}"
if [ ! -f "$UI_DIR/index.html" ]; then
  npm --prefix ui run build
fi

if [ -z "${BBOPS_BIN:-}" ]; then
  mkdir -p bin
  GOTOOLCHAIN=auto go build -ldflags "-X main.version=${VERSION:-dev} -X main.commit=${COMMIT:-unknown}" -o bin/bbops ./cmd/bbops
  BBOPS_BIN="./bin/bbops"
fi

if [ -z "${BRIDGE_BIN:-}" ]; then
  mkdir -p bin
  GOTOOLCHAIN=auto go build -ldflags "-X main.version=${VERSION:-dev} -X main.commit=${COMMIT:-unknown}" -o bin/bbops-mock-sitl ./cmd/bbops-mock-sitl
  BRIDGE_BIN="./bin/bbops-mock-sitl"
fi

SITL_UDP="${SITL_UDP:-127.0.0.1:14551}"
BBOPS_UDP_PORT="${BBOPS_UDP_PORT:-14550}"
VEHICLES="${VEHICLES:-quad,rover,boat}"
SYSID_BASE="${SYSID_BASE:-1}"
DATA_DIR="${DATA_DIR:-.bbops/sitl-data}"

SITL_PID=""
BRIDGE_PID=""
BBOPS_PID=""
CLEANED=0

cleanup() {
  if [ "$CLEANED" -eq 1 ]; then
    return
  fi
  CLEANED=1
  for pid in "$BBOPS_PID" "$BRIDGE_PID" "$SITL_PID"; do
    if [ -n "$pid" ]; then
      kill "$pid" 2>/dev/null || true
    fi
  done
  for pid in "$BBOPS_PID" "$BRIDGE_PID" "$SITL_PID"; do
    if [ -n "$pid" ]; then
      wait "$pid" 2>/dev/null || true
    fi
  done
}

trap cleanup EXIT
trap 'cleanup; exit 130' INT
trap 'cleanup; exit 143' TERM

echo "Starting bbnav sitl ($VEHICLES, sysid_base=$SYSID_BASE) on $SITL_UDP ..."
"$BBNAV_BIN" sitl --vehicles "$VEHICLES" --sysid-base "$SYSID_BASE" --mavlink-udp "$SITL_UDP" &
SITL_PID=$!

echo "Starting bbops-mock-sitl discovery bridge ($SITL_UDP <-> 127.0.0.1:$BBOPS_UDP_PORT) ..."
"$BRIDGE_BIN" -bridge-sitl "$SITL_UDP" -target "127.0.0.1:$BBOPS_UDP_PORT" &
BRIDGE_PID=$!

echo "Starting bbops host (UI=$UI_DIR, MAVLink UDP=127.0.0.1:$BBOPS_UDP_PORT) ..."
"$BBOPS_BIN" -ui-dir "$UI_DIR" -data-dir "$DATA_DIR" -mavlink-udp-port "$BBOPS_UDP_PORT" &
BBOPS_PID=$!

set +e
wait "$BBOPS_PID"
rc=$?
set -e
BBOPS_PID=""
exit "$rc"
