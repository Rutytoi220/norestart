"""
norestart drop-in SDK for Python (zero external dependencies).

Usage:
    from norestart import connect

    def on_change(event):
        print("Applying changes without restart:", event["paths"])
        reload_my_plugins(event["paths"])

    client = connect(app="my-python-app", on_change=on_change)
"""

import json
import os
import threading
import time
import urllib.parse
import urllib.request


class Client:
    def __init__(self, app=None, url=None, token=None, on_change=None, reconnect_sec=2.0):
        self.app = app if app is not None else os.environ.get("NORESTART_APP", "")
        self.url = (url or os.environ.get("NORESTART_URL", "http://127.0.0.1:4747")).rstrip("/")
        self.token = token if token is not None else os.environ.get("NORESTART_TOKEN", "")
        self.on_change = on_change or (lambda ev: None)
        self.reconnect_sec = reconnect_sec
        self._stop = threading.Event()
        self._thread = threading.Thread(target=self._run, daemon=True)

    def start(self):
        self._thread.start()
        return self

    def close(self):
        self._stop.set()

    def _ack(self, applied, message=""):
        try:
            body = json.dumps({"app": self.app, "applied": applied, "message": message}).encode()
            headers = {"Content-Type": "application/json"}
            if self.token:
                headers["Authorization"] = f"Bearer {self.token}"
            req = urllib.request.Request(f"{self.url}/ack", data=body, headers=headers, method="POST")
            with urllib.request.urlopen(req, timeout=3):
                pass
        except Exception:
            pass

    def _run(self):
        params = {}
        if self.app:
            params["app"] = self.app
        if self.token:
            params["token"] = self.token
        qs = f"?{urllib.parse.urlencode(params)}" if params else ""
        events_url = f"{self.url}/events{qs}"

        while not self._stop.is_set():
            try:
                headers = {}
                if self.token:
                    headers["Authorization"] = f"Bearer {self.token}"
                req = urllib.request.Request(events_url, headers=headers)
                with urllib.request.urlopen(req, timeout=60) as resp:
                    for raw_line in resp:
                        if self._stop.is_set():
                            return
                        line = raw_line.decode("utf-8", errors="ignore").strip()
                        if line.startswith("data: "):
                            ev = json.loads(line[6:])
                            try:
                                self.on_change(ev)
                                self._ack(True, "applied")
                            except Exception as exc:
                                self._ack(False, str(exc))
            except Exception:
                if not self._stop.is_set():
                    time.sleep(self.reconnect_sec)


def connect(app=None, url=None, token=None, on_change=None, reconnect_sec=2.0):
    """Connect to the local norestart event bus in a background daemon thread."""
    return Client(
        app=app,
        url=url,
        token=token,
        on_change=on_change,
        reconnect_sec=reconnect_sec,
    ).start()
