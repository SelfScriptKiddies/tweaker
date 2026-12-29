// === Hooks state ===

const hooksState = {
  loaded: false,
  status: null,
  leases: [],
  selected: "all",
  tab: "inbox",
  proto: "all",
  paused: false,
  timer: null,
  seq: 0,
  events: [],
  newestId: 0,
  oldestId: 0,
  hasMore: false,
  selectedEventId: null,
  currentDetail: null,
  removalNoted: false,
  fileHints: [],
};

const HOOKS_DISABLED_MSG = "Webhooks are disabled. Set hooks.domain in the config to turn them on.";
const HOOKS_LOADING_MSG = "Loading...";
const HOOKS_STATUS_FAILED_MSG = "Could not load the hooks status. Open the tab again to retry.";
const HOOKS_RELOAD_MSG = "This changed elsewhere. Reopen the tab to load the latest version.";
const INBOX_ROW_CAP = 1000;

let hooksPending = false;
let hooksLeasesFailed = false;
let leaseHeaderSeq = 0;
let inboxLoads = 0;
let inboxPollRunning = false;
let inboxTicks = 0;
let inboxTabStopId = 0;
let showEscapes = false;

let responseSeq = 0;
let responseLeaseView = null;
let responseCorsInput = null;
let responseDefaultFields = null;
let responseRoutes = [];
let responseOpenRoute = -1;
let responseRouteFields = null;
let responseRoutePathInput = null;
let responseRoutesArea = null;
let responseMessageEl = null;
let responseSaveButton = null;
let responseSaving = false;
let dnsSeq = 0;
let dnsEntries = [];
let dnsLoadedTxt = [];
let dnsMessageEl = null;
let dnsSaveButton = null;
let dnsSaving = false;
let zoneSeq = 0;
let zoneRevision = null;
let zoneEntries = [];
let zoneMessageEl = null;
let zoneSaveButton = null;
let zoneSaving = false;
let formFieldSeq = 0;

const CONTENT_TYPE_PRESETS = [
  "text/plain; charset=utf-8",
  "application/json",
  "text/html; charset=utf-8",
];

async function api(method, path, body) {
  try {
    const opts = { method: method, headers: {}, signal: AbortSignal.timeout(15000) };
    if (body !== undefined) {
      opts.headers["Content-Type"] = "application/json";
      opts.body = JSON.stringify(body);
    }
    const res = await fetch(path, opts);
    let data = null;
    const text = await res.text();
    if (text) {
      try {
        data = JSON.parse(text);
      } catch (_) {
        data = null;
      }
    }
    return { ok: res.ok, status: res.status, data: data };
  } catch (_) {
    return { ok: false, status: 0, data: null };
  }
}

async function loadLeases() {
  const res = await api("GET", "/api/hooks/leases");
  if (res.ok && res.data && Array.isArray(res.data.leases)) {
    hooksState.leases = res.data.leases;
    hooksLeasesFailed = false;
  } else {
    hooksLeasesFailed = true;
  }
}

async function loadFileHints() {
  const res = await api("GET", "/api/files?path=%2F");
  const entries =
    res.ok && res.data && Array.isArray(res.data.entries) ? res.data.entries : [];
  hooksState.fileHints = entries.map((entry) => {
    const name = entry && entry.name != null ? String(entry.name) : "";
    return entry && entry.is_dir ? name + "/" : name;
  });
}

function renderLeaseBar() {
  const bar = document.getElementById("lease-bar");
  bar.textContent = "";

  const addChip = (label, text) => {
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "lease-chip" + (hooksState.selected === label ? " active" : "");
    btn.setAttribute("aria-pressed", hooksState.selected === label ? "true" : "false");
    btn.textContent = text;
    btn.onclick = () => selectLease(label);
    bar.appendChild(btn);
    return btn;
  };

  addChip("all", "All");

  const leases = hooksState.leases.slice().sort((a, b) => {
    if (a.label < b.label) return -1;
    if (a.label > b.label) return 1;
    return 0;
  });
  for (const lease of leases) {
    addChip(lease.label, lease.label);
  }

  const add = document.createElement("button");
  add.type = "button";
  add.className = "lease-chip";
  add.textContent = "+ New";
  add.onclick = createLease;
  bar.appendChild(add);

  if (hooksLeasesFailed) {
    const err = document.createElement("span");
    err.className = "hooks-empty error";
    err.textContent = "Could not load leases.";
    bar.appendChild(err);
  }
}

async function createLease() {
  const name = prompt("Lease name (leave empty for a random one):");
  if (name === null) return;
  const label = name.trim();
  const body = label ? { label: label } : {};
  const res = await api("POST", "/api/hooks/leases", body);
  if (!res.ok) {
    alert(res.data && res.data.error ? res.data.error : "Failed to create lease");
    return;
  }
  await loadLeases();
  if (res.data && res.data.label) selectLease(res.data.label);
}

function renderStatusLine() {
  const el = document.getElementById("hooks-status");
  el.textContent = "";
  const st = hooksState.status;
  if (!st) return;

  if (st.store && st.store.status === "failed") {
    const err = document.createElement("div");
    err.textContent = "Event store failed: " + (st.store.error || "");
    el.appendChild(err);
    const consequence = document.createElement("div");
    consequence.textContent = "Lease hosts answer 503 while the store is failed.";
    el.appendChild(consequence);
  }

  const pills = document.createElement("div");
  for (const name of ["https", "http", "dns", "smtp"]) {
    const proto = st.protocols ? st.protocols[name] : null;
    if (!proto) continue;
    const pill = document.createElement("span");
    if (proto.enabled === false) {
      pill.className = "proto-pill off";
      pill.textContent = name.toUpperCase() + " off";
    } else {
      const raw = proto.status;
      const status = raw === "up" || raw === "down" || raw === "failed" ? raw : "down";
      pill.className = "proto-pill " + status;
      pill.textContent = name.toUpperCase() + " " + status;
    }
    if (proto.error) pill.title = proto.error;
    pills.appendChild(pill);
  }
  el.appendChild(pills);

  for (const name of ["https", "http", "dns", "smtp"]) {
    const proto = st.protocols ? st.protocols[name] : null;
    if (!proto || proto.status !== "failed") continue;
    const line = document.createElement("div");
    line.textContent = name.toUpperCase() + " failed: " + (proto.error || "");
    el.appendChild(line);
  }

  const dnsProto = st.protocols ? st.protocols.dns : null;
  if (st.enabled && dnsProto && dnsProto.enabled === true && !st.public_ip) {
    const warn = document.createElement("div");
    warn.textContent = "Lease names answer no address: hooks.public_ip is not set.";
    el.appendChild(warn);
  }

  const usage = document.createElement("div");
  const u = st.usage || {};
  const events = u.events || 0;
  const bytes = u.bytes || 0;
  const dropped = u.dropped || 0;
  const hours = Number(st.retention_hours) || 0;
  const kept = hours < 48 ? hours + " hours" : Math.round(hours / 24) + " days";
  usage.textContent =
    events +
    " events, " +
    formatSize(bytes) +
    ", kept " +
    kept +
    (dropped > 0 ? ", " + dropped + " dropped" : "");
  el.appendChild(usage);
}

async function renderLeaseHeader() {
  const el = document.getElementById("lease-header");
  el.textContent = "";
  const seq = ++leaseHeaderSeq;
  if (hooksState.selected === "all") return;

  const label = hooksState.selected;
  const res = await api("GET", "/api/hooks/leases/" + encodeURIComponent(label));
  if (seq !== leaseHeaderSeq) return;

  const title = document.createElement("span");
  title.className = "lease-name";
  if (!res.ok || !res.data) {
    title.textContent = label;
    el.appendChild(title);
    const err = document.createElement("div");
    err.className = "hooks-empty error";
    err.textContent = "Could not load the lease.";
    el.appendChild(err);
    return;
  }
  const view = res.data;
  const domain = hooksState.status ? hooksState.status.domain : "";
  title.textContent = view.label + "." + domain;
  el.appendChild(title);

  const addButton = (text, handler) => {
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "file-share-button";
    btn.textContent = text;
    btn.onclick = handler;
    el.appendChild(btn);
  };

  addButton("Copy URL", () => copyText(view.addresses.url));
  addButton("Copy DNS", () => copyText(view.addresses.dns));
  addButton("Copy mail", () => copyText(view.addresses.mail));
  addButton("Delete lease", async () => {
    if (!confirm("Delete lease " + view.label + "?")) return;
    const del = await api("DELETE", "/api/hooks/leases/" + encodeURIComponent(view.label));
    if (!del.ok) {
      alert(del.data && del.data.error ? del.data.error : "Failed to delete lease");
      return;
    }
    await loadLeases();
    selectLease("all");
  });
}

function selectLease(label) {
  hooksState.selected = label;
  renderLeaseBar();
  renderLeaseHeader();

  const allMode = label === "all";
  document.body.classList.toggle("hooks-all", allMode);
  const clearBtn = document.getElementById("inbox-clear");
  if (clearBtn) clearBtn.classList.toggle("hidden", allMode);
  const responseTab = document.querySelector('.hooks-tab[data-tab="response"]');
  const dnsTab = document.querySelector('.hooks-tab[data-tab="dns"]');
  const zoneTab = document.querySelector('.hooks-tab[data-tab="zone"]');
  if (responseTab) responseTab.classList.toggle("hidden", allMode);
  if (dnsTab) dnsTab.classList.toggle("hidden", allMode);
  if (zoneTab) zoneTab.classList.toggle("hidden", !allMode);

  selectHooksTab("inbox");
  renderResponseTab();
  loadInbox();
}

function selectHooksTab(name) {
  hooksState.tab = name;
  document.querySelectorAll(".hooks-tab").forEach((btn) => {
    const active = btn.dataset.tab === name;
    btn.classList.toggle("active", active);
    btn.setAttribute("aria-pressed", active ? "true" : "false");
  });
  const panels = {
    inbox: "hooks-inbox",
    response: "hooks-response",
    dns: "hooks-dns",
    zone: "hooks-zone",
  };
  for (const [key, id] of Object.entries(panels)) {
    const panel = document.getElementById(id);
    if (panel) panel.classList.toggle("hidden", key !== name);
  }
  if (name === "inbox") {
    startInboxPolling();
  } else {
    stopInboxPolling();
  }
  if (name === "response") {
    renderResponseTab();
  }
  if (name === "dns") {
    renderDNSTab();
  }
  if (name === "zone") {
    renderZoneTab();
  }
}

async function refreshStatus() {
  const res = await api("GET", "/api/hooks/status");
  if (!res.ok || !res.data) return;
  hooksState.status = res.data;
  renderStatusLine();
}

async function initHooks() {
  if (hooksState.loaded || hooksPending) return;
  hooksPending = true;

  const disabled = document.getElementById("hooks-disabled");
  const app = document.getElementById("hooks-app");
  disabled.textContent = HOOKS_LOADING_MSG;
  disabled.classList.remove("error");
  disabled.classList.remove("hidden");

  await refreshStatus();
  hooksPending = false;

  if (!hooksState.status) {
    disabled.textContent = HOOKS_STATUS_FAILED_MSG;
    disabled.classList.add("error");
    disabled.classList.remove("hidden");
    app.classList.add("hidden");
    return;
  }
  hooksState.loaded = true;

  if (!hooksState.status.enabled) {
    disabled.textContent = HOOKS_DISABLED_MSG;
    disabled.classList.remove("error");
    disabled.classList.remove("hidden");
    app.classList.add("hidden");
    return;
  }

  disabled.classList.remove("error");
  disabled.classList.add("hidden");
  app.classList.remove("hidden");

  for (const id of ["hooks-response", "hooks-dns", "hooks-zone"]) {
    document.getElementById(id).textContent = "Nothing to show yet.";
  }

  await loadLeases();
  selectLease(hooksState.selected);
}

