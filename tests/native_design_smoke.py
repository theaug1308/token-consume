"""Manual GUI checks for a built Windows native application, entirely on loopback.

Example (create --work-dir with PowerShell first):
    python -B tests/native_design_smoke.py --exe TokenConsume-Native.exe --work-dir .test-artifacts/native-design-work --artifacts-dir .test-artifacts/native-design-images

Only fake keys and a loopback SSE fixture are used. No local application settings
are read. Work files are retained for inspection; this script deletes no paths.
The stable images are native-idle.png, native-running.png, native-draining.png,
native-finished.png and native-compact.png. Window sizes are logical pixels at
96 DPI (1360x900 and 1120x760), scaled to the current window DPI without resizing
captured images. --check-close-active also checks the owned confirmation dialog.
Requires Windows, pywin32, Pillow and an interactive desktop. Run manually after
building the EXE; it is intentionally outside unittest discovery.
"""
from __future__ import annotations

import argparse
from collections import Counter
import ctypes
from ctypes import wintypes
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import subprocess
import sys
import threading
import time
import uuid

from PIL import Image
import win32con
import win32gui
import win32process
import win32ui


CONTROL_IDS = {
    "url": 101, "model": 102, "workers": 103, "keys": 104, "repeat": 105,
    "start": 106, "stop": 107, "preview": 108, "models": 109, "output": 110,
    "teams": 111, "logs": 112, "response": 113, "log_tab": 114, "note": 115,
}
LOCKED_WHILE_RUNNING = ("url", "model", "workers", "keys", "repeat", "start", "preview", "models")
ES_PASSWORD = 0x0020
EM_GETPASSWORDCHAR = 0x00D2
CB_GETCOUNT = 0x0146
LVM_GETITEMCOUNT = 0x1004
IDYES = 6
WINDOW_CLASS = "TokenConsumeNativeWindow"
MODEL = "gpt-6.1-sol"
INPUT_TOKENS, OUTPUT_TOKENS = 32768, 41
USER32 = ctypes.WinDLL("user32", use_last_error=True)
PRINT_WINDOW = USER32.PrintWindow
PRINT_WINDOW.argtypes = (wintypes.HWND, wintypes.HDC, wintypes.UINT)
PRINT_WINDOW.restype = wintypes.BOOL
SEND_MESSAGE = USER32.SendMessageTimeoutW
SEND_MESSAGE.argtypes = (
    wintypes.HWND, wintypes.UINT, wintypes.WPARAM, wintypes.LPARAM,
    wintypes.UINT, wintypes.UINT, ctypes.POINTER(ctypes.c_size_t),
)
SEND_MESSAGE.restype = ctypes.c_ssize_t


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def enable_dpi_awareness():
    """Use physical window coordinates and retain the application's DPI scale."""
    try:
        setter = USER32.SetProcessDpiAwarenessContext
        setter.argtypes = (ctypes.c_void_p,)
        setter.restype = wintypes.BOOL
        if setter(ctypes.c_void_p(-4)):  # DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2
            return "per-monitor-v2"
    except AttributeError:
        pass
    try:
        setter = ctypes.WinDLL("shcore").SetProcessDpiAwareness
        setter.argtypes = (ctypes.c_int,)
        setter.restype = ctypes.c_long
        if setter(2) == 0:
            return "per-monitor"
    except (AttributeError, OSError):
        pass
    # A host may have selected awareness already. This call does not unset it.
    USER32.SetProcessDPIAware()
    return "system-or-preconfigured"


def window_dpi(hwnd):
    try:
        getter = USER32.GetDpiForWindow
        getter.argtypes = (wintypes.HWND,)
        getter.restype = wintypes.UINT
        return getter(hwnd) or 96
    except AttributeError:
        return 96


def send(hwnd, message, wparam=0, lparam=0):
    result = ctypes.c_size_t()
    ctypes.set_last_error(0)
    ok = SEND_MESSAGE(hwnd, message, wparam, lparam, 0x0001 | 0x0002, 5000, ctypes.byref(result))
    require(ok, f"Window did not answer message 0x{message:04x}; Windows error {ctypes.get_last_error()}")
    return result.value


def control_text(hwnd):
    # GetWindowText cannot reliably read another process's EDIT control.
    length = send(hwnd, win32con.WM_GETTEXTLENGTH)
    require(length <= 2 * 1024 * 1024, "Control text exceeds the smoke-test read limit")
    buffer = ctypes.create_unicode_buffer(length + 1)
    send(hwnd, win32con.WM_GETTEXT, len(buffer), ctypes.addressof(buffer))
    return buffer.value


