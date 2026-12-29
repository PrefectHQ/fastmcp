import { listen, loadFeed } from "../feed.js";
import { state } from "../data.js";
import { items } from "../signals.js";
import { PLAN, ROUTINES, pathBetween, readPlan } from "../plan.js";
import { byLevel, depths, levels, stations, stepId, streams } from "./workflow.js";

const get = (id) => document.getElementById(id);
const picker = get("run");
const board = get("board");
const canvas = get("belts");
const overview = get("overview");
const levelsView = get("levels-view");
const streamPicker = get("stream");
const mapBoard = get("map-board");
const mapCanvas = get("map-belts");
const previous = get("previous");
const next = get("next");
const levelButtons = [];
let runs = []; // items the plan has taken, newest first (readItems)
let wanted = null; // the item in the address, which may load after the page does
let run = null;
let stream = null;
let view = "map";
let level = 0;
let route = new Map();
let connections = [];
const mapNodes = new Map();

function element(tag, className, text = "") {
  const node = document.createElement(tag);
  node.className = className;
  node.textContent = text;
  return node;
}

function button(className, text, action) {
  const node = element("button", className, text);
  node.type = "button";
  node.addEventListener("click", action);
  return node;
}

document.documentElement.style.setProperty("--levels", levels.length);

const words = (value) => String(value || "").replaceAll("_", " ");
const ago = (at) => {
  const minutes = Math.max(0, Math.round((Date.now() - at) / 6e4));
  return minutes < 60 ? `${minutes}m ago` : minutes < 2880 ? `${Math.round(minutes / 60)}h ago` : `${Math.round(minutes / 1440)}d ago`;
};

// The items the plan has taken, from its run records and stage events. An item's
// path runs to the step its stage event names; nothing past that is on record.
function readItems() {
  const seen = new Map();
  for (const r of [...state.runs.values()].filter((r) => r.flow === PLAN.flow).sort((a, b) => Date.parse(a.at) - Date.parse(b.at)))
    for (const id of r.numbers ?? []) seen.set(id, { id, result: r.state, at: Date.parse(r.at), began: Date.parse(r.startedAt ?? r.createdAt ?? r.at) });
  for (const e of state.events) {
    const item = e.kind === "stage" && (seen.get(e.num) ?? { id: e.num, at: e.at, began: 0 });
    if (item && PLAN.nodes.some((n) => n.id === e.stage) && e.at >= item.began) seen.set(e.num, { ...item, stage: e.stage, result: words(e.outcome || e.destination) || "decided", at: Math.max(item.at, e.at), to: words(e.destination) });
  }
  return [...seen.values()].sort((a, b) => b.at - a.at).map((item) => {
    const start = item.stage && PLAN.starts.find((n) => pathBetween(n.id, item.stage).length);
    const steps = start ? pathBetween(start.id, item.stage) : [];
    return {
      ...item,
      title: state.open.get(item.id)?.title ?? "",
      path: ["git", "intake", ...steps.map(stepId)].map((id) => [id, null]),
      detail: item.stage ? `Decided here: ${item.result}${item.to ? `, then ${item.to}` : ""}.` : `Its run is ${item.result}; which step decides it isn't known until the plan says so.`,
    };
  });
}

function fillPicker() {
  picker.replaceChildren(new Option("Full workflow", ""), ...runs.map((item) => new Option(`#${item.id} · ${item.result}`, String(item.id))));
  picker.closest(".run-picker").hidden = !runs.length;
}

for (const id of Object.keys(streams)) {
  const option = element("option", "", stations[id].name);
  option.value = id;
  streamPicker.append(option);
}

levels.forEach((name, index) => {
  const control = button("level-step", String(index), () => goTo(index));
  control.setAttribute("aria-label", `Level ${index}, ${name}`);
  control.title = name;
  get("levels").append(control);
  levelButtons.push(control);
});

function terminalLevel(item) {
  return item ? depths.get(item.path.at(-1)[0]) : 0;
}

