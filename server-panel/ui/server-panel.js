let TOKEN = new URLSearchParams(location.search).get("t") || "";
let S = null;
let W = null;
let forceWizard = false;
let view = "panel";
let fullServerId = "";
let memPw = {};
let saveTimer = null;
let mainSel = new Set();
let mainSaveTimer = null;
let deploying = false;
const statusDone = {};

const $ = (id) => document.getElementById(id);
const esc = (s) => String(s == null ? "" : s).replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

function toast(msg, isErr) {
  const el = $("toast");
  el.textContent = msg;
  el.className = "toast show" + (isErr ? " err" : "");
  clearTimeout(el._t);
  el._t = setTimeout(() => { el.className = "toast"; }, isErr ? 5200 : 2600);
}

async function api(path, body) {
  const r = await fetch(path, {
    method: body === undefined ? "GET" : "POST",
    headers: { "Content-Type": "application/json", "X-Token": TOKEN },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await r.text();
  let data = null;
  try { data = text ? JSON.parse(text) : null; } catch (e) { throw new Error(text || ("HTTP " + r.status)); }
  if (!r.ok) throw new Error((data && data.error) || ("HTTP " + r.status));
  if (data && data.error) throw new Error(data.error);
  return data;
}

function newWizard() {
  return {
    serverId: "", host: "", port: 22, user: "root", password: "", remember: false,
    groupsSel: new Set(), unlockPwd: "", unlockLocked: false, verified: false,
    bot: { deboxKey: "", deboxGroup: "", tgToken: "", tgChat: "" },
    dailyAt: "01:00", log: "", showNew: false,
  };
}

function wizardFromState(selectNew) {
  const w = newWizard();
  w.remember = !!S.rememberPassword;
  w.bot = Object.assign({ deboxKey: "", deboxGroup: "", tgToken: "", tgChat: "" }, S.bot || {});
  w.dailyAt = S.dailyAt || "01:00";
  const list = S.servers || [];
  if (selectNew) {
    w.serverId = "__new__"; w.showNew = true; w.host = "";
  } else {
    const sv = list.find((x) => x.id === S.selectedId) || list[0];
    if (sv) {
      w.serverId = sv.id; w.host = sv.host || ""; w.port = sv.port || 22; w.user = sv.user || "root";
      w.password = sv.password || memPw[sv.id] || "";
      if (sv.password) memPw[sv.id] = sv.password;
    } else {
      w.serverId = "__new__"; w.showNew = true;
    }
  }
  const refs = S.selectedGroups || [];
  if (refs.length) w.groupsSel = new Set(refs.map((r) => r.name));
  else w.groupsSel = new Set((S.groups || []).filter((g) => g.local && !g.empty).map((g) => g.name));
  return w;
}

function groupByName(name) { return (S.groups || []).find((g) => g.name === name); }
function selectedRefs() {
  const out = [];
  for (const name of W.groupsSel) {
    const g = groupByName(name);
    if (g && !g.empty) out.push({ name: g.name, path: g.path });
  }
  return out;
}
function serverObj(id) {
  if (id === "__new__") return { id: "", host: W.host.trim(), port: +W.port || 22, user: W.user || "root", password: W.remember ? W.password : "" };
  return (S.servers || []).find((x) => x.id === id) || null;
}

function currentServersPayload() {
  const srv = (S.servers || []).map((x) => Object.assign({}, x));
  const pw = W.remember ? W.password : "";
  if (W.serverId === "__new__") {
    if (W.host.trim()) srv.push({ id: "", host: W.host.trim(), port: +W.port || 22, user: W.user || "root", password: pw, groups: [], dailyAt: W.dailyAt });
  } else if (W.serverId) {
    const i = srv.findIndex((x) => x.id === W.serverId);
    if (i >= 0) srv[i] = Object.assign({}, srv[i], { host: W.host.trim() || srv[i].host, port: +W.port || 22, user: W.user || "root", password: pw, dailyAt: W.dailyAt });
  }
  if (!W.remember) for (const x of srv) x.password = "";
  return srv;
}

function hasBotConfigured(bot) {
  const b = bot || {};
  return !!(String(b.deboxKey || "").trim() || String(b.deboxGroup || "").trim() || String(b.tgToken || "").trim() || String(b.tgChat || "").trim());
}

function syncMainSelFromState() {
  mainSel = new Set((S && S.selectedGroups ? S.selectedGroups : []).map((r) => r.name));
}

function mainSelectedRefs() {
  const out = [];
  for (const g of (S.groups || [])) {
    if (!g.empty && mainSel.has(g.name)) out.push({ name: g.name, path: g.path });
  }
  return out;
}

// 主视图直接改配置时使用：以当前 S 为准（不依赖向导 W），保留已记住的服务器密码。
async function saveStateConfig(overrides) {
  const cfg = {
    onboarded: !!S.onboarded,
    servers: (S.servers || []).map((x) => ({
      id: x.id || "", host: x.host || "", port: +x.port || 22, user: x.user || "root",
      password: x.password || memPw[x.id] || "",
      groups: Array.isArray(x.groups) ? x.groups : [],
      dailyAt: x.dailyAt || S.dailyAt || "01:00",
      lastDeploy: x.lastDeploy || "",
    })),
    selectedId: S.selectedId || "",
    selectedGroups: S.selectedGroups || [],
    extraGroups: S.extraGroups || [],
    rememberPassword: !!S.rememberPassword,
    bot: S.bot || { deboxKey: "", deboxGroup: "", tgToken: "", tgChat: "" },
    dailyAt: S.dailyAt || "01:00",
    lastDownloadDir: S.lastDownloadDir || "",
  };
  if (overrides) Object.assign(cfg, overrides);
  const st = await api("/api/server/save", { config: cfg });
  S = st;
  syncMainSelFromState();
  return st;
}

function resetUnlockForGroupChange() {
  if (!W || !(W.unlockLocked || W.verified)) return false;
  W.verified = false;
  W.unlockLocked = false;
  return true;
}

function showUnlockChangedHint() {
  const h = $("pwdHint");
  if (h) { h.className = "warn"; h.textContent = "账户组已变更，请重新点「确认并锁定」校验解锁密码。"; }
}

function afterGroupSelectionChange() {
  const reset = resetUnlockForGroupChange();
  if (reset) {
    renderWizard();
    showUnlockChangedHint();
  }
  schedulePersist({ silent: true });
}

async function persist(opts) {
  if (!S || !W) return;
  opts = opts || {};
  const cfg = {
    onboarded: !!S.onboarded,
    servers: currentServersPayload(),
    selectedId: W.serverId === "__new__" ? "" : W.serverId,
    selectedGroups: selectedRefs(),
    extraGroups: S.extraGroups || [],
    rememberPassword: !!W.remember,
    bot: W.bot,
    dailyAt: W.dailyAt || "01:00",
    lastDownloadDir: S.lastDownloadDir || "",
  };
  try {
    const prevCount = (S.servers || []).length;
    const st = await api("/api/server/save", { config: cfg });
    S = st;
    syncMainSelFromState();
    if (W.serverId === "__new__" && W.host.trim()) {
      const sv = (S.servers || []).find((x) => x.host === W.host.trim() && (x.port || 22) === (+W.port || 22) && (x.user || "root") === (W.user || "root"));
      if (sv) {
        W.serverId = sv.id; W.showNew = false;
        if (W.password) memPw[sv.id] = W.password;
        schedulePersist({ silent: true });
      }
    }
    if (opts.rerender || prevCount !== (S.servers || []).length) render();
    return true;
  } catch (e) {
    if (!opts.silent) toast(e.message, true);
    return false;
  }
}

function schedulePersist(opts) {
  clearTimeout(saveTimer);
  saveTimer = setTimeout(() => persist(Object.assign({ silent: true }, opts || {})), 500);
}

// ---------- render ----------
function updateNav() {
  const full = view === "full";
  if ($("navPanel")) $("navPanel").className = "small" + (!full ? " go" : "");
  if ($("navFull")) $("navFull").className = "small" + (full ? " go" : "");
}

function render() {
  if (!S) return;
  if (view === "full") {
    $("fullView").hidden = false;
    $("wizard").hidden = true;
    $("main").hidden = true;
    updateNav();
    return;
  }
  $("fullView").hidden = true;
  const viewingMain = !!(S.onboarded && !forceWizard && (S.servers || []).length > 0);
  $("wizard").hidden = viewingMain;
  $("main").hidden = !viewingMain;
  if (viewingMain) renderMain(); else renderWizard();
  updateNav();
}

function fillFullServerSelect(activeId) {
  const sel = $("fullServerSel");
  if (!sel) return;
  const list = S.servers || [];
  if (list.length < 2) { sel.style.display = "none"; return; }
  sel.innerHTML = list.map((s) => `<option value="${esc(s.id)}" ${s.id === activeId ? "selected" : ""}>${esc(s.host)}${s.port && s.port !== 22 ? ":" + s.port : ""}</option>`).join("");
  sel.style.display = "";
}

async function openFull(id) {
  if (!S || !(S.servers || []).length) {
    toast("请先在「服务器操作面板」完成部署或添加服务器", true);
    view = "panel";
    render();
    return;
  }
  const list = S.servers || [];
  const sv = list.find((x) => x.id === id) || list.find((x) => x.id === S.selectedId) || list[0];
  fullServerId = sv.id;
  view = "full";
  render();
  $("fullHost").textContent = " · " + sv.host + (sv.port && sv.port !== 22 ? ":" + sv.port : "");
  fillFullServerSelect(sv.id);
  $("fullFrame").style.display = "none";
  $("fullFrame").src = "about:blank";
  $("fullMsg").style.display = "block";
  $("fullMsg").textContent = "正在通过 SSH 隧道连接服务器界面…";
  try {
    const res = await api("/api/server/action", serverActionPayload(sv, { action: "open", embed: true }));
    $("fullFrame").src = res.url;
    $("fullFrame").style.display = "block";
    $("fullMsg").style.display = "none";
  } catch (e) {
    $("fullMsg").style.display = "block";
    $("fullMsg").textContent = "打开失败：" + e.message + "\n请确认服务器已部署且能连接，或先用「测试连接 / 查看状态」排查。";
  }
}

async function openFullInBrowser() {
  const list = S.servers || [];
  const sv = list.find((x) => x.id === fullServerId) || list.find((x) => x.id === S.selectedId) || list[0];
  if (!sv) return toast("还没有服务器", true);
  try {
    await api("/api/server/action", serverActionPayload(sv, { action: "open", embed: false }));
    toast("已用默认浏览器打开服务器完整界面");
  } catch (e) { toast(e.message, true); }
}

function renderWizard() {
  $("verLine").textContent = S.version ? ("v" + S.version) : "";
  $("wizUser").value = W.user || "root";
  $("wizPort").value = W.port || 22;
  $("wizSrvPwd").value = W.password || "";
  $("wizRemember").checked = !!W.remember;
  $("wizPubKey").value = S.publicKey || "";
  const kpEl = $("wizKeyPath");
  if (kpEl) kpEl.textContent = S.keyPath || "（点右侧“不知道怎么获取？点这里获取”生成）";
  $("wizUnlockPwd").value = W.unlockPwd || "";
  $("wizUnlockPwd").disabled = !!W.unlockLocked;
  $("btnVerify").hidden = !!W.unlockLocked;
  $("btnResetPwd").hidden = !W.unlockLocked;
  $("btnDeploy").disabled = deploying;
  $("wizDailyAt").value = W.dailyAt || "01:00";
  $("botDeboxKey").value = W.bot.deboxKey || "";
  $("botDeboxGroup").value = W.bot.deboxGroup || "";
  $("botTgToken").value = W.bot.tgToken || "";
  $("botTgChat").value = W.bot.tgChat || "";

  // 服务器选择器
  const list = S.servers || [];
  const hasServers = list.length > 0;
  if ($("aliyunCta")) $("aliyunCta").hidden = hasServers;
  if ($("aliyunSmall")) $("aliyunSmall").hidden = !hasServers;
  const multi = list.length >= 2;
  const editingNew = W.showNew || W.serverId === "__new__" || list.length === 0;
  let html = "";
  if (multi) {
    html += `<label class="lb" for="wizServerSel">服务器 IP（多台服务器可下拉选择）</label><div class="row"><select id="wizServerSel" style="flex:1;min-width:240px">`;
    for (const s of list) html += `<option value="${esc(s.id)}" ${s.id === W.serverId ? "selected" : ""}>${esc(s.host)}${s.port && s.port !== 22 ? ":" + s.port : ""}（${esc(s.user || "root")}）</option>`;
    html += `<option value="__new__" ${W.serverId === "__new__" ? "selected" : ""}>＋ 新增服务器…</option></select>`;
    if (!editingNew) html += `<button type="button" class="small" data-act="add-server">＋ 添加服务器</button>`;
    html += `</div>`;
    if (editingNew) {
      html += `<label class="lb" for="wizHost" style="margin-top:10px">新服务器 IP</label><div class="row"><input id="wizHost" type="text" value="${esc(W.host)}" placeholder="例如 47.100.1.2" style="flex:1;min-width:240px"><button type="button" class="small" data-act="back-existing">返回已有服务器</button></div>`;
    }
  } else {
    html += `<label class="lb" for="wizHost">服务器 IP</label><div class="row"><input id="wizHost" type="text" value="${esc(W.host)}" placeholder="例如 47.100.1.2" style="flex:1;min-width:240px">`;
    if (list.length === 1 && editingNew) html += `<button type="button" class="small" data-act="back-existing">返回已有服务器</button>`;
    if (list.length >= 1 && !editingNew) html += `<button type="button" class="small" data-act="add-server">＋ 添加另一台服务器</button>`;
    html += `</div>`;
  }
  $("serverPickerWrap").innerHTML = html;

  // 账户组列表
  const groups = S.groups || [];
  const gl = $("groupList");
  gl.innerHTML = groups.map((g) => {
    const checked = W.groupsSel.has(g.name);
    const disabled = g.empty ? "disabled" : "";
    const tags = [];
    if (g.local) tags.push('<span class="chip loc">本地</span>'); else tags.push('<span class="chip">外部路径</span>');
    if (g.empty) tags.push('<span class="chip off">空组</span>');
    return `<label class="grp"><input type="checkbox" class="grpChk" value="${esc(g.name)}" ${checked ? "checked" : ""} ${disabled}>
      <span><b>${esc(g.name)}</b><div class="muted" style="font-size:11px">${g.count || 0} 个号${g.master ? " · 主号 " + esc(g.master.slice(0, 8)) + "…" + esc(g.master.slice(-4)) : ""}</div></span>
      <span class="meta">${tags.join(" ")}</span></label>`;
  }).join("") || `<div class="muted">还没有账户组。请先在本地“设置”里导入账号，或在上方扫描/读取路径、导入或新建组。</div>`;

  // 账户组快速单选下拉
  const gSel = $("wizGroupSingle");
  if (gSel) {
    gSel.innerHTML = '<option value="">快速单选账户组…</option>' +
      groups.filter((g) => !g.empty).map((g) => `<option value="${esc(g.name)}">${esc(g.name)}（${g.count || 0} 个号）</option>`).join("");
    gSel.value = "";
  }

  // 解锁密码提示
  const hint = $("pwdHint");
  if (W.unlockLocked) {
    hint.className = "lockhint";
    hint.textContent = "✓ 已确认，输入框已锁定（可解锁所选账户组）。解锁密码只在内存使用、本机不保存；部署时上传到服务器 /opt/dreambot/password（与账户组目录分开）。要修改请点“重填密码”。";
  } else {
    hint.className = "muted";
    hint.innerHTML = '点「确认并锁定」会逐组校验所选账户组能否用此密码解锁；全部通过后输入框锁定。解锁密码只在内存使用、本机不保存，确认后才随部署上传到服务器 <code>/opt/dreambot/password</code>（与账户组数据目录分开，不会和账户组放同一目录）。';
  }

  // 日志
  const logEl = $("deployLog");
  if (W.log) { logEl.hidden = false; logEl.textContent = W.log; logEl.scrollTop = logEl.scrollHeight; } else { logEl.hidden = true; }
  bindWizardInputs();
}

function renderServerPickerOnly() {
  // 轻量更新选择器（用于主机输入后未触发整体重绘时）
  renderWizard();
}

function bindWizardInputs() {
  const bindChange = (id, fn) => {
    const el = $(id);
    if (!el || el._bound) return;
    el._bound = true;
    el.addEventListener("change", fn);
  };
  bindChange("wizUser", () => { W.user = $("wizUser").value.trim() || "root"; persist({ rerender: true }); });
  bindChange("wizPort", () => { W.port = +$("wizPort").value || 22; persist({ rerender: true }); });
  bindChange("wizHost", () => { W.host = $("wizHost").value.trim(); persist({ rerender: true }); });
  bindChange("wizSrvPwd", () => {
    W.password = $("wizSrvPwd").value;
    if (W.serverId && W.serverId !== "__new__") memPw[W.serverId] = W.password;
    schedulePersist({ silent: false });
  });
  bindChange("wizRemember", () => { W.remember = $("wizRemember").checked; schedulePersist({ silent: false }); });
  bindChange("wizUnlockPwd", () => {
    W.unlockPwd = $("wizUnlockPwd").value;
    if (W.verified) { W.verified = false; W.unlockLocked = false; }
  });
  bindChange("wizDailyAt", () => { W.dailyAt = $("wizDailyAt").value || "01:00"; schedulePersist({ silent: true }); });
  bindChange("botDeboxKey", () => { W.bot.deboxKey = $("botDeboxKey").value.trim(); schedulePersist({ silent: true }); });
  bindChange("botDeboxGroup", () => { W.bot.deboxGroup = $("botDeboxGroup").value.trim(); schedulePersist({ silent: true }); });
  bindChange("botTgToken", () => { W.bot.tgToken = $("botTgToken").value.trim(); schedulePersist({ silent: true }); });
  bindChange("botTgChat", () => { W.bot.tgChat = $("botTgChat").value.trim(); schedulePersist({ silent: true }); });
  const sel = $("wizServerSel");
  if (sel) sel.addEventListener("change", () => {
    if (sel.value === "__new__") {
      W.serverId = "__new__"; W.showNew = true; W.host = ""; W.port = 22; W.user = "root"; W.password = ""; W.showNew = true;
      if (W.unlockLocked) { W.unlockPwd = ""; W.unlockLocked = false; W.verified = false; }
      renderWizard();
    } else {
      const sv = (S.servers || []).find((x) => x.id === sel.value);
      if (sv) {
        W.serverId = sv.id; W.showNew = false; W.host = sv.host || ""; W.port = sv.port || 22; W.user = sv.user || "root";
        W.password = sv.password || memPw[sv.id] || "";
        if (sv.password) memPw[sv.id] = sv.password;
      }
      schedulePersist({ silent: true });
      renderWizard();
    }
  });
  const gs = $("wizGroupSingle");
  if (gs && !gs._bound) {
    gs._bound = true;
    gs.addEventListener("change", () => {
      if (!gs.value) return;
      W.groupsSel = new Set([gs.value]);
      updateGroupChecks();
      afterGroupSelectionChange();
    });
  }
  const gl = $("groupList");
  if (gl && !gl._bound) {
    gl._bound = true;
    gl.addEventListener("change", (e) => {
      const cb = e.target.closest(".grpChk");
      if (!cb) return;
      if (cb.checked) W.groupsSel.add(cb.value); else W.groupsSel.delete(cb.value);
      afterGroupSelectionChange();
    });
  }
}

function renderMain() {
  $("verLine").textContent = S.version ? ("v" + S.version) : "";
  $("dlDir").textContent = S.downloadsDir || "";
  renderMainServers();
  renderMainGroups();
  // 自动检查一次状态
  const list = S.servers || [];
  for (const sv of list) {
    if (!statusDone[sv.id]) {
      statusDone[sv.id] = true;
      runStatus(sv.id).catch(() => {});
    }
  }
}

function renderMainServers() {
  const list = S.servers || [];
  const wrap = $("serverList");
  $("noServer").hidden = list.length > 0;
  wrap.innerHTML = list.map((sv) => {
    const groups = (sv.groups || []);
    const isCurrent = sv.id === S.selectedId;
    return `<div class="card" style="margin-bottom:10px" data-sv="${esc(sv.id)}">
      <div class="srv">
        <span class="host">${esc(sv.host)}${sv.port && sv.port !== 22 ? ":" + sv.port : ""}</span>
        <span class="chip">${esc(sv.user || "root")}</span>
        ${isCurrent ? '<span class="chip on">当前服务器</span>' : ""}
        <span class="chip" id="st-${esc(sv.id)}">状态未知</span>
        <span class="muted">每天 ${esc(sv.dailyAt || S.dailyAt || "01:00")} 自动开跑${sv.lastDeploy ? " · 上次部署 " + esc(sv.lastDeploy) : ""}</span>
      </div>
      <div class="muted">已部署账户组：${groups.length ? groups.map((g) => `<span class="chip">${esc(g)}</span>`).join(" ") : "（未记录）"}</div>
      <div class="btns">
        ${isCurrent ? "" : `<button type="button" class="small" data-act="select-server" data-id="${esc(sv.id)}">设为当前</button>`}
        <button type="button" class="small" data-act="edit-server" data-id="${esc(sv.id)}">编辑</button>
        <button type="button" class="small" data-act="test" data-id="${esc(sv.id)}">测试连接</button>
        <button type="button" class="small" data-act="status" data-id="${esc(sv.id)}">查看状态</button>
        <button type="button" class="small go" data-act="open-embed" data-id="${esc(sv.id)}">完整功能（面板内打开）</button>
        <button type="button" class="small" data-act="open" data-id="${esc(sv.id)}">用浏览器打开</button>
        <button type="button" class="small" data-act="start" data-id="${esc(sv.id)}">启动服务</button>
        <button type="button" class="small" data-act="stop" data-id="${esc(sv.id)}">停止</button>
        <button type="button" class="small" data-act="restart" data-id="${esc(sv.id)}">重启服务</button>
        <button type="button" class="small" data-act="daily" data-id="${esc(sv.id)}">开始今日任务</button>
        <button type="button" class="small" data-act="harvest" data-id="${esc(sv.id)}">全组归集</button>
        <button type="button" class="small" data-act="results" data-id="${esc(sv.id)}">拉取结果</button>
        <button type="button" class="small" data-act="redeploy" data-id="${esc(sv.id)}" title="重新部署服务器端并同步所选账户组与解锁密码（约 1~2 分钟）">同步账户组与密码</button>
        <button type="button" class="small danger" data-act="del" data-id="${esc(sv.id)}">删除</button>
      </div>
      <pre class="out" id="out-${esc(sv.id)}"></pre>
    </div>`;
  }).join("");
}

function renderMainGroups() {
  const groups = S.groups || [];
  const tbl = $("localGroupTable");
  if (!tbl) return;
  const selectable = groups.filter((g) => !g.empty);
  tbl.innerHTML = `<tr><th>选</th><th>组名</th><th>账号数</th><th>主号</th><th>状态</th><th>路径</th></tr>` +
    (groups.map((g) => {
      const checked = mainSel.has(g.name) && !g.empty;
      const tags = [];
      tags.push(checked ? '<span class="chip on">已选</span>' : '<span class="chip">未选</span>');
      if (g.local) tags.push('<span class="chip loc">本地</span>'); else tags.push('<span class="chip">外部路径</span>');
      if (g.empty) tags.push('<span class="chip off">空组</span>');
      return `<tr>
        <td><input type="checkbox" class="mainGrpChk" value="${esc(g.name)}" ${checked ? "checked" : ""} ${g.empty ? "disabled" : ""} aria-label="选择账户组 ${esc(g.name)}"></td>
        <td><b>${esc(g.name)}</b></td>
        <td>${g.count || 0}</td>
        <td class="mono">${g.master ? esc(g.master) : "—"}</td>
        <td>${tags.join(" ")}</td>
        <td class="mono">${esc(g.path)}</td>
      </tr>`;
    }).join("") || `<tr><td colspan="6" class="muted">没有账户组。请进设置向导扫描/读取、导入或新建组。</td></tr>`);
  const meta = $("mainGroupMeta");
  if (meta) {
    const selectedCount = selectable.filter((g) => mainSel.has(g.name)).length;
    meta.textContent = `已选 ${selectedCount} / ${selectable.length} 个可用组` + (selectable.length ? "" : "（暂时没有可用组）");
  }
  const all = $("mainGroupAll");
  if (all) {
    const picked = selectable.filter((g) => mainSel.has(g.name)).length;
    all.checked = selectable.length > 0 && picked === selectable.length;
    all.indeterminate = picked > 0 && picked < selectable.length;
    all.disabled = selectable.length === 0;
  }
  const single = $("mainGroupSingle");
  if (single) {
    single.innerHTML = '<option value="">快速单选账户组…</option>' + selectable.map((g) => `<option value="${esc(g.name)}">${esc(g.name)}（${g.count || 0} 个号）</option>`).join("");
    single.value = "";
  }
}

function setOut(id, text, show) {
  const el = $("out-" + id);
  if (!el) return;
  if (show === false) { el.classList.remove("show"); return; }
  el.textContent = text;
  el.classList.add("show");
  el.scrollTop = el.scrollHeight;
}

function serverActionPayload(sv, extra) {
  return Object.assign({
    server: Object.assign({}, sv, { password: sv.password || memPw[sv.id] || "" }),
    keyPath: S.keyPath || "",
  }, extra || {});
}

function testResultText(res) {
  if (res == null) return "";
  if (typeof res === "string") return res;
  if (res.out) return res.out;
  const labels = [
    ["ok", "结果"], ["hostname", "主机名"], ["host", "主机"], ["os", "系统"], ["kernel", "内核"],
    ["hasDreambot", "已安装 DreamBot"], ["service", "服务状态"], ["pubkeyInstalled", "本机公钥已安装"],
  ];
  const lines = [];
  for (const [k, label] of labels) {
    if (res[k] === undefined || res[k] === null || res[k] === "") continue;
    let v = res[k];
    if (typeof v === "boolean") v = v ? "是" : "否";
    lines.push(label + "：" + v);
  }
  if (res.error) lines.push("错误：" + res.error);
  return lines.length ? lines.join("\n") : JSON.stringify(res, null, 2);
}

async function doTest(id) {
  const sv = (S.servers || []).find((x) => x.id === id);
  if (!sv) return;
  const badge = $("st-" + id);
  if (badge) { badge.textContent = "测试中…"; badge.className = "chip"; }
  setOut(id, "正在测试连接（SSH）…", true);
  try {
    let res;
    try {
      res = await api("/api/server/action", serverActionPayload(sv, { action: "test" }));
    } catch (e) {
      if (!/未知操作|未知|不支持|unknown/i.test(e.message || "")) throw e;
      res = await api("/api/server/action", serverActionPayload(sv, { action: "status" }));
      const out = res.out || "";
      setOut(id, "（后端暂未提供 test 动作，已改用查看状态）\n" + out, true);
      if (badge) {
        const active = /^active$/m.test(out);
        badge.textContent = active ? "运行中" : "未运行/异常";
        badge.className = "chip " + (active ? "on" : "off");
      }
      toast("测试连接完成（已查看状态）");
      return;
    }
    setOut(id, testResultText(res) || "连接正常", true);
    if (badge) {
      const outText = (res && res.out) || "";
      const svc = res && res.service ? String(res.service) : "";
      const svcActive = /dreambot[：:]\s*active/i.test(outText) || /^active$/m.test(outText);
      if (res && res.ok === false) { badge.textContent = "连接失败"; badge.className = "chip off"; }
      else if (svc) { const on = /active|running/i.test(svc); badge.textContent = on ? "运行中" : "未运行/异常"; badge.className = "chip " + (on ? "on" : "off"); }
      else if (svcActive) { badge.textContent = "运行中"; badge.className = "chip on"; }
      else { badge.textContent = "连接正常"; badge.className = "chip on"; }
    }
    toast("测试连接完成");
  } catch (e) {
    if (badge) { badge.textContent = "连接失败"; badge.className = "chip off"; }
    setOut(id, e.message, true);
    toast(e.message, true);
  }
}

function pushConfigText(res) {
  if (!res) return "推送配置已写入服务器";
  if (res.out) return res.out;
  if (Array.isArray(res.wrote) && res.wrote.length) return "已写入服务器：" + res.wrote.join("、");
  if (Array.isArray(res.wrote)) return "服务器端没有可写入的推送项（DeBox / Telegram 均未配置）";
  return "推送配置已保存并推送到服务器";
}

async function pushConfigForServer(sv) {
  const target = sv || (S.servers || []).find((x) => x.id === S.selectedId) || (S.servers || [])[0];
  if (!target) return { ok: false, error: "还没有服务器，请先添加服务器" };
  if (!hasBotConfigured(S.bot)) return { ok: false, error: "还没有填写推送配置（DeBox / Telegram 都为空），请先在设置向导里填写并保存" };
  try {
    const res = await api("/api/server/action", serverActionPayload(target, { action: "pushconfig" }));
    return { ok: true, id: target.id, text: pushConfigText(res) };
  } catch (e) {
    if (/未知操作|未知|不支持|unknown/i.test(e.message || "")) {
      return { ok: false, id: target.id, error: "后端暂未提供 pushconfig（" + e.message + "）。可点「同步账户组与密码」重新部署，让推送配置生效。" };
    }
    return { ok: false, id: target.id, error: e.message };
  }
}

function setPushStatus(msg, isErr) {
  const el = $("pushStatus");
  if (!el) return;
  el.className = isErr ? "err" : "muted";
  el.textContent = msg || "";
}

async function pushConfigFromWizard() {
  try {
    await persist({ silent: true });
    let sv = null;
    if (W.serverId && W.serverId !== "__new__") sv = (S.servers || []).find((x) => x.id === W.serverId);
    if (!sv) sv = (S.servers || []).find((x) => x.host === W.host.trim() && (x.port || 22) === (+W.port || 22) && (x.user || "root") === (W.user || "root"));
    if (!sv) {
      const msg = "请先填写并保存服务器信息（第 1 步），或先完成一次部署，再保存推送配置。";
      setPushStatus(msg, true); toast(msg, true); return;
    }
    if (!hasBotConfigured(W.bot)) {
      const msg = "还没有填写 DeBox / Telegram 推送信息；不填可直接跳过推送。";
      setPushStatus(msg, true); toast(msg, true); return;
    }
    setPushStatus("正在保存并推送配置到服务器…", false);
    const r = await pushConfigForServer(sv);
    if (!r.ok) { setPushStatus(r.error, true); toast(r.error, true); return; }
    setPushStatus("✓ " + r.text, false);
    toast("推送配置已推送到服务器");
  } catch (e) {
    setPushStatus("推送失败：" + e.message, true);
    toast(e.message, true);
  }
}

function scheduleMainSelSave() {
  clearTimeout(mainSaveTimer);
  mainSaveTimer = setTimeout(async () => {
    try {
      await saveStateConfig({ selectedGroups: mainSelectedRefs() });
      renderMainGroups();
    } catch (e) {
      toast("保存账户组选择失败：" + e.message, true);
      syncMainSelFromState();
      renderMainGroups();
    }
  }, 450);
}

async function runStatus(id) {
  const sv = (S.servers || []).find((x) => x.id === id);
  if (!sv) return;
  const badge = $("st-" + id);
  if (badge) badge.textContent = "检查中…";
  try {
    const res = await api("/api/server/action", serverActionPayload(sv, { action: "status" }));
    const out = res.out || "";
    setOut(id, out, true);
    if (badge) {
      const active = /^active$/m.test(out);
      badge.textContent = active ? "运行中" : "未运行/异常";
      badge.className = "chip " + (active ? "on" : "off");
    }
  } catch (e) {
    if (badge) { badge.textContent = "连接失败"; badge.className = "chip off"; }
    setOut(id, e.message, true);
  }
}

async function doAction(id, action, opts) {
  const sv = (S.servers || []).find((x) => x.id === id);
  if (!sv) return;
  if (action === "status") return runStatus(id);
  if (action === "open") {
    setOut(id, "正在打开 SSH 隧道并拉起默认浏览器…", true);
    try {
      const res = await api("/api/server/action", serverActionPayload(sv, { action: "open" }));
      setOut(id, "已打开服务器网页版：\n" + res.url + "\n（如浏览器没弹出，复制此链接到浏览器；隧道在本程序运行期间有效）", true);
    } catch (e) { setOut(id, e.message, true); toast(e.message, true); }
    return;
  }
  if (action === "results") {
    const dir = (($("pullDir") && $("pullDir").value) || "").trim();
    setOut(id, "正在拉取服务器结果到 " + (dir || S.downloadsDir) + " …", true);
    try {
      const res = await api("/api/server/action", serverActionPayload(sv, { action: "results", targetDir: dir }));
      setOut(id, res.out || "完成", true);
      toast("拉取完成");
    } catch (e) { setOut(id, e.message, true); toast(e.message, true); }
    return;
  }
  if (action === "del") {
    if (!confirm("从本机列表删除服务器 " + sv.host + "？（不会卸载服务器上的程序）")) return;
    const rest = (S.servers || []).filter((x) => x.id !== id);
    S.servers = rest;
    if (S.selectedId === id) S.selectedId = (rest[0] || {}).id || "";
    if (!rest.length) S.onboarded = false;
    try {
      await saveStateConfig();
      delete memPw[id];
      if (!rest.length) { forceWizard = true; W = wizardFromState(true); }
      render();
      toast(rest.length ? "已删除" : "已删除最后一台服务器，已回到设置向导");
    } catch (e) {
      toast(e.message, true);
      await loadState();
    }
    return;
  }
  if (action === "redeploy") {
    forceWizard = true;
    W = wizardFromState(false);
    const sv = (S.servers || []).find((x) => x.id === id);
    if (sv) {
      W.serverId = sv.id; W.host = sv.host || ""; W.port = sv.port || 22; W.user = sv.user || "root";
      W.password = sv.password || memPw[sv.id] || ""; W.showNew = false;
      W.groupsSel = new Set((S.selectedGroups || []).map((r) => r.name).filter((g) => groupByName(g)));
      if (!W.groupsSel.size) W.groupsSel = new Set((sv.groups || []).filter((g) => groupByName(g)));
    }
    render();
    window.scrollTo(0, 0);
    return;
  }
  if (action === "push-config") {
    if (!hasBotConfigured(S.bot)) {
      const msg = "还没有填写推送配置（DeBox / Telegram 都为空），请先点「重新打开设置向导」填写并保存。";
      setOut(id, msg, true); toast(msg, true); return;
    }
    setOut(id, "正在把推送配置写入服务器…", true);
    const r = await pushConfigForServer(sv);
    if (!r.ok) { setOut(id, r.error, true); toast(r.error, true); return; }
    setOut(id, r.text, true);
    toast("推送配置已推送到服务器");
    return;
  }
  const labels = { start: "启动服务", stop: "停止服务", restart: "重启服务", daily: "触发每日任务", harvest: "全组归集（可能较久）", logs: "读取日志", token: "读取访问令牌" };
  setOut(id, "正在" + (labels[action] || action) + "…", true);
  const badge = $("st-" + id);
  const serviceAction = action === "start" || action === "stop" || action === "restart";
  if (badge && serviceAction) badge.textContent = "…";
  try {
    const res = await api("/api/server/action", serverActionPayload(sv, { action }));
    setOut(id, (res.out || "") + (action === "daily" || action === "harvest" ? "\n（已发送请求；进度请看服务器日志或稍后刷新状态）" : ""), true);
    if (serviceAction) setTimeout(() => runStatus(id).catch(() => {}), 800);
  } catch (e) {
    if (badge && serviceAction) { badge.textContent = "操作失败"; badge.className = "chip off"; }
    setOut(id, e.message, true); toast(e.message, true);
  }
}

// ---------- 向导操作 ----------
async function getKey() {
  try {
    const res = await api("/api/server/key");
    S.publicKey = res.publicKey; S.keyPath = res.keyPath;
    $("wizPubKey").value = res.publicKey;
    const kpEl = $("wizKeyPath");
    if (kpEl) kpEl.textContent = res.keyPath || "";
    try { await navigator.clipboard.writeText(res.publicKey); } catch (e) {}
    toast("已自动获取本机公钥并填入（已尝试复制到剪贴板）");
  } catch (e) { toast(e.message, true); }
}

function copyKey() {
  const el = $("wizPubKey");
  if (!el.value) return toast("还没有公钥，先点获取", true);
  el.select();
  try { document.execCommand("copy"); } catch (e) {}
  navigator.clipboard && navigator.clipboard.writeText(el.value).catch(() => {});
  toast("公钥已复制");
}

function updateGroupChecks() {
  document.querySelectorAll(".grpChk").forEach((cb) => { cb.checked = W.groupsSel.has(cb.value); });
}

async function verifyPwd() {
  const pwd = $("wizUnlockPwd").value;
  W.unlockPwd = pwd;
  if (!pwd) { $("pwdHint").className = "err"; $("pwdHint").textContent = "请先输入解锁密码"; return false; }
  const refs = selectedRefs();
  if (!refs.length) { toast("请先在“账户组”里至少勾选一个组", true); return false; }
  const btn = $("btnVerify");
  if (btn) { btn.disabled = true; btn.textContent = "校验中…"; }
  const failed = [];
  for (const ref of refs) {
    try {
      await api("/api/server/verify", { path: ref.path, password: pwd });
    } catch (e) {
      failed.push("组「" + ref.name + "」：" + e.message);
    }
  }
  if (failed.length) {
    if (btn) { btn.disabled = false; btn.textContent = "确认并锁定"; }
    W.verified = false; W.unlockLocked = false;
    $("pwdHint").className = "err";
    $("pwdHint").textContent = "解锁失败：" + failed.join("；") + "。已拒绝上传，部署不会继续；请检查密码或账户组。";
    return false;
  }
  W.verified = true; W.unlockLocked = true;
  if ($("wizUnlockPwd")) $("wizUnlockPwd").type = "password";
  if (btn) { btn.disabled = false; btn.textContent = "确认并锁定"; }
  renderWizard();
  toast("已确认 " + refs.length + " 个账户组，输入框已锁定（密码只保留在内存）");
  return true;
}

async function reloadState(keepSel) {
  const st = await api("/api/server/state");
  S = st;
  syncMainSelFromState();
  if (W) {
    const names = new Set((st.groups || []).map((g) => g.name));
    for (const n of [...W.groupsSel]) if (!names.has(n)) W.groupsSel.delete(n);
    if (keepSel) for (const n of keepSel) W.groupsSel.add(n);
  }
}

async function readPath(importIt) {
  const path = $("grpPath").value.trim();
  if (!path) return toast("请先填写目录路径或 keys.json 路径", true);
  try {
    await persist({ silent: true });
    if (!importIt) {
      // 优先尝试目录扫描（后端支持 group action=scan 时）；不支持则回退为单组路径读取。
      let scanned = null;
      try {
        scanned = await api("/api/server/group", { action: "scan", path });
      } catch (e) {
        if (!/未知操作|未知|不支持|unknown/i.test(e.message || "")) throw e;
      }
      if (scanned) {
        const list = Array.isArray(scanned.groups) ? scanned.groups : (scanned.group ? [scanned.group] : []);
        const extras = S.extraGroups || [];
        const groups = S.groups || [];
        const picked = [];
        const renamed = [];
        const normPath = (p) => String(p || "").replace(/\\/g, "/").toLowerCase();
        for (const g of list) {
          if (!g || !g.name || !g.path) continue;
          const isEmpty = !!g.empty || (g.count != null && Number(g.count) <= 0);
          if (isEmpty) continue;
          const samePath = groups.find((x) => normPath(x.path) === normPath(g.path));
          let name = samePath ? samePath.name : g.name;
          if (!samePath) {
            if (groups.some((x) => x.name === name)) {
              const base = g.name + "-外部";
              let cand = base;
              let n = 2;
              while (groups.some((x) => x.name === cand)) { cand = base + n; n++; }
              renamed.push(g.name + " → " + cand);
              name = cand;
            }
            groups.push({ name, path: g.path, local: !!g.local, count: g.count || 0, master: g.master || "" });
            if (!g.local && !extras.some((x) => x.name === name)) extras.push({ name, path: g.path });
          }
          W.groupsSel.add(name);
          picked.push(name);
        }
        S.extraGroups = extras;
        S.groups = groups;
        if (!picked.length) return toast("这个路径里没有可用账户组（空组或没有 keys.json）", true);
        await persist({ silent: true });
        await reloadState(picked);
        $("grpPath").value = "";
        const reset = resetUnlockForGroupChange();
        renderWizard();
        if (reset) showUnlockChangedHint();
        toast("扫描到 " + picked.length + " 个账户组，已加入列表并勾选" + (renamed.length ? "（同名组已改名：" + renamed.join("、") + "）" : ""));
        return;
      }
    }
    const info = await api("/api/server/group", { action: "info", path });
    const g = info.group;
    if (!g || g.empty) return toast("这个路径没有可用账号（空组或 keys.json 无效）", true);
    let name = g.name;
    if (importIt) {
      name = prompt("导入为本地组名：", g.name) || "";
      if (!name.trim()) return;
      name = name.trim();
      try {
        await api("/api/server/group", { action: "import", path, name, overwrite: $("grpOverwrite").checked });
      } catch (e) {
        if (!/已存在/.test(e.message)) throw e;
        if (!confirm(e.message + "\n\n覆盖本地同名组？")) return;
        await api("/api/server/group", { action: "import", path, name, overwrite: true });
      }
      toast("已导入为本地组「" + name + "」");
    } else {
      // 仅登记为外部路径组（不复制）
      const extras = S.extraGroups || [];
      if (!extras.some((x) => x.name === name)) extras.push({ name, path: g.path });
      S.extraGroups = extras;
      const groups = S.groups || [];
      if (!groups.some((x) => x.name === name)) groups.push({ name, path: g.path, local: false, count: g.count, master: g.master });
      S.groups = groups;
      toast("已登记外部路径组「" + name + "」");
    }
    await persist({ silent: true });
    await reloadState([name]);
    await persist({ silent: true });
    $("grpPath").value = "";
    const reset = resetUnlockForGroupChange();
    renderWizard();
    if (reset) showUnlockChangedHint();
  } catch (e) { toast(e.message, true); }
}

async function newGroup() {
  const name = (prompt("新组名（只能包含文字、数字、_、-、.）：", "") || "").trim();
  if (!name) return;
  const path = $("grpPath").value.trim();
  try {
    await persist({ silent: true });
    try {
      await api("/api/server/group", { action: "new", name, path, overwrite: $("grpOverwrite").checked });
    } catch (e) {
      if (!/已存在/.test(e.message)) throw e;
      if (!confirm(e.message + "\n\n覆盖本地同名组？")) return;
      await api("/api/server/group", { action: "new", name, path, overwrite: true });
    }
    await reloadState([name]);
    await persist({ silent: true });
    $("grpPath").value = "";
    const reset = resetUnlockForGroupChange();
    renderWizard();
    if (reset) showUnlockChangedHint();
    toast(path ? ("已新建并导入组「" + name + "」") : ("已新建空组「" + name + "」，请再导入 keys.json") + "");
  } catch (e) { toast(e.message, true); }
}

async function switchServerSelect(val) {
  if (val === "__new__") { W.serverId = "__new__"; W.showNew = true; W.host = ""; W.port = 22; W.user = "root"; W.password = ""; renderWizard(); return; }
  const sv = (S.servers || []).find((x) => x.id === val);
  if (sv) { W.serverId = sv.id; W.showNew = false; W.host = sv.host || ""; W.port = sv.port || 22; W.user = sv.user || "root"; W.password = sv.password || memPw[sv.id] || ""; }
  renderWizard();
}

async function deploy() {
  if (deploying) return;
  if (!W.host.trim()) return toast("请先填写服务器 IP", true);
  if (!W.password && !(W.serverId && S.servers && S.servers.some((x) => x.id === W.serverId && x.password))) {
    // 可能已安装公钥、密码留空也可以试；不强制
  }
  const refs = selectedRefs();
  if (!refs.length) return toast("请至少勾选一个账户组", true);
  if (!W.unlockPwd) return toast("请填写账户解锁密码", true);
  if (!W.verified) {
    const ok = await verifyPwd();
    if (!ok) return;
  }
  deploying = true;
  W.log = "";
  const logEl = $("deployLog");
  logEl.hidden = false; logEl.textContent = ""; logEl.scrollTop = 0;
  $("btnDeploy").disabled = true;
  if ($("btnVerify")) $("btnVerify").disabled = true;
  const append = (line) => { W.log += line + "\n"; logEl.textContent = W.log; logEl.scrollTop = logEl.scrollHeight; };
  try {
    await persist({ silent: true });
    const sv = serverObj(W.serverId);
    const req = {
      server: { id: (W.serverId && W.serverId !== "__new__") ? W.serverId : "", host: W.host.trim(), port: +W.port || 22, user: W.user || "root", password: W.password || "", groups: [], dailyAt: W.dailyAt },
      groups: refs,
      unlockPassword: W.unlockPwd,
      bot: W.bot,
      rememberPassword: !!W.remember,
      dailyAt: W.dailyAt || "01:00",
    };
    const resp = await fetch("/api/server/deploy", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-Token": TOKEN },
      body: JSON.stringify(req),
    });
    if (!resp.ok) {
      const t = await resp.text();
      let msg = t; try { msg = JSON.parse(t).error || t; } catch (e) {}
      append("❌ " + msg);
      toast(msg, true);
      return;
    }
    const reader = resp.body.getReader();
    const dec = new TextDecoder();
    let buf = "";
    let done = false;
    while (!done) {
      const { value, done: rd } = await reader.read();
      if (rd) break;
      buf += dec.decode(value, { stream: true });
      let idx;
      while ((idx = buf.indexOf("\n")) >= 0) {
        const line = buf.slice(0, idx).trim();
        buf = buf.slice(idx + 1);
        if (!line) continue;
        let msg; try { msg = JSON.parse(line); } catch (e) { continue; }
        if (msg.log) append(msg.log);
        if (msg.done) {
          done = true;
          if (msg.error) { append("❌ 部署失败：" + msg.error); toast("部署失败：" + msg.error, true); }
          else {
            append("✅ 部署成功！");
            if (msg.state) { S = msg.state; }
            syncMainSelFromState();
            W.unlockPwd = ""; W.unlockLocked = false; W.verified = false;
            forceWizard = false;
            render();
            toast("部署成功，已进入服务器列表");
          }
        }
      }
    }
  } catch (e) {
    append("❌ 部署请求失败：" + e.message);
    toast(e.message, true);
  } finally {
    deploying = false;
    const b = $("btnDeploy"); if (b) b.disabled = false;
    const v = $("btnVerify"); if (v) v.disabled = false;
  }
}

async function skipDeploy() {
  const editingExisting = !!(W.serverId && W.serverId !== "__new__" && (S.servers || []).some((x) => x.id === W.serverId));
  if (!editingExisting && !W.host.trim()) return toast("请先填写服务器 IP（或选择已有服务器）", true);
  try {
    if (!(await persist({ silent: true }))) return toast("保存失败，请检查后端/网络后重试", true);
    S.onboarded = true;
    if (!(await persist({ silent: true }))) { S.onboarded = false; return toast("保存失败，请检查后端/网络后重试", true); }
    forceWizard = false;
    render();
    toast("已保存。稍后可在服务器列表里点「同步账户组与密码」继续部署");
  } catch (e) { toast(e.message, true); }
}

async function openDocs(page) {
  // 直接走本地文档（由后端用默认浏览器打开）
  try {
    const r = await fetch("/api/server/open-docs", { method: "POST", headers: { "Content-Type": "application/json", "X-Token": TOKEN }, body: JSON.stringify({ page }) });
    const j = await r.json();
    if (!r.ok || j.error) throw new Error(j.error || "打开失败");
    toast("已用默认浏览器打开教程：" + (page === "domain" ? "域名注册与反向代理" : "机器人推送创建"));
  } catch (e) {
    window.open("/docs/" + page + ".html", "_blank");
  }
}

async function openURL(url) {
  try {
    await api("/api/server/open-url", { url });
  } catch (e) {
    window.open(url, "_blank");
  }
}

// ---------- 事件 ----------
document.addEventListener("click", async (e) => {
  const el = e.target.closest("[data-act]");
  if (!el) return;
  e.preventDefault();
  const act = el.dataset.act;
  const id = el.dataset.id || "";
  if (act === "toggle-eye") {
    const t = $(el.dataset.target);
    if (t && !t.disabled) t.type = t.type === "password" ? "text" : "password";
    return;
  }
  if (act === "back-local" || act === "view-panel") { view = "panel"; render(); return; }
  if (act === "view-full") { await openFull(fullServerId || S.selectedId); return; }
  if (act === "open-browser") { await openFullInBrowser(); return; }
  if (act === "open-embed") { await openFull(id); return; }
  if (act === "open-aliyun") { await openURL("https://www.aliyun.com/product/swas"); return; }
  if (act === "get-key") { await getKey(); return; }
  if (act === "copy-key") { copyKey(); return; }
  if (act === "open-bot-doc") { await openDocs("bot"); return; }
  if (act === "open-domain-doc") { await openDocs("domain"); return; }
  if (act === "grp-all") { (S.groups || []).forEach((g) => { if (!g.empty) W.groupsSel.add(g.name); }); updateGroupChecks(); afterGroupSelectionChange(); return; }
  if (act === "grp-none") { W.groupsSel.clear(); updateGroupChecks(); afterGroupSelectionChange(); return; }
  if (act === "read-path") { await readPath(false); return; }
  if (act === "import-path") { await readPath(true); return; }
  if (act === "new-group") { await newGroup(); return; }
  if (act === "verify-pwd") { await verifyPwd(); return; }
  if (act === "reset-pwd") { W.unlockLocked = false; W.verified = false; if ($("wizUnlockPwd")) $("wizUnlockPwd").type = "password"; renderWizard(); return; }
  if (act === "deploy") { await deploy(); return; }
  if (act === "skip-deploy") { await skipDeploy(); return; }
  if (act === "push-config-wiz") { await pushConfigFromWizard(); return; }
  if (act === "add-server") {
    if (!S.onboarded) {
      // 向导里：切到新增服务器
      W.serverId = "__new__"; W.showNew = true; W.host = ""; W.port = 22; W.user = "root"; W.password = "";
      if (W.unlockLocked) { W.unlockPwd = ""; W.unlockLocked = false; W.verified = false; }
      renderWizard();
    } else {
      forceWizard = true; W = wizardFromState(true);
      S.onboarded = true;
      render();
      window.scrollTo(0, 0);
    }
    return;
  }
  if (act === "edit-settings") {
    forceWizard = true;
    W = wizardFromState(false);
    render();
    window.scrollTo(0, 0);
    return;
  }
  if (act === "edit-server") {
    const sv = (S.servers || []).find((x) => x.id === id);
    forceWizard = true;
    W = wizardFromState(false);
    if (sv) {
      W.serverId = sv.id; W.showNew = false; W.host = sv.host || ""; W.port = sv.port || 22; W.user = sv.user || "root";
      W.password = sv.password || memPw[sv.id] || "";
      if (sv.password) memPw[sv.id] = sv.password;
      W.groupsSel = new Set((S.selectedGroups || []).map((r) => r.name));
    }
    render();
    window.scrollTo(0, 0);
    return;
  }
  if (act === "select-server") {
    const sv = (S.servers || []).find((x) => x.id === id);
    if (!sv) return;
    S.selectedId = id;
    try {
      await saveStateConfig();
      renderMainServers();
      for (const x of (S.servers || [])) runStatus(x.id).catch(() => {});
      toast("已把 " + sv.host + " 设为当前服务器");
    } catch (e) { toast(e.message, true); }
    return;
  }
  if (act === "back-existing") {
    const sv = (S.servers || []).find((x) => x.id === S.selectedId) || (S.servers || [])[0];
    W.showNew = false;
    if (sv) {
      W.serverId = sv.id; W.host = sv.host || ""; W.port = sv.port || 22; W.user = sv.user || "root";
      W.password = sv.password || memPw[sv.id] || "";
      if (sv.password) memPw[sv.id] = sv.password;
    }
    renderWizard();
    return;
  }
  if (act === "main-grp-none") {
    mainSel = new Set();
    renderMainGroups();
    scheduleMainSelSave();
    return;
  }
  if (act === "refresh") { await loadState(); return; }
  if (act === "test") { await doTest(id); return; }
  if (act === "push-config") {
    const targetId = id || S.selectedId || (((S.servers || [])[0] || {}).id) || "";
    if (!targetId) { toast("还没有服务器，请先添加服务器", true); return; }
    await doAction(targetId, "push-config");
    return;
  }
  if (["status", "open", "start", "stop", "restart", "daily", "harvest", "results", "del", "redeploy"].includes(act)) {
    await doAction(id, act);
    return;
  }
});

document.addEventListener("change", (e) => {
  const t = e.target;
  if (!t) return;
  if (t.id === "mainGroupAll") {
    const selectable = (S.groups || []).filter((g) => !g.empty);
    mainSel = t.checked ? new Set(selectable.map((g) => g.name)) : new Set();
    renderMainGroups();
    scheduleMainSelSave();
    return;
  }
  if (t.id === "mainGroupSingle") {
    if (!t.value) return;
    mainSel = new Set([t.value]);
    renderMainGroups();
    scheduleMainSelSave();
    return;
  }
  if (t.classList && t.classList.contains("mainGrpChk")) {
    if (t.checked) mainSel.add(t.value); else mainSel.delete(t.value);
    renderMainGroups();
    scheduleMainSelSave();
  }
});

document.addEventListener("change", (e) => {
  if (e.target && e.target.id === "fullServerSel") { openFull(e.target.value); }
});

document.addEventListener("keydown", (e) => {
  if (e.key === "Enter" && e.target && e.target.id === "wizUnlockPwd") { e.preventDefault(); verifyPwd(); }
});

async function loadState() {
  try {
    S = await api("/api/server/state");
    $("loading").hidden = true;
    syncMainSelFromState();
    W = wizardFromState(false);
    render();
  } catch (e) {
    $("loading").hidden = false;
    $("loading").textContent = "读取本机配置失败：" + e.message;
  }
}

loadState();
