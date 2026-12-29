// === State ===

let hexHL = [];

// === DOM ===
const tFiles = document.getElementById("tab-files");
const tShells = document.getElementById("tab-shells");
const tHooks = document.getElementById("tab-hooks");
const fsDiv = document.getElementById("file-share");
const shDiv = document.getElementById("shell-handler");
const hooksPanel = document.getElementById("hooks");
const fileList = document.getElementById("file-list");
const shellList = document.getElementById("shell-list");
const ctxMenu = document.getElementById("ctx-menu");
const pathDisplay = document.getElementById("current-path");
const fileInput = document.getElementById("file-input");
const shellTerminal = document.getElementById("shell-terminal");
const termTitle = document.getElementById("terminal-title");
const termBack = document.getElementById("terminal-back");
const termContainer = document.getElementById("terminal-container");
const shellTabBar = document.getElementById("shell-tab-bar");
const catchInfo = document.getElementById("catch-info");
const catchStatus = document.getElementById("catch-status");
const catchCmds = document.getElementById("catch-cmds");
const fileViewer = document.getElementById("file-viewer");
const viewerBack = document.getElementById("viewer-back");
const viewerTitle = document.getElementById("viewer-title");
const viewerContent = document.getElementById("viewer-content");
const viewerInfo = document.getElementById("viewer-info");
const viewerTextBtn = document.getElementById("viewer-text");
const viewerHexBtn = document.getElementById("viewer-hex");
const toolbar = document.querySelector(".toolbar");
const tSettings = document.getElementById("tab-settings");
const settingsDiv = document.getElementById("settings-panel");
const settingHost = document.getElementById("setting-host");
const templateSelect = document.getElementById("template-select");

// === Host helpers ===
function getScheme() {
  const stored = (localStorage.getItem("tweaker_host") || "").toLowerCase();
  if (stored.startsWith("https://")) return "https";
  if (stored.startsWith("http://")) return "http";
  return location.protocol.replace(/:$/, "");
}
function getHost() {
  const stored = localStorage.getItem("tweaker_host");
  if (!stored) return location.host;
  return stored.replace(/^https?:\/\//i, "");
}
function getHostname() {
  const h = getHost();
  const i = h.lastIndexOf(":");
  return i > 0 ? h.substring(0, i) : h;
}

// === Tabs ===
const allTabs = [tFiles, tShells, tHooks, tSettings];
const allPanels = [fsDiv, shDiv, hooksPanel, settingsDiv];

allTabs.forEach((t) => {
  t.setAttribute("aria-pressed", t.classList.contains("active") ? "true" : "false");
});

function switchTab(tab, panel) {
  allTabs.forEach((t) => {
    t.classList.toggle("active", t === tab);
    t.setAttribute("aria-pressed", t === tab ? "true" : "false");
  });
  allPanels.forEach((p) => p.classList.add("hidden"));
  panel.classList.remove("hidden");
  stopShellPolling();
  if (typeof stopInboxPolling === "function") stopInboxPolling();
}

tFiles.onclick = () => switchTab(tFiles, fsDiv);
tShells.onclick = () => {
  switchTab(tShells, shDiv);
  loadShells();
  startShellPolling();
};
tHooks.onclick = () => {
  switchTab(tHooks, hooksPanel);
  initHooks();
  if (typeof refreshStatus === "function") refreshStatus();
  if (typeof startInboxPolling === "function") startInboxPolling();
};
tSettings.onclick = () => {
  switchTab(tSettings, settingsDiv);
  document.getElementById("settings-web-addr").textContent = location.host;
};

// === Helpers ===
function esc(s) {
  const d = document.createElement("div");
  d.textContent = s;
  return d.innerHTML;
}

function formatSize(bytes) {
  if (bytes === 0) return "0 B";
  const k = 1024;
  const sizes = ["B", "KB", "MB", "GB"];
  const i = Math.floor(Math.log(bytes) / Math.log(k));
  return (bytes / Math.pow(k, i)).toFixed(i ? 1 : 0) + " " + sizes[i];
}

function copyText(text) {
  if (navigator.clipboard && window.isSecureContext) {
    navigator.clipboard.writeText(text).catch(() => showCopyModal(text));
    return;
  }
  const ta = document.createElement("textarea");
  ta.value = text;
  ta.style.position = "fixed";
  ta.style.left = "-9999px";
  document.body.appendChild(ta);
  ta.select();
  try {
    if (document.execCommand("copy")) {
      document.body.removeChild(ta);
      return;
    }
  } catch (_) {}
  document.body.removeChild(ta);
  showCopyModal(text);
}

const copyModal = document.getElementById("copy-modal");
const copyModalText = document.getElementById("copy-modal-text");

function showCopyModal(text) {
  copyModalText.value = text;
  copyModal.classList.add("visible");
  copyModalText.focus();
  copyModalText.select();
}

function hideCopyModal() {
  copyModal.classList.remove("visible");
}

document.getElementById("copy-modal-close").onclick = hideCopyModal;
copyModal.addEventListener("click", (e) => {
  if (e.target === copyModal) hideCopyModal();
});

function buildHexHTML(bytes, startOffset) {
  const lines = [];
  for (let i = 0; i < bytes.length; i += 16) {
    let h = '<div class="hex-line"><span class="hex-offset">';
    h += (startOffset + i).toString(16).padStart(8, "0") + "  </span>";

    for (let j = 0; j < 16; j++) {
      if (j === 8) h += " ";
      if (i + j < bytes.length) {
        h += '<span class="hb" data-i="' + j + '">';
        h += bytes[i + j].toString(16).padStart(2, "0") + "</span> ";
      } else {
        h += "   ";
      }
    }

    h += '<span class="hex-sep"> |</span>';
    const end = Math.min(i + 16, bytes.length);
    for (let j = i; j < end; j++) {
      const b = bytes[j];
      let ch;
      if (b >= 0x20 && b <= 0x7e) {
        ch = String.fromCharCode(b);
        if (ch === "<") ch = "&lt;";
        else if (ch === ">") ch = "&gt;";
        else if (ch === "&") ch = "&amp;";
        else if (ch === '"') ch = "&quot;";
      } else {
        ch = ".";
      }
      h += '<span class="hc" data-i="' + (j - i) + '">' + ch + "</span>";
    }
    h += '<span class="hex-sep">|</span></div>';
    lines.push(h);
  }
  return lines.join("");
}

function clearHexHL() {
  hexHL.forEach((el) => el.classList.remove("hex-hl"));
  hexHL = [];
}
