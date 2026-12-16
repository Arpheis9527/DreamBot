const $ = (id) => document.getElementById(id);

// DramaChain 影帝评选的系统根节点：新号先绑它即可直接参选；
// 想拿“星探/经纪”返佣时，再改成自己已激活的星探地址。
const GENESIS_SCOUT = "0x6C706641F90c543EeC38bD5a1A9978c841518d5e";

let appToastTimer = 0;
function appToast(message) {
  const el = document.getElementById("appToast");
  if (!el) return;
  el.textContent = String(message || "");
  el.hidden = false;
  clearTimeout(appToastTimer);
  appToastTimer = setTimeout(() => { el.hidden = true; }, 6000);
}
window.alert = (message) => appToast(message);

function appConfirm(message) {
  return new Promise((resolve) => {
    const modal = document.getElementById("appModal");
    const text = document.getElementById("appModalText");
    const yes = document.getElementById("appModalYes");
    const no = document.getElementById("appModalNo");
    if (!modal || !text || !yes || !no) {
      resolve(window.confirm ? window.confirm(message) : false);
      return;
    }
    text.textContent = String(message || "");
    modal.hidden = false;
    yes.disabled = false;
    no.disabled = false;
    const done = (v) => {
      modal.hidden = true;
      yes.onclick = null;
      no.onclick = null;
      modal.onclick = null;
      document.removeEventListener("keydown", onKey);
      resolve(v);
    };
    const onKey = (ev) => {
      if (ev.key === "Escape") {
        ev.preventDefault();
        done(false);
      }
    };
    yes.onclick = () => done(true);
    no.onclick = () => done(false);
    modal.onclick = (ev) => { if (ev.target === modal) done(false); };
    document.addEventListener("keydown", onKey);
    yes.focus();
  });
}

// 兜底：任何脚本异常都把“操作中”状态和按钮恢复，避免整页按钮像卡死一样点不动。
window.addEventListener("error", () => {
  try {
    acting = false;
    document.querySelectorAll("button").forEach((b) => {
      b.disabled = false;
      if (b.textContent === "…") b.textContent = "确定";
    });
  } catch (_) {}
});
window.addEventListener("unhandledrejection", () => {
  try {
    acting = false;
    document.querySelectorAll("button").forEach((b) => {
      b.disabled = false;
    });
  } catch (_) {}
});

// 令牌优先从 URL 取；页面刷新后 URL 里没有 t，就从 sessionStorage 恢复，避免 F5 后整个界面失联
const qsToken = new URLSearchParams(location.search).get("t") || "";
const TOKEN = qsToken || sessionStorage.getItem("dreambot_token") || "";
if (qsToken) sessionStorage.setItem("dreambot_token", qsToken);
const INITIAL_TAB = new URLSearchParams(location.search).get("tab");
if (qsToken && window.history.replaceState) {
  window.history.replaceState(null, "", location.pathname + (INITIAL_TAB ? "?tab=" + INITIAL_TAB : ""));
}

function wipeSecrets() {
  for (const id of ["pw", "derivePassword", "deletePassword"]) {
    const el = $(id);
    if (el) el.value = "";
  }
}

