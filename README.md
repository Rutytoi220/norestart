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

### Shell / Bash

Use [`sdk/shell/norestart.sh`](sdk/shell/norestart.sh):

```bash
./sdk/shell/norestart.sh waybar 'pkill -SIGUSR2 waybar'
```

---

## Configuration (`norestart.json`)

```json
{
  "listen": "127.0.0.1:4747",
  "token": "",
  "apps": [
    {
      "name": "vesktop",
      "watch": [
        "~/.config/vesktop/settings",
        "~/.config/vesktop/themes",
        "~/.config/vesktop/plugins"
      ],
      "include": ["*.js", "*.ts", "*.css", "*.json"],
      "debounce_ms": 300,
      "apply": [
        { "type": "bus" }
      ]
    }
  ]
}
```

### Apply step types

- `{"type": "bus"}` — broadcasts the change event over SSE to any connected drop-in SDK.
- `{"type": "http", "url": "http://127.0.0.1:9000/reload"}` — sends an HTTP POST with the change JSON.
- `{"type": "signal", "signal": "SIGUSR2", "process": "waybar"}` — sends a POSIX signal via `pkill`.
- `{"type": "cmd", "cmd": "hyprctl reload"}` — runs a shell command with `NORESTART_APP`, `NORESTART_EVENT`, and `NORESTART_PATHS` env vars.
- `{"type": "restart"}` — restarts the wrapped process (used with `norestart run`).

---

## Local Event Bus API

- `GET /health` — returns `{"ok": true, "subscribers": N}`
- `GET /events?app=<name>` — Server-Sent Events stream of live change events
- `POST /emit` — trigger an event manually (`{"app": "...", "event": "manual", "paths": [...]}`)
- `POST /ack` — SDK reports whether hot-apply succeeded (`{"app": "...", "applied": true, "message": "..."}`)

The bus binds to `127.0.0.1` by default and supports optional Bearer / query token auth via `"token"` in `norestart.json` or `--token`.

---

## License

MIT
