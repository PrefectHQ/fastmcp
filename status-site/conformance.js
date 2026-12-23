// SDK conformance grid. Independent of the other panels: its own data file,
// its own failures, its own refresh. Every cell comes from conformance.json,
// which conformance/driver.py writes from a real run; nothing here is typed by
// hand. One row per SDK that ran and one cell per scenario, so a new SDK adds a
// row as soon as the driver runs it. Selecting a cell shows the request, what
// was expected, and what each SDK returned.
(() => {
  const el = (id) => document.getElementById(id);
  const DATA_URL =
    window.location.hostname !== "localhost"
      ? "https://raw.githubusercontent.com/PrefectHQ/fastmcp/status/conformance.json"
      : new URL("conformance.json", window.location.href).href;
  const REPO = "https://github.com/PrefectHQ/fastmcp";
  const RUNS_URL = `${REPO}/actions/workflows/conformance.yml`;
  // Rebuilt on every relevant push and daily.
  const STALE_HOURS = 36;
  // #sdk-conformance/tool-unknown selects one scenario;
  // #sdk-conformance/tool-unknown/typescript one cell.
  const SECTION = "sdk-conformance";
  const CHECKED = ["pass", "partial", "fail"];
  const STATES = {
    pass: { glyph: "✓", label: "passes" },
    partial: { glyph: "◐", label: "partly passes" },
    fail: { glyph: "✗", label: "fails" },
    excluded: { glyph: "", label: "doesn’t have it yet" },
    unchecked: { glyph: "", label: "no scenario yet" },
    unavailable: { glyph: "", label: "not run" },
  };
  // Row and column labels shrink to the usual file extension on phones.
  const SHORT = { python: "py", typescript: "ts", rust: "rs" };
  let report,
    selected = null;

  function make(tag, text, className) {
    const node = document.createElement(tag);
    if (text != null) node.textContent = text;
    if (className) node.className = className;
    return node;
  }
  // Names in the data use `backticks` for code; render those, escape the rest.
  function rich(text) {
    const span = make("span");
    String(text)
      .split("`")
      .forEach((part, i) => {
        if (part) span.append(i % 2 ? make("code", part) : part);
      });
    return span;
  }
  const narrow = () => window.matchMedia("(max-width: 600px)").matches;
  const rows = () => report.implementations.filter((i) => i.ran);
  const sdkLabel = (impl) =>
    narrow() ? (SHORT[impl.key] ?? impl.key) : impl.name.toLowerCase();
  const scenarioName = (s) => s.name || s.id;
  function groups() {
    const out = [];
    for (const s of report.scenarios) {
      let last = out.at(-1);
      if (!last || last.key !== s.group) {
        last = {
          key: s.group,
          label: (report.groups?.[s.group] ?? s.group ?? "scenarios").toLowerCase(),
          items: [],
        };
        out.push(last);
      }
      last.items.push(s);
    }
    return out;
  }
  function counts(key, list = report.scenarios) {
    const cells = list
      .map((s) => s.results[key])
      .filter((c) => CHECKED.includes(c.state));
    return [cells.filter((c) => c.state === "pass").length, cells.length];
  }
  function parseHash() {
    let h = window.location.hash.slice(1);
    try {
      h = decodeURIComponent(h);
    } catch {}
    if (!h.startsWith(`${SECTION}/`)) return null;
    const [id, key] = h.slice(SECTION.length + 1).split("/");
    return report?.scenarios.some((s) => s.id === id)
      ? { id, key: key || null }
      : null;
  }

  function cell(c, title, onSelect) {
    const state = STATES[c.state] ?? STATES.unavailable;
    const clickable = onSelect && [...CHECKED, "excluded"].includes(c.state);
    const node = make(
      clickable ? "button" : "span",
      state.glyph,
      `cf-cell cf-${c.state}`,
    );
    node.title = title ? `${title}: ${c.reason || state.label}` : state.label;
    if (clickable) {
      node.setAttribute("aria-label", node.title);
      node.addEventListener("click", onSelect);
    } else node.setAttribute("aria-hidden", "true");
    return node;
  }

  function select(id, key) {
    selected = { id, key };
    history.replaceState(
      null,
      "",
      `#${SECTION}/${id}${key ? `/${key}` : ""}`,
    );
    drawGrid();
    drawNames();
    describe();
  }

  function summary() {
    const host = el("conformance-summary");
    host.replaceChildren();
    for (const impl of rows()) {
      const [passed, total] = counts(impl.key);
      const item = make("span");
      item.title = `${impl.package}, ${impl.path} in this repository`;
      item.append(
        make("b", `${passed}/${total}`),
        ` ${impl.name.toLowerCase()}${impl.key === report.reference ? " (reference)" : ""}`,
      );
      host.append(item);
    }
    const waiting = report.implementations.filter((i) => !i.ran);
    if (waiting.length) {
      const names = waiting.map((i) => i.name.toLowerCase());
      const list =
        names.length === 1
          ? names[0]
          : `${names.slice(0, -1).join(", ")} and ${names.at(-1)}`;
      host.append(
        make("span", `${list} get a row once they're in this repository`, "cf-dim"),
      );
    }
  }

  // One block per group: a row per SDK and a cell per scenario. Blocks sit side
  // by side and wrap, and on a phone a long block continues on the next lines, so
  // more scenarios make the section taller, never wider.
  function drawGrid() {
    const host = el("conformance-grid");
    const gs = groups();
    const width = host.clientWidth || 800;
    const labelWidth = narrow() ? 30 : 84;
    const countWidth = narrow() ? 44 : 46;
    const longest = Math.max(...gs.map((g) => g.items.length));
    const perLine = narrow() ? 16 : longest;
    const size = Math.max(
      8,
      Math.min(20, Math.floor((width - labelWidth - countWidth) / perLine) - 2),
    );
    const blocks = gs.map((g) => {
      const grid = make("div", null, "cf-grid");
      grid.style.setProperty("--cf-cell", `${size}px`);
      grid.style.gridTemplateColumns = `${labelWidth}px repeat(${Math.min(g.items.length, perLine)}, ${size}px) ${countWidth}px`;
      if (size < 16) grid.classList.add("cf-tiny");
      grid.append(make("span", g.label, "cf-group"));
      for (let start = 0; start < g.items.length; start += perLine) {
        const line = g.items.slice(start, start + perLine);
        for (const impl of rows()) {
          const label = make("span", sdkLabel(impl), "cf-sdk");
          label.title = impl.name;
          grid.append(label);
          for (const s of line) {
            const node = cell(
              s.results[impl.key],
              `${scenarioName(s)} · ${impl.name.toLowerCase()}`,
              () => select(s.id, impl.key),
            );
            if (selected?.id === s.id)
              node.classList.add(
                selected.key === impl.key ? "cf-sel" : "cf-col",
              );
            grid.append(node);
          }
          const [passed, all] = counts(impl.key, g.items);
          const last = start + perLine >= g.items.length;
          const count = make("span", last ? `${passed}/${all}` : "", "cf-count");
          count.style.gridColumn = "-2";
          grid.append(count);
        }
      }
      return grid;
    });
    host.replaceChildren(...blocks);
  }

  // The same cells, one row per scenario with its name, for reading by name.
  function drawNames() {
    const host = el("conformance-names");
    const table = make("table");
    const head = make("tr");
    head.append(make("th", "scenario"));
    for (const impl of rows())
      head.append(make("th", sdkLabel(impl), "cf-col-head"));
    const thead = make("thead");
    thead.append(head);
    table.append(thead);
    const body = make("tbody");
    for (const g of groups()) {
      const tr = make("tr", null, "cf-area");
      const th = make("th", g.label);
      th.colSpan = rows().length + 1;
      tr.append(th);
      body.append(tr);
      for (const s of g.items) {
        const row = make("tr");
        if (selected?.id === s.id) row.className = "cf-row-sel";
        const name = make("td");
        const button = make("button", scenarioName(s), "cf-name");
        button.title = s.title.replace(/`/g, "");
        button.addEventListener("click", () => select(s.id, null));
        name.append(button);
        row.append(name);
        for (const impl of rows()) {
          const td = make("td", null, "cf-col-head");
          td.append(
            cell(
              s.results[impl.key],
              `${scenarioName(s)} · ${impl.name.toLowerCase()}`,
              () => select(s.id, impl.key),
            ),
          );
          row.append(td);
        }
        body.append(row);
      }
    }
    table.append(body);
    host.replaceChildren(table);
  }

  // Every Python feature, including the ones no scenario covers yet.
  function drawFeatures() {
    const table = make("table");
    const head = make("tr");
    head.append(make("th", "feature"));
    for (const impl of rows())
      head.append(make("th", sdkLabel(impl), "cf-col-head"));
    const thead = make("thead");
    thead.append(head);
    const body = make("tbody");
    let area;
    for (const f of report.features) {
      if (f.area !== area) {
        area = f.area;
        const tr = make("tr", null, "cf-area");
        const th = make("th", area.toLowerCase());
        th.colSpan = rows().length + 1;
        tr.append(th);
        body.append(tr);
      }
      const row = make("tr");
      const name = make("td");
      name.append(rich(f.name));
      row.append(name);
      for (const impl of rows()) {
        const td = make("td", null, "cf-col-head");
        td.append(cell(f.results[impl.key], impl.name.toLowerCase()));
        row.append(td);
      }
      body.append(row);
    }
    table.append(thead, body);
    el("conformance-features").replaceChildren(table);
  }

  // Which client works with which server, as pass counts.
  function drawPairs() {
    const host = el("conformance-pairs");
    const sdks = rows();
    const grid = make("div", null, "cf-pairs");
    grid.style.gridTemplateColumns = `auto repeat(${sdks.length}, minmax(0, ${narrow() ? 56 : 88}px))`;
    grid.append(make("span"));
    for (const c of sdks)
      grid.append(make("span", `${sdkLabel(c)} client`, "cf-pair-head"));
    for (const s of sdks) {
      grid.append(make("span", `${sdkLabel(s)} server`, "cf-pair-side"));
      for (const c of sdks) {
        const pair = report.pairs.find(
          (p) => p.server === s.key && p.client === c.key,
        );
        if (!pair) {
          grid.append(make("span", "·", "cf-pair"));
          continue;
        }
        const share = pair.total ? pair.passed / pair.total : 0;
        // One hue, light to dark: darker means more scenarios pass.
        const depth = Math.round(
          12 + 88 * Math.max(0, (share - 0.5) / 0.5) ** 1.5,
        );
        const node = make(
          "span",
          narrow() ? String(pair.passed) : `${pair.passed}/${pair.total}`,
          "cf-pair",
        );
        node.style.background = `color-mix(in srgb, var(--up) ${depth}%, var(--surface))`;
        node.style.color = depth > 55 ? "#fff" : "var(--bright)";
        node.title = `${s.name} server with ${c.name} client: ${pair.passed} of ${pair.total} scenarios pass`;
        grid.append(node);
      }
    }
    host.replaceChildren(grid);
  }

  function legend() {
    const host = el("conformance-legend");
    host.replaceChildren();
    for (const key of ["pass", "partial", "fail", "excluded", "unchecked"]) {
      const item = make("span");
      item.append(cell({ state: key }), STATES[key].label);
      host.append(item);
    }
  }

  function box(label, body, state, highlight) {
    const node = make("div", null, "cf-box");
    const head = make("div", null, "cf-box-head");
    if (state) head.append(cell({ state }));
    head.append(label);
    node.append(head, make("pre", body));
    if (highlight) node.classList.add("cf-box-sel");
    return node;
  }

  function describe() {
    const host = el("conformance-detail");
    host.replaceChildren();
    const s = report?.scenarios.find((x) => x.id === selected?.id);
    if (!s) {
      host.append(
        make(
          "span",
          "Select a cell to see the request, what was expected, and what each SDK returned.",
          "cf-dim",
        ),
      );
      return;
    }
    const title = make("h3");
    title.append(rich(s.title));
    const meta = make("div", null, "cf-meta");
    meta.append(
      make(
        "span",
        s.kind === "spec" ? "required by the MCP spec" : "FastMCP behavior",
        "cf-tag",
      ),
      ` · checks each ${s.role}`,
    );
    if (s.spec) {
      const link = make("a", "spec section");
      link.href = s.spec;
      meta.append(" · ", link);
    }
    const anchor = make("a", "#", "anchor");
    anchor.href = `#${SECTION}/${s.id}`;
    anchor.setAttribute("aria-label", "Link to this scenario");
    meta.append(" ", anchor);
    const boxes = make("div", null, "cf-boxes");
    if (s.call) boxes.append(box("request", s.call));
    boxes.append(box("expected", JSON.stringify(s.expect, null, 1)));
    const matching = [];
    for (const impl of rows()) {
      const c = s.results[impl.key];
      if (c.state === "pass") {
        matching.push(impl.name.toLowerCase());
        continue;
      }
      const body =
        c.observed === undefined
          ? c.reason || STATES[c.state]?.label || c.state
          : typeof c.observed === "string"
            ? c.observed
            : JSON.stringify(c.observed, null, 1);
      boxes.append(
        box(
          `${impl.name.toLowerCase()} returned`,
          body,
          c.state,
          selected.key === impl.key,
        ),
      );
    }
    if (matching.length)
      boxes.append(box("matches expected", matching.join(", "), "pass"));
    host.append(title, meta, boxes);
  }

  function freshness() {
    const status = el("conformance-freshness");
    const at = new Date(report.generated_at).toLocaleString("en-US", {
      timeZone: "America/Chicago",
      month: "short",
      day: "numeric",
      hour: "numeric",
      minute: "2-digit",
    });
    status.replaceChildren(`run ${at} CT`);
    if (report.source_commit) {
      const link = make("a", report.source_commit.slice(0, 9));
      link.href = `${REPO}/commit/${report.source_commit}`;
      status.append(" at ", link);
    }
    status.append(
      ` · ${report.scenarios.length} scenarios · ${report.reference} is the reference`,
    );
    const notice = el("conformance-notice");
    const age = (Date.now() - Date.parse(report.generated_at)) / 3600000;
    notice.replaceChildren();
    if (age > STALE_HOURS) {
      notice.append(
        `This run is ${age < 48 ? `${Math.floor(age)} hours` : `${Math.floor(age / 24)} days`} old, but it reruns daily, so the rerun is failing or not running. `,
      );
      const runs = make("a", "See the runs.");
      runs.href = RUNS_URL;
      notice.append(runs);
    }
    notice.hidden = !notice.childNodes.length;
    const checked = report.features.filter((f) => f.scenarios?.length).length;
    el("conformance-coverage").textContent =
      `${checked} of ${report.features.length} Python features have a scenario so far.`;
  }

  function draw() {
    selected = parseHash() ?? selected;
    summary();
    drawGrid();
    drawNames();
    drawPairs();
    drawFeatures();
    describe();
  }

  function valid(next) {
    const cellsOk = (results) =>
      results &&
      typeof results === "object" &&
      Object.values(results).every((c) => typeof c?.state === "string");
    return (
      next?.schema === "fastmcp-conformance/1" &&
      Number.isFinite(Date.parse(next.generated_at)) &&
      Array.isArray(next.implementations) &&
      next.implementations.every(
        (i) => typeof i.key === "string" && typeof i.name === "string",
      ) &&
      Array.isArray(next.pairs) &&
      Array.isArray(next.scenarios) &&
      next.scenarios.every((s) => typeof s.id === "string" && cellsOk(s.results)) &&
      Array.isArray(next.features)
    );
  }

  async function load() {
    try {
      const response = await fetch(DATA_URL, { cache: "no-store" });
      if (!response.ok) throw new Error("unavailable");
      const next = await response.json();
      if (!valid(next)) throw new Error("invalid");
      const previous = report;
      report = next;
      try {
        freshness();
        draw();
      } catch (error) {
        report = previous;
        throw error;
      }
    } catch {
      if (!report) {
        el("conformance-freshness").textContent =
          "Conformance results are unavailable.";
        return;
      }
      freshness();
      el("conformance-freshness").append(" · refresh failed");
    }
  }

  window.addEventListener("hashchange", () => {
    const linked = parseHash();
    if (!linked) return;
    selected = linked;
    drawGrid();
    drawNames();
    describe();
  });
  el("conformance-data").href = DATA_URL;
  el("conformance-data-inline").href = DATA_URL;
  legend();
  let pending,
    lastWidth = 0;
  new ResizeObserver(() => {
    const width = el("conformance-grid").clientWidth;
    if (width === lastWidth) return;
    lastWidth = width;
    clearTimeout(pending);
    pending = setTimeout(() => report && draw(), 100);
  }).observe(el("conformance-grid"));
  load();
  // Follow the page's Refresh button and its five-minute poll.
  el("refresh").addEventListener("click", load);
  setInterval(load, 300000);
})();