async function api(path, body) {
  const r = await fetch(path, {
    method: body === undefined ? "GET" : "POST",
    headers: { "Content-Type": "application/json", "X-Token": TOKEN },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const j = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(j.error || `HTTP ${r.status}`);
  return j;
}

const short = (a) => (a ? `${a.slice(0, 6)}…${a.slice(-4)}` : "未知");
const esc = (t) =>
  String(t ?? "").replace(
    /[&<>"]/g,
    (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c],
  );

let pointerTarget = null;
const renderedHTML = new WeakMap();
const deferredHTML = new Map();
let selectionFrame = 0;
let copyNoticeTimer = 0;

function preserveText(el) {
  if (pointerTarget && el.contains(pointerTarget)) return true;
  const selected = window.getSelection();
  if (!selected || selected.isCollapsed) return false;
  for (let i = 0; i < selected.rangeCount; i++) {
    if (selected.getRangeAt(i).intersectsNode(el)) return true;
  }
  return false;
}

function labelTable(table) {
  if (!table) return;
  const heads = [...table.querySelectorAll("thead th")].map((th) => th.textContent.trim());
  table.querySelectorAll("tbody tr").forEach((tr) => {
    if (tr.classList.contains("group-heading")) return;
    [...tr.children].forEach((td, i) => {
      if (!td.dataset.label && heads[i]) td.dataset.label = heads[i];
    });
  });
}

function setHTML(id, html) {
  const el = $(id);
  if (renderedHTML.get(el) === html) { deferredHTML.delete(id); return true; }
  if (preserveText(el)) { deferredHTML.set(id, html); return false; }
  deferredHTML.delete(id);
  el.innerHTML = html;
  renderedHTML.set(el, html);
  return true;
}

function addressHTML(address, compact = false) {
  if (!/^0x[0-9a-f]{40}$/i.test(address || "")) return esc(address || "··");
  return `<span class="address-copy"><span class="ad address-text" title="${esc(address)}">${esc(compact ? short(address) : address)}</span><button type="button" class="copy-address" data-copy-address="${esc(address)}" aria-label="复制完整地址 ${esc(address)}" title="复制完整地址"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false"><rect x="8" y="8" width="12" height="12" rx="2"/><path d="M16 8V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h2"/></svg></button></span>`;
}

async function copyAddress(address) {
  try {
    if (!navigator.clipboard?.writeText) throw new Error("clipboard unavailable");
    await navigator.clipboard.writeText(address);
  } catch {
    const active = document.activeElement;
    const selected = window.getSelection();
    const ranges = selected ? Array.from({ length: selected.rangeCount }, (_, i) => selected.getRangeAt(i).cloneRange()) : [];
    const input = document.createElement("textarea");
    input.value = address;
    input.readOnly = true;
    input.className = "clipboard-buffer";
    document.body.append(input);
    let copied = false;
    try {
      input.select();
      copied = document.execCommand("copy");
    } finally {
      input.remove();
      active?.focus({ preventScroll: true });
      if (selected) {
        selected.removeAllRanges();
        ranges.forEach((range) => selected.addRange(range));
      }
    }
    if (!copied) throw new Error("copy failed");
  }
}

function copyNotice(message) {
  clearTimeout(copyNoticeTimer);
  const notice = $("copyNotice");
  notice.textContent = message;
  notice.hidden = false;
  copyNoticeTimer = setTimeout(() => { notice.hidden = true; }, 2500);
}

function resumeRendering() {
  if (selectionFrame) return;
  selectionFrame = requestAnimationFrame(() => {
    selectionFrame = 0;
    render();
    for (const [id, html] of deferredHTML) setHTML(id, html);
  });
}

function put(id, text, cls) {
  const el = $(id);
  if (!el) return;
  const t = String(text ?? "··");
  if (cls !== undefined) el.className = cls;
  if (el.textContent !== t && !preserveText(el)) el.textContent = t;
}

let V = null;
let acting = false;
let helpInitialized = false;
let sourceSignature = "";
let logPaused = false;
let logSignature = "";
function renderLog() {
  put(
    "consoleStatus",
    logPaused
      ? "显示已暂停 · 程序继续运行"
      : V?.busy ||
          (V?.batch?.running
            ? "批量任务执行中"
            : V?.locked
              ? "密钥已锁定 · 等待解锁"
              : "就绪 · 等待操作"),
  );
  if (logPaused) return;
  const lines = [...(V?.log || [])].reverse();
  const signature = JSON.stringify(lines);
  if (signature === logSignature) return;
  const log = $("log"),
    top = log.scrollTop;
  const html = lines.length
    ? lines
        .map(
          (l) =>
            `<div class="log-line"><time>${esc(l.at)}</time><span class="${["ok", "bad", "warn", "dim"].includes(l.kind) ? l.kind : ""}">${esc(l.text)}</span></div>`,
        )
        .join("")
    : '<div class="log-empty">等待执行记录。启动任务后，结果会显示在这里。</div>';
  if (!setHTML("log", html)) return;
  logSignature = signature;
  put("logCount", `${lines.length} 条记录 · 最近 200 条`);
  log.scrollTop = $("logFollow").checked ? log.scrollHeight : top;
}
const setupPicked = new Set();
let setupChampFilter = "all"; // all | win | lose
let champCounts = {};
let champStats = { ready: false, enabled: false, phase: "", qualified: 0, raw: 0, target: 24 };
let champCountsSig = "";
let champCountsLoading = false;
let selectionAnchor = null;
let selectionDrag = null;
let suppressPickClick = false;
let mentors = {};
let mentorSignature = "";
let mentorsLoading = false;

function orderedSeats() {
  return [...(V?.seats || [])].sort(
    (a, b) =>
      (b.kind === "master") - (a.kind === "master") || a.index - b.index,
  );
}
function accountGroups() {
  let index = 0;
  const groups = new Map();
  const plays = $("cbMasterPlays").checked;
  for (const seat of orderedSeats()) {
    const group = seat.kind === "master" && !plays ? "master" : String(Math.floor(index++ / 24) + 1);
    groups.set(seat.address.toLowerCase(), group);
  }
  return groups;
}
function groupHeading(address, previous, scope, columns) {
  const groups = accountGroups(), group = groups.get(address.toLowerCase()) || "other";
  if (previous && groups.get(previous.toLowerCase()) === group) return "";
  const count = [...groups.values()].filter((g) => g === group).length;
  const name = group === "master" ? "主号 · 不参加比赛" : group === "other" ? "其他名册账号" : `第 ${group} 组 · ${count}/24 个账号`;
  const disabled = acting || V?.busy || V?.batch?.running || V?.locked ? " disabled" : "";
  return `<tr class="group-heading"><td colspan="${columns}"><strong>${esc(name)}</strong><span><button class="mini" data-group="${group}" data-scope="${scope}" data-select="yes"${disabled}>选本组</button> <button class="mini" data-group="${group}" data-scope="${scope}" data-select="no"${disabled}>取消本组</button></span></td></tr>`;
}
function selectAccountGroup(button) {
  if (acting || V?.busy || V?.batch?.running || V?.locked) return;
  const groups = accountGroups(), setup = button.dataset.scope === "setup";
  if (!setup && allSelected) { selectableRows().forEach((r) => picked.add(r.who.toLowerCase())); allSelected = false; }
  const chosen = setup ? setupPicked : picked;
  const available = setup ? orderedSeats().map((s) => s.address) : rosterRows().map((r) => r.who);
  for (const address of available) {
    const low = address.toLowerCase();
    if ((groups.get(low) || "other") !== button.dataset.group) continue;
    if (button.dataset.select === "yes") chosen.add(low); else chosen.delete(low);
  }
  render();
  if (!setup) savePreferences().catch(() => {});
}

function selectedSetupAddresses(includeMaster = true, all = false) {
  return orderedSeats()
    .filter((s) => (all || setupPicked.has(s.address.toLowerCase())) && (includeMaster || s.kind !== "master"))
    .map((s) => s.address);
}
function directMode() {
  return ($("playMode") && $("playMode").value) === "direct";
}
function sequentialMode() {
  return ($("playMode") && $("playMode").value) === "sequential";
}

let seqAbort = false;

function sleep(ms) {
  return new Promise((r) => setTimeout(r, ms));
}

async function seqRow(addr) {
  V = await api("/api/state");
  return (V.rows || []).find((r) => r.who.toLowerCase() === addr.toLowerCase()) || null;
}

async function showTopup(addr, needFlns, needDai, label) {
  const modal = $("topupModal");
  if (!modal) return false;
  $("topupText").textContent =
    label + "\n\n还差：" +
    (needFlns > 0 ? needFlns.toFixed(2) + " DLGNS  " : "") +
    (needDai > 0 ? needDai.toFixed(4) + " DAI" : "");
  $("topupAddr").textContent = addr;
  $("topupQr").removeAttribute("src");
  modal.hidden = false;
  try {
    const r = await api("/api/qr", { text: addr, size: 320 });
    $("topupQr").src = r.png;
  } catch (e) {}
  return await new Promise((resolve) => {
    const stop = $("topupStop"), ok = $("topupOk");
    const done = (v) => {
      modal.hidden = true;
      stop.onclick = null;
      ok.onclick = null;
      resolve(v);
    };
    stop.onclick = () => { seqAbort = true; done(false); };
    ok.onclick = () => done(true);
  });
}

async function ensureSeqFunded(addr, label) {
  for (let i = 0; i < 30 && !seqAbort; i++) {
    const row = await seqRow(addr);
    const flns = Number((row && (row.wallet ?? row.balance)) || 0);
    const dai = Number((row && (row.gasBalance ?? row.gas)) || 0);
    if (flns >= 100 - 0.0001 && dai >= 0.02) return true;
    const ok = await showTopup(addr, Math.max(0, 100 - flns), Math.max(0, 0.02 - dai), label);
    if (!ok) return false;
    await sleep(1500);
  }
  return false;
}

async function runSequential(who, rounds) {
  seqAbort = false;
  const btn = $("btnOneStart");
  acting = true;
  btn.disabled = true;
  try {
    await refreshState();
    if (!V.contract) {
      const saved = ((V.settings && V.settings.contract) || "").trim();
      if (saved) {
        setQuick("顺次代打：载入合约读取场次…");
        await api("/api/attach", { address: saved });
        await refreshState();
      }
    }
    if (!V.contract) {
      alert("顺次代打需要先载入当前组的合约来读取每号场次；请到设置页载入合约后再试。");
      return;
    }
    const seats = (V.seats || []).map((x) => x.address);
    if (Number((V.overview || {}).total || 0) < seats.length) {
      setQuick("顺次代打：补齐名册…");
      await api("/api/roster/add", { addresses: seats });
      await refreshState();
    }
  } catch (e) {
    alert("顺次代打准备失败：" + (e.message || e));
    return;
  }
  const total = who.length * rounds;
  let doneTotal = 0;
  try {
    for (let i = 0; i < who.length && !seqAbort; i++) {
      const addr = who[i];
      const next = who[i + 1] || V.master || "";
      setQuick(`顺次代打 ${i + 1}/${who.length}：检查 ${short(addr)} 余额…`);
      if (!await ensureSeqFunded(addr, `第 ${i + 1} 个号 ${short(addr)}`)) break;
      while (!seqAbort) {
        const row = await seqRow(addr);
        const matches = Number((row && row.matchesToday) || 0);
        if (matches >= rounds) break;
        setQuick(`顺次代打 ${i + 1}/${who.length} · 本号 ${matches}/${rounds} 场`);
        let fail = "";
        for (let attempt = 1; attempt <= 3 && !seqAbort; attempt++) {
          try {
            const r = await api("/api/direct/play", { addresses: [addr] });
            if (r.failed) {
              fail = (r.errors && r.errors[0] && r.errors[0].error) || "入场失败";
            } else {
              fail = "";
              break;
            }
          } catch (e) {
            fail = e.message || String(e);
          }
          if (/余额|balance|insufficient|gas|fund/i.test(fail)) {
            if (!await ensureSeqFunded(addr, `第 ${i + 1} 个号 ${short(addr)}`)) break;
          } else {
            await sleep(4000);
          }
        }
        if (seqAbort) break;
        if (fail) {
          setQuick("顺次代打暂停：" + fail);
          alert(`第 ${i + 1} 个号入场失败：${fail}`);
          break;
        }
        let waited = 0;
        let advanced = false;
        while (waited < 25 * 60 * 1000 && !seqAbort) {
          await sleep(15000);
          waited += 15000;
          const rr = await seqRow(addr);
          if (Number((rr && rr.matchesToday) || 0) > matches) {
            advanced = true;
            break;
          }
        }
        if (!advanced && !seqAbort) {
          setQuick("这场等太久，重新尝试入场…");
          continue;
        }
        doneTotal++;
        const pct = Math.min(100, Math.round((doneTotal / Math.max(1, total)) * 100));
        if ($("runBar")) $("runBar").hidden = false;
        if ($("barFill")) $("barFill").style.width = pct + "%";
        if ($("barText")) $("barText").textContent = `顺次代打 ${i + 1}/${who.length} 个号 · 已完成 ${doneTotal}/${total} 场`;
      }
      if (seqAbort) break;
      setQuick(`第 ${i + 1} 个号已打满，领取全部收益并转给下一个号…`);
      try {
        await api("/api/direct/harvest", { addresses: [addr], to: next, withGas: true });
      } catch (e) {
        alert("领取/转移失败：" + (e.message || e));
      }
      await refreshState();
    }
    setQuick(seqAbort ? "顺次代打已停止" : "顺次代打完成");
  } catch (e) {
    setQuick("顺次代打出错：" + (e.message || e));
    alert("顺次代打出错：" + (e.message || e));
  } finally {
    acting = false;
    btn.disabled = false;
    await refreshState().catch(() => {});
    render();
  }
}

function rosterRows() {
  const seats = orderedSeats();
  const order = new Map(seats.map((s, i) => [s.address.toLowerCase(), i]));
  const labels = new Map(seats.map((s) => [s.address.toLowerCase(), s.label]));
  const master = (V?.master || "").toLowerCase();
  return [...(V?.rows || [])]
    .filter((r) => order.has(r.who.toLowerCase()))
    .sort((a, b) => {
      const x = a.who.toLowerCase(),
        y = b.who.toLowerCase();
      return (
        (y === master) - (x === master) ||
        (order.get(x) ?? Infinity) - (order.get(y) ?? Infinity) ||
        x.localeCompare(y)
      );
    })
    .map((r) => ({ ...r, label: labels.get(r.who.toLowerCase()) ?? r.label }));
}
function paintSelection() {
  document.querySelectorAll("#rows input.ck").forEach((ck) => {
    ck.checked = isPicked(ck.dataset.a);
    ck.closest("tr").classList.toggle("on", ck.checked);
  });
  updatePickInfo();
}
function selectInterval(start, end, checked, base) {
  const rows = selectableRows();
  const a = rows.findIndex((r) => r.who.toLowerCase() === start);
  const b = rows.findIndex((r) => r.who.toLowerCase() === end);
  if (a < 0 || b < 0) return;
  allSelected = false;
  picked.clear();
  base.forEach((a) => picked.add(a));
  rows.slice(Math.min(a, b), Math.max(a, b) + 1).forEach((r) => {
    if (checked) picked.add(r.who.toLowerCase());
    else picked.delete(r.who.toLowerCase());
  });
  paintSelection();
}
async function loadMentors(force = false) {
  if (!V || V.locked || tab !== "setup" || mentorsLoading) return;
  const signature = JSON.stringify(orderedSeats().map((s) => s.address));
  if (!force && signature === mentorSignature) return;
  mentorsLoading = true;
  mentorSignature = signature;
  try {
    mentors = await api("/api/mentors");
    mentorSignature = signature;
  } catch (e) {
    if (force) alert(e.message);
  } finally {
    mentorsLoading = false;
    render();
  }
}
function mentorText(address) {
  const a = mentors[address.toLowerCase()];
  if (!a) return mentorsLoading ? "读取中…" : "未读取 / 读取失败";
  if (/^0x0{40}$/i.test(a)) return "尚未绑定星探";
  const seat = (V?.seats || []).find(
    (s) => s.address.toLowerCase() === a.toLowerCase(),
  );
  return `${seat ? esc(seat.label) + "<br>" : ""}${addressHTML(a)}`;
}

const picked = new Set();
let allSelected = true;
let preferencesLoaded = false;
let forceAllOnce = false;
let savingPreferences = Promise.resolve();
function hydratePreferences() {
  if (preferencesLoaded || !V?.settings) return;
  preferencesLoaded = true;
  const p = V.settings;
  if (forceAllOnce) {
    forceAllOnce = false;
    allSelected = true;
    picked.clear();
  } else {
    allSelected = p.all;
    (p.selected || []).forEach((a) => picked.add(a.toLowerCase()));
  }
  $("cbMasterPlays").checked = p.masterPlays;
  if ($("cbPaused")) $("cbPaused").checked = !!p.paused;
  if ($("cbAutoBind")) $("cbAutoBind").checked = !!p.autoBindToMaster;
  if ($("cbChampionRotate")) $("cbChampionRotate").checked = !!p.championRotate;
  if ($("cbSkipSimulation")) $("cbSkipSimulation").checked = !!p.skipSimulation;
  if ($("inChampionTarget")) $("inChampionTarget").value = p.championTarget || 24;
  if ($("inChampionKeep")) $("inChampionKeep").value = p.championKeepAlive ?? 10;
  $("entryMode").value = p.entryMode || "flexible";
  if ($("playMode")) $("playMode").value = localStorage.getItem("dreambot_play_mode") || "contract";
  [...$("segRounds").children].forEach((b) =>
    b.classList.toggle("on", Number(b.dataset.v) === p.rounds),
  );
  if (p.contract && !$("inContract").value) $("inContract").value = p.contract;
}
function savePreferences() {
  const prefs = {
    masterPlays: $("cbMasterPlays").checked,
    paused: $("cbPaused") ? $("cbPaused").checked : false,
    autoBindToMaster: $("cbAutoBind") ? $("cbAutoBind").checked : false,
    entryMode: $("entryMode").value,
    rounds: Number($("segRounds").querySelector("button.on")?.dataset.v || 12),
    all: allSelected,
    selected: [...picked],
    championRotate: $("cbChampionRotate") ? $("cbChampionRotate").checked : false,
    skipSimulation: $("cbSkipSimulation") ? $("cbSkipSimulation").checked : false,
    championTarget: $("inChampionTarget")
      ? Number($("inChampionTarget").value || 24)
      : 24,
    championKeepAlive: $("inChampionKeep")
      ? Number($("inChampionKeep").value || 1)
      : 1,
  };
  put("settingsStatus", "正在保存…");
  savingPreferences = savingPreferences
    .catch(() => {})
    .then(async () => {
      const state = await api("/api/settings", prefs);
      if (V) V.settings = state.settings;
      put("settingsStatus", "已保存，下次启动自动恢复");
    })
    .catch((e) => {
      put("settingsStatus", "保存失败：" + e.message);
      throw e;
    });
  return savingPreferences;
}
function isPicked(a) {
  return allSelected || picked.has(a.toLowerCase());
}
function championFilterRows(rows) {
  const st = (V && V.settings) || {};
  if (!st.championRotate) return { rows, excluded: 0, phase: "" };
  const target = champStats.ready ? champStats.target : Number(st.championTarget || 24);
  const won = (r) => Number(r.championships || 0) > 0;
  let phase;
  if (champStats.ready && champStats.enabled) {
    // 以服务端“绑定主号”的口径为准，避免用旧的列表行数误判。
    phase = champStats.phase === "winners" ? "winners" : "accumulate";
  } else {
    const winnerCount = rows.filter(won).length;
    phase = winnerCount >= target ? "winners" : "accumulate";
  }
  const master = ((V && V.master) || "").toLowerCase();
  const out = rows.filter((r) => {
    // 达标后也全部参与：让组内每个号尽量补满 12 场（席位上限由程序处理）。
    return true;
  });
  return { rows: out, excluded: rows.length - out.length, phase };
}

function actionSelection(play = false) {
  let rows = rosterRows().filter((r) => isPicked(r.who));
  if (play && !$("cbMasterPlays").checked)
    rows = rows.filter(
      (r) => r.who.toLowerCase() !== (V.master || "").toLowerCase(),
    );
  if (play) rows = championFilterRows(rows).rows;
  return rows.map((r) => r.who);
}

let tab = INITIAL_TAB === "setup" || INITIAL_TAB === "play" || INITIAL_TAB === "server"
  ? INITIAL_TAB
  : (localStorage.getItem("squad.tab") || "play");

async function act(btn, path, body, confirmText) {
  if (acting) return;
  if (confirmText && !await appConfirm(confirmText)) return;
  acting = true;
  const old = btn?.textContent;
  if (btn) {
    btn.disabled = true;
    if (old) btn.textContent = "…";
  }
  try {
    V = await api(path, body ?? {});
    if (
      [
        "/api/prepare",
        "/api/vault/reload",
        "/api/unlock",
        "/api/lock",
      ].includes(path)
    ) {
      mentorSignature = "";
      mentors = {};
    }
    render();
  } catch (e) {
    alert(e.message);
  } finally {
    acting = false;
    if (btn) {
      btn.disabled = false;
      if (old) btn.textContent = old;
    }
    render();
  }
}

function showTab(which) {
  tab = which;
  localStorage.setItem("squad.tab", which);
  $("tab-play").hidden = which !== "play";
  $("tab-setup").hidden = which !== "setup";
  if ($("tab-server")) $("tab-server").hidden = which !== "server";
  if (which === "server") {
    const f = $("serverFrame");
    if (f && !f.dataset.loaded) {
      f.dataset.loaded = "1";
      f.src = "/server-panel.html?t=" + encodeURIComponent(TOKEN);
    }
  }
  if (which === "setup") { loadMentors(); ensureChampCounts().catch(() => {}); }
  document
    .querySelectorAll(".tab")
    .forEach((b) => b.classList.toggle("on", b.dataset.tab === which));
}

function mandateAccount(address) {
  return V.mandates?.accounts?.[address?.toLowerCase()];
}

function mandateCell(address, field = "available") {
  const count = mandateAccount(address)?.[field];
  if (count != null) return esc(count);
  const reason = V.mandateError || V.balanceError;
  return reason ? `<span title="${esc(reason)}">查询失败</span>` : "待查询";
}

function canGatherMandate(address, filter) {
  const who = address.toLowerCase();
  const account = mandateAccount(who);
  if (!V.delegations?.[who] || !account) return false;
  const mint = account.available > 0;
  const held = who !== V.master?.toLowerCase() && account.held > 0;
  return filter === "mint" ? mint : filter === "held" ? held : mint || held;
}


// 账号地址 -> 累计中奖次数：链上接口为准，列表行覆盖为最新。
function champCountMap() {
  const m = new Map();
  for (const [a, n] of Object.entries(champCounts || {})) {
    const v = Number(n);
    if (Number.isFinite(v)) m.set(a.toLowerCase(), v);
  }
  for (const r of V?.rows || []) {
    if (!r || !r.who || r.championships == null) continue;
    const n = Number(r.championships);
    if (Number.isFinite(n)) m.set(r.who.toLowerCase(), n);
  }
  return m;
}

// 从链上读取本组所有账号的中奖次数（不依赖合约/名册）。
async function ensureChampCounts(force = false) {
  if (V?.locked) return;
  const sig = orderedSeats().map((s) => s.address.toLowerCase()).join(",");
  if (!force && sig === champCountsSig && Object.keys(champCounts).length) return;
  if (champCountsLoading) return;
  champCountsLoading = true;
  try {
    const r = await api("/api/champions");
    champCounts = r.counts || {};
    champStats = {
      ready: true,
      enabled: !!r.enabled,
      phase: r.phase || "",
      qualified: Number(r.qualified || 0),
      raw: Number(r.raw || 0),
      target: Number(r.target || 24),
    };
    champCountsSig = sig;
    render();
  } catch (e) {
    if (force) alert("读取中奖次数失败：" + (e.message || e));
  } finally {
    champCountsLoading = false;
  }
}

function selectableRows(rows = rosterRows()) {
  const roster = new Set(rows.map((r) => r.who.toLowerCase()));
  const extra = orderedSeats()
    .filter((s) => !roster.has(s.address.toLowerCase()) && canGatherMandate(s.address))
    .map((s) => ({who: s.address, label: s.label, nftOnly: true}));
  return rows.concat(extra);
}

function renderMandates() {
  // DreamBot 目标链没有盟主令/福泽：这一整块永远不显示。
  $("mandatePanel").hidden = true;
  const account = mandateAccount(V.master);
  const rewards = V.mandates?.rewards?.period ? V.mandates.rewards : null;
  const unavailable = acting || V.locked || !!V.busy || !!V.batch?.running;
  put("mandateHeld", account?.held ?? "··");
  put("mandateAvailable", account?.available ?? "··");
  put("mandateAmount", rewards ? rewards.amount + " DLGNS" : "··");
  put("todayWins", V.todayWins ?? (V.todayError ? "查询失败" : "··"));
  $("todayWins").title = V.todayError || "当前累计影帝次数减去北京时间零点前的累计次数";
  const note = V.balanceError || V.mandateError || (account?.awaitingClaim ? `主号有 ${account.awaitingClaim} 笔影帝片酬已满 100 天，领完片酬后可 Mint。` : "");
  $("mandateSchedule").hidden = !note;
  put("mandateSchedule", note);
  const end = rewards && new Date((rewards.deadline - 1) * 1000).toLocaleString("zh-CN", {timeZone: "Asia/Singapore", hourCycle: "h23"});
  put("rewardSchedule", rewards ? `第 ${rewards.period} 期 · 主号当前有 ${rewards.count} 枚可领奖 · 新加坡时间 ${end} 截止` : V.mandates?.rewardError ? "影帝分红查询失败：" + V.mandates.rewardError : "");
  $("btnRefresh").disabled = unavailable;
  $("btnStopMandates").hidden = !V.batch?.running || !["铸造并归集影帝称号", "主号领取影帝分红"].includes(V.busy);
  $("btnClaimMandates").disabled = unavailable || !V.config || !!V.balanceError || !rewards?.count;
}

function render() {
  if (!V) return;
  if (V.locked && V.hasVault) { setLockMode(true); return; }
  if (!V || selectionDrag) return;
  const locked = V.locked;
  renderMandates();
  put("balanceStatus", V.balanceError
    ? `余额刷新失败，当前显示上次快照（${V.balancesUpdated || "尚无成功记录"}），请勿当作实时余额`
    : V.balancesUpdated ? `余额与入场状态 ${V.balancesUpdated}${V.detailsUpdated ? " · 影帝次数查询 " + V.detailsUpdated + (V.championshipsError ? "（查询失败）" : "") : ""}` : "等待读取链上余额", V.balanceError ? "bad" : "dim");
  hydratePreferences();

  // 顶部标签用固定占位，避免忙闲切换时整排 chip 左右跳
  put("net", V.net || "··", "chip " + (V.net ? "ok" : ""));
  put(
    "lockState",
    locked ? "锁定" : "已解锁",
    "chip " + (locked ? "no" : "ok"),
  );
  put("block", V.block ? V.block.toLocaleString("en-US") : "··", "chip");
  put("busy", V.busy || "空闲", "chip " + (V.busy ? "warn" : ""));
  $("busy").hidden = false;

  $("secUnlock").hidden = !(locked && V.hasVault);
  put("vaultPath", V.vaultPath);
  put("systemIdentity", `${V.systemName || "本地系统"} · 主号 ${short(V.master)}`);
  $("systemIdentity").title = V.dataDir || V.vaultPath || "";
  $("pendingBox").hidden = !(V.pending || V.pendingError);
  put("pendingText", V.pendingError || V.pending?.hash || "");
  if ($("btnCancelRedeploy")) {
    $("btnCancelRedeploy").hidden = !(V.pending && V.pending.create);
  }
  if ($("championStatus")) {
    let txt = "冠军轮换：未开启";
    if (V.settings && V.settings.championRotate) {
      const c = V.champion;
      if (!c) txt = "冠军轮换：等待读取链上中奖状态…";
      else if (c.phase === "winners") {
        txt = `冠军轮换：已凑齐 ${c.winners}/${c.target} 个（绑定主号，含主号），停止轮换；只打 ${c.target} 个中奖号（已退休 ${c.rotated} 个）`;
      } else {
        txt = `冠军轮换：收集中 绑定主号 ${c.winners}/${c.target}（含绑错共 ${c.winnersAll ?? c.winners} 个，绑错的不计入目标；已退休 ${c.rotated} 个）`;
      }
    }
    $("championStatus").textContent = txt;
  }
  for (const id of [
    "macStart",
    "windowsStart",
    "macMaster",
    "windowsMaster",
    "macMember",
    "windowsMember",
    "macVault",
    "windowsVault",
  ])
    put(id, V.importCommands?.[id]);
  put("cmdMaster", V.importCommands?.master || "dreambot -add master");
  put("cmdMember", V.importCommands?.member || "dreambot -add member");
  if (!helpInitialized) {
    const importHelpEl = $("importHelp");
    if (importHelpEl) importHelpEl.open = !V.hasVault;
    helpInitialized = true;
  }
  renderSources();
  $("setupBody").hidden = locked;
  if ($("secPrep")) $("secPrep").hidden = !V.contract;
  $("deployBox").hidden = false;

  renderLog();

  // 合约地址跟随当前账号组：切换组后清空旧的，连上新合约后自动填新地址
  if (!locked && $("appVersion")) $("appVersion").textContent = V.version || "—";
  if (!locked && $("inContract") && V.contract !== lastContract) {
    lastContract = V.contract || "";
    $("inContract").value = V.contract || "";
  }
  // 星探输入框保持空白：留空 = 部署时直接用当前组主号（团队业绩进主号）。
  // 千万不要在这里自动填 GENESIS，否则用户会以为默认就是 GENESIS、绑错还难发现。
  if (!locked && $("inShifu")) {
    const el = $("inShifu");
    if (el.value.trim().toLowerCase() === GENESIS_SCOUT.toLowerCase()) el.value = "";
    el.placeholder = V.master
      ? "留空 = 当前组主号 " + V.master + "（推荐）"
      : "留空 = 当前组主号（推荐）";
  }
  if ($("quickGroupName")) {
    const parts = (V.dataDir || "").split(/[\\/]/).filter(Boolean);
    $("quickGroupName").textContent = parts[parts.length - 1] || "—";
  }
  if ($("lockVer") && V.version) $("lockVer").textContent = V.version;
  if ($("quickPicked")) {
    let n = locked ? 0 : actionSelection(true).length;
    if (!locked && n === 0 && !(V.rows || []).length && (V.seats || []).length) {
      n = V.seats.length;
    }
    $("quickPicked").textContent = `已选 ${n} 个`;
  }
  if ($("btnOneStart")) {
    $("btnOneStart").disabled = locked || !!V.batch?.running || !!V.busy || acting || (!(V.rows || []).length && !(V.seats || []).length);
    $("btnOneHarvest").disabled = locked || !!V.batch?.running || !!V.busy || acting || !(V.rows || []).length;
    if ($("quickGroupSelect")) $("quickGroupSelect").disabled = locked || acting || !!V.busy || !!V.batch?.running;
  }
  const cfg = V.config;
  $("cfgBox").hidden = !cfg;
  if (cfg) {
    setHTML("cfgBox", [["影帝评选", cfg.arena], ["代币", cfg.token], ["星探", cfg.shifu], ["主号", cfg.master], ["委托目标", cfg.impl]]
      .map(([label, address]) => `<div class="config-address"><span>${label}</span>${addressHTML(address)}</div>`).join(""));
  }

  const rows = rosterRows();
  const selectable = selectableRows(rows);
  const seats = orderedSeats();
  const inRoster = new Set(rows.map((r) => r.who.toLowerCase()));
  const delegated = V.delegations || {};
  $("seatWrap").hidden = !seats.length;
  const yes = '<span class="pill ok">是</span>';
  const no = '<span class="pill no">否</span>';
  const available = new Set(seats.map((s) => s.address.toLowerCase()));
  for (const a of setupPicked) if (!available.has(a)) setupPicked.delete(a);
  for (const a of picked) if (!available.has(a)) picked.delete(a);
  put("delegateCount", `已选 ${setupPicked.size} / ${seats.length} 个`);
  if ($("seatSummary")) $("seatSummary").textContent = `账号列表（${seats.length} 个，已选 ${setupPicked.size}）· 点开勾选`;
  const prepBusy = acting || !!V.busy || !!V.batch?.running || locked;
  $("btnDelegate").disabled = prepBusy || !setupPicked.size;
  $("btnRevokeDelegate").disabled = prepBusy || !setupPicked.size;
  $("btnDelegateAll").disabled = prepBusy || !seats.length;
  $("btnRoster").disabled = prepBusy || !selectedSetupAddresses($("cbMasterPlays").checked).length;
  $("btnRosterAll").disabled = prepBusy || !seats.length;
  document.querySelectorAll("#delegateSelection button, #delegateSelection input").forEach((el) => { el.disabled = prepBusy; });
  const champMap = champCountMap();
  const shownSeats = seats.filter((s) => {
    if (setupChampFilter === "all") return true;
    const n = champMap.get(s.address.toLowerCase());
    if (n == null) return false;
    return setupChampFilter === "win" ? n > 0 : n === 0;
  });
  setHTML("seatRows", shownSeats
    .map((s, i) => {
      const isM = s.kind === "master";
      const low = s.address.toLowerCase();
      return groupHeading(s.address, shownSeats[i - 1]?.address, "setup", 6) + `<tr>
      <td><div class="chk account-name"><input type="checkbox" class="delegate-pick" data-a="${esc(s.address)}"${setupPicked.has(low) ? " checked" : ""}${prepBusy ? " disabled" : ""} aria-label="选择账号 ${i + 1}" /><span class="dotmaster${isM ? " on" : ""}" data-a="${esc(s.address)}" title="${isM ? "当前主号" : "点这个圆点设为主号"}" role="button" tabindex="0"></span><span class="nm">${i + 1}. ${esc(s.label)}</span></div>${addressHTML(s.address)}</td>
      <td data-label="身份"><span class="pill ${isM ? "ok" : "dim"}">${isM ? "主号" : "队员"}</span></td>
      <td data-label="在名册">${inRoster.has(low) ? yes : no}</td>
      <td data-label="已委托" title="${esc(V.delegationError || '是否委托到当前合约，与加入名册无关')}">${delegated[low] === true ? yes : delegated[low] === false ? no : `<span class="pill dim">${V.delegationError ? '读取失败' : '待核对'}</span>`}</td>
      <td class="mentor" data-label="链上星探">${mentorText(s.address)}</td>
      <td class="act"><button class="mini seatrename" data-a="${esc(s.address)}"${acting || V.busy || V.batch?.running ? " disabled" : ""}>改名</button> <button class="mini seatrm" data-a="${esc(s.address)}">删</button></td>
    </tr>`;
    })
    .join(""));

  let blocked = "";
  if (locked) blocked = "密钥已锁定 → 去「设置」解锁";
  else if (directMode() || sequentialMode()) blocked = "";
  else if (!V.contract) blocked = "还没有合约：直接点「一键开始」，会自动部署、授权、绑定星探并开打";
  else if (!V.masterReady) blocked = "主号还没授权：点「一键开始」会自动处理";
  else if (!selectable.length)
    blocked = "名册是空的：点「一键开始」会自动加入名册";
  $("playBlocked").hidden = !blocked;
  $("playBlocked").textContent = blocked;
  if ($("batchError")) {
    const reason = (V.batch && !V.batch.running && V.batch.reason) || "";
    $("batchError").hidden = !reason;
    if (reason) put("batchErrorText", "上次中断：" + reason);
  }
  // 按钮始终留在页面上，只禁用并给出原因，避免"功能不见了"的错觉。
  $("playBody").hidden = false;
  if (blocked) {
    // 停止按钮永远可用；一键开始/切换组/新建组始终可点，避免没有合约时无从下手
    document.querySelectorAll("#playBody button:not(#btnStop):not(#btnStopMandates):not(#btnOneStart):not(#btnQuickNewGroup)").forEach((b) => {
      b.disabled = true;
      if (!b.title) b.title = blocked;
    });
    ["btnStop", "btnStopMandates"].forEach((id) => {
      const b = $(id);
      if (b) {
        b.disabled = false;
        b.title = "";
      }
    });
  }

  const bt = V.batch || {};
  $("btnRun").hidden = !!bt.running;
  if ($("btnQuickAuth")) {
    $("btnQuickAuth").hidden = !!bt.running;
    $("btnQuickAuth").disabled = !!blocked || !!bt.running || !!V.busy || acting || !rows.length;
  }
  $("btnReapAll").hidden = !!bt.running;
  $("btnGatherMandates").hidden = !!bt.running;
  $("btnRun").disabled = !!blocked || !!bt.running || !!V.busy || acting || !rows.length;
  $("btnSweepGas").hidden = !!bt.running;
  $("btnFund").disabled = !!blocked || !!bt.running || !!V.busy || acting;
  $("fundAmount").disabled = !!bt.running || !!V.busy || acting;

  const gasSum = rows.reduce(
    (n, r) => n + Number(r.gasBalance || 0),
    0,
  );
  $("btnSweepGas").disabled = !!locked || !!bt.running || !!V.busy || acting;
  $("btnSweepGas").className = gasSum > 0 ? "go pulse" : "";
  $("btnFundGas").hidden = !!bt.running;
  $("btnFundGas").disabled = !!locked || !!bt.running || !!V.busy || acting;
  $("gasAmount").disabled = !!bt.running || !!V.busy || acting;
  $("btnStop").hidden = !bt.running;

  const reapable = rows.reduce((n, r) => n + Number(r.ready || 0), 0);
  $("btnReapAll").className = reapable > 0 ? "go pulse" : "";
  $("btnReapAll").disabled =
    !!locked ||
    !!bt.running ||
    !!V.busy ||
    acting;
  $("runBar").hidden = !bt.running && !bt.harvested && !bt.rounds;
  if ($("quickProgressMeta")) {
    const total = (rows.length || (V.seats || []).length) * 12;
    const done = rows.reduce((n, r) => n + Number(r.matchesToday || 0), 0);
    const bits = [];
    if (bt.running) bits.push(`进行中 ${bt.round}/${bt.rounds || 12} 场`);
    bits.push(`今日 ${done}/${total} 场`);
    if (Number(bt.entered)) bits.push(`已入场 ${bt.entered} 人次`);
    $("quickProgressMeta").textContent = bits.join(" · ");
  }
  ["btnReapAll", "btnSweepGas", "btnFundGas"].forEach((id) => {
    const b = $(id);
    if (b) b.title = "";
  });
  if (bt.running || bt.harvested || bt.rounds) {
    const pct = bt.rounds ? Math.round((bt.round / bt.rounds) * 100) : 0;
    $("barFill").style.width = pct + "%";
    const bits = [];
    if (bt.running) {
      bits.push(
        bt.rounds ? `已完成 ${bt.round}/${bt.rounds} 场 · ${bt.step}` : bt.step,
      );
    } else
      bits.push(bt.reason || (bt.rounds === 1 && bt.round === 1 ? "本次处理完成" : "已结束"));
    if (Number(bt.entered)) bits.push(`已入场 ${bt.entered} 人次`);
    if (Number(bt.skipped)) bits.push(`已在局内跳过 ${bt.skipped} 个`);
    if (Number(bt.harvested)) bits.push(`收集 ${bt.harvested}`);
    put("barText", bits.join("　·　"));
  }

  if (!acting) {
    const running = !!bt.running || !!V.busy;
    for (const id of [
      "btnDeploy",
      "btnAttach",
      "btnLock",
      "btnPrepare",
      "btnReloadVault",
      "btnDeriveSaved",
      "cbMasterPlays",
      "entryMode",
    ])
      $(id).disabled = running;
    document
      .querySelectorAll(
        "#segRounds button, button[data-pick], input.ck, #ckAll, #btnPickRange, #pickFrom, #pickTo",
      )
      .forEach((el) => (el.disabled = running));
    for (const filter of ["mint", "held"]) {
      document.querySelector(`button[data-pick="${filter}"]`).disabled = running || !!V.balanceError || !V.mandates;
    }
  }
  if (blocked) return;

  $("masterStandalone").hidden = $("cbMasterPlays").checked || rows.some((r) => r.who.toLowerCase() === (V.master || "").toLowerCase());
  setHTML("masterStandalone", `主号 · 不参加比赛　${addressHTML(V.master)}　影帝 ${esc(V.masterChampionships ?? (V.championshipsError ? "查询失败" : "未查询"))} 次　DLGNS ${esc(V.overview?.masterBalance || "··")}`);
  const ov = V.overview;
  if (ov) {
    put("mBal", ov.masterBalance, "v jade");
    put("mGas", ov.masterGas, "v");
    put("round", ov.roundId, "v");
  }
  updatePickInfo(selectable);

  const sum = rows.reduce((n, r) => n + Number(r.ready || 0), 0);
  put("sumTotal", sum.toFixed(2), "v " + (sum > 0 ? "jade" : "faint"));
  put("seats", rows.length ? `${rows[0].openSeats}/${rows[0].seats}` : "··", "v");

  setHTML("rows", selectable
    .map((r, index) => {
      const heading = r.nftOnly
        ? (index === rows.length ? '<tr class="group-heading"><td colspan="12"><strong>名册外可 Mint 或归集的账号</strong></td></tr>' : "")
        : groupHeading(r.who, selectable[index - 1]?.who, "play", 11);
  labelTable($("rows"));
      const on = isPicked(r.who);
      const ck = `<td class="pk"><input type="checkbox" class="ck" aria-label="选择第 ${index + 1} 个账号" data-a="${r.who}"${on ? " checked" : ""}${bt.running || V.busy ? " disabled" : ""}></td>`;
      const who = `<div class="nm">${index + 1}. ${esc(r.label || short(r.who))}${r.who.toLowerCase() === (V.master || "").toLowerCase() ? " · 主号" : ""}</div>${addressHTML(r.who, true)}`;
      if (r.nftOnly) {
        return heading + `<tr class="${on ? "on" : ""}">${ck}<td class="identity">${who}</td><td class="status" data-label="状态">名册外</td><td colspan="8"></td></tr>`;
      }
      const champCount = r.championships ?? (V.championshipsError ? "查询失败" : "未查询");
      const todayAdd = r.todayWins == null ? "" : `（今日 +${esc(r.todayWins)}）`;
      const championships = `<td data-label="影帝次数" class="n championships"><span title="${esc(V.championshipsError || '累计影帝次数，括号内为今日新增')}">${esc(champCount)}${todayAdd}</span></td>`;
      if (!r.delegated) {
        return heading + `<tr>${ck}<td class="identity">${who}</td><td class="status" data-label="状态"><span class="pill no">未委托</span></td><td colspan="8" class="n">··</td></tr>`;
      }
      let state = '<span class="pill dim">空闲</span>';
      if (r.seated) state = `<span class="pill ok">第 ${r.seatNo} 席</span>`;
      else if (r.blocksToWait > 0)
        state = `<span class="pill wait">等 ${r.blocksToWait} 块</span>`;
      else if (r.matchesToday >= 12)
        state = '<span class="pill dim">打满</span>';

      const z = (v) => (Number(v) ? "n" : "n z");
      let reap = `<span>${r.ready}</span>`;
      if (Number(r.locked)) reap += `<small>+${r.locked} 压着</small>`;

      return heading + `<tr class="${on ? "on" : ""}">
        ${ck}
        <td class="identity">${who}</td>
        <td class="status" data-label="状态">${state}</td>
        <td data-label="场次" class="${r.matchesToday ? "n" : "n z"}">${r.matchesToday}/12</td>
        ${championships}
        <td data-label="钱包" class="${z(r.wallet)}">${r.wallet}</td>
        <td data-label="已结算" class="${z(r.settled)}">${r.settled}${Number(r.unsettled) ? `<small>未结算 ${r.unsettled}</small>` : ""}</td>
        <td data-label="团队收益" class="${z(r.lineage)}">${r.lineage}</td>
        <td data-label="待领片酬" class="${z(r.jiazi)}">${r.jiazi}${r.jiaziTruncated ? "<small>还有后续页</small>" : ""}</td>
        <td data-label="可收" class="${Number(r.ready) ? "n big" : "n z"}">${reap}</td>
        <td class="act">
          <button class="mini play" data-a="${r.who}"
            ${bt.running || V.busy || r.seated || r.matchesToday >= 12 || (!$("cbMasterPlays").checked && r.who.toLowerCase() === (V.master || "").toLowerCase()) ? "disabled" : ""}>打</button>
          <button class="mini reap" data-a="${r.who}"
            ${(r.canHarvest || r.jiaziTruncated) && !bt.running && !V.busy ? "" : "disabled"}>收</button>
        </td></tr>`;
    })
    .join(""));
}

function updatePickInfo(rows = selectableRows()) {
  const on = rows.filter((r) => isPicked(r.who));
  $("btnGatherMandates").disabled = acting || V.locked || !!V.busy || !!V.batch?.running || !!V.balanceError || !V.masterReady || !on.some((r) => canGatherMandate(r.who));

  put(
    "pickInfo",
    on.length === rows.length
      ? `全部 ${rows.length} 个`
      : `选了 ${on.length} / ${rows.length}`,
  );
  const ck = $("ckAll");
  if (ck) {
    ck.checked = rows.length > 0 && on.length === rows.length;
    ck.indeterminate = on.length > 0 && on.length < rows.length;
  }
}

function wire() {
  document.addEventListener("pointerdown", (ev) => { if (ev.button === 0) pointerTarget = ev.target; }, true);
  const releaseText = () => { pointerTarget = null; resumeRendering(); };
  document.addEventListener("pointerup", releaseText);
  document.addEventListener("pointercancel", releaseText);
  window.addEventListener("blur", releaseText);
  document.addEventListener("selectionchange", resumeRendering);
  document.addEventListener("click", async (ev) => {
    const button = ev.target.closest("button[data-copy-address]");
    if (!button) return;
    ev.preventDefault();
    ev.stopPropagation();
    try {
      await copyAddress(button.dataset.copyAddress);
      copyNotice("已复制完整地址");
    } catch {
      copyNotice("复制失败，请选中地址后手动复制");
    }
  }, true);

  const setGuide = (platform) => {
    for (const [key, suffix] of [
      ["mac", "Mac"],
      ["windows", "Windows"],
    ]) {
      $("guide" + suffix).hidden = key !== platform;
      $("guide" + suffix + "Button").classList.toggle("on", key === platform);
      $("guide" + suffix + "Button").setAttribute(
        "aria-pressed",
        String(key === platform),
      );
    }
  };
  $("guideMacButton").onclick = () => setGuide("mac");
  $("guideWindowsButton").onclick = () => setGuide("windows");
  setGuide(/Windows/i.test(navigator.userAgent) ? "windows" : "mac");
  $("btnLogPause").onclick = () => {
    logPaused = !logPaused;
    put("btnLogPause", logPaused ? "继续显示" : "暂停显示");
    renderLog();
  };
  $("logFollow").onchange = () => {
    if ($("logFollow").checked) $("log").scrollTop = $("log").scrollHeight;
  };
  $("log").addEventListener("scroll", () => {
    const el = $("log");
    if (el.scrollHeight - el.clientHeight - el.scrollTop > 40)
      $("logFollow").checked = false;
  });
  document
    .querySelectorAll(".tab")
    .forEach((b) => (b.onclick = () => showTab(b.dataset.tab)));

  $("btnUnlock").onclick = async (e) => {
    const pw = $("pw").value;
    $("pw").value = "";
    await act(e.target, "/api/unlock", { password: pw });
    if (V && !V.locked) showTab(V.contract && V.masterReady ? "play" : "setup");
  };
  $("btnBackup").onclick = async () => {
    try {
      const res = await api("/api/backup", {});
      alert("已备份到：\n" + res.dir + "\n\n这是加密文件，恢复时需要密码。");
    } catch (e) {
      alert(e.message || e);
    }
  };
  if ($("btnRestore")) {
    const doRestore = async (content, name) => {
      const group = prompt(
        (name ? `备份：${name}\n\n` : "") + "恢复到哪个账号组？（会新建或覆盖）",
        "备份恢复",
      );
      if (group === null) return;
      if (V && !V.locked) {
        if (!await appConfirm("恢复会切换账号组，需要先上锁。现在上锁并继续？")) return;
        try {
          await api("/api/lock", {});
        } catch (e) {
          alert(e.message || e);
          return;
        }
      }
      const pw = await askPassword("输入这个备份文件的解锁密码", "确认恢复");
      if (!pw) return;
      try {
        const res = await api("/api/restore", { group: group || "备份恢复", content, password: pw });
        alert(`已恢复到账号组「${res.group}」，共 ${res.seats} 个账号。\n\n请用该密码解锁。`);
        V = await api("/api/state");
        setLockMode(true);
        loadGroups();
      } catch (e) {
        alert(e.message || e);
      }
    };

    $("btnRestore").onclick = async () => {
      let content = "",
        name = "";
      try {
        const res = await api("/api/backups");
        const items = res.items || [];
        if (items.length) {
          const list = items.map((x, i) => `${i + 1}. ${x.name}`).join("\n");
          const pick = prompt(
            "自动找到这些备份，输入序号恢复（点取消则手动选文件）：\n\n" + list,
            "1",
          );
          if (pick === null) return;
          const idx = parseInt(pick, 10) - 1;
          if (!(idx >= 0 && idx < items.length)) return alert("序号不对");
          content = items[idx].content;
          name = items[idx].name;
        }
      } catch (e) {}
      if (!content) {
        $("restoreFile").click();
        return;
      }
      await doRestore(content, name);
    };
    $("restoreFile").onchange = async (ev) => {
      const f = ev.target.files && ev.target.files[0];
      ev.target.value = "";
      if (!f) return;
      await doRestore(await f.text(), f.name);
    };
  }

  $("btnLock").onclick = async (e) => {
    wipeSecrets();
    await act(e.target, "/api/lock", {});
  };
  if ($("lockState")) {
    $("lockState").onclick = async () => {
      if (!V || V.locked) return;
      if (!await appConfirm("上锁后要输密码才能继续操作，确定上锁？")) return;
      wipeSecrets();
      try {
        await api("/api/lock", {});
      } catch (e) {
        alert(e.message || e);
      }
      tick();
    };
  }

  $("btnAttach").onclick = (e) =>
    act(e.target, "/api/attach", { address: $("inContract").value });
  $("btnDeploy").onclick = async (e) => {
    const shifu = $("inShifu").value.trim();
    const custom = !!(shifu && V && V.master && shifu.toLowerCase() !== V.master.toLowerCase());
    if (custom && !(await appConfirm("星探不是当前组主号：\n\n" + shifu + "\n\n成员会和当前主号没有团队关系、永久不可改。确定吗？"))) return;
    await act(
      e.target,
      "/api/deploy",
      { shifu, confirmNonMaster: custom },
      "部署一份新合约？\n\n用的是真钱。\n绑定星探永久不可改，星探地址想清楚了吗？",
    );
  };
  if ($("btnForceDeploy")) {
    $("btnForceDeploy").onclick = async (e) => {
      if (V?.busy || V?.batch?.running) return alert("先停止批量/等待当前操作结束");
      if (!(await appConfirm("强制重新部署一份新合约？\n\n· 会忽略卡住的旧交易\n· 用链上已确认 nonce 部署，旧交易会被替换\n· 星探使用当前组主号\n\n继续吗？"))) return;
      const btn = e.currentTarget;
      btn.disabled = true;
      try {
        await api("/api/deploy/force", {});
        V = await api("/api/state");
        render();
        alert("新合约已部署并连接。\n\n请点「一键开始」重新委托/入册/绑定授权。");
      } catch (err) {
        alert("强制重新部署失败：" + (err.message || err));
      } finally {
        btn.disabled = false;
      }
    };
  }
  if ($("btnCheckBind")) {
    $("btnCheckBind").onclick = async () => {
      try {
        const chk = await api("/api/bindings/check");
        if (chk.ok) return alert(`绑定正常：${chk.checked} 个号都绑在主号 ${short(chk.expected)} 下`);
        const unbound = chk.unbound || [];
        const wrong = chk.mismatches || [];
        const lines = [];
        if (unbound.length) lines.push(`未绑定推荐人：${unbound.length} 个（可点「自动绑定未绑定的号」）`);
        if (wrong.length) {
          const ww = chk.wrongWinners || 0;
          lines.push(`绑定错误：${wrong.length} 个（其中已中奖 ${ww} 个；已中奖号不可改绑、不计入团队目标）`);
        }
        const sample = [
          ...unbound.slice(0, 5).map((a) => short(a) + " → 未绑定"),
          ...wrong.slice(0, 5).map((m) => short(m.address) + " → " + short(m.bound)),
        ].join("\n");
        alert(lines.join("\n") + (sample ? "\n\n" + sample + "\n…" : ""));
      } catch (err) {
        alert("检查绑定失败：" + (err.message || err));
      }
    };
  }
  if ($("btnAutoBind")) {
    $("btnAutoBind").onclick = async () => {
      if (!(await appConfirm("把所有“没有绑定推荐人”的账号自动绑定到当前主号？\n\n· 已绑定的号会跳过\n· 每个号由主号出约 0.02 POL 作为 bind gas\n\n继续吗？"))) return;
      try {
        const r = await api("/api/bindings/autobind", {});
        const bound = (r.bound || []).length;
        const failed = r.failed || [];
        alert(`自动绑定完成：新绑定 ${bound} 个` + (failed.length ? `，失败 ${failed.length} 个：\n${failed.join("\n")}` : ""));
        V = await api("/api/state");
        render();
      } catch (e) {
        alert("自动绑定失败：" + (e.message || e));
      }
    };
  }

  $("delegateAll").onclick = () => {
    orderedSeats().forEach((s) => setupPicked.add(s.address.toLowerCase()));
    render();
  };
  $("delegateNone").onclick = () => { setupPicked.clear(); render(); };
  const setChampFilter = async (mode) => {
    setupChampFilter = mode;
    for (const [id, m] of [["btnChampAll", "all"], ["btnChampWin", "win"], ["btnChampLose", "lose"]]) {
      const b = $(id);
      if (b) b.classList.toggle("on", m === mode);
    }
    if (mode !== "all") await ensureChampCounts(true);
    render();
  };
  if ($("btnChampAll")) $("btnChampAll").onclick = () => setChampFilter("all");
  if ($("btnChampWin")) $("btnChampWin").onclick = () => setChampFilter("win");
  if ($("btnChampLose")) $("btnChampLose").onclick = () => setChampFilter("lose");
  const pickByChamp = async (win) => {
    await ensureChampCounts(true);
    const m = champCountMap();
    let pickedN = 0, unknown = 0;
    setupPicked.clear();
    for (const s of orderedSeats()) {
      const n = m.get(s.address.toLowerCase());
      if (n == null) { unknown++; continue; }
      if ((n > 0) === win) { setupPicked.add(s.address.toLowerCase()); pickedN++; }
    }
    render();
    if (!pickedN) {
      alert(unknown
        ? `没有可选的${win ? "中奖" : "未中奖"}账号（${unknown} 个账号中奖次数读取失败，未选中；请稍后重试）`
        : `没有${win ? "中奖" : "未中奖"}账号`);
    }
  };
  if ($("btnPickWinners")) $("btnPickWinners").onclick = () => pickByChamp(true);
  if ($("btnPickLosers")) $("btnPickLosers").onclick = () => pickByChamp(false);

  $("delegateRange").onclick = () => {
    const seats = orderedSeats();
    const from = Number($("delegateFrom").value), to = Number($("delegateTo").value);
    if (!Number.isInteger(from) || !Number.isInteger(to) || from < 1 || to < from || to > seats.length)
      return alert(`请输入 1–${seats.length} 内的有效账号序号范围`);
    setupPicked.clear();
    seats.slice(from - 1, to).forEach((s) => setupPicked.add(s.address.toLowerCase()));
    render();
  };
  $("btnDelegate").onclick = (e) => {
    const addresses = selectedSetupAddresses();
    if (!addresses.length) return alert("请先在账号设置中选择要委托的账号");
    act(e.target, "/api/delegate", { addresses });
  };
  $("btnDelegateAll").onclick = (e) =>
    act(e.target, "/api/delegate", { addresses: selectedSetupAddresses(true, true) }, `委托全部 ${orderedSeats().length} 个账号？已成功委托的会跳过。`);
  if ($("btnQuickAuth")) {
    $("btnQuickAuth").onclick = (e) => {
      const all = orderedSeats().map((s) => s.address);
      if (!all.length) return alert("没有账号");
      act(e.target, "/api/delegate", { addresses: all }, `给全部 ${all.length} 个账号做 EIP-7702 授权？主号支付 Gas，授权后才能代打。`);
    };
  }
  $("btnRevokeDelegate").onclick = (e) => {
    const addresses = selectedSetupAddresses();
    if (!addresses.length) return alert("请先选择要取消委托的账号");
    const includesMaster = addresses.some((a) => a.toLowerCase() === (V.master || "").toLowerCase());
    const message = `取消选中 ${addresses.length} 个账号的 EIP-7702 委托？\n\n主号支付本次 Gas。取消后这些账号不能再由机器人代操作；钱包与影帝评选资金保留，不会自动领取、归集或撤销代币授权。` +
      (includesMaster ? "\n\n本次包含主号：取消后整队批量操作暂停，重新委托主号后才能恢复。" : "\n\n仅取消选中的账号，不会自动取消主号委托。");
    act(e.target, "/api/delegate/revoke", { addresses }, message);
  };
  $("entryMode").onchange = () => savePreferences().catch(() => {});
  if ($("playMode")) {
    $("playMode").onchange = () => {
      localStorage.setItem("dreambot_play_mode", $("playMode").value);
      render();
    };
  }
  for (const id of ["rows", "seatRows"]) $(id).addEventListener("click", (event) => { const button = event.target.closest("button[data-group]"); if (button) selectAccountGroup(button); });
  $("cbMasterPlays").onchange = () => {
    savePreferences().catch(() => {});
    render();
  };
  if ($("cbSkipSimulation")) {
    $("cbSkipSimulation").onchange = () => savePreferences().catch(() => {});
  }
  if ($("cbChampionRotate")) {
    $("cbChampionRotate").onchange = () => {
      savePreferences().catch(() => {});
      render();
    };
  }
  if ($("inChampionTarget")) {
    $("inChampionTarget").onchange = () => savePreferences().catch(() => {});
  }
  if ($("inChampionKeep")) {
    $("inChampionKeep").onchange = () => savePreferences().catch(() => {});
  }
  if ($("btnChampionKeep")) {
    $("btnChampionKeep").onclick = async () => {
      try {
        await savePreferences();
        await api("/api/champion/keepalive", {});
        V = await api("/api/state");
        render();
        alert("中奖号保活已提交：会按设置给今天还没打够的中奖号补场次。");
      } catch (e) {
        alert("中奖号保活失败：" + (e.message || e));
      }
    };
  }
  const addToRoster = async (btn, all) => {
    const addresses = selectedSetupAddresses($("cbMasterPlays").checked, all);
    if (!addresses.length)
      return alert("请先选择要加入名册的账号；主号仅在开启「主号参加比赛」时加入");
    try {
      await savePreferences();
      await act(btn, "/api/roster/add", { addresses }, all ? `把这 ${addresses.length} 个账号加入名册？` : undefined);
    } catch (e) {
      alert(e.message);
    }
  };
  $("btnRoster").onclick = (e) => addToRoster(e.target, false);
  $("btnRosterAll").onclick = (e) => addToRoster(e.target, true);
  $("btnPrepare").onclick = (e) => { const addresses = selectedSetupAddresses($("cbMasterPlays").checked); if (!addresses.length) return alert("请选择要绑定星探授权的账号"); act(e.target, "/api/prepare", { addresses }); };
  if ($("btnCleanMisbound")) {
    $("btnCleanMisbound").onclick = async () => {
      let dry;
      try {
        dry = await api("/api/seat/clean-misbound", { dryRun: true });
      } catch (e) {
        return alert("检查失败：" + (e.message || e));
      }
      if (!dry.count) return alert("没有“绑定错误且未中奖”的账号，不需要清理");
      const sample = (dry.sample || []).join("、");
      if (!(await appConfirm(
        `发现 ${dry.count} 个账号绑错了上级、且从未中奖。\n\n${sample}${dry.count > 10 ? " 等" : ""}\n\n` +
        `会先尽量把它们的资产归集到主号，再删除；已中奖的 ${dry.keptWinners} 个绑错账号会保留。\n\n继续清理吗？`
      ))) return;
      const pw = await askPassword("输入密钥库密码以确认清理", "清理");
      if (!pw) return;
      const btn = $("btnCleanMisbound");
      btn.disabled = true;
      try {
        const r = await api("/api/seat/clean-misbound", { password: pw });
        V = await api("/api/state");
        setupPicked.clear();
        render();
        const skipped = (r.skipped || []).length;
        alert(`清理完成：删除 ${(r.cleaned || []).length} 个` + (skipped ? `，跳过 ${skipped} 个（还有资产/在局内）` : ""));
      } catch (e) {
        alert("清理失败：" + (e.message || e));
      } finally {
        btn.disabled = false;
      }
    };
  }

  if ($("btnSeatRemoveBatch")) {
    $("btnSeatRemoveBatch").onclick = async () => {
      const master = (V.master || "").toLowerCase();
      const addresses = selectedSetupAddresses(true).filter((a) => a.toLowerCase() !== master);
      if (!addresses.length) return alert("请先勾选要删除的账号（批量删除不会删除主号）");
      const sample = addresses.slice(0, 8).map((a) => short(a)).join("、") + (addresses.length > 8 ? " 等" : "");
      if (!(await appConfirm(
        `批量删除选中的 ${addresses.length} 个账号？\n\n${sample}\n\n` +
          "删除后这些号不再显示、不再参与本程序；链上名册、7702 委托和资产不会自动移除。\n" +
          "删除前会逐个检查链上资产：只要有一个号还有 DLGNS/可领取/POL，整次删除都会取消。",
      ))) return;
      const pw = await askPassword("输入密钥文件密码以确认批量删除", "删除");
      if (!pw) return;
      const btn = $("btnSeatRemoveBatch");
      btn.disabled = true;
      try {
        const r = await api("/api/seat/remove-batch", { addresses, password: pw });
        setupPicked.clear();
        V = await api("/api/state");
        render();
        alert(`已删除 ${r.removed} 个账号`);
      } catch (e) {
        alert("批量删除失败：" + (e.message || e));
      } finally {
        btn.disabled = false;
      }
    };
  }

  if ($("btnSeatTransfer")) {
    $("btnSeatTransfer").onclick = async () => {
      const master = (V.master || "").toLowerCase();
      const addresses = selectedSetupAddresses(true).filter((a) => a.toLowerCase() !== master);
      if (!addresses.length) return alert("请先勾选要转移的队员账号（主号不能转移）");
      const others = (groupsCache || []).filter((g) => g !== currentGroupName);
      const hint = others.length ? "现有其他组：" + others.join("、") : "还没有其他组，填一个新组名会自动创建";
      const toGroup = prompt(`把选中的 ${addresses.length} 个账号转移到哪个组？\n\n${hint}`, others[0] || "");
      if (!toGroup || !toGroup.trim()) return;
      const target = toGroup.trim();
      if (target === currentGroupName) return alert("目标组不能是当前组");
      if (!(await appConfirm(
        `确认把 ${addresses.length} 个账号转移到「${target}」？\n\n` +
        "· 只移动本机密钥文件；链上名册、7702 委托、账户资产都留在原地址\n" +
        "· 目标组里已有同地址的会自动跳过\n" +
        "· 转移后当前组里不再显示这些号，可切到目标组继续操作"
      ))) return;
      const pw = await askPassword("输入当前组密码（用于解密要转移的账号）", "继续");
      if (!pw) return;
      const toPw = await askPassword(`输入目标组「${target}」的密码（新组就填要设置的新密码）`, "继续");
      if (!toPw) return;
      try {
        const r = await api("/api/seat/transfer", { addresses, toGroup: target, password: pw, toPassword: toPw });
        setupPicked.clear();
        V = await api("/api/state");
        await loadGroups();
        render();
        alert(`已转移 ${r.added.length} 个账号到「${r.group}」`);
      } catch (e) {
        alert("转移失败：" + (e.message || e));
      }
    };
  }
  for (const id of ["segRounds"]) {
    $(id).addEventListener("click", (ev) => {
      const b = ev.target.closest("button");
      if (!b) return;
      [...$(id).children].forEach((x) => x.classList.toggle("on", x === b));
      savePreferences().catch(() => {});
    });
  }
  const segVal = (id) => $(id).querySelector("button.on")?.dataset.v || "0";

  if ($("btnBatchRetry")) {
    $("btnBatchRetry").onclick = (e) => act(e.target, "/api/batch/retry", {});
  }
  if ($("btnBaseline")) {
    $("btnBaseline").onclick = async () => {
      const v = prompt("这组历史上一共投入了多少 DLGNS？（只用于算净收入，填一次即可）", "");
      if (!v) return;
      try {
        await api("/api/stats/baseline", { amount: v });
        alert("已记录初始投入 " + v + "，表格已刷新");
      } catch (err) {
        alert(err.message || err);
      }
    };
  }
  if ($("btnRebuildStats")) {
    $("btnRebuildStats").onclick = async (e) => {
      try {
        const r = await api("/api/stats/rebuild", {});
        alert("已刷新总表，共 " + r.groups + " 个组");
      } catch (err) {
        alert(err.message || err);
      }
    };
  }
  if ($("btnForceIdle")) {
    $("btnForceIdle").onclick = async () => {
      try {
        await api("/api/busy/reset", {});
        V = await api("/api/state");
        render();
        alert("已解除忙碌状态");
      } catch (e) {
        alert("解除失败：" + (e.message || e));
      }
    };
  }
  if ($("btnCheckUpdate")) {
    const updRender = (info) => {
      $("updLatest").textContent = info.latest || "";
      $("updCurrent").textContent = info.current || "";
      const box = $("updChanges");
      box.innerHTML = "";
      const list = Array.isArray(info.changes) ? info.changes : [];
      if (list.length) {
        for (const kind of ["新增", "优化", "修复", "调整"]) {
          const items = list.filter((c) => c.kind === kind);
          if (!items.length) continue;
          const h = document.createElement("div");
          h.className = "upd-kind";
          h.textContent = kind;
          box.appendChild(h);
          const ul = document.createElement("ul");
          for (const it of items) {
            const li = document.createElement("li");
            li.textContent = it.text;
            ul.appendChild(li);
          }
          box.appendChild(ul);
        }
      } else if (info.notes) {
        const pre = document.createElement("p");
        pre.className = "dim";
        pre.textContent = info.notes;
        box.appendChild(pre);
      }
    };
    const updPoll = async () => {
      try {
        const r = await api("/api/update/status");
        const p = r.progress || {};
        const mb = (n) => (n / 1048576).toFixed(1);
        $("updProgress").hidden = false;
        $("updBar").value = p.percent || 0;
        $("updText").textContent = p.total
          ? `${p.stage || "下载中"} ${p.percent || 0}%（${mb(p.done || 0)} / ${mb(p.total)} MB）`
          : `${p.stage || "下载中"}${p.done ? " " + mb(p.done) + " MB" : ""}`;
        if (p.error) {
          $("updText").textContent = "更新失败：" + p.error;
          $("updApply").disabled = false;
          return;
        }
        if (p.running) return setTimeout(updPoll, 400);
        if ((p.percent || 0) >= 100) $("updText").textContent = "已下载并校验完成，程序即将退出并自动安装重启…";
      } catch (err) {
        $("updText").textContent = "读取进度失败：" + (err.message || err);
      }
    };
    $("btnCheckUpdate").onclick = async () => {
      const bridge = window.DreamBotNative;
      if (bridge && typeof bridge.checkUpdate === "function") {
        bridge.checkUpdate();
        return;
      }
      let r;
      try {
        r = await api("/api/update/check");
      } catch (e) {
        return alert("检查更新失败：" + (e.message || e));
      }
      if (r.error) return alert(r.error);
      if (!r.available) return alert(`已是最新版本 ${r.current}`);
      if (!r.canApply) {
        updRender(r);
        if (await appConfirm(`发现新版本 ${r.latest}（当前 ${r.current}），是否打开下载页？`)) {
          if (r.downloadUrl) window.open(r.downloadUrl, "_blank");
        }
        return;
      }
      updRender(r);
      $("updProgress").hidden = true;
      $("updBar").value = 0;
      $("updText").textContent = "";
      $("updApply").disabled = false;
      $("updateDialog").showModal();
    };
    if ($("updClose")) $("updClose").onclick = () => $("updateDialog").close();
    if ($("updApply")) {
      $("updApply").onclick = async () => {
        $("updApply").disabled = true;
        $("updProgress").hidden = false;
        $("updBar").value = 0;
        $("updText").textContent = "正在连接更新服务器…";
        try {
          await api("/api/update/apply", {});
          updPoll();
        } catch (err) {
          $("updText").textContent = "更新失败：" + (err.message || err);
          $("updApply").disabled = false;
        }
      };
    }
  }

  let agTimer = 0;
  let agListed = false;
  function renderAllGroupRuns(runs) {
    const box = $("allGroupsRuns");
    if (!box) return;
    if (!runs || !runs.length) {
      box.textContent = "还没跑过";
      return;
    }
    box.innerHTML = runs
      .map((r) => {
        const head = esc(r.name) + (r.self ? "（当前窗口）" : "");
        const body =
          r.phase === "打场"
            ? `第 ${r.round}/${r.rounds} 场 · ${esc(r.step || "")} · 已入场 ${r.entered}`
            : esc(r.phase);
        const err = r.error ? ` · <span style="color:#ff8a8a">${esc(r.error)}</span>` : "";
        return `<div>${head} · ${body}${err}</div>`;
      })
      .join("");
  }

  async function allGroupsRefresh(force) {
    try {
      const r = await api("/api/allgroups");
      if (force || !agListed) {
        const listEl = $("allGroupsList");
        const keep = new Set(
          [...listEl.querySelectorAll("input:checked")].map((x) => x.value),
        );
        const pausedSet = new Set(r.paused || []);
        listEl.innerHTML = r.groups
          .map((g) => {
            const pz = pausedSet.has(g);
            const on = pz ? "" : keep.size === 0 || keep.has(g) ? "checked" : "";
            const tag = (g === r.self ? "（当前窗口）" : "") + (pz ? "（已暂停）" : "");
            return `<label class="dim" style="display:inline-block;margin-right:16px"><input type="checkbox" value="${esc(g)}" ${on} ${pz ? "disabled" : ""}> ${esc(g)}${tag}</label>`;
          })
          .join("");
        agListed = true;
      }
      $("allGroupsMeta").textContent = r.running
        ? "运行中…"
        : `共 ${r.groups.length} 个组，选中的会同时开跑`;
      renderAllGroupRuns(r.runs);
      return r;
    } catch (err) {
      $("allGroupsMeta").textContent = "读取失败：" + (err.message || err);
      return null;
    }
  }

  async function allGroupsPoll() {
    clearTimeout(agTimer);
    const r = await allGroupsRefresh(false);
    if (r && r.running) agTimer = setTimeout(allGroupsPoll, 2000);
  }

  $("btnRun").onclick = async (e) => {
    try {
      await savePreferences();
    } catch (e) {
      return alert(e.message);
    }
    const n = segVal("segRounds");
    const who = actionSelection(true);
    const cnt = who.length;
    if (!cnt) return alert("一个号都没选");
    act(
      e.target,
      "/api/batch/start",
      { rounds: Number(n), who, entryMode: $("entryMode").value },
      `${cnt} 个号，每号再打最多 ${n} 场，${$("entryMode").value === "together" ? "等齐再打：全部满足入场条件且整批模拟通过才发送，不自动拆分" : "能打就打：先处理可执行账号，Gas 超限时分批；选 1 不等待补打"}。\n跨组选中可以合并为一笔交易；区块条件成熟后可在入场时顺带裁决。按实际执行顺序补币，不领取其他收益、不归集。`,
    );
  };

  $("btnFund").onclick = async (e) => {
    const who = actionSelection().filter(
      (a) => a.toLowerCase() !== (V?.master || "").toLowerCase(),
    );
    if (!who.length) return alert("请至少勾选一个队员，主号不向自己转账");
    const amountEach = $("fundAmount").value.trim();
    if (
      !/^[0-9]+(?:\.[0-9]{1,18})?$/.test(amountEach) ||
      amountEach.length > 80
    )
      return alert("数量须为正数，最多 18 位小数");
    const [whole, fraction = ""] = amountEach.split(".");
    const wei = BigInt(whole) * 10n ** 18n + BigInt(fraction.padEnd(18, "0"));
    const total = wei * BigInt(who.length);
    if (wei <= 0n || total >= 2n ** 256n) return alert("转入数量无效或过大");
    const decimals = (total % 10n ** 18n)
      .toString()
      .padStart(18, "0")
      .replace(/0+$/, "");
    const totalText =
      (total / 10n ** 18n).toString() + (decimals ? "." + decimals : "");
    const pw = await askPassword("输入解锁密码，确认批量转入", "确认转入");
    if (!pw) return;
    act(
      e.target,
      "/api/fund",
      { who, amountEach, password: pw },
      `向 ${who.length} 个队员各转入 ${amountEach} DLGNS，合计 ${totalText} DLGNS？\n\n一笔交易完成，加到现有余额上，不会自动入场。重复点击会再次转入。`,
    );
  };

  $("btnStopMandates").onclick = (e) => act(e.currentTarget, "/api/batch/stop");
  $("btnRefresh").onclick = (e) => act(e.currentTarget, "/api/refresh");
  $("btnGatherMandates").onclick = (e) => {
    const who = selectableRows().filter((r) => isPicked(r.who) && canGatherMandate(r.who)).map((r) => r.who);
    if (!who.length) return;
    let mint = 0, held = 0, sweep = 0, transactions = 0;
    for (const address of who) {
      const a = mandateAccount(address);
      const member = address.toLowerCase() !== V.master.toLowerCase();
      mint += a.available;
      if (member) {
        held += a.held;
        sweep += a.held + a.available;
      }
      transactions += Math.ceil((a.available + (member ? a.held : 0)) / 24);
    }
    act(e.currentTarget, "/api/mandates/gather", {who, revision: V.mandates.revision}, `处理勾选中的 ${who.length} 个地址，Mint ${mint} 枚。队员共归集 ${sweep} 枚影帝称号到主号 ${V.master}，其中已有 ${held} 枚。每批最多 48 个地址，主号支付 Gas，最多 ${transactions} 笔交易。`);
  };
  $("btnClaimMandates").onclick = (e) => {
    const r = V.mandates.rewards;
    act(e.currentTarget, "/api/mandates/claim", {revision: V.mandates.revision}, `主号领取第 ${r.period} 期影帝分红？本次共 ${r.count} 枚可领，合计 ${r.amount} DLGNS。`);
  };
  // 领取/归集前自动补齐：合约 -> 授权 -> 名册
  async function ensureContract() {
    if (!V || V.locked) {
      alert("请先解锁");
      return false;
    }
    const seats = (V.seats || []).map((s) => s.address);
    try {
      if (!V.contract) {
        if (
          !await appConfirm(
            "当前没有可用合约（旧版合约会被新版拒绝）。\n\n先部署一份新版合约再继续吗？会花一次 gas。",
          )
        ) {
          return false;
        }
        await api("/api/deploy", { shifu: ($("inShifu") && $("inShifu").value.trim()) || "" });
        V = await api("/api/state");
        if (!V.contract) {
          alert("部署没有成功，请到设置页看执行日志");
          return false;
        }
      }
      if (!V.masterReady) {
        if (!await appConfirm("主号还没授权（上锁会自动取消授权）。\n\n现在一键授权全部账号吗？")) {
          return false;
        }
        await api("/api/delegate", { addresses: seats });
        V = await api("/api/state");
      }
      const rosterTotal = Number((V.overview && V.overview.total) || 0);
      if (rosterTotal === 0) {
        if (!await appConfirm("合约名册是空的，领取/归集不会处理任何账号。\n\n现在把全部账号加入名册吗？")) {
          return false;
        }
        await api("/api/roster/add", { addresses: seats });
        V = await api("/api/state");
      }
      return true;
    } catch (err) {
      alert(err.message || err);
      return false;
    }
  }

  $("btnReapAll").onclick = async (e) => {
    if (!(await ensureContract())) return;
    const who = actionSelection();
    if (!who.length) return alert("请先选择账号");
    const rows = rosterRows().filter((r) => who.includes(r.who));
    updatePickInfo();

    const sum = rows.reduce((n, r) => n + Number(r.ready || 0), 0);
    const pw = await askPassword("输入解锁密码，确认把收益归集回主号", "确认领取");
    if (!pw) return;
    act(
      e.target,
      "/api/batch/harvest",
      { who, password: pw },
      `把 ${rows.length} 个号的钱收回主号？\n\n现在可收 ${sum.toFixed(2)}。\n会领取影帝片酬、师徒收益、影帝评选回款，并把钱包全部可用 DLGNS 转回主号。\n按勾选顺序每批最多处理 48 个地址。结算有积压或影帝片酬跨页时可能发送多笔交易。`,
    );
  };

  function setQuick(text) {
    const el = $("quickStatus");
    if (!el) return;
    el.hidden = !text;
    el.textContent = text || "";
  }
  function rowsFor(who) {
    const set = new Set(who.map((a) => a.toLowerCase()));
    return rosterRows().filter((r) => set.has(r.who.toLowerCase()));
  }
  async function refreshState() {
    V = await api("/api/state");
    render();
  }

  // 一键开始：部署 -> 授权 -> 入册 -> 绑定星探授权 -> 补币/补 gas -> 开打
  if ($("btnOneStart")) {
    $("btnOneStart").onclick = async () => {
      if (!V || V.locked) return alert("请先解锁");
      try {
        V = await api("/api/state");
        render();
      } catch (e) {
        return alert("读取账号失败：" + (e.message || e));
      }
      if (!(V.seats || []).length) return alert("当前组还没有账号，请先到「设置 → 导入账号」添加");
      let who = actionSelection(true);
      if (!who.length) {
        // 合约/名册还没载入时 V.rows 为空；或勾选的全是“已中奖、本阶段不参赛”的号。
        // 这里回退时也要按冠军轮换规则过滤，不能把中奖号又塞回参赛名单。
        const allRows =
          (V.rows || []).length > 0
            ? V.rows
            : (V.seats || []).map((s) => ({ who: s.address, championships: 0 }));
        const champ = championFilterRows(allRows);
        if (V.settings && V.settings.championRotate) {
          if (!champ.rows.length)
            return alert(
              "冠军轮换：当前组没有可参赛账号（都中奖了或只剩主号以外的中奖号），请先补新号",
            );
          who = champ.rows.map((r) => r.who);
        } else {
          who = allRows.map((r) => r.who);
          allSelected = true;
          picked.clear();
          render();
        }
      }
      if (!who.length) return alert("当前组没有可打账号");
      const rounds = Number(segVal("segRounds")) || 12;
      if (sequentialMode()) {
        if (!await appConfirm(`顺次代打：按顺序一次打一个号，每个号打满 ${rounds} 场。\n\n· 第一个号只需准备 100 DLGNS + 少量 DAI\n· 打完 12 场后领取全部收益并转给下一个号\n· 余额不足会暂停并弹出补币二维码\n\n继续吗？`)) return;
        await runSequential(who, rounds);
        return;
      }
      if (directMode()) {
        if (!await appConfirm(`直连模式：${who.length} 个账号各自签名、各自付 gas\n\n· 授权 Arena（额度不足时）\n· 自己调用 enterArena 入场\n· 不使用合约、不需要主号、不绑定星探\n\n继续吗？`)) return;
        const b = $("btnOneStart");
        b.disabled = true;
        try {
          setQuick("直连入场中…");
          const r = await api("/api/direct/play", { addresses: who });
          setQuick(`直连完成：成功 ${r.played}，失败 ${r.failed}`);
          if (r.errors && r.errors.length) alert("部分账号失败：\n" + r.errors.map((e) => e.address + "  " + e.error).join("\n"));
          await refreshState();
        } catch (e) {
          setQuick("直连失败：" + (e.message || e));
          alert("直连失败：" + (e.message || e));
        } finally {
          b.disabled = false;
        }
        return;
      }
      const rows = rowsFor(who);
      const master = (V.master || "").toLowerCase();
      const subs = rows.filter((r) => r.who.toLowerCase() !== master);
      const lowToken = subs.filter((r) => Number(r.wallet || 0) < 100).map((r) => r.who);
      const lowGas = []; // Polygon 用原生 POL，子号不需要 gas，不做 gas 分发
      const selectedCount = actionSelection(false).length;
      const champExcluded = Math.max(0, selectedCount - who.length);
      const steps = [];
      if (champExcluded > 0)
        steps.push(`冠军轮换：已自动排除 ${champExcluded} 个已中奖号，本次只打未中奖号/主号`);
      if (!V.contract) steps.push((V.master ? `部署合约（星探=主号 ${short(V.master)}）` : "部署合约（星探=当前组主号）"));
      if (!V.masterReady) steps.push("EIP-7702 授权全部账号");
      if (Number((V.overview || {}).total || 0) === 0) steps.push("全部账号加入名册");
      steps.push("选中账号绑定星探 + 授权");
      if (lowToken.length) steps.push(`给 ${lowToken.length} 个号各转 100 DLGNS`);
      if (lowGas.length) steps.push(`给 ${lowGas.length} 个号各转 0.002 gas`);
      steps.push(`开始打 ${rounds} 场`);
      const needFund = lowToken.length || lowGas.length;
      if (!await appConfirm("一键开始将依次执行：\n\n· " + steps.join("\n· ") + "\n\n继续吗？")) return;
      let pw = "";
      if (needFund) {
        pw = await askPassword("输入解锁密码，确认分发币并开始", "开始");
        if (!pw) return;
      }
      const btn = $("btnOneStart");
      btn.disabled = true;
      try {
        if (!V.contract) {
          const saved = (V.settings && V.settings.contract || "").trim();
          if (saved) {
            setQuick("载入当前组已保存的合约…");
            try {
              await api("/api/attach", { address: saved });
              await refreshState();
            } catch (e) {
              throw new Error("载入已保存合约失败：" + (e.message || e));
            }
          }
        }
        if (!V.contract) {
          setQuick("部署合约…");
          await api("/api/deploy", { shifu: ($("inShifu") && $("inShifu").value.trim()) || "" });
          await refreshState();
          if (!V.contract) throw new Error("部署失败，请查看执行日志");
        }
        const seats = (V.seats || []).map((s) => s.address);
        if (!V.masterReady) {
          setQuick("2/6 授权全部账号…");
          await api("/api/delegate", { addresses: seats });
          await refreshState();
        }
        if (Number((V.overview || {}).total || 0) < seats.length) {
          setQuick("3/6 补齐名册…");
          await api("/api/roster/add", { addresses: seats });
          await refreshState();
        }
        setQuick("4/6 绑定星探 + 授权…");
        await api("/api/prepare", { addresses: who });
        await refreshState();
        if (lowToken.length) {
          setQuick("5/6 分发 DLGNS…");
          await api("/api/fund", { who: lowToken, amountEach: "100", password: pw });
          await refreshState();
        }
        if (lowGas.length) {
          setQuick("6/6 分发 gas…");
          await api("/api/fundgas", { who: lowGas, amountEach: "0.002", password: pw });
          await refreshState();
        }
        setQuick("开始打局…");
        await savePreferences();
        let allowMismatch = false;
        try {
          const chk = await api("/api/bindings/check");
          if (chk && !chk.ok && (chk.mismatches || []).length) {
            const sample = chk.mismatches.slice(0, 6)
              .map((m) => short(m.address) + "→" + (m.bound ? short(m.bound) : "未绑定"))
              .join("、");
            if (!(await appConfirm(
              `发现 ${chk.mismatches.length} 个号没有绑定到主号 ${short(chk.expected)}：\n${sample}${chk.mismatches.length > 6 ? " 等" : ""}\n\n继续跑会损失星探返佣（每场 0.25），确定继续吗？`
            ))) return;
            allowMismatch = true;
          }
        } catch (_) {}
        await api("/api/batch/start", { rounds, who, entryMode: $("entryMode").value, allowMismatch });
        setQuick("已开始，进度看下方状态与日志");
        await refreshState();
      } catch (e) {
        setQuick("失败：" + (e.message || e));
        alert("一键开始失败：" + (e.message || e));
      } finally {
        btn.disabled = false;
      }
    };
  }

  // 一键归集：DLGNS 收益 + gas 币一起收回主号
  if ($("btnOneHarvest")) {
    $("btnOneHarvest").onclick = async () => {
      if (!V || V.locked) return alert("请先解锁");
      const who = actionSelection(true);
      if (!who.length) return alert("请先勾选要归集的账号");
      if (V.busy || V.batch?.running || acting) {
        setQuick("正在批量运行，等本次完成后再点一键归集");
        return;
      }
      if (directMode()) {
        if (!await appConfirm(`直连归集：${who.length} 个账号各自领取奖励，再把余额转回主号 ${V.master}。\n\n每号自付 gas，不使用合约。继续吗？`)) return;
        const b = $("btnOneHarvest");
        b.disabled = true;
        try {
          setQuick("直连归集中…");
          const r = await api("/api/direct/harvest", { addresses: who, to: V.master });
          setQuick(`直连归集完成：成功 ${r.harvested}，失败 ${r.failed}`);
          if (r.errors && r.errors.length) alert("部分账号失败：\n" + r.errors.map((e) => e.address + "  " + e.error).join("\n"));
          await refreshState();
        } catch (e) {
          setQuick("直连归集失败：" + (e.message || e));
          alert("直连归集失败：" + (e.message || e));
        } finally {
          b.disabled = false;
        }
        return;
      }
      if (!(await ensureContract())) return;
      const pw = await askPassword("输入解锁密码，确认归集 DLGNS 和 gas 币", "确认归集");
      if (!pw) return;
      const btn = $("btnOneHarvest");
      btn.disabled = true;
      try {
        setQuick("1/2 归集 DLGNS…");
        await api("/api/batch/harvest", { who, password: pw });
        await refreshState();
        setQuick("2/2 归集 gas…");
        await api("/api/sweepgas", { who, password: pw });
        await refreshState();
        setQuick("归集完成，余额已回到主号");
      } catch (e) {
        const msg = e.message || String(e);
        setQuick("归集失败：" + msg);
        if (!msg.includes("正在")) alert("一键归集失败：" + msg);
      } finally {
        btn.disabled = false;
      }
    };
  }

  if ($("quickGroupSelect")) {
    $("quickGroupSelect").onchange = async (ev) => {
      const name = ev.target.value;
      if (!name || name === currentGroupName) return;
      if (V.busy || V.batch?.running || acting) {
        alert("正在运行，先停止再切换账号组");
        ev.target.value = currentGroupName;
        return;
      }
      try {
        if (!V.locked) await api("/api/lock", {});
        await api("/api/group/switch", { name });
        allSelected = true;
        picked.clear();
        forceAllOnce = true;
        V = await api("/api/state");
        setLockMode(true);
        await loadGroups();
        render();
      } catch (e) {
        alert("切换失败：" + (e.message || e));
        await loadGroups();
      }
    };
  }

  if ($("btnQuickNewGroup")) {
    $("btnQuickNewGroup").onclick = async () => {
      const name = prompt("新账号组名字（创建后会切过去，然后导入账号）");
      if (!name || !name.trim()) return;
      try {
        if (!V.locked) await api("/api/lock", {});
        const res = await api("/api/group/create", { name: name.trim() });
        await api("/api/group/switch", { name: res.group });
        allSelected = true;
        picked.clear();
        V = await api("/api/state");
        setLockMode(true);
        await loadGroups();
        render();
      } catch (e) {
        alert("新建失败：" + (e.message || e));
      }
    };
  }


  $("pickInfo").parentElement.addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-pick]");
    if (!b) return;
    const rows = selectableRows();
    const key = (a) => a.toLowerCase();
    allSelected = b.dataset.pick === "all";
    switch (b.dataset.pick) {
      case "all":
        rows.forEach((r) => picked.add(key(r.who)));
        break;
      case "none":
        picked.clear();
        break;
      case "idle":
        picked.clear();
        rows
          .filter((r) => !r.nftOnly && !r.seated && r.matchesToday < 12)
          .forEach((r) => picked.add(key(r.who)));
        break;
      case "ready":
        picked.clear();
        rows.filter((r) => r.canHarvest).forEach((r) => picked.add(key(r.who)));
        break;
      case "mint":
      case "held":
        picked.clear();
        rows.filter((r) => canGatherMandate(r.who, b.dataset.pick)).forEach((r) => picked.add(key(r.who)));
        break;
      case "firstN": {
        const n = Math.max(1, Number($("pickN").value) || 1);
        picked.clear();
        rows.slice(0, n).forEach((r) => picked.add(key(r.who)));
        break;
      }
    }
    savePreferences().catch(() => {});
    render();
  });

  $("btnPickRange").onclick = () => {
    if (acting || V?.busy || V?.batch?.running) return;
    const rows = selectableRows(),
      from = Number($("pickFrom").value),
      to = Number($("pickTo").value);
    if (
      !Number.isInteger(from) ||
      !Number.isInteger(to) ||
      from < 1 ||
      to < from ||
      to > rows.length
    )
      return alert(`请输入 1–${rows.length} 内的起止序号`);
    selectInterval(
      rows[from - 1].who.toLowerCase(),
      rows[to - 1].who.toLowerCase(),
      true,
      new Set(),
    );
    selectionAnchor = rows[from - 1].who.toLowerCase();
    savePreferences().catch(() => {});
  };
  $("rows").addEventListener("pointerdown", (ev) => {
    const ck = ev.target.closest("input.ck");
    if (
      !ck ||
      ck.disabled ||
      ev.button !== 0 ||
      acting ||
      V?.busy ||
      V?.batch?.running
    )
      return;
    ev.preventDefault();
    const a = ck.dataset.a.toLowerCase();
    selectionDrag = {
      start: ev.shiftKey && selectionAnchor ? selectionAnchor : a,
      end: a,
      checked: !ck.checked,
      base: new Set(
        selectableRows()
          .filter((r) => isPicked(r.who))
          .map((r) => r.who.toLowerCase()),
      ),
      x: ev.clientX,
      y: ev.clientY,
    };
    selectInterval(
      selectionDrag.start,
      a,
      selectionDrag.checked,
      selectionDrag.base,
    );
    const advance = () => {
      const d = selectionDrag;
      if (!d) return;
      const delta = d.y > innerHeight - 55 ? 16 : d.y < 75 ? -16 : 0;
      if (delta) window.scrollBy(0, delta);
      const row = document
        .elementFromPoint(d.x, Math.max(0, Math.min(innerHeight - 1, d.y)))
        ?.closest("#rows tr");
      const target = row?.querySelector("input.ck");
      if (target) {
        d.end = target.dataset.a.toLowerCase();
        selectInterval(d.start, d.end, d.checked, d.base);
      }
      requestAnimationFrame(advance);
    };
    requestAnimationFrame(advance);
  });
  document.addEventListener("pointermove", (ev) => {
    if (selectionDrag) {
      selectionDrag.x = ev.clientX;
      selectionDrag.y = ev.clientY;
    }
  });
  const finishSelection = () => {
    if (!selectionDrag) return;
    selectionAnchor = selectionDrag.start;
    selectionDrag = null;
    suppressPickClick = true;
    setTimeout(() => {
      suppressPickClick = false;
      paintSelection();
    }, 0);
    savePreferences().catch(() => {});
  };
  document.addEventListener("pointerup", finishSelection);
  document.addEventListener("pointercancel", finishSelection);
  window.addEventListener("blur", finishSelection);

  $("ckAll").onclick = () => {
    allSelected = $("ckAll").checked;
    picked.clear();
    savePreferences().catch(() => {});
    render();
  };
  $("btnStop").onclick = (e) => act(e.target, "/api/batch/stop", {});

  $("btnSweepGas").onclick = async (e) => {
    if (!(await ensureContract())) return;
    const who = actionSelection();
    if (!who.length) return alert("请先选择账号");
    const rows = rosterRows().filter((r) => who.includes(r.who));
    const sum = rows.reduce((n, r) => n + Number(r.gasBalance || 0), 0);
    if (sum <= 0) return alert("这些号手上没有 gas 币");
    const pw = await askPassword("输入解锁密码，确认把 gas 币收回主号", "确认领取");
    if (!pw) return;
    act(
      e.target,
      "/api/sweepgas",
      { who, password: pw },
      `把 ${rows.length} 个号手上的 gas 币收回主号？\n\n一共 ${sum.toFixed(6)} DAI。`,
    );
  };

  $("btnFundGas").onclick = async (e) => {
    if (!(await ensureContract())) return;
    const who = actionSelection(true);
    if (!who.length) return alert("请先选择账号");
    const amount = $("gasAmount").value.trim();
    if (!amount) return alert("填写每个号要分配的 gas 数量");
    const pw = await askPassword("输入解锁密码，确认把 gas 币分给选中账号", "确认分配");
    if (!pw) return;
    act(e.target, "/api/fundgas", { who, amountEach: amount, password: pw });
  };

  $("rows").addEventListener("click", async (ev) => {
    const ck = ev.target.closest("input.ck");
    if (ck) {
      if (suppressPickClick) {
        ev.preventDefault();
        return;
      }
      if (acting || V?.busy || V?.batch?.running) {
        ev.preventDefault();
        return;
      }
      const a = ck.dataset.a.toLowerCase();
      const base = new Set(
        selectableRows()
          .filter((r) => isPicked(r.who))
          .map((r) => r.who.toLowerCase()),
      );
      selectInterval(
        ev.shiftKey && selectionAnchor ? selectionAnchor : a,
        a,
        ck.checked,
        base,
      );
      selectionAnchor = a;
      savePreferences().catch(() => {});
      return;
    }
    const b = ev.target.closest("button");
    if (!b) return;
    const a = b.dataset.a;
    if (b.classList.contains("play")) act(b, "/api/play", { address: a });
    else if (b.classList.contains("reap")) {
      if (!(await ensureContract())) return;
      askPassword("输入解锁密码，确认把该账号的收益收回主号", "确认领取").then((pw) => {
        if (pw) act(b, "/api/harvest", { address: a, password: pw });
      });
    }
    else if (b.classList.contains("rm"))
      act(b, "/api/roster/remove", { address: a }, `移出名册？`);
  });

  $("btnMentors").onclick = () => loadMentors(true);
  $("seatRows").addEventListener("click", async (ev) => {
    if (acting || V?.busy || V?.batch?.running) return;
    const pick = ev.target.closest("input.delegate-pick");
    if (pick) {
      const address = pick.dataset.a.toLowerCase();
      if (pick.checked) setupPicked.add(address); else setupPicked.delete(address);
      render();
      return;
    }
    const rename = ev.target.closest("button.seatrename");
    if (rename) {
      const seat = (V?.seats || []).find(
        (s) => s.address.toLowerCase() === rename.dataset.a.toLowerCase(),
      );
      const label = prompt("新的账号名称（最多 80 个字符）", seat?.label || "");
      if (label === null || label.trim() === seat?.label) return;
      if (!label.trim() || [...label.trim()].length > 80)
        return alert("名称需为 1–80 个字符");
      const password = await askPassword(
        "输入密钥文件密码以加密保存新名称",
        "保存名称",
      );
      if (password)
        await act(rename, "/api/seat/rename", {
          address: rename.dataset.a,
          label: label.trim(),
          password,
        });
      return;
    }
    const b = ev.target.closest("button.seatrm");
    if (!b) return;
    if (
      !await appConfirm(
        `删掉 ${short(b.dataset.a)}？\n删除后不再显示或参与本程序操作。链上名册、7702 委托和资产不会自动移除；取消委托请在删除前单独操作。`,
      )
    )
      return;
    const pw = await askPassword();
    if (!pw) return;
    act(b, "/api/seat/remove", { address: b.dataset.a, password: pw });
  });
}

