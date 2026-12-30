// === Settings ===
settingHost.value = localStorage.getItem("tweaker_host") || "";
settingHost.placeholder = location.host;
settingHost.addEventListener("input", () => {
  const val = settingHost.value.trim();
  if (val) {
    localStorage.setItem("tweaker_host", val);
  } else {
    localStorage.removeItem("tweaker_host");
  }
});

// === Shell port change ===
const shellPortInput = document.getElementById("setting-shell-port");
const shellPortDisplay = document.getElementById("settings-shell-port-display");
shellPortInput.value = window.TWEAKER.shellPort;

document.getElementById("setting-shell-port-btn").onclick = async () => {
  const port = parseInt(shellPortInput.value);
  if (!port || port < 1 || port > 65535) return;

  const res = await fetch("/api/shells/listener", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ port: port, force: false }),
  });
  const data = await res.json();

  if (data.warning) {
    if (!confirm(data.warning + ". Continue?")) return;
    const res2 = await fetch("/api/shells/listener", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ port: port, force: true }),
    });
    const data2 = await res2.json();
    if (data2.error) { alert(data2.error); return; }
  } else if (data.error) {
    alert(data.error);
    return;
  }

  window.TWEAKER.shellPort = port;
  rshPort.value = port;
  if (shellPortDisplay) shellPortDisplay.textContent = port;
};
