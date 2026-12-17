#!/bin/sh
# Development image only: starts a virtual X display with a light Xfce
# desktop, then the agent, so remote desktop can be tried without a
# physical screen.
set -eu

export DISPLAY="${DISPLAY:-:0}"
geometry="${DESKTOP_GEOMETRY:-1600x900x24}"
socket="/tmp/.X11-unix/X${DISPLAY#:}"

rm -f "/tmp/.X${DISPLAY#:}-lock" "$socket"
Xvfb "$DISPLAY" -screen 0 "$geometry" -nolisten tcp -dpi 96 >/tmp/xvfb.log 2>&1 &

tries=0
while [ ! -S "$socket" ] && [ "$tries" -lt 100 ]; do
  sleep 0.1
  tries=$((tries + 1))
done

dbus-launch --exit-with-session startxfce4 >/tmp/xfce.log 2>&1 &

exec /usr/local/bin/remote-controller-agent "$@"
