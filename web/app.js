/* Token Consume frontend: dependency-free, same-origin API, secrets stay in memory. */
(() => {
  "use strict";

  const STORAGE_KEY = "token-consume.settings.v1";
  const DEFAULTS = Object.freeze({
    base_url: "https://api.xingchiapi.com", model: "gpt-6.1-sol", api_mode: "responses",
    user_agent: "cursor/1.2", concurrency: 8, input_tokens: 32768, output_tokens: 512,
    max_requests: 1000, max_minutes: 120, initial_spend: 4.37, target_spend: 15000,
    input_price: 0, cached_input_price: 0, output_price: 0, rpm_limit: 300,
    input_strategy: "varied", task: "technical", custom_prompt: "Reply with exactly READY. Do not add anything else.",
    token_parameter: "max_completion_tokens", reasoning_effort: "xhigh",
    stop_on_target: false, auto_repeat: true, stream: true, max_errors: 10, request_timeout: 900
  });
  // Deliberate allowlist. API keys, prompt text, logs and responses are never persisted.
  const STORED_FIELDS = Object.freeze(["base_url", "model", "concurrency", "auto_repeat"]);
  const BOOLEAN_FIELDS = new Set(["stop_on_target", "stream", "auto_repeat"]);
  const NUMBER_FIELDS = new Set([
    "concurrency", "input_tokens", "output_tokens", "max_requests", "max_minutes",
    "initial_spend", "target_spend", "input_price", "cached_input_price", "output_price",
    "rpm_limit", "max_errors", "request_timeout"
  ]);
  const INTEGER_FIELDS = new Set([
    "concurrency", "input_tokens", "output_tokens", "max_requests", "rpm_limit", "max_errors", "request_timeout"
  ]);
  const ENUM_FIELDS = Object.freeze({
    input_strategy: ["varied", "fixed"], task: ["technical", "fiction", "data"],
    reasoning_effort: ["default", "none", "minimal", "low", "medium", "high", "xhigh"]
  });
  const $ = (id) => document.getElementById(id);
  const form = $("config-form");
  const nf = new Intl.NumberFormat("en-US", { maximumFractionDigits: 2 });
  const quotaFormat = new Intl.NumberFormat("en-US", { maximumFractionDigits: 6 });
  const wholeFormat = new Intl.NumberFormat("en-US", { maximumFractionDigits: 0 });
  const timeFormat = new Intl.DateTimeFormat("en-US", { hour: "2-digit", minute: "2-digit", second: "2-digit" });
  let state = null;
  let hasPrivateKey = false;
  let ready = false;
  let mutating = false;
  let previewBusy = false;
  let modelsBusy = false;
  let pollTimer = null;
  let pollPromise = null;
  let pollController = null;
  let stateEpoch = 0;
  let connectionFailures = 0;
  let previousLogs = "";
  let previewSignature = "";
  let savedSettings = {};
  let formDirty = false;
  const secretValues = new Set();

  function text(id, value) { $(id).textContent = String(value); }
  function finite(value, fallback = 0) { const result = Number(value); return Number.isFinite(result) ? result : fallback; }
  function number(value) { return nf.format(finite(value)); }
  function quota(value) { return quotaFormat.format(finite(value)); }
  function integer(value) { return wholeFormat.format(finite(value)); }
  function own(object, key) { return Object.prototype.hasOwnProperty.call(object, key); }

  function redact(value) {
    let result = String(value ?? "");
    for (const secret of secretValues) {
      if (secret.length >= 6) result = result.split(secret).join("[key hidden]");
    }
    return result.replace(/\b(?:sk|sess)-[A-Za-z0-9_-]{12,}\b/g, "[key hidden]")
      .replace(/(authorization\s*[:=]\s*bearer\s+)[^\s,;"']+/gi, "$1[key hidden]");
  }

  function notify(message, isError = true) {
    const banner = $("alert-banner");
    banner.hidden = !message;
    banner.classList.toggle("is-notice", !isError);
    banner.textContent = redact(message);
  }

  function formError(message, field) {
    const node = $("form-error");
    node.hidden = !message;
    node.textContent = message;
    if (field) {
      const details = field.closest("details");
      if (details) details.open = true;
      field.focus();
    }
  }

  function readSavedSettings() {
    try {
      const parsed = JSON.parse(localStorage.getItem(STORAGE_KEY) || "{}");
      if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return {};
      const result = {};
      for (const key of STORED_FIELDS) {
        if (!own(parsed, key)) continue;
        const value = parsed[key];
        if (NUMBER_FIELDS.has(key)) {
          if (typeof value === "number" && Number.isFinite(value)) result[key] = value;
        } else if (BOOLEAN_FIELDS.has(key)) {
          if (typeof value === "boolean") result[key] = value;
        } else if (typeof value === "string") {
          if (!ENUM_FIELDS[key] || ENUM_FIELDS[key].includes(value)) result[key] = value;
        }
      }
      return result;
    } catch (_) { return {}; }
  }

  function persistSettings() {
    const settings = {};
    for (const key of STORED_FIELDS) {
      const control = $(key);
      if (BOOLEAN_FIELDS.has(key)) settings[key] = control.checked;
      else if (NUMBER_FIELDS.has(key)) {
        const value = control.valueAsNumber;
        if (Number.isFinite(value)) settings[key] = value;
      } else settings[key] = control.value;
    }
    try { localStorage.setItem(STORAGE_KEY, JSON.stringify(settings)); }
    catch (_) { text("action-note", "The browser blocked saving settings. Values still work in this tab."); }
  }

  function applyConfig(config) {
    if (!config || typeof config !== "object") return;
    for (const key of [...STORED_FIELDS, "custom_prompt"]) {
      if (!own(config, key) || !$(key)) continue;
      const control = $(key);
      if (BOOLEAN_FIELDS.has(key)) {
        if (typeof config[key] === "boolean") control.checked = config[key];
      } else if (NUMBER_FIELDS.has(key)) {
        if (Number.isFinite(Number(config[key]))) control.value = String(config[key]);
      } else if (typeof config[key] === "string") {
        if (!ENUM_FIELDS[key] || ENUM_FIELDS[key].includes(config[key])) control.value = config[key];
      }
    }
    if (own(config, "concurrency")) syncConcurrency(config.concurrency);
  }

  function keyLines(value) {
    return [...new Set(String(value || "").split(/[\r\n,]+/).map((s) => s.trim()).filter(Boolean))];
  }

  function collectConfig(includeKey = true) {
    const config = {};
    for (const key of STORED_FIELDS) {
      const control = $(key);
      if (!control) continue;
      if (BOOLEAN_FIELDS.has(key)) config[key] = control.checked;
      else if (NUMBER_FIELDS.has(key)) config[key] = control.valueAsNumber;
      else config[key] = control.value.trim();
    }
    if (includeKey) {
      config.api_keys = keyLines($("api_key").value);
      config.api_key = config.api_keys[0] || "";
      for (const line of config.api_keys) secretValues.add(line);
    }
    return config;
  }

  function validateFields({ requireKey = false, checkQuota = false } = {}) {
    formError("");
    for (const control of $("config-fields").querySelectorAll("input, select, textarea")) {
      if (["api_key", "api_mode"].includes(control.id)) continue;
      if (control.required && !control.value.trim()) {
        formError("Please fill in all required fields.", control); return false;
      }
      if (NUMBER_FIELDS.has(control.id)) {
        const value = control.valueAsNumber;
        if (!Number.isFinite(value)) {
          formError("Please enter a valid number.", control); return false;
        }
        if (INTEGER_FIELDS.has(control.id) && !Number.isInteger(value)) {
          formError("This field requires an integer.", control); return false;
        }
        if ((control.min !== "" && value < Number(control.min)) ||
            (control.max !== "" && value > Number(control.max))) {
          formError(`Value must be from ${control.min === "" ? "0" : number(control.min)}${control.max === "" ? " or more" : ` to ${number(control.max)}`}.`, control); return false;
        }
      }
      if (ENUM_FIELDS[control.id] && !ENUM_FIELDS[control.id].includes(control.value)) {
        formError("Please select a valid option.", control); return false;
      }
    }
    let url;
    try { url = new URL($("base_url").value.trim()); } catch (_) {
      formError("API address must be a valid HTTP or HTTPS URL.", $("base_url")); return false;
    }
    if (!["http:", "https:"].includes(url.protocol) || url.username || url.password) {
      formError("Use an HTTP or HTTPS address without credentials or a key.", $("base_url")); return false;
    }
    if (requireKey && !hasPrivateKey && !$("api_key").value.trim()) {
      formError("Enter an API key to continue.", $("api_key")); return false;
    }
    return true;
  }

  async function request(path, { method = "GET", body, signal, timeout = 15000 } = {}) {
    const controller = new AbortController();
    let timedOut = false;
    const abort = () => controller.abort();
    if (signal) {
      if (signal.aborted) controller.abort();
      else signal.addEventListener("abort", abort, { once: true });
    }
    const timer = setTimeout(() => { timedOut = true; controller.abort(); }, timeout);
    try {
      const options = { method, signal: controller.signal, cache: "no-store", credentials: "same-origin" };
      if (method === "POST") {
        options.headers = { "Content-Type": "application/json", "X-Token-Consume": "1" };
        options.body = JSON.stringify(body ?? {});
      }
      const response = await fetch(path, options);
      let data;
      try { data = await response.json(); } catch (_) {
        throw new Error(`Backend returned non-JSON content (HTTP ${response.status}).`);
      }
      if (!response.ok) throw new Error(data && typeof data.error === "string" ? redact(data.error) : `Request failed (HTTP ${response.status}).`);
      if (!data || typeof data !== "object" || Array.isArray(data)) throw new Error("Backend response has an unexpected format.");
      return data;
    } catch (error) {
      if (timedOut) throw new Error("Backend took too long to respond. Check the connection status.");
      if (error.name === "AbortError") throw error;
      if (error instanceof TypeError) throw new Error("Could not connect to the local backend.");
      throw error;
    } finally {
      clearTimeout(timer);
      if (signal) signal.removeEventListener("abort", abort);
    }
  }

  function connection(ok) {
    const node = $("connection-status");
    node.dataset.state = ok ? "online" : "offline";
    node.textContent = ok ? "Connected" : "Connection lost · retrying";
  }

  function isActive() { return Boolean(state && (state.running || state.stopping)); }

  function updateControls() {
    const active = isActive();
    $("config-fields").disabled = active || mutating;
    $("start-button").disabled = !ready || active || mutating;
    $("stop-button").disabled = !ready || !active || mutating || Boolean(state && state.stopping);
    $("preview-button").disabled = !ready || previewBusy || mutating;
    $("discover-models").disabled = !ready || active || modelsBusy || mutating;
    $("start-button").querySelector("span").textContent = mutating && !active ? "Sending request..." : "Start run";
    $("stop-button").querySelector("span").textContent = (state && state.stopping) || (mutating && active) ? "Stopping..." : "Stop run";
    if (active) text("action-note", "Configuration is locked while running. Stop the run to change settings.");
    else text("action-note", "Nothing starts until you press Start. Non-secret settings are remembered in the browser.");
  }

  function duration(seconds) {
    const total = Math.max(0, Math.floor(finite(seconds)));
    const hours = Math.floor(total / 3600);
    const minutes = String(Math.floor(total / 60) % 60).padStart(2, "0");
    const rest = String(total % 60).padStart(2, "0");
    return hours ? `${String(hours).padStart(2, "0")}:${minutes}:${rest}` : `${minutes}:${rest}`;
  }

  function displayTime(value) {
    if (!value) return "—";
    const date = new Date(value);
    return Number.isNaN(date.getTime()) ? String(value).slice(0, 12) : timeFormat.format(date);
  }

  const STOP_REASONS = Object.freeze({
    target_reached: "Quota target reached", target: "Quota target reached",
    max_requests: "Request limit reached", max_minutes: "Time limit reached",
    time_limit: "Time limit reached", max_errors: "Error limit reached",
    stopped: "Stopped on request", user: "Stopped on request", user_stop: "Stopped on request",
    completed: "Run completed"
  });

  function renderBudget(stats = {}) {
    const initial = finite(stats.initial_spend, DEFAULTS.initial_spend);
    const target = finite(stats.target_spend, DEFAULTS.target_spend);
    const total = initial + finite(stats.estimated_spend);
    const ratio = Number.isFinite(Number(stats.progress))
      ? Math.max(0, Math.min(1, Number(stats.progress)))
      : Math.max(0, Math.min(1, target > 0 ? total / target : 0));
    text("total-spend", number(total));
    text("target-spend-display", number(target));
    text("remaining-spend", number(Math.max(0, target - total)));
    text("progress-label", `${number(ratio * 100)}% of target`);
    $("budget-progress-fill").style.width = `${ratio * 100}%`;
    $("budget-progress").setAttribute("aria-valuenow", String(Math.round(ratio * 10000) / 100));
  }

  function renderLogs(logs) {
    const entries = Array.isArray(logs) ? logs : [];
    const signature = JSON.stringify(entries);
    if (signature === previousLogs) return;
    previousLogs = signature;
    const list = $("log-list");
    text("log-count", `${integer(entries.length)} entries`);
    if (!entries.length) {
      const empty = document.createElement("div");
      empty.className = "empty-state";
      const message = document.createElement("p");
      message.textContent = "All activity will appear here.";
      empty.append(message);
      list.replaceChildren(empty);
      return;
    }
    const fragment = document.createDocumentFragment();
    for (const entry of entries) {
      const row = document.createElement("div");
      row.className = "log-entry";
      const level = String(entry.level || "info").toLowerCase();
      row.dataset.level = ["info", "warning", "warn", "error", "success", "debug"].includes(level) ? level : "info";
      const time = document.createElement("time");
      time.textContent = displayTime(entry.time);
      const badge = document.createElement("span");
      badge.className = "log-level";
      badge.textContent = level.toUpperCase().slice(0, 7);
      const message = document.createElement("span");
      message.className = "log-message";
      message.textContent = redact(entry.message);
      row.append(time, badge, message);
      fragment.append(row);
    }
    list.replaceChildren(fragment);
    if ($("auto-scroll").checked) list.scrollTop = list.scrollHeight;
  }

  const tokenSamples = [];
  let sparkRunId = null;

  function syncConcurrency(value, source) {
    const fallback = DEFAULTS.concurrency;
    const n = Math.max(1, Math.min(64, Math.round(finite(value, fallback)) || fallback));
    const range = $("concurrency");
    const count = $("concurrency-count");
    if (range && source !== range) range.value = String(n);
    if (count && source !== count) count.value = String(n);
    document.querySelectorAll("[data-concurrency]").forEach((b) => b.setAttribute("aria-pressed", String(Number(b.dataset.concurrency) === n)));
    return n;
  }

  function renderProgress(next, stats) {
    const cfg = next.config || {};
    const maxReq = Math.max(1, finite(cfg.max_requests, DEFAULTS.max_requests));
    const startedCount = finite(stats.requests_started);
    const reqPct = Math.min(100, (startedCount / maxReq) * 100);
    $("req-progress-fill").style.width = `${reqPct}%`;
    $("req-progress-track").setAttribute("aria-valuenow", String(Math.round(reqPct * 10) / 10));
    text("req-progress-label", `${integer(startedCount)} / ${integer(maxReq)}`);
    const maxSec = Math.max(1, finite(cfg.max_minutes, DEFAULTS.max_minutes) * 60);
    const elapsedSec = finite(stats.elapsed_seconds);
    const timePct = Math.min(100, (elapsedSec / maxSec) * 100);
    $("time-progress-fill").style.width = `${timePct}%`;
    $("time-progress-track").setAttribute("aria-valuenow", String(Math.round(timePct * 10) / 10));
    text("time-progress-label", `${duration(elapsedSec)} / ${duration(maxSec)}`);
    const age = finite(stats.active_oldest_seconds);
    const timeout = Math.max(1, finite(cfg.request_timeout, DEFAULTS.request_timeout));
    $("active-progress-fill").style.width = `${Math.min(100, (age / timeout) * 100)}%`;
    text("active-oldest-label", finite(stats.active_requests) > 0 ? `Longest in flight ${duration(age)} / ${duration(timeout)}` : "No requests in flight");
  }

  function renderWorkerDots(next) {
    const perTeam = Math.max(1, Math.min(64, Math.round(finite((next.config || {}).concurrency, DEFAULTS.concurrency)) || DEFAULTS.concurrency));
    const total = Array.isArray(next.teams) && next.teams.length ? Math.min(512, next.teams.length * perTeam) : perTeam;
    const active = Math.min(total, Math.round(finite(next.stats.active_requests)));
    const wrap = $("worker-dots");
    if (!wrap) return;
    const key = `${total}:${active}`;
    if (wrap.dataset.key === key) return;
    wrap.dataset.key = key;
    const frag = document.createDocumentFragment();
    for (let i = 0; i < total; i++) {
      const dot = document.createElement("span");
      dot.className = "wdot" + (i < active ? " on" : "");
      frag.append(dot);
    }
    wrap.replaceChildren(frag);
    wrap.setAttribute("aria-label", `${active} of ${total} workers active`);
  }

  function drawLine(canvas, samples) {
    if (!canvas || !canvas.getContext) return;
    const ctx = canvas.getContext("2d");
    const W = canvas.width, H = canvas.height;
    ctx.clearRect(0, 0, W, H);
    ctx.beginPath(); ctx.moveTo(0, H - 8); ctx.lineTo(W, H - 8);
    ctx.strokeStyle = "rgba(148,163,188,.35)"; ctx.lineWidth = 2; ctx.stroke();
    if (samples.length < 2) return;
    const max = Math.max(...samples, 1);
    ctx.beginPath();
    samples.forEach((v, i) => {
      const x = (i / (samples.length - 1)) * W;
      const y = H - 8 - (v / max) * (H - 20);
      if (i) ctx.lineTo(x, y); else ctx.moveTo(x, y);
    });
    ctx.strokeStyle = "#5de0cc"; ctx.lineWidth = 3; ctx.lineJoin = "round"; ctx.stroke();
  }

  function drawSparkline(total, runId) {
    if (runId !== sparkRunId) { tokenSamples.length = 0; sparkRunId = runId; }
    if (!tokenSamples.length || tokenSamples[tokenSamples.length - 1] !== total) {
      tokenSamples.push(total);
      if (tokenSamples.length > 180) tokenSamples.shift();
    }
    drawLine($("tokens-spark"), tokenSamples);
  }

  const teamSamples = new Map();

  function renderTeams(next) {
    const grid = $("teams-grid");
    if (!grid) return;
    const teams = Array.isArray(next.teams) ? next.teams : [];
    const totalActive = teams.reduce((a, t) => a + finite(t.stats.active_requests), 0);
    const totalDone = teams.reduce((a, t) => a + finite(t.stats.requests_completed), 0);
    text("teams-summary", teams.length ? `${teams.length} team(s) · ${integer(totalActive)} active · ${integer(totalDone)} done` : "No teams yet");
    if (!teams.length) {
      if (grid.dataset.count !== "0") {
        grid.dataset.count = "0";
        grid.innerHTML = '<div class="team-card team-empty">Paste one API key per line and press Start — each key runs as its own independent team.</div>';
      }
      return;
    }
    if (grid.dataset.count !== String(teams.length)) {
      grid.dataset.count = String(teams.length);
      grid.innerHTML = teams.map((t, i) => `
        <div class="team-card" data-team="${i}">
          <div class="team-head"><span class="team-name">Team ${i + 1}</span><span class="team-key">••••</span><span class="team-status">—</span></div>
          <div class="worker-dots team-dots"></div>
          <div class="team-metrics"><span><strong class="tm-done">0</strong> done</span><span><strong class="tm-tokens">0</strong> tokens</span><span><strong class="tm-active">0</strong> active</span></div>
          <div class="progress-track mini"><div class="progress-fill team-fill"></div></div>
          <div class="team-age">—</div>
          <canvas class="team-spark" width="520" height="72"></canvas>
        </div>`).join("");
    }
    teams.forEach((team, i) => {
      const card = grid.children[i];
      if (!card) return;
      const ts = team.stats;
      card.querySelector(".team-name").textContent = team.team_name || `Team ${i + 1}`;
      card.querySelector(".team-key").textContent = team.key_label || "••••";
      const st = card.querySelector(".team-status");
      st.textContent = team.stopping ? "STOPPING" : team.running ? "RUNNING" : team.last_error ? "ERROR" : "IDLE";
      st.className = "team-status" + (team.running ? " running" : team.last_error && !team.running ? " error" : "");
      card.querySelector(".tm-done").textContent = integer(ts.requests_completed);
      card.querySelector(".tm-tokens").textContent = integer(finite(ts.prompt_tokens) + finite(ts.completion_tokens));
      card.querySelector(".tm-active").textContent = integer(ts.active_requests);
      const maxReq = Math.max(1, finite(team.config.max_requests, DEFAULTS.max_requests));
      card.querySelector(".team-fill").style.width = `${Math.min(100, (finite(ts.requests_started) / maxReq) * 100)}%`;
      const age = finite(ts.active_oldest_seconds);
      const timeout = Math.max(1, finite(team.config.request_timeout, DEFAULTS.request_timeout));
      card.querySelector(".team-age").textContent = finite(ts.active_requests) > 0
        ? `Longest in flight ${duration(age)} / ${duration(timeout)}`
        : team.run_id ? `Run ${String(team.run_id).slice(0, 8)}` : "—";
      const totalW = Math.max(1, Math.min(64, Math.round(finite(team.config.concurrency, DEFAULTS.concurrency)) || DEFAULTS.concurrency));
      const activeW = Math.min(totalW, Math.round(finite(ts.active_requests)));
      const dots = card.querySelector(".team-dots");
      const dkey = `${totalW}:${activeW}`;
      if (dots.dataset.key !== dkey) {
        dots.dataset.key = dkey;
        dots.replaceChildren(...Array.from({ length: totalW }, (_, j) => {
          const s = document.createElement("span");
          s.className = "wdot" + (j < activeW ? " on" : "");
          return s;
        }));
      }
      let rec = teamSamples.get(i);
      if (!rec || rec.runId !== team.run_id) { rec = { runId: team.run_id, samples: [] }; teamSamples.set(i, rec); }
      const tot = finite(ts.prompt_tokens) + finite(ts.completion_tokens);
      if (!rec.samples.length || rec.samples[rec.samples.length - 1] !== tot) {
        rec.samples.push(tot);
        if (rec.samples.length > 180) rec.samples.shift();
      }
      drawLine(card.querySelector(".team-spark"), rec.samples);
    });
  }

  function renderState(next) {
    if (typeof next.running !== "boolean" || !next.stats || typeof next.stats !== "object") {
      throw new Error("Backend state is missing the running or stats field.");
    }
    state = next;
    const stats = next.stats;
    const active = next.running || next.stopping;
    const status = $("run-status");
    status.dataset.state = next.stopping ? "stopping" : next.running ? "running" : next.last_error ? "error" : "idle";
    const dot = document.createElement("span");
    dot.className = "dot";
    status.replaceChildren(dot, document.createTextNode(next.stopping ? "Stopping" : next.running ? "Running" : next.run_id ? "Stopped" : "Not started"));
    renderBudget(stats);
    renderProgress(next, stats);
    renderWorkerDots(next);
    drawSparkline(finite(stats.prompt_tokens) + finite(stats.completion_tokens), next.run_id);
    renderTeams(next);
    text("requests-completed", integer(stats.requests_completed));
    text("requests-started", integer(stats.requests_started));
    text("requests-failed", integer(stats.requests_failed));
    text("active-requests", integer(stats.active_requests));
    text("prompt-tokens", integer(stats.prompt_tokens));
    text("completion-tokens", integer(stats.completion_tokens));
    text("total-tokens", integer(finite(stats.prompt_tokens) + finite(stats.completion_tokens)));
    text("tokens-per-second", number(stats.tokens_per_second));
    text("cached-tokens-label", `${integer(stats.cached_tokens)} cache`);
    text("elapsed-time", duration(stats.elapsed_seconds));
    text("requests-per-minute", number(stats.requests_per_minute));
    text("run-id-label", next.run_id ? `Run ${String(next.run_id).slice(0, 8)}` : "No run yet");
    text("last-updated", timeFormat.format(new Date()));
    $("live-indicator").classList.toggle("is-live", Boolean(active));
    const liveDot = document.createElement("span");
    liveDot.className = "dot";
    $("live-indicator").replaceChildren(liveDot, document.createTextNode(active ? "LIVE" : "WAIT"));
    text("run-summary", next.stopping ? "Waiting for submitted requests to finish..." : next.running ? "Run in progress. Data refreshes every second." : next.stop_reason ? STOP_REASONS[next.stop_reason] || redact(next.stop_reason) : "No run is active.");
    const unknown = finite(stats.unknown_usage_requests);
    $("unknown-usage").hidden = unknown === 0;
    text("unknown-usage", `${integer(unknown)} request(s) without token figures`);
    renderLogs(next.logs);
    text("output-preview", next.output_preview ? redact(next.output_preview) : "No model output yet.");
    $("last-error").hidden = !next.last_error;
    text("last-error", next.last_error ? redact(next.last_error) : "");
    updateControls();
  }

  function schedulePoll(delay) {
    clearTimeout(pollTimer);
    if (mutating) return;
    pollTimer = setTimeout(pollState, delay ?? (isActive() ? 1000 : 3000));
  }

  async function pollState() {
    if (pollPromise || mutating) return pollPromise;
    const epoch = stateEpoch;
    const controller = new AbortController();
    pollController = controller;
    pollPromise = (async () => {
      try {
        const next = await request("/api/state", { signal: controller.signal });
        if (epoch !== stateEpoch) return;
        renderState(next);
        connection(true);
        if (connectionFailures > 0) notify("");
        connectionFailures = 0;
        ready = true;
        updateControls();
      } catch (error) {
        if (error.name === "AbortError" || epoch !== stateEpoch) return;
        connectionFailures += 1;
        connection(false);
        notify(`Could not read status: ${error.message} Retrying automatically in 3 seconds.`);
      } finally {
        pollPromise = null;
        if (pollController === controller) pollController = null;
        if (!mutating) schedulePoll(connectionFailures ? 3000 : undefined);
      }
    })();
    return pollPromise;
  }

  async function changeRun(path, body) {
    if (mutating) return;
    mutating = true;
    stateEpoch += 1;
    clearTimeout(pollTimer);
    if (pollController) pollController.abort();
    updateControls();
    notify("");
    try {
      const next = await request(path, { method: "POST", body, timeout: 20000 });
      renderState(next);
      connection(true);
      connectionFailures = 0;
      formError("");
    } catch (error) {
      if (error.name !== "AbortError") notify(`${path === "/api/start" ? "Could not start" : "Could not stop"}: ${error.message}`);
    } finally {
      mutating = false;
      updateControls();
      // Always resync, including when an action timed out after reaching the backend.
      schedulePoll(150);
    }
  }

  form.addEventListener("submit", (event) => {
    event.preventDefault();
    if (!ready || mutating || isActive() || !validateFields({ requireKey: true, checkQuota: true })) return;
    const config = collectConfig();
    persistSettings();
    changeRun("/api/start", config);
  });

  $("stop-button").addEventListener("click", () => {
    if (!isActive() || mutating || (state && state.stopping)) return;
    changeRun("/api/stop", {});
  });

  $("toggle-key").addEventListener("click", () => {
    const input = $("api_key");
    const masked = input.classList.toggle("masked");
    text("toggle-key", masked ? "Show" : "Hide");
    $("toggle-key").setAttribute("aria-label", masked ? "Show API keys" : "Hide API keys");
    $("toggle-key").setAttribute("aria-pressed", String(!masked));
  });

  $("api_key").addEventListener("input", () => {
    for (const line of keyLines($("api_key").value)) secretValues.add(line);
  });

  form.addEventListener("input", (event) => {
    formDirty = true;
    formError("");
    if (event.target.id !== "api_key" && event.target.id !== "custom_prompt") persistSettings();
    if (!state || !state.run_id) renderBudget();
    if (previewSignature && JSON.stringify(collectConfig(false)) !== previewSignature) {
      text("preview-status", "Configuration changed. Recompute to update the estimate.");
      $("preview-results").classList.add("is-stale");
    }
  });

  $("discover-models").addEventListener("click", async () => {
    if (!ready || modelsBusy || isActive()) return;
    formError("");
    let url;
    try { url = new URL($("base_url").value.trim()); } catch (_) {
      formError("API address must be a valid HTTP or HTTPS URL.", $("base_url")); return;
    }
    if (!["http:", "https:"].includes(url.protocol) || url.username || url.password) {
      formError("Use an HTTP or HTTPS address without credentials or a key.", $("base_url")); return;
    }
    if (!hasPrivateKey && !$("api_key").value.trim()) { formError("Enter an API key to fetch the model list.", $("api_key")); return; }
    const key = keyLines($("api_key").value)[0] || "";
    for (const line of keyLines($("api_key").value)) secretValues.add(line);
    modelsBusy = true;
    updateControls();
    text("models-message", "Fetching the model list from the provider...");
    try {
      const result = await request("/api/models", { method: "POST", body: { base_url: $("base_url").value.trim(), api_key: key }, timeout: 30000 });
      if (!Array.isArray(result.models)) throw new Error("Model list has an unexpected format.");
      const models = [...new Set(result.models.filter((model) => typeof model === "string"))].sort();
      const fragment = document.createDocumentFragment();
      for (const model of models) { const option = document.createElement("option"); option.value = model; fragment.append(option); }
      $("model-options").replaceChildren(fragment);
      const selected = $("model").value.trim();
      text("models-message", `${integer(models.length)} model(s). ${models.includes(selected) ? `${selected} is in the list.` : `${selected} is not in the list; you can still type an ID directly.`} Check the GPT公益 group on the dashboard.`);
    } catch (error) { text("models-message", `Could not fetch the list: ${redact(error.message)}`); }
    finally { modelsBusy = false; updateControls(); }
  });

  $("preview-button").addEventListener("click", async () => {
    if (!ready || previewBusy || mutating || !validateFields()) return;
    previewBusy = true;
    const config = collectConfig(false);
    previewSignature = JSON.stringify(config);
    updateControls();
    text("preview-status", "Computing locally...");
    try {
      const result = await request("/api/preview", { method: "POST", body: config, timeout: 15000 });
      for (const key of ["input_characters", "input_tokens_estimate", "estimated_request_spend", "remaining_spend"]) {
        if (!Number.isFinite(Number(result[key]))) throw new Error("Estimate data has an unexpected format.");
      }
      text("preview-characters", integer(result.input_characters));
      text("preview-input-tokens", integer(result.input_tokens_estimate));
      text("preview-request-spend", `${quota(result.estimated_request_spend)} quota`);
      text("preview-remaining-spend", `${quota(result.remaining_spend)} quota`);
      text("preview-remaining-requests", result.estimated_remaining_requests == null ? "Not available" : integer(result.estimated_remaining_requests));
      text("preview-notice", redact(result.notice || "Local estimate. Actual cost depends on token counts and the provider's quota rules."));
      $("preview-results").hidden = false;
      const stale = previewSignature !== JSON.stringify(collectConfig(false));
      $("preview-results").classList.toggle("is-stale", stale);
      text("preview-status", stale ? "Configuration changed. Recompute to update the estimate." : "Done · No model request was sent.");
    } catch (error) { text("preview-status", `Could not create the preview: ${redact(error.message)}`); }
    finally { previewBusy = false; updateControls(); }
  });

  const concRange = $("concurrency");
  const concCount = $("concurrency-count");
  if (concRange) concRange.addEventListener("input", () => syncConcurrency(concRange.valueAsNumber, concRange));
  if (concCount) {
    concCount.addEventListener("input", () => { if (Number.isFinite(concCount.valueAsNumber)) syncConcurrency(concCount.valueAsNumber, concCount); });
    concCount.addEventListener("change", () => syncConcurrency(concCount.valueAsNumber, concCount));
  }
  for (const button of document.querySelectorAll("[data-concurrency]")) {
    button.addEventListener("click", () => {
      syncConcurrency(Number(button.dataset.concurrency));
      if (concRange) concRange.dispatchEvent(new Event("input", { bubbles: true }));
    });
  }

  $("auto-scroll").addEventListener("change", () => {
    if ($("auto-scroll").checked) $("log-list").scrollTop = $("log-list").scrollHeight;
  });

  async function initialize() {
    savedSettings = readSavedSettings();
    applyConfig({ ...DEFAULTS, ...savedSettings });
    renderBudget();
    updateControls();
    try {
      const bootstrap = await request("/api/bootstrap");
      hasPrivateKey = bootstrap.has_api_key === true;
      if (!formDirty) applyConfig({ ...DEFAULTS, ...(bootstrap.config || {}), ...savedSettings });
      $("api_key").placeholder = hasPrivateKey ? "Local key(s) saved" : "Paste one API key per line";
      text("key-state", hasPrivateKey ? "Local key(s) ready" : "Memory only");
    } catch (error) { notify(`Could not read local configuration: ${error.message}`); }
    await pollState();
    // The public config can describe a run already active when this tab was opened.
    if (state && isActive() && !formDirty && state.config) applyConfig(state.config);
  }

  window.addEventListener("pagehide", () => {
    clearTimeout(pollTimer);
    if (pollController) pollController.abort();
  });
  window.addEventListener("pageshow", (event) => { if (event.persisted) schedulePoll(0); });
  initialize();
})();
