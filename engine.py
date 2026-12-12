"""Local Responses API load engine. Python 3.10+, standard library only."""
from __future__ import annotations

import json
import math
import os
import random
import re
import socket
import threading
import time
import uuid
from collections import deque
from datetime import datetime, timezone
from http.client import HTTPException
from pathlib import Path
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit, urlunsplit
from urllib.request import HTTPRedirectHandler, Request, build_opener

ROOT = Path(__file__).resolve().parent
# Fixed burn profile: tuned for maximum token throughput (parallel workers, long
# timeouts, wide run bounds). Runs stop on request count, duration, or errors.
DEFAULTS = {
    "base_url": "https://api.xingchiapi.com",
    "model": "gpt-6.1-sol",
    "api_mode": "responses",
    "user_agent": "cursor/1.2",
    "concurrency": 8,
    "input_tokens": 32768,
    "output_tokens": 512,
    "max_requests": 1000,
    "max_minutes": 120,
    "initial_spend": 4.37,
    "target_spend": 15000,
    "input_price": 0,
    "cached_input_price": 0,
    "output_price": 0,
    "rpm_limit": 300,
    "input_strategy": "varied",
    "task": "technical",
    # Short finite reply: the gateway ignores max_output_tokens, so open-ended
    # long-generation prompts die upstream (~216s) with no usage. A bounded
    # reply lets the full context count as completed usage every request.
    "custom_prompt": "Reply with exactly READY. Do not add anything else.",
    "token_parameter": "max_completion_tokens",
    "reasoning_effort": "xhigh",
    "stream": True,
    "stop_on_target": False,
    "auto_repeat": True,
    "max_errors": 10,
    "request_timeout": 900,
}


def utc_now():
    return datetime.now(timezone.utc).isoformat(timespec="seconds")


class ConfigError(ValueError):
    pass


class ProviderError(Exception):
    def __init__(self, message, status=0, retry_after=0, usage=None, text="", code=""):
        super().__init__(message)
        self.status = status
        self.code = str(code or "")
        self.retry_after = retry_after
        self.usage = usage
        self.text = text


class NoRedirect(HTTPRedirectHandler):
    # Do not forward Authorization to a gateway-selected redirect target.
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


OPENER = build_opener(NoRedirect)


def load_settings(path=None):
    source = Path(path) if path else ROOT / ".local-settings.json"
    if not source.exists():
        return {}
    value = json.loads(source.read_text(encoding="utf-8-sig"))
    if not isinstance(value, dict):
        raise ConfigError("Local settings must be a JSON object.")
    return value


def clean_base_url(value):
    value = str(value).strip().rstrip("/")
    try:
        parts = urlsplit(value)
        port = parts.port
    except ValueError as exc:
        raise ConfigError("Invalid endpoint.") from exc
    if parts.scheme not in ("http", "https") or not parts.hostname:
        raise ConfigError("Endpoint must start with http:// or https://.")
    if parts.username or parts.password or parts.query or parts.fragment:
        raise ConfigError("Endpoint must not contain a key, credentials, query, or fragment.")
    if any(ord(c) < 33 for c in value):
        raise ConfigError("Endpoint contains whitespace or control characters.")
    if port is not None and not 1 <= port <= 65535:
        raise ConfigError("Invalid endpoint port.")
    return value


def api_url(base, resource):
    parts = urlsplit(clean_base_url(base))
    path = parts.path.rstrip("/")
    for suffix in ("/responses", "/chat/completions", "/models"):
        if path.endswith(suffix):
            path = path[:-len(suffix)]
            break
    if not path:
        path = "/v1"
    return urlunsplit((parts.scheme, parts.netloc, path + "/" + resource, "", ""))


def number(value, name, low, high, integer=False):
    if isinstance(value, bool):
        raise ConfigError(f"{name} must be a number.")
    try:
        result = float(value)
    except (TypeError, ValueError) as exc:
        raise ConfigError(f"{name} must be a number.") from exc
    if not math.isfinite(result) or not low <= result <= high:
        raise ConfigError(f"{name} must be within {low:g}-{high:g}.")
    if integer and result != int(result):
        raise ConfigError(f"{name} must be an integer.")
    return int(result) if integer else result


def parse_keys(value):
    """Normalize key input (list, or one key per line / comma-separated) into a deduped list."""
    if isinstance(value, (list, tuple)):
        raw_items = []
        for item in value:
            raw_items.extend(str(item).splitlines())
    elif value is None:
        raw_items = []
    else:
        raw_items = str(value).splitlines()
    keys = []
    for item in raw_items:
        for part in item.split(","):
            part = part.strip()
            if part and part not in keys:
                keys.append(part)
    return keys


