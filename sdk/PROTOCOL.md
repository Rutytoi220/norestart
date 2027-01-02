# norestart Wire Protocol v1

Any language or runtime can implement a `norestart` client in ~30 lines using only standard HTTP/1.1 + Server-Sent Events (SSE) over a Unix domain socket or TCP loopback.

## 1. Transport Discovery

Clients SHOULD check transports in this order:

1. **Unix Domain Socket** (default on Linux/macOS):
   - Env var: `NORESTART_SOCKET`
   - Default path: `$XDG_RUNTIME_DIR/norestart/norestart.sock` (fallback: `<tmpdir>/norestart-<uid>/norestart.sock`)
   - Directory mode: `0700` (user-owned, non-symlink). Socket mode: `0600`.
   - Use `Host: localhost` (no port required).
2. **TCP Loopback Fallback** (browsers, Electron, Windows, remote dev):
   - Env var: `NORESTART_URL`
   - Default: `http://127.0.0.1:4747`
   - Server validates `Host` is exact loopback (`localhost`, `127.0.0.1`, `[::1]`) and rejects untrusted `Origin` headers (including `Origin: null`) with `403 Forbidden`.
   - `Access-Control-Allow-Origin: *` is **never** sent; allowed loopback `OPTIONS` preflight responses include `Access-Control-Max-Age: 7200`.

## 2. Authentication

If the server was started with a token (`--token`, `NORESTART_TOKEN`, or `"token"` in `norestart.json`):

- Preferred: `Authorization: Bearer <token>`
- Alternate header: `X-Norestart-Token: <token>`
- Browser `EventSource` fallback: `?token=<token>` query parameter (since native `EventSource` cannot send custom headers).
- Comparison is constant-time.
- On unauthorized `GET /events` with `Accept: text/event-stream`, the server responds with `204 No Content` to stop native `EventSource` reconnect loops. All other unauthorized routes return `401 Unauthorized`.

## 3. Endpoints

| Method | Path | Purpose |
| :--- | :--- | :--- |
| `GET` | `/health` | Returns `{"ok": true, "schema_version": 1, "subscribers": N, "revision": R, "socket": "...", "tcp": true}` |
| `GET` | `/events?app=<name>` | SSE stream of live change events. Supports `Last-Event-ID` header (or `?last_event_id=`). |
| `POST` | `/emit` | Publish a manual event (body capped at 64 KiB). |
| `POST` | `/ack` | Report reload outcome (body capped at 64 KiB). |
| `GET` | `/history` | Returns recent events, acks, revision, and subscriber count (auth required when enabled). |

## 4. Event Payload (v1)

```json
{
  "schema_version": 1,
  "id": 42,
  "revision": 42,
  "type": "change",
  "app": "my-app",
  "event": "modify",
  "paths": ["/abs/path/to/file.css"],
  "payload": {"trackhashes": ["abc123"]},
  "timestamp": "2027-01-01T12:00:00Z"
}
```

- `payload` (optional): arbitrary valid JSON delta (compacted to single-line JSON on `POST /emit` so SSE `data:` framing stays intact; invalid JSON returns `400 Bad Request`).

SSE wire frame:

```text
retry: 2000
: connected

id: 42
data: {"schema_version":1,"id":42,"revision":42,"type":"change","app":"my-app","event":"modify","paths":["/abs/path/to/file.css"],"timestamp":"2027-01-01T12:00:00Z"}

: ping
```

- Heartbeat comments (`: ping`) are emitted every ~15s to detect dead connections.
- All string fields are sanitized to strip `\r`, `\n`, and `\x00`.
- Slow subscribers whose bounded buffer fills up are evicted non-blockingly so the bus never stalls.

## 5. Replay on Reconnect

Track the latest received `id` and send `Last-Event-ID: <id>` when reconnecting to `GET /events`. The server replays matching events with `event.id > Last-Event-ID` from its capped ring buffer before resuming live streaming.

## 6. ACK Payload & Statuses

```json
{
  "app": "my-app",
  "applied": true,
  "status": "ok",
  "message": "reloaded 2 plugins"
}
```

Canonical `status` values:

- `ok` — changes applied cleanly (`applied: true`)
- `partial` — some changes applied, others skipped or failed
- `error` — reload failed (running state left untouched)
- `restart_required` — change cannot be hot-applied; process restart needed
