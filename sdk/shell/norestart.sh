#!/usr/bin/env bash
# norestart drop-in shell listener (requires curl).
# Supports Unix domain socket (NORESTART_SOCKET) with TCP loopback fallback (NORESTART_URL),
# Bearer auth (NORESTART_TOKEN), Last-Event-ID reconnect replay, and exponential backoff.
#
# Usage:
#   ./norestart.sh <app-name> <command-to-run-on-change...>
# Example:
#   ./norestart.sh waybar 'pkill -SIGUSR2 waybar'

set -euo pipefail

APP="${1:-}"
shift || true
CMD="$*"
URL="${NORESTART_URL:-http://127.0.0.1:4747}"
SOCKET="${NORESTART_SOCKET:-}"
TOKEN="${NORESTART_TOKEN:-}"

if [[ -z "$APP" || -z "$CMD" ]]; then
  echo "usage: $0 <app-name> <command>" >&2
  exit 1
fi

LAST_ID=""
BACKOFF=1
MAX_BACKOFF=15

while true; do
  CURL_ARGS=(-sN -H "Accept: text/event-stream")
  if [[ -n "$TOKEN" ]]; then
    CURL_ARGS+=(-H "Authorization: Bearer ${TOKEN}")
  fi
  if [[ -n "$LAST_ID" ]]; then
    CURL_ARGS+=(-H "Last-Event-ID: ${LAST_ID}")
  fi

  if [[ -n "$SOCKET" && -S "$SOCKET" ]]; then
    CURL_ARGS+=(--unix-socket "$SOCKET")
    EVENTS_URL="http://localhost/events?app=${APP}"
  else
    EVENTS_URL="${URL%/}/events?app=${APP}"
  fi

  curl "${CURL_ARGS[@]}" "$EVENTS_URL" | while IFS= read -r line; do
    line="${line%$'\r'}"
    if [[ "$line" == id:\ * ]]; then
      LAST_ID="${line#id: }"
    elif [[ "$line" == data:\ * ]]; then
      PAYLOAD="${line#data: }"
      BACKOFF=1
      NORESTART_EVENT_JSON="$PAYLOAD" NORESTART_EVENT_ID="$LAST_ID" bash -c "$CMD" || true
    fi
  done || true

  sleep "$BACKOFF"
  BACKOFF=$((BACKOFF * 2))
  if (( BACKOFF > MAX_BACKOFF )); then
    BACKOFF="$MAX_BACKOFF"
  fi
done
