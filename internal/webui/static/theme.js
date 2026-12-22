// Light / dark switch. Loaded before the page is drawn, so that it does not flash.
"use strict";

(() => {
  // A cookie rather than localStorage, which depends on the port: it changes at each start.
  const name = "plakar-desktop-theme";
  const system = matchMedia("(prefers-color-scheme: dark)");
  const root = document.documentElement;

  const saved = document.cookie.split("; ").find((c) => c.startsWith(name + "="))?.slice(name.length + 1);
  if (saved === "light" || saved === "dark") root.dataset.theme = saved;

  const isDark = () => (root.dataset.theme ? root.dataset.theme === "dark" : system.matches);

  document.addEventListener("DOMContentLoaded", () => {
    const button = document.getElementById("theme");
    if (!button) return;
    const show = () => button.setAttribute("aria-checked", String(isDark()));
    button.hidden = false;
    show();
    system.addEventListener("change", show);
    button.addEventListener("click", () => {
      const dark = !isDark();
      if (dark === system.matches) {
        // Same as the desktop: follow it again.
        delete root.dataset.theme;
        document.cookie = `${name}=; Path=/; SameSite=Strict; Max-Age=0`;
      } else {
        root.dataset.theme = dark ? "dark" : "light";
        document.cookie = `${name}=${root.dataset.theme}; Path=/; SameSite=Strict; Max-Age=31536000`;
      }
      show();
    });
  });
})();
