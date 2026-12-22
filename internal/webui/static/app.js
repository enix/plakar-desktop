// Keeps the state of the jobs up to date. The page works without it.
"use strict";

// A reload must not show "Backup requested." again.
if (new URLSearchParams(location.search).has("ok")) {
  history.replaceState(null, "", location.pathname);
}

const live = document.getElementById("live");

async function refresh() {
  if (document.hidden) return;
  let page;
  try {
    const resp = await fetch("/");
    if (resp.status === 401) return location.reload();
    if (!resp.ok) return;
    page = new DOMParser().parseFromString(await resp.text(), "text/html");
  } catch {
    return; // the application was stopped
  }
  const next = page.getElementById("live");
  // Do not take the keyboard focus or a text selection away.
  const busy = live.contains(document.activeElement) || !getSelection().isCollapsed;
  if (next && !busy && next.innerHTML !== live.innerHTML) live.replaceChildren(...next.childNodes);
}

if (live) {
  setInterval(refresh, 5000);
  document.addEventListener("visibilitychange", refresh);
}
