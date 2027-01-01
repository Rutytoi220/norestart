/**
 * norestart drop-in SDK for JavaScript / TypeScript.
 * Works with zero dependencies in:
 *   - Node.js / Electron / Vesktop (main or renderer)
 *   - Firefox / Floorp WebExtensions & browser pages
 *   - Bun / Deno
 *
 * Security notes:
 *   - When `token` is set, this SDK prefers streaming `fetch()` with an
 *     `Authorization: Bearer <token>` header so the token is not exposed in URLs.
 *   - Native `EventSource` cannot send `Authorization` headers, so it is only
 *     used when `fetch` streaming is unavailable (falling back to `?token=`).
 *   - On HTTP 204, 401, or 403 responses, reconnects stop automatically to avoid
 *     hammering the bus in a retry loop.
 *
 * Usage:
 *   import { connect } from "./norestart.js";
 *   connect({
 *     app: "vesktop",
 *     token: process.env.NORESTART_TOKEN,
 *     onChange: async (event) => {
 *       console.log("Applying changes without restart:", event.paths);
 *       await reloadPlugins(event.paths);
 *     },
 *   });
 */

export function connect(options = {}) {
  const env = typeof process !== "undefined" && process.env ? process.env : {};
  const url = (options.url || env.NORESTART_URL || "http://127.0.0.1:4747").replace(/\/$/, "");
  const app = options.app || env.NORESTART_APP || "";
  const token = options.token || env.NORESTART_TOKEN || "";
  const onChange = options.onChange || (() => {});
  const onError = options.onError || (() => {});
  const reconnectMs = options.reconnectMs || 2000;

  let closed = false;
  let timer = null;
  let source = null;
  let controller = null;

  function buildEventsURL(includeTokenInQuery) {
    const params = new URLSearchParams();
    if (app) params.set("app", app);
    if (includeTokenInQuery && token) params.set("token", token);
    const qs = params.toString();
    return `${url}/events${qs ? `?${qs}` : ""}`;
  }

  async function ack(applied, message = "") {
    try {
      const headers = { "Content-Type": "application/json" };
      if (token) headers["Authorization"] = `Bearer ${token}`;
      await fetch(`${url}/ack`, {
        method: "POST",
        headers,
        body: JSON.stringify({ app, applied, message }),
      });
    } catch {
      // Ignore ack failures; bus may have restarted.
    }
  }

  async function handleEvent(ev) {
    try {
      await onChange(ev);
      await ack(true, "applied");
    } catch (err) {
      await ack(false, String(err));
      onError(err);
    }
  }

  function stopReconnecting() {
    closed = true;
    clearTimeout(timer);
    if (source) {
      source.close();
      source = null;
    }
    if (controller) {
      controller.abort();
      controller = null;
    }
  }

  function scheduleReconnect() {
    if (closed) return;
    clearTimeout(timer);
    timer = setTimeout(start, reconnectMs);
  }

  function startWithEventSource() {
    source = new EventSource(buildEventsURL(true));
    source.onmessage = (msg) => {
      if (!msg.data) return;
      try {
        handleEvent(JSON.parse(msg.data));
      } catch (err) {
        onError(err);
      }
    };
    source.onerror = () => {
      // Native EventSource closes itself (readyState === CLOSED) on 204/fatal errors.
      const fatal = source && source.readyState === 2;
      if (source) {
        source.close();
        source = null;
      }
      if (fatal) {
        onError(new Error("norestart SSE stream rejected or closed (check token/origin)"));
        stopReconnecting();
        return;
      }
      scheduleReconnect();
    };
  }

  async function startWithFetch() {
    controller = new AbortController();
    let shouldReconnect = true;
    try {
      const headers = { Accept: "text/event-stream" };
      if (token) headers["Authorization"] = `Bearer ${token}`;
      const res = await fetch(buildEventsURL(false), { headers, signal: controller.signal });

      // Stop retrying on permanent auth/policy rejections or 204 No Content.
      if (res.status === 204 || res.status === 401 || res.status === 403) {
        shouldReconnect = false;
        onError(new Error(`norestart SSE rejected with HTTP ${res.status}`));
        stopReconnecting();
        return;
      }
      if (!res.ok || !res.body) throw new Error(`HTTP ${res.status}`);

      const reader = res.body.getReader();
      const decoder = new TextDecoder();
      let buf = "";

      while (!closed) {
        const { value, done } = await reader.read();
        if (done) break;
        buf += decoder.decode(value, { stream: true });
        const lines = buf.split("\n");
        buf = lines.pop() || "";
        for (const rawLine of lines) {
          const line = rawLine.replace(/\r$/, "");
          if (line.startsWith("data: ")) {
            try {
              handleEvent(JSON.parse(line.slice(6)));
            } catch (err) {
              onError(err);
            }
          }
        }
      }
    } catch (err) {
      if (!closed) onError(err);
    } finally {
      controller = null;
      if (shouldReconnect) scheduleReconnect();
    }
  }

  function start() {
    if (closed) return;
    // Prefer fetch streaming when available (especially when sending a Bearer token).
    if (typeof fetch === "function" && typeof ReadableStream !== "undefined") {
      startWithFetch();
    } else if (typeof EventSource !== "undefined") {
      startWithEventSource();
    } else {
      onError(new Error("neither fetch streaming nor EventSource is available in this runtime"));
      stopReconnecting();
    }
  }

  start();

  return {
    close: stopReconnecting,
  };
}

// CommonJS compatibility
if (typeof module !== "undefined" && module.exports) {
  module.exports = { connect };
}
