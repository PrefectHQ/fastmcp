const $ = (id) => document.getElementById(id);
const DATA_URL =
  window.location.hostname !== "localhost"
    ? "https://raw.githubusercontent.com/PrefectHQ/fastmcp/status/backlog.json"
    : new URL("backlog.json", window.location.href).href;
const TRIAGE_URL =
  window.location.hostname !== "localhost"
    ? "https://raw.githubusercontent.com/PrefectHQ/fastmcp/status/triage.json"
    : new URL("triage.json", window.location.href).href;
const TZ = "America/Chicago";
const DAY = 86400000;
const labels = {
  issues_opened: "opened",
  prs_opened: "opened",
  completed: "completed",
  not_planned: "not planned",
  other_closed: "closed, no reason",
  merged: "merged",
  closed_unmerged: "closed unmerged",
};
const colors = {
  issues_opened: "--opened",
  prs_opened: "--opened",
  completed: "--completed",
  not_planned: "--not-planned",
  other_closed: "--other",
  merged: "--merged",
  closed_unmerged: "--closed-unmerged",
};
let data,
  days = 30,
  category = "issues",
  selectedDay;
const number = (n) => n.toLocaleString();
const dateLabel = (at, options = {}) =>
  new Date(at).toLocaleString("en-US", {
    timeZone: TZ,
    month: "short",
    day: "numeric",
    ...options,
  });