def set_control_text(hwnd, value):
    buffer = ctypes.create_unicode_buffer(value)
    send(hwnd, win32con.WM_SETTEXT, 0, ctypes.addressof(buffer))
    require(control_text(hwnd) == value, "Native control did not accept edited text")


def click(hwnd, description):
    require(win32gui.IsWindowVisible(hwnd), f"{description} is not visible")
    require(win32gui.IsWindowEnabled(hwnd), f"{description} is disabled")
    send(hwnd, win32con.BM_CLICK)


def windows_for(pid, class_name, owner=None):
    found = []

    def visit(hwnd, _):
        if (win32gui.IsWindowVisible(hwnd)
                and win32process.GetWindowThreadProcessId(hwnd)[1] == pid
                and win32gui.GetClassName(hwnd) == class_name
                and (owner is None or win32gui.GetWindow(hwnd, win32con.GW_OWNER) == owner)):
            found.append(hwnd)

    win32gui.EnumWindows(visit, None)
    return found


def wait_for(check, description, process=None, fixture=None, timeout=20):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if fixture is not None:
            fixture.assert_healthy()
        if process is not None and process.poll() is not None:
            raise AssertionError(f"{description}: owned application exited with code {process.returncode}")
        if result := check():
            return result
        time.sleep(0.05)
    raise AssertionError(f"Timed out after {timeout:g}s: {description}")


def capture(hwnd, path):
    # Flush the timer snapshot after fixture completions before repainting pixels.
    send(hwnd, win32con.WM_TIMER, 1, 0)
    win32gui.RedrawWindow(hwnd, None, None,
                          win32con.RDW_INVALIDATE | win32con.RDW_UPDATENOW | win32con.RDW_ALLCHILDREN)
    left, top, right, bottom = win32gui.GetWindowRect(hwnd)
    width, height = right - left, bottom - top
    require(width > 0 and height > 0, "Cannot capture a zero-sized window")
    window_dc = win32gui.GetWindowDC(hwnd)
    require(window_dc, "GetWindowDC failed")
    source = win32ui.CreateDCFromHandle(window_dc)
    memory = None
    bitmap = None
    old_bitmap = None
    try:
        memory = source.CreateCompatibleDC()
        bitmap = win32ui.CreateBitmap()
        bitmap.CreateCompatibleBitmap(source, width, height)
        old_bitmap = memory.SelectObject(bitmap)
        require(PRINT_WINDOW(hwnd, memory.GetSafeHdc(), 2), "PrintWindow failed")
        image = Image.frombuffer("RGB", (width, height), bitmap.GetBitmapBits(True), "raw", "BGRX", 0, 1)
        require(any(low != high for low, high in image.getextrema()), "PrintWindow returned a blank image")
        image.save(path)
    finally:
        if old_bitmap is not None:
            memory.SelectObject(old_bitmap)
        if bitmap is not None:
            win32gui.DeleteObject(bitmap.GetHandle())
        if memory is not None:
            memory.DeleteDC()
        win32gui.ReleaseDC(hwnd, window_dc)
    return {"path": str(path), "physical_size": [width, height]}


def controls_for(hwnd):
    controls = {}
    for name, control_id in CONTROL_IDS.items():
        control = win32gui.GetDlgItem(hwnd, control_id)
        require(control and win32gui.IsWindow(control), f"Missing {name} control (ID {control_id})")
        controls[name] = control
    key_style = win32gui.GetWindowLong(controls["keys"], win32con.GWL_STYLE)
    require(key_style & ES_PASSWORD, "API key control lost ES_PASSWORD masking")
    require(send(controls["keys"], EM_GETPASSWORDCHAR) != 0, "API key control has no password mask character")
    return controls


