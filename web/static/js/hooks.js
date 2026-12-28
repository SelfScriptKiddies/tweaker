// === Hooks state ===

const hooksState = {
  loaded: false,
  status: null,
  leases: [],
  selected: "all",
  tab: "inbox",
};

async function api(method, path, body) {
  const opts = { method: method, headers: {} };
  if (body !== undefined) {
    opts.headers["Content-Type"] = "application/json";
    opts.body = JSON.stringify(body);
  }
  try {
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
  }
}

function renderLeaseBar() {
  const bar = document.getElementById("lease-bar");
  bar.textContent = "";

  const addChip = (label, text) => {
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "lease-chip" + (hooksState.selected === label ? " active" : "");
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
  selectLease(res.data.label);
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
  }

  const pills = document.createElement("div");
  for (const name of ["https", "http", "dns", "smtp"]) {
    const proto = st.protocols ? st.protocols[name] : null;
    if (!proto) continue;
    const status = proto.status || "down";
    const pill = document.createElement("span");
    pill.className = "proto-pill " + status;
    pill.textContent = name.toUpperCase() + " " + status;
    if (proto.error) pill.title = proto.error;
    pills.appendChild(pill);
  }
  el.appendChild(pills);

  const usage = document.createElement("div");
  const u = st.usage || { events: 0, bytes: 0 };
  const days = Math.round((st.retention_hours || 0) / 24);
  usage.textContent = u.events + " events, " + formatSize(u.bytes) + ", kept " + days + " days";
  el.appendChild(usage);
}

async function renderLeaseHeader() {
  const el = document.getElementById("lease-header");
  el.textContent = "";
  if (hooksState.selected === "all") return;

  const label = hooksState.selected;
  const res = await api("GET", "/api/hooks/leases/" + encodeURIComponent(label));
  if (hooksState.selected !== label) return;
  if (!res.ok || !res.data) return;
  const view = res.data;

  const title = document.createElement("span");
  title.className = "lease-name";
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
  const responseTab = document.querySelector('.hooks-tab[data-tab="response"]');
  const dnsTab = document.querySelector('.hooks-tab[data-tab="dns"]');
  const zoneTab = document.querySelector('.hooks-tab[data-tab="zone"]');
  if (responseTab) responseTab.classList.toggle("hidden", allMode);
  if (dnsTab) dnsTab.classList.toggle("hidden", allMode);
  if (zoneTab) zoneTab.classList.toggle("hidden", !allMode);

  selectHooksTab("inbox");
  loadInbox();
}

function selectHooksTab(name) {
  hooksState.tab = name;
  document.querySelectorAll(".hooks-tab").forEach((btn) => {
    btn.classList.toggle("active", btn.dataset.tab === name);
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
}

async function initHooks() {
  if (hooksState.loaded) return;
  hooksState.loaded = true;

  const res = await api("GET", "/api/hooks/status");
  hooksState.status = res.ok && res.data ? res.data : { enabled: false };

  const disabled = document.getElementById("hooks-disabled");
  const app = document.getElementById("hooks-app");
  if (!hooksState.status.enabled) {
    disabled.classList.remove("hidden");
    app.classList.add("hidden");
    return;
  }

  disabled.classList.add("hidden");
  app.classList.remove("hidden");

  for (const id of ["hooks-response", "hooks-dns", "hooks-zone"]) {
    document.getElementById(id).textContent = "Nothing to show yet.";
  }

  await loadLeases();
  renderStatusLine();
  selectLease(hooksState.selected);
}

document.querySelectorAll(".hooks-tab").forEach((btn) => {
  btn.addEventListener("click", () => selectHooksTab(btn.dataset.tab));
});

function startInboxPolling() {}
function stopInboxPolling() {}
function loadInbox() {}
