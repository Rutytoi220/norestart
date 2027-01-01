import time
import sys
import os

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../../sdk/python"))
from norestart import connect, STATUS_OK

def on_change(event):
    print(f"[python-app] hot reload id={event.get('id')} paths={event.get('paths')}")
    return STATUS_OK

if __name__ == "__main__":
    connect(app="python-app", on_change=on_change)
    print("python-app listening for norestart events (Ctrl+C to stop)")
    try:
        while True:
            time.sleep(1)
    except KeyboardInterrupt:
        pass
