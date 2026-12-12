"""Offline integration tests. All HTTP traffic stays on loopback."""
from __future__ import annotations

import io
import json
import tempfile
import threading
import time
import unittest
from email.message import Message
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.error import HTTPError
from urllib.request import Request, urlopen
from unittest.mock import patch

import sys
sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from app import LocalServer, TeamManager
from engine import (ConfigError, DEFAULTS, Engine, ProviderError, TIME_LIMIT_REASON, api_url, call_provider,
                    consume_response, make_input, normalize_config, parse_usage, preview)


def config(**changes):
    return normalize_config({"api_key": "test-secret-key", "input_tokens": 256, "output_tokens": 32,
                             "concurrency": 2, "max_requests": 4, "stop_on_target": False,
                             "auto_repeat": False, "rpm_limit": 1000, **changes})


class ByteStream(io.BytesIO):
    def __init__(self, value, mime):
        super().__init__(value)
        self.headers = Message()
        self.headers["Content-Type"] = mime


class MockProvider(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def do_POST(self):
        data = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        self.server.calls.append({"path": self.path, "data": data, "headers": dict(self.headers)})
        if getattr(self.server, "keepalive", False):
            self.send_response(self.server.error_status or 200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Connection", "close")
            self.end_headers()
            deadline = time.monotonic() + 2
            try:
                while time.monotonic() < deadline:
                    self.wfile.write(b": keepalive\n\n")
                    self.wfile.flush()
                    threading.Event().wait(.02)
            except (OSError, ValueError):
                pass
            self.close_connection = True
            return
        if self.server.error_status:
            error = {"message": "mock refused"}
            if getattr(self.server, "error_code", ""):
                error["code"] = self.server.error_code
            value = json.dumps({"error": error}).encode()
            self.send_response(self.server.error_status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(value)))
            self.end_headers()
            self.wfile.write(value)
            return
        response = {"id": "resp_mock", "status": "completed", "usage": {"input_tokens": 1000, "output_tokens": 200, "input_tokens_details": {"cached_tokens": 400}, "output_tokens_details": {"reasoning_tokens": 50}}, "output": [{"type": "message", "content": [{"type": "output_text", "text": "Validated mock output"}]}]}
        events = [
            {"type": "response.created", "response": {"id": "resp_mock", "status": "in_progress"}},
            {"type": "response.output_text.delta", "delta": "Validated mock output"},
            {"type": "response.completed", "response": response},
        ]
        value = ("".join("event: " + event["type"] + "\r\ndata: " + json.dumps(event) + "\r\n\r\n" for event in events) + "data: [DONE]\r\n\r\n").encode()
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Content-Length", str(len(value)))
        self.end_headers()
        self.wfile.write(value)

    def do_GET(self):
        value = b'{"data":[{"id":"gpt-6.1-sol"}]}'
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(value)))
        self.end_headers()
        self.wfile.write(value)