const dayLabel = (day) => dateLabel(`${day}T12:00:00Z`);
function node(tag, text, className) {
  const el = document.createElement(tag);
  if (text != null) el.textContent = text;
  if (className) el.className = className;
  return el;
}
// A number tile: label (with an explanation on hover), the number, and an
// optional change line colored by direction.
function tile(host, label, value, { note, tip, trend } = {}) {
  const box = node("div", null, "total"),
    name = node("span", label, "label");
  if (tip) name.title = tip;
  box.append(name, node("strong", value));
  if (note) box.append(node("small", note, trend || ""));
  host.append(box);
}
function svg(tag, attrs, text) {
  const el = document.createElementNS("http://www.w3.org/2000/svg", tag);
  for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
  if (text != null) el.textContent = text;
  return el;
}
function color(key) {
  return `var(${colors[key]})`;
}
function selectedDaily() {
  return days === "all" ? data.daily : data.daily.slice(-days);
}
function chartFrame(id, label, height = 250, marginRight = 12) {
  const host = $(id);
  host.replaceChildren();
  const width = Math.max(280, host.clientWidth);
  const graph = svg("svg", {
    viewBox: `0 0 ${width} ${height}`,
    class: "chart",
    role: "img",
    tabindex: 0,
    "aria-label": label,
  });
  host.append(graph);
  return {
    graph,
    width,
    height,
    left: 42,
    right: width - marginRight,
    top: 16,
    bottom: height - 30,
  };
}
function horizontal(graph, left, right, y, label) {
  graph.append(
    svg("line", { x1: left, x2: right, y1: y, y2: y, class: "grid" }),
    svg("text", { x: left - 8, y: y + 4, "text-anchor": "end" }, label),
  );
}
function dateTicks(graph, entries, x, bottom, width, label) {
  const count = width < 500 ? 3 : 5;
  const indices = new Set(
    Array.from({ length: count }, (_, i) =>
      Math.round((i * (entries.length - 1)) / (count - 1)),
    ),
  );
  for (const i of indices)
    graph.append(
      svg(
        "text",
        {
          x: x(entries[i], i),
          y: bottom + 23,
          "text-anchor":
            i === 0 ? "start" : i === entries.length - 1 ? "end" : "middle",
        },
        label(entries[i]),
      ),
    );
}
function interactions(graph, entries, nearest, show, choose) {
  let index = entries.length - 1;
  const pointAt = (event) => {
    const rect = graph.getBoundingClientRect();
    return nearest(
      ((event.clientX - rect.left) * graph.viewBox.baseVal.width) / rect.width,
    );
  };
  graph.addEventListener("pointermove", (event) => {
    index = pointAt(event);
    show(index);
  });
  graph.addEventListener("click", (event) => {
    if (event.detail !== 0) index = pointAt(event);
    show(index);
    if (choose) choose(index);
  });
  graph.addEventListener("focus", () => show(index));
  graph.addEventListener("keydown", (event) => {
    if (
      !["ArrowLeft", "ArrowRight", "Home", "End", "Enter", " "].includes(
        event.key,
      )
    )
      return;
    event.preventDefault();
    if (event.key === "ArrowLeft") index = Math.max(0, index - 1);
    if (event.key === "ArrowRight")
      index = Math.min(entries.length - 1, index + 1);
    if (event.key === "Home") index = 0;
    if (event.key === "End") index = entries.length - 1;
    show(index);
    if (["Enter", " "].includes(event.key) && choose) choose(index);
  });
}
function backlog() {
  const end = Date.parse(data.as_of),
    start = days === "all" ? Date.parse(data.samples[0].at) : end - days * DAY;
  let rows = data.samples.filter((row) => Date.parse(row.at) >= start);
  const before = data.samples
    .filter((row) => Date.parse(row.at) < start)
    .at(-1);
  if (before) rows = [before, ...rows];
  if (!rows.length) {
    $("backlog-chart").textContent = "No snapshots in this range.";
    return;
  }
  const { graph, left, right, top, bottom, width } = chartFrame(
    "backlog-chart",
    "Open issues and pull requests over time. Use left and right arrow keys to inspect snapshots.",
    270,
    64,
  );
  const max = Math.max(
    10,
    ...rows.flatMap((row) => [row.issues.open, row.prs.open]),
    ...Object.values(data.goals || {}).map(({ goal }) => goal),
  );
  const step =
    [5, 10, 25, 50, 100, 250, 500].find((size) => max / size <= 4) || 1000;
  const ceiling = Math.ceil(max / step) * step;
  const x = (row) =>
    left +
    ((Math.max(start, Date.parse(row.at)) - start) / (end - start || DAY)) *
      (right - left);
  const y = (value) => bottom - (value / ceiling) * (bottom - top);
  for (let value = 0; value <= ceiling; value += step)
    horizontal(graph, left, right, y(value), value);
  for (const [key, stroke] of [
    ["issues", "var(--issue)"],
    ["prs", "var(--pr)"],
  ]) {
    const goal = data.goals?.[key]?.goal;
    if (goal == null) continue;
    const at = y(goal);
    graph.append(
      svg("line", {
        x1: left,
        x2: right,
        y1: at,
        y2: at,
        class: "goal",
        stroke,
      }),
    );
  }
  for (const [key, stroke] of [
    ["issues", "var(--issue)"],
    ["prs", "var(--pr)"],
  ]) {
    const historical = rows.filter((row) => row.source !== "live");
    const recorded = rows.filter((row) => row.source === "live");
    if (historical.length && recorded.length) historical.push(recorded[0]);
    for (const [segment, dashed] of [
      [historical, true],
      [recorded, false],
    ]) {
      if (!segment.length) continue;
      graph.append(
        svg("path", {
          d: segment
            .map((row, i) => `${i ? "L" : "M"}${x(row)},${y(row[key].open)}`)
            .join(" "),
          class: "series",
          stroke,
          "stroke-dasharray": dashed ? "5 5" : "none",
        }),
      );
      const last = segment.at(-1);
      graph.append(
        svg("circle", {
          cx: x(last),
          cy: y(last[key].open),
          r: 3,
          fill: stroke,
        }),
      );
    }
  }
  // each line is named where it ends, nudged apart when the two are close
  const ends = [
    ["issues", y(rows.at(-1).issues.open), "var(--issue)"],
    ["PRs", y(rows.at(-1).prs.open), "var(--pr)"],
  ].sort((a, b) => a[1] - b[1]);
  const nudge = Math.max(0, 16 - (ends[1][1] - ends[0][1])) / 2;
  ends.forEach(([name, at, fill], i) =>
    graph.append(
      svg(
        "text",
        {
          x: right + 10,
          y: at + 4 + (i ? nudge : -nudge),
          class: "series-label",
          style: `fill: ${fill}`,
        },
        name,
      ),
    ),
  );
  const tickCount = width < 500 ? 3 : 5;
  const ticks = Array.from({ length: tickCount }, (_, i) => ({
    at: new Date(start + ((end - start) * i) / (tickCount - 1)).toISOString(),
  }));
  dateTicks(graph, ticks, x, bottom, width, (row) => dateLabel(row.at));
  const cursor = svg("line", {
    y1: top,
    y2: bottom,
    x1: right,
    x2: right,
    class: "cursor",
    visibility: "hidden",
  });
  graph.append(cursor);
  const show = (index) => {
    const row = rows[index];
    cursor.setAttribute("x1", x(row));
    cursor.setAttribute("x2", x(row));
    cursor.setAttribute("visibility", "visible");
    $("backlog-readout").textContent = `${dateLabel(row.at, {
      year: "numeric",
      hour: "numeric",
      minute: "2-digit",
    })} CT · ${number(row.issues.open)} issues · ${number(
      row.prs.open,
    )} PRs${row.prs.draft != null ? ` (${row.prs.draft} draft)` : ""}${
      row.source === "live" ? "" : " · rebuilt"
    }`;
  };
  interactions(
    graph,
    rows,
    (pos) =>
      rows.reduce(
        (best, row, i) =>
          Math.abs(x(row) - pos) < Math.abs(x(rows[best]) - pos) ? i : best,
        0,
      ),
    show,
  );
  show(rows.length - 1);
  const latest = data.samples.at(-1),
    first = rows[0];
  const span = days === "all" ? "since the first record" : `in ${days}d`;
  $("totals").replaceChildren();
  for (const [key, label] of [
    ["issues", "open issues"],
    ["prs", "open PRs"],
  ]) {
    const delta = latest[key].open - first[key].open;
    const goal = data.goals?.[key]?.goal;
    tile($("totals"), label, number(latest[key].open), {
      note: `${delta > 0 ? "↑" : delta < 0 ? "↓" : ""}${number(Math.abs(delta))} ${span}${goal == null ? "" : ` · goal ${number(goal)}`}`,
      // Fewer open items is the good direction.
      trend: delta < 0 ? "up" : delta > 0 ? "down" : "",
      tip: key === "prs" ? "Includes draft PRs." : undefined,
    });
  }
  $("backlog-legend").replaceChildren();
  if (data.goals) {
    const item = node("span");
    item.append(node("span", null, "key line goal"), "goal");
    item.title =
      "How many open issues and PRs are okay with the SDKs this repository has today. It goes up when an SDK is added.";
    $("backlog-legend").append(item);
  }
  if (rows.some((row) => row.source !== "live")) {
    const item = node("span");
    item.append(node("span", null, "key line"), "rebuilt from history");
    item.title =
      "Recording began October 16, 2026. Earlier counts are rebuilt from when each item was opened and last closed.";
    $("backlog-legend").append(item);
  }
}
function recent() {
  $("recent").replaceChildren();
  for (const [row, label] of [
    [data.daily.at(-2), "yesterday"],
    [data.daily.at(-1), "today so far"],
  ]) {
    const box = node("article", null, "day-summary"),
      closed = row.completed + row.not_planned + row.other_closed;
    box.append(node("h3", `${label} · ${dayLabel(row.day)}`));
    for (const [text, kind] of [
      [
        `${row.issues_opened} issues opened, ${closed} closed`,
        "issues",
      ],
      [
        `${row.prs_opened} PRs opened, ${row.merged} merged, ${row.closed_unmerged} closed unmerged`,
        "prs",
      ],
    ]) {
      const line = node("p"),
        button = node("button", text);
      button.addEventListener("click", () => {
        category = kind;
        setCategory();
        activity();
        detail(row.day, true);
        $("activity-detail").scrollIntoView({
          behavior: "smooth",
          block: "center",
        });
      });
      line.append(button);
      box.append(line);
    }
    $("recent").append(box);
  }
}
function activity() {
  const rows = selectedDaily(),
    opened = `${category}_opened`,
    outcomes =
      category === "issues"
        ? ["completed", "not_planned", "other_closed"]
        : ["merged", "closed_unmerged"];
  const keys = [opened, ...outcomes];
  $("activity-legend").replaceChildren();
  for (const key of keys) {
    const item = node("span"),
      chip = node("span", null, "key");
    chip.style.background = color(key);
    item.append(
      chip,
      `${labels[key]} ${number(rows.reduce((sum, row) => sum + row[key], 0))}`,
    );
    $("activity-legend").append(item);
  }
  const { graph, left, right, top, bottom, width } = chartFrame(
    "activity-chart",
    `Daily ${
      category === "issues" ? "issue" : "pull request"
    } openings and closure outcomes. Use arrow keys then Enter to inspect a day.`,
    270,
  );
  const max = Math.max(
    5,
    ...rows.map((row) =>
      Math.max(
        row[opened],
        outcomes.reduce((sum, key) => sum + row[key], 0),
      ),
    ),
  );
  const limit = Math.ceil(max / 5) * 5,
    middle = (top + bottom) / 2,
    scale = (bottom - top) / 2 / limit;
  for (const value of [-limit, -limit / 2, 0, limit / 2, limit])
    horizontal(
      graph,
      left,
      right,
      middle - value * scale,
      Math.round(Math.abs(value)),
    );
  const step = (right - left) / rows.length,
    barWidth = Math.max(1, Math.min(24, step * 0.68));
  const x = (_, index) => left + (index + 0.5) * step;
  rows.forEach((row, index) => {
    const group = svg("g", {}, null);
    group.append(
      svg("rect", {
        x: x(row, index) - barWidth / 2,
        y: middle - row[opened] * scale,
        width: barWidth,
        height: row[opened] * scale,
        fill: color(opened),
      }),
    );
    let offset = middle;
    for (const key of outcomes) {
      const height = row[key] * scale;
      group.append(
        svg("rect", {
          x: x(row, index) - barWidth / 2,
          y: offset,
          width: barWidth,
          height,
          fill: color(key),
        }),
      );
      offset += height;
    }
    graph.append(group);
  });
  dateTicks(graph, rows, x, bottom, width, (row) => dayLabel(row.day));
  const cursor = svg("rect", {
    x: left,
    y: top,
    width: Math.max(step, 2),
    height: bottom - top,
    fill: "var(--text)",
    opacity: 0.07,
    visibility: "hidden",
  });
  graph.append(cursor);
  const show = (index) => {
    const row = rows[index];
    cursor.setAttribute("x", left + index * step);
    cursor.setAttribute("visibility", "visible");
    $("activity-readout").textContent = `${dayLabel(row.day)} · ${keys
      .map((key) => `${row[key]} ${labels[key]}`)
      .join(" · ")} · tap for items`;
  };
  interactions(
    graph,
    rows,
    (pos) =>
      Math.max(0, Math.min(rows.length - 1, Math.floor((pos - left) / step))),
    show,
    (index) => detail(rows[index].day, true),
  );
  show(rows.length - 1);
  detail(selectedDay || rows.at(-1).day, false);
}
function detail(day, open) {
  selectedDay = day;
  $("detail-title").textContent = `${dayLabel(day)} · ${
    category === "issues" ? "issues" : "pull requests"
  } opened or closed`;
  if (open) $("activity-detail").open = true;
  const rows = data.events.filter(
    (item) => item.day === day && item.kind === category,
  );
  $("detail-items").replaceChildren();
  if (!rows.length) {
    $("detail-items").append(
      node(
        "p",
        day < data.daily.at(-31).day
          ? "Items are kept for the last 30 days."
          : "Nothing opened or closed this day.",
        "caption",
      ),
    );
    return;
  }
  for (const item of rows) {
    const row = node("div", null, "work-row"),
      link = node("a", `#${item.number}`);
    link.href = `https://github.com/PrefectHQ/fastmcp/${
      item.kind === "prs" ? "pull" : "issues"
    }/${item.number}`;
    row.append(
      link,
      node("span", item.title),
      node("span", labels[item.event], "state"),
    );
    $("detail-items").append(row);
  }
}
function setCategory() {
  document
    .querySelectorAll("[data-kind]")
    .forEach((button) =>
      button.setAttribute("aria-pressed", button.dataset.kind === category),
    );
}
function render() {
  backlog();
  recent();
  activity();
  const stale = Date.now() - Date.parse(data.as_of) > 2 * 60 * 60 * 1000;
  $("freshness").textContent = `updated ${dateLabel(data.as_of, {
    hour: "numeric",
    minute: "2-digit",
  })} CT${stale ? " · overdue" : ""}`;
  $("notice").hidden = !stale;
  $("notice").textContent =
    "The last snapshot is over two hours old, so counts may be behind GitHub.";
}
let refreshGeneration = 0;
async function refreshTriage(generation) {
  $("triage-data").href = TRIAGE_URL;
  try {
    const response = await fetch(TRIAGE_URL, { cache: "no-store" });
    if (!response.ok) throw new Error("Triage unavailable");
    const report = await response.json();
    if (generation !== refreshGeneration) return;
    if (
      report.schema !== "fastmcp-public-triage/1" ||
      !Array.isArray(report.review_leads) ||
      !Number.isFinite(Date.parse(report.collection_started_at))
    )
      throw new Error("Invalid triage data");
    const stale =
      Date.now() - Date.parse(report.collection_started_at) >
      2 * 60 * 60 * 1000;
    $("triage-freshness").textContent = `collected ${dateLabel(
      report.collection_started_at,
      { hour: "numeric", minute: "2-digit" },
    )} CT${stale ? " · overdue" : ""}`;
    $("triage-freshness").title =
      "The oldest open contributor PRs that are not drafts. A reading list, not a merge recommendation.";
    const ages = node("table"),
      header = node("tr");
    for (const label of ["open, by age", "under 7d", "7–29d", "30–89d", "90d+"])
      header.append(node("th", label));
    ages.append(header);
    for (const [kind, label] of [
      ["issues", "issues"],
      ["prs", "PRs"],
    ]) {
      const row = node("tr");
      row.append(node("th", label));
      for (const key of ["lt_7d", "7_30d", "30_90d", "gte_90d"])
        row.append(node("td", number(report.open_age_buckets[kind][key])));
      ages.append(row);
    }
    $("triage-ages").replaceChildren(ages);
    $("triage-leads").replaceChildren();
    for (const lead of report.review_leads) {
      const row = node("article", null, "work-row");
      const link = node("a", `#${lead.number}`);
      link.href = `https://github.com/PrefectHQ/fastmcp/pull/${lead.number}`;
      const description = node("div");
      description.append(node("p", lead.title));
      const facts = [];
      if (lead.activity.status === "collected") {
        const last = lead.activity.last_maintainer_account_activity_at;
        facts.push(
          last ? `last maintainer reply ${dateLabel(last)}` : "no maintainer reply",
        );
        if (lead.activity.triage_app_review_seen)
          facts.push(
            lead.activity.triage_app_review_on_snapshot_revision
              ? "triage review is on the current commit"
              : "triage review is on an older commit",
          );
      } else facts.push("discussion not read");
      for (const gap of lead.collection_diagnostics || [])
        facts.push(
          `couldn't read ${gap.stage.replaceAll("_", " ")}${
            gap.http_status ? ` (HTTP ${gap.http_status})` : ""
          }`,
        );
      description.append(node("small", facts.join(" · ")));
      row.append(
        link,
        description,
        node("span", `${lead.age_days} days`, "state"),
      );
      $("triage-leads").append(row);
    }
    if (!report.review_leads.length)
      $("triage-leads").append(node("p", "No PRs on the list.", "status-line"));
  } catch {
    if (generation !== refreshGeneration) return;
    $("triage-freshness").textContent = "unavailable";
    $("triage-ages").replaceChildren();
    $("triage-leads").replaceChildren();
  }
}
async function refreshBacklog(generation) {
  try {
    const response = await fetch(DATA_URL, { cache: "no-store" });
    if (!response.ok) throw new Error("Data unavailable");
    const next = await response.json();
    if (generation !== refreshGeneration) return;
    if (
      next.schema !== "fastmcp-backlog/1" ||
      !next.samples?.length ||
      !next.daily?.length ||
      !Array.isArray(next.events) ||
      !Number.isFinite(Date.parse(next.as_of))
    )
      throw new Error("Invalid data");
    data = next;
    render();
  } catch {
    if (generation !== refreshGeneration) return;
    $("notice").hidden = false;
    $("notice").textContent = data
      ? "Refresh failed, so this is the last data that loaded."
      : "Backlog data is unavailable. Refresh to try again.";
  }
}
async function refresh() {
  const generation = ++refreshGeneration;
  $("refresh").disabled = true;
  try {
    await Promise.all([refreshTriage(generation), refreshBacklog(generation)]);
  } finally {
    if (generation === refreshGeneration) $("refresh").disabled = false;
  }
}
document.querySelectorAll("[data-days]").forEach((button) =>
  button.addEventListener("click", () => {
    days = button.dataset.days === "all" ? "all" : Number(button.dataset.days);
    document
      .querySelectorAll("[data-days]")
      .forEach((item) => item.setAttribute("aria-pressed", item === button));
    if (data) {
      backlog();
      activity();
    }
  }),
);
document.querySelectorAll("[data-kind]").forEach((button) =>
  button.addEventListener("click", () => {
    category = button.dataset.kind;
    setCategory();
    if (data) activity();
  }),
);
try {
  document.documentElement.dataset.theme =
    localStorage.getItem("maintenance-theme") ||
    (matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light");
} catch {}
$("theme").addEventListener("click", () => {
  const theme =
    document.documentElement.dataset.theme === "dark" ? "light" : "dark";
  document.documentElement.dataset.theme = theme;
  try {
    localStorage.setItem("maintenance-theme", theme);
  } catch {}
});
$("refresh").addEventListener("click", refresh);
$("data-link").href = DATA_URL;
$("export").addEventListener("click", () => {
  if (!data) return;
  const csv =
    "timestamp,source,open_issues,open_prs,draft_prs\n" +
    data.samples
      .map((row) =>
        [
          row.at,
          row.source,
          row.issues.open,
          row.prs.open,
          row.prs.draft ?? "",
        ].join(","),
      )
      .join("\n");
  const url = URL.createObjectURL(new Blob([csv], { type: "text/csv" }));
  const a = node("a");
  a.href = url;
  a.download = "fastmcp-backlog.csv";
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
});
let resize;
new ResizeObserver(() => {
  clearTimeout(resize);
  resize = setTimeout(() => {
    if (data) {
      backlog();
      activity();
    }
  }, 100);
}).observe($("backlog-chart"));
refresh();
setInterval(refresh, 300000);
