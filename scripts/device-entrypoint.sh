#!/bin/sh
set -eu

export HOME="${HOME:-/home/capy}"
export DISPLAY="${DISPLAY:-:99}"
export CAPY_STATE_DIR="${CAPY_STATE_DIR:-$HOME/.config/Capy}"
export CAPY_CDP_PORT="${CAPY_CDP_PORT:-9234}"

mkdir -p "$CAPY_STATE_DIR"

DISPLAY_NUM="${DISPLAY#:}"
DISPLAY_NUM="${DISPLAY_NUM%%.*}"
rm -f "/tmp/.X${DISPLAY_NUM}-lock" "/tmp/.X11-unix/X${DISPLAY_NUM}"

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

i=0
while [ "$i" -lt 40 ]; do
  if [ -S "/tmp/.X11-unix/X${DISPLAY_NUM}" ]; then
    break
  fi
  if ! kill -0 "$XVFB_PID" 2>/dev/null; then
    echo "Xvfb failed to start" >&2
    cat /tmp/xvfb.log >&2 || true
    exit 1
  fi
  i=$((i + 1))
  sleep 0.25
done

set -- --no-sandbox --disable-gpu --disable-dev-shm-usage --remote-debugging-port="$CAPY_CDP_PORT" --remote-allow-origins=*
if [ -n "${CAPY_PROXY:-}" ]; then
  set -- "$@" "--proxy-server=${CAPY_PROXY}"
fi

/opt/capy/capy "$@" &
APP_PID=$!

if ! node /app/device-login.mjs; then
  echo "Capy device sign-in failed; retrying in 5s" >&2
  sleep 5
  if ! node /app/device-login.mjs; then
    echo "Capy device sign-in failed; check CAPY_EMAIL/CAPY_PASSWORD and container logs" >&2
    exit 1
  fi
fi

wait "$APP_PID"
