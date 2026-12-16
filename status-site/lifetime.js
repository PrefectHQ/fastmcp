// Lifetime downloads of FastMCP, Python and TypeScript together, with GitHub
// counts. Reads stats.json, which the fastmcp-stats flow in Prefect Cloud
// collects and pypi-downloads.yml publishes to the status branch once a day.
(() => {
  const $ = (id) => document.getElementById(id);
  const URL_ =
    window.location.origin === "https://prefecthq.github.io"
      ? "https://raw.githubusercontent.com/PrefectHQ/fastmcp/status/stats.json"
      : new URL("stats.json", window.location.href).href;
  let data, lastIndex = null;

  const number = (n) => n.toLocaleString("en-US");
  const short = (n) =>
    n >= 1e9
      ? `${+(n / 1e9).toFixed(2)}B`
      : n >= 1e6
        ? `${+(n / 1e6).toFixed(n >= 1e8 ? 0 : 1)}M`
        : n >= 1e3
          ? `${+(n / 1e3).toFixed(n >= 1e4 ? 0 : 1)}k`
          : `${n}`;
  const dayLabel = (day, options = {}) =>
    new Date(`${day}T12:00:00Z`).toLocaleDateString("en-US", {
      timeZone: "UTC",
      month: "short",
      day: "numeric",
      ...options,
    });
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

  // Running totals, one per day.
  function cumulative() {
    let python = 0,
      typescript = 0;
    return data.daily.map((r) => {
      python += r.python;
      typescript += r.typescript;
      return { ...r, day_total: r.python + r.typescript, python_sum: python, typescript_sum: typescript, total: python + typescript };
    });
  }

  function totals(rows) {
    const last = rows.at(-1);
    const recent = rows.slice(-30).reduce((s, r) => s + r.day_total, 0);
    // The last full calendar month (UTC), so a partial month never reads low.
    const through = new Date(`${last.day}T12:00:00Z`);
    const monthEnd = new Date(`${last.day}T12:00:00Z`);
    monthEnd.setUTCDate(monthEnd.getUTCDate() + 1);
    const monthKey =
      monthEnd.getUTCDate() === 1
        ? last.day.slice(0, 7)
        : new Date(Date.UTC(through.getUTCFullYear(), through.getUTCMonth() - 1, 15))
            .toISOString()
            .slice(0, 7);
    const month = rows
      .filter((r) => r.day.startsWith(monthKey))
      .reduce((s, r) => s + r.day_total, 0);
    const monthName = new Date(`${monthKey}-15T12:00:00Z`).toLocaleDateString(
      "en-US",
      { timeZone: "UTC", month: "long" },
    );
    const host = $("lifetime-totals");
    host.replaceChildren();
    for (const [label, value, note, tip] of [
      [
        "lifetime",
        short(last.total),
        number(last.total),
        `${number(last.total)} downloads of fastmcp from PyPI and @prefecthq/fastmcp-ts from npm. PyPI's public logs start November 30, 2024.`,
      ],
      ["last 30 days", short(recent), number(recent), "Downloads over the last 30 full days."],
      [monthName.toLowerCase(), short(month), "last full month", "Downloads in the last full calendar month, UTC."],
      [
        "github stars",
        short(data.github.stars),
        `${number(data.github.contributors)} contributors`,
        `Stars on PrefectHQ/fastmcp as of ${dayLabel(data.github_as_of, { year: "numeric" })}. Contributors are everyone with a commit on main, bots included.`,
      ],
    ]) {
      const box = node("div", null, "total"),
        name = node("span", label, "label");
      name.title = tip;
      box.append(name, node("strong", value), node("small", note));
      host.append(box);
    }
  }

  function legend(rows) {
    const last = rows.at(-1),
      host = $("lifetime-legend");
    host.replaceChildren();
    for (const [color, label] of [
      ["var(--dl-4)", `python (fastmcp) ${short(last.python_sum)}`],
      ["var(--pr)", `typescript (@prefecthq/fastmcp-ts) ${short(last.typescript_sum)}`],
    ]) {
      const item = node("span"),
        chip = node("span", null, "key");
      chip.style.background = color;
      item.append(chip, label);
      host.append(item);
    }
  }

  function chart() {
    const view = cumulative(),
      host = $("lifetime-chart");
    host.replaceChildren();
    const width = Math.max(280, host.clientWidth),
      phone = width < 560,
      height = phone ? 280 : 360;
    const graph = svg("svg", {
      viewBox: `0 0 ${width} ${height}`,
      class: "chart",
      role: "img",
      tabindex: 0,
      "aria-label":
        "Running total of FastMCP downloads from PyPI and npm since November 2024. Use left and right arrow keys to inspect a day.",
    });
    host.append(graph);
    const left = 48,
      right = width - 10,
      top = 12,
      bottom = height - 28;
    const max = Math.max(view.at(-1).total, 1);
    const magnitude = 10 ** Math.floor(Math.log10(max));
    const stepSize =
      [1, 2, 2.5, 5, 10].map((m) => m * magnitude).find((s) => max / s <= 5) ||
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
    // Python on the bottom, TypeScript stacked on top of it.
    for (const [upper, lower, color] of [
      [(r) => r.python_sum, () => 0, "var(--dl-4)"],
      [(r) => r.total, (r) => r.python_sum, "var(--pr)"],
    ]) {
      const forward = view.map((r, i) => `${x(i)},${y(upper(r))}`);
      const back = view.map((r, i) => `${x(i)},${y(lower(r))}`).reverse();
      graph.append(
        svg("path", {
          d: `M${forward.join(" L")} L${back.join(" L")} Z`,
          fill: color,
          class: "dl-area",
        }),
      );
    }
    graph.append(
      svg("path", {
        d: view.map((r, i) => `${i ? "L" : "M"}${x(i)},${y(r.total)}`).join(" "),
        class: "series dl-total",
      }),
    );
    const count = phone ? 3 : 6;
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
          new Date(`${view[i].day}T12:00:00Z`).toLocaleDateString("en-US", {
            timeZone: "UTC",
            month: "short",
            year: "numeric",
          }),
        ),
      );
    }
    const cursor = svg("line", {
      y1: top,
      y2: bottom,
      class: "cursor",
      visibility: "hidden",
    });
    const dot = svg("circle", { r: 4, fill: "var(--bright)", visibility: "hidden" });
    graph.append(cursor, dot);
    const show = (i) => {
      lastIndex = i;
      const row = view[i];
      cursor.setAttribute("x1", x(i));
      cursor.setAttribute("x2", x(i));
      cursor.setAttribute("visibility", "visible");
      dot.setAttribute("cx", x(i));
      dot.setAttribute("cy", y(row.total));
      dot.setAttribute("visibility", "visible");
      $("lifetime-readout").replaceChildren(
        node(
          "span",
          `${dayLabel(row.day, { weekday: "short", year: "numeric" })} · ${number(row.total)} so far · ${number(row.day_total)} that day (python ${short(row.python)} · typescript ${short(row.typescript)})`,
        ),
      );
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
      const moves = { ArrowLeft: -1, ArrowRight: 1, Home: -Infinity, End: Infinity };
      if (!(e.key in moves)) return;
      e.preventDefault();
      index_ = Math.max(0, Math.min(view.length - 1, index_ + moves[e.key]));
      show(index_);
    });
    show(index_);
    totals(view);
    legend(view);
  }

  async function load() {
    $("lifetime-data").href = URL_;
    try {
      const response = await fetch(URL_, { cache: "no-store" });
      if (!response.ok) throw new Error("Stats unavailable");
      const next = await response.json();
      if (next.schema !== "fastmcp-stats/1" || !next.daily?.length)
        throw new Error("Invalid stats data");
      data = next;
      $("lifetime-freshness").textContent = `through ${dayLabel(data.through)} UTC`;
      chart();
    } catch {
      $("lifetime-freshness").textContent = "unavailable";
    }
  }

  let resize;
  new ResizeObserver(() => {
    clearTimeout(resize);
    resize = setTimeout(() => data && chart(), 100);
  }).observe($("lifetime-chart"));
  load();
  setInterval(load, 3600000);
})();
