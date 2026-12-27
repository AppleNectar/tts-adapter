(() => {
  const state = {
    publicAddr: "",
    player: null,
    settings: null,
    embedded: null,
    ngrok: null,
    relay: null,
    e2eeKeys: [],
    logs: [],
    jobs: [],
  };

  const $ = (id) => document.getElementById(id);

  function showToast(msg) {
    const el = $("toast");
    el.textContent = msg;
    el.classList.remove("hidden");
    clearTimeout(showToast._t);
    showToast._t = setTimeout(() => el.classList.add("hidden"), 2800);
  }

  async function api(path, opts = {}) {
    const headers = {
      "X-Requested-With": "tts-adapter",
      ...(opts.headers || {}),
    };
    if (!(opts.body instanceof FormData) && !headers["Content-Type"]) {
      headers["Content-Type"] = "application/json";
    }
    const res = await fetch(path, { ...opts, headers });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      throw new Error(data.error || `HTTP ${res.status}`);
    }
    return data;
  }

  function escapeHtml(s) {
    return String(s ?? "")
      .replaceAll("&", "&amp;")
      .replaceAll("<", "&lt;")
      .replaceAll(">", "&gt;")
      .replaceAll('"', "&quot;");
  }

  function fmtTime(iso) {
    if (!iso) return "-";
    try {
      return new Date(iso).toLocaleString("ja-JP");
    } catch {
      return iso;
    }
  }

  function fmtDuration(ms) {
    if (!ms || ms <= 0) return "";
    return `${(ms / 1000).toFixed(1)}s`;
  }

  function fmtBytes(bytes) {
    if (!bytes || bytes <= 0) return "0 B";
    if (bytes >= 1e9) return `${(bytes / 1e9).toFixed(2)} GB`;
    if (bytes >= 1e6) return `${(bytes / 1e6).toFixed(1)} MB`;
    if (bytes >= 1e3) return `${(bytes / 1e3).toFixed(1)} KB`;
    return `${bytes} B`;
  }

  function statusBadge(status) {
    const map = {
      queued: ["待機中", "badge-muted"],
      synthesizing: ["生成中", "badge-warn"],
      ready: ["生成済", "badge-info"],
      playing: ["再生中", "badge-info"],
      played: ["再生済", "badge-ok"],
      failed: ["失敗", "badge-err"],
    };
    const [label, cls] = map[status] || [status, "badge-muted"];
    return `<span class="badge ${cls}">${escapeHtml(label)}</span>`;
  }

  // --- Tabs ---
  document.querySelectorAll(".tab").forEach((btn) => {
    btn.addEventListener("click", () => {
      document.querySelectorAll(".tab").forEach((b) => b.classList.remove("active"));
      document.querySelectorAll(".tab-panel").forEach((p) => p.classList.remove("active"));
      btn.classList.add("active");
      $(`tab-${btn.dataset.tab}`).classList.add("active");
      if (btn.dataset.tab === "keys") {
        loadE2EEKeys();
        loadKeys();
      }
      if (btn.dataset.tab === "settings") {
        loadSettings();
        loadNgrokStatus();
        loadRelayStatus();
      }
      if (btn.dataset.tab === "embedded") {
        loadEmbeddedStatus();
        loadEmbeddedLogs();
      }
      if (btn.dataset.tab === "access") {
        loadAccessLogs();
      }
    });
  });

  // --- Server info & backend health ---
  async function loadInfo() {
    try {
      const info = await api("/admin/api/info");
      state.publicAddr = info.public_addr;
      $("public-addr-badge").textContent = `受信API: http://${info.public_addr}`;
    } catch {}
  }

  async function checkIrodoriHealth(customUrl = "") {
    const pill = $("irodori-status-btn");
    const txt = $("irodori-status-text");
    const modeLabel = customUrl
      ? "外部"
      : (state.settings?.backend_mode === "embedded" ? "内蔵" : "外部");
    pill.className = "status-pill status-unknown";
    txt.textContent = `[${modeLabel}] 確認中...`;

    try {
      const qs = customUrl ? `?base_url=${encodeURIComponent(customUrl)}` : "";
      const res = await api(`/admin/api/irodori/health${qs}`);
      if (res.reachable) {
        pill.className = "status-pill status-ok";
        txt.textContent = `[${modeLabel}] 稼働中 (${res.latency_ms}ms)`;
      } else if (!customUrl && state.settings?.backend_mode === "embedded" && state.embedded?.state === "starting") {
        pill.className = "status-pill status-warn";
        txt.textContent = `[内蔵] 起動中...`;
      } else {
        pill.className = "status-pill status-err";
        txt.textContent = `[${modeLabel}] ${state.settings?.backend_mode === "embedded" && !customUrl ? "停止中" : "未接続"}`;
      }
      return res;
    } catch (e) {
      pill.className = "status-pill status-err";
      txt.textContent = `[${modeLabel}] 確認エラー`;
      return { reachable: false, detail: e.message };
    }
  }

  $("irodori-status-btn").addEventListener("click", () => checkIrodoriHealth());

  $("relay-status-btn").addEventListener("click", () => {
    const settingsTab = document.querySelector('.tab[data-tab="settings"]');
    if (settingsTab) settingsTab.click();
    const card = $("relay-card");
    if (card) card.scrollIntoView({ behavior: "smooth", block: "start" });
  });

  // --- Player UI ---
  function currentMasterVolume() {
    const raw = Number($("range-volume").value);
    if (Number.isNaN(raw)) return 0.85;
    return Math.min(1, Math.max(0, raw / 100));
  }

  function applyBrowserAudioVolume(audio) {
    if (!audio) return;
    audio.volume = currentMasterVolume();
    audio.muted = Boolean($("toggle-mute").checked);
  }

  function syncAllBrowserAudioVolume() {
    document.querySelectorAll("#history-list audio").forEach(applyBrowserAudioVolume);
  }

  function renderPlayer(p) {
    if (!p) return;
    state.player = p;

    const badge = $("player-state-badge");
    const cur = $("player-current-text");
    const qBadge = $("player-queue-badge");
    const pauseBtn = $("btn-pause-resume");

    if (p.playing) {
      badge.className = p.paused ? "badge badge-warn" : "badge badge-info";
      badge.textContent = p.paused ? "一時停止" : "再生中";
      cur.textContent = p.current_text || "(音声再生中)";
      pauseBtn.textContent = p.paused ? "再開" : "一時停止";
    } else {
      badge.className = "badge badge-muted";
      badge.textContent = "待機中";
      cur.textContent = p.speaker_error ? `オーディオ出力エラー: ${p.speaker_error}` : "再生中の音声はありません";
      pauseBtn.textContent = "一時停止";
    }

    if (p.queue_length > 0) {
      qBadge.textContent = `待機: ${p.queue_length}`;
      qBadge.classList.remove("hidden");
    } else {
      qBadge.classList.add("hidden");
    }

    const volPct = Math.round((p.volume ?? 0.85) * 100);
    $("range-volume").value = String(volPct);
    $("volume-label").textContent = `${volPct}%`;
    $("toggle-mute").checked = Boolean(p.muted);
    syncAllBrowserAudioVolume();
  }

  $("btn-pause-resume").addEventListener("click", async () => {
    const path = state.player?.paused ? "/admin/api/player/resume" : "/admin/api/player/pause";
    renderPlayer(await api(path, { method: "POST" }));
  });

  $("btn-skip").addEventListener("click", async () => {
    renderPlayer(await api("/admin/api/player/skip", { method: "POST" }));
  });

  $("btn-stop").addEventListener("click", async () => {
    renderPlayer(await api("/admin/api/player/stop", { method: "POST" }));
  });

  $("toggle-autoplay").addEventListener("change", async (e) => {
    const res = await api("/admin/api/player/config", {
      method: "PUT",
      body: JSON.stringify({ auto_play: e.target.checked }),
    });
    state.settings = res.settings;
    showToast(e.target.checked ? "自動再生をONにしました" : "自動再生をOFFにしました");
  });

  $("toggle-mute").addEventListener("change", async (e) => {
    syncAllBrowserAudioVolume();
    const res = await api("/admin/api/player/config", {
      method: "PUT",
      body: JSON.stringify({ muted: e.target.checked }),
    });
    renderPlayer(res.player);
  });

  let volTimer = null;
  $("range-volume").addEventListener("input", (e) => {
    const pct = Number(e.target.value);
    $("volume-label").textContent = `${pct}%`;
    syncAllBrowserAudioVolume();
    clearTimeout(volTimer);
    volTimer = setTimeout(async () => {
      const res = await api("/admin/api/player/config", {
        method: "PUT",
        body: JSON.stringify({ volume: pct / 100 }),
      });
      renderPlayer(res.player);
    }, 120);
  });

  // --- History ---
  let historySeq = 0;
  let historyDebounceTimer = null;

  function scheduleLoadHistory() {
    clearTimeout(historyDebounceTimer);
    historyDebounceTimer = setTimeout(loadHistory, 150);
  }

  async function loadHistory() {
    const seq = ++historySeq;
    const q = $("history-search").value.trim();
    const status = $("history-status").value;
    const params = new URLSearchParams({ limit: "100" });
    if (q) params.set("q", q);
    if (status && status !== "all") params.set("status", status);

    const data = await api(`/admin/api/history?${params.toString()}`);
    if (seq !== historySeq) return;
    state.jobs = data.items || [];
    $("history-count").textContent = `${data.total ?? state.jobs.length} 件`;
    renderHistory();
  }

  function buildJobMainHtml(j) {
    const hasAudio = Boolean(j.audio_path);
    const dur = fmtDuration(j.duration_ms);
    return `
      <div class="job-header">
        <div class="job-meta">
          ${statusBadge(j.status)}
          <span>${escapeHtml(fmtTime(j.created_at))}</span>
          ${j.source_label ? `<span class="badge badge-muted">${escapeHtml(j.source_label)}</span>` : ""}
          <span>model: ${escapeHtml(j.model)}</span>
          <span>voice: ${escapeHtml(j.voice)}</span>
          ${dur ? `<span>長さ: ${escapeHtml(dur)}</span>` : ""}
        </div>
        <div class="job-actions">
          ${hasAudio ? `<button class="btn btn-primary btn-sm" data-act="play" data-id="${escapeHtml(j.id)}">PCで再生</button>` : ""}
          ${hasAudio ? `<a class="btn btn-secondary btn-sm" href="/admin/api/history/${encodeURIComponent(j.id)}/audio?download=1" style="text-decoration:none">WAV保存</a>` : ""}
          ${j.status === "failed" ? `<button class="btn btn-secondary btn-sm" data-act="retry" data-id="${escapeHtml(j.id)}">リトライ</button>` : ""}
          <button class="btn btn-danger-outline btn-sm" data-act="delete" data-id="${escapeHtml(j.id)}">削除</button>
        </div>
      </div>
      <div class="job-text">${escapeHtml(j.text)}</div>
      ${j.error_message ? `<div class="job-error">エラー: ${escapeHtml(j.error_message)}</div>` : ""}
    `;
  }

  function renderHistory() {
    const root = $("history-list");
    if (!state.jobs.length) {
      root.innerHTML = `<div class="card muted">履歴はまだありません。上のフォームからテスト送信するか、外部APIへテキストを送信してください。</div>`;
      return;
    }

    const existingMap = new Map();
    root.querySelectorAll("article.job-card[data-id]").forEach((el) => {
      existingMap.set(el.dataset.id, el);
    });
    if (existingMap.size === 0) {
      root.innerHTML = "";
    }

    const wantedIds = new Set(state.jobs.map((j) => j.id));
    for (const [id, el] of existingMap.entries()) {
      if (!wantedIds.has(id)) {
        el.remove();
        existingMap.delete(id);
      }
    }

    state.jobs.forEach((j, idx) => {
      let card = existingMap.get(j.id);
      if (!card) {
        card = document.createElement("article");
        card.className = "job-card";
        card.dataset.id = j.id;
        const mainWrap = document.createElement("div");
        mainWrap.className = "job-main";
        card.appendChild(mainWrap);
      }

      card.classList.toggle("is-playing", j.status === "playing");
      const mainWrap = card.querySelector(".job-main");
      mainWrap.innerHTML = buildJobMainHtml(j);

      const hasAudio = Boolean(j.audio_path);
      let audioWrap = card.querySelector(".job-audio-wrap");
      if (hasAudio && !audioWrap) {
        audioWrap = document.createElement("div");
        audioWrap.className = "job-actions job-audio-wrap";
        const audio = document.createElement("audio");
        audio.controls = true;
        audio.preload = "none";
        audio.src = `/admin/api/history/${encodeURIComponent(j.id)}/audio`;
        applyBrowserAudioVolume(audio);
        audioWrap.appendChild(audio);
        card.appendChild(audioWrap);
      } else if (!hasAudio && audioWrap) {
        audioWrap.remove();
      }

      const currentAtIdx = root.children[idx];
      if (currentAtIdx !== card) {
        root.insertBefore(card, currentAtIdx || null);
      }
    });
  }

  $("history-list").addEventListener("click", async (e) => {
    const btn = e.target.closest("button[data-act]");
    if (!btn) return;
    const { act, id } = btn.dataset;
    try {
      if (act === "play") {
        await api(`/admin/api/history/${encodeURIComponent(id)}/play`, { method: "POST" });
        showToast("再生キューに追加しました");
      } else if (act === "retry") {
        await api(`/admin/api/history/${encodeURIComponent(id)}/retry`, { method: "POST" });
        showToast("再生成キューに投入しました");
      } else if (act === "delete") {
        await api(`/admin/api/history/${encodeURIComponent(id)}`, { method: "DELETE" });
        showToast("履歴を削除しました");
        loadHistory();
      }
    } catch (err) {
      showToast(`エラー: ${err.message}`);
    }
  });

  $("test-speak-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const input = $("test-speak-text");
    const text = input.value.trim();
    if (!text) return;
    try {
      await api("/admin/api/speak", {
        method: "POST",
        body: JSON.stringify({ text }),
      });
      input.value = "";
      showToast("生成キューに追加しました");
    } catch (err) {
      showToast(`送信失敗: ${err.message}`);
    }
  });

  $("btn-refresh-history").addEventListener("click", loadHistory);
  $("history-status").addEventListener("change", loadHistory);
  let searchTimer = null;
  $("history-search").addEventListener("input", () => {
    clearTimeout(searchTimer);
    searchTimer = setTimeout(loadHistory, 250);
  });

  // --- Embedded Engine, Models, Voices & Logs ---
  async function loadEmbeddedStatus() {
    try {
      const st = await api("/admin/api/embedded/status");
      renderEmbeddedStatus(st);
    } catch {}
  }

  function renderPullProgress(pull) {
    const box = $("emb-pull-box");
    if (!pull || (!pull.active && pull.phase !== "error")) {
      box.classList.add("hidden");
      return;
    }
    box.classList.remove("hidden");
    const title = $("emb-pull-title");
    const detail = $("emb-pull-detail");
    const bar = $("emb-pull-bar");
    const cancelBtn = $("btn-emb-cancel-pull");

    if (pull.active) {
      const phaseLabel = pull.phase === "verifying" ? "SHA-256 検証中..." : "ダウンロード中...";
      title.textContent = `${pull.model} を${phaseLabel}`;
      const speed = pull.speed_bytes_per_sec > 0 ? ` (${(pull.speed_bytes_per_sec / 1e6).toFixed(1)} MB/s)` : "";
      detail.textContent = ` ${fmtBytes(pull.downloaded_bytes)} / ${fmtBytes(pull.total_bytes)} (${pull.percent.toFixed(1)}%)${speed}`;
      bar.style.width = `${Math.min(100, Math.max(0, pull.percent)).toFixed(1)}%`;
      cancelBtn.classList.remove("hidden");
    } else if (pull.phase === "error") {
      title.textContent = `${pull.model} の取得に失敗しました`;
      detail.textContent = ` ${pull.error || ""}`;
      bar.style.width = "0%";
      cancelBtn.classList.add("hidden");
    }
  }

  function syncVoiceDatalist(voices) {
    const dl = $("voice-options-list");
    if (!dl) return;
    const opts = [`<option value="none"></option>`];
    (voices || []).forEach((v) => {
      opts.push(`<option value="${escapeHtml(v.name)}"></option>`);
    });
    dl.innerHTML = opts.join("");
  }

  function renderEmbeddedStatus(st) {
    if (!st) return;
    state.embedded = st;

    const isExternal = state.settings?.backend_mode === "external";
    $("emb-external-banner").classList.toggle("hidden", !isExternal);

    const badge = $("emb-state-badge");
    const stateMap = {
      running: ["稼働中", "badge-ok"],
      starting: ["起動中...", "badge-warn"],
      stopped: ["停止中", "badge-muted"],
      error: ["エラー", "badge-err"],
    };
    const [label, cls] = stateMap[st.state] || [st.state, "badge-muted"];
    badge.className = `badge ${cls}`;
    badge.textContent = label;

    const verBadge = $("emb-version-badge");
    if (st.binary_version) {
      verBadge.textContent = st.binary_version;
      verBadge.classList.remove("hidden");
    } else if (!st.binary_embedded) {
      verBadge.textContent = "バイナリ未同梱";
      verBadge.className = "badge badge-err";
      verBadge.classList.remove("hidden");
    } else {
      verBadge.classList.add("hidden");
    }

    const metaParts = [];
    if (st.base_url) metaParts.push(`待受: <code>${escapeHtml(st.base_url)}</code>`);
    if (st.active_options?.model && st.state === "running") {
      metaParts.push(`読込中モデル: <code>${escapeHtml(st.active_options.model)}</code> (${escapeHtml(st.active_options.precision)} / ${escapeHtml(st.active_options.codec_decoder)})`);
    }
    metaParts.push(`モデル保存先: <code>${escapeHtml(st.models_dir)}</code>`);
    $("emb-meta-info").innerHTML = metaParts.map((p) => `<span>${p}</span>`).join("");

    const errBox = $("emb-error-box");
    if (st.last_error) {
      errBox.textContent = `エラー: ${st.last_error}`;
      errBox.classList.remove("hidden");
    } else {
      errBox.classList.add("hidden");
    }

    $("btn-emb-start").disabled = st.state === "starting" || Boolean(st.pull?.active);
    $("btn-emb-stop").disabled = st.state === "stopped";
    $("emb-voice-busy-badge").classList.toggle("hidden", !st.voice_busy);
    $("btn-voice-import").disabled = Boolean(st.voice_busy);
    $("btn-voice-upload").disabled = Boolean(st.voice_busy);
    $("btn-voice-generate").disabled = Boolean(st.voice_busy);

    renderPullProgress(st.pull);
    renderEmbeddedModels(st);
    renderEmbeddedVoices(st.voices || []);
    syncVoiceDatalist(st.voices || []);
  }

  function renderEmbeddedModels(st) {
    const root = $("emb-models-list");
    const activeModel = state.settings?.default_model || "irodori-tts-v5-mf";
    const pulling = Boolean(st.pull?.active);

    root.innerHTML = (st.models || []).map((m) => {
      const isSelected = m.kind === "model" && activeModel === m.id;
      const isRunningThis = st.state === "running" && st.active_options?.model === m.id;
      const badges = [];
      if (m.recommended) badges.push(`<span class="badge badge-info">推奨</span>`);
      if (m.downloaded) {
        badges.push(`<span class="badge badge-ok">取得済</span>`);
      } else if (m.partial_bytes > 0) {
        badges.push(`<span class="badge badge-warn">途中 (${fmtBytes(m.partial_bytes)})</span>`);
      } else {
        badges.push(`<span class="badge badge-muted">未取得</span>`);
      }
      if (isRunningThis) badges.push(`<span class="badge badge-ok">稼働中</span>`);

      const actions = [];
      if (!m.downloaded) {
        if (m.kind === "model") {
          actions.push(`<button class="btn btn-primary btn-sm" data-mact="pull-start" data-id="${escapeHtml(m.id)}" ${pulling ? "disabled" : ""}>取得して起動</button>`);
        }
        actions.push(`<button class="btn btn-secondary btn-sm" data-mact="pull" data-id="${escapeHtml(m.id)}" ${pulling ? "disabled" : ""}>取得 (${fmtBytes(m.size_bytes)})</button>`);
      } else {
        if (m.kind === "model") {
          actions.push(`<button class="btn btn-primary btn-sm" data-mact="use" data-id="${escapeHtml(m.id)}">${isRunningThis ? "再起動" : "このモデルで起動"}</button>`);
        }
        actions.push(`<button class="btn btn-danger-outline btn-sm" data-mact="delete" data-id="${escapeHtml(m.id)}">削除</button>`);
      }

      return `
        <div class="model-row ${isSelected ? "is-active" : ""}">
          <div class="model-info">
            <div class="model-title-row">
              <strong>${escapeHtml(m.display_name)}</strong>
              <code>${escapeHtml(m.id)}</code>
              ${badges.join("")}
            </div>
            <div class="muted">${escapeHtml(m.description)}</div>
          </div>
          <div class="job-actions">${actions.join("")}</div>
        </div>
      `;
    }).join("");
  }

  function renderEmbeddedVoices(voices) {
    const root = $("emb-voices-list");
    const defaultVoice = state.settings?.default_voice || "none";
    if (!voices.length) {
      root.innerHTML = `<div class="muted">固定ボイスはまだ登録されていません。上のフォームから参照 WAV または自動生成で作成できます。</div>`;
      return;
    }
    root.innerHTML = voices.map((v) => {
      const isDefault = defaultVoice === v.name;
      return `
        <div class="key-row">
          <div>
            <div>
              <strong>${escapeHtml(v.name)}</strong>
              ${isDefault ? `<span class="badge badge-ok">デフォルト使用中</span>` : ""}
            </div>
            <div class="muted">
              ファイル: <code>${escapeHtml(v.file_name)}</code> /
              サイズ: ${escapeHtml(fmtBytes(v.size_bytes))} /
              更新: ${escapeHtml(fmtTime(v.updated_at))}
            </div>
          </div>
          <div class="job-actions">
            ${!isDefault ? `<button class="btn btn-primary btn-sm" data-vact="use" data-name="${escapeHtml(v.name)}">デフォルトに設定</button>` : ""}
            <button class="btn btn-danger-outline btn-sm" data-vact="delete" data-name="${escapeHtml(v.name)}">削除</button>
          </div>
        </div>
      `;
    }).join("");
  }

  async function loadEmbeddedLogs() {
    try {
      const data = await api("/admin/api/embedded/logs");
      state.logs = data.items || [];
      renderEmbeddedLogs();
    } catch {}
  }

  function renderEmbeddedLogs() {
    const viewer = $("emb-log-viewer");
    if (!state.logs.length) {
      viewer.textContent = "(ログはまだありません)";
      return;
    }
    viewer.textContent = state.logs.map((l) => `[${l.time}] [${l.source}] ${l.line}`).join("\n");
    viewer.scrollTop = viewer.scrollHeight;
  }

  function appendEmbeddedLog(entry) {
    if (!entry || !entry.line) return;
    state.logs.push(entry);
    if (state.logs.length > 400) state.logs.shift();
    renderEmbeddedLogs();
  }

  $("btn-switch-embedded").addEventListener("click", async () => {
    try {
      const next = { ...(state.settings || {}), backend_mode: "embedded" };
      state.settings = await api("/admin/api/settings", {
        method: "PUT",
        body: JSON.stringify(next),
      });
      applySettingsToForm(state.settings);
      renderEmbeddedStatus(state.embedded);
      checkIrodoriHealth();
      showToast("内蔵エンジンモードに切り替えました");
    } catch (err) {
      showToast(`切替エラー: ${err.message}`);
    }
  });

  $("btn-emb-start").addEventListener("click", async () => {
    try {
      showToast("内蔵エンジンを起動しています...");
      const st = await api("/admin/api/embedded/start", { method: "POST", body: JSON.stringify({}) });
      renderEmbeddedStatus(st);
      checkIrodoriHealth();
      showToast("内蔵エンジンが起動しました");
    } catch (err) {
      showToast(`起動失敗: ${err.message}`);
      loadEmbeddedStatus();
    }
  });

  $("btn-emb-stop").addEventListener("click", async () => {
    try {
      const st = await api("/admin/api/embedded/stop", { method: "POST" });
      renderEmbeddedStatus(st);
      checkIrodoriHealth();
      showToast("内蔵エンジンを停止しました");
    } catch (err) {
      showToast(`停止エラー: ${err.message}`);
    }
  });

  $("btn-emb-cancel-pull").addEventListener("click", async () => {
    try {
      await api("/admin/api/embedded/models/cancel", { method: "POST" });
      showToast("ダウンロードをキャンセルしました");
    } catch (err) {
      showToast(`キャンセルエラー: ${err.message}`);
    }
  });

  $("emb-models-list").addEventListener("click", async (e) => {
    const btn = e.target.closest("button[data-mact]");
    if (!btn) return;
    const { mact, id } = btn.dataset;
    try {
      if (mact === "pull" || mact === "pull-start") {
        if (mact === "pull-start") {
          const next = { ...(state.settings || {}), backend_mode: "embedded", default_model: id };
          state.settings = await api("/admin/api/settings", { method: "PUT", body: JSON.stringify(next) });
          applySettingsToForm(state.settings);
        }
        const st = await api("/admin/api/embedded/models/pull", {
          method: "POST",
          body: JSON.stringify({ model: id, auto_start: mact === "pull-start" }),
        });
        renderEmbeddedStatus(st);
        showToast(`${id} のダウンロードを開始しました`);
      } else if (mact === "use") {
        const next = { ...(state.settings || {}), backend_mode: "embedded", default_model: id };
        state.settings = await api("/admin/api/settings", { method: "PUT", body: JSON.stringify(next) });
        applySettingsToForm(state.settings);
        showToast(`${id} で内蔵エンジンを起動しています...`);
        const st = await api("/admin/api/embedded/start", {
          method: "POST",
          body: JSON.stringify({ model: id }),
        });
        renderEmbeddedStatus(st);
        checkIrodoriHealth();
        showToast(`${id} で起動しました`);
      } else if (mact === "delete") {
        if (!confirm(`モデル '${id}' をディスクから削除しますか？`)) return;
        const st = await api(`/admin/api/embedded/models/${encodeURIComponent(id)}`, { method: "DELETE" });
        renderEmbeddedStatus(st);
        showToast(`モデル '${id}' を削除しました`);
      }
    } catch (err) {
      showToast(`エラー: ${err.message}`);
    }
  });

  $("voice-import-file").addEventListener("change", (e) => {
    const file = e.target.files?.[0];
    const nameInput = $("voice-import-name");
    if (!file || nameInput.value.trim() !== "") return;
    const base = file.name
      .replace(/\.voice\.gguf$/i, "")
      .replace(/\.gguf$/i, "")
      .replace(/[^A-Za-z0-9_-]+/g, "_")
      .replace(/^[^A-Za-z0-9]+/, "")
      .slice(0, 48);
    if (base && base.toLowerCase() !== "none") {
      nameInput.value = base;
    }
  });

  $("voice-import-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const name = $("voice-import-name").value.trim();
    const fileInput = $("voice-import-file");
    const setDefault = $("voice-import-default").checked;
    if (!name || !fileInput.files.length) return;

    const fd = new FormData();
    fd.append("name", name);
    fd.append("file", fileInput.files[0]);
    if (setDefault) fd.append("set_default", "1");

    try {
      await api("/admin/api/embedded/voices/import", { method: "POST", body: fd });
      $("voice-import-name").value = "";
      fileInput.value = "";
      if (setDefault) {
        await loadSettings();
      }
      await loadEmbeddedStatus();
      showToast(
        setDefault
          ? `GGUF ボイス '${name}' を登録し、デフォルト Voice に設定しました`
          : `GGUF ボイス '${name}' を登録しました`
      );
    } catch (err) {
      showToast(`登録失敗: ${err.message}`);
    }
  });

  $("voice-upload-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const name = $("voice-upload-name").value.trim();
    const fileInput = $("voice-upload-file");
    if (!name || !fileInput.files.length) return;

    const fd = new FormData();
    fd.append("name", name);
    fd.append("file", fileInput.files[0]);
    if (state.settings?.default_model) fd.append("model", state.settings.default_model);

    try {
      showToast(`固定ボイス '${name}' を作成しています...`);
      await api("/admin/api/embedded/voices/upload", { method: "POST", body: fd });
      $("voice-upload-name").value = "";
      fileInput.value = "";
      showToast(`固定ボイス '${name}' を作成しました`);
      loadEmbeddedStatus();
    } catch (err) {
      showToast(`作成失敗: ${err.message}`);
    }
  });

  $("voice-generate-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const name = $("voice-gen-name").value.trim();
    const caption = $("voice-gen-caption").value.trim();
    if (!name) return;

    try {
      showToast(`サンプル音声から固定ボイス '${name}' を作成しています（数十秒かかります）...`);
      await api("/admin/api/embedded/voices/generate", {
        method: "POST",
        body: JSON.stringify({
          name,
          model: state.settings?.default_model || "",
          voice_caption: caption,
        }),
      });
      $("voice-gen-name").value = "";
      $("voice-gen-caption").value = "";
      showToast(`固定ボイス '${name}' を作成しました`);
      loadEmbeddedStatus();
    } catch (err) {
      showToast(`作成失敗: ${err.message}`);
    }
  });

  $("emb-voices-list").addEventListener("click", async (e) => {
    const btn = e.target.closest("button[data-vact]");
    if (!btn) return;
    const { vact, name } = btn.dataset;
    try {
      if (vact === "use") {
        const next = { ...(state.settings || {}), default_voice: name };
        state.settings = await api("/admin/api/settings", { method: "PUT", body: JSON.stringify(next) });
        applySettingsToForm(state.settings);
        renderEmbeddedVoices(state.embedded?.voices || []);
        showToast(`デフォルト Voice を '${name}' に設定しました`);
      } else if (vact === "delete") {
        if (!confirm(`固定ボイス '${name}' を削除しますか？`)) return;
        await api(`/admin/api/embedded/voices/${encodeURIComponent(name)}`, { method: "DELETE" });
        showToast(`固定ボイス '${name}' を削除しました`);
        loadEmbeddedStatus();
      }
    } catch (err) {
      showToast(`エラー: ${err.message}`);
    }
  });

  $("btn-emb-refresh-logs").addEventListener("click", loadEmbeddedLogs);
  $("btn-emb-clear-logs").addEventListener("click", async () => {
    await api("/admin/api/embedded/logs", { method: "DELETE" });
    state.logs = [];
    renderEmbeddedLogs();
  });

  // --- E2EE Keys ---
  function getActiveE2EEKey() {
    return (state.e2eeKeys || []).find((k) => k.status === "active") || null;
  }

  function buildNodeEncryptHelper(kid, pubKey) {
    return `#!/usr/bin/env node
// Zero-dependency E2EE encryptor for tts-adapter (Node.js 20+ / v24 tested)
// Reads plaintext JSON (or raw UTF-8 text) from stdin and prints v1 E2EE envelope JSON to stdout.
// Do NOT put API keys here; attach X-API-Key via Muse Custom Connector secret storage.
// KID and PUBLIC_KEY are intentionally pinned (no env override) to prevent silent recipient key substitution.
import crypto from "node:crypto";

const KID = ${JSON.stringify(kid)};
const PUBLIC_KEY = ${JSON.stringify(pubKey)};
const ALG = "X25519-HKDF-SHA256-AES-256-GCM";

const chunks = [];
for await (const c of process.stdin) chunks.push(c);
const rawIn = Buffer.concat(chunks).toString("utf8").trim();
if (!rawIn) {
  console.error("stdin is empty");
  process.exit(1);
}

let body;
try {
  const parsed = JSON.parse(rawIn);
  body = (parsed && typeof parsed === "object" && !Array.isArray(parsed)) ? parsed : { text: rawIn };
} catch {
  body = { text: rawIn };
}
if (typeof body.text !== "string" || body.text.trim() === "") {
  console.error("payload 'text' must be a non-empty string");
  process.exit(1);
}
if (!body.msg_id) body.msg_id = crypto.randomUUID();
if (!body.ts) body.ts = Math.floor(Date.now() / 1000);

const serverPub = crypto.createPublicKey({
  key: { kty: "OKP", crv: "X25519", x: PUBLIC_KEY },
  format: "jwk",
});
const { publicKey: ephemPub, privateKey: ephemPriv } = crypto.generateKeyPairSync("x25519");
const epk = ephemPub.export({ format: "jwk" }).x;
const shared = crypto.diffieHellman({ privateKey: ephemPriv, publicKey: serverPub });
const salt = crypto.randomBytes(32);
const nonce = crypto.randomBytes(12);
const aesKey = Buffer.from(crypto.hkdfSync("sha256", shared, salt, Buffer.from("tts-adapter:e2ee:v1:" + KID), 32));

const saltB64 = salt.toString("base64url");
const nonceB64 = nonce.toString("base64url");
const aad = Buffer.from(
  ["tts-adapter:speak:v1", "1", ALG, KID, epk, saltB64, nonceB64].join("\\n"),
  "utf8"
);

const cipher = crypto.createCipheriv("aes-256-gcm", aesKey, nonce);
cipher.setAAD(aad);
const ct = Buffer.concat([cipher.update(JSON.stringify(body), "utf8"), cipher.final(), cipher.getAuthTag()]);

process.stdout.write(JSON.stringify({
  v: 1,
  alg: ALG,
  kid: KID,
  epk,
  salt: saltB64,
  nonce: nonceB64,
  ciphertext: ct.toString("base64url"),
}) + "\\n");
`;
  }

  async function copyText(val, okMsg) {
    if (!val) return;
    try {
      await navigator.clipboard.writeText(val);
      showToast(okMsg);
    } catch {
      showToast("コピーに失敗しました（手動で選択してください）");
    }
  }

  async function loadE2EEKeys() {
    try {
      const data = await api("/admin/api/e2ee/keys");
      state.e2eeKeys = data.items || [];
      renderE2EEKeys();
    } catch {}
  }

  function renderE2EEKeys() {
    const items = state.e2eeKeys || [];
    const active = getActiveE2EEKey();
    const activeBox = $("e2ee-active-box");
    const noActiveWarn = $("e2ee-no-active-warn");

    if (active) {
      activeBox.classList.remove("hidden");
      noActiveWarn.classList.add("hidden");
      $("e2ee-active-kid").textContent = active.kid;
      $("e2ee-active-pub").textContent = active.public_key;
      $("e2ee-node-script").textContent = buildNodeEncryptHelper(active.kid, active.public_key);
    } else {
      activeBox.classList.add("hidden");
      noActiveWarn.classList.remove("hidden");
    }
    refreshAgentPromptPreviews();

    const root = $("e2ee-keys-list");
    if (!items.length) {
      root.innerHTML = `<div class="muted">E2E 鍵はまだありません。上のフォームから発行してください。</div>`;
      return;
    }

    const statusBadgeMap = {
      active: `<span class="badge badge-ok">現行 (active)</span>`,
      decrypt_only: `<span class="badge badge-warn">復号のみ (移行猶予)</span>`,
      revoked: `<span class="badge badge-err">失効済</span>`,
    };

    root.innerHTML = items.map((k) => {
      const badge = statusBadgeMap[k.status] || `<span class="badge badge-muted">${escapeHtml(k.status)}</span>`;
      const isRevoked = k.status === "revoked";
      return `
        <div class="key-row">
          <div>
            <div>
              <strong>${escapeHtml(k.label || k.kid)}</strong>
              <code>${escapeHtml(k.kid)}</code>
              ${badge}
            </div>
            <div class="muted">
              公開鍵: <code>${escapeHtml(k.public_key)}</code><br />
              作成: ${escapeHtml(fmtTime(k.created_at))} /
              最終利用: ${escapeHtml(fmtTime(k.last_used_at))}
              ${k.revoked_at ? ` / 失効: ${escapeHtml(fmtTime(k.revoked_at))}` : ""}
            </div>
          </div>
          <div class="job-actions">
            ${!isRevoked ? `<button class="btn btn-secondary btn-sm" data-eact="copy-pub" data-pub="${escapeHtml(k.public_key)}">公開鍵コピー</button>` : ""}
            ${!isRevoked ? `<button class="btn btn-danger-outline btn-sm" data-eact="revoke" data-kid="${escapeHtml(k.kid)}" data-status="${escapeHtml(k.status)}">失効</button>` : ""}
            ${isRevoked ? `<button class="btn btn-danger-outline btn-sm" data-eact="delete" data-kid="${escapeHtml(k.kid)}">削除</button>` : ""}
          </div>
        </div>
      `;
    }).join("");
  }

  $("btn-copy-e2ee-kid").addEventListener("click", () => {
    const active = getActiveE2EEKey();
    if (active) copyText(active.kid, "鍵ID (kid) をコピーしました");
  });

  $("btn-copy-e2ee-pub").addEventListener("click", () => {
    const active = getActiveE2EEKey();
    if (active) copyText(active.public_key, "公開鍵をコピーしました");
  });

  $("btn-copy-e2ee-json").addEventListener("click", () => {
    const active = getActiveE2EEKey();
    if (!active) return;
    const cfg = JSON.stringify({
      v: 1,
      alg: "X25519-HKDF-SHA256-AES-256-GCM",
      kid: active.kid,
      public_key: active.public_key,
    }, null, 2);
    copyText(cfg, "E2E 設定JSONをコピーしました");
  });

  $("btn-copy-e2ee-script").addEventListener("click", () => {
    const active = getActiveE2EEKey();
    if (!active) return;
    copyText(buildNodeEncryptHelper(active.kid, active.public_key), "Node.js 暗号化スクリプトをコピーしました");
  });

  $("rotate-e2ee-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const labelInput = $("new-e2ee-label");
    try {
      const created = await api("/admin/api/e2ee/keys/rotate", {
        method: "POST",
        body: JSON.stringify({ label: labelInput.value.trim() }),
      });
      labelInput.value = "";
      await loadE2EEKeys();
      showToast(`新しい E2E 鍵 (${created.kid}) を発行しました`);
    } catch (err) {
      showToast(`ローテーション失敗: ${err.message}`);
    }
  });

  $("e2ee-keys-list").addEventListener("click", async (e) => {
    const btn = e.target.closest("button[data-eact]");
    if (!btn) return;
    const { eact, kid, pub, status } = btn.dataset;
    try {
      if (eact === "copy-pub") {
        await copyText(pub, "公開鍵をコピーしました");
      } else if (eact === "revoke") {
        const warnMsg = status === "active"
          ? `現行鍵 '${kid}' を失効しますか？秘密鍵は消去され、新しい鍵を発行するまで外部リクエストを受信できなくなります。`
          : `旧鍵 '${kid}' を失効しますか？秘密鍵は消去され、この鍵での復号はできなくなります。`;
        if (!confirm(warnMsg)) return;
        await api(`/admin/api/e2ee/keys/${encodeURIComponent(kid)}/revoke`, { method: "POST" });
        showToast(`鍵 '${kid}' を失効させました`);
        await loadE2EEKeys();
      } else if (eact === "delete") {
        await api(`/admin/api/e2ee/keys/${encodeURIComponent(kid)}`, { method: "DELETE" });
        showToast(`失効済み鍵 '${kid}' を削除しました`);
        await loadE2EEKeys();
      }
    } catch (err) {
      showToast(`エラー: ${err.message}`);
    }
  });

  // --- API Keys ---
  async function loadKeys() {
    const data = await api("/admin/api/keys");
    const items = data.items || [];
    const root = $("keys-list");
    if (!items.length) {
      root.innerHTML = `<div class="muted">発行済みのAPIキーはありません。上のフォームから発行してください。</div>`;
      return;
    }
    root.innerHTML = items.map((k) => {
      const revoked = Boolean(k.revoked_at);
      return `
        <div class="key-row">
          <div>
            <div>
              <strong>${escapeHtml(k.name)}</strong>
              ${revoked ? `<span class="badge badge-err">失効済</span>` : `<span class="badge badge-ok">有効</span>`}
            </div>
            <div class="muted">
              プレフィックス: <code>${escapeHtml(k.key_prefix)}</code> /
              作成: ${escapeHtml(fmtTime(k.created_at))} /
              最終利用: ${escapeHtml(fmtTime(k.last_used_at))}
            </div>
          </div>
          <div class="job-actions">
            ${!revoked ? `<button class="btn btn-secondary btn-sm" data-kact="revoke" data-id="${escapeHtml(k.id)}">失効</button>` : ""}
            <button class="btn btn-danger-outline btn-sm" data-kact="delete" data-id="${escapeHtml(k.id)}">削除</button>
          </div>
        </div>
      `;
    }).join("");
  }

  $("create-key-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const nameInput = $("new-key-name");
    const name = nameInput.value.trim();
    if (!name) return;
    try {
      const created = await api("/admin/api/keys", {
        method: "POST",
        body: JSON.stringify({ name }),
      });
      nameInput.value = "";
      $("created-key-value").textContent = created.plain_key;
      const addr = state.publicAddr || "127.0.0.1:8090";
      const displayHost = addr.startsWith("0.0.0.0:") || addr.startsWith("[::]:")
        ? `127.0.0.1:${addr.split(":").pop()}`
        : addr;
      const targetBase =
        (state.ngrok && state.ngrok.public_url)
          ? state.ngrok.public_url.replace(/\/+$/, "")
          : (state.ngrok && state.ngrok.domain)
            ? `https://${state.ngrok.domain}`
            : (state.relay && state.relay.relay_url)
              ? state.relay.relay_url.replace(/\/+$/, "")
              : `http://${displayHost}`;
      const active = getActiveE2EEKey();
      const kidVal = active ? active.kid : "<kid>";
      const pubVal = active ? active.public_key : "<public_key>";
      $("created-key-curl").textContent =
`echo '{"text":"こんにちは、テストです。"}' | \\
  node scripts/e2ee-encrypt.mjs --kid ${kidVal} --pub ${pubVal} | \\
  curl -X POST ${targetBase}/api/v1/speak \\
    -H "X-API-Key: ${created.plain_key}" \\
    -H "Content-Type: application/json" \\
    --data-binary @-`;
      $("created-key-box").classList.remove("hidden");
      loadKeys();
    } catch (err) {
      showToast(`発行エラー: ${err.message}`);
    }
  });

  $("btn-copy-key").addEventListener("click", async () => {
    const val = $("created-key-value").textContent;
    if (!val) return;
    try {
      await navigator.clipboard.writeText(val);
      showToast("APIキーをコピーしました");
    } catch {
      showToast("コピーに失敗しました（手動で選択してください）");
    }
  });

  $("keys-list").addEventListener("click", async (e) => {
    const btn = e.target.closest("button[data-kact]");
    if (!btn) return;
    const { kact, id } = btn.dataset;
    try {
      if (kact === "revoke") {
        await api(`/admin/api/keys/${encodeURIComponent(id)}/revoke`, { method: "POST" });
        showToast("APIキーを失効させました");
      } else if (kact === "delete") {
        await api(`/admin/api/keys/${encodeURIComponent(id)}`, { method: "DELETE" });
        showToast("APIキーを削除しました");
      }
      loadKeys();
    } catch (err) {
      showToast(`エラー: ${err.message}`);
    }
  });

  // --- Agent Setup Prompt Builder (never embeds API keys) ---
  function buildAgentSetupPrompt(host, endpoint, opts = {}) {
    const active = getActiveE2EEKey();
    const kid = active ? active.kid : "<管理画面のE2E鍵ID(kid)を設定してください>";
    const pub = active ? active.public_key : "<管理画面のE2E公開鍵(public_key)を設定してください>";
    const nodeHelper = buildNodeEncryptHelper(kid, pub).trim();
    const origin = endpoint.replace(/\/api\/v1\/speak$/, "");
    const healthEndpoint = `${origin}/api/v1/health`;
    const isNgrok = Boolean(opts.isNgrok);
    const isEphemeralNgrok = Boolean(opts.isEphemeralNgrok);

    const extraHeadersLine = isNgrok
      ? `\n- 追加ヘッダ（ngrok の警告画面回避用）: \`ngrok-skip-browser-warning: true\``
      : "";
    const ephemeralNote = isEphemeralNgrok
      ? `\n- ※ 現在 ngrok の固定ドメインが未設定のため、PC 側アプリを再起動すると接続先ホスト名が変わる場合があります。ホスト名が変わった際は、アプリの管理画面から新しいセットアップ指示文を再コピーしてこの設定（コネクター登録・APIキー入力）をやり直すようユーザーへ案内してください（可能であれば管理画面で ngrok の無料固定ドメインを設定しておくと再設定が不要になります）。`
      : `\n- ※ 接続先ホスト名や E2E 公開鍵を変更した場合は、アプリの管理画面から新しいセットアップ指示文を再コピーしてこの設定をやり直してください。`;

    return `自宅 PC の音声読み上げアプリ「tts-adapter」と連携する設定を行ってください。

## 1. セキュリティ要件（必ず守ってください）
- **APIキー（\`X-API-Key\`）はチャット欄に直接入力させないでください。**
- あなたが利用できる**シークレット管理機能・カスタムコネクターの認証設定・マスク付き入力フォームなど、チャット履歴やログに平文が露出しない安全な入力・保管方法**を使って、ユーザーへ APIキーの登録を求めてください。
- 登録された APIキーをスクリプト・プロンプト・記憶・ログへ平文で書き出したり表示したりしないでください。
- 発話リクエスト（\`POST /api/v1/speak\`）は必ず下記の E2E 暗号化を行ってから送信してください（平文 JSON はサーバー側で拒否されます）。
- 読み上げテキストはコマンドライン引数ではなく、必ず標準入力（stdin）経由で暗号化スクリプトへ渡してください。
- 下記の \`KID\` と \`PUBLIC_KEY\` はコード内に固定し、環境変数による暗黙上書きは行わないでください。

## 2. 接続先情報
- 接続先ホスト名: \`${host}\`
- 送信先エンドポイント: \`POST ${endpoint}\`
- 死活確認エンドポイント（切り分け用）: \`GET ${healthEndpoint}\`（**\`X-API-Key\` 認証必須**・正常時 \`200 OK\` \`{"status":"ok"}\`）
- 認証ヘッダ（固定）: \`X-API-Key: <シークレット管理で登録したAPIキー>\`
- Content-Type: \`application/json\`${extraHeadersLine}
- 成功レスポンス（\`/api/v1/speak\`）: \`202 Accepted\`（例: \`{"job_id":"...","status":"queued"}\`）${ephemeralNote}

## 3. E2E 暗号化設定（公開情報）
- プロトコルバージョン: \`1\`
- アルゴリズム: \`X25519-HKDF-SHA256-AES-256-GCM\`
- 鍵 ID (\`kid\`): \`${kid}\`
- 公開鍵 (\`public_key\`): \`${pub}\`

### Node.js 暗号化ヘルパー（ファイル名: \`encrypt.mjs\`・外部依存ゼロ・stdin JSON → stdout 暗号文 JSON）
\`import\` とトップレベル \`await\` を使用するため、必ず拡張子 \`.mjs\` のファイル（**\`encrypt.mjs\`**）として保存してください。  
\`{"text":"読み上げたい文章"}\` を stdin で渡して生成された JSON を \`POST ${endpoint}\` のリクエストボディとして送信してください。

\`\`\`javascript
${nodeHelper}
\`\`\`

## 4. 進め方
1. まず、上記ホスト（\`${host}\`）向けの接続設定（カスタムコネクター等）と、\`X-API-Key\` ヘッダ用の安全なシークレット入力手段を用意し、チャットへ直接貼らずに APIキーを登録できるようユーザーへ案内してください。
2. ユーザーが安全な方法で APIキーを登録したら、必要なら \`GET ${healthEndpoint}\`（\`X-API-Key\` 付き）で疎通と認証を確認したうえで、\`encrypt.mjs\` を使った送信処理を組み込み、短いテスト文（例:「音声連携の設定が完了しました。」）を 1 回送信して \`202 Accepted\` が返ることを確認してください。
3. テスト送信が成功したら、普段どのタイミングで読み上げるかユーザーへ希望を確認して運用ルールを決めてください（例:「『読み上げて』と指示されたときだけ」「返答を毎回読み上げる」「特定の合図やコマンドで ON/OFF を切り替える」など）。`;
  }

  function currentNgrokPromptOpts() {
    return {
      isNgrok: true,
      isEphemeralNgrok: !(state.ngrok && state.ngrok.domain),
    };
  }

  function refreshAgentPromptPreviews() {
    const ngHost = $("ngrok-muse-host")?.textContent?.trim();
    const ngEndpoint = $("ngrok-muse-endpoint")?.textContent?.trim();
    if (ngHost && ngEndpoint && $("ngrok-agent-prompt-preview")) {
      $("ngrok-agent-prompt-preview").textContent = buildAgentSetupPrompt(ngHost, ngEndpoint, currentNgrokPromptOpts());
    }
    const cfHost = $("relay-muse-host")?.textContent?.trim();
    const cfEndpoint = $("relay-muse-endpoint")?.textContent?.trim();
    if (cfHost && cfEndpoint && $("relay-agent-prompt-preview")) {
      $("relay-agent-prompt-preview").textContent = buildAgentSetupPrompt(cfHost, cfEndpoint, { isNgrok: false });
    }
  }

  // --- Combined External Connection Status Pill (ngrok + Cloudflare Relay) ---
  function updateExternalStatusPill() {
    const pill = $("relay-status-btn");
    const txt = $("relay-status-text");
    const ng = state.ngrok;
    const rl = state.relay;

    const pillClsMap = {
      connected: "status-ok",
      connecting: "status-warn",
      reconnecting: "status-warn",
      auth_error: "status-err",
      disabled: "status-unknown",
    };
    const labelMap = {
      connected: "接続中",
      connecting: "接続中...",
      reconnecting: "再接続中",
      auth_error: "認証エラー",
      disabled: "停止中",
    };

    if (ng && ng.enabled) {
      pill.className = `status-pill ${pillClsMap[ng.state] || "status-unknown"}`;
      txt.textContent = `外部接続 (ngrok): ${labelMap[ng.state] || ng.state}`;
      return;
    }
    if (rl && rl.enabled) {
      pill.className = `status-pill ${pillClsMap[rl.state] || "status-unknown"}`;
      txt.textContent = `外部接続 (CF): ${labelMap[rl.state] || rl.state}`;
      return;
    }
    pill.className = "status-pill status-unknown";
    txt.textContent = "外部接続: 停止中";
  }

  // --- Embedded ngrok ---
  function renderNgrokStatus(st) {
    if (!st) return;
    state.ngrok = st;

    const stateMap = {
      disabled: ["停止中", "badge-muted"],
      connecting: ["接続中...", "badge-warn"],
      connected: ["接続中", "badge-ok"],
      reconnecting: ["再接続中", "badge-warn"],
      auth_error: ["認証エラー", "badge-err"],
    };
    const [badgeText, badgeCls] = stateMap[st.state] || [st.state, "badge-muted"];
    const badge = $("ngrok-state-badge");
    badge.textContent = badgeText;
    badge.className = `badge ${badgeCls}`;

    const metaParts = [];
    if (st.public_url) {
      metaParts.push(`公開 URL: ${st.public_url}`);
    }
    if (st.requests_handled > 0) {
      metaParts.push(`受信回数: ${st.requests_handled} 件`);
    }
    if (st.last_connected_at) {
      metaParts.push(`最終接続: ${fmtTime(st.last_connected_at)}`);
    }
    if (st.has_token) {
      metaParts.push("Authtoken: 保存済み");
    }
    $("ngrok-meta-info").textContent = metaParts.join(" / ");

    const errBox = $("ngrok-error-box");
    if (st.last_error) {
      errBox.textContent = st.last_error;
      errBox.classList.remove("hidden");
    } else {
      errBox.textContent = "";
      errBox.classList.add("hidden");
    }

    const domainInput = $("ngrok-domain");
    if (document.activeElement !== domainInput && st.domain) {
      domainInput.value = st.domain;
    }

    const tokenInput = $("ngrok-token");
    tokenInput.placeholder = st.has_token
      ? "保存済み（変更する場合のみ新しい Authtoken を入力）"
      : "ngrok の画面からコピーした Authtoken を貼り付け";

    $("btn-ngrok-disconnect").disabled = !st.enabled;
    $("btn-ngrok-clear-token").classList.toggle("hidden", !st.has_token);

    const museBox = $("ngrok-muse-box");
    const effectiveURL = st.public_url || (st.domain ? `https://${st.domain}` : "");
    if (effectiveURL) {
      try {
        const u = new URL(effectiveURL);
        $("ngrok-muse-host").textContent = u.host;
        $("ngrok-muse-endpoint").textContent = `${u.origin}/api/v1/speak`;
        $("ngrok-agent-prompt-preview").textContent = buildAgentSetupPrompt(u.host, `${u.origin}/api/v1/speak`, currentNgrokPromptOpts());
        museBox.classList.remove("hidden");
      } catch {
        museBox.classList.add("hidden");
      }
    } else {
      museBox.classList.add("hidden");
    }

    updateExternalStatusPill();
  }

  async function loadNgrokStatus() {
    try {
      const st = await api("/admin/api/ngrok");
      renderNgrokStatus(st);
    } catch {}
  }

  $("btn-copy-ngrok-prompt").addEventListener("click", () => {
    const host = $("ngrok-muse-host").textContent.trim();
    const endpoint = $("ngrok-muse-endpoint").textContent.trim();
    if (!host || !endpoint) return;
    if (!getActiveE2EEKey()) {
      showToast("先に「APIキー・E2E暗号化」タブで有効な E2E 鍵を発行してください");
      return;
    }
    copyText(buildAgentSetupPrompt(host, endpoint, currentNgrokPromptOpts()), "AI エージェント用セットアップ指示文をコピーしました（APIキーは含まれていません）");
  });

  $("btn-copy-ngrok-host").addEventListener("click", () => {
    const val = $("ngrok-muse-host").textContent;
    if (val) copyText(val, "接続先ホスト名をコピーしました");
  });

  $("btn-copy-ngrok-endpoint").addEventListener("click", () => {
    const val = $("ngrok-muse-endpoint").textContent;
    if (val) copyText(val, "送信先 URL をコピーしました");
  });

  $("ngrok-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const domain = $("ngrok-domain").value.trim();
    const authtoken = $("ngrok-token").value.trim();
    const payload = {
      enabled: true,
      domain,
    };
    if (authtoken) {
      payload.authtoken = authtoken;
    }
    try {
      const st = await api("/admin/api/ngrok", {
        method: "PUT",
        body: JSON.stringify(payload),
      });
      $("ngrok-token").value = "";
      renderNgrokStatus(st);
      const msg = $("ngrok-saved-msg");
      msg.classList.remove("hidden");
      setTimeout(() => msg.classList.add("hidden"), 2200);
      showToast("ngrok 設定を保存し、接続を開始しました");
    } catch (err) {
      showToast(`ngrok 設定エラー: ${err.message}`);
    }
  });

  $("btn-ngrok-disconnect").addEventListener("click", async () => {
    try {
      const st = await api("/admin/api/ngrok/disconnect", { method: "POST" });
      renderNgrokStatus(st);
      showToast("ngrok 接続を切断しました");
    } catch (err) {
      showToast(`切断エラー: ${err.message}`);
    }
  });

  $("btn-ngrok-clear-token").addEventListener("click", async () => {
    if (!confirm("保存済みの ngrok Authtoken を消去して接続を停止しますか？")) return;
    try {
      const st = await api("/admin/api/ngrok", {
        method: "PUT",
        body: JSON.stringify({
          enabled: false,
          domain: $("ngrok-domain").value.trim(),
          clear_token: true,
        }),
      });
      $("ngrok-token").value = "";
      renderNgrokStatus(st);
      showToast("保存済み Authtoken を消去しました");
    } catch (err) {
      showToast(`エラー: ${err.message}`);
    }
  });

  // --- Outbound Relay (Cloudflare Workers - advanced self-hosted) ---
  function renderRelayStatus(st) {
    if (!st) return;
    state.relay = st;

    const stateMap = {
      disabled: ["停止中", "badge-muted"],
      connecting: ["接続中...", "badge-warn"],
      connected: ["接続中", "badge-ok"],
      reconnecting: ["再接続中", "badge-warn"],
      auth_error: ["認証エラー", "badge-err"],
    };
    const [badgeText, badgeCls] = stateMap[st.state] || [st.state, "badge-muted"];

    const badge = $("relay-state-badge");
    badge.textContent = badgeText;
    badge.className = `badge ${badgeCls}`;

    if (st.enabled) {
      const cfDetails = $("cf-relay-details");
      if (cfDetails) cfDetails.open = true;
    }

    const metaParts = [];
    if (st.state === "connected") {
      metaParts.push(`利用可能な APIキー: ${st.synced_key_count ?? 0} 件`);
    }
    if (st.requests_relayed > 0) {
      metaParts.push(`受信回数: ${st.requests_relayed} 件`);
    }
    if (st.last_connected_at) {
      metaParts.push(`最終接続: ${fmtTime(st.last_connected_at)}`);
    }
    if (st.has_token) {
      metaParts.push("RELAY_TOKEN: 保存済み");
    }
    $("relay-meta-info").textContent = metaParts.join(" / ");

    const errBox = $("relay-error-box");
    if (st.last_error) {
      errBox.textContent = st.last_error;
      errBox.classList.remove("hidden");
    } else {
      errBox.textContent = "";
      errBox.classList.add("hidden");
    }

    const urlInput = $("relay-url");
    if (document.activeElement !== urlInput && st.relay_url) {
      urlInput.value = st.relay_url;
    }

    const tokenInput = $("relay-token");
    tokenInput.placeholder = st.has_token
      ? "保存済み（変更する場合のみ新しいトークンを入力）"
      : "RELAY_TOKEN を入力（16文字以上）";

    $("btn-relay-disconnect").disabled = !st.enabled;
    $("btn-relay-clear-token").classList.toggle("hidden", !st.has_token);

    const museBox = $("relay-muse-box");
    if (st.relay_url) {
      try {
        const u = new URL(st.relay_url);
        $("relay-muse-host").textContent = u.host;
        $("relay-muse-endpoint").textContent = `${u.origin}/api/v1/speak`;
        $("relay-agent-prompt-preview").textContent = buildAgentSetupPrompt(u.host, `${u.origin}/api/v1/speak`, { isNgrok: false });
        museBox.classList.remove("hidden");
      } catch {
        museBox.classList.add("hidden");
      }
    } else {
      museBox.classList.add("hidden");
    }

    updateExternalStatusPill();
  }

  async function loadRelayStatus() {
    try {
      const st = await api("/admin/api/relay");
      renderRelayStatus(st);
    } catch {}
  }

  $("btn-relay-gen-token").addEventListener("click", async () => {
    try {
      const res = await api("/admin/api/relay/generate-token", { method: "POST" });
      const tok = res.relay_token || "";
      if (!tok) return;
      $("relay-token").value = tok;
      $("relay-generated-value").textContent = tok;
      $("relay-generated-box").classList.remove("hidden");
      await copyText(tok, "接続用パスワードを作成してコピーしました");
    } catch (err) {
      showToast(`作成エラー: ${err.message}`);
    }
  });

  $("btn-copy-relay-gen").addEventListener("click", () => {
    const val = $("relay-generated-value").textContent;
    if (val) copyText(val, "接続用パスワードをコピーしました");
  });

  $("btn-copy-relay-prompt").addEventListener("click", () => {
    const host = $("relay-muse-host").textContent.trim();
    const endpoint = $("relay-muse-endpoint").textContent.trim();
    if (!host || !endpoint) return;
    if (!getActiveE2EEKey()) {
      showToast("先に「APIキー・E2E暗号化」タブで有効な E2E 鍵を発行してください");
      return;
    }
    copyText(buildAgentSetupPrompt(host, endpoint, { isNgrok: false }), "AI エージェント用セットアップ指示文をコピーしました（APIキーは含まれていません）");
  });

  $("btn-copy-relay-host").addEventListener("click", () => {
    const val = $("relay-muse-host").textContent;
    if (val) copyText(val, "接続先ホスト名をコピーしました");
  });

  $("btn-copy-relay-endpoint").addEventListener("click", () => {
    const val = $("relay-muse-endpoint").textContent;
    if (val) copyText(val, "送信先 URL をコピーしました");
  });

  $("relay-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const relayUrl = $("relay-url").value.trim();
    const relayToken = $("relay-token").value.trim();
    const payload = {
      enabled: true,
      relay_url: relayUrl,
    };
    if (relayToken) {
      payload.relay_token = relayToken;
    }
    try {
      const st = await api("/admin/api/relay", {
        method: "PUT",
        body: JSON.stringify(payload),
      });
      $("relay-token").value = "";
      $("relay-generated-box").classList.add("hidden");
      $("relay-generated-value").textContent = "";
      renderRelayStatus(st);
      const msg = $("relay-saved-msg");
      msg.classList.remove("hidden");
      setTimeout(() => msg.classList.add("hidden"), 2200);
      showToast("設定を保存し、接続を開始しました");
    } catch (err) {
      showToast(`設定エラー: ${err.message}`);
    }
  });

  $("btn-relay-disconnect").addEventListener("click", async () => {
    try {
      const st = await api("/admin/api/relay/disconnect", { method: "POST" });
      renderRelayStatus(st);
      showToast("外部接続を切断しました");
    } catch (err) {
      showToast(`切断エラー: ${err.message}`);
    }
  });

  $("btn-relay-clear-token").addEventListener("click", async () => {
    if (!confirm("保存済みの接続用パスワードを消去して外部接続を停止しますか？")) return;
    try {
      const st = await api("/admin/api/relay", {
        method: "PUT",
        body: JSON.stringify({
          enabled: false,
          relay_url: $("relay-url").value.trim(),
          clear_token: true,
        }),
      });
      $("relay-token").value = "";
      renderRelayStatus(st);
      showToast("保存済みパスワードを消去しました");
    } catch (err) {
      showToast(`エラー: ${err.message}`);
    }
  });

  // --- Settings ---
  function updateModeVisibility(mode) {
    const isEmbedded = mode === "embedded";
    $("settings-embedded-group").classList.toggle("hidden", !isEmbedded);
    $("settings-external-group").classList.toggle("hidden", isEmbedded);
    $("set-irodori-url").required = !isEmbedded;
  }

  function applySettingsToForm(cfg) {
    if (!cfg) return;
    const mode = cfg.backend_mode || "embedded";
    document.querySelectorAll('input[name="backend_mode"]').forEach((r) => {
      r.checked = r.value === mode;
    });
    updateModeVisibility(mode);

    $("set-irodori-url").value = cfg.irodori_base_url || "";
    $("set-default-model").value = cfg.default_model || "";
    $("set-default-voice").value = cfg.default_voice || "";
    $("set-max-history").value = String(cfg.max_history ?? 500);
    $("set-emb-precision").value = cfg.embedded_precision || "int8";
    $("set-emb-decoder").value = cfg.embedded_codec_decoder || "original";
    $("set-emb-threads").value = String(cfg.embedded_threads ?? 0);
    $("set-emb-autostart").checked = Boolean(cfg.embedded_auto_start ?? true);
    $("set-emb-lowmem").checked = Boolean(cfg.embedded_low_memory);
    $("toggle-autoplay").checked = Boolean(cfg.auto_play);
  }

  document.querySelectorAll('input[name="backend_mode"]').forEach((r) => {
    r.addEventListener("change", (e) => updateModeVisibility(e.target.value));
  });

  async function loadSettings() {
    const cfg = await api("/admin/api/settings");
    state.settings = cfg;
    applySettingsToForm(cfg);
  }

  $("settings-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const selectedMode = document.querySelector('input[name="backend_mode"]:checked')?.value || "embedded";
    const next = {
      ...(state.settings || {}),
      backend_mode: selectedMode,
      irodori_base_url: $("set-irodori-url").value.trim(),
      default_model: $("set-default-model").value.trim(),
      default_voice: $("set-default-voice").value.trim(),
      max_history: Number($("set-max-history").value) || 0,
      embedded_precision: $("set-emb-precision").value,
      embedded_codec_decoder: $("set-emb-decoder").value,
      embedded_threads: Number($("set-emb-threads").value) || 0,
      embedded_auto_start: $("set-emb-autostart").checked,
      embedded_low_memory: $("set-emb-lowmem").checked,
      auto_play: $("toggle-autoplay").checked,
      muted: $("toggle-mute").checked,
      volume: Number($("range-volume").value) / 100,
    };
    try {
      state.settings = await api("/admin/api/settings", {
        method: "PUT",
        body: JSON.stringify(next),
      });
      const msg = $("settings-saved-msg");
      msg.classList.remove("hidden");
      setTimeout(() => msg.classList.add("hidden"), 2000);
      if (state.embedded) renderEmbeddedStatus(state.embedded);
      checkIrodoriHealth();
    } catch (err) {
      showToast(`保存エラー: ${err.message}`);
    }
  });

  $("btn-test-irodori").addEventListener("click", async () => {
    const url = $("set-irodori-url").value.trim();
    const box = $("irodori-test-result");
    box.className = "test-result";
    box.textContent = "疎通テスト中...";
    box.classList.remove("hidden");

    const res = await checkIrodoriHealth(url);
    if (res.reachable) {
      box.className = "test-result ok";
      const models = (res.models && res.models.length) ? ` / 検出モデル: ${res.models.join(", ")}` : "";
      box.textContent = `接続成功 (${res.latency_ms}ms) — ${res.detail}${models}`;
    } else {
      box.className = "test-result err";
      box.textContent = `接続失敗 (${res.latency_ms ?? 0}ms) — ${res.detail}`;
    }
  });

  // --- Access Logs ---
  let accessLogTimer = null;

  function scheduleLoadAccessLogs() {
    clearTimeout(accessLogTimer);
    accessLogTimer = setTimeout(loadAccessLogs, 200);
  }

  function accessStatusBadge(status) {
    if (status >= 200 && status < 300) return `<span class="badge badge-ok">${status}</span>`;
    if (status === 401 || status === 403) return `<span class="badge badge-err">${status}</span>`;
    if (status >= 400 && status < 500) return `<span class="badge badge-warn">${status}</span>`;
    return `<span class="badge badge-muted">${status}</span>`;
  }

  function accessViaBadge(via) {
    if (via === "ngrok") return `<span class="badge badge-info">ngrok</span>`;
    if (via === "relay") return `<span class="badge badge-info">CFリレー</span>`;
    return `<span class="badge badge-muted">local</span>`;
  }

  function renderAccessSummary(summary) {
    if (!summary) return;
    $("access-sum-total").textContent = String(summary.total ?? 0);
    $("access-sum-ok").textContent = String(summary.ok ?? 0);
    $("access-sum-suspicious").textContent = String(summary.suspicious ?? 0);
    $("access-sum-unauth").textContent = String(summary.unauthorized ?? 0);

    const warnBadge = $("tab-access-warn-badge");
    if (summary.suspicious > 0) {
      warnBadge.textContent = String(summary.suspicious);
      warnBadge.classList.remove("hidden");
    } else {
      warnBadge.classList.add("hidden");
    }
  }

  async function loadAccessLogs() {
    try {
      const filter = $("access-filter-status")?.value || "all";
      const via = $("access-filter-via")?.value || "all";
      const q = $("access-search")?.value?.trim() || "";
      const params = new URLSearchParams({ filter, via });
      if (q) params.set("q", q);

      const data = await api(`/admin/api/access-logs?${params.toString()}`);
      renderAccessSummary(data.summary);

      const items = data.items || [];
      $("access-count").textContent = `${items.length} 件表示`;
      const tbody = $("access-logs-body");
      if (!items.length) {
        tbody.innerHTML = `<tr><td colspan="7" class="muted" style="text-align:center; padding: 18px;">該当するアクセスログはありません</td></tr>`;
        return;
      }

      tbody.innerHTML = items.map((e) => {
        const rowCls = e.suspicious ? "access-row-suspicious" : "";
        const detailParts = [];
        if (e.auth_key) detailParts.push(`<div><strong>${escapeHtml(e.auth_key)}</strong></div>`);
        if (e.reason) detailParts.push(`<div class="muted">${escapeHtml(e.reason)}</div>`);
        const detailHtml = detailParts.join("") || `<span class="muted">-</span>`;
        const clientHtml = `<div><code>${escapeHtml(e.client_ip || "-")}</code></div>`
          + (e.user_agent ? `<div class="access-ua">${escapeHtml(e.user_agent)}</div>` : "");
        return `
          <tr class="${rowCls}">
            <td style="white-space:nowrap;">${escapeHtml(fmtTime(e.timestamp))}</td>
            <td>${accessViaBadge(e.via)}</td>
            <td>${accessStatusBadge(e.status)}</td>
            <td class="access-path"><strong>${escapeHtml(e.method)}</strong> ${escapeHtml(e.path)}</td>
            <td>${detailHtml}</td>
            <td>${clientHtml}</td>
            <td style="white-space:nowrap;">${escapeHtml(String(e.duration_ms ?? 0))}ms</td>
          </tr>
        `;
      }).join("");
    } catch {}
  }

  $("access-filter-status").addEventListener("change", loadAccessLogs);
  $("access-filter-via").addEventListener("change", loadAccessLogs);
  $("access-search").addEventListener("input", scheduleLoadAccessLogs);
  $("btn-refresh-access-logs").addEventListener("click", loadAccessLogs);
  $("btn-clear-access-logs").addEventListener("click", async () => {
    try {
      await api("/admin/api/access-logs", { method: "DELETE" });
      await loadAccessLogs();
      showToast("アクセスログをクリアしました");
    } catch (err) {
      showToast(`クリア失敗: ${err.message}`);
    }
  });

  // --- SSE ---
  function connectSSE() {
    const es = new EventSource("/admin/api/events");
    es.onmessage = (ev) => {
      try {
        const msg = JSON.parse(ev.data);
        if (msg.type === "player_state") {
          renderPlayer(msg.payload);
        } else if (msg.type === "job_created" || msg.type === "job_updated" || msg.type === "job_deleted" || msg.type === "history_pruned") {
          scheduleLoadHistory();
        } else if (msg.type === "settings_updated") {
          state.settings = msg.payload;
          $("toggle-autoplay").checked = Boolean(msg.payload.auto_play);
          if (state.embedded) renderEmbeddedStatus(state.embedded);
        } else if (msg.type === "embedded_status") {
          const prevState = state.embedded?.state;
          renderEmbeddedStatus(msg.payload);
          if (prevState !== msg.payload?.state) {
            checkIrodoriHealth();
          }
        } else if (msg.type === "embedded_pull") {
          if (state.embedded) state.embedded.pull = msg.payload;
          renderPullProgress(msg.payload);
        } else if (msg.type === "embedded_log") {
          appendEmbeddedLog(msg.payload);
        } else if (msg.type === "ngrok_status") {
          renderNgrokStatus(msg.payload);
        } else if (msg.type === "relay_status") {
          renderRelayStatus(msg.payload);
        } else if (msg.type === "access_log" || msg.type === "access_logs_cleared") {
          scheduleLoadAccessLogs();
        }
      } catch {}
    };
    es.onerror = () => {
      es.close();
      setTimeout(connectSSE, 3000);
    };
  }

  // --- Boot ---
  async function init() {
    await Promise.all([loadInfo(), loadSettings(), loadNgrokStatus(), loadRelayStatus(), loadHistory(), loadEmbeddedStatus(), loadEmbeddedLogs(), loadE2EEKeys(), loadAccessLogs()]);
    renderPlayer(await api("/admin/api/player"));
    checkIrodoriHealth();
    connectSSE();
  }

  init();
})();