function readLocation() {
  const [id, position, streamLevel] = location.hash.slice(1).split("/");
  wanted = /^\d+$/.test(id) ? id : null;
  run = runs.find((item) => String(item.id) === id) ?? null;
  stream = id === "stream" && Object.hasOwn(streams, position) ? position : null;
  const rawLevel = stream ? streamLevel : position;
  const index = rawLevel === undefined || rawLevel === "" ? NaN : Number(rawLevel);
  const hasLevel = Number.isInteger(index) && index >= 0 && index < levels.length;
  level = hasLevel ? index : terminalLevel(run);
  view = hasLevel || (run && position === undefined) ? "levels" : "map";
  render();
}

function address() {
  const scope = run?.id ?? (stream ? `stream/${stream}` : "workflow");
  if (view === "levels") return `#${scope}/${level}`;
  if (run) return `#${scope}/map`;
  return stream ? `#${scope}` : "#map";
}

function showView(nextView) {
  if (nextView === view) return;
  view = nextView;
  history.pushState(null, "", address());
  render();
  window.scrollTo(0, 0);
}

function goTo(index) {
  if (index === level || index < 0 || index >= levels.length) return;
  level = index;
  history.replaceState(null, "", address());
  render();
}

picker.addEventListener("change", () => {
  run = runs.find((item) => String(item.id) === picker.value) ?? null;
  wanted = run && picker.value;
  level = terminalLevel(run);
  stream = null;
  history.pushState(null, "", address());
  render();
});
streamPicker.addEventListener("change", () => selectStream(streamPicker.value || null));

function selectStream(id) {
  stream = id;
  run = wanted = null;
  level = id ? depths.get(id) : 0;
  history.pushState(null, "", address());
  render();
}

overview.addEventListener("click", () => showView("map"));
levelsView.addEventListener("click", () => showView("levels"));

previous.addEventListener("click", () => goTo(level - 1));
next.addEventListener("click", () => goTo(level + 1));
window.addEventListener("keydown", (event) => {
  if (view !== "levels" || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey || event.target.closest("select, input, textarea, [contenteditable]")) return;
  if (event.key !== "ArrowLeft" && event.key !== "ArrowRight") return;
  event.preventDefault();
  goTo(level + (event.key === "ArrowRight" ? 1 : -1));
});
window.addEventListener("hashchange", readLocation);

function machineIcon(station) {
  const icon = element("span", "machine-icon", station.symbol);
  icon.setAttribute("aria-hidden", "true");
  if (station.mark) {
    const image = element("img", "");
    image.alt = "";
    image.src = `./marks/${station.mark}`;
    icon.append(image);
  }
  return icon;
}

function makeStation(id) {
  const station = stations[id];
  const node = element("article", "station");
  const note = route.get(id);
  const isTerminal = run?.path.at(-1)[0] === id;
  const reached = route.has(id);
  node.dataset.stationTone = station.tone ?? "quiet";
  node.dataset.state = route.size && !reached ? "unreached" : "reached";
  if (reached) node.classList.add("identity");
  node.dataset.shape = station.shape ?? "";

  const heading = element("div", "machine-header");
  const name = element("div", "");
  const kind = run ? `${station.kind} · ${note ? "Reached" : "Not reached"}` : station.kind;
  name.append(element("span", "machine-kind", kind), element("h3", "machine-title", station.name));
  heading.append(machineIcon(station), name);
  node.append(heading, element("p", "machine-detail", note ?? station.detail));

  if (isTerminal) {
    const outcome = element("div", "outcome");
    outcome.append(element("p", "", run.detail));
    const link = element("a", "", `Open #${run.id} on GitHub`);
    link.href = `https://github.com/PrefectHQ/fastmcp/issues/${run.id}`;
    outcome.append(link);
    node.append(outcome);
  }
  return node;
}

function inLanes(ids, nodes, className) {
  const lanes = new Map();
  for (const id of ids) {
    const key = stations[id].lane;
    if (!key) continue;
    if (!lanes.has(key)) lanes.set(key, element("div", className));
    lanes.get(key).append(nodes.get(id));
  }
  if (!lanes.size) return [...nodes.values()];
  return ids.flatMap((id) => {
    const key = stations[id].lane;
    if (!key) return [nodes.get(id)];
    const lane = lanes.get(key);
    if (lane.firstChild !== nodes.get(id)) return [];
    return [lane];
  });
}

function makeNeighbor(id) {
  const node = button("neighbor", stations[id].name, () => goTo(depths.get(id)));
  node.dataset.stationTone = stations[id].tone ?? "quiet";
  node.dataset.route = !route.size || route.has(id);
  node.append(element("span", "", `Level ${depths.get(id)}`));
  return node;
}