let tickInFlight = false;

const lockScreen = $("lockScreen");
const lockErr = $("lockErr");
const lockPw = $("lockPw");
const lockBtn = $("lockBtn");

function setLockMode(on, errText) {
  document.body.classList.remove("booting");
  document.body.classList.toggle("locked", !!on);
  if (lockScreen) lockScreen.hidden = !on;
  if (on && $("lockVer") && V && V.version) $("lockVer").textContent = V.version;
  if (lockErr) lockErr.textContent = on ? (errText || lockErr.textContent || "") : "";
  if (on) { loadGroups(); if (lockPw) setTimeout(() => lockPw.focus(), 50); }
}

async function switchToGroup(name, current) {
  if (!name || name === current) return;
  if (!await appConfirm(`切换到账号组「${name}」？\n\n当前账号会先上锁，然后进入该组的锁屏。`)) return;
  try {
    await api("/api/lock", {});
    await api("/api/group/switch", { name });
    V = await api("/api/state");
    setLockMode(true);
    if (lockErr) lockErr.textContent = "";
  } catch (err) {
    alert("切换失败：" + err.message);
  }
}

let lockGroupSig = "";
let groupsCache = [];
let currentGroupName = "";
let lastContract = "";
let lastShifuMaster = "";
async function loadGroups() {
  try {
    const res = await api("/api/groups");
    const list = res.groups || [];
    const cur = res.current || "默认";
    groupsCache = list.slice();
    currentGroupName = cur;
    const qs = $("quickGroupSelect");
    if (qs) {
      const qsig = cur + "|" + list.join(",");
      if (qs.dataset.sig !== qsig) {
        qs.dataset.sig = qsig;
        qs.innerHTML = "";
        const names = list.length ? list : [cur];
        for (const name of names) {
          const opt = document.createElement("option");
          opt.value = name;
          opt.textContent = name;
          qs.appendChild(opt);
        }
      }
      if (document.activeElement !== qs) qs.value = cur;
    }
    const box = $("lockGroupSelect");
    const val = $("lockGroupValue");
    const menu = $("lockGroupMenu");
    const sig = cur + "|" + list.join(",");
    if (box && val && menu && sig !== lockGroupSig) {
      lockGroupSig = sig;
      val.textContent = cur;
      menu.innerHTML = "";
      const names = list.length ? list : [cur];
      for (const name of names) {
        const b = document.createElement("button");
        b.type = "button";
        b.className = "lock-option" + (name === cur ? " on" : "");
        b.setAttribute("role", "option");
        b.textContent = name;
        b.addEventListener("click", (ev) => {
          ev.stopPropagation();
          closeLockMenu();
          if (name !== cur) switchLockGroup(name);
        });
        menu.appendChild(b);
      }
    }
    const ex = $("existingGroups");
    const exBox = $("existingGroupsBox");
    if (ex && exBox) {
      ex.innerHTML = "";
      for (const name of list) {
        const opt = document.createElement("option");
        opt.value = name;
        opt.textContent = name;
        if (name === cur) opt.selected = true;
        ex.appendChild(opt);
      }
      exBox.hidden = list.length === 0;
    }
    const chips = $("groupChips");
    if (chips) {
      chips.innerHTML = "";
      for (const name of names(list, cur)) {
        const b = document.createElement("button");
        b.type = "button";
        b.className = "group-chip" + (name === cur ? " on" : "");
        b.textContent = name;
        b.dataset.g = name;
        b.addEventListener("click", () => switchToGroup(name, cur));
        chips.appendChild(b);
      }
    }
    const dl = $("groupList");
    if (dl) {
      dl.innerHTML = "";
      for (const name of names(list, cur)) {
        const opt = document.createElement("option");
        opt.value = name;
        dl.appendChild(opt);
      }
    }
    const gi = $("importGroup");
    if (gi && !gi.value) gi.value = cur;
  } catch {}
}