def normalize_config(raw, local=None, require_credentials=True):
    if not isinstance(raw, dict):
        raise ConfigError("Config must be a JSON object.")
    local = local or {}
    config = dict(DEFAULTS)
    config.update({k: v for k, v in local.items() if k in DEFAULTS})
    config.update({k: v for k, v in raw.items() if k in DEFAULTS})
    config["base_url"] = clean_base_url(config["base_url"])
    config["model"] = str(config["model"]).strip()
    config["user_agent"] = str(config["user_agent"]).strip()
    if not config["user_agent"] or len(config["user_agent"]) > 300 or any(
        ord(c) < 32 or ord(c) > 126 for c in config["user_agent"]
    ):
        raise ConfigError("User-Agent must be an ASCII string without newline characters.")
    if config["api_mode"] != "responses":
        raise ConfigError("This build only uses the Responses API.")
    for field, low, high in (
        ("concurrency", 1, 64), ("input_tokens", 256, 200000),
        ("output_tokens", 16, 65536), ("max_requests", 1, 1000000),
        ("rpm_limit", 1, 100000), ("max_errors", 1, 100),
        ("request_timeout", 10, 900),
    ):
        config[field] = number(config[field], field, low, high, True)
    config["max_minutes"] = number(config["max_minutes"], "max_minutes", 0.1, 10080)
    for field in ("initial_spend", "target_spend", "input_price", "cached_input_price", "output_price"):
        config[field] = number(config[field], field, 0, 1e15)
    if not isinstance(config["stop_on_target"], bool):
        raise ConfigError("stop_on_target must be true or false.")
    if not isinstance(config["stream"], bool):
        raise ConfigError("stream must be true or false.")
    if not isinstance(config["auto_repeat"], bool):
        raise ConfigError("auto_repeat must be true or false.")
    if config["stop_on_target"]:
        if config["target_spend"] <= config["initial_spend"]:
            raise ConfigError("Target must be greater than the amount already spent.")
        if not any(config[k] > 0 for k in ("input_price", "cached_input_price", "output_price")):
            raise ConfigError("Enter token prices to stop on spend, or turn off stop-on-target.")
    if config["input_strategy"] not in ("varied", "fixed"):
        raise ConfigError("Invalid input_strategy.")
    if config["task"] not in ("technical", "fiction", "data"):
        raise ConfigError("Invalid task type.")
    if config["reasoning_effort"] not in ("default", "none", "minimal", "low", "medium", "high", "xhigh"):
        raise ConfigError("Invalid reasoning_effort.")
    config["custom_prompt"] = str(config["custom_prompt"])[:24000]
    if len(config["model"]) > 200 or any(ord(c) < 32 for c in config["model"]):
        raise ConfigError("Invalid model name.")
    keys = (parse_keys(raw.get("api_keys")) or parse_keys(raw.get("api_key"))
            or parse_keys(os.environ.get("SOL_API_KEY")) or parse_keys(os.environ.get("XINGCHI_API_KEY"))
            or parse_keys(local.get("api_keys")) or parse_keys(local.get("api_key")))
    if len(keys) > 100:
        raise ConfigError("Too many API keys (max 100).")
    if any(any(ord(c) < 33 or ord(c) > 126 for c in k) for k in keys):
        raise ConfigError("API key contains invalid characters.")
    if require_credentials and (not keys or not config["model"]):
        raise ConfigError("An API key and model name are required before running.")
    config["api_keys"] = keys
    config["api_key"] = keys[0] if keys else ""
    config["_input_tokens_estimate"] = math.ceil(len(make_input(config, config["max_requests"])) / 4)
    return config


def public_config(config):
    return {k: v for k, v in config.items() if k in DEFAULTS}


TASKS = {
    "technical": "Review the engineering reference below. Produce a detailed implementation and testing plan, with concrete failure cases, architecture decisions, and small working examples. Use multiple numbered sections. Discuss the supplied records rather than repeating them. Continue with useful detail until the output budget is reached.",
    "fiction": "Use the reference below as a worldbuilding notebook. Write a long original nonsexual science-fiction expedition story, grounded in the places, systems, and discoveries. Give characters distinct voices, sensory detail, and concrete actions. Develop the scene fully within the output budget.",
    "data": "Audit the synthetic records below. Explain inconsistencies, derive a normalized schema, write SQL for validation and indexing, and give a detailed data quality report with concrete worked examples. Use the entire available output budget for useful analysis.",
}