function makeHandOff(label, ids) {
  const row = element("div", "hand-off");
  row.append(element("strong", "", label));
  for (const id of ids) {
    const name = `${stations[id].name} · ${depths.get(id)}`;
    row.append(button("", name, () => goTo(depths.get(id))));
  }
  return row;
}

function levelNote(ids) {
  if (!run) return stream ? `Example route · ${stations[stream].name}` : "";
  if (ids.some((id) => route.has(id))) return run.title;
  if (level > terminalLevel(run)) return `The record for #${run.id} goes to level ${terminalLevel(run)} · ${run.result}.`;
  const following = run.path.find(([id]) => depths.get(id) > level);
  return following ? `This run went directly to ${stations[following[0]].name} at level ${depths.get(following[0])}.` : "";
}

function render() {
  route = new Map(run?.path ?? streams[stream]?.map((id) => [id, null]));
  picker.value = run ? String(run.id) : "";
  streamPicker.value = stream ?? "";
  const isMap = view === "map";
  get("overview-panel").hidden = !isMap;
  get("levels-panel").hidden = isMap;
  get("transport").hidden = isMap;
  for (const [control, current] of [[overview, isMap], [levelsView, !isMap]]) {
    if (current) control.setAttribute("aria-current", "page");
    else control.removeAttribute("aria-current");
  }
  get("replay-label").textContent = run ? `Item #${run.id}` : "what happens to an issue, from the GitHub event to the label or the merge";
  if (isMap) {
    renderMap();
    return;
  }
  renderLevel();
}

function renderLevel() {
  const ids = byLevel[level];
  const incoming = [...new Set(ids.flatMap((id) => stations[id].from))].filter((id) => !ids.includes(id));
  const outgoing = Object.keys(stations).filter((id) => !ids.includes(id) && stations[id].from.some((source) => ids.includes(source)));
  const here = new Map(ids.map((id) => [id, makeStation(id)]));
  const before = new Map(incoming.map((id) => [id, makeNeighbor(id)]));
  const after = new Map(outgoing.map((id) => [id, makeNeighbor(id)]));
  get("stations").replaceChildren(...inLanes(ids, here, "lane"));
  get("incoming").replaceChildren(...before.values());
  get("outgoing").replaceChildren(...after.values());

  connections = [];
  for (const [id, control] of here) {
    for (const source of stations[id].from) connections.push([source, id, before.get(source) ?? here.get(source), control]);
    for (const target of outgoing) {
      if (stations[target].from.includes(id)) connections.push([id, target, control, after.get(target)]);
    }
  }

  get("hand-offs").replaceChildren(
    ...(incoming.length ? [makeHandOff("Depends on", incoming)] : []),
    ...(outgoing.length ? [makeHandOff("Feeds into", outgoing)] : []),
  );
  get("level-number").textContent = `Level ${level} of ${levels.length - 1}`;
  get("level-title").textContent = levels[level];
  get("level-note").textContent = levelNote(ids);
  get("announcement").textContent = `Level ${level}, ${levels[level]}`;
  previous.disabled = level === 0;
  next.disabled = level === levels.length - 1;
  levelButtons.forEach((control, index) => {
    if (index === level) control.setAttribute("aria-current", "step");
    else control.removeAttribute("aria-current");
    control.dataset.route = !route.size || byLevel[index].some((id) => route.has(id));
  });
  draw();
}

for (const [index, ids] of byLevel.entries()) {
  const column = element("section", "map-column");
  column.setAttribute("aria-label", `Level ${index}, ${levels[index]}`);
  const nodes = element("div", "map-nodes");
  column.append(element("h2", "map-label", `${index} ${levels[index]}`), nodes);
  const columnNodes = new Map();
  for (const id of ids) {
    const station = stations[id];
    const canTrace = Object.hasOwn(streams, id);
    const node = button("map-station", "", () => {
      if (canTrace) {
        selectStream(stream === id ? null : id);
        return;
      }
      level = index;
      showView("levels");
    });
    node.dataset.node = id;
    node.dataset.stationTone = station.tone ?? "quiet";
    node.dataset.shape = station.shape ?? "";
    if (canTrace) node.setAttribute("aria-pressed", "false");
    const name = element("span", "");
    name.append(element("strong", "", station.name), element("small", "", station.kind), element("em", "here"));
    node.append(machineIcon(station), name);
    node.title = station.detail;
    mapNodes.set(id, node);
    columnNodes.set(id, node);
  }
  nodes.append(...inLanes(ids, columnNodes, "map-lane"));
  get("map-grid").append(column);
}