def inspect_layout(hwnd, controls, logical_width, logical_height, process, fixture):
    dpi = window_dpi(hwnd)
    width, height = (round(value * dpi / 96) for value in (logical_width, logical_height))
    win32gui.ShowWindow(hwnd, win32con.SW_RESTORE)
    win32gui.SetWindowPos(hwnd, 0, 0, 0, width, height,
                          win32con.SWP_NOMOVE | win32con.SWP_NOZORDER | win32con.SWP_NOACTIVATE)
    wait_for(lambda: tuple(win32gui.GetWindowRect(hwnd)[i + 2] - win32gui.GetWindowRect(hwnd)[i]
                           for i in (0, 1)) == (width, height),
             f"resize to {logical_width}x{logical_height} at {dpi} DPI", process, fixture)
    _, _, client_width, client_height = win32gui.GetClientRect(hwnd)
    rectangles = {}
    for name, control in controls.items():
        left, top, right, bottom = win32gui.GetWindowRect(control)
        left, top = win32gui.ScreenToClient(hwnd, (left, top))
        right, bottom = win32gui.ScreenToClient(hwnd, (right, bottom))
        rect = [left, top, right, bottom]
        require(right > left and bottom > top, f"{name} has an empty control rectangle: {rect}")
        require(left >= -1 and top >= -1 and right <= client_width + 1 and bottom <= client_height + 1,
                f"{name} (ID {CONTROL_IDS[name]}) extends outside client {client_width}x{client_height}: {rect}")
        rectangles[name] = rect
    return {"logical_window_size": [logical_width, logical_height], "dpi": dpi,
            "physical_window_size": [width, height], "client_size": [client_width, client_height],
            "controls": rectangles}


class LoopbackFixture:
    """One failing key and four independently releasable, real SSE connections."""

    def __init__(self):
        nonce = uuid.uuid4().hex[:10]
        self.keys = [f"native-design-fake-{nonce}-team-{index:04d}" for index in range(5)]
        self.releases = [threading.Event() for _ in self.keys]
        self.lock = threading.Lock()
        self.calls = []
        self.errors = []
        self.models_calls = 0
        self.completed = set()
        self.server = None
        self.thread = None

    def assert_healthy(self):
        with self.lock:
            errors = list(self.errors)
        require(not errors, "Loopback fixture failed: " + "; ".join(errors))

    def snapshot(self):
        with self.lock:
            return {"generation_team_indices": list(self.calls), "models_calls": self.models_calls,
                    "completed_team_indices": sorted(self.completed), "errors": list(self.errors)}

    def release(self, indices=range(5)):
        for index in indices:
            self.releases[index].set()

    def __enter__(self):
        fixture = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, *_):
                pass

            def json_response(self, status, body):
                raw = json.dumps(body).encode("utf-8")
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(raw)))
                self.send_header("Connection", "close")
                self.end_headers()
                self.wfile.write(raw)
                self.wfile.flush()
                self.close_connection = True

            def key_index(self):
                value = self.headers.get("Authorization", "")
                require(value.startswith("Bearer "), "Missing fixture Authorization")
                key = value[len("Bearer "):]
                require(key in fixture.keys, "Application sent an unexpected key to the loopback fixture")
                return fixture.keys.index(key)

            def record_error(self, exc):
                # Messages never contain request headers or bodies.
                with fixture.lock:
                    fixture.errors.append(f"{type(exc).__name__}: {exc}")
                self.close_connection = True

            def do_GET(self):
                try:
                    require(self.path == "/v1/models", f"Unexpected fixture GET path: {self.path}")
                    self.key_index()
                    with fixture.lock:
                        fixture.models_calls += 1
                    self.json_response(200, {"data": [{"id": MODEL}]})
                except Exception as exc:
                    self.record_error(exc)

            def do_POST(self):
                try:
                    require(self.path == "/v1/responses", f"Unexpected fixture POST path: {self.path}")
                    index = self.key_index()
                    size = int(self.headers.get("Content-Length", "0"))
                    require(0 < size <= 2 * 1024 * 1024, "Unexpected fixture request size")
                    body = json.loads(self.rfile.read(size))
                    require(body.get("model") == MODEL, "Wrong fixture model")
                    require(body.get("stream") is True and body.get("store") is False,
                            "Expected stream=true and store=false")
                    require("previous_response_id" not in body, "Unexpected conversation history")
                    content = body.get("input", [{}])[0].get("content", [])
                    require(isinstance(content, list) and content and content[0].get("type") == "input_text",
                            "Expected Responses input_text content")
                    with fixture.lock:
                        fixture.calls.append(index)
                    if index == 0:
                        self.json_response(401, {"error": {"message": "Offline fixture key refused", "code": "invalid_api_key"}})
                        return
                    self.send_response(200)
                    self.send_header("Content-Type", "text/event-stream; charset=utf-8")
                    self.send_header("Cache-Control", "no-cache")
                    self.send_header("Connection", "close")
                    self.end_headers()
                    self.event({"type": "response.created", "response": {"id": f"fixture-{index}", "status": "in_progress"}})
                    deadline = time.monotonic() + 90
                    while not fixture.releases[index].wait(0.2):
                        require(time.monotonic() < deadline, "Fixture was not released within 90 seconds")
                        self.wfile.write(b": fixture keepalive\n\n")
                        self.wfile.flush()
                    self.event({"type": "response.output_text.delta", "delta": "READY."})
                    self.event({"type": "response.completed", "response": {
                        "id": f"fixture-{index}", "status": "completed", "output_text": "READY.",
                        "usage": {"input_tokens": INPUT_TOKENS, "output_tokens": OUTPUT_TOKENS,
                                  "input_tokens_details": {"cached_tokens": 4096},
                                  "output_tokens_details": {"reasoning_tokens": 17}},
                    }})
                    with fixture.lock:
                        fixture.completed.add(index)
                    self.close_connection = True
                except Exception as exc:
                    self.record_error(exc)

            def event(self, value):
                self.wfile.write(("data: " + json.dumps(value) + "\n\n").encode("utf-8"))
                self.wfile.flush()

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.server.daemon_threads = True
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        return self

    def __exit__(self, *_):
        self.release()
        if self.server is not None:
            self.server.shutdown()
            self.server.server_close()
        if self.thread is not None:
            self.thread.join(timeout=5)