def make_input(config, sequence=0):
    varied = config["input_strategy"] == "varied"
    seed = uuid.uuid4().hex if varied else "fixed-reference-context-v1"
    rng = random.Random(seed)
    words = ("harbor", "delta", "quartz", "vector", "lattice", "sensor", "relay", "archive", "cobalt", "canopy", "meridian", "engine", "orbit", "ledger", "signal", "transit")
    prefix = f"Reference set {seed}; independent task {sequence if varied else 0}.\n"
    if config["custom_prompt"]:
        prefix += "Assignment:\n" + config["custom_prompt"] + "\n"
    else:
        prefix += TASKS[config["task"]] + "\n"
    prefix += "\nBEGIN SYNTHETIC REFERENCE\n"
    suffix = "\nEND SYNTHETIC REFERENCE\nNow complete the assignment in detail.\n"
    # Character counts are a rough guide only; provider usage is authoritative.
    characters = config["input_tokens"] * 4
    chunks = [prefix]
    length = len(prefix) + len(suffix)
    index = 0
    while length < characters:
        a, b, c = rng.sample(words, 3)
        record = (
            f"Record {index}: {a} {b} module reports to {c}. "
            f"Capacity {rng.randrange(64, 9000)} units; latency {rng.randrange(2, 750)} ms; "
            f"revision {rng.randrange(1, 90)}; batch {rng.randrange(1000, 9999)}. "
            f"Operators require atomic updates, replayable journals, bounded queues, "
            f"regional failover and validation of dependencies before activation. "
            f"Observation: {c} detected a delayed response during the {b} migration.\n"
        )
        chunks.append(record)
        length += len(record)
        index += 1
    body = "".join(chunks)
    return body[:max(len(prefix), characters - len(suffix))] + suffix


def estimate_request(config, prompt_tokens=None):
    if prompt_tokens is None:
        prompt_tokens = config.get("_input_tokens_estimate")
    if prompt_tokens is None:
        prompt_tokens = math.ceil(len(make_input(config, config["max_requests"])) / 4)
    return (prompt_tokens * max(config["input_price"], config["cached_input_price"]) + config["output_tokens"] * config["output_price"]) / 1000000


def preview(config):
    text = make_input(config)
    spend = estimate_request(config, math.ceil(len(text) / 4))
    remaining = max(0, config["target_spend"] - config["initial_spend"])
    return {
        "input_characters": len(text), "input_tokens_estimate": math.ceil(len(text) / 4),
        "estimated_request_spend": spend,
        "estimated_remaining_requests": math.ceil(remaining / spend) if spend else None,
        "remaining_spend": remaining,
        "notice": (
            "Input tokens are estimated from text length. The output limit is sent to the gateway. "
            "Spend estimates use the configured token prices. "
            "Token counts come from provider usage as requests complete."
        ),
    }


def request_headers(config):
    return {"Authorization": "Bearer " + config["api_key"], "User-Agent": config["user_agent"], "Content-Type": "application/json", "Accept": "text/event-stream, application/json"}


def scrub(text, key=""):
    text = str(text)
    if key:
        text = text.replace(key, "[REDACTED]")
    return re.sub(r"(?i)Bearer\s+[^\s\"<>]+", "Bearer [REDACTED]", text)[:3000]


def error_message(payload):
    if isinstance(payload, dict):
        err = payload.get("error", payload)
        if isinstance(err, dict):
            message = str(err.get("message") or err.get("code") or json.dumps(err, ensure_ascii=False))
            code = str(err.get("code") or "").strip()
            if code and code not in message:
                return f"{message} ({code})"
            return message
        return str(err)
    return str(payload)


def error_code(payload):
    """Provider error code (e.g. model_not_found, billing_error), or "" if absent."""
    if isinstance(payload, dict):
        err = payload.get("error", payload)
        if isinstance(err, dict):
            return str(err.get("code") or "").strip()
    return ""


def parse_usage(value):
    if not isinstance(value, dict):
        return None
    incoming = value.get("input_tokens", value.get("prompt_tokens"))
    outgoing = value.get("output_tokens", value.get("completion_tokens"))
    if incoming is None or outgoing is None:
        return None
    try:
        incoming, outgoing = int(incoming), int(outgoing)
        in_detail = value.get("input_tokens_details") or value.get("prompt_tokens_details") or {}
        out_detail = value.get("output_tokens_details") or value.get("completion_tokens_details") or {}
        cached = int(in_detail.get("cached_tokens", 0))
        reasoning = int(out_detail.get("reasoning_tokens", 0))
    except (ValueError, TypeError, AttributeError):
        return None
    if min(incoming, outgoing, cached, reasoning) < 0 or cached > incoming or reasoning > outgoing:
        return None
    return {"prompt_tokens": incoming, "completion_tokens": outgoing, "cached_tokens": cached, "reasoning_tokens": reasoning}


def response_text(response):
    texts = []
    if isinstance(response.get("output_text"), str):
        return response["output_text"]
    for item in response.get("output", []):
        if not isinstance(item, dict):
            continue
        for part in item.get("content", []):
            if isinstance(part, dict) and isinstance(part.get("text"), str):
                texts.append(part["text"])
    return "\n".join(texts)


