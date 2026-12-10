"use strict";

const $ = (id) => document.getElementById(id);

// Escape text before putting it into HTML so log content can never inject markup.
function esc(value) {
  return String(value ?? "").replace(/[&<>"']/g, (c) => ({
    "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
  }[c]));
}

function fmtTime(iso) {
  if (!iso) return "–";
  const d = new Date(iso);
  return isNaN(d) ? "–" : d.toISOString().replace("T", " ").slice(0, 19);
}

async function postJSON(url, body) {
  const res = await fetch(url, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || `Request failed (${res.status})`);
  return data;
}

function showError(el, message) {
  el.textContent = message;
  el.hidden = !message;
}

async function withBusy(button, label, fn) {
  const original = button.textContent;
  button.disabled = true;
  button.textContent = label;
  try { await fn(); } finally {
    button.disabled = false;
    button.textContent = original;
  }
}

/* ---------- Tabs ---------- */
document.querySelectorAll(".tab").forEach((tab) => {
  tab.addEventListener("click", () => {
    document.querySelectorAll(".tab").forEach((t) => {
      t.classList.toggle("active", t === tab);
      t.setAttribute("aria-selected", t === tab);
    });
    $("panel-triage").hidden = tab.dataset.tab !== "triage";
    $("panel-health").hidden = tab.dataset.tab !== "health";
  });
});

/* ---------- Log triage ---------- */
const MAX_FILE_BYTES = 10 * 1024 * 1024;

function loadFile(file) {
  if (!file) return;
  if (file.size > MAX_FILE_BYTES) {
    showError($("triage-error"), "That file is larger than 10 MB. Try a smaller slice of the log.");
    return;
  }
  const reader = new FileReader();
  reader.onload = () => {
    $("logtext").value = reader.result;
    $("filename").textContent = `${file.name} · ${(file.size / 1024).toFixed(1)} KB loaded`;
    showError($("triage-error"), "");
  };
  reader.readAsText(file);
}

$("logfile").addEventListener("change", (e) => loadFile(e.target.files[0]));

const dz = $("dropzone");
["dragenter", "dragover"].forEach((ev) => dz.addEventListener(ev, (e) => { e.preventDefault(); dz.classList.add("drag"); }));
["dragleave", "drop"].forEach((ev) => dz.addEventListener(ev, (e) => { e.preventDefault(); dz.classList.remove("drag"); }));
dz.addEventListener("drop", (e) => loadFile(e.dataTransfer.files[0]));

$("sample").addEventListener("click", async () => {
  const res = await fetch("sample.log");
  $("logtext").value = await res.text();
  $("filename").textContent = "sample.log loaded";
  showError($("triage-error"), "");
});

$("clear").addEventListener("click", () => {
  $("logtext").value = "";
  $("filename").textContent = "";
  $("logfile").value = "";
  $("triage-results").hidden = true;
  showError($("triage-error"), "");
});

$("analyze").addEventListener("click", () => withBusy($("analyze"), "Analyzing…", async () => {
  showError($("triage-error"), "");
  try {
    const report = await postJSON("api/triage", {
      log: $("logtext").value,
      min_level: $("minlevel").value,
      top: parseInt($("top").value, 10) || 20,
    });
    renderTriage(report);
  } catch (err) {
    $("triage-results").hidden = true;
    showError($("triage-error"), err.message);
  }
}));

function renderTriage(r) {
  const levels = ["FATAL", "ERROR", "WARN", "INFO", "DEBUG", "OTHER"];
  $("levelstats").innerHTML =
    `<div class="stat"><div class="label">Lines</div><div class="value">${r.lines}</div></div>` +
    levels.map((l) => `<div class="stat ${l.toLowerCase()}"><div class="label">${l}</div><div class="value">${r.by_level[l] || 0}</div></div>`).join("");

  const shown = r.groups.length;
  $("groups-title").textContent = shown === r.total_groups
    ? `${shown} issue group${shown === 1 ? "" : "s"} (level ≥ ${r.min_level})`
    : `Top ${shown} of ${r.total_groups} issue groups (level ≥ ${r.min_level})`;

  const body = $("groups");
  if (shown === 0) {
    body.innerHTML = `<tr><td colspan="6" class="empty">No issues at level ${esc(r.min_level)} or above. 🎉</td></tr>`;
  } else {
    const max = Math.max(...r.groups.map((g) => g.count));
    body.innerHTML = r.groups.map((g, i) => `
      <tr class="group" data-i="${i}">
        <td>${i + 1}</td>
        <td><div class="count"><span>${g.count}</span><span class="bar" style="width:${Math.max(4, (g.count / max) * 70)}px"></span></div></td>
        <td><span class="badge ${esc(g.level)}">${esc(g.level)}</span></td>
        <td class="pattern">${esc(g.pattern)}</td>
        <td class="time">${fmtTime(g.first_seen)}</td>
        <td class="time">${fmtTime(g.last_seen)}</td>
      </tr>
      <tr class="example" data-for="${i}" hidden><td></td><td colspan="5">Example: ${esc(g.example)}</td></tr>`).join("");

    body.querySelectorAll("tr.group").forEach((row) => row.addEventListener("click", () => {
      const ex = body.querySelector(`tr.example[data-for="${row.dataset.i}"]`);
      ex.hidden = !ex.hidden;
    }));
  }
  $("triage-results").hidden = false;
}

/* ---------- API health ---------- */
$("check").addEventListener("click", () => withBusy($("check"), "Checking…", async () => {
  showError($("health-error"), "");
  try {
    const data = await postJSON("api/health", {
      urls: $("urls").value.split("\n"),
      slow_ms: parseInt($("slowms").value, 10) || 0,
      timeout_ms: parseInt($("timeoutms").value, 10) || 5000,
    });
    renderHealth(data);
  } catch (err) {
    $("health-results").hidden = true;
    showError($("health-error"), err.message);
  }
}));

function renderHealth(d) {
  $("healthstats").innerHTML = `
    <div class="stat"><div class="label">Checked</div><div class="value">${d.total}</div></div>
    <div class="stat ok"><div class="label">Healthy</div><div class="value">${d.healthy}</div></div>
    <div class="stat error"><div class="label">Failing</div><div class="value">${d.total - d.healthy}</div></div>
    <div class="stat warn"><div class="label">Slow</div><div class="value">${d.slow}</div></div>`;

  $("healthrows").innerHTML = d.results.map((r) => {
    const result = !r.ok ? "FAIL" : r.slow ? "SLOW" : "OK";
    return `<tr>
      <td><span class="badge ${result}">${result}</span></td>
      <td>${r.status || "–"}</td>
      <td>${r.latency_ms} ms</td>
      <td class="url">${esc(r.url)}</td>
      <td>${esc(r.error || "")}</td>
    </tr>`;
  }).join("");
  $("health-results").hidden = false;
}