def stop_owned_process(process):
    """Popen's handle identifies only the application this script created."""
    if process is None or process.poll() is not None:
        return
    try:
        process.wait(timeout=3)
    except subprocess.TimeoutExpired:
        process.terminate()
        try:
            process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait(timeout=5)


def validate_summaries(run_dir, fixture):
    reports = sorted(run_dir.glob("team-*/*/summary.json"))
    require(len(reports) == 5, f"Expected 5 team summaries, found {len(reports)} under {run_dir}")
    totals = Counter()
    for report in reports:
        raw = report.read_text(encoding="utf-8")
        require(not any(key in raw for key in fixture.keys), f"Full fixture key leaked into {report.name}")
        result = json.loads(raw)
        require(not result["running"] and not result["stopping"], f"Unfinished summary: {report}")
        require(result["config"]["stream"] is True, "Summary does not record streaming mode")
        stats = result["stats"]
        index = result["team_index"]
        require(stats["requests_started"] == 1, f"Team {index + 1} dispatched more than one request")
        if index == 0:
            require(stats["requests_failed"] == 1 and stats["requests_completed"] == 0,
                    "The 401 team did not stop after its single failed request")
        else:
            require(stats["requests_completed"] == 1 and stats["requests_failed"] == 0,
                    f"Team {index + 1} did not complete exactly once")
            require(stats["prompt_tokens"] == INPUT_TOKENS and stats["completion_tokens"] == OUTPUT_TOKENS,
                    f"Team {index + 1} lost SSE completion usage")
        for key in ("requests_started", "requests_completed", "requests_failed", "prompt_tokens",
                    "completion_tokens", "cached_tokens", "reasoning_tokens", "unknown_usage_requests"):
            totals[key] += result["stats"].get(key, 0)
    expected = {"requests_started": 5, "requests_completed": 4, "requests_failed": 1,
                "prompt_tokens": 4 * INPUT_TOKENS, "completion_tokens": 4 * OUTPUT_TOKENS,
                "cached_tokens": 4 * 4096, "reasoning_tokens": 4 * 17, "unknown_usage_requests": 0}
    require(dict(totals) == expected, f"Unexpected final usage: {dict(totals)}; expected {expected}")
    observed = fixture.snapshot()
    require(Counter(observed["generation_team_indices"]) == Counter(range(5)),
            f"Expected one generation per fixture key, got team indices {observed['generation_team_indices']}")
    fixture.assert_healthy()
    return {"summary_paths": [str(path) for path in reports], "totals": dict(totals)}