function startInboxPolling() {
  if (hooksState.timer !== null) return;
  if (hooksState.tab !== "inbox") return;
  const panel = document.getElementById("hooks-inbox");
  if (!panel || panel.classList.contains("hidden")) return;
  const app = document.getElementById("hooks-app");
  if (!app || app.classList.contains("hidden")) return;
  hooksState.timer = setInterval(pollInbox, 2000);
  pollInbox();
}

function stopInboxPolling() {
  if (hooksState.timer !== null) {
    clearInterval(hooksState.timer);
    hooksState.timer = null;
  }
}

function inboxParams(extra) {
  const parts = [];
  if (hooksState.selected !== "all") {
    parts.push("lease=" + encodeURIComponent(hooksState.selected));
  }
  if (hooksState.proto !== "all") {
    parts.push("proto=" + encodeURIComponent(hooksState.proto));
  }
  for (const key of Object.keys(extra)) {
    parts.push(key + "=" + encodeURIComponent(String(extra[key])));
  }
  return "/api/hooks/events?" + parts.join("&");
}

function peerSource(peer) {
  const text = peer == null ? "" : String(peer);
  if (text.startsWith("[")) {
    const end = text.indexOf("]");
    if (end > 0) return text.slice(1, end);
  }
  const first = text.indexOf(":");
  if (first > 0 && first === text.lastIndexOf(":")) return text.slice(0, first);
  return text;
}

function formatUTC(iso) {
  const text = iso == null ? "" : String(iso).replace(/(\.\d{3})\d+/, "$1");
  const d = new Date(text);
  if (isNaN(d.getTime())) return "";
  return d.toISOString().slice(11, 19);
}

function shortTarget(ev) {
  const s = (ev && ev.summary) || {};
  if (ev && ev.proto === "http") {
    return [s.method, s.target]
      .filter((v) => v !== undefined && v !== null && v !== "")
      .join(" ");
  }
  if (ev && ev.proto === "dns") return s.name == null ? "" : String(s.name);
  if (ev && ev.proto === "smtp") {
    return Array.isArray(s.rcpt) ? s.rcpt.join(", ") : "";
  }
  return "";
}

function resultText(ev) {
  const s = (ev && ev.summary) || {};
  if (ev && ev.proto === "http") return s.status == null ? "" : String(s.status);
  if (ev && ev.proto === "dns") return s.rcode == null ? "" : String(s.rcode);
  if (ev && ev.proto === "smtp") return s.code == null ? "" : String(s.code);
  return "";
}

function renderEventRow(ev) {
  const tr = document.createElement("tr");
  tr.className = "event-row" + (hooksState.selectedEventId === ev.id ? " active" : "");
  tr.dataset.id = String(ev.id);
  tr.tabIndex = String(ev.id) === String(inboxTabStopId) ? 0 : -1;
  if (hooksState.selectedEventId === ev.id) tr.setAttribute("aria-current", "true");

  const timeTd = document.createElement("td");
  timeTd.textContent = formatUTC(ev.time);
  timeTd.title = ev.time == null ? "" : String(ev.time);
  tr.appendChild(timeTd);

  const protoTd = document.createElement("td");
  protoTd.textContent = ev.proto == null ? "" : String(ev.proto).toUpperCase();
  tr.appendChild(protoTd);

  const sourceTd = document.createElement("td");
  sourceTd.textContent = peerSource(ev.peer);
  tr.appendChild(sourceTd);

  const targetTd = document.createElement("td");
  targetTd.textContent = shortTarget(ev);
  tr.appendChild(targetTd);

  const resultTd = document.createElement("td");
  resultTd.textContent = resultText(ev);
  tr.appendChild(resultTd);

  const leaseTd = document.createElement("td");
  leaseTd.className = "lease-col";
  leaseTd.textContent = ev.lease == null ? "" : String(ev.lease);
  tr.appendChild(leaseTd);

  tr.addEventListener("click", () => openEvent(ev.id));
  tr.addEventListener("keydown", (e) => {
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      openEvent(ev.id);
      return;
    }
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp" && e.key !== "Home" && e.key !== "End") {
      return;
    }
    const rows = document.querySelectorAll("#inbox-body .event-row");
    if (!rows.length) return;
    e.preventDefault();
    const current = Array.prototype.indexOf.call(rows, tr);
    let target = rows[current];
    if (e.key === "ArrowDown") target = rows[Math.min(rows.length - 1, current + 1)];
    else if (e.key === "ArrowUp") target = rows[Math.max(0, current - 1)];
    else if (e.key === "Home") target = rows[0];
    else target = rows[rows.length - 1];
    if (!target) return;
    for (const row of rows) row.tabIndex = -1;
    target.tabIndex = 0;
    inboxTabStopId = target.dataset.id;
    target.focus();
  });
  return tr;
}

function renderInbox() {
  const body = document.getElementById("inbox-body");
  if (!body) return;
  body.textContent = "";
  const active = hooksState.events.find((ev) => ev.id === hooksState.selectedEventId);
  if (active) inboxTabStopId = active.id;
  else if (hooksState.events.length) inboxTabStopId = hooksState.events[0].id;
  else inboxTabStopId = 0;
  for (const ev of hooksState.events) {
    body.appendChild(renderEventRow(ev));
  }
  const empty = document.getElementById("inbox-empty");
  if (empty) {
    empty.className = "hooks-empty";
    empty.textContent = "No requests yet.";
    empty.classList.toggle("hidden", hooksState.events.length > 0);
  }
  const older = document.getElementById("inbox-older");
  if (older) older.classList.toggle("hidden", !hooksState.hasMore);
}

function showDetailMessage(text) {
  hooksState.currentDetail = null;
  const el = document.getElementById("event-detail");
  if (!el) return;
  el.textContent = "";
  const div = document.createElement("div");
  div.className = "hooks-empty";
  div.textContent = text;
  el.appendChild(div);
}

function setInboxNotice(text) {
  const notice = document.getElementById("inbox-notice");
  if (!notice) return;
  const display = text || (hooksState.removalNoted ? "Some older events were removed." : "");
  notice.textContent = display;
  notice.classList.toggle("hidden", !display);
}

function showInboxLoadError() {
  const empty = document.getElementById("inbox-empty");
  if (!empty) return;
  empty.className = "hooks-empty error";
  empty.textContent = "Could not load events.";
  empty.classList.remove("hidden");
}

async function loadInbox() {
  const seq = ++hooksState.seq;
  hooksState.events = [];
  hooksState.newestId = 0;
  hooksState.oldestId = 0;
  hooksState.hasMore = false;
  hooksState.selectedEventId = null;
  hooksState.removalNoted = false;
  setInboxNotice("");
  renderInbox();
  showDetailMessage("Select an event.");

  inboxLoads++;
  try {
    const res = await api("GET", inboxParams({ limit: 100 }));
    if (seq !== hooksState.seq) return;
    if (!res.ok || !res.data || !Array.isArray(res.data.events)) {
      showInboxLoadError();
      return;
    }
    hooksState.events = res.data.events;
    if (hooksState.events.length) {
      hooksState.newestId = hooksState.events[0].id;
      hooksState.oldestId = hooksState.events[hooksState.events.length - 1].id;
    }
    hooksState.hasMore = !!res.data.has_more;
    renderInbox();
  } finally {
    inboxLoads--;
  }
}

function prependEvents(page) {
  if (!page.length) return [];
  const known = new Set(hooksState.events.map((e) => e.id));
  const fresh = page.filter((e) => !known.has(e.id));
  if (!fresh.length) return [];
  hooksState.events = fresh.concat(hooksState.events);
  if (hooksState.events.length > INBOX_ROW_CAP) {
    hooksState.events = hooksState.events.slice(0, INBOX_ROW_CAP);
    hooksState.oldestId = hooksState.events[hooksState.events.length - 1].id;
    hooksState.hasMore = true;
  }
  if (!hooksState.newestId || fresh[0].id > hooksState.newestId) {
    hooksState.newestId = fresh[0].id;
  }
  if (!hooksState.oldestId) {
    hooksState.oldestId = hooksState.events[hooksState.events.length - 1].id;
  }
  return fresh;
}

function prependRows(fresh) {
  const body = document.getElementById("inbox-body");
  if (!body) return;
  const wrap = document.querySelector(".inbox-list-wrap");
  const scrollTop = wrap ? wrap.scrollTop : 0;
  const before = body.offsetHeight;
  // insertBefore reverses order, so walk oldest first to keep newest at the top.
  for (let i = fresh.length - 1; i >= 0; i--) {
    body.insertBefore(renderEventRow(fresh[i]), body.firstChild);
  }
  if (wrap && scrollTop > 0) {
    wrap.scrollTop = scrollTop + (body.offsetHeight - before);
  }
  while (body.children.length > INBOX_ROW_CAP) {
    const last = body.lastElementChild;
    if (last.dataset.id === String(inboxTabStopId)) inboxTabStopId = 0;
    body.removeChild(last);
  }
  if (inboxTabStopId === 0 && body.firstElementChild) {
    const first = body.firstElementChild;
    inboxTabStopId = first.dataset.id;
    first.tabIndex = 0;
  }
  const empty = document.getElementById("inbox-empty");
  if (empty) {
    empty.className = "hooks-empty";
    empty.textContent = "No requests yet.";
    empty.classList.toggle("hidden", body.children.length > 0);
  }
  const older = document.getElementById("inbox-older");
  if (older) older.classList.toggle("hidden", !hooksState.hasMore);
}

