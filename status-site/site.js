// The bar at the top of every page, and the light or dark choice they share.
// Loaded in <head> without defer, so the theme is set before anything is drawn.
(() => {
  const KEY = "maintenance-theme";
  const root = document.documentElement;
  // this file is at the top of the site, so every link is relative to it
  const top = new URL("./", document.currentScript.src);
  const PAGES = [
    ["status", "./"],
    ["floor", "./floor/"],
    ["rules", "./rules/"],
  ];
  let saved = null;
  try {
    saved = localStorage.getItem(KEY);
  } catch {}
  root.dataset.theme =
    saved || (matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light");

  document.addEventListener("DOMContentLoaded", () => {
    const bar = document.querySelector(".site-bar");
    const link = (text, href) => {
      const a = document.createElement("a");
      const label = document.createElement("span");
      label.textContent = text;
      a.href = href;
      a.append(label);
      return a;
    };
    const home = link("fastmcp", "https://github.com/PrefectHQ/fastmcp");
    home.className = "home";
    const pages = PAGES.map(([name, path]) => {
      const a = link(name, new URL(path, top).href);
      if (name === bar.dataset.page) a.setAttribute("aria-current", "page");
      return a;
    });
    const theme = document.createElement("button");
    theme.textContent = "theme";
    theme.setAttribute("aria-label", "Switch color theme");
    theme.addEventListener("click", () => {
      root.dataset.theme = root.dataset.theme === "dark" ? "light" : "dark";
      try {
        localStorage.setItem(KEY, root.dataset.theme);
      } catch {}
    });
    bar.replaceChildren(home, ...pages, theme);
  });
})();