const mapConnections = [...mapNodes].flatMap(([id, node]) =>
  stations[id].from.map((source) => [source, id, mapNodes.get(source), node]),
);
const vertical = matchMedia("(max-width: 1279px)");

function renderMap() {
  mapBoard.dataset.tracing = route.size > 0;
  for (const [id, node] of mapNodes) {
    node.dataset.route = !route.size || route.has(id);
    if (Object.hasOwn(streams, id)) node.setAttribute("aria-pressed", String(id === stream));
  }
  get("map-note").textContent = run
    ? [`#${run.id}`, run.title, run.result].filter(Boolean).join(" · ")
    : stream ? stations[stream].detail : "Select an outcome to trace its path.";
  get("announcement").textContent = stream ? `Example route, ${stations[stream].name}` : "Workflow overview";
  draw();
}

function draw() {
  const isMap = view === "map";
  const targetCanvas = isMap ? mapCanvas : canvas;
  const container = isMap ? mapBoard : board;
  const context = targetCanvas.getContext("2d");
  if (!context || !targetCanvas.getClientRects().length) return;
  const bounds = container.getBoundingClientRect();
  const { width, height } = bounds;
  const ratio = devicePixelRatio;
  targetCanvas.width = Math.round(width * ratio);
  targetCanvas.height = Math.round(height * ratio);
  targetCanvas.style.width = `${width}px`;
  targetCanvas.style.height = `${height}px`;
  context.scale(ratio, ratio);

  const steps = [...route.keys()];
  // an outcome lights every way to it; an item lights the one way it took
  const active = (from, to) => !steps.length || (run ? steps.indexOf(to) > 0 && steps[steps.indexOf(to) - 1] === from : route.has(from) && route.has(to));
  const layout = isMap ? mapConnections : connections;
  const ordered = [...layout].sort((a, b) => Number(active(a[0], a[1])) - Number(active(b[0], b[1])));
  const down = isMap && vertical.matches;
  const colors = getComputedStyle(container);
  const wire = colors.getPropertyValue("--wire").trim();
  const dim = colors.getPropertyValue("--wire-dim").trim();
  const focus = colors.getPropertyValue("--accent").trim();
  const streamColor = stream && getComputedStyle(mapNodes.get(stream)).getPropertyValue("--station-accent").trim();

  const lanes = isMap ? shortcuts(bounds, down) : new Map();
  for (const [from, to, source, target] of ordered) {
    const a = source.getBoundingClientRect();
    const b = target.getBoundingClientRect();
    const stacked = !down && b.left < a.right && a.left < b.right;
    const spine = Math.max(a.left, b.left) + 18 - bounds.left;
    const startX = (stacked ? spine : down ? a.left + a.width / 2 : a.right) - (stacked ? 0 : bounds.left);
    const startY = (down || stacked ? a.bottom : a.top + a.height / 2) - bounds.top;
    const endX = (stacked ? spine : down ? b.left + b.width / 2 : b.left) - (stacked ? 0 : bounds.left);
    const endY = (down || stacked ? b.top : b.top + b.height / 2) - bounds.top;
    const midX = (startX + endX) / 2;
    const midY = (startY + endY) / 2;
    const isActive = active(from, to);

    context.beginPath();
    context.moveTo(startX, startY);
    const lane = lanes.get(`${from}>${to}`);
    if (lane) {
      context.beginPath();
      context.moveTo(...lane[0]);
      lane.slice(1, -1).forEach((corner, i) => context.arcTo(...corner, ...lane[i + 2], 5));
      context.lineTo(...lane.at(-1));
    } else if (stacked) {
      context.lineTo(endX, endY);
    } else if (down) {
      context.bezierCurveTo(startX, midY, endX, midY, endX, endY);
    } else {
      context.bezierCurveTo(midX, startY, midX, endY, endX, endY);
    }
    context.strokeStyle = steps.length ? (isActive ? streamColor || focus : dim) : wire;
    context.lineWidth = isActive && steps.length ? 2 : 1.25;
    context.setLineDash(lane ? [4, 3] : []);
    context.stroke();
  }
}

