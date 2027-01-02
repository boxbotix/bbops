#!/bin/sh
set -eu

DEMO_MODE="${DEMO_MODE:-sitl}"
case "$DEMO_MODE" in
  sitl|mock-sitl) ;;
  *)
    echo "demo-sitl: unsupported DEMO_MODE '$DEMO_MODE' (want 'sitl' or 'mock-sitl')." >&2
    exit 1
    ;;
esac

if [ "$DEMO_MODE" = "sitl" ] && [ -z "${BBNAV_BIN:-}" ]; then
  SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
  REPO_ROOT=$(CDPATH= cd -- "$SCRIPT_DIR/.." && pwd)
  SWARM_GO="$REPO_ROOT/internal/mocksitl/swarm.go"
  PINNED_BBSTACK_SHA=$(sed -n 's/^[[:space:]]*UpstreamBBStackCommit[[:space:]]*=[[:space:]]*"\([0-9a-f]\{40\}\)"$/\1/p' "$SWARM_GO" 2>/dev/null || true)
  if [ -z "$PINNED_BBSTACK_SHA" ]; then
    echo "demo:sitl: failed to extract 40-char UpstreamBBStackCommit from $SWARM_GO" >&2
    exit 1
  fi
  if [ -z "${BBSTACK_DIR:-}" ] || [ ! -d "$BBSTACK_DIR" ]; then
    echo "demo:sitl requires BBSTACK_DIR pointing to a boxbotix/bbstack checkout (pinned @ $PINNED_BBSTACK_SHA)." >&2
    echo "For a standalone pure-Go swarm without Rust, run 'task demo:mock-sitl'. See docs/BBSTACK_SITL.md." >&2
    exit 1
  fi
  BBSTACK_HEAD=$(git -C "$BBSTACK_DIR" rev-parse --verify HEAD 2>/dev/null || true)
  if [ -z "$BBSTACK_HEAD" ]; then
    echo "demo:sitl: warning: could not resolve git HEAD in BBSTACK_DIR ($BBSTACK_DIR); pinned UpstreamBBStackCommit is $PINNED_BBSTACK_SHA." >&2
  elif [ "$BBSTACK_HEAD" != "$PINNED_BBSTACK_SHA" ]; then
    echo "demo:sitl: warning: BBSTACK_DIR HEAD ($BBSTACK_HEAD) differs from pinned UpstreamBBStackCommit ($PINNED_BBSTACK_SHA); building checked-out revision." >&2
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
HTTP_PORT="${HTTP_PORT:-}"
SYSID_BASE="${SYSID_BASE:-1}"
if [ "$DEMO_MODE" = "mock-sitl" ]; then
  VEHICLES="${VEHICLES:-3}"
  HZ="${HZ:-20}"
  START_SYSID="${START_SYSID:-$SYSID_BASE}"
  DATA_DIR="${DATA_DIR:-.bbops/mock-sitl-data}"
else
  VEHICLES="${VEHICLES:-quad,rover,boat}"
  DATA_DIR="${DATA_DIR:-.bbops/sitl-data}"
fi

RESOLVED_TILES_DIR=""
if [ "${TILES_DIR+x}" = "x" ]; then
  if [ -n "$TILES_DIR" ]; then
    RESOLVED_TILES_DIR="$TILES_DIR"
  fi
elif [ -d ".bbops/tiles" ] && [ ! -L ".bbops/tiles" ]; then
  RESOLVED_TILES_DIR=".bbops/tiles"
fi

STATE_DIR=$(mktemp -d "${TMPDIR:-/tmp}/bbops-demo-sitl.XXXXXX")
FIFO="$STATE_DIR/events.fifo"
mkfifo "$FIFO"
exec 3<>"$FIFO"

SITL_WATCH_PID=""
BRIDGE_WATCH_PID=""
MOCK_WATCH_PID=""
BBOPS_WATCH_PID=""
CLEANED=0

stop_role() {
  role="$1"
  watch_pid="$2"
  pid=""
  if [ -f "$STATE_DIR/$role.pid" ]; then
    pid=$(cat "$STATE_DIR/$role.pid" 2>/dev/null || true)
  fi
  if [ -n "$pid" ]; then
    kill "$pid" 2>/dev/null || true
  fi
  if [ -n "$watch_pid" ]; then
    kill "$watch_pid" 2>/dev/null || true
  fi
}

cleanup() {
  if [ "$CLEANED" -eq 1 ]; then
    return
  fi
  CLEANED=1
  stop_role bbops "$BBOPS_WATCH_PID"
  stop_role mock-sitl "$MOCK_WATCH_PID"
  stop_role bridge "$BRIDGE_WATCH_PID"
  stop_role sitl "$SITL_WATCH_PID"
  for pid in "$BBOPS_WATCH_PID" "$MOCK_WATCH_PID" "$BRIDGE_WATCH_PID" "$SITL_WATCH_PID"; do
    if [ -n "$pid" ]; then
      wait "$pid" 2>/dev/null || true
    fi
  done
  exec 3>&- 2>/dev/null || true
  rm -rf "$STATE_DIR"
}

trap cleanup EXIT
trap 'cleanup; exit 130' INT
trap 'cleanup; exit 143' TERM

launch_worker() {
  role="$1"
  shift
  (
    child=""
    trap 'if [ -n "$child" ]; then kill "$child" 2>/dev/null || true; wait "$child" 2>/dev/null || true; fi; exit 143' INT TERM
    "$@" 3>&- &
    child=$!
    printf '%s\n' "$child" > "$STATE_DIR/$role.pid"
    set +e
    wait "$child"
    rc=$?
    set -e
    printf '%s\n' "$rc" > "$STATE_DIR/$role.rc"
    printf '%s %s\n' "$role" "$rc" >&3
  ) &
  LAUNCHED_WATCH_PID=$!
}

