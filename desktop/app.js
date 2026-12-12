(() => {
  "use strict";
  const el = id => document.getElementById(id);
  const formatter = new Intl.NumberFormat("vi-VN");
  const number = value => formatter.format(Number(value) || 0);
  let state = null, ready = false, busy = false, ended = false, timer, keyCount = 0;
  let polling, connectionFailed = false;
  const set = (id, value) => { el(id).textContent = String(value); };
  const active = () => Boolean(state && (state.running || state.stopping));
  function controls() {
    el("fields").disabled = active() || busy;
    el("start").disabled = !ready || active() || busy;
    el("stop").disabled = !ready || !active() || Boolean(state && state.stopping) || busy;
    el("quit").disabled = !ready || active() || busy;
    el("preview").disabled = !ready || active() || busy;
    el("discover").disabled = !ready || active() || busy;
    set("stop", state && state.stopping ? "Đang dừng" : "Dừng");
  }
  async function request(path, body, signal) {
    const options = body === undefined ? {} : { method: "POST", headers: { "Content-Type": "application/json", "X-Token-Consume": "1" }, body: JSON.stringify(body) };
    const response = await fetch(path, { ...options, signal });
    const data = await response.json();
    if (!response.ok) throw new Error(data.error || "Không thể thực hiện yêu cầu.");
    return data;
  }
  function notice(message) { el("notice").hidden = !message; set("notice", message); }
  function render(next) {
    state = next;
    const stats = next.stats || {};
    set("tokens", number((Number(stats.prompt_tokens) || 0) + (Number(stats.completion_tokens) || 0)));
    set("input-tokens", number(stats.prompt_tokens)); set("output-tokens", number(stats.completion_tokens));
    set("completed", number(stats.requests_completed)); set("active", number(stats.active_requests)); set("failed", number(stats.requests_failed));
    const mode = next.stopping ? "stopping" : next.running ? "running" : "";
    el("state").className = "state " + mode;
    set("state-label", next.stopping ? "Đang dừng" : next.running ? "Đang chạy" : next.run_id ? "Đã kết thúc" : "Chưa bắt đầu");
    const teams = Array.isArray(next.teams) ? next.teams : [];
    set("team-count", number(teams.length));
    el("empty-teams").hidden = teams.length > 0;
    const rows = document.createDocumentFragment();
    for (const team of teams) {
      const row = document.createElement("tr"), stat = team.stats || {};
      const name = document.createElement("td"), label = document.createElement("small");
      name.textContent = team.team_name || "Team"; label.textContent = team.key_label || "••••"; name.append(label); row.append(name);
      const values = [team.stopping ? "Đang dừng" : team.running ? "Đang chạy" : team.last_error ? "Lỗi" : "Đã dừng",
        number(stat.requests_completed), number(stat.active_requests), number((Number(stat.prompt_tokens) || 0) + (Number(stat.completion_tokens) || 0))];
      values.forEach((value, index) => { const cell = document.createElement("td"); cell.textContent = value; if (!index) cell.className = "status" + (team.last_error && !team.running ? " error" : ""); row.append(cell); });
      rows.append(row);
    }
    el("team-rows").replaceChildren(rows);
    const logs = Array.isArray(next.logs) ? next.logs.slice(-50).reverse() : [];
    const fragment = document.createDocumentFragment();
    for (const item of logs) {
      const row = document.createElement("div"); row.className = "log";
      const time = document.createElement("time"), level = document.createElement("span"), message = document.createElement("span");
      const date = new Date(item.time); time.textContent = Number.isNaN(date.getTime()) ? "" : date.toLocaleTimeString("vi-VN");
      level.className = "log-level " + (item.level === "error" ? "error" : ""); level.textContent = String(item.level || "").toUpperCase();
      message.className = "log-message"; message.textContent = item.message || "";
      row.append(time, level, message); fragment.append(row);
    }
    if (!logs.length) { const empty = document.createElement("p"); empty.className = "empty"; empty.textContent = "Chưa có hoạt động."; fragment.append(empty); }
    el("logs").replaceChildren(fragment);
    el("output-panel").hidden = !next.output_preview;
    set("output", next.output_preview || "");
    set("updated", "Cập nhật " + new Date().toLocaleTimeString("vi-VN"));
    controls();
  }
  async function poll() {
    if (ended || busy || polling) return;
    const controller = new AbortController();
    polling = controller;
    try {
      const result = await request("/api/state", undefined, controller.signal);
      if (controller.signal.aborted) return;
      render(result);
      ready = true;
      el("connection").className = "connection online";
      set("connection", "Đã kết nối");
      if (connectionFailed) notice("");
      connectionFailed = false;
      controls();
    } catch (error) {
      if (controller.signal.aborted) return;
      connectionFailed = true;
      el("connection").className = "connection";
      set("connection", "Mất kết nối");
      notice(error.message);
    } finally {
      if (polling === controller) {
        polling = null;
        if (!ended && !busy) timer = setTimeout(poll, active() ? 1000 : 3000);
      }
    }
  }
  async function action(path, payload) {
    if (busy) return;
    busy = true;
    clearTimeout(timer);
    if (polling) polling.abort();
    polling = null;
    controls();
    notice("");
    try {
      const result = await request(path, payload);
      if (path === "/api/quit") { ended = true; set("connection", "Đã thoát"); el("connection").className = "connection"; notice("Ứng dụng đã thoát. Bạn có thể đóng trang này."); }
      else if (path === "/api/preview") toolResult(`Khoảng ${number(result.input_tokens_estimate)} token đầu vào mỗi request.`);
      else if (path === "/api/models") {
        const options = result.models.map(model => {
          const option = document.createElement("option");
          option.value = model;
          return option;
        });
        el("models").replaceChildren(...options);
        toolResult(`Tìm thấy ${number(options.length)} model. Chọn tại ô Model.`);
      } else render(result);
    } catch (error) { notice(error.message); }
    finally { busy = false; if (!ended) { controls(); poll(); } else { ready = false; controls(); } }
  }
  function toolResult(message) {
    el("tool-result").hidden = !message;
    set("tool-result", message);
  }
  function formConfig(includeKeys = true) {
    const keys = [...new Set(el("api_keys").value.split(/[\r\n,]+/).map(value => value.trim()).filter(Boolean))];
    const payload = { base_url: el("base_url").value.trim(), model: el("model").value.trim(), concurrency: Number(el("concurrency").value), auto_repeat: el("auto_repeat").checked };
    if (includeKeys && keys.length) payload.api_keys = keys;
    return payload;
  }
  el("form").addEventListener("submit", event => {
    event.preventDefault();
    if (!ready || busy || active()) return;
    const payload = formConfig();
    if (!payload.api_keys && !keyCount) { notice("Nhập ít nhất một khóa API."); return; }
    action("/api/start", payload);
  });
  el("fields").addEventListener("input", () => toolResult(""));
  el("preview").addEventListener("click", () => {
    if (el("form").reportValidity()) action("/api/preview", formConfig(false));
  });
  el("discover").addEventListener("click", () => {
    if (el("base_url").reportValidity()) action("/api/models", formConfig());
  });
  el("stop").addEventListener("click", () => { if (active() && !state.stopping) action("/api/stop", {}); });
  el("quit").addEventListener("click", () => { if (!active()) action("/api/quit", {}); });
  (async () => {
    try {
      const bootstrap = await request("/api/bootstrap"), config = bootstrap.config || {};
      for (const name of ["base_url", "model", "concurrency"]) if (config[name] !== undefined) el(name).value = config[name];
      el("auto_repeat").checked = Boolean(config.auto_repeat);
      keyCount = Number(bootstrap.key_count) || (bootstrap.has_api_key ? 1 : 0);
      set("key-help", keyCount ? `Để trống để dùng ${number(keyCount)} khóa mặc định.` : "Mỗi khóa sẽ chạy một team.");
    } catch (error) { notice(error.message); }
    await poll();
  })();
})();
