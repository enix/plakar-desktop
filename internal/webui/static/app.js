// Keeps the state of jobs and runs up to date. The page works without it.
"use strict";

// A reload must not show "Backup requested." again.
if (new URLSearchParams(location.search).has("ok")) {
  history.replaceState(null, "", location.pathname);
}

const live = document.getElementById("live");

async function refresh() {
  if (document.hidden || !live.hasAttribute("data-refresh")) return;
  let page;
  try {
    const resp = await fetch(location.pathname + location.search);
    if (resp.status === 401) return location.reload();
    if (!resp.ok) return;
    page = new DOMParser().parseFromString(await resp.text(), "text/html");
  } catch {
    return; // the application was stopped
  }
  const next = page.getElementById("live");
  // Do not take the keyboard focus or a text selection away.
  const busy = live.contains(document.activeElement) || !getSelection().isCollapsed;
  if (!next || busy) return;
  // The log of a finished run no longer changes.
  live.toggleAttribute("data-refresh", next.hasAttribute("data-refresh"));
  if (next.innerHTML !== live.innerHTML) live.replaceChildren(...next.childNodes);
}

if (live) {
  setInterval(refresh, 5000);
  document.addEventListener("visibilitychange", refresh);
}

// ---- job editor ----

function appendLines(area, values) {
  const lines = area.value.split("\n").filter((l) => l.trim() !== "");
  for (const v of values) if (!lines.includes(v)) lines.push(v);
  area.value = lines.join("\n");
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
        appendLines(document.getElementById("paths"), await resp.json());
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