function names(list, cur) {
  const out = list.slice();
  if (!out.includes(cur)) out.unshift(cur);
  return out;
}

async function doUnlock() {
  if (!lockPw || !lockBtn) return;
  if (lockBtn.disabled) return; // 正在解锁时忽略重复点击/回车，避免两次 scrypt 抢同一个文件
  const password = lockPw.value;
  if (!password) { if (lockErr) lockErr.textContent = "请输入密码"; return; }
  lockBtn.disabled = true;
  if (lockErr) lockErr.textContent = "正在解锁…";
  try {
    await api("/api/unlock", { password });
    lockPw.value = "";
    allSelected = true;
    picked.clear();
    forceAllOnce = true;
    V = await api("/api/state");
    setLockMode(false);
    render();
  } catch (err) {
    if (lockErr) lockErr.textContent = "解锁失败：" + err.message;
    // 失败时全选，直接输入就会覆盖，避免把带错字符的旧值再提交一次
    if (lockPw) { lockPw.focus(); lockPw.select(); }
  } finally {
    lockBtn.disabled = false;
  }
}

const lockBox = $("lockGroupSelect");
function closeLockMenu() {
  if (!lockBox) return;
  lockBox.setAttribute("aria-expanded", "false");
  const m = $("lockGroupMenu");
  if (m) m.hidden = true;
}
if (lockBox) {
  lockBox.addEventListener("click", (ev) => {
    if (ev.target.closest(".lock-option")) return;
    const m = $("lockGroupMenu");
    if (!m) return;
    const open = m.hidden;
    m.hidden = !open;
    lockBox.setAttribute("aria-expanded", String(open));
  });
  lockBox.addEventListener("keydown", (ev) => {
    if (ev.key === "Escape") closeLockMenu();
    if (ev.key === "Enter" || ev.key === " ") {
      ev.preventDefault();
      lockBox.click();
    }
  });
  document.addEventListener("click", (ev) => {
    if (!lockBox.contains(ev.target)) closeLockMenu();
  });
}
async function switchLockGroup(name) {
  closeLockMenu();
  try {
    if (lockErr) lockErr.textContent = "正在切换账号组…";
    await api("/api/group/switch", { name });
    allSelected = true;
    picked.clear();
    V = await api("/api/state");
    await loadGroups();
    if (lockErr) lockErr.textContent = "已切到「" + name + "」，输入密码解锁";
    if (lockPw) { lockPw.value = ""; lockPw.focus(); }
  } catch (err) {
    if (lockErr) lockErr.textContent = "切换失败：" + err.message;
  }
}
if (lockBox) {
  // 下拉的开关/选中逻辑已在上方绑定，这里不再监听 change
}