if [ "$DEMO_MODE" = "mock-sitl" ]; then
  echo "Starting bbops-mock-sitl swarm (vehicles=$VEHICLES, start_sysid=$START_SYSID, hz=$HZ) -> 127.0.0.1:$BBOPS_UDP_PORT ..."
  launch_worker mock-sitl "$BRIDGE_BIN" -vehicles "$VEHICLES" -start-sysid "$START_SYSID" -hz "$HZ" -target "127.0.0.1:$BBOPS_UDP_PORT"
  MOCK_WATCH_PID="$LAUNCHED_WATCH_PID"
else
  echo "Starting bbnav sitl ($VEHICLES, sysid_base=$SYSID_BASE) on $SITL_UDP ..."
  launch_worker sitl "$BBNAV_BIN" sitl --vehicles "$VEHICLES" --sysid-base "$SYSID_BASE" --mavlink-udp "$SITL_UDP"
  SITL_WATCH_PID="$LAUNCHED_WATCH_PID"

  echo "Starting bbops-mock-sitl discovery bridge ($SITL_UDP <-> 127.0.0.1:$BBOPS_UDP_PORT) ..."
  launch_worker bridge "$BRIDGE_BIN" -bridge-sitl "$SITL_UDP" -target "127.0.0.1:$BBOPS_UDP_PORT"
  BRIDGE_WATCH_PID="$LAUNCHED_WATCH_PID"
fi

set -- "$BBOPS_BIN" -ui-dir "$UI_DIR" -data-dir "$DATA_DIR" -mavlink-udp-port "$BBOPS_UDP_PORT"
if [ -n "$HTTP_PORT" ]; then
  set -- "$@" -http-port "$HTTP_PORT"
fi
if [ -n "$RESOLVED_TILES_DIR" ]; then
  echo "Starting bbops host (UI=$UI_DIR, HTTP=${HTTP_PORT:-8080}, MAVLink UDP=127.0.0.1:$BBOPS_UDP_PORT, tiles-dir=$RESOLVED_TILES_DIR) ..."
  set -- "$@" -tiles-dir "$RESOLVED_TILES_DIR"
else
  echo "Starting bbops host (UI=$UI_DIR, HTTP=${HTTP_PORT:-8080}, MAVLink UDP=127.0.0.1:$BBOPS_UDP_PORT) ..."
fi
launch_worker bbops "$@"
BBOPS_WATCH_PID="$LAUNCHED_WATCH_PID"

EXIT_CODE=0
set +e
read -r EXIT_ROLE EXIT_RC <&3
read_rc=$?
set -e

if [ "$read_rc" -ne 0 ]; then
  EXIT_CODE=1
else
  case "$EXIT_ROLE" in
    sitl)
      if [ "$EXIT_RC" -eq 0 ]; then
        EXIT_RC=1
      fi
      echo "demo:sitl: bbnav sitl exited unexpectedly (status $EXIT_RC); stopping remaining processes." >&2
      EXIT_CODE="$EXIT_RC"
      ;;
    bridge)
      if [ "$EXIT_RC" -eq 0 ]; then
        EXIT_RC=1
      fi
      echo "demo:sitl: bbops-mock-sitl bridge exited unexpectedly (status $EXIT_RC); stopping remaining processes." >&2
      EXIT_CODE="$EXIT_RC"
      ;;
    mock-sitl)
      if [ "$EXIT_RC" -eq 0 ]; then
        EXIT_RC=1
      fi
      echo "demo:mock-sitl: bbops-mock-sitl exited unexpectedly (status $EXIT_RC); stopping remaining processes." >&2
      EXIT_CODE="$EXIT_RC"
      ;;
    bbops)
      EXIT_CODE="$EXIT_RC"
      if [ "$EXIT_CODE" -eq 0 ]; then
        if [ -f "$STATE_DIR/sitl.rc" ]; then
          worker_rc=$(cat "$STATE_DIR/sitl.rc" 2>/dev/null || echo 1)
          if [ "$worker_rc" -eq 0 ]; then
            worker_rc=1
          fi
          echo "demo:sitl: bbnav sitl exited unexpectedly (status $worker_rc)." >&2
          EXIT_CODE="$worker_rc"
        elif [ -f "$STATE_DIR/bridge.rc" ]; then
          worker_rc=$(cat "$STATE_DIR/bridge.rc" 2>/dev/null || echo 1)
          if [ "$worker_rc" -eq 0 ]; then
            worker_rc=1
          fi
          echo "demo:sitl: bbops-mock-sitl bridge exited unexpectedly (status $worker_rc)." >&2
          EXIT_CODE="$worker_rc"
        elif [ -f "$STATE_DIR/mock-sitl.rc" ]; then
          worker_rc=$(cat "$STATE_DIR/mock-sitl.rc" 2>/dev/null || echo 1)
          if [ "$worker_rc" -eq 0 ]; then
            worker_rc=1
          fi
          echo "demo:mock-sitl: bbops-mock-sitl exited unexpectedly (status $worker_rc)." >&2
          EXIT_CODE="$worker_rc"
        fi
      fi
      ;;
    *)
      EXIT_CODE=1
      ;;
  esac
fi

cleanup
exit "$EXIT_CODE"