def run_scenario(exe, work_dir, artifacts_dir, close_active=False):
    scenario = "close-active" if close_active else "main"
    folder = work_dir / f"{scenario}-{uuid.uuid4().hex[:10]}"
    folder.mkdir()  # Default permissions deliberately preserve workspace inheritance.
    run_dir = folder / "runs"
    config_path = folder / "fixture.json"
    process = None
    result = {"scenario": scenario, "work_dir": str(folder), "images": [], "layouts": [], "phase": "fixture"}
    with LoopbackFixture() as fixture:
        config_path.write_text(json.dumps({
            "api_keys": fixture.keys, "base_url": f"http://127.0.0.1:{fixture.server.server_port}",
            "model": MODEL, "concurrency": 1, "input_tokens": INPUT_TOKENS,
            "output_tokens": 512, "auto_repeat": False, "max_requests": 1,
            "max_minutes": 2, "request_timeout": 60, "stream": True, "stop_on_target": False,
        }), encoding="utf-8")
        try:
            result["phase"] = "startup"
            env = {**os.environ, "SOL_API_KEY": "", "XINGCHI_API_KEY": ""}
            process = subprocess.Popen([str(exe), "--config", str(config_path), "--runs", str(run_dir)],
                                       cwd=work_dir, env=env)
            hwnd = wait_for(lambda: next(iter(windows_for(process.pid, WINDOW_CLASS)), None),
                            "native application window did not appear", process, fixture)
            controls = controls_for(hwnd)
            require(win32gui.IsWindowEnabled(controls["start"]), "Start must be enabled while idle")
            require(not win32gui.IsWindowEnabled(controls["stop"]), "Stop must be disabled while idle")
            result["phase"] = "idle-layout"
            result["layouts"].append(inspect_layout(hwnd, controls, 1360, 900, process, fixture))
            if not close_active:
                result["images"].append(capture(hwnd, artifacts_dir / "native-idle.png"))
            before = time.monotonic()
            wait_for(lambda: time.monotonic() - before >= 0.6,
                     "idle observation", process, fixture)
            require(not fixture.snapshot()["generation_team_indices"], "Generation started before Start")
            set_control_text(controls["workers"], "0")
            click(controls["start"], "Start with invalid worker count")
            validation = control_text(controls["note"])
            require("1 đến 64" in validation, "Native status control did not expose the worker validation error")
            require(not fixture.snapshot()["generation_team_indices"], "Invalid settings sent a generation request")
            result["validation_message"] = validation
            set_control_text(controls["workers"], "1")
            click(controls["preview"], "Preview")
            require(not fixture.snapshot()["generation_team_indices"], "Preview sent a generation request")
            click(controls["models"], "Models")
            wait_for(lambda: fixture.snapshot()["models_calls"] == 1
                     and send(controls["model"], CB_GETCOUNT) == 1
                     and win32gui.IsWindowEnabled(controls["start"]),
                     "model discovery did not populate the native model dropdown", process, fixture)
            require(not fixture.snapshot()["generation_team_indices"], "Model discovery sent a generation request")
            result["phase"] = "running"
            click(controls["start"], "Start")
            wait_for(lambda: len(fixture.snapshot()["generation_team_indices"]) == 5
                     and len(list(run_dir.glob("team-*/*/summary.json"))) == 1
                     and send(controls["teams"], LVM_GETITEMCOUNT) == 5
                     and win32gui.IsWindowEnabled(controls["stop"])
                     and not win32gui.IsWindowEnabled(controls["start"]),
                     "expected 5 teams, four blocked requests and available Stop", process, fixture)
            for name in LOCKED_WHILE_RUNNING:
                require(not win32gui.IsWindowEnabled(controls[name]), f"{name} is editable while running")
            image_name = "native-close-active-running.png" if close_active else "native-running.png"
            result["images"].append(capture(hwnd, artifacts_dir / image_name))
            if close_active:
                result["phase"] = "active-close-confirmation"
                win32gui.PostMessage(hwnd, win32con.WM_CLOSE, 0, 0)
                dialog = wait_for(lambda: next(iter(windows_for(process.pid, "#32770", owner=hwnd)), None),
                                  "owned active-close confirmation did not appear", process, fixture)
                yes = win32gui.GetDlgItem(dialog, IDYES)
                require(yes and win32gui.GetClassName(yes).lower() == "button", "Owned modal has no Yes button (ID 6)")
                # The dialog's PID, owner, class and button ID are all verified first.
                click(yes, "Yes in owned close confirmation")
            else:
                # Finish two teams first, retaining two blocked requests for a useful progress image.
                fixture.release((1, 2))
                wait_for(lambda: len(list(run_dir.glob("team-*/*/summary.json"))) == 3
                         and win32gui.IsWindowEnabled(controls["output"]),
                         "two successful teams did not finish while two remain active", process, fixture)
                result["images"].append(capture(hwnd, artifacts_dir / "native-running-progress.png"))
                click(controls["stop"], "Stop")
            result["phase"] = "draining"
            wait_for(lambda: not win32gui.IsWindowEnabled(controls["stop"])
                     and not win32gui.IsWindowEnabled(controls["start"]),
                     "Stop must keep Start disabled while requests drain", process, fixture)
            require(process.poll() is None and win32gui.IsWindow(hwnd), "Application exited before blocked usage drained")
            image_name = "native-close-active-draining.png" if close_active else "native-draining.png"
            result["images"].append(capture(hwnd, artifacts_dir / image_name))
            fixture.release()
            result["phase"] = "finished"
            if close_active:
                require(process.wait(timeout=20) == 0, "Active-close application did not exit cleanly after draining")
            else:
                wait_for(lambda: win32gui.IsWindowEnabled(controls["start"])
                         and not win32gui.IsWindowEnabled(controls["stop"]),
                         "requests did not drain and re-enable Start", process, fixture)
                result["images"].append(capture(hwnd, artifacts_dir / "native-finished.png"))
                result["layouts"].append(inspect_layout(hwnd, controls, 1120, 760, process, fixture))
                result["images"].append(capture(hwnd, artifacts_dir / "native-compact.png"))
                click(controls["output"], "Response toggle")
                require(win32gui.IsWindowVisible(controls["response"]), "Response toggle did not display model output")
                require("READY." in control_text(controls["response"]), "Model output was not shown")
                # The alternate response control must also fit at the compact size.
                result["layouts"].append(inspect_layout(hwnd, controls, 1120, 760, process, fixture))
                result["images"].append(capture(hwnd, artifacts_dir / "native-response.png"))
                click(controls["log_tab"], "Log toggle")
                require(win32gui.IsWindowVisible(controls["logs"])
                        and not win32gui.IsWindowVisible(controls["response"]), "Log toggle did not restore the activity pane")
                win32gui.PostMessage(hwnd, win32con.WM_CLOSE, 0, 0)
                require(process.wait(timeout=10) == 0, "Idle application did not exit cleanly")
            result.update(validate_summaries(run_dir, fixture))
            result["fixture"] = fixture.snapshot()
            result["phase"] = "passed"
            return result
        except Exception as exc:
            result["error"] = f"{type(exc).__name__}: {exc}"
            result["fixture"] = fixture.snapshot()
            try:
                (artifacts_dir / f"native-{scenario}-failure.json").write_text(
                    json.dumps(result, ensure_ascii=False, indent=2), encoding="utf-8")
            except OSError as report_error:
                print(f"Could not write failure report: {report_error}", file=sys.stderr)
            raise
        finally:
            fixture.release()
            stop_owned_process(process)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--exe", type=Path, required=True, help="Built native Windows EXE to launch")
    parser.add_argument("--work-dir", type=Path, required=True, help="Existing writable work directory; create it with PowerShell first")
    parser.add_argument("--artifacts-dir", type=Path, required=True, help="Directory for stable screenshots and JSON reports")
    parser.add_argument("--check-close-active", action="store_true", help="Also launch a second offline session and confirm close while active")
    args = parser.parse_args()
    exe, work_dir, artifacts_dir = (path.expanduser().resolve() for path in (args.exe, args.work_dir, args.artifacts_dir))
    if not exe.is_file():
        parser.error(f"Native EXE does not exist: {exe}")
    if not work_dir.is_dir():
        parser.error(f"--work-dir must already exist (create it with PowerShell): {work_dir}")
    try:
        artifacts_dir.mkdir(parents=True, exist_ok=True)  # No restrictive permission mode or tempfile.
        awareness = enable_dpi_awareness()
        scenarios = [run_scenario(exe, work_dir, artifacts_dir)]
        if args.check_close_active:
            scenarios.append(run_scenario(exe, work_dir, artifacts_dir, close_active=True))
        report = {"ok": True, "exe": str(exe), "dpi_awareness": awareness, "scenarios": scenarios}
        (artifacts_dir / "native-design-report.json").write_text(
            json.dumps(report, ensure_ascii=False, indent=2), encoding="utf-8")
    except Exception as exc:
        print(f"Native design smoke failed: {type(exc).__name__}: {exc}", file=sys.stderr)
        print("No Windows permissions were changed. Inspect the phase report and retained work files.", file=sys.stderr)
        return 1
    print("Native design smoke passed: 5 teams, loopback SSE, Start/Stop drain, usage, key masking, "
          "1360x900 and 1120x760 layouts, screenshots and clean close.")
    print(f"Artifacts: {artifacts_dir}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
