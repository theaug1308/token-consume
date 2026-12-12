"""Optional Windows smoke test for the built Go application, using fake keys."""
import json
import os
from pathlib import Path
import socket
import subprocess
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.request import urlopen

from playwright.sync_api import expect, sync_playwright


ROOT = Path(__file__).resolve().parents[1]
ARTIFACTS = ROOT / ".test-artifacts"


def smoke():
    release = threading.Event()
    called = []
    keys = [f"offline-fake-key-{i}" for i in range(5)]

    class Gateway(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def send(self, code, value):
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(json.dumps(value).encode("utf-8"))

        def do_GET(self):
            assert self.path == "/v1/models"
            self.send(200, {"data": [{"id": "fixture-model"}]})

        def do_POST(self):
            assert self.path == "/v1/responses"
            key = self.headers["Authorization"].removeprefix("Bearer ")
            body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            assert key in keys and body["store"] is False
            called.append(key)
            if key == keys[0]:
                self.send(401, {"error": {"message": "Invalid key in fixture"}})
                return
            release.wait(25)
            self.send(200, {"id": "offline", "status": "completed", "output_text": "READY.",
                            "usage": {"input_tokens": 256, "output_tokens": 16}})

    ARTIFACTS.mkdir(exist_ok=True)
    with tempfile.TemporaryDirectory(dir=ARTIFACTS) as folder, ThreadingHTTPServer(("127.0.0.1", 0), Gateway) as gateway:
        threading.Thread(target=gateway.serve_forever, daemon=True).start()
        with socket.socket() as lease:
            lease.bind(("127.0.0.1", 0))
            port = lease.getsockname()[1]
        addr = f"http://127.0.0.1:{port}"
        config = Path(folder, "fixture.json")
        results = Path(folder, "runs")
        config.write_text(json.dumps({"api_keys": keys, "base_url": f"http://127.0.0.1:{gateway.server_port}",
                                      "model": "fixture-model", "concurrency": 1, "input_tokens": 256,
                                      "auto_repeat": False, "max_requests": 10, "stream": False}), encoding="utf-8")
        env = {**os.environ, "SOL_API_KEY": "", "XINGCHI_API_KEY": ""}
        proc = subprocess.Popen([str(ROOT / "TokenConsume.exe"), "--no-browser", "--port", str(port),
                                 "--config", str(config), "--runs", str(results)], env=env)
        try:
            for _ in range(100):
                try:
                    with urlopen(addr + "/api/bootstrap", timeout=.2) as response:
                        boot = json.load(response)
                    break
                except OSError:
                    assert proc.poll() is None, "Application exited during startup"
                    time.sleep(.05)
            else:
                raise AssertionError("Application did not listen on loopback")
            assert boot["key_count"] == 5 and not any(key in json.dumps(boot) for key in keys)
            chrome = Path(os.environ["ProgramFiles"], "Google", "Chrome", "Application", "chrome.exe")
            with sync_playwright() as p:
                browser = p.chromium.launch(executable_path=str(chrome) if chrome.exists() else None)
                page = browser.new_page(viewport={"width": 1366, "height": 900})
                errors = []
                page.on("pageerror", lambda error: errors.append(str(error)))
                page.goto(addr)
                expect(page.locator("#connection")).to_have_text("Đã kết nối")
                page.get_by_role("button", name="Ước tính").click()
                expect(page.locator("#tool-result")).to_contain_text("256")
                page.get_by_role("button", name="Tìm model").click()
                expect(page.locator("#tool-result")).to_contain_text("1 model")
                assert called == []
                page.get_by_role("button", name="Bắt đầu").click()
                expect(page.locator("#team-rows tr")).to_have_count(5)
                expect(page.locator("#team-rows tr").first).to_contain_text("Lỗi", timeout=8000)
                expect(page.locator("#active")).to_have_text("4")
                expect(page.locator("#stop")).to_be_enabled()
                page.screenshot(path=ARTIFACTS / "token-consume-desktop.png", full_page=True)
                page.get_by_role("button", name="Dừng", exact=True).click()
                expect(page.locator("#state-label")).to_have_text("Đang dừng")
                release.set()
                expect(page.locator("#completed")).to_have_text("4", timeout=8000)
                expect(page.locator("#tokens")).to_have_text("1.088")
                assert sorted(called) == sorted(keys)
                page.set_viewport_size({"width": 390, "height": 844})
                assert page.evaluate("document.documentElement.scrollWidth === innerWidth")
                page.screenshot(path=ARTIFACTS / "token-consume-mobile.png", full_page=True)
                assert not errors, errors
                page.get_by_role("button", name="Thoát ứng dụng").click()
                expect(page.locator("#connection")).to_have_text("Đã thoát")
                browser.close()
            assert proc.wait(timeout=5) == 0
            reports = list(results.glob("team-*/*/summary.json"))
            assert len(reports) == 5
            for report in reports:
                raw = report.read_text(encoding="utf-8")
                assert not any(key in raw for key in keys)
                final = json.loads(raw)
                assert not final["running"] and not final["stopping"]
            print("Browser smoke passed: 5 teams, mixed stop, drain, usage, mobile viewport and quit.")
        finally:
            release.set()
            if proc.poll() is None:
                proc.terminate()
                proc.wait(timeout=5)
            gateway.shutdown()


if __name__ == "__main__":
    smoke()
