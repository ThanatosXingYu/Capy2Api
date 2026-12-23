#!/bin/sh
set -eu

export HOME="${HOME:-/home/capy}"
export DISPLAY="${DISPLAY:-:99}"
export CAPY_STATE_DIR="${CAPY_STATE_DIR:-$HOME/.config/Capy}"
export CAPY_CDP_PORT="${CAPY_CDP_PORT:-9234}"

mkdir -p "$CAPY_STATE_DIR"

Xvfb "$DISPLAY" -screen 0 1280x800x24 -nolisten tcp >/tmp/xvfb.log 2>&1 &
XVFB_PID=$!
APP_PID=""

cleanup() {
  if [ -n "$APP_PID" ]; then
    kill "$APP_PID" 2>/dev/null || true
  fi
  kill "$XVFB_PID" 2>/dev/null || true
}
trap cleanup EXIT INT TERM

sleep 1

set -- --no-sandbox --disable-gpu --disable-dev-shm-usage --remote-debugging-port="$CAPY_CDP_PORT" --remote-allow-origins=*
if [ -n "${CAPY_PROXY:-}" ]; then
  set -- "$@" "--proxy-server=${CAPY_PROXY}"
fi

/opt/capy/capy "$@" &
APP_PID=$!

if ! node /app/device-login.mjs; then
  echo "Capy device sign-in failed; check CAPY_EMAIL/CAPY_PASSWORD and container logs" >&2
  exit 1
fi

wait "$APP_PID"
