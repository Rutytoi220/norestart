# norestart

Stop restarting your apps just to apply changes.

**norestart** is a tiny, universal live-reload and hot-apply engine designed to work with **any app** — from **Vesktop** and **Electron** apps, to **Floorp / Firefox**, **native desktop apps** (Waybar, Hyprland, etc.), **Python / Go / Node / Shell** tools, and anything else you can drop 10 lines of code into.

---

## How it works (for *any* app)

Apps normally require a restart because they only read plugins, themes, and config once at startup. **norestart** bridges that gap using one simple, universal loopback protocol (`HTTP/JSON + Server-Sent Events` on `127.0.0.1:4747`) plus pluggable apply strategies:

| Tier | How you hook it up | What happens on file change |
| :--- | :--- | :--- |
| **1. Drop-in SDK** *(true hot-apply)* | Copy one zero-dep file from [`sdk/`](sdk/) into your app's source code and call `connect(...)` | Your app receives the changed paths live and reloads plugins/themes/config **without restarting** |
| **2. Signals / Commands / Webhooks** *(native live reload)* | Configure `signal`, `cmd`, or `http` in `norestart.json` | Sends `SIGHUP`/`SIGUSR2`, runs a reload command (e.g. `hyprctl reload`), or POSTs to your app's endpoint |
| **3. Managed restart** *(fallback)* | `norestart run --restart -- <app>` | Cleanly restarts the process only when the app has zero hot-reload hooks at all |

---

## Quick Start

### Build

Requires Go 1.24+ (zero external dependencies):

```bash
go build -o norestart ./cmd/norestart
```

### Generate a config & watch

```bash
./norestart presets
./norestart init --preset vesktop   # or: floorp, electron, waybar, hyprland, generic
./norestart watch
```

### Run any app wrapped by norestart

```bash
./norestart run --app my-app --watch ./plugins -- node app.js
```

`norestart run` automatically injects:
- `NORESTART_URL` (e.g. `http://127.0.0.1:4747`)
- `NORESTART_APP`
- `NORESTART_TOKEN` (if configured)

### Manually trigger a reload

```bash
./norestart emit --app vesktop --path ~/.config/vesktop/plugins/my-plugin.js
```

---

## Drop it into any app's source code

Every SDK in [`sdk/`](sdk/) has **zero external dependencies**. Copy the single file you need into your app:

### JavaScript / TypeScript / Electron / Vesktop / Floorp WebExtensions

Copy [`sdk/js/norestart.js`](sdk/js/norestart.js):

```js
import { connect } from "./norestart.js";

connect({
  app: "vesktop",
  onChange: async (event) => {
    console.log("Hot applying:", event.paths);
    await reloadPlugins(event.paths);
  },
});
```

### Python

Copy [`sdk/python/norestart.py`](sdk/python/norestart.py):

```python
from norestart import connect

connect(
    app="my-python-app",
    on_change=lambda event: reload_plugins(event["paths"]),
)
```

### Go

Copy [`sdk/go/norestart.go`](sdk/go/norestart.go):

```go
go norestart.Connect(ctx, norestart.Options{
    App: "my-go-app",
    OnChange: func(ev norestart.Event) error {
        return reloadConfig(ev.Paths)
    },
})
```

### Rust

Copy [`sdk/rust/norestart.rs`](sdk/rust/norestart.rs):

```rust
mod norestart;

norestart::spawn_listener("my-rust-app", |json_event| {
    println!("Hot applying: {json_event}");
});
```

### Shell / Bash

Use [`sdk/shell/norestart.sh`](sdk/shell/norestart.sh):

```bash
./sdk/shell/norestart.sh waybar 'pkill -SIGUSR2 waybar'
```

---

## Commands

- `norestart init [--preset <name>] [--out norestart.json]` — create a config (`generic`, `vesktop`, `floorp`, `zen`, `electron`, `waybar`, `hyprland`, `dunst`)
- `norestart presets` — list built-in presets
- `norestart watch [-c norestart.json] [--listen addr] [--token tok]` — watch files and apply changes live
- `norestart serve [--listen addr] [--token tok]` — run only the local SSE event bus
- `norestart run [-c file] [--watch path] -- <command...>` — wrap an app with `NORESTART_URL`, `NORESTART_APP`, and auto-generated `NORESTART_TOKEN`
- `norestart emit --app <name> [--path file]...` — trigger a manual reload event
- `norestart status [--url http://127.0.0.1:4747] [--token tok]` — show subscribers, recent events, and recent acks
- `norestart doctor [-c norestart.json]` — validate config, watched paths, and required binaries

Note: the `dunst` preset uses `dunstctl reload` (not `SIGUSR1`/`SIGUSR2`, which pause/unpause Dunst).

---

## Limitations & honesty (Vesktop, Floorp, Zen)

**norestart** can only hot-apply what an app's runtime allows without restarting:

- **Vesktop / Vencord**: Themes and runtime CSS/settings can be reloaded live via a hook/SDK, but **Vencord custom plugins are compiled into the bundle at build time** — changing plugin code still requires a rebuild and restart unless you build a dynamic loader.
- **Floorp / Firefox**: Watching `~/.floorp` ignores noisy directories (`cache2`, `*.sqlite-wal`, `*.sqlite-shm`, etc.), and a standard WebExtension can react to bus events, **but standard WebExtensions cannot reload `userChrome.css` / `userContent.css`**. Reloading chrome CSS live requires a privileged loader such as `fx-autoconfig` (or similar chrome JS bridge).
- **Zen Browser**: Zen only reads `chrome/userChrome.css` at startup (and newer Zen doesn't use `toolkit.legacyUserProfileCustomizations.stylesheets`), so live CSS reload requires Style Editor, Sine, or a privileged `nsIStyleSheetService` UserScript.

---

## Local Event Bus API

- `GET /health` — returns `{"ok": true, "subscribers": N}`
- `GET /events?app=<name>` — Server-Sent Events stream of live change events (returns `204 No Content` on auth failure when `Accept: text/event-stream` is set so native `EventSource` stops reconnecting)
- `POST /emit` — trigger an event manually (`{"app": "...", "event": "manual", "paths": [...]}`)
- `POST /ack` — SDK reports whether hot-apply succeeded (`{"app": "...", "applied": true, "message": "..."}`)
- `GET /history` — returns recent events and acks (requires token when auth is enabled)

### Security model

- Binds to `127.0.0.1` by default and validates that `Host` is loopback (prevents DNS rebinding).
- Never sends `Access-Control-Allow-Origin: *`; only reflects loopback `Origin` headers and rejects untrusted web origins with `403 Forbidden`.
- Supports optional token auth via `"token"` in `norestart.json`, `--token`, or `NORESTART_TOKEN` using constant-time comparison. `sdk/js/norestart.js` prefers `fetch()` streaming with `Authorization: Bearer <token>` and only falls back to `?token=` if native `EventSource` must be used.
- Strips `\r`, `\n`, and `\x00` from event fields and serialized SSE lines to prevent event/frame injection.

---

## License

MIT