def consume_response(stream, deadline=None):
    content_type = stream.headers.get("Content-Type", "").lower()
    if "event-stream" not in content_type:
        raw = stream.read(32 * 1024 * 1024 + 1)
        if len(raw) > 32 * 1024 * 1024:
            raise ProviderError("Response exceeds the 32 MB read limit.")
        try:
            value = json.loads(raw)
        except (ValueError, UnicodeDecodeError) as exc:
            raise ProviderError("Gateway returned data that is neither JSON nor SSE.") from exc
        if not isinstance(value, dict):
            raise ProviderError("Response must be a JSON object.")
        usage = parse_usage(value.get("usage"))
        text = response_text(value)
        if value.get("error") or value.get("status") in ("failed", "cancelled"):
            raise ProviderError(error_message(value), usage=usage, text=text, code=error_code(value))
        return usage, text, value.get("id", ""), value.get("status", "completed")

    data_lines = []
    output = []
    output_length = 0
    usage = None
    response_id = ""
    final_status = ""
    final_response = None
    failure = None
    failure_code = ""

    finished = False

    def process(lines):
        nonlocal usage, response_id, final_status, final_response, failure, failure_code, output_length, finished
        data = "\n".join(lines)
        if data.strip() == "[DONE]":
            finished = True
            return
        if not data:
            return
        try:
            event = json.loads(data)
        except ValueError as exc:
            raise ProviderError("Gateway returned invalid SSE JSON.") from exc
        if not isinstance(event, dict):
            return
        kind = event.get("type", "")
        if kind == "response.output_text.delta":
            delta = event.get("delta", "")
            if isinstance(delta, str) and output_length < 2 * 1024 * 1024:
                output.append(delta)
                output_length += len(delta)
        if kind == "error":
            failure = error_message(event)
            failure_code = error_code(event)
            finished = True
        response = event.get("response")
        if isinstance(response, dict):
            response_id = response.get("id", response_id)
            parsed = parse_usage(response.get("usage"))
            if parsed is not None:
                usage = parsed
            if kind in ("response.completed", "response.incomplete", "response.failed", "response.cancelled"):
                final_response = response
                finished = True
                final_status = response.get("status") or kind.split(".")[-1]
                if kind in ("response.failed", "response.cancelled"):
                    failure = error_message(response)
                    failure_code = error_code(response)

    try:
        while not finished:
            if deadline is not None and time.monotonic() >= deadline:
                raise TimeoutError("Request deadline exceeded.")
            line = stream.readline(4 * 1024 * 1024 + 1)
            if not line:
                break
            if len(line) > 4 * 1024 * 1024:
                raise ProviderError("An SSE line exceeds the 4 MB limit.")
            line = line.decode("utf-8-sig", errors="replace").rstrip("\r\n")
            if not line:
                process(data_lines)
                data_lines = []
            elif line.startswith("data:"):
                data_lines.append(line[5:].lstrip(" "))
        if data_lines and not finished:
            process(data_lines)
    except (OSError, HTTPException, ValueError, ProviderError) as exc:
        raise ProviderError(f"Stream interrupted: {exc}", usage=usage, text="".join(output),
                            code=getattr(exc, "code", "") or failure_code) from exc
    text = "".join(output)
    if final_response and not text:
        text = response_text(final_response)
    if failure:
        raise ProviderError(failure, usage=usage, text=text, code=failure_code)
    if not final_status:
        raise ProviderError("Stream ended before the completion event; not retrying because the request may already have been billed.", usage=usage, text=text)
    return usage, text, response_id, final_status


def interrupt_at_deadline(response, deadline):
    node = response
    stream_socket = None
    for _ in range(6):
        if node is None:
            break
        stream_socket = getattr(node, "_sock", None) or getattr(getattr(node, "raw", None), "_sock", None)
        if stream_socket is not None:
            break
        node = getattr(node, "fp", None)

    def interrupt():
        if stream_socket is not None:
            try:
                stream_socket.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass

    timer = threading.Timer(max(0, deadline - time.monotonic()), interrupt)
    timer.daemon = True
    timer.start()
    return timer