const btnNewGroup = $("btnNewGroup");
if (btnNewGroup) {
  btnNewGroup.addEventListener("click", async () => {
    const name = prompt("新账号组名字（创建后要先上锁才能导入进去）");
    if (!name || !name.trim()) return;
    try {
      const res = await api("/api/group/create", { name: name.trim() });
      const g = $("importGroup");
      if (g) g.value = res.group;
      alert(
        `已创建账号组「${res.group}」。\n\n` +
          "导入前需要先上锁：点顶部「已解锁」上锁，然后再点「加密并导入」。",
      );
    } catch (e) {
      alert(e.message || e);
    }
  });
}

if ($("btnRestoreInline")) {
  $("btnRestoreInline").addEventListener("click", () => {
    const b = $("btnRestore");
    if (b) b.click();
    else $("restoreFile").click();
  });
}
if ($("btnLoadGroup")) {
  $("btnLoadGroup").addEventListener("click", async () => {
    const name = $("existingGroups") && $("existingGroups").value;
    if (!name) return;
    try {
      await api("/api/group/switch", { name });
    } catch (e) {
      alert(e.message || e);
      return;
    }
    V = await api("/api/state");
    if (V && V.hasVault) {
      setLockMode(true);
      showTab("setup");
      if ($("lockPw")) setTimeout(() => $("lockPw").focus(), 60);
    } else {
      alert("这个组里没有密钥文件");
    }
    loadGroups();
  });
}
if ($("btnRenameGroup")) {
  $("btnRenameGroup").addEventListener("click", async () => {
    const from = $("existingGroups") && $("existingGroups").value;
    if (!from) return;
    const to = prompt(`把账号组「${from}」改成什么名字？`, from);
    if (to === null || !to.trim() || to.trim() === from) return;
    try {
      await api("/api/group/rename", { from, to: to.trim() });
      alert(`已改名为「${to.trim()}」`);
      await loadGroups();
    } catch (e) {
      alert(e.message || e);
    }
  });
}
const btnAutoDeploy = $("btnAutoDeploy");
if (btnAutoDeploy) {
  btnAutoDeploy.addEventListener("click", async (ev) => {
    if (acting) return;
    const shifu = $("inShifu") ? $("inShifu").value.trim() : "";
    const masterLabel = V && V.master ? V.master : "当前组主号";
    const customShifu = !!(shifu && V && V.master && shifu.toLowerCase() !== V.master.toLowerCase());
    const shifuLabel = shifu || (masterLabel + "（当前组主号，推荐）");
    const ok = await appConfirm("用主号部署一份新合约？\n\n" +
      "· 消耗 Gas（约 600 万 gas）\n" +
      "· 部署后自动连接，不用填地址\n" +
      "· 星探地址：" + shifuLabel + "\n" +
      "· 部署后所有成员会永久绑定到这个星探，之后不可改\n\n" +
      "想让小号绑到主号：先取消，到设置页“新部署一个”输入框填主号地址（主号需已激活），再点部署。");
    if (!ok) return;
    if (customShifu && !(await appConfirm("你填的星探不是当前组主号：\\n\\n" + shifu + "\\n\\n绑定后成员会和当前主号没有团队关系，确定吗？"))) return;
    await act(ev.target, "/api/deploy", { shifu, confirmNonMaster: customShifu });
  });
}