async function pollInbox() {
  if (hooksState.paused) return;
  if (hooksState.tab !== "inbox") return;
  const panel = document.getElementById("hooks-inbox");
  if (!panel || panel.classList.contains("hidden")) return;
  if (inboxLoads > 0 || inboxPollRunning) return;
  inboxPollRunning = true;
  const seq = hooksState.seq;
  const startedEmpty = hooksState.oldestId === 0;
  let firstPage = true;
  try {
    let after = hooksState.newestId;
    let fresh = [];
    while (true) {
      const res = await api("GET", inboxParams({ after: after, limit: 500 }));
      if (seq !== hooksState.seq) return;
      if (!res.ok || !res.data || !Array.isArray(res.data.events)) {
        setInboxNotice("Could not refresh. Retrying.");
        return;
      }
      const page = res.data.events.slice().sort((a, b) => b.id - a.id);
      if (!page.length) break;
      if (startedEmpty && firstPage) {
        hooksState.hasMore = !!res.data.has_more;
        const older = document.getElementById("inbox-older");
        if (older) older.classList.toggle("hidden", !hooksState.hasMore);
      }
      firstPage = false;
      const newest = page[0].id;
      const added = prependEvents(page);
      if (added.length) fresh = added.concat(fresh);
      if (hooksState.events.length >= INBOX_ROW_CAP) break;
      if (!res.data.has_more || newest <= after) break;
      after = newest;
    }
    if (fresh.length) prependRows(fresh);
    if (seq !== hooksState.seq) return;
    setInboxNotice("");
    if (!hooksState.oldestId) return;
    const check = await api("HEAD", "/api/hooks/events/" + encodeURIComponent(hooksState.oldestId));
    if (seq !== hooksState.seq) return;
    if (check.status === 404) {
      const purgedId = hooksState.oldestId;
      const removedStop = String(inboxTabStopId) === String(purgedId);
      hooksState.events = hooksState.events.filter((e) => e.id !== purgedId);
      const rows = document.querySelectorAll("#inbox-body .event-row");
      for (const row of rows) {
        if (row.dataset.id === String(purgedId)) {
          row.parentNode.removeChild(row);
          break;
        }
      }
      const last = hooksState.events[hooksState.events.length - 1];
      hooksState.oldestId = last ? last.id : 0;
      if (removedStop) {
        inboxTabStopId = last ? last.id : 0;
        const lastRow = last
          ? document.querySelector('#inbox-body .event-row[data-id="' + String(last.id) + '"]')
          : null;
        if (lastRow) lastRow.tabIndex = 0;
      }
      hooksState.removalNoted = true;
      setInboxNotice("");
      if (!hooksState.events.length) {
        const empty = document.getElementById("inbox-empty");
        if (empty) {
          empty.className = "hooks-empty";
          empty.textContent = "No requests yet.";
          empty.classList.remove("hidden");
        }
      }
    }
  } finally {
    inboxPollRunning = false;
    inboxTicks++;
    if (inboxTicks % 15 === 0) refreshStatus();
  }
}

async function loadOlder() {
  if (!hooksState.oldestId) return;
  const seq = ++hooksState.seq;
  const before = hooksState.oldestId;
  inboxLoads++;
  try {
    const res = await api("GET", inboxParams({ before: before, limit: 100 }));
    if (seq !== hooksState.seq) return;
    if (!res.ok || !res.data || !Array.isArray(res.data.events)) {
      showInboxLoadError();
      return;
    }
    const page = res.data.events.slice().sort((a, b) => b.id - a.id);
    const known = new Set(hooksState.events.map((e) => e.id));
    const fresh = page.filter((e) => !known.has(e.id));
    hooksState.events = hooksState.events.concat(fresh);
    let dropped = 0;
    if (hooksState.events.length > INBOX_ROW_CAP) {
      dropped = hooksState.events.length - INBOX_ROW_CAP;
      hooksState.events = hooksState.events.slice(hooksState.events.length - INBOX_ROW_CAP);
      hooksState.oldestId = hooksState.events[hooksState.events.length - 1].id;
    } else if (fresh.length) {
      hooksState.oldestId = fresh[fresh.length - 1].id;
    }
    hooksState.hasMore = !!res.data.has_more;
    let removedHeight = 0;
    let scrollTop = 0;
    if (dropped > 0) {
      const rows = document.querySelectorAll("#inbox-body .event-row");
      for (let i = 0; i < dropped && i < rows.length; i++) {
        removedHeight += rows[i].offsetHeight;
      }
      const wrap = document.querySelector(".inbox-list-wrap");
      scrollTop = wrap ? wrap.scrollTop : 0;
    }
    renderInbox();
    if (dropped > 0 && scrollTop > 0) {
      const wrap = document.querySelector(".inbox-list-wrap");
      if (wrap) wrap.scrollTop = Math.max(0, scrollTop - removedHeight);
    }
  } finally {
    inboxLoads--;
  }
}

async function openEvent(id) {
  hooksState.selectedEventId = id;
  inboxTabStopId = id;
  document.querySelectorAll("#inbox-body .event-row").forEach((row) => {
    const active = row.dataset.id === String(id);
    row.classList.toggle("active", active);
    row.tabIndex = active ? 0 : -1;
    if (active) row.setAttribute("aria-current", "true");
    else row.removeAttribute("aria-current");
  });
  showDetailMessage("Loading...");
  const res = await api("GET", "/api/hooks/events/" + encodeURIComponent(id));
  if (hooksState.selectedEventId !== id) return;
  if (!res.ok || !res.data) {
    showDetailMessage("Could not load the event.");
    return;
  }
  hooksState.currentDetail = res.data;
  renderEventDetail(res.data);
}

function textOf(v) {
  return v === undefined || v === null ? "" : String(v);
}

function renderPairs(pairs) {
  const table = document.createElement("table");
  table.className = "kv-table";
  for (const pair of pairs || []) {
    const tr = document.createElement("tr");
    const name = document.createElement("td");
    name.textContent = textOf(pair && pair.name);
    const value = document.createElement("td");
    const raw = pair && pair.value;
    if (Array.isArray(raw)) {
      for (const item of raw) {
        const line = document.createElement("div");
        line.textContent = textOf(item);
        value.appendChild(line);
      }
    } else {
      value.textContent = textOf(raw);
    }
    tr.appendChild(name);
    tr.appendChild(value);
    table.appendChild(tr);
  }
  return table;
}

function isEscapableCode(code) {
  return (
    code < 0x20 ||
    code === 0x7f ||
    (code >= 0x80 && code <= 0x9f) ||
    (code >= 0x202a && code <= 0x202e) ||
    code === 0x2028 ||
    code === 0x2029 ||
    (code >= 0x2066 && code <= 0x2069)
  );
}

function appendRawText(container, text, escapes) {
  const value = text == null ? "" : String(text);
  if (!escapes) {
    container.appendChild(document.createTextNode(value));
    return;
  }
  let start = 0;
  for (let i = 0; i < value.length; ) {
    const code = value.codePointAt(i);
    const next = i + (code > 0xffff ? 2 : 1);
    if (!isEscapableCode(code)) {
      i = next;
      continue;
    }
    if (i > start) {
      container.appendChild(document.createTextNode(value.slice(start, i)));
    }
    const span = document.createElement("span");
    span.className = "escape";
    if (code === 0x0a) span.textContent = "\\n";
    else if (code === 0x0d) span.textContent = "\\r";
    else if (code === 0x09) span.textContent = "\\t";
    else if (code <= 0xff) span.textContent = "\\x" + code.toString(16).padStart(2, "0");
    else span.textContent = "\\u" + code.toString(16).padStart(4, "0");
    container.appendChild(span);
    if (code === 0x0a) container.appendChild(document.createTextNode("\n"));
    i = next;
    start = i;
  }
  if (start < value.length) {
    container.appendChild(document.createTextNode(value.slice(start)));
  }
}

function buildBodyView(
  body,
  escapes = false,
  hint = "Body not included. Use Download request body."
) {
  const wrapper = document.createElement("div");
  wrapper.className = "event-body";
  if (!body) return wrapper;
  if (body.omitted) {
    const notice = document.createElement("div");
    notice.className = "hooks-empty";
    notice.textContent = hint;
    wrapper.appendChild(notice);
    return wrapper;
  }
  if (body.encoding === "base64") {
    let bytes;
    try {
      const raw = atob(body.data || "");
      bytes = new Uint8Array(raw.length);
      for (let i = 0; i < raw.length; i++) bytes[i] = raw.charCodeAt(i);
    } catch (_) {
      const err = document.createElement("div");
      err.className = "hooks-empty";
      err.textContent = "Could not decode the body.";
      wrapper.appendChild(err);
      return wrapper;
    }
    wrapper.insertAdjacentHTML("beforeend", buildHexHTML(bytes, 0));
    return wrapper;
  }
  const pre = document.createElement("pre");
  appendRawText(pre, body.data, escapes);
  wrapper.appendChild(pre);
  return wrapper;
}

const RESPONSE_STATUS_TEXT = {
  200: "OK",
  201: "Created",
  202: "Accepted",
  203: "Non-Authoritative Information",
  204: "No Content",
  205: "Reset Content",
  206: "Partial Content",
  207: "Multi-Status",
  208: "Already Reported",
  226: "IM Used",
  300: "Multiple Choices",
  301: "Moved Permanently",
  302: "Found",
  303: "See Other",
  304: "Not Modified",
  305: "Use Proxy",
  307: "Temporary Redirect",
  308: "Permanent Redirect",
  400: "Bad Request",
  401: "Unauthorized",
  402: "Payment Required",
  403: "Forbidden",
  404: "Not Found",
  405: "Method Not Allowed",
  406: "Not Acceptable",
  407: "Proxy Authentication Required",
  408: "Request Timeout",
  409: "Conflict",
  410: "Gone",
  411: "Length Required",
  412: "Precondition Failed",
  413: "Request Entity Too Large",
  414: "Request URI Too Long",
  415: "Unsupported Media Type",
  416: "Requested Range Not Satisfiable",
  417: "Expectation Failed",
  418: "I'm a teapot",
  421: "Misdirected Request",
  422: "Unprocessable Entity",
  423: "Locked",
  424: "Failed Dependency",
  425: "Too Early",
  426: "Upgrade Required",
  428: "Precondition Required",
  429: "Too Many Requests",
  431: "Request Header Fields Too Large",
  451: "Unavailable For Legal Reasons",
  500: "Internal Server Error",
  501: "Not Implemented",
  502: "Bad Gateway",
  503: "Service Unavailable",
  504: "Gateway Timeout",
  505: "HTTP Version Not Supported",
  506: "Variant Also Negotiates",
  507: "Insufficient Storage",
  508: "Loop Detected",
  510: "Not Extended",
  511: "Network Authentication Required",
};

function requestHeadLines(http) {
  const lines = [textOf(http.method) + " " + textOf(http.target) + " " + textOf(http.http_version)];
  for (const h of http.headers || []) {
    lines.push(textOf(h && h.name) + ": " + textOf(h && h.value));
  }
  return lines;
}

function responseHeadLines(http, resp) {
  const reason = RESPONSE_STATUS_TEXT[resp.status];
  const statusLine =
    textOf(http.http_version) + " " + textOf(resp.status) + (reason ? " " + reason : "");
  const lines = [statusLine];
  for (const h of resp.headers || []) {
    lines.push(textOf(h && h.name) + ": " + textOf(h && h.value));
  }
  return lines;
}

function buildRawView(headLines, bodyEl, escapes, crlf) {
  const view = document.createElement("div");
  view.className = "raw-view";
  const head = document.createElement("pre");
  head.className = "raw-head";
  const eol = escapes && crlf ? "\r\n" : "\n";
  for (const line of headLines) {
    appendRawText(head, line + eol, escapes);
  }
  appendRawText(head, eol, escapes);
  view.appendChild(head);
  view.appendChild(bodyEl);
  return view;
}

function buildResponseRawBody(resp, escapes) {
  const bodyText = resp.body == null ? "" : String(resp.body);
  if (resp.file && !bodyText) {
    const notice = document.createElement("div");
    notice.className = "hooks-empty";
    notice.textContent =
      "File response: " +
      resp.file +
      ", " +
      formatSize(resp.size) +
      ". The file is not stored with the event.";
    return notice;
  }
  if (resp.truncated) {
    const fragment = document.createDocumentFragment();
    const pre = document.createElement("pre");
    appendRawText(pre, bodyText, escapes);
    fragment.appendChild(pre);
    const notice = document.createElement("div");
    notice.className = "hooks-empty";
    notice.textContent = "Showing the first 4096 bytes of " + formatSize(resp.size);
    fragment.appendChild(notice);
    return fragment;
  }
  if (bodyText) {
    const pre = document.createElement("pre");
    appendRawText(pre, bodyText, escapes);
    return pre;
  }
  const notice = document.createElement("div");
  notice.className = "hooks-empty";
  notice.textContent = "Empty body.";
  return notice;
}

