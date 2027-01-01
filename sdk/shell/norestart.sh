#!/usr/bin/env bash
# norestart drop-in shell listener (requires curl).
# Usage:
#   ./norestart.sh <app-name> <command-to-run-on-change...>
# Example:
#   ./norestart.sh waybar 'pkill -SIGUSR2 waybar'

set -euo pipefail

APP="${1:-}"
shift || true
CMD="$*"
URL="${NORESTART_URL:-http://127.0.0.1:4747}"
TOKEN="${NORESTART_TOKEN:-}"

if [[ -z "$APP" || -z "$CMD" ]]; then
  echo "usage: $0 <app-name> <command>" >&2
  exit 1
fi

EVENTS_URL="${URL%/}/events?app=${APP}"
if [[ -n "$TOKEN" ]]; then
  EVENTS_URL="${EVENTS_URL}&token=${TOKEN}"
fi

echo "norestart shell listener subscribed to ${EVENTS_URL}"
while true; do
  curl -sN "$EVENTS_URL" | while IFS= read -r line; do
    if [[ "$line" == data:\ * ]]; then
      PAYLOAD="${line#data: }"
      NORESTART_EVENT_JSON="$PAYLOAD" bash -c "$CMD" || true
    fi
  done || true
  sleep 2
done