if (lockPw) lockPw.addEventListener("keydown", (e) => { if (e.key === "Enter") doUnlock(); });
if (lockBtn) lockBtn.addEventListener("click", doUnlock);

// 全局刷新：顶层的事件处理器（派生、导入等）也能用到
async function refreshState() {
  V = await api("/api/state");
  render();
}
async function tick() {
  if (selectionDrag || tickInFlight) return;
  // 锁屏时不再轮询：解锁/切组都会主动查一次，避免每秒刷新打断下拉选择
  if (document.body.classList.contains("locked")) return;
  tickInFlight = true;
  try {
    V = await api("/api/state");
    if ($("lockVer") && V && V.version) $("lockVer").textContent = V.version;
    if (V && V.locked && V.hasVault) {
      if (!document.body.classList.contains("locked")) setLockMode(true);
      return;
    }
    setLockMode(false);
    if (V && !V.hasVault) { loadGroups(); if (tab !== "server") showTab("setup"); return; }
    if (acting) { renderLog(); return; }
    render();
    loadGroups();
    if (tab === "setup" && !V.locked) loadMentors();
  } catch (err) {
    const msg = String((err && err.message) || err || "");
    put("lockState", "读取失败", "chip no");
    $("lockState").title = msg;
    setLockMode(true, msg);
  } finally { tickInFlight = false; }
}