def call_provider(config, text):
    streaming = bool(config.get("stream", True))
    # Observed on this gateway: streamed input_text blocks are the reliable path;
    # non-stream only ever succeeded with plain string content (doc shape) and often
    # fails with HTTP 400 upstream_error, so keep string content for that mode.
    content = [{"type": "input_text", "text": text}] if streaming else text
    body = {
        "model": config["model"], "input": [{"role": "user", "content": content}],
        "max_output_tokens": config["output_tokens"], "stream": streaming, "store": False,
    }
    if config["reasoning_effort"] != "default":
        body["reasoning"] = {"effort": config["reasoning_effort"]}
    request = Request(api_url(config["base_url"], "responses"), data=json.dumps(body).encode("utf-8"), headers=request_headers(config), method="POST")
    started = time.monotonic()
    try:
        with OPENER.open(request, timeout=config["request_timeout"]) as response:
            deadline = started + config["request_timeout"]
            timer = interrupt_at_deadline(response, deadline)
            try:
                return consume_response(response, deadline=deadline)
            except ProviderError as exc:
                if time.monotonic() >= deadline:
                    raise ProviderError("Request timed out; the gateway may still be processing it. Reconcile with the dashboard before running again.", usage=exc.usage, text=exc.text) from exc
                raise
            finally:
                timer.cancel()
    except HTTPError as exc:
        timer = interrupt_at_deadline(exc, started + config["request_timeout"])
        try:
            raw = exc.read(65536).decode("utf-8", errors="replace")
        except (OSError, HTTPException):
            raw = "Could not read the error body before the timeout."
        finally:
            timer.cancel()
            exc.close()
        code = ""
        try:
            parsed = json.loads(raw)
            message = error_message(parsed)
            code = error_code(parsed)
        except ValueError:
            message = raw[:2000] or str(exc.reason)
        retry = 0
        try:
            retry = max(0, min(300, float(exc.headers.get("Retry-After", 0))))
        except (ValueError, TypeError):
            pass
        raise ProviderError(f"HTTP {exc.code}: {message}", status=exc.code, retry_after=retry, code=code) from exc
    except (URLError, TimeoutError, OSError, HTTPException) as exc:
        raise ProviderError(f"Connection/timeout error: {exc}. The request may already have been billed; not resending it.") from exc


def fetch_models(raw, local):
    merged = dict(raw)
    merged["stop_on_target"] = False
    config = normalize_config(merged, local, require_credentials=False)
    if not config["api_key"]:
        raise ConfigError("An API key is required to list models.")
    request = Request(api_url(config["base_url"], "models"), headers=request_headers(config))
    try:
        with OPENER.open(request, timeout=20) as response:
            value = json.loads(response.read(4 * 1024 * 1024))
    except (HTTPError, URLError, TimeoutError, OSError, ValueError) as exc:
        status = getattr(exc, "code", 0)
        raise ConfigError(scrub(f"Could not read models ({status or 'network'}): {exc}", config["api_key"])) from exc
    if not isinstance(value, dict) or not isinstance(value.get("data"), list):
        raise ConfigError("The /models endpoint did not return a standard data list. You can still type a model directly.")
    return sorted({str(item["id"]) for item in value["data"] if isinstance(item, dict) and item.get("id")})


TIME_LIMIT_REASON = "Time limit reached; waiting for in-flight requests to finish."


