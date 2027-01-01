/**
 * norestart drop-in SDK for JavaScript / TypeScript.
 * Works with zero dependencies in:
 *   - Node.js (supports Unix domain socket via NORESTART_SOCKET + TCP fallback)
 *   - Electron / Vesktop (main or renderer)
 *   - Firefox / Floorp WebExtensions & browser pages
 *   - Bun / Deno
 *
 * Security & reliability:
 *   - Prefers `http.request({ socketPath })` in Node when NORESTART_SOCKET exists,
 *     then streaming `fetch()` with `Authorization: Bearer <token>`, then EventSource.
 *   - Sends `Last-Event-ID` on reconnect to replay missed events from the bus ring buffer.
 *   - Uses exponential backoff and stops retrying on HTTP 204, 401, or 403.
 */

export const STATUS_OK = "ok";
export const STATUS_PARTIAL = "partial";
export const STATUS_ERROR = "error";
export const STATUS_RESTART_REQUIRED = "restart_required";

export function connect(options = {}) {
  const env = typeof process !== "undefined" && process.env ? process.env : {};
  const url = (options.url || env.NORESTART_URL || "http://127.0.0.1:4747").replace(/\/$/, "");
  const socketPath = options.socketPath !== undefined ? options.socketPath : (env.NORESTART_SOCKET || "");
  const app = options.app || env.NORESTART_APP || "";
  const token = options.token || env.NORESTART_TOKEN || "";
  const onChange = options.onChange || (() => {});
  const onError = options.onError || (() => {});
  const initialBackoffMs = options.reconnectMs || 500;
  const maxBackoffMs = options.maxBackoffMs || 15000;

  let closed = false;
  let timer = null;
  let source = null;
  let controller = null;
  let nodeReq = null;
  let lastEventID = 0;
  let backoffMs = initialBackoffMs;

  function buildEventsPath(includeTokenInQuery) {
    const params = new URLSearchParams();
    if (app) params.set("app", app);
    if (includeTokenInQuery && token) params.set("token", token);
    const qs = params.toString();
    return `/events${qs ? `?${qs}` : ""}`;
  }

  function buildEventsURL(includeTokenInQuery) {
    return `${url}${buildEventsPath(includeTokenInQuery)}`;
  }

  function canUseNodeUnixSocket() {
    if (!socketPath) return false;
    if (typeof process === "undefined" || !process.versions || !process.versions.node) return false;
    try {
      const req = typeof require === "function" ? require : null;
      if (!req) return false;
      const fs = req("fs");
      return fs.existsSync(socketPath);
    } catch {
      return false;
    }
  }

  async function ack(status = STATUS_OK, message = "") {
    const body = JSON.stringify({
      app,
      applied: status === STATUS_OK,
      status,
      message,
    });
    const headers = { "Content-Type": "application/json" };
    if (token) headers["Authorization"] = `Bearer ${token}`;

    if (canUseNodeUnixSocket()) {
      try {
        const http = require("http");
        await new Promise((resolve) => {
          const req = http.request(
            {
              socketPath,
              path: "/ack",
              method: "POST",
              headers: { ...headers, "Content-Length": Buffer.byteLength(body) },
            },
            (res) => {
              res.resume();
              res.on("end", resolve);
            }
          );
          req.on("error", resolve);
          req.write(body);
          req.end();
        });
        return;
      } catch {
        // Fall through to fetch
      }
    }

    try {
      await fetch(`${url}/ack`, { method: "POST", headers, body });
    } catch {
      // Ignore ack failures; bus may have restarted.
    }
  }

  async function handleEvent(ev) {
    if (ev && typeof ev.id === "number" && ev.id > lastEventID) {
      lastEventID = ev.id;
    }
    try {
      const result = await onChange(ev);
      if (
        result === STATUS_OK ||
        result === STATUS_PARTIAL ||
        result === STATUS_ERROR ||
        result === STATUS_RESTART_REQUIRED
      ) {
        await ack(result, result);
      } else {
        await ack(STATUS_OK, "applied");
      }
    } catch (err) {
      await ack(STATUS_ERROR, String(err));
      onError(err);
    }
  }

  function processSSELine(rawLine) {
    const line = rawLine.replace(/\r$/, "");
    if (line.startsWith("id: ")) {
      const parsed = Number.parseInt(line.slice(4).trim(), 10);
      if (Number.isFinite(parsed) && parsed > lastEventID) {
        lastEventID = parsed;
      }
      return;
    }
    if (line.startsWith("data: ")) {
      try {
        handleEvent(JSON.parse(line.slice(6)));
      } catch (err) {
        onError(err);
      }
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
    if (nodeReq) {
      nodeReq.destroy();
      nodeReq = null;
    }
  }

  function scheduleReconnect() {
    if (closed) return;
    clearTimeout(timer);
    const delay = backoffMs;
    backoffMs = Math.min(backoffMs * 2, maxBackoffMs);
    timer = setTimeout(start, delay);
  }

  function startWithNodeUnixSocket() {
    const http = require("http");
    const headers = { Accept: "text/event-stream", Host: "localhost" };
    if (token) headers["Authorization"] = `Bearer ${token}`;
    if (lastEventID > 0) headers["Last-Event-ID"] = String(lastEventID);

    let buf = "";
    nodeReq = http.request(
      {
        socketPath,
        path: buildEventsPath(false),
        method: "GET",
        headers,
      },
      (res) => {
        if (res.statusCode === 204 || res.statusCode === 401 || res.statusCode === 403) {
          onError(new Error(`norestart SSE rejected with HTTP ${res.statusCode}`));
          stopReconnecting();
          return;
        }
        if (res.statusCode !== 200) {
          res.resume();
          scheduleReconnect();
          return;
        }
        backoffMs = initialBackoffMs;
        res.setEncoding("utf8");
        res.on("data", (chunk) => {
          buf += chunk;
          const lines = buf.split("\n");
          buf = lines.pop() || "";
          for (const line of lines) processSSELine(line);
        });
        res.on("end", () => {
          nodeReq = null;
          scheduleReconnect();
        });
      }
    );
    nodeReq.on("error", (err) => {
      nodeReq = null;
      if (!closed) onError(err);
      scheduleReconnect();
    });
    nodeReq.end();
  }

  function startWithEventSource() {
    source = new EventSource(buildEventsURL(true));
    source.onmessage = (msg) => {
      if (msg.lastEventId) {
        const parsed = Number.parseInt(msg.lastEventId, 10);
        if (Number.isFinite(parsed) && parsed > lastEventID) lastEventID = parsed;
      }
      if (!msg.data) return;
      backoffMs = initialBackoffMs;
      try {
        handleEvent(JSON.parse(msg.data));
      } catch (err) {
        onError(err);
      }
    };
    source.onerror = () => {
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
      if (lastEventID > 0) headers["Last-Event-ID"] = String(lastEventID);
      const res = await fetch(buildEventsURL(false), { headers, signal: controller.signal });

      if (res.status === 204 || res.status === 401 || res.status === 403) {
        shouldReconnect = false;
        onError(new Error(`norestart SSE rejected with HTTP ${res.status}`));
        stopReconnecting();
        return;
      }
      if (!res.ok || !res.body) throw new Error(`HTTP ${res.status}`);

      backoffMs = initialBackoffMs;
      const reader = res.body.getReader();
      const decoder = new TextDecoder();
      let buf = "";

      while (!closed) {
        const { value, done } = await reader.read();
        if (done) break;
        buf += decoder.decode(value, { stream: true });
        const lines = buf.split("\n");
        buf = lines.pop() || "";
        for (const line of lines) processSSELine(line);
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
    if (canUseNodeUnixSocket()) {
      startWithNodeUnixSocket();
    } else if (typeof fetch === "function" && typeof ReadableStream !== "undefined") {
      startWithFetch();
    } else if (typeof EventSource !== "undefined") {
      startWithEventSource();
    } else {
      onError(new Error("neither Node Unix socket, fetch streaming, nor EventSource is available"));
      stopReconnecting();
    }
  }

  start();

  return {
    ack,
    close: stopReconnecting,
  };
}

// CommonJS compatibility
if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    connect,
    STATUS_OK,
    STATUS_PARTIAL,
    STATUS_ERROR,
    STATUS_RESTART_REQUIRED,
  };
}