window.addEventListener("load", async () => {
  if (lockScreen) { lockScreen.hidden = false; }
  const lpb = $("lockPanelBtn");
  if (lpb) lpb.addEventListener("click", (e) => {
    e.preventDefault();
    location.href = "/server-panel.html?t=" + encodeURIComponent(TOKEN);
  });
  wire();
  wireDerivation();
  showTab(tab);
  await tick();
  if ((V?.locked || !V?.hasVault) && tab !== "server") showTab("setup");
  async function poll() {
    if (!document.hidden) await tick();
    if (!document.hidden) refreshBindWarn();
    setTimeout(poll, acting || V?.busy || V?.batch?.running ? 1000 : 5000);
  }

let bindWarnAt = 0;
async function refreshBindWarn(force) {
  const el = $("bindWarn");
  if (!el || !V || V.locked) { if (el) el.hidden = true; return; }
  if (!force && Date.now() - bindWarnAt < 45000) return;
  bindWarnAt = Date.now();
  try {
    const chk = await api("/api/bindings/check");
    const parts = [];
    if (chk.masterBound === false) {
      parts.push("⚠️ 主号还没有绑定推荐关系（星探/上级），请先在链上绑定");
    }
    const ub = (chk.unbound || []).length;
    if (ub > 0 && !(V.settings && V.settings.autoBindToMaster)) {
      parts.push(`⚠️ 有 ${ub} 个号还没绑定推荐人；未授权自动绑定，请到“设置→参赛设置”勾选“允许自动绑定主号”，或手动绑定`);
    }
    el.hidden = parts.length === 0;
    el.textContent = parts.join("；");
  } catch (e) { /* 忽略检查失败，不打扰 */ }
}

  setTimeout(poll, 5000);
});

function renderSources() {
  const sources = V?.mnemonicSources || [];
  $("noMnemonic").hidden = sources.length > 0;
  $("deriveBody").hidden = !sources.length;
  const signature = JSON.stringify(sources);
  if (signature === sourceSignature) return;
  sourceSignature = signature;
  const old = $("deriveSource").value;
  $("deriveSource").innerHTML = sources
    .map(
      (s) =>
        `<option value="${esc(s.id)}">${esc(s.label || "助记词")} · ${s.wallets.length} 个钱包 · ${esc(short(s.id))}</option>`,
    )
    .join("");
  if (sources.some((s) => s.id === old)) $("deriveSource").value = old;
  showSourceWallets();
}

function showSourceWallets() {
  const source = (V?.mnemonicSources || []).find(
    (s) => s.id === $("deriveSource").value,
  );
  if (!source) return;
  $("deriveStart").value = source.nextIndex;
  $("deriveLabel").value = source.label || "派生钱包";
  setHTML("derivedWallets", source.wallets
    .map(
      (w) =>
        `<tr><td>${esc(w.label)}</td><td>${addressHTML(w.address)}<div class="ad">${esc(w.path)}</div></td></tr>`,
    )
    .join(""));
}

