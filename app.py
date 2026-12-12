"""Loopback-only web UI for the Sol token workload engine."""
from __future__ import annotations

import argparse
import json
import mimetypes
import threading
import webbrowser
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import urlsplit

from engine import DEFAULTS, ConfigError, Engine, ROOT, fetch_models, load_settings, normalize_config, parse_keys, preview


def _key_label(key):
    key = str(key or "")
    return "••••" + key[-4:] if len(key) > 4 else "••••"


class TeamManager:
    """One independent Engine (team) per API key.

    Each key is its own team: it gets the full configured worker count
    (concurrency is per team, never divided across keys), its own request
    counter/limits, run directory, and auto-repeat cycle. Start/Stop act on
    all teams together; the aggregated snapshot keeps the single-engine
    fields for the overview cards and adds a per-team list for team cards.
    """

    def __init__(self, local=None, run_root=None, provider=None):
        self.local = local or {}
        self.run_root = Path(run_root) if run_root else ROOT / "runs"
        self.provider = provider
        self.lock = threading.RLock()
        self.engines = []
        self.key_labels = []

    @property
    def thread(self):
        for engine in self.engines:
            if engine.thread is not None:
                return engine.thread
        return None

    def _profile(self, raw):
        config = normalize_config(raw, self.local)
        profile = {k: config[k] for k in DEFAULTS}
        return config.get("api_keys") or [], profile

    def bootstrap(self):
        if self.engines:
            return self.engines[0].bootstrap()
        return Engine(local=self.local).bootstrap()

    def start(self, raw):
        with self.lock:
            if any(e.snapshot()["running"] for e in self.engines):
                raise ConfigError("A run is already active. Stop it and wait for in-flight requests to finish.")
            keys, profile = self._profile(raw)
            started = []
            labels = []
            try:
                for idx, key in enumerate(keys):
                    team_root = self.run_root / f"team-{idx + 1}"
                    engine = Engine(local=self.local, run_root=team_root, provider=self.provider)
                    engine.start({**profile, "api_key": key, "api_keys": [key]})
                    started.append(engine)
                    labels.append(_key_label(key))
            except Exception:
                if started:
                    self.engines = started
                    self.key_labels = labels
                for engine in started:
                    engine.stop()
                raise
            self.engines = started
            self.key_labels = labels
            return self.snapshot()

    def stop(self):
        with self.lock:
            for engine in self.engines:
                engine.stop()
            return self.snapshot()

    def snapshot(self):
        with self.lock:
            engines = list(self.engines)
            labels = list(self.key_labels)
        if not engines:
            base = Engine(local=self.local)
            snap = base.snapshot()
            snap["teams"] = []
            return snap
        teams = []
        for idx, engine in enumerate(engines):
            snap = engine.snapshot()
            snap["team_index"] = idx
            snap["team_name"] = f"Team {idx + 1}"
            snap["key_label"] = labels[idx] if idx < len(labels) else "••••"
            teams.append(snap)
        counters = ("requests_started", "requests_completed", "requests_failed", "prompt_tokens",
                    "completion_tokens", "cached_tokens", "reasoning_tokens", "estimated_spend",
                    "unknown_usage_requests", "active_requests")
        stats = {k: sum(t["stats"].get(k, 0) for t in teams) for k in counters}
        elapsed = max((t["stats"].get("elapsed_seconds", 0) for t in teams), default=0)
        oldest = max((t["stats"].get("active_oldest_seconds", 0) for t in teams), default=0)
        config = teams[0]["config"]
        stats.update({
            "active_oldest_seconds": oldest,
            "initial_spend": config["initial_spend"], "target_spend": config["target_spend"],
            "progress": min(1, max(0, (config["initial_spend"] + stats["estimated_spend"]) / config["target_spend"])) if config["target_spend"] else 0,
            "elapsed_seconds": elapsed,
            "requests_per_minute": stats["requests_completed"] / elapsed * 60 if elapsed else 0,
            "tokens_per_second": (stats["prompt_tokens"] + stats["completion_tokens"]) / elapsed if elapsed else 0,
        })
        logs = []
        for team in teams:
            logs.extend(team["logs"])
        logs.sort(key=lambda e: e.get("time", ""))
        logs = logs[-250:]
        running = any(t["running"] for t in teams)
        stopping = running and all(not t["running"] or t["stopping"] for t in teams)
        last_error = next((t["last_error"] for t in teams if t.get("last_error")), None)
        preview_text = next((t["output_preview"] for t in teams if t.get("output_preview")), "")
        if running:
            stop_reason = "Running"
        else:
            stop_reason = teams[0]["stop_reason"] if teams else "Not run yet"
        started_at = next((t["started_at"] for t in teams if t.get("started_at")), None)
        stopped_at = None if running else max((t["stopped_at"] for t in teams if t["stopped_at"]), default=None)
        return {
            "running": running, "stopping": stopping,
            "run_id": teams[0]["run_id"] if teams else None,
            "started_at": started_at, "stopped_at": stopped_at,
            "stop_reason": stop_reason, "config": config, "stats": stats,
            "logs": logs, "last_error": last_error, "output_preview": preview_text,
            "teams": teams,
        }


