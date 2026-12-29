// The sections every detail page is built from. Each section looks different
// on purpose: a header band, a strip of numbers, groups of items with chips,
// a chart band, a table that opens on demand, and a footer of data notes.

export const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);
export const ago = (ms) => { const m = Math.max(0, ms) / 6e4; return m < 1 ? "just now" : m < 60 ? `${Math.round(m)}m ago` : m < 1440 ? `${Math.round(m / 60)}h ago` : `${Math.round(m / 1440)}d ago`; };

// title block: what this is, what it does, and whether it is working now
export function header({ kicker = "", title, purpose = "", live = null, meta = "" }) {
  return `<header class="pg-head">${kicker ? `<p class="lx-kicker">${esc(kicker)}</p>` : ""}<h1>${esc(title)}</h1>`
    + (purpose ? `<p class="pg-purpose">${purpose}</p>` : "")
    + (live || meta ? `<p class="pg-meta">${live ? `<span class="pg-live${live.on ? " on" : ""}${live.bad ? " bad" : ""}">${esc(live.text)}</span>` : ""}${meta}</p>` : "")
    + `</header>`;
}

// one number leads; the rest sit beside it, smaller; notes carry usual ranges
export function strip(stats) {
  return `<section class="pg-strip" aria-label="numbers">${stats.map((s) => `<div class="pg-stat${s.lead ? " lead" : ""}"><b class="${s.bad ? "bad" : s.good ? "good" : ""}">${esc(s.v)}</b><span>${esc(s.label)}</span>${s.note ? `<em class="${s.noteBad ? "bad" : s.noteGood ? "good" : ""}">${esc(s.note)}</em>` : ""}</div>`).join("")}</section>`;
}

// items grouped under colored chips, with a count per group up top
const row = (x) => `<li><a href="${esc(x.url)}" target="_blank" rel="noopener"><b class="n">#${x.n}</b><span class="t">${esc(x.title)}</span>${x.meta ? `<span class="m">${x.meta}</span>` : ""}</a></li>`;
export function groups({ title, note = "", groups: gs, per = 5 }) {
  if (!gs.length) return "";
  const chip = (g) => `<span class="pg-chip" style="--c:${g.color || "var(--faint)"}"><i></i>${esc(g.name)} <b>${g.items.length}</b></span>`;
  return `<section class="pg-groups"><h2>${esc(title)}</h2>${note ? `<p class="pg-note">${note}</p>` : ""}`
    + `<div class="pg-chips">${gs.map(chip).join("")}</div>`
    + gs.map((g) => `<div class="pg-group"><h3>${chip(g)}</h3><ol class="pg-rows">${g.items.slice(0, per).map(row).join("")}</ol>${g.items.length > per ? `<p class="pg-more">+${g.items.length - per} more</p>` : ""}</div>`).join("")
    + `</section>`;
}

// a chart on its own raised band
export const chartBand = ({ title, svg, caption = "" }) => svg ? `<div class="pg-card pg-chart"><p class="pg-cardt">${esc(title)}</p>${svg}${caption ? `<p class="pg-cap">${caption}</p>` : ""}</div>` : "";

// a compact table with labeled columns; closed by default when `closed`
export function table({ title, cols, rows, closed = false, align = [] }) {
  if (!rows.length) return "";
  const t = `<div class="pg-tablewrap"><table class="pg-table"><thead><tr>${cols.map((c, i) => `<th${align[i] ? ` class="${align[i]}"` : ""}>${esc(c)}</th>`).join("")}</tr></thead><tbody>${rows.map((r) => `<tr>${r.map((v, i) => `<td${align[i] ? ` class="${align[i]}"` : ""}>${v}</td>`).join("")}</tr>`).join("")}</tbody></table></div>`;
  return closed
    ? `<details class="pg-details"><summary>${esc(title)} <span>${rows.length}</span></summary>${t}</details>`
    : `<section class="pg-tablesec"><h2>${esc(title)} <span>${rows.length}</span></h2>${t}</section>`;
}

