(() => {
  const state = {
    publicAddr: "",
    player: null,
    settings: null,
    jobs: [],
  };

  const $ = (id) => document.getElementById(id);

  function showToast(msg) {
    const el = $("toast");
    el.textContent = msg;
    el.classList.remove("hidden");
    clearTimeout(showToast._t);
    showToast._t = setTimeout(() => el.classList.add("hidden"), 2600);
  }

  async function api(path, opts = {}) {
    const res = await fetch(path, {
      ...opts,
      headers: {
        "Content-Type": "application/json",
        "X-Requested-With": "tts-adapter",
        ...(opts.headers || {}),
      },
    });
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
      if (btn.dataset.tab === "keys") loadKeys();
      if (btn.dataset.tab === "settings") loadSettings();
    });
  });

  // --- Server info & irodori health ---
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
    pill.className = "status-pill status-unknown";
    txt.textContent = "irodori-cpu 確認中...";

    try {
      const qs = customUrl ? `?base_url=${encodeURIComponent(customUrl)}` : "";
      const res = await api(`/admin/api/irodori/health${qs}`);
      if (res.reachable) {
        pill.className = "status-pill status-ok";
        txt.textContent = `irodori-cpu 接続OK (${res.latency_ms}ms)`;
      } else {
        pill.className = "status-pill status-err";
        txt.textContent = "irodori-cpu 未接続";
      }
      return res;
    } catch (e) {
      pill.className = "status-pill status-err";
      txt.textContent = "irodori-cpu 確認エラー";
      return { reachable: false, detail: e.message };
    }
  }

  $("irodori-status-btn").addEventListener("click", () => checkIrodoriHealth());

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
    if (seq !== historySeq) return; // Ignore stale response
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

  // Reconcile job cards in-place so active <audio> playback in the browser is not interrupted by SSE updates.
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
    // Remove empty placeholder if present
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
      $("created-key-curl").textContent =
`curl -X POST http://${displayHost}/api/v1/speak \\
  -H "Authorization: Bearer ${created.plain_key}" \\
  -H "Content-Type: application/json" \\
  -d '{"text":"こんにちは、テストです。"}'`;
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

  // --- Settings ---
  async function loadSettings() {
    const cfg = await api("/admin/api/settings");
    state.settings = cfg;
    $("set-irodori-url").value = cfg.irodori_base_url || "";
    $("set-default-model").value = cfg.default_model || "";
    $("set-default-voice").value = cfg.default_voice || "";
    $("set-max-history").value = String(cfg.max_history ?? 500);
    $("toggle-autoplay").checked = Boolean(cfg.auto_play);
  }

  $("settings-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const next = {
      ...(state.settings || {}),
      irodori_base_url: $("set-irodori-url").value.trim(),
      default_model: $("set-default-model").value.trim(),
      default_voice: $("set-default-voice").value.trim(),
      max_history: Number($("set-max-history").value) || 0,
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
    await Promise.all([loadInfo(), loadSettings(), loadHistory()]);
    renderPlayer(await api("/admin/api/player"));
    checkIrodoriHealth();
    connectSSE();
  }

  init();
})();