class EngineTests(unittest.TestCase):
    def setUp(self):
        artifacts = Path(__file__).resolve().parents[1] / ".test-artifacts"
        artifacts.mkdir(exist_ok=True)
        self.temp = tempfile.TemporaryDirectory(dir=artifacts)
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), MockProvider)
        self.server.calls = []
        self.server.error_status = 0
        self.server.daemon_threads = True
        self.server_thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.server_thread.start()
        self.base = f"http://127.0.0.1:{self.server.server_port}"

    def tearDown(self):
        self.server.shutdown()
        self.server.server_close()
        self.server_thread.join(timeout=2)
        self.temp.cleanup()

    def engine(self, provider=None):
        return Engine(local={"api_key": "test-secret-key"}, run_root=self.temp.name, provider=provider)

    def finish(self, engine):
        engine.thread.join(timeout=6)
        self.assertFalse(engine.thread.is_alive(), "Engine failed to finish")
        self.assertFalse(engine.snapshot()["running"])
        return engine.snapshot()

    def test_endpoint_and_validation(self):
        self.assertEqual(api_url("https://gateway.test", "responses"), "https://gateway.test/v1/responses")
        self.assertEqual(api_url("https://gateway.test/v1/responses", "responses"), "https://gateway.test/v1/responses")
        self.assertEqual(api_url("https://gateway.test/v1/chat/completions", "responses"), "https://gateway.test/v1/responses")
        self.assertEqual(api_url("https://gateway.test/v1/chat/completions", "models"), "https://gateway.test/v1/models")
        self.assertEqual(api_url("https://gateway.test/v1/models", "responses"), "https://gateway.test/v1/responses")
        self.assertEqual(api_url("https://gateway.test/proxy/v1/", "models"), "https://gateway.test/proxy/v1/models")
        with self.assertRaises(ConfigError):
            config(stream="yes")
        with self.assertRaises(ConfigError):
            config(base_url="https://key:secret@gateway.test")
        with self.assertRaises(ConfigError):
            config(concurrency=1.5)
        with self.assertRaises(ConfigError):
            config(input_price=float("nan"))
        with self.assertRaises(ConfigError):
            config(stop_on_target=True)
        with self.assertRaises(ConfigError):
            config(user_agent="cursor/1.2\nInjected: header")

    def test_context_varied_and_fixed(self):
        cfg = config(input_tokens=32768)
        first, second = make_input(cfg), make_input(cfg)
        self.assertEqual(len(first), 32768 * 4)
        self.assertNotEqual(first[:128], second[:128])
        cfg["input_strategy"] = "fixed"
        self.assertEqual(make_input(cfg, 1), make_input(cfg, 2))
        result = preview(cfg)
        self.assertIsNone(result["estimated_remaining_requests"])

    def test_responses_http_sse_contract_and_accounting(self):
        engine = self.engine()
        engine.start(config(base_url=self.base, stream=True, input_price=10, cached_input_price=2, output_price=20))
        result = self.finish(engine)
        stats = result["stats"]
        self.assertEqual(stats["requests_completed"], 4)
        self.assertEqual(stats["prompt_tokens"], 4000)
        self.assertEqual(stats["completion_tokens"], 800)
        self.assertEqual(stats["reasoning_tokens"], 200)
        # Reasoning is already included in output_tokens.
        self.assertAlmostEqual(stats["estimated_spend"], 4 * (600 * 10 + 400 * 2 + 200 * 20) / 1e6)
        self.assertNotIn("api_key", result["config"])
        for call in self.server.calls:
            self.assertEqual(call["path"], "/v1/responses")
            self.assertEqual(call["headers"]["User-Agent"], "cursor/1.2")
            self.assertEqual(call["headers"]["Authorization"], "Bearer test-secret-key")
            self.assertEqual(call["data"]["max_output_tokens"], 32)
            self.assertNotIn("previous_response_id", call["data"])
            self.assertFalse(call["data"]["store"])
            self.assertTrue(call["data"]["stream"])
            self.assertEqual(call["data"]["input"][0]["content"][0]["type"], "input_text")
        summary = Path(engine.run_dir, "summary.json").read_text(encoding="utf-8")
        self.assertNotIn("test-secret-key", summary)
        self.assertEqual(result["output_preview"], "Validated mock output")

    def test_json_and_incomplete_sse(self):
        payload = {"status": "incomplete", "usage": {"input_tokens": 10, "output_tokens": 20}, "output": []}
        usage, _, _, status = consume_response(ByteStream(json.dumps(payload).encode(), "application/json"))
        self.assertEqual(status, "incomplete")
        self.assertEqual(usage["completion_tokens"], 20)
        with self.assertRaises(ProviderError):
            consume_response(ByteStream(b'data: {"type":"response.output_text.delta","delta":"partial"}\n\n', "text/event-stream"))
        with self.assertRaises(ProviderError):
            consume_response(ByteStream(b'<html>not json</html>', "text/html"))
        self.assertIsNone(parse_usage({"input_tokens": 1, "output_tokens": 1, "input_tokens_details": {"cached_tokens": 2}}))

    def test_401_stops_without_retries(self):
        self.server.error_status = 401
        engine = self.engine()
        engine.start(config(base_url=self.base, concurrency=1, max_requests=50))
        result = self.finish(engine)
        self.assertEqual(result["stats"]["requests_started"], 1)
        self.assertEqual(result["stats"]["requests_failed"], 1)
        self.assertIn("Gateway refused", result["stop_reason"])
        self.assertIn("401", result["last_error"])

    def test_nonstream_flag_sent_and_parsed(self):
        engine = self.engine()
        engine.start(config(base_url=self.base, stream=False))
        result = self.finish(engine)
        self.assertEqual(result["stats"]["requests_completed"], 4)
        for call in self.server.calls:
            self.assertFalse(call["data"]["stream"])
            self.assertIsInstance(call["data"]["input"][0]["content"], str)

    def test_model_not_found_and_billing_classified(self):
        self.server.error_status = 404
        self.server.error_code = "model_not_found"
        engine = self.engine()
        engine.start(config(base_url=self.base, concurrency=1, max_requests=50))
        result = self.finish(engine)
        self.assertEqual(result["stats"]["requests_started"], 1)
        self.assertIn("model_not_found", result["last_error"])
        self.assertIn("model_not_found", result["stop_reason"])
        self.assertIn("/v1/models", result["stop_reason"])
        self.server.error_status = 403
        self.server.error_code = "billing_error"
        engine = self.engine()
        engine.start(config(base_url=self.base, concurrency=1, max_requests=50))
        result = self.finish(engine)
        self.assertEqual(result["stats"]["requests_started"], 1)
        self.assertIn("billing_error", result["last_error"])
        self.assertIn("billing", result["stop_reason"].lower())

    def test_xingchi_env_var_key(self):
        with patch.dict("os.environ", {"XINGCHI_API_KEY": "xingchi-env-key"}, clear=True):
            cfg = normalize_config({"stop_on_target": False, "input_tokens": 256, "max_requests": 1}, {})
        self.assertEqual(cfg["api_key"], "xingchi-env-key")

    def test_target_reserves_concurrent_budget(self):
        def fake(cfg, prompt):
            time.sleep(.01)
            return {"prompt_tokens": 256, "completion_tokens": 0, "cached_tokens": 0, "reasoning_tokens": 0}, "", "mock", "completed"
        engine = self.engine(fake)
        engine.start(config(concurrency=10, stop_on_target=True, initial_spend=0, target_spend=.000256, input_price=1, max_requests=100))
        result = self.finish(engine)
        self.assertEqual(result["stats"]["requests_started"], 1)
        self.assertAlmostEqual(result["stats"]["estimated_spend"], .000256)
        self.assertIn("target", result["stop_reason"])

    def test_active_oldest_seconds_reported(self):
        started = threading.Event()
        release = threading.Event()

        def blocking(cfg, prompt):
            started.set()
            release.wait(timeout=10)
            return {"prompt_tokens": 256, "completion_tokens": 0, "cached_tokens": 0, "reasoning_tokens": 0}, "", "mock", "completed"

        engine = self.engine(blocking)
        engine.start(config(concurrency=1, max_requests=1))
        self.assertTrue(started.wait(timeout=5))
        deadline = time.monotonic() + 5
        age = 0
        while time.monotonic() < deadline:
            age = engine.snapshot()["stats"].get("active_oldest_seconds", 0)
            if age > 0:
                break
            time.sleep(0.05)
        release.set()
        result = self.finish(engine)
        self.assertGreater(age, 0)
        self.assertEqual(result["stats"]["requests_completed"], 1)
        self.assertEqual(result["stats"]["active_oldest_seconds"], 0)

    def test_multiple_keys_parsed_and_rotated(self):
        cfg = normalize_config({"api_keys": ["key-one-111", " key-two-222\nkey-one-111 ", ""], "stop_on_target": False, "input_tokens": 256, "max_requests": 1}, {})
        self.assertEqual(cfg["api_keys"], ["key-one-111", "key-two-222"])
        cfg2 = normalize_config({"api_key": "alpha-key-1\nbeta-key-2\nalpha-key-1", "stop_on_target": False, "input_tokens": 256, "max_requests": 1}, {})
        self.assertEqual(cfg2["api_keys"], ["alpha-key-1", "beta-key-2"])
        used = []

        def fake(cfg3, prompt):
            used.append(cfg3["api_key"])
            return {"prompt_tokens": 256, "completion_tokens": 0, "cached_tokens": 0, "reasoning_tokens": 0}, "", "mock", "completed"

        engine = self.engine(fake)
        engine.start(config(api_keys=["key-one-111", "key-two-222"], concurrency=2, max_requests=6))
        result = self.finish(engine)
        self.assertEqual(result["stats"]["requests_completed"], 6)
        self.assertEqual(sorted(used), ["key-one-111"] * 3 + ["key-two-222"] * 3)
        self.assertNotIn("api_keys", result["config"])
        summary = Path(engine.run_dir, "summary.json").read_text(encoding="utf-8")
        self.assertNotIn("key-one-111", summary)
        self.assertNotIn("key-two-222", summary)

    def test_auto_repeat_until_user_stop(self):
        def fake(cfg, prompt):
            time.sleep(0.02)
            return {"prompt_tokens": 256, "completion_tokens": 0, "cached_tokens": 0, "reasoning_tokens": 0}, "", "mock", "completed"

        engine = self.engine(fake)
        engine.start(config(concurrency=1, max_requests=2, auto_repeat=True))
        root = Path(engine.run_root)
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline:
            if len(list(root.glob("*/summary.json"))) >= 3:
                break
            time.sleep(0.05)
        engine.stop()
        result = self.finish(engine)
        self.assertGreaterEqual(len(list(root.glob("*/summary.json"))), 3)
        self.assertFalse(result["running"])
        self.assertIn("Stop pressed", result["stop_reason"])

    def test_missing_usage_continues_cycle(self):
        engine = self.engine(lambda cfg, text: (None, "ok", "id", "completed"))
        engine.start(config(concurrency=1, max_requests=3))
        result = self.finish(engine)
        self.assertEqual(result["stats"]["requests_started"], 3)
        self.assertEqual(result["stats"]["requests_completed"], 3)
        self.assertEqual(result["stats"]["unknown_usage_requests"], 3)
        self.assertIn("Request limit", result["stop_reason"])

    def test_repeat_preserves_session_spend_and_records_each_cycle(self):
        def fake(*_):
            return parse_usage({"input_tokens": 100, "output_tokens": 0}), "", "id", "completed"

        engine = self.engine(fake)
        engine.start(config(concurrency=1, max_requests=1, auto_repeat=True, stop_on_target=True,
                            initial_spend=0, target_spend=2, input_price=10000))
        result = self.finish(engine)
        self.assertIn("spend target reached", result["stop_reason"])
        summaries = [json.loads(path.read_text(encoding="utf-8"))
                     for path in Path(self.temp.name).glob("*/summary.json")]
        self.assertEqual(sorted(s["stats"]["estimated_spend"] for s in summaries), [1, 2])
        self.assertEqual([s["stats"]["cycle_estimated_spend"] for s in summaries], [1, 1])

    def test_fatal_failure_while_draining_time_limit_prevents_repeat(self):
        entered, release = threading.Event(), threading.Event()

        def fake(cfg, prompt):
            entered.set()
            release.wait(3)
            raise ProviderError("Authentication failed", status=401)

        engine = self.engine(fake)
        engine.start(config(concurrency=1, auto_repeat=True))
        try:
            self.assertTrue(entered.wait(2))
            with engine.lock:
                engine.start_clock -= engine.config["max_minutes"] * 60
                self.assertIsNone(engine._claim())
                self.assertEqual(engine.stop_reason, TIME_LIMIT_REASON)
        finally:
            release.set()
        result = self.finish(engine)
        self.assertIn("Gateway refused", result["stop_reason"])
        self.assertEqual(len(list(Path(self.temp.name).glob("*/summary.json"))), 1)

    def test_provider_metadata_is_redacted_in_request_event(self):
        key = "test-secret-key"
        calls = []

        def fake(cfg, prompt):
            calls.append(prompt)
            if len(calls) == 1:
                return None, "", key, key
            raise ProviderError("Failed", status=400, code=key)

        engine = self.engine(fake)
        engine.start(config(concurrency=1))
        self.finish(engine)
        event_log = (engine.run_dir / "events.jsonl").read_text(encoding="utf-8")
        self.assertEqual(len(calls), 2)
        self.assertNotIn(key, event_log)

    def test_stop_waits_for_active_and_counts_usage(self):
        active = threading.Event()
        release = threading.Event()
        def fake(cfg, prompt):
            active.set()
            release.wait(2)
            return {"prompt_tokens": 10, "completion_tokens": 5, "cached_tokens": 0, "reasoning_tokens": 0}, "ok", "id", "completed"
        engine = self.engine(fake)
        engine.start(config(concurrency=1, max_requests=100))
        self.assertTrue(active.wait(2))
        stopped = engine.stop()
        self.assertTrue(stopped["running"])
        self.assertTrue(stopped["stopping"])
        with self.assertRaises(ConfigError):
            engine.start(config())
        release.set()
        result = self.finish(engine)
        self.assertEqual(result["stats"]["requests_started"], 1)
        self.assertEqual(result["stats"]["completion_tokens"], 5)
        summary = json.loads((engine.run_dir / "summary.json").read_text(encoding="utf-8"))
        self.assertFalse(summary["running"])
        self.assertFalse(summary["stopping"])

    def test_request_rate_limit_applies_to_all_workers(self):
        engine = self.engine(lambda cfg, text: ({"prompt_tokens": 10, "completion_tokens": 5, "cached_tokens": 0, "reasoning_tokens": 0}, "", "id", "completed"))
        engine.start(config(concurrency=8, max_requests=100, rpm_limit=1, max_minutes=.1))
        # Wait on the completion signal without busy-polling a background job.
        deadline = time.monotonic() + 2
        while engine.snapshot()["stats"]["requests_completed"] < 1 and time.monotonic() < deadline:
            threading.Event().wait(.01)
        threading.Event().wait(.2)
        engine.stop()
        result = self.finish(engine)
        self.assertEqual(result["stats"]["requests_started"], 1)

    def test_completed_sse_does_not_wait_for_socket_eof(self):
        class HeldOpen(ByteStream):
            def readline(self, *args):
                result = super().readline(*args)
                if not result:
                    raise TimeoutError("socket held open")
                return result
        event = {"type": "response.completed", "response": {"status": "completed", "usage": {"input_tokens": 11, "output_tokens": 7}}}
        data = ("data: " + json.dumps(event) + "\n\n").encode()
        usage, _, _, status = consume_response(HeldOpen(data, "text/event-stream"))
        self.assertEqual(status, "completed")
        self.assertEqual(usage["prompt_tokens"], 11)

    def test_partial_usage_preserved_on_stream_failure(self):
        class Interrupted(ByteStream):
            def readline(self, *args):
                result = super().readline(*args)
                if not result:
                    raise TimeoutError("stream failed")
                return result
        event = {"type": "response.in_progress", "response": {"usage": {"input_tokens": 12, "output_tokens": 2}}}
        data = ("data: " + json.dumps(event) + "\n\n").encode()
        with self.assertRaises(ProviderError) as ctx:
            consume_response(Interrupted(data, "text/event-stream"))
        self.assertEqual(ctx.exception.usage["prompt_tokens"], 12)

    def test_absolute_deadline_interrupts_keepalives(self):
        self.server.keepalive = True
        cfg = config(base_url=self.base)
        cfg["request_timeout"] = .15
        started = time.monotonic()
        with self.assertRaises(ProviderError):
            call_provider(cfg, "deadline test")
        self.assertLess(time.monotonic() - started, 1.5)

    def test_absolute_deadline_interrupts_slow_http_error_body(self):
        self.server.keepalive = True
        self.server.error_status = 429
        cfg = config(base_url=self.base)
        cfg["request_timeout"] = .15
        started = time.monotonic()
        with self.assertRaises(ProviderError) as ctx:
            call_provider(cfg, "deadline test")
        self.assertEqual(ctx.exception.status, 429)
        self.assertLess(time.monotonic() - started, 1.5)

    def test_transient_failures_back_off_and_continue(self):
        calls = {"n": 0}

        def fake(cfg, text):
            calls["n"] += 1
            if calls["n"] <= 2:
                raise ProviderError("Upstream request failed", code="upstream_error", retry_after=0.1)
            return {"prompt_tokens": 10, "completion_tokens": 5, "cached_tokens": 0, "reasoning_tokens": 0}, "ok", "id", "completed"

        engine = self.engine(fake)
        engine.start(config(concurrency=1, max_requests=3))
        result = self.finish(engine)
        self.assertEqual(result["stats"]["requests_failed"], 2)
        self.assertEqual(result["stats"]["requests_completed"], 1)
        self.assertEqual(result["stats"]["requests_started"], 3)
        self.assertEqual(result["stats"]["unknown_usage_requests"], 2)
        self.assertIn("Request limit", result["stop_reason"])

    def test_429_backs_off_and_continues(self):
        calls = {"n": 0}

        def fake(cfg, text):
            calls["n"] += 1
            if calls["n"] == 1:
                raise ProviderError("rate limited", status=429, retry_after=0.1, code="rate_limit_exceeded")
            return {"prompt_tokens": 10, "completion_tokens": 5, "cached_tokens": 0, "reasoning_tokens": 0}, "ok", "id", "completed"

        engine = self.engine(fake)
        engine.start(config(concurrency=1, max_requests=2))
        result = self.finish(engine)
        self.assertEqual(result["stats"]["requests_failed"], 1)
        self.assertEqual(result["stats"]["requests_completed"], 1)
        self.assertIn("Request limit", result["stop_reason"])

    def test_custom_prompt_estimate_uses_actual_length(self):
        result = preview(config(custom_prompt="x" * 24000, input_price=1, output_price=0))
        self.assertGreater(result["input_tokens_estimate"], 6000)
        self.assertAlmostEqual(result["estimated_request_spend"], result["input_tokens_estimate"] / 1e6)

    def test_startup_log_failure_does_not_wedge_engine(self):
        engine = self.engine()
        original = Path.open
        def faulty(path, mode="r", *args, **kwargs):
            if path.name == "events.jsonl" and mode == "a":
                raise PermissionError("mock log failure")
            return original(path, mode, *args, **kwargs)
        with patch.object(Path, "open", faulty):
            with self.assertRaises(ConfigError):
                engine.start(config())
        self.assertFalse(engine.running)
        self.assertIsNone(engine.thread)
        self.assertNotIn("api_key", engine.config)

    def test_response_write_failure_keeps_billed_usage(self):
        fake = lambda cfg, text: ({"prompt_tokens": 100, "completion_tokens": 20, "cached_tokens": 0, "reasoning_tokens": 0}, "text", "id", "completed")
        engine = self.engine(fake)
        original = Path.write_text
        def faulty(path, *args, **kwargs):
            if path.name.startswith("response-"):
                raise PermissionError("mock response failure")
            return original(path, *args, **kwargs)
        with patch.object(Path, "write_text", faulty):
            engine.start(config(concurrency=1, max_requests=100))
            result = self.finish(engine)
        self.assertEqual(result["stats"]["prompt_tokens"], 100)
        self.assertEqual(result["stats"]["requests_completed"], 1)
        self.assertEqual(result["stats"]["requests_started"], 1)
        self.assertIn("could not be written", result["stop_reason"])
        self.assertNotIn("api_key", engine.config)

    def test_summary_failure_clears_key_and_sets_error(self):
        fake = lambda cfg, text: ({"prompt_tokens": 10, "completion_tokens": 5, "cached_tokens": 0, "reasoning_tokens": 0}, "", "id", "completed")
        engine = self.engine(fake)
        original = Path.write_text
        def faulty(path, *args, **kwargs):
            if path.name == "summary.json":
                raise PermissionError("mock summary failure")
            return original(path, *args, **kwargs)
        with patch.object(Path, "write_text", faulty):
            engine.start(config(concurrency=1, max_requests=1))
            result = self.finish(engine)
        self.assertNotIn("api_key", engine.config)
        self.assertFalse(result["stopping"])
        self.assertIn("mock summary failure", result["last_error"])

    def test_team_manager_one_engine_per_key(self):
        used = []

        def fake(cfg, prompt):
            used.append(cfg["api_key"])
            return {"prompt_tokens": 256, "completion_tokens": 0, "cached_tokens": 0, "reasoning_tokens": 0}, "", "mock", "completed"

        manager = TeamManager(local={"api_key": "local-fallback-key"}, run_root=Path(self.temp.name) / "teams", provider=fake)
        manager.start({"api_keys": ["team-key-one", "team-key-two"], "concurrency": 2, "max_requests": 3,
                       "input_tokens": 256, "output_tokens": 32, "auto_repeat": False, "stop_on_target": False})
        for engine in manager.engines:
            engine.thread.join(timeout=6)
            self.assertFalse(engine.thread.is_alive())
        snap = manager.snapshot()
        self.assertEqual(len(snap["teams"]), 2)
        for team in snap["teams"]:
            self.assertEqual(team["stats"]["requests_completed"], 3)
            self.assertEqual(team["config"]["concurrency"], 2)
        self.assertEqual(sorted(used), ["team-key-one"] * 3 + ["team-key-two"] * 3)
        blob = json.dumps(snap)
        self.assertNotIn("team-key-one", blob)
        self.assertNotIn("team-key-two", blob)
        self.assertTrue(snap["teams"][0]["key_label"].endswith("one") or snap["teams"][0]["key_label"].endswith("-one"))

    def test_team_manager_stop_remains_available_while_one_team_drains(self):
        release = threading.Event()
        entered = {key: threading.Event() for key in ("one", "two")}

        def fake(cfg, _prompt):
            entered[cfg["api_key"]].set()
            release.wait(3)
            return None, "", "id", "completed"

        manager = TeamManager(run_root=self.temp.name, provider=fake)
        manager.start(config(api_keys=["one", "two"], concurrency=1))
        try:
            for event in entered.values():
                self.assertTrue(event.wait(2))
            manager.engines[0].stop()
            state = manager.snapshot()
            self.assertTrue(state["teams"][0]["stopping"])
            self.assertTrue(state["running"])
            self.assertFalse(state["stopping"])
            self.assertIsNone(state["stopped_at"])
            self.assertTrue(manager.stop()["stopping"])
        finally:
            manager.stop()
            release.set()
            for engine in manager.engines:
                self.finish(engine)

    def test_team_manager_tracks_draining_team_after_partial_start_failure(self):
        active, release = threading.Event(), threading.Event()

        def fake(*_):
            active.set()
            release.wait(3)
            return None, "", "id", "completed"

        manager = TeamManager(run_root=self.temp.name, provider=fake)
        start = Engine.start

        def fail_second(engine, raw):
            if raw["api_key"] == "two":
                self.assertTrue(active.wait(2))
                raise ConfigError("mock startup failure")
            return start(engine, raw)

        try:
            with patch.object(Engine, "start", fail_second):
                with self.assertRaisesRegex(ConfigError, "mock startup failure"):
                    manager.start(config(api_keys=["one", "two"], concurrency=1))
            self.assertTrue(manager.snapshot()["stopping"])
            with self.assertRaisesRegex(ConfigError, "already active"):
                manager.start(config())
        finally:
            release.set()
            for engine in manager.engines:
                self.finish(engine)

    def test_local_server_bootstrap_preview_and_origin(self):
        engine = self.engine()
        server = LocalServer(("127.0.0.1", 0), engine)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        address = f"http://127.0.0.1:{server.server_port}"
        try:
            with urlopen(address + "/api/bootstrap") as response:
                value = json.load(response)
                self.assertTrue(value["has_api_key"])
                self.assertNotIn("api_key", value["config"])
            headers = {"Content-Type": "application/json", "X-Token-Consume": "1"}
            req = Request(address + "/api/preview", data=b'{"input_tokens":256}', headers=headers)
            with urlopen(req) as response:
                self.assertEqual(json.load(response)["input_characters"], 1024)
            bad = Request(address + "/api/start", data=b'{}', headers={**headers, "Origin": "https://outside.test"})
            with self.assertRaises(HTTPError) as ctx:
                urlopen(bad)
            self.assertEqual(ctx.exception.code, 403)
            bad = Request(address + "/api/start", data=b'{}', headers={"Content-Type": "application/json"})
            with self.assertRaises(HTTPError) as ctx:
                urlopen(bad)
            self.assertEqual(ctx.exception.code, 403)
            with self.assertRaises(HTTPError) as ctx:
                urlopen(address + "/.local-settings.json")
            self.assertEqual(ctx.exception.code, 404)
        finally:
            server.shutdown()
            server.server_close()
            thread.join(timeout=2)


if __name__ == "__main__":
    unittest.main(verbosity=2)
