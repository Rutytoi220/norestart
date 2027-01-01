"""
norestart drop-in SDK for Python (zero external dependencies).
Supports Unix domain sockets (NORESTART_SOCKET) with TCP loopback fallback (NORESTART_URL),
Bearer auth, Last-Event-ID reconnect replay, exponential backoff, and v1 ACK statuses.

Usage:
    from norestart import connect

    def on_change(event):
        print("Applying changes without restart:", event["paths"])
        reload_my_plugins(event["paths"])

    client = connect(app="my-python-app", on_change=on_change)
"""

import http.client
import json
import os
import socket
import threading
import time
import urllib.parse

STATUS_OK = "ok"
STATUS_PARTIAL = "partial"
STATUS_ERROR = "error"
STATUS_RESTART_REQUIRED = "restart_required"


class _UnixHTTPConnection(http.client.HTTPConnection):
    def __init__(self, socket_path, timeout=60):
        super().__init__("localhost", timeout=timeout)
        self.socket_path = socket_path

    def connect(self):
        sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        sock.settimeout(self.timeout)
        sock.connect(self.socket_path)
        self.sock = sock


def _open_conn(socket_path, url, timeout=60):
    if socket_path and hasattr(socket, "AF_UNIX") and os.path.exists(socket_path):
        return _UnixHTTPConnection(socket_path, timeout=timeout), ""
    parsed = urllib.parse.urlparse(url)
    host = parsed.hostname or "127.0.0.1"
    port = parsed.port or (443 if parsed.scheme == "https" else 80)
    if parsed.scheme == "https":
        return http.client.HTTPSConnection(host, port, timeout=timeout), parsed.path.rstrip("/")
    return http.client.HTTPConnection(host, port, timeout=timeout), parsed.path.rstrip("/")


class Client:
    def __init__(
        self,
        app=None,
        url=None,
        socket_path=None,
        token=None,
        on_change=None,
        reconnect_sec=0.5,
        max_backoff_sec=15.0,
    ):
        self.app = app if app is not None else os.environ.get("NORESTART_APP", "")
        self.url = (url or os.environ.get("NORESTART_URL", "http://127.0.0.1:4747")).rstrip("/")
        self.socket_path = socket_path if socket_path is not None else os.environ.get("NORESTART_SOCKET", "")
        self.token = token if token is not None else os.environ.get("NORESTART_TOKEN", "")
        self.on_change = on_change or (lambda ev: None)
        self.reconnect_sec = reconnect_sec
        self.max_backoff_sec = max_backoff_sec
        self.last_event_id = 0
        self._stop = threading.Event()
        self._thread = threading.Thread(target=self._run, daemon=True)

    def start(self):
        self._thread.start()
        return self

    def close(self):
        self._stop.set()

    def ack(self, status=STATUS_OK, message=""):
        try:
            conn, prefix = _open_conn(self.socket_path, self.url, timeout=3)
            body = json.dumps(
                {
                    "app": self.app,
                    "applied": status == STATUS_OK,
                    "status": status,
                    "message": message,
                }
            ).encode("utf-8")
            headers = {"Content-Type": "application/json"}
            if self.token:
                headers["Authorization"] = f"Bearer {self.token}"
            conn.request("POST", f"{prefix}/ack", body=body, headers=headers)
            resp = conn.getresponse()
            resp.read()
            conn.close()
        except Exception:
            pass

    def _run(self):
        backoff = self.reconnect_sec
        params = {}
        if self.app:
            params["app"] = self.app
        qs = f"?{urllib.parse.urlencode(params)}" if params else ""

        while not self._stop.is_set():
            conn = None
            try:
                conn, prefix = _open_conn(self.socket_path, self.url, timeout=60)
                headers = {"Accept": "text/event-stream"}
                if self.token:
                    headers["Authorization"] = f"Bearer {self.token}"
                if self.last_event_id > 0:
                    headers["Last-Event-ID"] = str(self.last_event_id)

                conn.request("GET", f"{prefix}/events{qs}", headers=headers)
                resp = conn.getresponse()
                if resp.status in (204, 401, 403):
                    return
                if resp.status != 200:
                    raise RuntimeError(f"HTTP {resp.status}")

                backoff = self.reconnect_sec
                while not self._stop.is_set():
                    raw_line = resp.readline()
                    if not raw_line:
                        break
                    line = raw_line.decode("utf-8", errors="ignore").strip()
                    if line.startswith("id: "):
                        try:
                            eid = int(line[4:].strip())
                            if eid > self.last_event_id:
                                self.last_event_id = eid
                        except ValueError:
                            pass
                    elif line.startswith("data: "):
                        ev = json.loads(line[6:])
                        if isinstance(ev.get("id"), int) and ev["id"] > self.last_event_id:
                            self.last_event_id = ev["id"]
                        try:
                            result = self.on_change(ev)
                            if isinstance(result, str) and result in (
                                STATUS_OK,
                                STATUS_PARTIAL,
                                STATUS_ERROR,
                                STATUS_RESTART_REQUIRED,
                            ):
                                self.ack(result, result)
                            else:
                                self.ack(STATUS_OK, "applied")
                        except Exception as exc:
                            self.ack(STATUS_ERROR, str(exc))
            except Exception:
                pass
            finally:
                if conn is not None:
                    try:
                        conn.close()
                    except Exception:
                        pass
            if not self._stop.is_set():
                self._stop.wait(backoff)
                backoff = min(backoff * 2.0, self.max_backoff_sec)


def connect(app=None, url=None, socket_path=None, token=None, on_change=None, reconnect_sec=0.5):
    """Connect to the local norestart event bus in a background daemon thread."""
    return Client(
        app=app,
        url=url,
        socket_path=socket_path,
        token=token,
        on_change=on_change,
        reconnect_sec=reconnect_sec,
    ).start()