function buildInfoSection(title, rows, query) {
  const details = document.createElement("details");
  details.className = "detail-info";
  const summary = document.createElement("summary");
  summary.textContent = title;
  details.appendChild(summary);
  details.appendChild(renderPairs(rows));
  if (Array.isArray(query) && query.length) {
    const caption = document.createElement("div");
    caption.className = "info-caption";
    caption.textContent = "Query";
    details.appendChild(caption);
    details.appendChild(renderPairs(query));
  }
  return details;
}

function requestRawView(detail) {
  const http = detail.http || {};
  const crlf = /^HTTP\/1/i.test(http.http_version || "");
  return buildRawView(
    requestHeadLines(http),
    buildBodyView(detail.body, showEscapes),
    showEscapes,
    crlf
  );
}

function responseRawView(detail) {
  const http = detail.http || {};
  const resp = http.response;
  const crlf = /^HTTP\/1/i.test(http.http_version || "");
  let body;
  if (http.method === "HEAD" || resp.status === 204 || resp.status === 304) {
    body = document.createElement("div");
    body.className = "hooks-empty";
    body.textContent = "Body not sent.";
  } else {
    body = buildResponseRawBody(resp, showEscapes);
  }
  return buildRawView(responseHeadLines(http, resp), body, showEscapes, crlf);
}

function questionRawView(detail) {
  const data = detail.dns || {};
  const head = textOf(data.name) + " " + textOf(data.class) + " " + textOf(data.type);
  return buildRawView([head], document.createElement("div"), showEscapes);
}

function answerRawView(detail) {
  const data = detail.dns || {};
  const answers =
    Array.isArray(data.answers) && data.answers.length
      ? data.answers.map((answer) => textOf(answer))
      : ["No answer records."];
  return buildRawView(answers, document.createElement("div"), showEscapes);
}

function envelopeRawView(detail) {
  const smtp = detail.smtp || {};
  const lines = [];
  const ehlo = "EHLO " + textOf(smtp.helo);
  if (smtp.tls) {
    lines.push(ehlo);
    lines.push("STARTTLS");
    lines.push(ehlo);
  } else {
    lines.push(ehlo);
  }
  lines.push("MAIL FROM:<" + textOf(smtp.from) + ">");
  for (const rcpt of Array.isArray(smtp.rcpt) ? smtp.rcpt : []) {
    lines.push("RCPT TO:<" + textOf(rcpt) + ">");
  }
  return buildRawView(lines, document.createElement("div"), showEscapes, true);
}

function messageRawView(detail) {
  if (!detail.body) {
    const notice = document.createElement("div");
    notice.className = "hooks-empty";
    notice.textContent = "Body not included.";
    return notice;
  }
  return buildRawView(
    [],
    buildBodyView(
      detail.body,
      showEscapes,
      "Body not included. Use Download message (.eml)."
    ),
    showEscapes,
    false
  );
}

function textRawView(detail) {
  const parsed = detail.parsed;
  if (parsed && parsed.text) {
    return buildRawView(
      [],
      buildBodyView({ data: parsed.text }, showEscapes),
      showEscapes,
      false
    );
  }
  if (!parsed || detail.parse_error) {
    return document.createDocumentFragment();
  }
  const notice = document.createElement("div");
  notice.className = "hooks-empty";
  notice.textContent = "No text part.";
  return notice;
}

function renderHTTPDetail(detail) {
  const http = detail.http || {};
  const fragment = document.createDocumentFragment();

  const requestRows = [
    { name: "Method", value: http.method },
    { name: "Target", value: http.target },
    { name: "Source", value: peerSource(detail.peer) },
    { name: "HTTP version", value: http.http_version },
    { name: "TLS", value: http.tls },
    { name: "Content type", value: http.content_type },
    { name: "Body size", value: formatSize(http.size) },
    { name: "Body truncated", value: http.truncated ? "yes" : "no" },
  ];
  const requestSection = document.createElement("div");
  requestSection.className = "detail-section";
  const requestTitle = document.createElement("div");
  requestTitle.className = "detail-title";
  requestTitle.textContent = "Request";
  requestSection.appendChild(requestTitle);
  requestSection.appendChild(buildInfoSection("Request info", requestRows, http.query));
  requestSection.appendChild(requestRawView(detail));
  fragment.appendChild(requestSection);

  const resp = http.response;
  const responseRows = [
    { name: "Status", value: http.status },
    { name: "Route", value: http.route },
  ];
  if (resp) {
    let responseContentType = "";
    for (const h of resp.headers || []) {
      if (h && String(h.name || "").toLowerCase() === "content-type") {
        responseContentType = h.value;
        break;
      }
    }
    responseRows.push(
      { name: "Size", value: formatSize(resp.size) },
      { name: "Content type", value: responseContentType }
    );
    if (resp.file) responseRows.push({ name: "File", value: resp.file });
    if (resp.truncated) responseRows.push({ name: "Body truncated", value: "yes" });
  }
  const responseSection = document.createElement("div");
  responseSection.className = "detail-section last";
  const responseTitle = document.createElement("div");
  responseTitle.className = "detail-title";
  responseTitle.textContent = "Response";
  responseSection.appendChild(responseTitle);
  responseSection.appendChild(buildInfoSection("Response info", responseRows, null));
  if (resp) {
    responseSection.appendChild(responseRawView(detail));
  } else {
    const notice = document.createElement("div");
    notice.className = "hooks-empty";
    notice.textContent = "The response was not recorded for this event.";
    responseSection.appendChild(notice);
  }
  fragment.appendChild(responseSection);
  return fragment;
}

function renderDNSEventDetail(detail) {
  const data = detail.dns || {};
  const fragment = document.createDocumentFragment();

  const questionRows = [
    { name: "Name", value: data.name },
    { name: "Canonical name", value: data.canonical_name },
    { name: "Type", value: data.type },
    { name: "Class", value: data.class },
    { name: "EDNS size", value: data.edns_size },
    { name: "Transport", value: data.transport },
    { name: "Source", value: peerSource(detail.peer) },
  ];
  const questionSection = document.createElement("div");
  questionSection.className = "detail-section";
  const questionTitle = document.createElement("div");
  questionTitle.className = "detail-title";
  questionTitle.textContent = "Question";
  questionSection.appendChild(questionTitle);
  questionSection.appendChild(buildInfoSection("Question info", questionRows));
  questionSection.appendChild(questionRawView(detail));
  fragment.appendChild(questionSection);

  const answerRows = [
    { name: "RCode", value: data.rcode },
    { name: "Truncated", value: data.truncated ? "yes" : "no" },
  ];
  const answerSection = document.createElement("div");
  answerSection.className = "detail-section last";
  const answerTitle = document.createElement("div");
  answerTitle.className = "detail-title";
  answerTitle.textContent = "Answer";
  answerSection.appendChild(answerTitle);
  answerSection.appendChild(buildInfoSection("Answer info", answerRows));
  answerSection.appendChild(answerRawView(detail));
  fragment.appendChild(answerSection);

  return fragment;
}

function renderSMTPEventDetail(detail) {
  const smtp = detail.smtp || {};
  const parsed = detail.parsed || null;
  const fragment = document.createDocumentFragment();

  const sender = textOf(smtp.from) === "" ? "<>" : smtp.from;
  const envelopeRows = [
    { name: "HELO", value: smtp.helo },
    { name: "Sender", value: sender },
    { name: "Recipients", value: smtp.rcpt },
    { name: "TLS", value: smtp.tls ? "yes" : "no" },
    { name: "Size", value: formatSize(smtp.size) },
    { name: "Source", value: peerSource(detail.peer) },
  ];
  const envelopeSection = document.createElement("div");
  envelopeSection.className = "detail-section";
  const envelopeTitle = document.createElement("div");
  envelopeTitle.className = "detail-title";
  envelopeTitle.textContent = "Envelope";
  envelopeSection.appendChild(envelopeTitle);
  envelopeSection.appendChild(buildInfoSection("Envelope info", envelopeRows));
  envelopeSection.appendChild(envelopeRawView(detail));
  fragment.appendChild(envelopeSection);

  const joinText = (value) =>
    Array.isArray(value) ? value.map((v) => textOf(v)).join(", ") : textOf(value);
  const headerValue = (name) => {
    const values = [];
    for (const h of smtp.headers || []) {
      if (h && textOf(h.name).toLowerCase() === name.toLowerCase()) {
        values.push(textOf(h.value));
      }
    }
    return values.join(", ");
  };
  const messageRows = [
    {
      name: "Subject",
      value: parsed ? parsed.subject : headerValue("Subject"),
    },
    { name: "From", value: parsed ? joinText(parsed.from) : headerValue("From") },
    { name: "To", value: parsed ? joinText(parsed.to) : headerValue("To") },
    { name: "Cc", value: parsed ? joinText(parsed.cc) : headerValue("Cc") },
    { name: "Date", value: parsed ? parsed.date : headerValue("Date") },
    {
      name: "Message-ID",
      value: parsed ? parsed.message_id : headerValue("Message-ID"),
    },
  ];
  if (parsed && Array.isArray(parsed.parts)) {
    parsed.parts.forEach((part, index) => {
      const pieces = [];
      if (part && part.type) pieces.push(textOf(part.type));
      if (part && part.filename) pieces.push(textOf(part.filename));
      if (part && part.size != null) pieces.push(formatSize(part.size));
      messageRows.push({ name: "Part " + (index + 1), value: pieces.join(", ") });
    });
  }
  const showText = Boolean(parsed && (parsed.text || !detail.parse_error));
  const messageSection = document.createElement("div");
  messageSection.className = showText ? "detail-section" : "detail-section last";
  const messageTitle = document.createElement("div");
  messageTitle.className = "detail-title";
  messageTitle.textContent = "Message";
  messageSection.appendChild(messageTitle);
  messageSection.appendChild(buildInfoSection("Message info", messageRows));
  if (detail.parse_error) {
    const error = document.createElement("div");
    error.className = "hooks-empty";
    error.textContent = "Could not parse the message: " + textOf(detail.parse_error);
    messageSection.appendChild(error);
  }
  messageSection.appendChild(messageRawView(detail));
  fragment.appendChild(messageSection);

  if (showText) {
    const textSection = document.createElement("div");
    textSection.className = "detail-section last";
    const textTitle = document.createElement("div");
    textTitle.className = "detail-title";
    textTitle.textContent = "Text";
    textSection.appendChild(textTitle);
    textSection.appendChild(textRawView(detail));
    fragment.appendChild(textSection);
  }

  return fragment;
}