// a list of what happened, oldest at the bottom, as a timeline
export const timeline = ({ title, items }) => items.length ? `<section class="pg-timeline"><h2>${esc(title)}</h2><ol>${items.map((e) => `<li><span class="when">${esc(e.when)}</span><span class="what">${e.what}</span></li>`).join("")}</ol></section>` : "";

export const foot = (notes) => (notes.filter(Boolean).length ? `<footer class="pg-foot">${notes.filter(Boolean).map((n) => `<p>${n}</p>`).join("")}</footer>` : "");

// bars over time, for a band; buckets: [{t, v}] evenly spaced
export function bars(buckets, { W = 720, H = 150, label = (t) => "" } = {}) {
  if (buckets.length < 2 || !buckets.some((b) => b.v > 0)) return "";
  const top = 10, bottom = 22, max = Math.max(...buckets.map((b) => b.v)), bw = (W - 10) / buckets.length;
  const y = (v) => top + (1 - v / max) * (H - top - bottom);
  const ticks = [...new Set([0, Math.floor(buckets.length / 2), buckets.length - 1])];
  return `<svg class="pg-bars" viewBox="0 0 ${W} ${H}" role="img" aria-label="per hour, peak ${max}">`
    + buckets.map((b, i) => b.v ? `<rect x="${(5 + i * bw + 1).toFixed(1)}" y="${y(b.v).toFixed(1)}" width="${Math.max(1, bw - 2).toFixed(1)}" height="${(H - bottom - y(b.v)).toFixed(1)}" rx="1.5"/>` : "").join("")
    + `<text x="${W - 5}" y="${top + 2}" text-anchor="end" class="max">${max}</text>`
    + ticks.map((i) => `<text x="${(5 + (i + 0.5) * bw).toFixed(1)}" y="${H - 6}" text-anchor="${i === 0 ? "start" : i === buckets.length - 1 ? "end" : "middle"}">${esc(label(buckets[i].t))}</text>`).join("")
    + `</svg>`;
}

// items grouped by their type label, in the floor's crate colors
const TYPES = [["bug", "#e8743f"], ["enhancement", "#3fb8a8", ["feature"]], ["documentation", "#b49be8"]];
export function byType(items, labelsOf = (x) => x.labels || []) {
  const gs = new Map();
  const put = (name, color, x) => { if (!gs.has(name)) gs.set(name, { name, color, items: [] }); gs.get(name).items.push(x); };
  for (const x of items) {
    const ls = labelsOf(x);
    if (ls == null) { put("closed since", "var(--faint)", x); continue; }
    const t = TYPES.find(([n, , alt = []]) => ls.includes(n) || alt.some((a) => ls.includes(a)));
    if (t) put(t[0], t[1], x); else if (ls.length) put("other labels", "#d8c08a", x); else put("unlabeled", "#efe3cf", x);
  }
  return [...gs.values()].sort((a, b) => b.items.length - a.items.length);
}

// A question page: the question as the title, one line that answers it, then
// one picture of how the building has been answering, then a few examples.
export function question({ kicker, q, answer, live = null }) {
  return `<header class="pg-head pg-q">${kicker ? `<p class="lx-kicker">${esc(kicker)}</p>` : ""}<h1>${esc(q)}</h1>${answer ? `<p class="pg-answer">${answer}</p>` : ""}${live ? `<p class="pg-meta"><span class="pg-live${live.on ? " on" : ""}">${esc(live.text)}</span></p>` : ""}</header>`;
}

