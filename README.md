# norestart

Stop restarting your apps just to apply changes.

**norestart** (`v0.3.0`, Protocol `v1`) is a zero-dependency, CGO-free universal live-reload and hot-apply engine designed to work with **any app** — from **Node / Python / Go / Rust / C / Lua / Shell** apps you drop an SDK into, to **Waybar / Hyprland / Dunst**, **Electron / Vesktop**, and **Floorp / Zen**.

---

## How it works (for *any* app)

Apps normally require a restart because they only read plugins, themes, and config once at startup. **norestart** bridges that gap using **Protocol v1** ([`sdk/PROTOCOL.md`](sdk/PROTOCOL.md)) over a **Unix domain socket** (default on Linux/macOS: `$XDG_RUNTIME_DIR/norestart/norestart.sock`, mode `0600` in a `0700` dir) **plus TCP loopback fallback** (`127.0.0.1:4747`), with pluggable apply strategies:

| Tier | How you hook it up | What happens on file change |
| :--- | :--- | :--- |
| **1. Drop-in SDK** *(true hot-apply)* | Run `norestart sdk <lang>` to drop one zero-dep file into your app | Your app receives Protocol v1 SSE events (with `id:` / `Last-Event-ID` replay) and reloads **without restarting** |
| **2. Signals / Commands / Webhooks** *(native live reload)* | Configure `signal`, `cmd`, or `http` (with optional `validate_cmd`) in `norestart.json` | Validates config first, then sends `SIGHUP`/`SIGUSR2`, runs a reload command, or POSTs to your app |
| **3. Managed restart** *(fallback)* | `norestart run --restart -- <app>` | Cleanly restarts the process only when the app has zero hot-reload hooks at all |

---

## Quick Start

### Build

Requires Go 1.24+ (zero external dependencies, `CGO_ENABLED=0`):

```bash
go build -o norestart ./cmd/norestart
```

### Auto-detect & drop an SDK into any project

```bash
./norestart init --detect        # detects Cargo.toml, go.mod, pyproject.toml, package.json, etc.
./norestart sdk list             # lists bundled SDKs: js, python, go, rust, c, lua, shell
./norestart sdk python --out src # extracts zero-dep SDK directly from the binary
./norestart watch                # uses native Linux inotify (pass --poll for NFS/FUSE)
```

---

## Drop-in SDKs (all zero-dependency, bundled in binary)

| Language | File(s) | Transport |
| :--- | :--- | :--- |
| **JS / TS** | [`sdk/js/norestart.js`](sdk/js/norestart.js), `norestart.d.ts`, `package.json` | Node Unix socket + `fetch()` streaming + `EventSource` |
| **Python** | [`sdk/python/norestart.py`](sdk/python/norestart.py), `pyproject.toml` | Stdlib `AF_UNIX` + TCP loopback |
| **Go** | [`sdk/go/norestart.go`](sdk/go/norestart.go), `norestart_test.go` | Stdlib UDS + TCP loopback |
| **Rust** | [`sdk/rust/norestart.rs`](sdk/rust/norestart.rs), `Cargo.toml` | Stdlib `UnixStream` + `TcpStream` |
| **C / C++** | [`sdk/c/norestart.h`](sdk/c/norestart.h) (stb-style single header) | POSIX UDS + TCP loopback |
| **Lua** | [`sdk/lua/norestart.lua`](sdk/lua/norestart.lua) | Neovim `vim.uv` pipe + `curl` fallback |
| **Shell** | [`sdk/shell/norestart.sh`](sdk/shell/norestart.sh) | `curl --unix-socket` + TCP loopback |

See [`sdk/PROTOCOL.md`](sdk/PROTOCOL.md) for the full v1 wire contract (`schema_version`, `id`, `revision`, `Last-Event-ID`, `ack` statuses: `ok`, `partial`, `error`, `restart_required`).

---

## Commands

- `norestart init [--preset <name> | --detect] [--out norestart.json]` — create a config (`generic`, `vesktop`, `floorp`, `zen`, `electron`, `waybar`, `hyprland`, `dunst`)
- `norestart presets` — list built-in presets
- `norestart sdk list` — list bundled drop-in SDKs
- `norestart sdk <lang> [--out <dir>]` — extract an SDK into your project
- `norestart watch [-c norestart.json] [--socket path] [--listen addr] [--no-tcp] [--poll] [--token tok]` — watch files and apply changes live
- `norestart serve [--socket path] [--listen addr] [--no-tcp] [--token tok]` — run only the local SSE event bus
- `norestart run [-c file] [--watch path] [--poll] -- <command...>` — wrap an app with `NORESTART_SOCKET`, `NORESTART_URL`, `NORESTART_APP`, and auto-generated `NORESTART_TOKEN`
- `norestart emit --app <name> [--socket path] [--url url] [--path file]...` — trigger a manual reload event
- `norestart status [--socket path] [--url url] [--token tok]` — show bus status, revision, subscribers, recent events, and ACK statuses
- `norestart doctor [-c norestart.json]` — validate config, Unix socket / TCP health, watched paths, `validate_cmd`, and required binaries
- `norestart preview <dir> [--port 3000] [--host 127.0.0.1] [--poll]` — zero-line static Live Preview (CSS hot-swap without reload; scroll-preserving reload for HTML/JS)
- `norestart proxy <upstream-url> [--port 3000] [--watch dir] [--poll]` — reverse-proxy any local dev server with zero-line SSE live reload injection (skips compressed responses; warns on strict `Content-Security-Policy` headers)

Note: the `dunst` preset uses `dunstctl reload` (not `SIGUSR1`/`SIGUSR2`, which pause/unpause Dunst).

---

## Limitations & honesty (Vesktop, Floorp, Zen)

**norestart** can only hot-apply what an app's runtime allows without restarting:

- **Vesktop / Vencord**: Themes and runtime CSS/settings can be reloaded live via a hook/SDK, but **Vencord custom plugins are compiled into the bundle at build time** — changing plugin code still requires a rebuild and restart unless you build a dynamic loader.
- **Floorp / Firefox**: Watching `~/.floorp` ignores noisy directories (`cache2`, `*.sqlite-wal`, `*.sqlite-shm`, etc.), and a standard WebExtension can react to bus events, **but standard WebExtensions cannot reload `userChrome.css` / `userContent.css`**. Reloading chrome CSS live requires a privileged loader such as `fx-autoconfig` (or similar chrome JS bridge).
- **Zen Browser**: Zen only reads `chrome/userChrome.css` at startup (and newer Zen doesn't use `toolkit.legacyUserProfileCustomizations.stylesheets`), so live CSS reload requires Style Editor, Sine, or a privileged `nsIStyleSheetService` UserScript.
- **C header on Windows**: `sdk/c/norestart.h` targets POSIX sockets; WinSock2 is guarded with `#ifdef _WIN32` and not yet implemented.

---

## License

MIT

## One-Line Install

```bash
curl -fsSL https://raw.githubusercontent.com/Rutytoi220/norestart/main/install.sh | bash
```