function renderEventDetail(detail) {
  const el = document.getElementById("event-detail");
  if (!el) return;
  el.textContent = "";
  const proto = detail.proto;

  if (proto === "http") {
    el.appendChild(renderHTTPDetail(detail));
  } else if (proto === "dns") {
    el.appendChild(renderDNSEventDetail(detail));
  } else if (proto === "smtp") {
    el.appendChild(renderSMTPEventDetail(detail));
  } else {
    const data = detail[proto] || {};
    const pre = document.createElement("pre");
    const summary = detail.summary !== undefined ? detail.summary : data;
    pre.textContent = JSON.stringify(summary, null, 2);
    el.appendChild(pre);
  }

  const actions = document.createElement("div");
  actions.className = "detail-actions";
  if (["http", "dns", "smtp"].includes(proto)) {
    const toggleBtn = document.createElement("button");
    toggleBtn.type = "button";
    toggleBtn.className = "file-share-button detail-toggle";
    toggleBtn.textContent = "Show non-printables";
    toggleBtn.setAttribute("aria-pressed", showEscapes ? "true" : "false");
    toggleBtn.addEventListener("click", () => {
      showEscapes = !showEscapes;
      toggleBtn.setAttribute("aria-pressed", showEscapes ? "true" : "false");
      const views = document.querySelectorAll("#event-detail .detail-section .raw-view");
      if (proto === "dns") {
        if (views[0]) views[0].replaceWith(questionRawView(detail));
        if (views[1]) views[1].replaceWith(answerRawView(detail));
        return;
      }
      if (proto === "smtp") {
        const builders = [envelopeRawView, messageRawView, textRawView];
        builders.forEach((build, index) => {
          const view = views[index];
          if (!view) return;
          const next = build(detail);
          const hexBody = view.querySelector(".event-body");
          if (hexBody && hexBody.querySelector(".hex-line")) {
            const freshBody = next.querySelector(".event-body");
            if (freshBody) freshBody.replaceWith(hexBody);
          }
          view.replaceWith(next);
        });
        return;
      }
      const requestView = views[0];
      if (requestView) {
        const nextRequest = requestRawView(detail);
        const hexBody = requestView.querySelector(".event-body");
        if (hexBody && hexBody.querySelector(".hex-line")) {
          const freshBody = nextRequest.querySelector(".event-body");
          if (freshBody) freshBody.replaceWith(hexBody);
        }
        requestView.replaceWith(nextRequest);
      }
      const responseView = views[1];
      if (responseView && detail.http && detail.http.response) {
        responseView.replaceWith(responseRawView(detail));
      }
    });
    actions.appendChild(toggleBtn);
  }
  if (proto !== "dns") {
    const rawBtn = document.createElement("button");
    rawBtn.type = "button";
    rawBtn.className = "file-share-button";
    const smtp = proto === "smtp";
    const failText = smtp
      ? "Could not download the message."
      : "Could not download the request body.";
    rawBtn.textContent = smtp ? "Download message (.eml)" : "Download request body";
    rawBtn.addEventListener("click", async () => {
      const url = "/api/hooks/events/" + encodeURIComponent(detail.id) + "/raw";
      let blob;
      try {
        const res = await fetch(url, { signal: AbortSignal.timeout(15000) });
        if (!res.ok) {
          showDetailMessage(failText);
          return;
        }
        blob = await res.blob();
      } catch (_) {
        showDetailMessage(failText);
        return;
      }
      const blobUrl = URL.createObjectURL(blob);
      const link = document.createElement("a");
      link.href = blobUrl;
      link.download = "event-" + detail.id + (proto === "smtp" ? ".eml" : ".body");
      document.body.appendChild(link);
      link.click();
      link.remove();
      setTimeout(() => URL.revokeObjectURL(blobUrl), 0);
    });
    actions.appendChild(rawBtn);
  }
  const deleteBtn = document.createElement("button");
  deleteBtn.type = "button";
  deleteBtn.className = "file-share-button";
  deleteBtn.textContent = "Delete";
  deleteBtn.addEventListener("click", async () => {
    if (!confirm("Delete event " + detail.id + "?")) return;
    const res = await api("DELETE", "/api/hooks/events/" + encodeURIComponent(detail.id));
    if (!res.ok && res.status !== 404) {
      alert(res.data && res.data.error ? res.data.error : "Failed to delete event");
      return;
    }
    hooksState.events = hooksState.events.filter((e) => e.id !== detail.id);
    if (hooksState.events.length) {
      hooksState.newestId = hooksState.events[0].id;
      hooksState.oldestId = hooksState.events[hooksState.events.length - 1].id;
    } else {
      hooksState.newestId = 0;
      hooksState.oldestId = 0;
    }
    if (hooksState.selectedEventId === detail.id) {
      hooksState.selectedEventId = null;
      showDetailMessage("Select an event.");
    }
    renderInbox();
  });
  actions.appendChild(deleteBtn);
  el.appendChild(actions);
  el.focus();
}

async function clearLeaseEvents() {
  if (hooksState.selected === "all") return;
  if (!confirm("Clear all events for " + hooksState.selected + "?")) return;
  const res = await api("DELETE", "/api/hooks/events?lease=" + encodeURIComponent(hooksState.selected));
  if (!res.ok) {
    alert(res.data && res.data.error ? res.data.error : "Failed to clear events");
    return;
  }
  await loadInbox();
}

function cloneResponse(raw) {
  const src = raw || {};
  let status = 200;
  if (src.status !== undefined && src.status !== null) status = Number(src.status);
  let delay = 0;
  if (src.delay_ms !== undefined && src.delay_ms !== null) delay = Number(src.delay_ms);
  const headers = Array.isArray(src.headers)
    ? src.headers.map((h) => ({
        name: h && h.name != null ? String(h.name) : "",
        value: h && h.value != null ? String(h.value) : "",
      }))
    : [];
  return {
    status: Number.isFinite(status) ? status : 200,
    delay_ms: Number.isFinite(delay) ? delay : 0,
    headers: headers,
    body: src.body == null ? "" : String(src.body),
    file: src.file == null ? "" : String(src.file),
  };
}

function emptyResponse() {
  return { status: 200, delay_ms: 0, headers: [], body: "", file: "" };
}

function splitContentTypeHeaders(headers) {
  let contentType = null;
  const rest = [];
  for (const h of headers || []) {
    const name = h && h.name != null ? String(h.name) : "";
    const value = h && h.value != null ? String(h.value) : "";
    if (contentType === null && name.toLowerCase() === "content-type") {
      contentType = value;
    } else {
      rest.push({ name: name, value: value });
    }
  }
  return { contentType: contentType, rest: rest };
}

function contentTypeOf(response) {
  const headers = response && Array.isArray(response.headers) ? response.headers : [];
  for (const h of headers) {
    if (h && String(h.name || "").toLowerCase() === "content-type") {
      return h.value == null ? "" : String(h.value);
    }
  }
  return "";
}

function isJSONContentType(value) {
  if (!value) return false;
  const media = String(value).split(";")[0].trim().toLowerCase();
  return media === "application/json" || media.endsWith("+json");
}

function isValidFilePath(value) {
  if (typeof value !== "string" || value === "") return false;
  if (new TextEncoder().encode(value).length > 512) return false;
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i);
    if (code < 0x20 || code === 0x7f || value[i] === "\\") return false;
  }
  if (value.startsWith("/")) return false;
  for (const segment of value.split("/")) {
    if (segment === "" || segment === "." || segment === "..") return false;
  }
  return true;
}

function validateResponseFields(prefix, response, kind) {
  const errors = [];
  if (!Number.isInteger(response.status) || response.status < 200 || response.status > 599) {
    errors.push({ field: prefix + ".status", message: "status must be between 200 and 599" });
  }
  if (!Number.isInteger(response.delay_ms) || response.delay_ms < 0 || response.delay_ms > 10000) {
    errors.push({ field: prefix + ".delay_ms", message: "delay must be between 0 and 10000 ms" });
  }
  const bodyKind = kind === undefined ? (response.file ? "file" : "text") : kind;
  if (bodyKind === "file") {
    if (response.file === "") {
      errors.push({ field: prefix + ".file", message: "file path is required" });
    } else if (!isValidFilePath(response.file)) {
      errors.push({
        field: prefix + ".file",
        message: "file path must be a relative path without . or .. segments",
      });
    }
  } else {
    const contentType = contentTypeOf(response);
    if (isJSONContentType(contentType) && response.body !== "") {
      try {
        JSON.parse(response.body);
      } catch (_) {
        errors.push({ field: prefix + ".body", message: "body must be valid JSON" });
      }
    }
  }
  return errors;
}

function clearFieldErrors(panel) {
  const el = panel || document.getElementById("hooks-response");
  if (!el) return;
  el.querySelectorAll(".field-error").forEach((node) => {
    node.textContent = "";
  });
}

function setMessage(messageEl, text, isError) {
  if (!messageEl) return;
  messageEl.textContent = "";
  messageEl.className =
    "hooks-message" + (isError ? " error" : "") + (text ? "" : " hidden");
  if (!text) return;
  const line = document.createElement("div");
  line.textContent = text;
  messageEl.appendChild(line);
}

function setResponseMessage(text, isError) {
  setMessage(responseMessageEl, text, isError);
}

function showUnknownFieldErrors(unknown, messageEl) {
  if (messageEl === undefined) messageEl = responseMessageEl;
  if (!messageEl) return;
  messageEl.textContent = "";
  if (!unknown.length) {
    messageEl.className = "hooks-message hidden";
    return;
  }
  messageEl.className = "hooks-message error";
  const heading = document.createElement("div");
  heading.textContent = "Other errors:";
  messageEl.appendChild(heading);
  for (const item of unknown) {
    const line = document.createElement("div");
    line.textContent = (item.field ? item.field + ": " : "") + item.message;
    messageEl.appendChild(line);
  }
}

function showFieldErrors(fields, panel, messageEl) {
  if (!panel) panel = document.getElementById("hooks-response");
  if (!panel) return;
  if (messageEl === undefined) messageEl = responseMessageEl;
  clearFieldErrors(panel);
  if (!messageEl) {
    messageEl = document.createElement("div");
    messageEl.className = "hooks-message hidden";
    panel.insertBefore(messageEl, panel.firstChild);
    if (panel.id === "hooks-response") responseMessageEl = messageEl;
  }
  const inputs = Array.from(panel.querySelectorAll("[data-field]"));
  const visibleInputs = inputs.filter((el) => !el.closest(".hidden"));
  const unknown = [];
  const list = Array.isArray(fields) ? fields : [];
  for (const item of list) {
    if (!item) continue;
    const field = item.field == null ? "" : String(item.field);
    const message = item.message == null ? "" : String(item.message);
    const matchField = (el) => {
      const own = el.dataset.field || "";
      return own === field || (own !== "" && field.startsWith(own + "["));
    };
    let matches = visibleInputs.filter(matchField);
    let input = matches.find((el) => el.tagName !== "SELECT") || matches[0];
    if (!input) {
      matches = inputs.filter(matchField);
      input = matches.find((el) => el.tagName !== "SELECT") || matches[0];
    }
    if (!input) {
      unknown.push({ field: field, message: message });
      continue;
    }
    let errorEl = input.nextElementSibling;
    if (!errorEl || !errorEl.classList.contains("field-error")) {
      errorEl = document.createElement("div");
      errorEl.className = "field-error";
      input.parentNode.insertBefore(errorEl, input.nextSibling);
    }
    errorEl.textContent = errorEl.textContent
      ? errorEl.textContent + "; " + message
      : message;
  }
  showUnknownFieldErrors(unknown, messageEl);
}

