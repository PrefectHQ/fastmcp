// SDK conformance table. Independent of the other panels: its own data file,
// its own failures, its own refresh. Every mark comes from conformance.json,
// which conformance/driver.py writes from a real run; nothing here is typed by
// hand. Columns are the implementations that ran, so a new SDK gets a column
// as soon as the driver runs it.
(() => {
  const el = (id) => document.getElementById(id);
  const DATA_URL =
    window.location.origin === "https://prefecthq.github.io"
      ? "https://raw.githubusercontent.com/PrefectHQ/fastmcp/status/conformance.json"
      : new URL("conformance.json", window.location.href).href;
  const REPO = "https://github.com/PrefectHQ/fastmcp";
  const RUNS_URL = `${REPO}/actions/workflows/conformance.yml`;
  // Rebuilt on every relevant push and daily.
  const STALE_HOURS = 36;
  // #sdk-conformance/tool-unknown links to one scenario.
  const SECTION = "sdk-conformance";
  const STATES = {
    pass: { short: "✓", label: "pass", token: "--up", meaning: "every scenario passed" },
    partial: { short: "◐", label: "partial", token: "--not-planned", meaning: "some scenarios passed" },
    fail: { short: "✗", label: "fail", token: "--down", meaning: "no scenario passed" },
    excluded: { short: "⊘", label: "left out", token: "--dim", meaning: "left out on purpose" },
    unchecked: { short: "—", label: "—", token: "--dim", meaning: "no scenario covers this yet" },
    unavailable: { short: "·", label: "·", token: "--dim", meaning: "not run" },
  };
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
  const columns = () => report.implementations.filter((i) => i.ran);
  // Column headers shrink to the usual file extension on narrow screens.
  const SHORT = { python: "py", typescript: "ts", rust: "rs" };
  function colHead(impl, tag = "th") {
    const th = make(tag, null, "cf-col");
    th.title = impl.name;
    th.append(
      make("span", impl.name.toLowerCase(), "cf-long"),
      make("span", SHORT[impl.key] ?? impl.key, "cf-short"),
    );
    return th;
  }
  const scenarioHash = (id) => `#${SECTION}/${id}`;
  const linkedScenario = () => {
    const raw = window.location.hash.slice(1);
    let h = raw;
    try {
      h = decodeURIComponent(raw);
    } catch {}
    return h.startsWith(`${SECTION}/`) ? h.slice(SECTION.length + 1) : null;
  };

  function markCell(cell, onSelect) {
    const state = STATES[cell.state] ?? STATES.unavailable;
    const td = make("td", null, `cf-mark cf-${cell.state}`);
    let text = state.label;
    if (cell.roles)
      text = Object.entries(cell.roles)
        .filter(([, s]) => s !== "pass")
        .map(([role, s]) => `${STATES[s].label} ${role}`)
        .join(", ");
    td.title = cell.reason || state.meaning;
    // Narrow screens show the symbol so every SDK's column fits.
    const content = [make("span", text, "cf-long"), make("span", state.short, "cf-short")];
    if (onSelect && cell.observed !== undefined) {
      const button = make("button");
      button.append(...content);
      button.setAttribute("aria-label", `${text}: show what was returned`);
      button.addEventListener("click", onSelect);
      td.append(button);
    } else td.append(...content);
    return td;
  }

  function tiles() {
    const host = el("conformance-totals");
    host.replaceChildren();
    for (const impl of columns()) {
      const mine = report.scenarios.map((s) => s.results[impl.key]);
      const checked = mine.filter((c) => ["pass", "partial", "fail"].includes(c.state));
      const passed = checked.filter((c) => c.state === "pass").length;
      const tile = make("div", null, "total");
      const reference = impl.key === report.reference;
      const label = make(
        "span",
        `${impl.name.toLowerCase()}${reference ? " · reference" : ""}`,
        "label",
      );
      label.title = `${impl.package}, ${impl.path} in this repository`;
      const failing = checked.length - passed;
      tile.append(
        label,
        make("strong", `${passed}/${checked.length}`),
        make("small", failing ? `${failing} scenario${failing === 1 ? "" : "s"} fail` : "every scenario passes"),
      );
      host.append(tile);
    }
  }

  function header(first, extra = []) {
    const tr = make("tr");
    tr.append(make("th", first), ...extra.map((t) => make("th", t, `cf-${t}`)));
    for (const impl of columns()) tr.append(colHead(impl));
    const thead = make("thead");
    thead.append(tr);
    return thead;
  }

  function scenarioTable() {
    const table = make("table");
    table.append(header("scenario", ["kind"]));
    const body = make("tbody");
    let group = null;
    for (const scenario of report.scenarios) {
      // Basics first, then errors and edge cases.
      if (scenario.group && scenario.group !== group) {
        group = scenario.group;
        const row = make("tr", null, "cf-area");
        const th = make("th", (report.groups?.[group] ?? group).toLowerCase());
        th.colSpan = columns().length + 2;
        row.append(th);
        body.append(row);
      }
      const tr = make("tr");
      tr.id = `${SECTION}-${scenario.id}`;
      if (selected === scenario.id) tr.className = "cf-selected";
      const name = make("td", null, "cf-name");
      const title = rich(scenario.title);
      if (scenario.spec) {
        const link = make("a");
        link.href = scenario.spec;
        link.append(title);
        name.append(link);
      } else name.append(title);
      const anchor = make("a", "#", "anchor");
      anchor.href = scenarioHash(scenario.id);
      anchor.setAttribute("aria-label", "Link to this scenario");
      name.append(anchor);
      const kind = make("td", scenario.kind, "cf-kind");
      kind.title =
        scenario.kind === "spec"
          ? "The MCP specification requires this"
          : "FastMCP's own behavior, with Python as the reference";
      tr.append(name, kind);
      for (const impl of columns())
        tr.append(
          markCell(scenario.results[impl.key], () => select(scenario.id, true)),
        );
      body.append(tr);
    }
    table.append(body);
    el("conformance-scenarios").replaceChildren(table);
  }

  function featureTable() {
    const table = make("table");
    table.append(header("feature"));
    const body = make("tbody");
    let area = null;
    let checked = 0;
    for (const feature of report.features) {
      if (feature.area !== area) {
        area = feature.area;
        const tr = make("tr", null, "cf-area");
        const th = make("th", area.toLowerCase());
        th.colSpan = columns().length + 1;
        tr.append(th);
        body.append(tr);
      }
      if (feature.scenarios.length) checked++;
      const tr = make("tr");
      const name = make("td", null, "cf-name");
      name.append(rich(feature.name));
      tr.append(name);
      for (const impl of columns()) tr.append(markCell(feature.results[impl.key]));
      body.append(tr);
    }
    table.append(body);
    el("conformance-features").replaceChildren(table);
    el("conformance-features-title").textContent =
      `every python feature (${checked} of ${report.features.length} checked so far)`;
  }

  function pairTable() {
    const cols = columns();
    const table = make("table");
    const head = make("tr");
    head.append(make("th", "server \\ client"));
    for (const impl of cols) head.append(colHead(impl));
    const thead = make("thead");
    thead.append(head);
    table.append(thead);
    const body = make("tbody");
    for (const server of cols) {
      const tr = make("tr");
      tr.append(make("td", server.name.toLowerCase(), "cf-name"));
      for (const client of cols) {
        const pair = report.pairs.find(
          (p) => p.server === server.key && p.client === client.key,
        );
        const td = make("td", pair ? `${pair.passed}/${pair.total}` : "·", "cf-mark");
        if (pair)
          td.className += pair.passed === pair.total ? " cf-pass" : " cf-partial";
        tr.append(td);
      }
      body.append(tr);
    }
    table.append(body);
    el("conformance-pairs").replaceChildren(table);
  }

  function legend() {
    const host = el("conformance-legend");
    host.replaceChildren();
    for (const key of ["pass", "partial", "fail", "excluded", "unchecked"]) {
      const span = make("span");
      const mark = make("b", null, `cf-${key}`);
      mark.append(
        make("span", STATES[key].label, "cf-long"),
        make("span", STATES[key].short, "cf-short"),
      );
      span.append(mark, ` ${STATES[key].meaning}`);
      host.append(span);
    }
  }

  function coming() {
    const waiting = report.implementations.filter((i) => !i.ran);
    const host = el("conformance-coming");
    if (!waiting.length) {
      host.hidden = true;
      return;
    }
    const names = waiting.map((i) => i.name.toLowerCase());
    const list =
      names.length === 1
        ? names[0]
        : `${names.slice(0, -1).join(", ")} and ${names.at(-1)}`;
    host.textContent = `${list} get a column here once their code is in this repository and the driver runs it.`;
    host.hidden = false;
  }

  function describe() {
    const host = el("conformance-readout");
    host.replaceChildren();
    const scenario = report?.scenarios.find((s) => s.id === selected);
    if (!scenario) {
      host.textContent =
        "Select a fail to see what that SDK returned. Server scenarios use the python client, client scenarios the python server.";
      return;
    }
    const head = make("span", null, "release-readout");
    head.append(rich(scenario.title));
    const anchor = make("a", "#", "anchor");
    anchor.href = scenarioHash(scenario.id);
    anchor.setAttribute("aria-label", "Link to this scenario");
    head.append(anchor);
    host.append(head, `expected ${JSON.stringify(scenario.expect)}`);
    for (const impl of columns()) {
      const cell = scenario.results[impl.key];
      if (cell.observed === undefined) continue;
      const line = make("span", null, "release-readout");
      const shown =
        typeof cell.observed === "string" ? cell.observed : JSON.stringify(cell.observed);
      line.textContent = `${impl.name.toLowerCase()} returned ${shown}`;
      host.append(line);
    }
  }

  function select(id, updateHash) {
    selected = id;
    if (updateHash && id) history.replaceState(null, "", scenarioHash(id));
    scenarioTable();
    describe();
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
    status.append(` · ${report.scenarios.length} scenarios · `);
    const results = make("a", "full results");
    results.href = `${REPO}/blob/main/conformance/README.md`;
    status.append(results);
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
  }

  function draw() {
    const linked = linkedScenario();
    if (linked && report.scenarios.some((s) => s.id === linked)) selected = linked;
    tiles();
    scenarioTable();
    featureTable();
    pairTable();
    coming();
    describe();
  }

  function valid(next) {
    const cellsOk = (results) =>
      results && typeof results === "object" &&
      Object.values(results).every((c) => typeof c?.state === "string");
    return (
      next?.schema === "fastmcp-conformance/1" &&
      Number.isFinite(Date.parse(next.generated_at)) &&
      Array.isArray(next.implementations) &&
      next.implementations.every((i) => typeof i.key === "string" && typeof i.name === "string") &&
      Array.isArray(next.pairs) &&
      Array.isArray(next.scenarios) &&
      next.scenarios.every((s) => typeof s.id === "string" && cellsOk(s.results)) &&
      Array.isArray(next.features) &&
      next.features.every((f) => typeof f.name === "string" && cellsOk(f.results))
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
        el("conformance-freshness").textContent = "Conformance results are unavailable.";
        return;
      }
      freshness();
      el("conformance-freshness").append(" · refresh failed");
    }
  }

  window.addEventListener("hashchange", () => {
    const id = linkedScenario();
    if (report && id && report.scenarios.some((s) => s.id === id)) select(id, false);
  });
  el("conformance-data").href = DATA_URL;
  legend();
  load();
  // Follow the page's Refresh button and its five-minute poll.
  el("refresh").addEventListener("click", load);
  setInterval(load, 300000);
})();
