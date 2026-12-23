// SDK conformance panel. Independent of the other panels: its own data file,
// its own failures, its own refresh. Every mark comes from conformance.json,
// which conformance/driver.py writes from a real run; nothing here is typed by
// hand. Scenarios are grouped into sections. A closed section shows one square
// per scenario and SDK; an open one lists its scenarios by name. Picking either
// shows the request, what was expected, and what each SDK returned.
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
  const open = new Set();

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

  // A redraw replaces every node, so put keyboard focus back where it was.
  function keepingFocus(draw) {
    const key = document.activeElement?.dataset?.cf;
    draw();
    if (key)
      document
        .querySelector(`#${SECTION} [data-cf="${CSS.escape(key)}"]`)
        ?.focus({ preventScroll: true });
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

  // Picking the selected scenario again closes it.
  function select(id, key) {
    const same = selected?.id === id && selected.key === key;
    selected = same ? null : { id, key };
    const path = same ? "" : `/${id}${key ? `/${key}` : ""}`;
    history.replaceState(null, "", `#${SECTION}${path}`);
    keepingFocus(drawSections);
    if (selected)
      el("conformance-detail")?.scrollIntoView({ block: "nearest" });
  }

  // One card per SDK: how many scenarios pass, and what the rest do.
  function summary() {
    const host = el("conformance-summary");
    host.replaceChildren();
    for (const impl of rows()) {
      const [passed, total] = counts(impl.key);
      const card = make("div", null, "cf-score");
      card.title = `${impl.package}, ${impl.path} in this repository`;
      const name = make("div", impl.name.toLowerCase(), "cf-score-name");
      if (impl.key === report.reference)
        name.append(make("span", "reference", "cf-tag"));
      const number = make("div", null, "cf-score-number");
      number.append(make("b", passed), ` of ${total} pass`);
      const bar = make("div", null, "cf-bar");
      const rest = [];
      for (const state of [...CHECKED, "excluded"]) {
        const n = report.scenarios.filter(
          (s) => s.results[impl.key].state === state,
        ).length;
        if (!n) continue;
        const part = make("span", null, `cf-${state}`);
        part.style.flexGrow = n;
        bar.append(part);
        if (state === "fail") rest.push(`${n} ${n === 1 ? "fails" : "fail"}`);
        if (state === "partial")
          rest.push(`${n} partly ${n === 1 ? "passes" : "pass"}`);
        if (state === "excluded") rest.push(`${n} it doesn’t have yet`);
      }
      card.append(
        name,
        number,
        bar,
        make("div", rest.join(" · ") || "everything passes", "cf-dim"),
      );
      host.append(card);
    }
    const waiting = report.implementations.filter((i) => !i.ran);
    const note = el("conformance-waiting");
    note.hidden = !waiting.length;
    if (waiting.length) {
      const names = waiting.map((i) => i.name.toLowerCase());
      const list =
        names.length === 1
          ? names[0]
          : `${names.slice(0, -1).join(", ")} and ${names.at(-1)}`;
      note.textContent = `${list} show up here once they're in this repository`;
    }
  }

  function scenarioCell(s, impl, place) {
    const node = cell(
      s.results[impl.key],
      `${scenarioName(s)} · ${impl.name.toLowerCase()}`,
      () => select(s.id, impl.key),
    );
    node.dataset.cf = `${place}/${s.id}/${impl.key}`;
    if (selected?.id === s.id)
      node.classList.add(selected.key === impl.key ? "cf-sel" : "cf-col");
    return node;
  }

  // A row of squares per SDK. On a phone a long section continues on the next
  // lines, so more scenarios make it taller, never wider.
  function strip(items, width, longest) {
    const labelWidth = narrow() ? 30 : 84;
    const countWidth = 48;
    const gap = 3;
    const perLine = narrow() ? 16 : longest;
    const size = Math.max(
      8,
      Math.min(
        20,
        Math.floor((width - labelWidth - countWidth - gap) / perLine) - gap,
      ),
    );
    const grid = make("div", null, "cf-strip");
    grid.style.setProperty("--cf-cell", `${size}px`);
    grid.style.gridTemplateColumns = `${labelWidth}px repeat(${perLine}, ${size}px) 1fr`;
    for (let start = 0; start < items.length; start += perLine) {
      const last = start + perLine >= items.length;
      for (const impl of rows()) {
        const label = make("span", sdkLabel(impl), "cf-sdk");
        label.title = impl.name;
        grid.append(label);
        for (const s of items.slice(start, start + perLine))
          grid.append(scenarioCell(s, impl, "strip"));
        const [passed, all] = counts(impl.key, items);
        const count = make("span", last ? `${passed}/${all}` : "", "cf-count");
        if (passed === all) count.classList.add("cf-count-all");
        grid.append(count);
      }
    }
    return grid;
  }

  function columnHeads() {
    const heads = make("div", null, "cf-row cf-heads");
    heads.append(make("span"));
    for (const impl of rows()) heads.append(make("span", sdkLabel(impl)));
    return heads;
  }

  function scenarioRow(s) {
    const row = make("div", null, "cf-row");
    const name = make("button", null, "cf-name");
    const isSelected = selected?.id === s.id;
    name.dataset.cf = `name/${s.id}`;
    name.setAttribute("aria-expanded", String(isSelected));
    const sentence = make("span", null, "cf-sentence");
    sentence.append(rich(s.title));
    name.append(make("b", scenarioName(s)), sentence);
    name.addEventListener("click", () =>
      select(s.id, isSelected ? selected.key : null),
    );
    row.append(name);
    for (const impl of rows()) row.append(scenarioCell(s, impl, "row"));
    if (isSelected) row.classList.add("cf-row-sel");
    return row;
  }

  function drawSections() {
    const host = el("conformance-grid");
    const gs = groups();
    // Inside a section's border and padding.
    const width = (host.clientWidth || 800) - (narrow() ? 22 : 30);
    const longest = Math.max(...gs.map((g) => g.items.length));
    const sections = gs.map((g) => {
      const card = make("div", null, "cf-section");
      const isOpen = open.has(g.key);
      const toggle = make("button", null, "cf-toggle");
      toggle.dataset.cf = `group/${g.key}`;
      toggle.setAttribute("aria-expanded", String(isOpen));
      toggle.append(
        make("b", g.label),
        make("span", isOpen ? "hide names" : `show all ${g.items.length}`),
      );
      toggle.addEventListener("click", () => {
        if (!open.delete(g.key)) open.add(g.key);
        keepingFocus(drawSections);
      });
      card.append(toggle, strip(g.items, width, longest));
      if (isOpen) {
        const list = make("div", null, "cf-list");
        list.append(columnHeads());
        for (const s of g.items) {
          list.append(scenarioRow(s));
          if (s.id === selected?.id) list.append(detail(s));
        }
        card.append(list);
      } else {
        const s = g.items.find((x) => x.id === selected?.id);
        if (s) card.append(detail(s, true));
      }
      return card;
    });
    host.replaceChildren(...sections);
    const all = el("conformance-all");
    const allOpen = gs.every((g) => open.has(g.key));
    all.textContent = allOpen ? "hide all names" : "show all names";
    all.onclick = () => {
      open.clear();
      if (!allOpen) for (const g of gs) open.add(g.key);
      drawSections();
    };
  }

  // Every Python feature, including the ones no scenario covers yet.
  function drawFeatures() {
    const sections = [];
    let area, list;
    for (const f of report.features) {
      if (f.area !== area) {
        area = f.area;
        const card = make("div", null, "cf-section");
        list = make("div", null, "cf-list");
        const heads = columnHeads();
        heads.firstChild.append(make("b", area.toLowerCase()));
        list.append(heads);
        card.append(list);
        sections.push(card);
      }
      const row = make("div", null, "cf-row");
      const name = make("div", null, "cf-feature");
      const n = f.scenarios?.length ?? 0;
      name.append(
        rich(f.name),
        make(
          "span",
          n ? `${n} ${n === 1 ? "scenario" : "scenarios"}` : "no scenario yet",
          "cf-dim",
        ),
      );
      row.append(name);
      for (const impl of rows())
        row.append(cell(f.results[impl.key], impl.name.toLowerCase()));
      list.append(row);
    }
    el("conformance-features").replaceChildren(...sections);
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

  // The recorded reason is a sentence, so it reads as one; the rest stays data.
  function returned(impl, c) {
    const { why, problem, ...rest } =
      c.observed && typeof c.observed === "object" ? c.observed : {};
    const data =
      c.observed === undefined
        ? c.reason || STATES[c.state]?.label || c.state
        : typeof c.observed === "string"
          ? c.observed
          : JSON.stringify(rest, null, 1);
    const node = box(
      `${impl.name.toLowerCase()} ${c.state === "excluded" ? "doesn’t have it yet" : "returned"}`,
      data,
      c.state,
      selected.key === impl.key,
    );
    const words = [];
    if (why) {
      const line = make("p");
      for (const part of why.split(/(https:\/\/\S+)/)) {
        if (!part.startsWith("https://")) {
          line.append(part);
          continue;
        }
        const link = make("a", part.replace(/^.*\/(\d+)$/, "#$1"));
        link.href = part;
        line.append(link);
      }
      words.push(line);
    }
    if (problem) words.push(make("p", problem, "cf-problem"));
    node.querySelector("pre").before(...words);
    return node;
  }

  // Under an open section's row the name and sentence are already on screen.
  function detail(s, titled) {
    const host = make("div", null, "cf-detail");
    host.id = "conformance-detail";
    if (titled) {
      const title = make("h3");
      title.append(rich(s.title));
      host.append(title);
    }
    const meta = make("div", null, "cf-meta");
    meta.append(
      make(
        "span",
        s.kind === "spec" ? "required by the MCP spec" : "FastMCP behavior",
        "cf-tag",
      ),
      ` checks each ${s.role}`,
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
    const asked = make("div", null, "cf-asked");
    if (s.call) asked.append(box("request", s.call));
    asked.append(box("expected", JSON.stringify(s.expect, null, 1)));
    boxes.append(asked);
    const matching = [];
    for (const impl of rows()) {
      const c = s.results[impl.key];
      if (c.state === "pass") matching.push(impl.name.toLowerCase());
      else boxes.append(returned(impl, c));
    }
    host.append(meta, boxes);
    if (matching.length) {
      const line = make("div", null, "cf-matching");
      line.append(
        cell({ state: "pass" }),
        `${matching.join(" and ")} ${matching.length === 1 ? "matches" : "match"} expected`,
      );
      host.append(line);
    }
    return host;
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
    keepingFocus(drawSections);
    drawPairs();
    drawFeatures();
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
    drawSections();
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