function responseFields(prefix, initialResponse, initialKind) {
  const initial = cloneResponse(initialResponse);
  const root = document.createElement("div");
  root.className = "form-grid";

  const addField = (labelText, control) => {
    const id = "hook-field-" + ++formFieldSeq;
    control.id = id;
    const row = document.createElement("div");
    row.className = "form-field";
    const label = document.createElement("label");
    label.className = "form-label";
    label.htmlFor = id;
    label.textContent = labelText;
    const error = document.createElement("div");
    error.className = "field-error";
    row.appendChild(label);
    row.appendChild(control);
    row.appendChild(error);
    root.appendChild(row);
    return { row: row, label: label, error: error };
  };

  const statusInput = document.createElement("input");
  statusInput.type = "number";
  statusInput.className = "form-input";
  statusInput.min = "200";
  statusInput.max = "599";
  statusInput.dataset.field = prefix + ".status";
  statusInput.value = String(initial.status);
  const statusField = addField("Status", statusInput);

  const delayInput = document.createElement("input");
  delayInput.type = "number";
  delayInput.className = "form-input";
  delayInput.min = "0";
  delayInput.max = "10000";
  delayInput.dataset.field = prefix + ".delay_ms";
  delayInput.value = String(initial.delay_ms);
  addField("Delay in ms", delayInput);

  const kindSelect = document.createElement("select");
  kindSelect.className = "form-input";
  kindSelect.dataset.field = prefix + ".kind";
  for (const [value, text] of [
    ["text", "Text"],
    ["file", "File"],
  ]) {
    const option = document.createElement("option");
    option.value = value;
    option.textContent = text;
    kindSelect.appendChild(option);
  }
  if (initialKind === "text" || initialKind === "file") {
    kindSelect.value = initialKind;
  } else {
    kindSelect.value = initial.file !== "" ? "file" : "text";
  }
  addField("Body kind", kindSelect);

  const split = splitContentTypeHeaders(initial.headers);
  let selectedContentType = "";
  let customContentType = "";
  if (split.contentType !== null) {
    if (CONTENT_TYPE_PRESETS.indexOf(split.contentType) >= 0) {
      selectedContentType = split.contentType;
    } else {
      selectedContentType = "custom";
      customContentType = split.contentType;
    }
  }

  const contentTypeSelect = document.createElement("select");
  contentTypeSelect.className = "form-input";
  contentTypeSelect.dataset.field = prefix + ".headers[0].name";
  const addOption = (value, text) => {
    const option = document.createElement("option");
    option.value = value;
    option.textContent = text;
    contentTypeSelect.appendChild(option);
    return option;
  };
  const contentTypeDefaultOption = addOption("", "(server default)");
  for (const preset of CONTENT_TYPE_PRESETS) addOption(preset, preset);
  addOption("custom", "custom");
  contentTypeSelect.value = selectedContentType;
  addField("Content type", contentTypeSelect);

  const customInput = document.createElement("input");
  customInput.type = "text";
  customInput.className = "form-input";
  customInput.dataset.field = prefix + ".headers[0].value";
  customInput.value = customContentType;
  const customField = addField("Content-Type value", customInput);

  const syncCustomVisibility = () => {
    customField.row.classList.toggle("hidden", contentTypeSelect.value !== "custom");
  };

  const headersField = document.createElement("div");
  headersField.className = "form-field";
  const headersLabel = document.createElement("span");
  headersLabel.className = "form-label";
  headersLabel.textContent = "Extra headers";
  const headersBlock = document.createElement("div");
  headersBlock.className = "headers-block";
  const headersList = document.createElement("div");
  headersList.className = "headers-list";
  const headerRows = [];

  const syncHeaderFields = () => {
    const offset = contentTypeSelect.value === "" ? 0 : 1;
    headerRows.forEach((entry, index) => {
      const wireIndex = index + offset;
      entry.nameInput.dataset.field = prefix + ".headers[" + wireIndex + "].name";
      entry.valueInput.dataset.field = prefix + ".headers[" + wireIndex + "].value";
    });
  };

  const addHeaderRow = (name, value) => {
    const row = document.createElement("div");
    row.className = "header-row";

    const nameCell = document.createElement("div");
    nameCell.className = "header-cell";
    const nameId = "hook-field-" + ++formFieldSeq;
    const nameLabel = document.createElement("label");
    nameLabel.className = "form-label";
    nameLabel.htmlFor = nameId;
    nameLabel.textContent = "Name";
    const nameInput = document.createElement("input");
    nameInput.type = "text";
    nameInput.className = "form-input";
    nameInput.id = nameId;
    nameInput.value = name;
    const nameError = document.createElement("div");
    nameError.className = "field-error";
    nameCell.appendChild(nameLabel);
    nameCell.appendChild(nameInput);
    nameCell.appendChild(nameError);

    const valueCell = document.createElement("div");
    valueCell.className = "header-cell";
    const valueId = "hook-field-" + ++formFieldSeq;
    const valueLabel = document.createElement("label");
    valueLabel.className = "form-label";
    valueLabel.htmlFor = valueId;
    valueLabel.textContent = "Value";
    const valueInput = document.createElement("input");
    valueInput.type = "text";
    valueInput.className = "form-input";
    valueInput.id = valueId;
    valueInput.value = value;
    const valueError = document.createElement("div");
    valueError.className = "field-error";
    valueCell.appendChild(valueLabel);
    valueCell.appendChild(valueInput);
    valueCell.appendChild(valueError);

    const removeButton = document.createElement("button");
    removeButton.type = "button";
    removeButton.className = "file-share-button";
    removeButton.textContent = "Remove";

    const entry = { row: row, nameInput: nameInput, valueInput: valueInput };
    removeButton.addEventListener("click", () => {
      const index = headerRows.indexOf(entry);
      if (index >= 0) headerRows.splice(index, 1);
      if (row.parentNode) row.parentNode.removeChild(row);
      syncHeaderFields();
    });

    row.appendChild(nameCell);
    row.appendChild(valueCell);
    row.appendChild(removeButton);
    headersList.appendChild(row);
    headerRows.push(entry);
    return entry;
  };

  const addHeaderButton = document.createElement("button");
  addHeaderButton.type = "button";
  addHeaderButton.className = "file-share-button";
  addHeaderButton.textContent = "Add header";
  addHeaderButton.addEventListener("click", () => {
    addHeaderRow("", "");
    syncHeaderFields();
  });

  for (const header of split.rest) addHeaderRow(header.name, header.value);
  headersBlock.appendChild(headersList);
  headersBlock.appendChild(addHeaderButton);
  headersField.appendChild(headersLabel);
  headersField.appendChild(headersBlock);
  root.appendChild(headersField);

  const fileInput = document.createElement("input");
  fileInput.type = "text";
  fileInput.className = "form-input";
  fileInput.dataset.field = prefix + ".file";
  fileInput.placeholder = "tools/linpeas.sh";
  fileInput.value = initial.file;
  const fileField = addField("File path", fileInput);
  const hintsId = "hook-file-hints-" + ++formFieldSeq;
  const hintsList = document.createElement("datalist");
  hintsList.id = hintsId;
  fileInput.setAttribute("list", hintsId);
  for (const hint of hooksState.fileHints) {
    const option = document.createElement("option");
    option.value = hint;
    hintsList.appendChild(option);
  }
  fileField.row.appendChild(hintsList);

  const bodyInput = document.createElement("textarea");
  bodyInput.className = "form-textarea";
  bodyInput.rows = 10;
  bodyInput.dataset.field = prefix + ".body";
  bodyInput.value = initial.body;
  const bodyField = addField("Body", bodyInput);

  const syncKindVisibility = () => {
    const isFile = kindSelect.value === "file";
    statusField.row.classList.toggle("hidden", isFile);
    bodyField.row.classList.toggle("hidden", isFile);
    fileField.row.classList.toggle("hidden", !isFile);
    contentTypeDefaultOption.textContent = isFile ? "(by file extension)" : "(server default)";
  };

  kindSelect.addEventListener("change", syncKindVisibility);
  contentTypeSelect.addEventListener("change", () => {
    syncCustomVisibility();
    syncHeaderFields();
  });
  syncKindVisibility();
  syncCustomVisibility();
  syncHeaderFields();

  const collect = () => {
    syncHeaderFields();
    const headers = [];
    if (contentTypeSelect.value !== "") {
      headers.push({
        name: "Content-Type",
        value:
          contentTypeSelect.value === "custom"
            ? customInput.value
            : contentTypeSelect.value,
      });
    }
    for (const entry of headerRows) {
      const name = entry.nameInput.value;
      const value = entry.valueInput.value;
      if (name === "" && value === "") continue;
      headers.push({ name: name, value: value });
    }
    const isFile = kindSelect.value === "file";
    const statusText = statusInput.value.trim();
    const delayText = delayInput.value.trim();
    return {
      status: isFile ? 200 : statusText === "" ? NaN : Number(statusText),
      delay_ms: delayText === "" ? NaN : Number(delayText),
      headers: headers,
      body: isFile ? "" : bodyInput.value,
      file: isFile ? fileInput.value.trim() : "",
    };
  };

  const kind = () => kindSelect.value;
  return { root: root, collect: collect, kind: kind };
}

async function renderResponseTab() {
  const panel = document.getElementById("hooks-response");
  if (!panel) return;
  const seq = ++responseSeq;
  const label = hooksState.selected;
  responseLeaseView = null;
  responseCorsInput = null;
  responseDefaultFields = null;
  responseRoutes = [];
  responseOpenRoute = -1;
  responseRouteFields = null;
  responseRoutePathInput = null;
  responseRoutesArea = null;
  responseMessageEl = null;
  responseSaveButton = null;
  panel.textContent = "";
  if (label === "all") {
    panel.textContent = "Select a lease.";
    return;
  }
  const results = await Promise.all([
    api("GET", "/api/hooks/leases/" + encodeURIComponent(label)),
    loadFileHints(),
  ]);
  const res = results[0];
  if (seq !== responseSeq || hooksState.selected !== label) return;
  if (!res.ok || !res.data) {
    const err = document.createElement("div");
    err.className = "hooks-empty error";
    err.textContent = "Could not load the lease.";
    panel.appendChild(err);
    return;
  }
  renderResponseView(res.data);
}