// a donut with its legend beside it; segments: [{name, color, v, note}]
export function donut(segs, { center = "", sub = "" } = {}) {
  const total = segs.reduce((n, s) => n + s.v, 0);
  if (!total) return "";
  const R = 70, r = 46, C = 90; let a = -Math.PI / 2;
  const arc = (s) => {
    const f = s.v / total, a2 = a + f * 2 * Math.PI, big = f > 0.5 ? 1 : 0;
    const p = (ang, rad) => `${(C + rad * Math.cos(ang)).toFixed(2)},${(C + rad * Math.sin(ang)).toFixed(2)}`;
    const d = f >= 0.999 ? `M${C - R},${C}a${R},${R} 0 1,0 ${2 * R},0a${R},${R} 0 1,0 ${-2 * R},0M${C - r},${C}a${r},${r} 0 1,1 ${2 * r},0a${r},${r} 0 1,1 ${-2 * r},0Z`
      : `M${p(a, R)}A${R},${R} 0 ${big},1 ${p(a2, R)}L${p(a2, r)}A${r},${r} 0 ${big},0 ${p(a, r)}Z`;
    a = a2;
    return `<path d="${d}" fill="${s.color}" stroke="var(--page-bg)" stroke-width="2"><title>${esc(s.name)}: ${s.v}</title></path>`;
  };
  const svg = `<svg class="pg-donut" viewBox="0 0 180 180" role="img" aria-label="${esc(segs.map((s) => `${s.name} ${s.v}`).join(", "))}">${segs.map(arc).join("")}<text x="90" y="88" text-anchor="middle" class="c">${esc(center || total)}</text><text x="90" y="108" text-anchor="middle" class="s">${esc(sub)}</text></svg>`;
  const legend = `<ol class="pg-legend">${segs.map((s) => `<li style="--c:${s.color}"><i></i><span class="nm">${esc(s.name)}</span><b>${s.v}</b><span class="pc">${Math.round((100 * s.v) / total)}%</span>${s.note ? `<em>${esc(s.note)}</em>` : ""}</li>`).join("")}</ol>`;
  return `<div class="pg-viz pg-donutviz">${svg}${legend}</div>`;
}

// how old the waiting items are: bins of days, older bins warmer; the oldest named
export function ageHistogram(ages, { bins = [[0, 7], [7, 14], [14, 30], [30, 60], [60, 90], [90, Infinity]], oldest = null, median = null } = {}) {
  if (!ages.length) return "";
  const counts = bins.map(([lo, hi]) => ages.filter((a) => a >= lo && a < hi).length), max = Math.max(...counts, 1);
  const W = 640, H = 210, top = 26, bottom = 30, bw = W / bins.length;
  const heat = ["#7fd69a", "#a9d67f", "#f2c14e", "#f29a4e", "#f0684f", "#d9473a"];
  const y = (v) => top + (1 - v / max) * (H - top - bottom);
  const label = ([lo, hi]) => (hi === Infinity ? `${lo}d+` : `${lo}–${hi}d`);
  const bars = counts.map((c, i) => `<g><rect x="${(i * bw + 6).toFixed(1)}" y="${y(c).toFixed(1)}" width="${(bw - 12).toFixed(1)}" height="${(H - bottom - y(c)).toFixed(1)}" rx="4" fill="${heat[i] || heat.at(-1)}"/>${c ? `<text x="${((i + 0.5) * bw).toFixed(1)}" y="${(y(c) - 7).toFixed(1)}" text-anchor="middle" class="v">${c}</text>` : ""}<text x="${((i + 0.5) * bw).toFixed(1)}" y="${H - 9}" text-anchor="middle">${label(bins[i])}</text></g>`).join("");
  return `<div class="pg-viz"><svg class="pg-hist" viewBox="0 0 ${W} ${H}" role="img" aria-label="${esc(counts.map((c, i) => `${label(bins[i])}: ${c}`).join(", "))}">${bars}</svg>${oldest ? `<p class="pg-callout">${oldest}</p>` : ""}</div>`;
}

