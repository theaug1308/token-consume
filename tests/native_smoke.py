"""Drive the Windows GUI with a loopback fixture. No paid requests."""

import ctypes
from ctypes import wintypes
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import subprocess
import tempfile
import threading
import time

from PIL import Image
import win32con
import win32api
import win32gui
import win32process
import win32ui


ROOT = Path(__file__).resolve().parents[1]
ARTIFACTS = ROOT / ".test-artifacts"
START, STOP, PREVIEW, LOGS = 106, 107, 108, 112


def wait(check, description, timeout=12):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if result := check():
            return result
        time.sleep(.05)
    raise AssertionError(description)


def window_for(pid):
    matches = []

    def filter_window(hwnd, _):
        if (win32gui.IsWindowVisible(hwnd)
                and win32process.GetWindowThreadProcessId(hwnd)[1] == pid
                and win32gui.GetClassName(hwnd) == "TokenConsumeNativeWindow"):
            matches.append(hwnd)

    win32gui.EnumWindows(filter_window, None)
    return matches[0] if matches else None


def screenshot(hwnd):
    x1, y1, x2, y2 = win32gui.GetWindowRect(hwnd)
    width, height = x2 - x1, y2 - y1
    assert width / height > 1.45, (width, height)
    window_dc = win32gui.GetWindowDC(hwnd)
    dc = win32ui.CreateDCFromHandle(window_dc)
    buffer = dc.CreateCompatibleDC()
    bitmap = win32ui.CreateBitmap()
    bitmap.CreateCompatibleBitmap(dc, width, height)
    old_bitmap = buffer.SelectObject(bitmap)
    try:
        draw = ctypes.WinDLL("user32").PrintWindow
        draw.argtypes = [wintypes.HWND, wintypes.HDC, wintypes.UINT]
        draw.restype = wintypes.BOOL
        assert draw(hwnd, buffer.GetSafeHdc(), 2), "PrintWindow failed"
        image = Image.frombuffer("RGB", (width, height), bitmap.GetBitmapBits(True), "raw", "BGRX", 0, 1)
        assert image.getextrema() != ((0, 0), (0, 0), (0, 0)), "empty window image"
        image.save(ARTIFACTS / "token-consume-native.png")
    finally:
        buffer.SelectObject(old_bitmap)
        win32gui.DeleteObject(bitmap.GetHandle())
        buffer.DeleteDC()
        win32gui.ReleaseDC(hwnd, window_dc)


def smoke():
    release = threading.Event()
    keys = [f"native-fixture-key-{i}" for i in range(5)]
    called = []

    class Gateway(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def do_POST(self):
            key = self.headers["Authorization"].removeprefix("Bearer ")
            request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            assert key in keys and request["store"] is False
            called.append(key)
            if key == keys[0]:
                status, response = 401, {"error": {"message": "Fixture key refused"}}
            else:
                release.wait(20)
                status = 200
                response = {"id": "fixture", "status": "completed", "output_text": "READY.",
                            "usage": {"input_tokens": 256, "output_tokens": 16}}
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(json.dumps(response).encode("utf-8"))

    ARTIFACTS.mkdir(exist_ok=True)
    with tempfile.TemporaryDirectory(dir=ARTIFACTS) as folder, ThreadingHTTPServer(("127.0.0.1", 0), Gateway) as gateway:
        threading.Thread(target=gateway.serve_forever, daemon=True).start()
        config, run_dir = Path(folder, "fixture.json"), Path(folder, "runs")
        config.write_text(json.dumps({"api_keys": keys, "base_url": f"http://127.0.0.1:{gateway.server_port}",
                                      "model": "fixture-model", "concurrency": 1, "input_tokens": 256,
                                      "auto_repeat": False, "max_requests": 8, "stream": False}), encoding="utf-8")
        env = {**os.environ, "SOL_API_KEY": "", "XINGCHI_API_KEY": ""}
        process = subprocess.Popen([str(ROOT / "TokenConsume-Native.exe"), "--config", str(config),
                                    "--runs", str(run_dir)], env=env)
        try:
            hwnd = wait(lambda: window_for(process.pid), "native window did not appear")
            process_handle = win32api.OpenProcess(
                win32con.PROCESS_QUERY_INFORMATION | win32con.PROCESS_VM_READ, False, process.pid
            )
            try:
                working_set = win32process.GetProcessMemoryInfo(process_handle)["WorkingSetSize"]
            finally:
                process_handle.Close()
            start = win32gui.GetDlgItem(hwnd, START)
            stop = win32gui.GetDlgItem(hwnd, STOP)
            preview = win32gui.GetDlgItem(hwnd, PREVIEW)
            win32gui.PostMessage(preview, win32con.BM_CLICK, 0, 0)
            assert not called
            win32gui.PostMessage(start, win32con.BM_CLICK, 0, 0)
            wait(lambda: len(called) == len(keys), "expected requests on all five keys")
            wait(lambda: win32gui.IsWindowEnabled(stop) and not win32gui.IsWindowEnabled(start), "Stop is unavailable")
            logs = win32gui.GetDlgItem(hwnd, LOGS)
            wait(lambda: win32gui.SendMessage(logs, win32con.LB_GETCOUNT, 0, 0) > 5, "no request logs appeared")
            screenshot(hwnd)
            win32gui.PostMessage(stop, win32con.BM_CLICK, 0, 0)
            wait(lambda: not win32gui.IsWindowEnabled(stop), "did not enter drain")
            release.set()
            wait(lambda: win32gui.IsWindowEnabled(start), "in-flight requests did not drain")
            reports = [json.loads(path.read_text(encoding="utf-8")) for path in run_dir.glob("team-*/*/summary.json")]
            assert len(reports) == 5
            assert sum(r["stats"]["prompt_tokens"] for r in reports) == 1024
            assert sum(r["stats"]["completion_tokens"] for r in reports) == 64
            assert sum(r["stats"]["requests_failed"] for r in reports) == 1
            assert len(called) == 5
            win32gui.PostMessage(hwnd, win32con.WM_CLOSE, 0, 0)
            assert process.wait(timeout=5) == 0
            print(f"Native window verified: landscape, 5 teams, Start, Stop, usage, and close. "
                  f"Idle working set: {working_set / 1024 / 1024:.1f} MiB.")
        finally:
            release.set()
            if process.poll() is None:
                process.terminate()
                process.wait(timeout=5)
            gateway.shutdown()


if __name__ == "__main__":
    smoke()