function wireDerivation() {
  $("deriveSource").onchange = () => {
    $("derivePassword").value = "";
    showSourceWallets();
  };
  $("btnDeriveSaved").onclick = async (e) => {
    if (acting) return;
    const body = {
      source: $("deriveSource").value,
      start: Number($("deriveStart").value),
      count: Number($("deriveCount").value),
      label: $("deriveLabel").value,
      password: $("derivePassword").value,
    };
    if (!body.source) return alert("请先在终端导入助记词并解锁");
    if (!body.password) return alert("请输入密钥文件密码");
    $("derivePassword").value = "";
    await act(e.target, "/api/derive", body);
  };
  $("btnReloadVault").onclick = async (e) => {
    wipeSecrets();
    await act(e.target, "/api/vault/reload", {});
    if (V?.hasVault) $("pw").focus();
  };
  $("pw").onkeydown = (e) => {
    if (e.key === "Enter") $("btnUnlock").click();
  };
}
$("btnDiag").addEventListener("click", async () => {
  const lines = [];
  lines.push("DreamBot " + (V?.version || "?") + "  " + new Date().toLocaleString());
  lines.push("网络 " + (V?.net || "-") + "  区块 " + (V?.block || "-"));
  lines.push("合约 " + (V?.contract || "未连接") + "  主号 " + (V?.master || "-"));
  lines.push("账号 " + (V?.seats?.length || 0) + "  锁定 " + (V?.locked ? "是" : "否") + "  忙碌 " + (V?.busy || "-"));
  if (V?.batch) lines.push("批量 " + JSON.stringify(V.batch));
  lines.push("--- 最近日志 ---");
  for (const row of (V?.log || []).slice(-30)) lines.push(row.at + " [" + row.kind + "] " + row.text);
  const text = lines.join("\n");
  try {
    await navigator.clipboard.writeText(text);
    alert("诊断信息已复制，直接粘给我即可。");
  } catch (e) {
    const ta = document.createElement("textarea");
    ta.value = text;
    document.body.appendChild(ta);
    ta.select();
    document.execCommand("copy");
    ta.remove();
    alert("诊断信息已复制（兼容模式）。");
  }
});

window.addEventListener("pagehide", wipeSecrets);

const passwordCancelBtn = $("passwordCancel");
if (passwordCancelBtn) {
  passwordCancelBtn.onclick = () => {
    const d = $("passwordDialog");
    if (d && d.open) d.close("cancel");
  };
}

// 点账号旁边的小圆点设为主号（#seatRows 委托里调用）
window.setMasterByDot = async function setMasterByDot(dot) {
  if (!dot || dot.classList.contains("on")) return;
  const addr = dot.dataset.a;
  if (!addr) return;
  if (!(await appConfirm(`把这个号设为主号？\n\n${addr}\n\n原主号会降为队员；换主号后程序会按新主号重新找已部署的合约。`))) return;
  const pw = await askPassword("输入密钥文件密码以确认切换主号", "设为主号");
  if (!pw) return;
  const old = dot.style.opacity;
  dot.style.opacity = "0.4";
  try {
    await api("/api/group/set-master", { address: addr, password: pw });
    V = await api("/api/state");
    render();
  } catch (err) {
    alert("切换主号失败：" + (err.message || err));
  } finally {
    dot.style.opacity = old;
  }
};
function askPassword(
  message = "输入密钥文件密码以确认删除",
  button = "确认删除",
) {
  put("passwordPrompt", message);
  put("passwordConfirm", button);
  const dialog = $("passwordDialog"),
    input = $("deletePassword");
  input.value = "";
  return new Promise((resolve) => {
    dialog.addEventListener(
      "close",
      () => {
        const value = dialog.returnValue === "confirm" ? input.value : "";
        input.value = "";
        resolve(value);
      },
      { once: true },
    );
    dialog.returnValue = "cancel";
    dialog.showModal();
    input.focus();
    // 回车直接确认：原来回车会触发第一个按钮（取消），看起来像没反应
    if (!input.dataset.enterBound) {
      input.dataset.enterBound = "1";
      input.addEventListener("keydown", (e) => {
        if (e.key === "Enter") {
          e.preventDefault();
          const d = $("passwordDialog");
          if (d && d.open) d.close("confirm");
        }
      });
    }
  });
}

$("btnRecoverTransaction").addEventListener("click", (ev) =>
  act(ev.target, "/api/transaction/recover", {}),
);

if ($("btnSpeedUpTransaction")) {
  $("btnSpeedUpTransaction").addEventListener("click", async (ev) => {
    const btn = ev.currentTarget;
    if (
      !(await appConfirm(
        "用同一个 nonce、更高的 Gas 重发这笔交易？\n\n" +
          "卡住通常是因为 gas 低于网络当前 base fee。替换后旧交易会被丢弃，" +
          "新交易上链即完成；如果是部署合约，会同时显示部署后的合约地址。",
      ))
    )
      return;
    btn.disabled = true;
    setQuick("正在用更高 Gas 重发…");
    try {
      const r = await api("/api/transaction/speedup", {});
      if (r.contract) {
        alert(
          "已用 " + r.gasPrice + " gwei 重发。\n\n" +
            "部署完成后的合约地址：\n" + r.contract + "\n\n" +
            "等 1~2 分钟上链后，到「设置 → 合约」把该地址粘贴进输入框，点「载入」。",
        );
      } else {
        alert(
          "已用 " + r.gasPrice + " gwei 重发，等待上链。\n\n新交易哈希：" + r.hash,
        );
      }
      setQuick("已重发，等待上链");
      await refreshState();
    } catch (e) {
      alert("加速失败：" + (e.message || e));
      setQuick("加速失败：" + (e.message || e));
    } finally {
      btn.disabled = false;
    }
  });
}

if ($("btnCancelTransaction")) {
  $("btnCancelTransaction").addEventListener("click", async (ev) => {
    const btn = ev.currentTarget;
    if (
      !(await appConfirm(
        "撤回这笔卡住的交易？\n\n" +
          "会发一笔 0 值、更高 Gas 的替换交易（同一个 nonce）。上链后原交易作废、nonce 被消耗；" +
          "替换交易本身也要付 gas。",
      ))
    )
      return;
    btn.disabled = true;
    setQuick("正在撤回…");
    try {
      const r = await api("/api/transaction/cancel", {});
      alert(
        "撤回交易已发出（" + r.gasPrice + " gwei）。\n\n" +
          "新交易哈希：" + r.hash + "\n\n" +
          "等 1~2 分钟上链后，原交易就作废了。",
      );
      setQuick("撤回交易已发出，等待上链");
      await refreshState();
    } catch (e) {
      alert("撤回失败：" + (e.message || e));
      setQuick("撤回失败：" + (e.message || e));
    } finally {
      btn.disabled = false;
    }
  });
}

if ($("btnCancelRedeploy")) {
  $("btnCancelRedeploy").addEventListener("click", async (ev) => {
    const btn = ev.currentTarget;
    if (
      !(await appConfirm(
        "撤回卡住的部署交易，并重新部署一份新合约？\n\n" +
          "会先发一笔 0 值替换交易消耗原 nonce，再部署新合约（新地址）。两步都要花 gas。",
      ))
    )
      return;
    btn.disabled = true;
    setQuick("正在撤回并重新部署…");
    try {
      const r = await api("/api/transaction/cancel-redeploy", {});
      alert(
        "完成：\n\n撤回交易：" + r.cancelHash + "\n新合约：" + r.contract +
          "\n\n已自动连接新合约，继续做委托 / 入册 / 绑定星探+授权即可。",
      );
      setQuick("已重新部署：" + r.contract);
      await refreshState();
    } catch (e) {
      alert("撤回并重新部署失败：" + (e.message || e));
      setQuick("失败：" + (e.message || e));
    } finally {
      btn.disabled = false;
    }
  });
}


/* ================= v1.1: 应用内导入 + 状态提示（追加模块） ================= */
(() => {
  const roleSeg = $("importRole");
  const modeSeg = $("importMode");
  if (!roleSeg || !modeSeg || !$("btnImport")) return;

  let role = "master";
  let mode = "privkey";

  const syncImport = () => {
    roleSeg.querySelectorAll("button").forEach((b) =>
      b.classList.toggle("on", b.dataset.role === role));
    modeSeg.querySelectorAll("button").forEach((b) =>
      b.classList.toggle("on", b.dataset.mode === mode));
    $("privkeyFields").hidden = mode !== "privkey";
    $("mnemonicFields").hidden = mode !== "mnemonic";
    $("bulkBox").hidden = role !== "member";
  };
  roleSeg.addEventListener("click", (e) => {
    const b = e.target.closest("button[data-role]");
    if (!b) return;
    role = b.dataset.role;
    syncImport();
  });
  modeSeg.addEventListener("click", (e) => {
    const b = e.target.closest("button[data-mode]");
    if (!b) return;
    mode = b.dataset.mode;
    syncImport();
  });
  syncImport();

  const clearSecrets = () => {
    ["pkPrefix", "pkSuffix", "mnemonicInput", "bulkInput", "importPassword"].forEach((id) => {
      const el = $(id);
      if (el) el.value = "";
    });
  };

  $("btnImport").addEventListener("click", async () => {
    if (acting) return;
    const out = $("importResult");
    out.textContent = "";
    const password = $("importPassword").value;
    let entries = [];

    const bulk = $("bulkInput").value.trim();
    if (role === "member" && bulk) {
      entries = bulk.split(/\r?\n/).map((s) => s.trim()).filter(Boolean);
    } else if (mode === "privkey") {
      const pre = $("pkPrefix").value.trim().replace(/^0x/i, "");
      const suf = $("pkSuffix").value.trim();
      if (pre.length < 10 || suf.length !== 6) {
        out.textContent = "私钥请粘贴前半段，再手输最后 6 位";
        return;
      }
      entries = ["0x" + pre + suf];
    } else {
      const m = $("mnemonicInput").value.trim();
      if (!m) { out.textContent = "请填助记词"; return; }
      entries = [m];
    }
    if (!entries.length) { out.textContent = "没有要导入的内容"; return; }
    if (password.length < 8) { out.textContent = "密码至少 8 位"; return; }

    const group = ($("importGroup") && $("importGroup").value.trim()) || "默认";
    const current = (V && V.systemName) || "默认";
    const btn = $("btnImport");
    btn.disabled = true;
    out.textContent = "正在加密保存…";
    try {
      const res = await api("/api/import", { role, password, entries, group });
      const added = res.added || [];
      const failed = res.failed || [];
      out.textContent = `已导入 ${added.length} 个账号到「${res.group || group}」` +
        (failed.length ? `；${failed.length} 条失败：${failed.join("；")}` : "") +
        ((res.group || group) !== current
          ? "。要用它，在「本机已有账号组」里打开并解锁。"
          : "。输入密码解锁即可使用。");
      clearSecrets();
      V = await api("/api/state");
      setLockMode(false);
      render();
      loadGroups();
    } catch (err) {
      out.textContent = "导入失败：" + err.message;
    } finally {
      btn.disabled = false;
      clearSecrets();
    }
  });

  const importBox = $("importBox");
  const showImport = $("btnShowImport");
  let importOpen = false;
  if (showImport) {
    showImport.addEventListener("click", () => {
      importOpen = !importOpen;
      if (importBox) importBox.hidden = !importOpen;
    });
  }

  const syncUI = () => {
    const hasVault = !!(V && V.hasVault);
    const fr = $("firstRun");
    if (fr) fr.hidden = hasVault;

    const tb = $("testBanner");
    if (tb) tb.hidden = !(V && V.testMode);
    const lk = $("lockState");
    if (lk) lk.title = V && !V.locked ? "点击上锁（上锁后才能切换账号组）" : "";

    if (importBox) importBox.hidden = false;
    if (showImport) showImport.hidden = true;
    const meta = $("unlockMeta");
    if (meta && V) {
      const parts = [];
      if (V.vaultPath) parts.push("数据目录：" + V.vaultPath);
      parts.push("版本 v1.2");
      meta.textContent = parts.join("　");
    }

    ["net", "block"].forEach((id) => {
      const el = $(id);
      if (!el) return;
      const t = (el.textContent || "").trim();
      el.classList.toggle("is-hidden", t === "" || t === "—" || t === "-");
    });

    const bar = $("statusBar");
    if (bar) {
      let text = "";
      if (!V) text = "";
      else if (!hasVault) text = "还没有账号：在设置页导入主号和子号";
      else if (V.locked) text = "已锁定：输入密码解锁后才能操作";
      else if (!V.config) text = "未连接合约：在设置页部署或载入合约";
      bar.textContent = text;
      bar.hidden = !text;
      const warn = !!(V && (V.locked || !V.config));
      bar.className = "status-bar" + (warn ? " warn" : "");
    }

    const why = V && V.locked ? "请先解锁"
      : V && V.busy ? "正在" + V.busy + "，请稍候"
      : V && V.batch && V.batch.running ? "批量运行中，请稍候"
      : "";
    if (why) {
      document.querySelectorAll("button:disabled").forEach((b) => {
        if (!b.title) b.title = why;
      });
    }
  };
  setInterval(syncUI, 700);
  syncUI();
})();

// 顶部固定后同步高度，避免内容被盖住
(function () {
  const syncHeader = () => {
    const h = document.querySelector("header");
    if (h) document.documentElement.style.setProperty("--hdr", h.offsetHeight + "px");
  };
  window.addEventListener("resize", syncHeader);
  window.addEventListener("load", syncHeader);
  setInterval(syncHeader, 1500);
  syncHeader();
})();
/* dotmaster-master-switch：点账号前的小圆点切换主号。
   放在外部脚本里（页面 CSP 是 script-src 'self'，行内 onclick 会被拦）。*/
document.addEventListener("click", async (ev) => {
  const dot = ev.target && ev.target.closest ? ev.target.closest("span.dotmaster") : null;
  if (!dot) return;
  ev.preventDefault();
  ev.stopPropagation();
  if (dot.classList.contains("on")) return;
  const addr = dot.dataset.a;
  if (!addr) return;
  if (!(await appConfirm(`把这个号设为主号？\n\n${addr}\n\n原主号会降为队员；换主号后程序会按新主号重新找已部署的合约。`))) return;
  const pw = await askPassword("输入密钥文件密码以确认切换主号", "设为主号");
  if (!pw) return;
  dot.style.opacity = "0.4";
  try {
    await api("/api/group/set-master", { address: addr, password: pw });
    V = await api("/api/state");
    render();
  } catch (err) {
    alert("切换主号失败：" + (err.message || err));
  } finally {
    dot.style.opacity = "";
  }
});
  // ---- 用一条助记词新建账号组（独立板块）----
  if ($("btnOpenNewGroup")) {
    $("btnOpenNewGroup").onclick = () => {
      const sec = $("secNewGroup");
      sec.hidden = false;
      $("ngStatus").textContent = "";
      sec.scrollIntoView({ behavior: "smooth", block: "start" });
      $("ngName").focus();
    };
  }
  if ($("ngCancel")) {
    $("ngCancel").onclick = () => {
      $("secNewGroup").hidden = true;
      $("ngStatus").textContent = "";
    };
  }
  if ($("ngCreate")) {
    $("ngCreate").onclick = async () => {
      const body = {
        name: $("ngName").value.trim(),
        mnemonic: $("ngMnemonic").value.trim().replace(/\s+/g, " "),
        start: Number($("ngStart").value || 0),
        count: Number($("ngCount").value || 24),
        masterIndex: Number($("ngMaster").value || 0),
        password: $("ngPw").value,
      };
      const st = $("ngStatus");
      if (!body.name) { st.textContent = "先填新组名称"; return $("ngName").focus(); }
      if (!body.mnemonic) { st.textContent = "先填助记词"; return $("ngMnemonic").focus(); }
      if (!body.password) { st.textContent = "先填这个新组的密码"; return $("ngPw").focus(); }
      $("ngCreate").disabled = true;
      st.textContent = "正在创建…";
      try {
        const r = await api("/api/group/create-mnemonic", body);
        $("ngMnemonic").value = "";
        $("ngPw").value = "";
        st.textContent = `✓ 已新建账号组「${r.group}」，派生 ${r.added} 个号` + (r.master ? `，主号 ${r.master}` : "") + "。切到新组就能看到。";
        V = await api("/api/state");
        render();
      } catch (err) {
        st.textContent = "创建失败：" + (err.message || err);
      } finally {
        $("ngCreate").disabled = false;
      }
    };
  }