// what came in above the line and what left below it, per week
export function inOut(weeks, { inName = "in", outName = "out", inColor = "#f2c14e", outColor = "#7fd69a" } = {}) {
  if (!weeks.length) return "";
  const W = 640, H = 220, mid = H / 2, pad = 22, max = Math.max(1, ...weeks.map((w) => Math.max(w.in, w.out))), bw = W / weeks.length;
  const h = (v) => (v / max) * (mid - pad);
  const label = (d) => new Date(`${d}T12:00:00Z`).toLocaleDateString([], { month: "short", day: "numeric" });
  const g = weeks.map((w, i) => `<rect x="${(i * bw + 3).toFixed(1)}" y="${(mid - h(w.in)).toFixed(1)}" width="${(bw - 6).toFixed(1)}" height="${h(w.in).toFixed(1)}" rx="2" fill="${inColor}"><title>${label(w.week)}: ${w.in} ${inName}</title></rect><rect x="${(i * bw + 3).toFixed(1)}" y="${mid + 1}" width="${(bw - 6).toFixed(1)}" height="${h(w.out).toFixed(1)}" rx="2" fill="${outColor}"><title>${label(w.week)}: ${w.out} ${outName}</title></rect>`).join("");
  const ticks = [0, Math.floor(weeks.length / 2), weeks.length - 1].map((i) => `<text x="${((i + 0.5) * bw).toFixed(1)}" y="${H - 4}" text-anchor="middle">${label(weeks[i].week)}</text>`).join("");
  return `<div class="pg-viz"><svg class="pg-inout" viewBox="0 0 ${W} ${H}" role="img" aria-label="per week, ${inName} above, ${outName} below"><line x1="0" x2="${W}" y1="${mid}" y2="${mid}" stroke="var(--hair)"/>${g}${ticks}<text x="4" y="14" class="k" fill="${inColor}">▲ ${esc(inName)}</text><text x="4" y="${H - 22}" class="k" fill="${outColor}">▼ ${esc(outName)}</text></svg></div>`;
}

// ---- charts as HTML, so labels stay readable at any width (typeahead's stats rules:
// the chart fills its card, every bar carries its own name and count) ----

// one labeled bar per segment, longest first: name, bar, count and share
export function hbars(segs, { title = "", total = null } = {}) {
  const sum = total ?? segs.reduce((n, s) => n + s.v, 0), max = Math.max(1, ...segs.map((s) => s.v));
  if (!sum) return "";
  return `<div class="pg-card">${title ? `<p class="pg-cardt">${esc(title)}</p>` : ""}<ol class="pg-hbars">${segs.map((s) => `<li style="--c:${s.color};--w:${((100 * s.v) / max).toFixed(1)}%"${s.muted ? ' class="muted"' : ""}><span class="nm">${esc(s.name)}</span><span class="tr"><i></i></span><b>${s.v}</b><span class="pc">${Math.round((100 * s.v) / sum)}%</span>${s.note ? `<em>${esc(s.note)}</em>` : ""}</li>`).join("")}</ol></div>`;
}

// columns over time or age bins: value on top, label under, every nth label shown
export function vbars(cols, { title = "", every = 1, foot = "" } = {}) {
  if (!cols.length || !cols.some((c) => c.v > 0)) return "";
  const max = Math.max(1, ...cols.map((c) => c.v));
  return `<div class="pg-card">${title ? `<p class="pg-cardt">${esc(title)}</p>` : ""}<ol class="pg-vbars">${cols.map((c, i) => `<li style="--h:${((100 * c.v) / max).toFixed(1)};--c:${c.color || "#7fd69a"}"><b>${c.v || ""}</b><span class="bar"></span><span class="lb">${i % every === 0 || i === cols.length - 1 ? esc(c.label) : ""}</span></li>`).join("")}</ol>${foot ? `<p class="pg-callout">${foot}</p>` : ""}</div>`;
}

// in above the line, out below, per column
export function vinout(cols, { title = "", inName = "in", outName = "out", inColor = "#f2c14e", outColor = "#7fd69a", every = 1 } = {}) {
  if (!cols.length) return "";
  const max = Math.max(1, ...cols.map((c) => Math.max(c.in, c.out)));
  return `<div class="pg-card">${title ? `<p class="pg-cardt">${esc(title)}</p>` : ""}<p class="pg-key"><span style="--c:${inColor}"><i></i>${esc(inName)}</span><span style="--c:${outColor}"><i></i>${esc(outName)}</span></p><ol class="pg-inout2">${cols.map((c, i) => `<li style="--a:${((100 * c.in) / max).toFixed(1)}%;--b:${((100 * c.out) / max).toFixed(1)}%;--ci:${inColor};--co:${outColor}"><b class="a">${c.in || ""}</b><span class="up"></span><span class="dn"></span><b class="b">${c.out || ""}</b><span class="lb">${i % every === 0 || i === cols.length - 1 ? esc(c.label) : ""}</span></li>`).join("")}</ol></div>`;
}