// A path that skips a level would run through the stations between, so it goes
// round them in a lane of its own: over or under the row when the map runs
// across, down the left margin when it runs down the page. Shorter ones sit inside.
function shortcuts(bounds, down) {
  const rect = (id) => mapNodes.get(id).getBoundingClientRect();
  const middle = (r) => r.top + r.height / 2;
  const long = mapConnections.filter(([from, to]) => depths.get(to) - depths.get(from) > 1)
    .sort((a, b) => (depths.get(a[1]) - depths.get(a[0])) - (depths.get(b[1]) - depths.get(b[0])));
  const out = new Map();
  const used = { over: 0, under: 0 };
  long.forEach(([from, to], i) => {
    const a = rect(from), b = rect(to);
    const at = (x, y) => [x - bounds.left, y - bounds.top];
    if (down) {
      const x = bounds.left + 22 - 5 * (i % 5), shift = 5 * (i % 5) - 10;
      const y = middle(a) + shift, first = b.left - bounds.left < 60;
      const end = first ? [at(x, middle(b) + shift), at(b.left, middle(b) + shift)] : [at(x, b.top - 6), at(b.left + b.width / 2, b.top - 6), at(b.left + b.width / 2, b.top)];
      out.set(`${from}>${to}`, [at(a.left, y), at(x, y), ...end]);
      return;
    }
    const side = middle(b) > middle(a) + 4 ? "under" : "over", k = used[side]++;
    const between = byLevel.slice(depths.get(from), depths.get(to) + 1).flat().map(rect);
    const y = side === "over" ? Math.min(...between.map((r) => r.top)) - 10 - 7 * k : Math.max(...between.map((r) => r.bottom)) + 10 + 7 * k;
    const edge = side === "over" ? "top" : "bottom";
    const x0 = a.left + a.width / 2 + 5 + 5 * k, x1 = b.left + b.width / 2 - 5 - 5 * k;
    out.set(`${from}>${to}`, [at(x0, a[edge]), at(x0, y), at(x1, y), at(x1, b[edge])]);
  });
  return out;
}

// ---- live: which items are in the plan, and when each routine last ran ----

const routineRows = ROUTINES.map((routine) => {
  const row = element("div", "action-lane"), last = element("span", "");
  row.append(element("strong", "", routine.name), element("span", "", routine.does), last);
  get("routines").append(row);
  return { routine, last };
});

function showLive() {
  const now = items();
  for (const n of PLAN.nodes) {
    const node = mapNodes.get(stepId(n.id));
    node.dataset.running = now.running.length > 0;
    node.querySelector(".here").textContent = now.at[n.id].map((id) => `#${id}`).join(" ");
  }
  get("plan-now").textContent = now.running.length ? `In the plan now: ${now.running.map((id) => `#${id}`).join(", ")}.` : "";
  for (const { routine, last } of routineRows) {
    const at = Math.max(0, ...[...state.runs.values()].filter((r) => r.flow === routine.flow).map((r) => Date.parse(r.at)));
    last.textContent = routine.when + (at ? ` · ran ${ago(at)}` : "");
  }
}

function update() {
  runs = readItems();
  fillPicker();
  const found = wanted && runs.find((item) => String(item.id) === wanted);
  if (found && !run) readLocation();
  else { if (run) run = found ?? run; render(); }
  showLive();
}

const resize = new ResizeObserver(draw);
resize.observe(board);
resize.observe(mapBoard);
fillPicker();
showLive();
readLocation();
(async () => {
  for (let wait = 5e3; ; wait = Math.min(6e4, wait * 2)) {
    try { await loadFeed(); break; } catch (error) { console.warn("[map]", error.message); await new Promise((done) => setTimeout(done, wait)); }
  }
  update();
  setInterval(showLive, 3e4);
  listen({
    onEvent: (event) => { if (event.kind === "stage") update(); },
    onSnapshot: () => {},
    onSignal: update,
    onPlan: (record) => { const plan = readPlan(record); if (plan && plan.shape !== PLAN.shape) location.reload(); },
  });
})();
