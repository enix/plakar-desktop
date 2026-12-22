// Keeps the state of jobs and runs up to date. The page works without it.
"use strict";

// A reload must not show "Backup requested." again.
if (new URLSearchParams(location.search).has("ok")) {
  history.replaceState(null, "", location.pathname);
}

// Every element with data-live is replaced by its new version, found by its ID. The page
// stops asking once no element has data-refresh, e.g. when a run is finished.
const period = document.querySelector("[data-follow]") ? 2000 : 5000;
let refreshing = false;

// inUse tells whether replacing an element would lose the keyboard focus or a selection.
function inUse(el) {
  const selection = getSelection();
  return (el !== document.activeElement && el.contains(document.activeElement)) ||
    (!selection.isCollapsed && selection.containsNode(el, true));
}

function atBottom() {
  const page = document.documentElement;
  return page.scrollHeight - page.clientHeight - scrollY < 40;
}

async function refresh() {
  if (refreshing || document.hidden || !document.querySelector("[data-refresh]")) return;
  refreshing = true;
  try {
    const resp = await fetch(location.pathname + location.search);
    if (resp.status === 401) return location.reload();
    if (!resp.ok) return;
    const page = new DOMParser().parseFromString(await resp.text(), "text/html");
    const follow = document.querySelector("[data-follow]") && atBottom();
    for (const el of document.querySelectorAll("[data-live]")) {
      const next = page.getElementById(el.id);
      if (!next || inUse(el)) continue; // still has data-refresh: tried again later
      el.toggleAttribute("data-refresh", next.hasAttribute("data-refresh"));
      if (next.innerHTML !== el.innerHTML) el.replaceChildren(...next.childNodes);
    }
    if (follow) scrollTo(0, document.documentElement.scrollHeight);
  } catch {
    // The application was stopped.
  } finally {
    refreshing = false;
  }
}

if (document.querySelector("[data-refresh]")) {
  setInterval(refresh, period);
  document.addEventListener("visibilitychange", refresh);
  // Show the end of the log of a run in progress, where new lines are added.
  if (document.querySelector("[data-follow]")) scrollTo(0, document.documentElement.scrollHeight);
}

// ---- job editor ----

function appendLines(area, values) {
  const lines = area.value.split("\n").filter((l) => l.trim() !== "");
  for (const v of values) if (!lines.includes(v)) lines.push(v);
  area.value = lines.join("\n");
}

const paths = document.getElementById("paths");
let checking = 0;

// Warns about folders that do not exist; the job can be saved anyway.
async function checkPaths() {
  const id = ++checking;
  try {
    const body = new URLSearchParams({ csrf: paths.form.elements.csrf.value, paths: paths.value });
    const resp = await fetch("/folders/check", { method: "POST", body });
    const text = await resp.text();
    if (resp.ok && id === checking) document.getElementById("paths-warning").textContent = text;
  } catch {} // the application was stopped
}

if (paths) {
  let timer;
  paths.addEventListener("input", () => {
    clearTimeout(timer);
    timer = setTimeout(checkPaths, 600);
  });
}

const choose = document.getElementById("choose");
if (choose) {
  const info = document.getElementById("choose-status");
  const hint = info.textContent;
  choose.hidden = false;
  choose.addEventListener("click", async () => {
    choose.disabled = true;
    info.textContent = "Choose folders in the dialog that opens…";
    try {
      const body = new URLSearchParams({ csrf: choose.form.elements.csrf.value });
      const resp = await fetch("/folders/choose", { method: "POST", body });
      if (resp.ok) {
        appendLines(paths, await resp.json());
        checkPaths();
        info.textContent = hint;
      } else {
        info.textContent = await resp.text();
      }
    } catch {
      info.textContent = "plakar-desktop does not answer.";
    }
    choose.disabled = false;
  });
}

const patterns = document.getElementById("patterns");
if (patterns) {
  patterns.hidden = false;
  patterns.addEventListener("click", (e) => {
    if (e.target.value) appendLines(document.getElementById("ignore"), [e.target.value]);
  });
}

for (const set of document.querySelectorAll("[data-schedule]")) {
  const output = set.querySelector("output");
  let last = 0;
  set.addEventListener("input", async () => {
    const query = new URLSearchParams();
    for (const el of set.querySelectorAll("[name]")) {
      query.set(el.name.slice(set.dataset.schedule.length), el.value);
    }
    const id = ++last;
    try {
      const resp = await fetch("/schedule/preview?" + query);
      const text = await resp.text();
      if (resp.ok && id === last) output.textContent = text;
    } catch {} // the application was stopped
  });
}