class LocalServer(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True

    def __init__(self, address, engine):
        self.engine = engine
        super().__init__(address, Handler)


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    server_version = "SolLocal/1.0"

    def log_message(self, format, *args):
        # URLs/bodies and provider secrets never enter the access log.
        pass

    def _trusted(self):
        allowed = {f"127.0.0.1:{self.server.server_port}", f"localhost:{self.server.server_port}"}
        host = self.headers.get("Host", "").lower()
        if host not in allowed:
            return False
        origin = self.headers.get("Origin")
        if origin:
            try:
                parts = urlsplit(origin)
            except ValueError:
                return False
            if parts.scheme != "http" or parts.netloc.lower() not in allowed:
                return False
        return True

    def _send(self, status, body, content_type="application/json; charset=utf-8"):
        if isinstance(body, (dict, list)):
            body = json.dumps(body, ensure_ascii=False).encode("utf-8")
        elif isinstance(body, str):
            body = body.encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "no-store")
        self.send_header("X-Content-Type-Options", "nosniff")
        self.send_header("Referrer-Policy", "no-referrer")
        self.send_header("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
        self.end_headers()
        try:
            self.wfile.write(body)
        except (BrokenPipeError, ConnectionResetError):
            pass

    def do_GET(self):
        if not self._trusted():
            self._send(403, {"error": "Access only through this tool's local address."})
            return
        path = urlsplit(self.path).path
        if path == "/api/state":
            self._send(200, self.server.engine.snapshot())
            return
        if path == "/api/bootstrap":
            self._send(200, self.server.engine.bootstrap())
            return
        assets = {"/": "index.html", "/index.html": "index.html", "/app.js": "app.js", "/style.css": "style.css"}
        name = assets.get(path)
        if not name:
            self._send(404, {"error": "Not found."})
            return
        asset = ROOT / "web" / name
        if not asset.is_file():
            self._send(503, {"error": "UI files are incomplete."})
            return
        mime = mimetypes.guess_type(str(asset))[0] or "application/octet-stream"
        self._send(200, asset.read_bytes(), mime + "; charset=utf-8")

    def do_POST(self):
        self.close_connection = True
        if not self._trusted() or self.headers.get("X-Token-Consume") != "1":
            self._send(403, {"error": "Requests must come from the local UI and carry the X-Token-Consume header."})
            return
        if self.headers.get("Content-Type", "").split(";")[0].lower() != "application/json":
            self._send(415, {"error": "Content-Type: application/json is required."})
            return
        try:
            size = int(self.headers.get("Content-Length", "0"))
            if size < 2 or size > 128 * 1024:
                raise ConfigError("JSON body must be between 2 bytes and 128 KB.")
            self.connection.settimeout(15)
            raw = json.loads(self.rfile.read(size))
            if not isinstance(raw, dict):
                raise ConfigError("Body must be a JSON object.")
            path = urlsplit(self.path).path
            engine = self.server.engine
            if path == "/api/start":
                result = engine.start(raw)
            elif path == "/api/stop":
                result = engine.stop()
            elif path == "/api/preview":
                config = normalize_config({**raw, "stop_on_target": False}, engine.local, require_credentials=False)
                result = preview(config)
            elif path == "/api/models":
                result = {"models": fetch_models(raw, engine.local)}
            else:
                self._send(404, {"error": "API not found."})
                return
            self._send(200, result)
        except (ConfigError, ValueError, UnicodeDecodeError) as exc:
            self._send(400, {"error": str(exc)})
        except OSError:
            self._send(500, {"error": "Local read/write or connection error. Check the runs directory and write permissions."})
        except Exception:
            self._send(500, {"error": "Internal error. Check the configuration and local log."})

    def do_OPTIONS(self):
        self._send(403, {"error": "Cross-origin access is not allowed."})


def main():
    parser = argparse.ArgumentParser(description="Sol local token workload tool")
    parser.add_argument("--port", type=int, default=8765)
    parser.add_argument("--no-browser", action="store_true")
    args = parser.parse_args()
    if not 1 <= args.port <= 65535:
        parser.error("Port must be between 1 and 65535.")
    try:
        local = load_settings()
        engine = TeamManager(local=local)
        server = LocalServer(("127.0.0.1", args.port), engine)
    except (OSError, ValueError) as exc:
        print(f"Cannot start local server: {type(exc).__name__}. Check port/configuration.")
        return 1
    url = f"http://127.0.0.1:{args.port}"
    print(f"Sol Token Consume: {url}", flush=True)
    print("No API generation starts until you press Start in the UI.", flush=True)
    print("Press Ctrl+C to stop. Stop in the UI first to let active usage finish.", flush=True)
    if not args.no_browser:
        threading.Timer(0.5, lambda: webbrowser.open(url)).start()
    try:
        server.serve_forever(poll_interval=0.25)
    except KeyboardInterrupt:
        engine.stop()
        if engine.thread:
            engine.thread.join(timeout=3)
    finally:
        server.server_close()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