function renderResponseView(view) {
  const panel = document.getElementById("hooks-response");
  if (!panel) return;
  responseLeaseView = view;
  responseDefaultFields = null;
  responseRouteFields = null;
  responseRoutePathInput = null;
  responseOpenRoute = -1;
  responseRoutes = (Array.isArray(view.routes) ? view.routes : []).map((route) => ({
    path: route && route.path != null ? String(route.path) : "",
    response: cloneResponse(route && route.response),
  }));
  panel.textContent = "";

  responseMessageEl = document.createElement("div");
  responseMessageEl.className = "hooks-message hidden";
  panel.appendChild(responseMessageEl);

  const corsGrid = document.createElement("div");
  corsGrid.className = "form-grid";
  const corsField = document.createElement("div");
  corsField.className = "form-field";
  const corsId = "hook-field-" + ++formFieldSeq;
  const corsLabel = document.createElement("label");
  corsLabel.className = "form-label";
  corsLabel.htmlFor = corsId;
  corsLabel.textContent = "CORS";
  const corsInput = document.createElement("input");
  corsInput.type = "checkbox";
  corsInput.className = "form-checkbox";
  corsInput.id = corsId;
  corsInput.checked = !!view.cors;
  const corsError = document.createElement("div");
  corsError.className = "field-error";
  corsField.appendChild(corsLabel);
  corsField.appendChild(corsInput);
  corsField.appendChild(corsError);
  corsGrid.appendChild(corsField);
  panel.appendChild(corsGrid);
  responseCorsInput = corsInput;

  const defaultHeading = document.createElement("h3");
  defaultHeading.className = "hooks-heading";
  defaultHeading.textContent = "Default response";
  panel.appendChild(defaultHeading);
  responseDefaultFields = responseFields("default", view.default);
  panel.appendChild(responseDefaultFields.root);

  const routesHeading = document.createElement("h3");
  routesHeading.className = "hooks-heading";
  routesHeading.textContent = "Routes";
  panel.appendChild(routesHeading);
  responseRoutesArea = document.createElement("div");
  panel.appendChild(responseRoutesArea);
  renderRoutesArea();

  const actions = document.createElement("div");
  actions.className = "detail-actions";
  const saveButton = document.createElement("button");
  saveButton.type = "button";
  saveButton.className = "file-share-button";
  saveButton.textContent = "Save";
  saveButton.disabled = responseSaving;
  saveButton.addEventListener("click", saveLeaseConfig);
  responseSaveButton = saveButton;
  actions.appendChild(saveButton);
  panel.appendChild(actions);
}

function flushRouteEditor() {
  if (responseOpenRoute < 0 || !responseRouteFields || !responseRoutePathInput) return;
  const route = responseRoutes[responseOpenRoute];
  if (!route) return;
  route.path = responseRoutePathInput.value;
  route.response = responseRouteFields.collect();
  route.kind = responseRouteFields.kind();
}

function renderRoutesArea() {
  if (!responseRoutesArea) return;
  const area = responseRoutesArea;
  area.textContent = "";
  responseRouteFields = null;
  responseRoutePathInput = null;

  if (responseOpenRoute >= 0 && responseOpenRoute < responseRoutes.length) {
    const index = responseOpenRoute;
    const route = responseRoutes[index];
    const editor = document.createElement("div");
    editor.className = "route-editor";

    const pathGrid = document.createElement("div");
    pathGrid.className = "form-grid";
    const pathField = document.createElement("div");
    pathField.className = "form-field";
    const pathId = "hook-field-" + ++formFieldSeq;
    const pathLabel = document.createElement("label");
    pathLabel.className = "form-label";
    pathLabel.htmlFor = pathId;
    pathLabel.textContent = "Path";
    const pathInput = document.createElement("input");
    pathInput.type = "text";
    pathInput.className = "form-input";
    pathInput.id = pathId;
    pathInput.dataset.field = "routes[" + index + "].path";
    pathInput.value = route.path;
    const pathError = document.createElement("div");
    pathError.className = "field-error";
    pathField.appendChild(pathLabel);
    pathField.appendChild(pathInput);
    pathField.appendChild(pathError);
    pathGrid.appendChild(pathField);
    editor.appendChild(pathGrid);

    const fields = responseFields("routes[" + index + "].response", route.response, route.kind);
    responseRouteFields = fields;
    responseRoutePathInput = pathInput;
    editor.appendChild(fields.root);
    area.appendChild(editor);
  }

  const list = document.createElement("div");
  list.className = "route-list";
  responseRoutes.forEach((route, index) => {
    const row = document.createElement("div");
    row.className = "route-row";

    const pathEl = document.createElement("span");
    pathEl.className = "route-path";
    pathEl.textContent = route.path;
    const statusEl = document.createElement("span");
    statusEl.className = "route-status";
    statusEl.textContent = Number.isFinite(route.response.status)
      ? String(route.response.status)
      : "";
    const contentTypeEl = document.createElement("span");
    contentTypeEl.className = "route-ct";
    const rawContentType = contentTypeOf(route.response);
    if (route.response.file) {
      contentTypeEl.textContent = "file " + route.response.file;
    } else {
      contentTypeEl.textContent = rawContentType || "(server default)";
    }

    const editButton = document.createElement("button");
    editButton.type = "button";
    editButton.className = "file-share-button";
    editButton.textContent = "Edit";
    editButton.addEventListener("click", () => {
      flushRouteEditor();
      responseOpenRoute = index;
      renderRoutesArea();
    });

    const removeButton = document.createElement("button");
    removeButton.type = "button";
    removeButton.className = "file-share-button";
    removeButton.textContent = "Remove";
    removeButton.addEventListener("click", () => {
      const wasOpen = responseOpenRoute;
      if (wasOpen >= 0 && wasOpen !== index) flushRouteEditor();
      responseRoutes.splice(index, 1);
      if (wasOpen === index) {
        responseOpenRoute = -1;
      } else if (wasOpen > index) {
        responseOpenRoute = wasOpen - 1;
      }
      renderRoutesArea();
    });

    row.appendChild(pathEl);
    row.appendChild(statusEl);
    row.appendChild(contentTypeEl);
    row.appendChild(editButton);
    row.appendChild(removeButton);
    list.appendChild(row);
  });
  area.appendChild(list);

  const addButton = document.createElement("button");
  addButton.type = "button";
  addButton.className = "file-share-button";
  addButton.textContent = "Add route";
  addButton.addEventListener("click", () => {
    flushRouteEditor();
    responseRoutes.push({ path: "", response: emptyResponse() });
    responseOpenRoute = responseRoutes.length - 1;
    renderRoutesArea();
  });
  area.appendChild(addButton);
  if (responseRoutePathInput) responseRoutePathInput.focus();
}

function openRouteForErrors(fields) {
  if (!Array.isArray(fields)) return;
  for (const item of fields) {
    if (!item || typeof item.field !== "string") continue;
    const match = item.field.match(/^routes\[(\d+)\]/);
    if (!match) continue;
    const index = Number(match[1]);
    if (index >= 0 && index < responseRoutes.length && index !== responseOpenRoute) {
      flushRouteEditor();
      responseOpenRoute = index;
      renderRoutesArea();
    }
    return;
  }
}

async function saveLeaseConfig() {
  if (responseSaving) return;
  if (!responseLeaseView || !responseDefaultFields) return;
  const view = responseLeaseView;
  const label = hooksState.selected;
  clearFieldErrors();
  setResponseMessage("", false);
  flushRouteEditor();

  const defaultResponse = responseDefaultFields.collect();
  const routes = responseRoutes.map((route) => ({
    path: route.path,
    response: route.response,
  }));

  const errors = validateResponseFields("default", defaultResponse, responseDefaultFields.kind());
  responseRoutes.forEach((route, index) => {
    if (!route.path.startsWith("/")) {
      errors.push({ field: "routes[" + index + "].path", message: "path must start with /" });
    }
    const responseErrors = validateResponseFields(
      "routes[" + index + "].response",
      route.response,
      route.kind
    );
    for (const item of responseErrors) errors.push(item);
  });
  if (errors.length) {
    openRouteForErrors(errors);
    showFieldErrors(errors);
    return;
  }

  const body = {
    revision: view.revision,
    cors: responseCorsInput ? responseCorsInput.checked : false,
    default: defaultResponse,
    routes: routes,
    txt: Array.isArray(view.txt) ? view.txt.slice() : [],
  };
  responseSaving = true;
  if (responseSaveButton) responseSaveButton.disabled = true;
  try {
    const res = await api("PUT", "/api/hooks/leases/" + encodeURIComponent(label), body);
    if (hooksState.selected !== label) return;
    if (res.status === 409) {
      setResponseMessage(HOOKS_RELOAD_MSG, true);
      return;
    }
    if (res.status === 422 && res.data && Array.isArray(res.data.fields)) {
      openRouteForErrors(res.data.fields);
      showFieldErrors(res.data.fields);
      return;
    }
    if (!res.ok) {
      const message = res.data && res.data.error ? res.data.error : "Could not save the lease.";
      setResponseMessage(message, true);
      return;
    }
    if (res.data) {
      renderResponseView(res.data);
    }
    setResponseMessage("Saved.", false);
  } finally {
    responseSaving = false;
    if (responseSaveButton) responseSaveButton.disabled = false;
  }
}

function syncDNSFields() {
  dnsEntries.forEach((entry, index) => {
    entry.input.dataset.field = "txt[" + index + "]";
  });
}

function addDNSRow(list, value) {
  const row = document.createElement("div");
  row.className = "header-row";

  const cell = document.createElement("div");
  cell.className = "header-cell";
  const id = "hook-field-" + ++formFieldSeq;
  const label = document.createElement("label");
  label.className = "form-label";
  label.htmlFor = id;
  label.textContent = "Value";
  const input = document.createElement("input");
  input.type = "text";
  input.className = "form-input";
  input.id = id;
  input.value = value;
  const error = document.createElement("div");
  error.className = "field-error";
  cell.appendChild(label);
  cell.appendChild(input);
  cell.appendChild(error);

  const removeButton = document.createElement("button");
  removeButton.type = "button";
  removeButton.className = "file-share-button";
  removeButton.textContent = "Remove";

  const entry = { row: row, input: input };
  removeButton.addEventListener("click", () => {
    const index = dnsEntries.indexOf(entry);
    if (index >= 0) dnsEntries.splice(index, 1);
    if (row.parentNode) row.parentNode.removeChild(row);
    syncDNSFields();
  });

  row.appendChild(cell);
  row.appendChild(removeButton);
  list.appendChild(row);
  dnsEntries.push(entry);
  syncDNSFields();
  return entry;
}

function renderDNSView(view) {
  const panel = document.getElementById("hooks-dns");
  if (!panel) return;
  dnsLoadedTxt = Array.isArray(view.txt) ? view.txt.slice() : [];
  dnsEntries = [];
  dnsSaveButton = null;
  panel.textContent = "";

  dnsMessageEl = document.createElement("div");
  dnsMessageEl.className = "hooks-message hidden";
  panel.appendChild(dnsMessageEl);

  const domain = hooksState.status ? hooksState.status.domain : "";
  const publicIP = hooksState.status ? hooksState.status.public_ip : "";
  const label = view.label != null ? String(view.label) : hooksState.selected;
  const host = label + "." + domain;

  const heading = document.createElement("h3");
  heading.className = "hooks-heading";
  heading.textContent = "TXT records on " + host;
  panel.appendChild(heading);

  const list = document.createElement("div");
  list.className = "headers-list";
  panel.appendChild(list);
  const values = Array.isArray(view.txt) ? view.txt : [];
  for (const value of values) {
    addDNSRow(list, value == null ? "" : String(value));
  }

  const addButton = document.createElement("button");
  addButton.type = "button";
  addButton.className = "file-share-button";
  addButton.textContent = "Add record";
  addButton.addEventListener("click", () => {
    addDNSRow(list, "");
  });
  panel.appendChild(addButton);

  const actions = document.createElement("div");
  actions.className = "detail-actions";
  const saveButton = document.createElement("button");
  saveButton.type = "button";
  saveButton.className = "file-share-button";
  saveButton.textContent = "Save";
  saveButton.disabled = dnsSaving;
  saveButton.addEventListener("click", saveDNS);
  dnsSaveButton = saveButton;
  actions.appendChild(saveButton);
  panel.appendChild(actions);

  const info = document.createElement("div");
  info.className = "hooks-empty";
  info.textContent =
    "Every name under " +
    host +
    " resolves to " +
    publicIP +
    " and is logged. The name itself answers A, AAAA and MX with this server.";
  panel.appendChild(info);
}