class Engine:
    def __init__(self, local=None, run_root=None, provider=None):
        self.local = local or {}
        self.run_root = Path(run_root) if run_root else ROOT / "runs"
        self.provider = provider or call_provider
        self.lock = threading.RLock()
        self.stop_event = threading.Event()
        self.user_stopped = False
        self.thread = None
        self.running = False
        self.stopping = False
        self.run_id = None
        self.started_at = None
        self.stopped_at = None
        self.start_clock = 0
        self.end_clock = 0
        self.stop_reason = "Not run yet"
        self.config = dict(DEFAULTS)
        self.config.update({k: v for k, v in self.local.items() if k in DEFAULTS})
        self.logs = deque(maxlen=250)
        self.last_error = None
        self.output_preview = ""
        self.stats = self.empty_stats()
        self.dispatch_times = deque()
        self.cumulative_spend = 0.0
        self.active_since = {}
        self.reserved = 0.0
        self.cooldown_until = 0.0
        self.consecutive_errors = 0
        self.run_dir = None
        self.persistence_ok = True

    @staticmethod
    def empty_stats():
        return {k: 0 for k in ("requests_started", "requests_completed", "requests_failed", "prompt_tokens", "completion_tokens", "cached_tokens", "reasoning_tokens", "estimated_spend", "unknown_usage_requests", "active_requests")}

    def bootstrap(self):
        return {"config": public_config(self.config), "has_api_key": bool(os.environ.get("SOL_API_KEY") or os.environ.get("XINGCHI_API_KEY") or parse_keys(self.local.get("api_keys")) or self.local.get("api_key"))}

    def snapshot(self):
        with self.lock:
            stats = dict(self.stats)
            clock = time.monotonic() if self.running and not self.stopped_at else self.end_clock
            elapsed = max(0, clock - self.start_clock) if self.started_at else 0
            active_oldest = max(0.0, time.monotonic() - min(self.active_since.values())) if self.active_since else 0.0
            stats.update({
                "active_oldest_seconds": active_oldest,
                "initial_spend": self.config["initial_spend"], "target_spend": self.config["target_spend"],
                "progress": min(1, max(0, (self.config["initial_spend"] + stats["estimated_spend"]) / self.config["target_spend"])) if self.config["target_spend"] else 0,
                "elapsed_seconds": elapsed,
                "requests_per_minute": stats["requests_completed"] / elapsed * 60 if elapsed else 0,
                "tokens_per_second": (stats["prompt_tokens"] + stats["completion_tokens"]) / elapsed if elapsed else 0,
            })
            return {"running": self.running, "stopping": self.stopping, "run_id": self.run_id, "started_at": self.started_at, "stopped_at": self.stopped_at, "stop_reason": self.stop_reason, "config": public_config(self.config), "stats": stats, "logs": list(self.logs), "last_error": self.last_error, "output_preview": self.output_preview}

    def _scrub(self, text):
        out = str(text)
        for key in self.config.get("api_keys") or []:
            out = scrub(out, key)
        return scrub(out)

    def _redact(self, text):
        out = str(text)
        for key in self.config.get("api_keys") or []:
            out = out.replace(key, "[REDACTED]")
        return out

    def _storage_error(self, exc):
        self.persistence_ok = False
        self.last_error = self._scrub(f"Could not write local results: {type(exc).__name__}: {exc}")
        self.stop_reason = "Stopped because local results could not be written; usage already received is kept in memory."
        self.stopping = self.running
        self.stop_event.set()
        self.logs.append({"time": utc_now(), "level": "error", "message": self.last_error})

    def _write_event(self, event):
        if self.run_dir and self.persistence_ok:
            try:
                with (self.run_dir / "events.jsonl").open("a", encoding="utf-8") as handle:
                    handle.write(json.dumps(event, ensure_ascii=False) + "\n")
            except (OSError, UnicodeError) as exc:
                self._storage_error(exc)

    def _log(self, level, message):
        message = self._scrub(message)
        event = {"time": utc_now(), "level": level, "message": message}
        self.logs.append(event)
        self._write_event(event)

    def _open_run_dir(self):
        run_id = datetime.now().strftime("%Y%m%d-%H%M%S-") + uuid.uuid4().hex[:8]
        run_dir = self.run_root / run_id
        run_dir.mkdir(parents=True, exist_ok=False)
        (run_dir / "events.jsonl").write_text("", encoding="utf-8")
        return run_id, run_dir

    def start(self, raw):
        with self.lock:
            if self.running:
                raise ConfigError("A run is already active. Stop it and wait for in-flight requests to finish.")
            config = normalize_config(raw, self.local)
            try:
                run_id, run_dir = self._open_run_dir()
            except OSError as exc:
                raise ConfigError("Could not create result files in the runs directory; no request was sent.") from exc
            self.run_dir = run_dir
            self.persistence_ok = True
            self.thread = None
            self.config = config
            self.run_id = run_id
            self.started_at = utc_now()
            self.stopped_at = None
            self.start_clock = time.monotonic()
            self.end_clock = self.start_clock
            self.stop_reason = "Running"
            self.running = True
            self.stopping = False
            self.stop_event.clear()
            self.user_stopped = False
            self.cumulative_spend = 0.0
            self.logs.clear()
            self.last_error = None
            self.output_preview = ""
            self.stats = self.empty_stats()
            self.dispatch_times.clear()
            self.active_since.clear()
            self.reserved = 0.0
            self.cooldown_until = 0.0
            self.consecutive_errors = 0
            self._log("info", f"Started {config['model']}; Responses; User-Agent {config['user_agent']}; {config['concurrency']} worker(s); input ~{config['input_tokens']:,} tokens; {len(config.get('api_keys') or [])} key(s) in rotation.")
            if not config["stop_on_target"]:
                self._log("warning", "Spend-based stopping is off. Request and time limits still apply.")
            if self.stop_event.is_set():
                self.running = False
                self.stopping = False
                self.stopped_at = utc_now()
                self.end_clock = time.monotonic()
                self.config.pop("api_key", None)
                self.config.pop("api_keys", None)
                raise ConfigError("Could not write the startup log; no request was sent.")
            self.thread = threading.Thread(target=self._run, name="sol-coordinator", daemon=True)
            try:
                self.thread.start()
            except RuntimeError as exc:
                self.running = False
                self.stopping = False
                self.config.pop("api_key", None)
                self.config.pop("api_keys", None)
                raise ConfigError("Could not start a worker; no request was sent.") from exc
            return self.snapshot()

    def stop(self):
        with self.lock:
            if self.running:
                self.user_stopped = True
                self._halt("Stop pressed; waiting for in-flight requests to finish so usage is recorded.")
            return self.snapshot()

    def _halt(self, reason):
        # A terminal failure or spend limit can arrive while the time limit
        # is draining in-flight requests. It must prevent another cycle.
        if not self.stop_event.is_set() or self.stop_reason == TIME_LIMIT_REASON:
            self.stop_reason = reason
            self.stopping = True
            self.stop_event.set()
            self._log("info", reason)

    def _claim(self):
        with self.lock:
            if self.stop_event.is_set():
                return None
            cfg = self.config
            now = time.monotonic()
            if now - self.start_clock >= cfg["max_minutes"] * 60:
                self._halt(TIME_LIMIT_REASON)
                return None
            if self.stats["requests_started"] >= cfg["max_requests"]:
                return None
            if cfg["stop_on_target"] and cfg["initial_spend"] + self.stats["estimated_spend"] >= cfg["target_spend"]:
                self._halt("Estimated spend target reached.")
                return None
            while self.dispatch_times and self.dispatch_times[0] <= now - 60:
                self.dispatch_times.popleft()
            if now < self.cooldown_until or len(self.dispatch_times) >= cfg["rpm_limit"]:
                return 0
            if cfg["stop_on_target"] and self.stats["active_requests"] and cfg["initial_spend"] + self.stats["estimated_spend"] + self.reserved >= cfg["target_spend"]:
                return 0
            self.stats["requests_started"] += 1
            self.stats["active_requests"] += 1
            self.reserved += estimate_request(cfg)
            self.dispatch_times.append(now)
            return self.stats["requests_started"]

    def _account(self, usage):
        if usage is None:
            self.stats["unknown_usage_requests"] += 1
            return None
        for name, value in usage.items():
            self.stats[name] += value
        cost = ((usage["prompt_tokens"] - usage["cached_tokens"]) * self.config["input_price"] + usage["cached_tokens"] * self.config["cached_input_price"] + usage["completion_tokens"] * self.config["output_price"]) / 1000000
        self.stats["estimated_spend"] += cost
        return cost

    def _worker(self):
        while True:
            sequence = self._claim()
            if sequence is None:
                return
            if sequence == 0:
                self.stop_event.wait(0.15)
                continue
            started = time.monotonic()
            with self.lock:
                self.active_since[sequence] = started
            usage, text, response_id, status, error = None, "", "", "", None
            try:
                prompt = make_input(self.config, sequence)
                worker_cfg = dict(self.config)
                keys = self.config.get("api_keys") or []
                if keys:
                    worker_cfg["api_key"] = keys[(sequence - 1) % len(keys)]
                usage, text, response_id, status = self.provider(worker_cfg, prompt)
            except ProviderError as exc:
                error = exc
                usage, text = exc.usage, exc.text
            except Exception as exc:
                error = ProviderError(f"Processing error: {type(exc).__name__}: {exc}")
            with self.lock:
                self.stats["active_requests"] -= 1
                self.active_since.pop(sequence, None)
                self.reserved = max(0, self.reserved - estimate_request(self.config))
                if text:
                    safe_text = self._scrub(self._redact(text)[-6000:])
                    self.output_preview = safe_text
                unknown_billed = error is not None and not error.status and usage is None
                cost = self._account(usage) if usage is not None or error is None or unknown_billed else None
                if text and self.persistence_ok:
                    try:
                        (self.run_dir / f"response-{sequence:06d}.txt").write_text(self._redact(text), encoding="utf-8")
                    except (OSError, UnicodeError) as exc:
                        self._storage_error(exc)
                if error:
                    self.stats["requests_failed"] += 1
                    self.consecutive_errors += 1
                    self.last_error = self._scrub(error)
                    self._log("error", f"#{sequence}: {self.last_error}")
                    code = error.code.lower()
                    transient = (
                        unknown_billed
                        or code in ("upstream_error", "rate_limit_exceeded", "rate_limited", "too_many_requests")
                        or ("rate" in code and "limit" in code)
                        or error.status == 429
                        or error.status in (500, 502, 503, 504)
                    )
                    if error.code == "model_not_found":
                        self._halt("model_not_found: this model does not belong to this key's group. List models with GET /v1/models using the same key and choose again; changing the payload will not fix this.")
                    elif "billing" in error.code or "insufficient" in error.code or "insufficient" in self.last_error.lower():
                        self._halt("Group balance/billing error (billing_error): check the dedicated balance of the correct group on the dashboard; changing the payload will not fix this.")
                    elif transient:
                        delay = error.retry_after or min(30, 2 * 2 ** min(max(self.consecutive_errors - 1, 0), 4))
                        self.cooldown_until = max(self.cooldown_until, time.monotonic() + delay)
                        detail = ("interrupted with unknown usage (may have been billed)" if unknown_billed
                                  else f"transient failure (HTTP {error.status or 'stream'} {error.code or ''})".strip())
                        self._log("warning", f"#{sequence}: {detail}; backing off {delay:g}s and continuing the cycle (request is not resent).")
                    elif error.status in (400, 401, 402, 403, 404, 405, 413, 422):
                        self._halt("Gateway refused the request; check the key, model, User-Agent, context, or balance.")
                    elif self.consecutive_errors >= self.config["max_errors"]:
                        self._halt("Consecutive error limit reached.")
                else:
                    self.stats["requests_completed"] += 1
                    self.consecutive_errors = 0
                    suffix = f"{usage['prompt_tokens']:,} input + {usage['completion_tokens']:,} output; spend ~{cost:,.6f}" if usage is not None else "no usage"
                    self._log("info", f"#{sequence}: {status}; {suffix}; {time.monotonic() - started:.1f}s.")
                    if usage is None:
                        self._log("warning", f"#{sequence}: gateway returned no usage; continuing the cycle (usage unknown for this request).")
                self._write_event({"time": utc_now(), "event": "request", "sequence": sequence, "response_id": self._scrub(response_id), "status": self._scrub(status), "usage": usage, "estimated_spend": cost, "elapsed_seconds": round(time.monotonic() - started, 3), "error": self._scrub(error) if error else None, "error_code": self._scrub(error.code) if error else None})
                if self.config["stop_on_target"] and self.config["initial_spend"] + self.stats["estimated_spend"] >= self.config["target_spend"]:
                    self._halt("Estimated spend target reached.")

    def _worker_guard(self):
        try:
            self._worker()
        except Exception as exc:
            with self.lock:
                self.last_error = self._scrub(f"Worker error: {type(exc).__name__}: {exc}")
                self._log("error", self.last_error)
                self._halt("Stopped due to a worker error; reconcile the numbers with the dashboard.")

    def _run(self):
        while True:
            workers = []
            try:
                for i in range(self.config["concurrency"]):
                    worker = threading.Thread(target=self._worker_guard, name=f"sol-worker-{i + 1}", daemon=True)
                    worker.start()
                    workers.append(worker)
            except Exception as exc:
                with self.lock:
                    self.last_error = self._scrub(f"Could not create a worker: {exc}")
                    self._halt("Stopped because a worker could not be created.")
            for worker in workers:
                worker.join()
            with self.lock:
                if self.stop_reason == "Running":
                    self.stop_reason = "Request limit reached."
                self.stats["active_requests"] = 0
                cycle_spend = self.stats["estimated_spend"] - self.cumulative_spend
                self.cumulative_spend = self.stats["estimated_spend"]
                self.stopped_at = utc_now()
                self.end_clock = time.monotonic()
                self._log("info", "Finished: " + self.stop_reason)
                repeat = bool(
                    self.config.get("auto_repeat")
                    and not self.user_stopped
                    and self.persistence_ok
                    and self.stop_reason in ("Request limit reached.", TIME_LIMIT_REASON)
                )
                if self.persistence_ok:
                    try:
                        result = self.snapshot()
                        result["running"] = False
                        result["stopping"] = False
                        result["stats"]["cycle_estimated_spend"] = cycle_spend
                        (self.run_dir / "summary.json").write_text(json.dumps(result, ensure_ascii=False, indent=2), encoding="utf-8")
                    except (OSError, UnicodeError) as exc:
                        self._storage_error(exc)
                        repeat = False
                if not repeat:
                    self.running = False
                    self.stopping = False
                    self.config.pop("api_key", None)
                    self.config.pop("api_keys", None)
                    return
                try:
                    run_id, run_dir = self._open_run_dir()
                except OSError as exc:
                    self._storage_error(exc)
                    self.running = False
                    self.stopping = False
                    self.config.pop("api_key", None)
                    self.config.pop("api_keys", None)
                    return
                self.run_id = run_id
                self.run_dir = run_dir
                self.started_at = utc_now()
                self.stopped_at = None
                self.start_clock = time.monotonic()
                self.end_clock = self.start_clock
                self.stop_reason = "Running"
                self.stopping = False
                self.stop_event.clear()
                self.last_error = None
                self.output_preview = ""
                self.stats = self.empty_stats()
                # Spend carries across cycles so stop_on_target measures the whole
                # session; RPM window, cooldown, and error streak also persist.
                self.stats["estimated_spend"] = self.cumulative_spend
                self.active_since.clear()
                self.reserved = 0.0
                self._log("info", f"Auto-repeat: starting next run {run_id} with the same configuration.")
