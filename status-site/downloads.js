// Daily PyPI downloads of fastmcp, stacked by major version, with each GitHub
// release marked on the timeline. Reads downloads.json, which
// scripts/pypi_downloads.py publishes to the status branch once a day.
(() => {
  const $ = (id) => document.getElementById(id);
  const URL_ =
    window.location.origin === "https://prefecthq.github.io"
      ? "https://raw.githubusercontent.com/PrefectHQ/fastmcp/status/downloads.json"
      : new URL("downloads.json", window.location.href).href;
  const LINE_COLORS = {
    "4.x": "var(--dl-4)",
    "3.x": "var(--dl-3)",
    "2.x and older": "var(--dl-older)",
  };
  let data,
    days = window.innerWidth < 560 ? 30 : 90,
    prereleases = false,
    lastIndex = null;

  const number = (n) => n.toLocaleString("en-US");
  const short = (n) =>
    n >= 1e6
      ? `${+(n / 1e6).toFixed(n >= 1e7 ? 0 : 1)}M`
      : n >= 1e3
        ? `${Math.round(n / 1e3)}k`
        : `${n}`;
  const dayLabel = (day, options = {}) =>
    new Date(`${day}T12:00:00Z`).toLocaleDateString("en-US", {
      timeZone: "UTC",
      month: "short",
      day: "numeric",
      ...options,
    });
  // PyPI counts days in UTC, so a release lands on its UTC date too.
  const utcDay = (at) => new Date(at).toISOString().slice(0, 10);
  function node(tag, text, className) {
    const el = document.createElement(tag);
    if (text != null) el.textContent = text;
    if (className) el.className = className;
    return el;
  }
  function svg(tag, attrs, text) {
    const el = document.createElementNS("http://www.w3.org/2000/svg", tag);
    for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
    if (text != null) el.textContent = text;
    return el;
  }

  // A release's marker takes its major version's color, so a 3.x maintenance
  // release reads against the 3.x band, in a shade darker than the band.
  function lineColor(release, label) {
    const line = release.version.startsWith("4.")
      ? "4"
      : release.version.startsWith("3.")
        ? "3"
        : "older";
    return `var(--dl-${line}${label ? "-text" : ""})`;
  }
  function rows() {
    return days === "all" ? data.daily : data.daily.slice(-days);
  }
  function releasesIn(view) {
    const first = view[0].day,
      last = view.at(-1).day;
    return data.releases
      .filter((r) => prereleases || !r.prerelease)
      .map((r) => ({ ...r, day: utcDay(r.published_at) }))
      .filter((r) => r.day >= first && r.day <= last);
  }
  function weekSum(offset) {
    const all = data.daily;
    return all
      .slice(all.length - 7 - offset, all.length - offset)
      .reduce((sum, row) => sum + row.total, 0);
  }

  function totals() {
    const week = weekSum(0),
      before = weekSum(7),
      change = before ? Math.round(((week - before) / before) * 100) : 0;
    const last7 = data.daily.slice(-7);
    const share4 = Math.round(
      (100 * last7.reduce((s, r) => s + r.lines["4.x"], 0)) / (week || 1),
    );
    const host = $("downloads-totals");
    host.replaceChildren();
    for (const [label, value, note, trend, tip] of [
      [
        "last 7 days",
        short(week),
        `${change >= 0 ? "↑" : "↓"}${Math.abs(change)}% vs prior week`,
        change >= 0 ? "up" : "down",
        "Downloads of fastmcp from PyPI over the last seven full days.",
      ],
      [
        "last full day",
        short(data.daily.at(-1).total),
        dayLabel(data.daily.at(-1).day),
        "",
        "PyPI counts days in UTC and publishes each one the next morning.",
      ],
      [
        "4.x share",
        `${share4}%`,
        "of the last 7 days",
        "",
        "The rest are 3.x and older installs.",
      ],
    ]) {
      const box = node("div", null, "total"),
        name = node("span", label, "label");
      name.title = tip;
      box.append(name, node("strong", value));
      if (note) box.append(node("small", note, trend));
      host.append(box);
    }
  }

  function legend(view) {
    const host = $("downloads-legend");
    host.replaceChildren();
    for (const line of data.lines) {
      const item = node("span"),
        chip = node("span", null, "key");
      chip.style.background = LINE_COLORS[line];
      item.append(
        chip,
        `${line} ${short(view.reduce((s, r) => s + r.lines[line], 0))}`,
      );
      host.append(item);
    }
    const long = days === "all" || days >= 365;
    for (const [line, label] of [
      ["4", `4.x ${long ? "minor " : ""}release`],
      ["3", `3.x ${long ? "minor " : ""}release`],
    ]) {
      const item = node("span"),
        chip = node("span", null, "key release");
      chip.style.background = `var(--dl-${line}-text)`;
      item.append(chip, label);
      host.append(item);
    }
  }

  function chart() {
    const view = rows(),
      releases = releasesIn(view),
      host = $("downloads-chart");
    host.replaceChildren();
    const width = Math.max(280, host.clientWidth),
      phone = width < 560,
      height = phone ? 300 : 380;
    const graph = svg("svg", {
      viewBox: `0 0 ${width} ${height}`,
      class: "chart",
      role: "img",
      tabindex: 0,
      "aria-label":
        "Daily PyPI downloads of fastmcp by major version, with releases marked. Use left and right arrow keys to inspect a day.",
    });
    host.append(graph);
    const labelRows = phone ? 2 : 3,
      left = 44,
      right = width - 10,
      top = 16 + labelRows * 16,
      bottom = height - 28;
    const max = Math.max(...view.map((r) => r.total), 1);
    const magnitude = 10 ** Math.floor(Math.log10(max));
    const stepSize =
      [1, 2, 2.5, 5, 10].map((m) => m * magnitude).find((s) => max / s <= 4) ||
      magnitude * 10;
    const ceiling = Math.ceil(max / stepSize) * stepSize;
    const step = (right - left) / view.length;
    const x = (i) => left + (i + 0.5) * step;
    const y = (v) => bottom - (v / ceiling) * (bottom - top);
    for (let v = 0; v <= ceiling; v += stepSize) {
      graph.append(
        svg("line", { x1: left, x2: right, y1: y(v), y2: y(v), class: "grid" }),
        svg("text", { x: left - 8, y: y(v) + 4, "text-anchor": "end" }, short(v)),
      );
    }
    // Stacked areas, 4.x on the bottom.
    const base = view.map(() => 0);
    for (const line of data.lines) {
      const upper = view.map((r, i) => base[i] + r.lines[line]);
      const forward = view.map((_, i) => `${x(i)},${y(upper[i])}`);
      const back = view.map((_, i) => `${x(i)},${y(base[i])}`).reverse();
      graph.append(
        svg("path", {
          d: `M${forward.join(" L")} L${back.join(" L")} Z`,
          fill: LINE_COLORS[line],
          class: "dl-area",
        }),
      );
      upper.forEach((v, i) => (base[i] = v));
    }
    graph.append(
      svg("path", {
        d: view
          .map((r, i) => `${i ? "L" : "M"}${x(i)},${y(r.total)}`)
          .join(" "),
        class: "series dl-total",
      }),
    );
    // Release markers: a rule per release, labels placed in up to three rows
    // where they fit; every release is still in the readout and the list.
    const index = new Map(view.map((r, i) => [r.day, i]));
    const rowEnds = Array(labelRows).fill(-Infinity);
    // Over a year or more, patch releases would cover the chart; mark only
    // the x.y.0 releases there. The readout and the list still name them all.
    const marked =
      days === "all" || days >= 365
        ? releases.filter((r) => /^\d+\.\d+(\.0)?$/.test(r.version))
        : releases;
    for (const release of marked) {
      const at = x(index.get(release.day));
      graph.append(
        svg("line", {
          x1: at,
          x2: at,
          y1: top - 4,
          y2: bottom,
          class: `release-rule${release.prerelease ? " pre" : ""}`,
          stroke: lineColor(release, true),
        }),
      );
      const text = release.version,
        textWidth = text.length * 7 + 6;
      const row = rowEnds.findIndex((end) => at > end + 4);
      if (row === -1 || at + textWidth > right + 8) continue;
      rowEnds[row] = at + textWidth;
      graph.append(
        svg("line", {
          x1: at,
          x2: at,
          y1: 16 + row * 16 - 4,
          y2: top - 4,
          class: `release-rule${release.prerelease ? " pre" : ""}`,
          stroke: lineColor(release, true),
        }),
        svg(
          "text",
          {
            x: at + 3,
            y: 16 + row * 16 + 4,
            class: "release-label",
            style: `fill: ${lineColor(release, true)}`,
          },
          text,
        ),
      );
    }
    const count = phone ? 3 : 5;
    for (let k = 0; k < count; k++) {
      const i = Math.round((k * (view.length - 1)) / (count - 1));
      graph.append(
        svg(
          "text",
          {
            x: x(i),
            y: bottom + 20,
            "text-anchor": k === 0 ? "start" : k === count - 1 ? "end" : "middle",
          },
          dayLabel(view[i].day, days === "all" || days === 365 ? { year: "2-digit" } : {}),
        ),
      );
    }
    const cursor = svg("rect", {
      x: left,
      y: top,
      width: Math.max(step, 2),
      height: bottom - top,
      fill: "var(--text)",
      opacity: 0.08,
      visibility: "hidden",
    });
    graph.append(cursor);
    const byDay = new Map();
    for (const r of releases) byDay.set(r.day, [...(byDay.get(r.day) || []), r]);
    const show = (i) => {
      lastIndex = i;
      const row = view[i];
      cursor.setAttribute("x", left + i * step);
      cursor.setAttribute("visibility", "visible");
      const readout = $("downloads-readout");
      readout.replaceChildren(
        node(
          "span",
          `${dayLabel(row.day, { weekday: "short", year: "numeric" })} · ${number(row.total)} downloads · ${data.lines
            .map((line) => `${line} ${short(row.lines[line])}`)
            .join(" · ")}`,
        ),
      );
      for (const r of byDay.get(row.day) || []) {
        const line = node("span", null, "release-readout"),
          link = node("a", `v${r.version}`);
        link.href = r.url;
        line.append("released ", link, r.title ? ` ${r.title}` : "");
        readout.append(line);
      }
    };
    const nearest = (event) => {
      const rect = graph.getBoundingClientRect();
      const pos = ((event.clientX - rect.left) * width) / rect.width;
      return Math.max(0, Math.min(view.length - 1, Math.floor((pos - left) / step)));
    };
    let index_ = lastIndex != null && lastIndex < view.length ? lastIndex : view.length - 1;
    graph.addEventListener("pointermove", (e) => show((index_ = nearest(e))));
    graph.addEventListener("click", (e) => {
      if (e.detail !== 0) index_ = nearest(e);
      show(index_);
    });
    graph.addEventListener("focus", () => show(index_));
    graph.addEventListener("keydown", (e) => {
      const moves = {
        ArrowLeft: -1,
        ArrowRight: 1,
        Home: -Infinity,
        End: Infinity,
      };
      if (!(e.key in moves)) return;
      e.preventDefault();
      index_ = Math.max(0, Math.min(view.length - 1, index_ + moves[e.key]));
      show(index_);
    });
    show(index_);
    legend(view);
    list(releases);
  }

  function list(releases) {
    $("downloads-releases-title").textContent = `${releases.length} ${
      prereleases ? "releases" : "stable releases"
    } in range`;
    const host = $("downloads-releases");
    host.replaceChildren();
    for (const r of [...releases].reverse()) {
      const row = node("div", null, "work-row"),
        link = node("a", `v${r.version}`);
      link.href = r.url;
      row.append(
        link,
        node("p", r.title || ""),
        node(
          "span",
          `${dayLabel(r.day, { year: "numeric" })}${r.prerelease ? " · prerelease" : ""}`,
          "state",
        ),
      );
      host.append(row);
    }
  }

  async function load() {
    $("downloads-data").href = URL_;
    try {
      const response = await fetch(URL_, { cache: "no-store" });
      if (!response.ok) throw new Error("Downloads unavailable");
      const next = await response.json();
      if (next.schema !== "fastmcp-downloads/1" || !next.daily?.length)
        throw new Error("Invalid downloads data");
      data = next;
      const latest = data.daily.at(-1).day;
      $("downloads-freshness").textContent = `through ${dayLabel(latest)} UTC`;
      totals();
      chart();
    } catch {
      $("downloads-freshness").textContent = "unavailable";
    }
  }

  document
    .querySelectorAll("[data-dl-days]")
    .forEach((b) => b.setAttribute("aria-pressed", b.dataset.dlDays === String(days)));
  document.querySelectorAll("[data-dl-days]").forEach((button) =>
    button.addEventListener("click", () => {
      days =
        button.dataset.dlDays === "all" ? "all" : Number(button.dataset.dlDays);
      document
        .querySelectorAll("[data-dl-days]")
        .forEach((b) => b.setAttribute("aria-pressed", b === button));
      lastIndex = null;
      if (data) chart();
    }),
  );
  $("downloads-prereleases").addEventListener("click", (event) => {
    prereleases = !prereleases;
    event.currentTarget.setAttribute("aria-pressed", prereleases);
    if (data) chart();
  });
  let resize;
  new ResizeObserver(() => {
    clearTimeout(resize);
    resize = setTimeout(() => data && chart(), 100);
  }).observe($("downloads-chart"));
  load();
  setInterval(load, 3600000);
})();