async function renderDNSTab() {
  const panel = document.getElementById("hooks-dns");
  if (!panel) return;
  const seq = ++dnsSeq;
  const label = hooksState.selected;
  dnsEntries = [];
  dnsMessageEl = null;
  dnsSaveButton = null;
  panel.textContent = "";
  if (label === "all") {
    panel.textContent = "Select a lease.";
    return;
  }
  const res = await api("GET", "/api/hooks/leases/" + encodeURIComponent(label));
  if (seq !== dnsSeq || hooksState.selected !== label) return;
  if (!res.ok || !res.data) {
    const err = document.createElement("div");
    err.className = "hooks-empty error";
    err.textContent = "Could not load the lease.";
    panel.appendChild(err);
    return;
  }
  renderDNSView(res.data);
}

function dropEmptyDNSRows() {
  for (let i = dnsEntries.length - 1; i >= 0; i--) {
    const entry = dnsEntries[i];
    if (entry.input.value !== "") continue;
    if (entry.row.parentNode) entry.row.parentNode.removeChild(entry.row);
    dnsEntries.splice(i, 1);
  }
  syncDNSFields();
}

async function saveDNS() {
  if (dnsSaving) return;
  const label = hooksState.selected;
  if (label === "all") return;
  const panel = document.getElementById("hooks-dns");
  if (!panel) return;
  clearFieldErrors(panel);
  setMessage(dnsMessageEl, "", false);
  dropEmptyDNSRows();
  const txt = dnsEntries.map((entry) => entry.input.value);
  dnsSaving = true;
  if (dnsSaveButton) dnsSaveButton.disabled = true;
  try {
    const loaded = await api("GET", "/api/hooks/leases/" + encodeURIComponent(label));
    if (hooksState.selected !== label) return;
    if (!loaded.ok || !loaded.data) {
      setMessage(dnsMessageEl, "Could not load the lease.", true);
      return;
    }
    const view = loaded.data;
    const loadedTxt = Array.isArray(view.txt) ? view.txt : [];
    if (JSON.stringify(loadedTxt) !== JSON.stringify(dnsLoadedTxt)) {
      setMessage(dnsMessageEl, HOOKS_RELOAD_MSG, true);
      return;
    }
    const body = {
      revision: view.revision,
      cors: !!view.cors,
      default: view.default,
      routes: Array.isArray(view.routes) ? view.routes : [],
      txt: txt,
    };
    const res = await api("PUT", "/api/hooks/leases/" + encodeURIComponent(label), body);
    if (hooksState.selected !== label) return;
    if (res.status === 409) {
      setMessage(dnsMessageEl, HOOKS_RELOAD_MSG, true);
      return;
    }
    if (res.status === 422 && res.data && Array.isArray(res.data.fields)) {
      showFieldErrors(res.data.fields, panel, dnsMessageEl);
      return;
    }
    if (!res.ok) {
      const message = res.data && res.data.error ? res.data.error : "Could not save the lease.";
      setMessage(dnsMessageEl, message, true);
      return;
    }
    if (res.data) {
      renderDNSView(res.data);
    } else {
      await renderDNSTab();
    }
    setMessage(dnsMessageEl, "Saved.", false);
  } finally {
    dnsSaving = false;
    if (dnsSaveButton) dnsSaveButton.disabled = false;
  }
}

function syncZoneFields() {
  zoneEntries.forEach((entry, index) => {
    entry.nameInput.dataset.field = "txt[" + index + "].name";
    entry.valuesInput.dataset.field = "txt[" + index + "].values";
  });
}

function zoneValues(textarea) {
  return textarea.value.split(/\r?\n/).filter((line) => line !== "");
}

function addZoneField(parent, labelText, control) {
  const id = "hook-field-" + ++formFieldSeq;
  control.id = id;
  const field = document.createElement("div");
  field.className = "form-field";
  const label = document.createElement("label");
  label.className = "form-label";
  label.htmlFor = id;
  label.textContent = labelText;
  const error = document.createElement("div");
  error.className = "field-error";
  field.appendChild(label);
  field.appendChild(control);
  field.appendChild(error);
  parent.appendChild(field);
}

function addZoneRow(list, record) {
  const source = record || {};
  const row = document.createElement("div");
  row.className = "zone-record";
  const grid = document.createElement("div");
  grid.className = "form-grid";

  const nameInput = document.createElement("input");
  nameInput.type = "text";
  nameInput.className = "form-input";
  nameInput.value = source.name == null ? "" : String(source.name);
  addZoneField(grid, "Name", nameInput);

  const valuesInput = document.createElement("textarea");
  valuesInput.className = "form-textarea";
  valuesInput.rows = 3;
  const values = Array.isArray(source.values) ? source.values : [];
  valuesInput.value = values.map((v) => (v == null ? "" : String(v))).join("\n");
  addZoneField(grid, "Values", valuesInput);

  const removeButton = document.createElement("button");
  removeButton.type = "button";
  removeButton.className = "file-share-button";
  removeButton.textContent = "Remove";

  const entry = { row: row, nameInput: nameInput, valuesInput: valuesInput };
  removeButton.addEventListener("click", () => {
    const index = zoneEntries.indexOf(entry);
    if (index >= 0) zoneEntries.splice(index, 1);
    if (row.parentNode) row.parentNode.removeChild(row);
    syncZoneFields();
  });

  row.appendChild(grid);
  row.appendChild(removeButton);
  list.appendChild(row);
  zoneEntries.push(entry);
  syncZoneFields();
  return entry;
}

function renderZoneView(view) {
  const panel = document.getElementById("hooks-zone");
  if (!panel) return;
  zoneEntries = [];
  zoneSaveButton = null;
  zoneRevision = view.revision;
  panel.textContent = "";

  zoneMessageEl = document.createElement("div");
  zoneMessageEl.className = "hooks-message hidden";
  panel.appendChild(zoneMessageEl);

  const list = document.createElement("div");
  list.className = "zone-list";
  panel.appendChild(list);
  const records = Array.isArray(view.txt) ? view.txt : [];
  for (const record of records) {
    addZoneRow(list, record);
  }

  const addButton = document.createElement("button");
  addButton.type = "button";
  addButton.className = "file-share-button";
  addButton.textContent = "Add record";
  addButton.addEventListener("click", () => {
    addZoneRow(list, { name: "", values: [] });
  });
  panel.appendChild(addButton);

  const actions = document.createElement("div");
  actions.className = "detail-actions";
  const saveButton = document.createElement("button");
  saveButton.type = "button";
  saveButton.className = "file-share-button";
  saveButton.textContent = "Save";
  saveButton.disabled = zoneSaving;
  saveButton.addEventListener("click", saveZone);
  zoneSaveButton = saveButton;
  actions.appendChild(saveButton);
  panel.appendChild(actions);

  const domain = hooksState.status ? hooksState.status.domain : "";
  const info = document.createElement("div");
  info.className = "hooks-empty";
  info.textContent =
    "Records are served for <name>." +
    domain +
    ". Use _acme-challenge to renew the wildcard certificate by DNS-01.";
  panel.appendChild(info);
}

async function renderZoneTab() {
  const panel = document.getElementById("hooks-zone");
  if (!panel) return;
  const seq = ++zoneSeq;
  zoneRevision = null;
  zoneEntries = [];
  zoneMessageEl = null;
  zoneSaveButton = null;
  panel.textContent = "";
  if (hooksState.selected !== "all") {
    panel.textContent = "Select All.";
    return;
  }
  const res = await api("GET", "/api/hooks/zone");
  if (seq !== zoneSeq || hooksState.selected !== "all") return;
  if (!res.ok || !res.data) {
    const err = document.createElement("div");
    err.className = "hooks-empty error";
    err.textContent = "Could not load the zone.";
    panel.appendChild(err);
    return;
  }
  renderZoneView(res.data);
}

function dropEmptyZoneRows() {
  for (let i = zoneEntries.length - 1; i >= 0; i--) {
    const entry = zoneEntries[i];
    if (entry.nameInput.value !== "" || zoneValues(entry.valuesInput).length > 0) continue;
    if (entry.row.parentNode) entry.row.parentNode.removeChild(entry.row);
    zoneEntries.splice(i, 1);
  }
  syncZoneFields();
}

async function saveZone() {
  if (zoneSaving) return;
  if (zoneRevision === null || zoneRevision === undefined) return;
  if (hooksState.selected !== "all") return;
  const panel = document.getElementById("hooks-zone");
  if (!panel) return;
  clearFieldErrors(panel);
  setMessage(zoneMessageEl, "", false);
  dropEmptyZoneRows();
  const txt = zoneEntries.map((entry) => ({
    name: entry.nameInput.value,
    values: zoneValues(entry.valuesInput),
  }));
  const revision = zoneRevision;
  zoneSaving = true;
  if (zoneSaveButton) zoneSaveButton.disabled = true;
  try {
    const res = await api("PUT", "/api/hooks/zone", { revision: revision, txt: txt });
    if (hooksState.selected !== "all") return;
    if (res.status === 409) {
      setMessage(zoneMessageEl, HOOKS_RELOAD_MSG, true);
      return;
    }
    if (res.status === 422 && res.data && Array.isArray(res.data.fields)) {
      showFieldErrors(res.data.fields, panel, zoneMessageEl);
      return;
    }
    if (!res.ok) {
      const message = res.data && res.data.error ? res.data.error : "Could not save the zone.";
      setMessage(zoneMessageEl, message, true);
      return;
    }
    if (res.data) {
      renderZoneView(res.data);
    } else {
      await renderZoneTab();
    }
    setMessage(zoneMessageEl, "Saved.", false);
  } finally {
    zoneSaving = false;
    if (zoneSaveButton) zoneSaveButton.disabled = false;
  }
}

document.querySelectorAll(".hooks-tab").forEach((btn) => {
  btn.addEventListener("click", () => selectHooksTab(btn.dataset.tab));
});

const protoFilterEl = document.getElementById("proto-filter");
if (protoFilterEl) {
  protoFilterEl.addEventListener("change", () => {
    hooksState.proto = protoFilterEl.value;
    loadInbox();
  });
}

const pauseBtnEl = document.getElementById("inbox-pause");
if (pauseBtnEl) {
  pauseBtnEl.addEventListener("click", () => {
    hooksState.paused = !hooksState.paused;
    pauseBtnEl.textContent = hooksState.paused ? "Resume" : "Pause";
    if (!hooksState.paused) pollInbox();
  });
}

const clearBtnEl = document.getElementById("inbox-clear");
if (clearBtnEl) clearBtnEl.addEventListener("click", clearLeaseEvents);

const olderBtnEl = document.getElementById("inbox-older");
if (olderBtnEl) olderBtnEl.addEventListener("click", loadOlder);
