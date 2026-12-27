// release-site: a small page that renders a project's releases from
// software.release.* records and site.standard.document changelogs on its
// PDS. Panels are listed in site.json. A project adds its own panel by
// shipping a module that calls ReleaseSite.register(type, render).
(() => {
  "use strict";

  const panels = new Map();
  const NS = "http://www.w3.org/2000/svg";

  // ---------- small helpers ----------

  const el = (tag, attrs = {}, ...kids) => {
    const node = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs)) {
      if (v == null || v === false) continue;
      if (k === "class") node.className = v;
      else if (k === "text") node.textContent = v;
      else if (k.startsWith("on")) node.addEventListener(k.slice(2), v);
      else node.setAttribute(k, v === true ? "" : v);
    }
    for (const kid of kids.flat()) if (kid != null) node.append(kid);
    return node;
  };
  const svgEl = (tag, attrs = {}) => {
    const node = document.createElementNS(NS, tag);
    for (const [k, v] of Object.entries(attrs)) if (v != null) node.setAttribute(k, v);
    return node;
  };

  const compact = (n) => {
    const a = Math.abs(n);
    if (a >= 1e9) return (n / 1e9).toFixed(a >= 1e10 ? 0 : 2).replace(/\.?0+$/, "") + "B";
    if (a >= 1e6) return (n / 1e6).toFixed(a >= 1e7 ? 0 : 1).replace(/\.0$/, "") + "M";
    if (a >= 1e3) return (n / 1e3).toFixed(a >= 1e4 ? 0 : 1).replace(/\.0$/, "") + "k";
    return String(Math.round(n));
  };
  const full = (n) => Math.round(n).toLocaleString("en-US");
  // bare days (download counts) are UTC days like PyPI's; release times
  // are shown in Chicago time
  const day = (iso, opts = { month: "short", day: "numeric" }) =>
    iso.length === 10
      ? new Date(iso + "T12:00:00Z").toLocaleDateString("en-US", { timeZone: "UTC", ...opts })
      : new Date(iso).toLocaleDateString("en-US", { timeZone: "America/Chicago", ...opts });
  // calendar days, Chicago time, so "yesterday" means what a reader expects
  const ctDay = (t) => new Date(t).toLocaleDateString("en-CA", { timeZone: "America/Chicago" });
  const ago = (iso) => {
    const d = Math.round((Date.parse(ctDay(Date.now())) - Date.parse(ctDay(Date.parse(iso)))) / 864e5);
    return d <= 0 ? "today" : d === 1 ? "yesterday" : `${d} days ago`;
  };
  const getJSON = async (url) => {
    const res = await fetch(url);
    if (!res.ok) throw new Error(`${url}: ${res.status}`);
    return res.json();
  };

  async function listRecords(cfg, collection) {
    const out = [];
    let cursor;
    do {
      const q = new URLSearchParams({ repo: cfg.did, collection, limit: "100" });
      if (cursor) q.set("cursor", cursor);
      const page = await getJSON(`${cfg.pds}/xrpc/com.atproto.repo.listRecords?${q}`);
      out.push(...page.records);
      cursor = page.records.length ? page.cursor : undefined;
    } while (cursor);
    return out;
  }

  // ---------- records -> one model ----------

  async function loadModel(cfg) {
    const [projects, versions, manifests, channels, docs] = await Promise.all(
      ["project", "version", "manifest", "channel"].map((c) => listRecords(cfg, `software.release.${c}`))
        .concat(listRecords(cfg, "site.standard.document"))
    );
    const byUri = (rs) => new Map(rs.map((r) => [r.uri, r]));
    const m = {
      projects: byUri(projects),
      versions: byUri(versions),
      manifests: byUri(manifests),
      docs: byUri(docs.filter((d) => !cfg.publication || d.value.site === cfg.publication)),
      channels,
    };
    const nameOf = (uri) => m.projects.get(uri)?.value.name;
    // every version, with its changelog date (records carry no dates; the
    // changelog document's publishedAt is the release time)
    m.releases = [...m.versions.values()].map((v) => {
      const doc = m.docs.get(v.value.changelog);
      return {
        uri: v.uri,
        project: nameOf(v.value.project),
        version: v.value.version,
        doc,
        manifest: m.manifests.get(v.value.manifest?.uri),
        date: doc?.value.publishedAt,
      };
    });
    m.latest = new Map();
    for (const c of channels) {
      if (c.value.name !== "latest") continue;
      const rel = m.releases.find((r) => r.uri === c.value.version.uri);
      if (rel) m.latest.set(nameOf(c.value.project), rel);
    }
    return m;
  }

  const installLine = (rel) => {
    for (const a of rel.manifest?.value.artifacts || []) {
      if (!a.url) continue;
      if (a.url.startsWith("https://files.pythonhosted.org/")) return `uv add ${rel.project}`;
      const npm = a.url.match(/^https:\/\/registry\.npmjs\.org\/(@[^/]+\/[^/]+|[^/@][^/]*)\/-\//);
      if (npm) return `npm i ${npm[1]}`;
    }
    return null;
  };
  const splitTitle = (title = "") => {
    const i = title.indexOf(": ");
    return i > 0 ? title.slice(i + 2) : "";
  };

  // ---------- chart kit (shared by panels) ----------

  // A chart with an x of days, stacked series, an optional set of markers,
  // hover readout, and a resize-aware redraw. kind: "area" | "bars".
  function stackChart(host, spec) {
    const draw = () => {
      host.replaceChildren();
      const W = Math.max(280, host.clientWidth);
      const H = spec.height || (W < 560 ? 220 : 280);
      // marker labels go in rows above the plot, where they fit
      const labelRows = spec.markers?.some((mk) => mk.text) ? (W < 560 ? 2 : 3) : 0;
      const pad = { l: 46, r: 8, t: (spec.markers ? 16 : 8) + labelRows * 14, b: 24 };
      const n = spec.x.length;
      const iw = W - pad.l - pad.r, ih = H - pad.t - pad.b;
      const stacks = spec.x.map((_, i) => {
        let acc = 0;
        return spec.series.map((s) => [acc, (acc += s.values[i] || 0)]);
      });
      const max = spec.yMax ?? Math.max(1, ...stacks.map((s) => s[s.length - 1][1]));
      const ticks = niceTicks(max);
      const top = spec.yMax ?? ticks[ticks.length - 1];
      const bw = spec.kind === "bars" ? iw / n : 0;
      const X = (i) => pad.l + (spec.kind === "bars" ? bw * i + bw / 2 : n === 1 ? iw / 2 : (iw * i) / (n - 1));
      const Y = (v) => pad.t + ih - (ih * v) / top;

      const svg = svgEl("svg", { class: "chart", viewBox: `0 0 ${W} ${H}`, width: W, height: H, role: "img", "aria-label": spec.label, tabindex: 0 });
      for (const t of ticks) {
        svg.append(svgEl("line", { class: "grid", x1: pad.l, x2: W - pad.r, y1: Y(t), y2: Y(t) }));
        const tx = svgEl("text", { x: pad.l - 8, y: Y(t) + 4, "text-anchor": "end" });
        tx.textContent = spec.yFormat ? spec.yFormat(t) : compact(t);
        svg.append(tx);
      }
      for (const i of xTickIndexes(n, W < 560 ? 3 : 6)) {
        const tx = svgEl("text", { x: X(i), y: H - 6, "text-anchor": i === 0 && spec.kind !== "bars" ? "start" : i === n - 1 && spec.kind !== "bars" ? "end" : "middle" });
        tx.textContent = spec.xFormat ? spec.xFormat(spec.x[i]) : day(spec.x[i]);
        svg.append(tx);
      }
      spec.series.forEach((s, k) => {
        if (spec.kind === "bars") {
          const g = svgEl("g", { fill: s.color });
          stacks.forEach((st, i) => {
            const [a, b] = st[k];
            if (b - a <= 0) return;
            const h = Math.max(0, Y(a) - Y(b) - (a > 0 ? 2 : 0));
            g.append(svgEl("rect", { x: X(i) - bw / 2 + 1, y: Y(b), width: Math.max(1, bw - 2), height: h, rx: k === spec.series.length - 1 ? 2 : 0, opacity: spec.dim?.(i) ? 0.45 : 1 }));
          });
          svg.append(g);
        } else {
          let d = "";
          stacks.forEach((st, i) => (d += `${i ? "L" : "M"}${X(i).toFixed(1)},${Y(st[k][1]).toFixed(1)}`));
          for (let i = n - 1; i >= 0; i--) d += `L${X(i).toFixed(1)},${Y(stacks[i][k][0]).toFixed(1)}`;
          svg.append(svgEl("path", { d: d + "Z", fill: s.color, stroke: "var(--panel)", "stroke-width": 1 }));
        }
      });
      // release markers: short ticks along the top edge, colored by line
      const markerAt = new Map();
      const rowEnds = Array(labelRows).fill(-Infinity);
      for (const mk of spec.markers || []) {
        const i = spec.x.indexOf(mk.x);
        if (i < 0) continue;
        (markerAt.get(i) || markerAt.set(i, []).get(i)).push(mk);
        svg.append(svgEl("line", { x1: X(i), x2: X(i), y1: pad.t - 12, y2: pad.t + ih, stroke: mk.color, "stroke-width": 1, opacity: 0.35 }));
        svg.append(svgEl("rect", { x: X(i) - 2, y: pad.t - 14, width: 4, height: 8, rx: 1, fill: mk.color }));
        const width = (mk.text || "").length * 7 + 6;
        const row = mk.text && X(i) + width <= W ? rowEnds.findIndex((end) => X(i) > end + 4) : -1;
        if (row < 0) continue;
        rowEnds[row] = X(i) + width;
        const label = svgEl("text", { x: X(i) + 3, y: 12 + row * 14, class: "release-label", style: `fill: ${mk.textColor || mk.color}` });
        label.textContent = mk.text;
        svg.append(label);
      }
      const cursor = svgEl("line", { class: "cursor", y1: pad.t, y2: pad.t + ih, visibility: "hidden" });
      svg.append(cursor);
      const show = (i) => {
        cursor.setAttribute("x1", X(i));
        cursor.setAttribute("x2", X(i));
        cursor.setAttribute("visibility", "visible");
        spec.onHover?.(i, markerAt.get(i) || []);
      };
      const hide = () => {
        cursor.setAttribute("visibility", "hidden");
        spec.onHover?.(null, []);
      };
      const pick = (ev) => {
        const r = svg.getBoundingClientRect();
        const px = ((ev.clientX - r.left) / r.width) * W;
        const i = spec.kind === "bars" ? Math.floor((px - pad.l) / bw) : Math.round(((px - pad.l) / iw) * (n - 1));
        return Math.max(0, Math.min(n - 1, i));
      };
      svg.addEventListener("pointermove", (ev) => show(pick(ev)));
      svg.addEventListener("pointerdown", (ev) => show(pick(ev)));
      svg.addEventListener("pointerleave", hide);
      let kb = n - 1;
      svg.addEventListener("keydown", (ev) => {
        if (ev.key === "ArrowLeft") kb = Math.max(0, kb - 1);
        else if (ev.key === "ArrowRight") kb = Math.min(n - 1, kb + 1);
        else return;
        ev.preventDefault();
        show(kb);
      });
      host.append(svg);
      hide();
    };
    draw();
    // only the chart now showing redraws on resize, never one it replaced
    host._ro?.disconnect();
    host._ro = new ResizeObserver(() => {
      if (host.isConnected && Math.abs(host.clientWidth - (host._w || 0)) > 4) {
        host._w = host.clientWidth;
        draw();
      }
    });
    host._w = host.clientWidth;
    host._ro.observe(host);
  }

  function niceTicks(max, count = 4) {
    const raw = max / count;
    const mag = 10 ** Math.floor(Math.log10(raw));
    const step = [1, 2, 2.5, 5, 10].map((f) => f * mag).find((s) => s >= raw);
    const out = [];
    for (let v = 0; v <= max + step * 0.999; v += step) out.push(v);
    return out;
  }
  function xTickIndexes(n, want) {
    if (n <= want) return [...Array(n).keys()];
    const out = [];
    for (let k = 0; k < want; k++) out.push(Math.round((k * (n - 1)) / (want - 1)));
    return out;
  }

  const legend = (items) =>
    el("div", { class: "legend" }, items.map((it) =>
      el("span", {}, el("i", { class: "key", style: `background:${it.color}` }), it.label, it.value != null ? el("span", { style: "color:var(--muted);margin-left:6px" }, it.value) : null)));

  const tile = (label, value, note, cls, help) =>
    el("div", { class: "total" },
      el("span", { class: "label", title: help || "" }, label),
      el("strong", {}, value),
      note ? el("small", { class: cls || "" }, note) : null);

  const panelShell = (id, title, small) => {
    const head = el("div", { class: "panel-head" },
      el("h2", {}, el("span", {}, title), small ? el("small", {}, small) : null,
        el("a", { class: "anchor", href: `#${id}`, "aria-label": "Link to this section", style: "margin-left:6px;color:var(--dim);text-decoration:none" }, "#")));
    const section = el("section", { id }, head);
    return { section, head };
  };

  // ---------- built-in panels ----------

  // the newest release of the root project, with the other packages on one line
  panels.set("latest", (host, ctx) => {
    const { model, cfg } = ctx;
    const root = model.latest.get(cfg.root);
    if (!root) return;
    const { section } = panelShell("latest", "latest release");
    const install = installLine(root);
    const others = new Map();
    for (const p of (cfg.projects || [...model.latest.keys()]).filter((p) => p !== cfg.root && model.latest.has(p))) {
      const r = model.latest.get(p);
      const name = shortName(p);
      // each language versions on its own; Python's packages share a version
      const key = /^fastmcp-(ts|go|sdk|zig)$/.test(p) ? `${p}:${r.version}` : r.version;
      if (!others.has(key)) others.set(key, { names: [], r });
      others.get(key).names.push(name);
    }
    const line = [...others.values()].map(({ names, r }) => `${names.join(", ")} ${r.version}`).join(" · ");
    section.append(el("div", { class: "latest-row" },
      el("div", {},
        el("strong", { class: "latest-version" }, `${root.project} ${root.version}`),
        el("span", { class: "latest-meta" }, [splitTitle(root.doc?.value.title), root.date ? `${day(root.date, { month: "short", day: "numeric" })} · ${ago(root.date)}` : ""].filter(Boolean).join(" · "))),
      install ? el("code", { class: "install" }, install) : null),
      el("p", { class: "latest-others" }, line, " · ", el("a", { href: "#releases" }, "all releases")));
    host.append(section);
  });

  // fastmcp-sdk is the Rust crate, and "sdk" alone wouldn't say so
  const shortName = (project) => project.replace(/^fastmcp-sdk/, "rust").replace(/^fastmcp-/, "");

  panels.set("releases", (host, ctx) => {
    const { model } = ctx;
    const { section, head } = panelShell("releases", "releases", `${model.releases.length} versions · ${model.projects.size} packages`);
    // one row per changelog document; companions that share it fold in
    const rows = new Map();
    for (const r of model.releases) {
      const key = r.doc?.uri || r.uri;
      if (!rows.has(key)) rows.set(key, { doc: r.doc, date: r.date, items: [] });
      rows.get(key).items.push(r);
    }
    const all = [...rows.values()].sort((a, b) => (b.date || "").localeCompare(a.date || ""));
    let filter = "all";
    const filters = el("div", { class: "ranges", role: "group", "aria-label": "Language" });
    const languages = ["python", "typescript", "go", "rust", "zig"].filter((f) => all.some((r) => (r.doc?.value.tags || []).includes(f)));
    for (const f of ["all", ...languages]) {
      filters.append(el("button", { "aria-pressed": f === filter ? "true" : "false", onclick: () => { filter = f; shown = 12; paint(); } }, f));
    }
    head.append(filters);
    const list = el("div");
    const more = el("button", { class: "more" }, "show more");
    let shown = 12;
    more.addEventListener("click", () => { shown += 24; paint(); });
    const paint = () => {
      for (const b of filters.children) b.setAttribute("aria-pressed", b.textContent === filter ? "true" : "false");
      const rowsNow = all.filter((r) => filter === "all" || (r.doc?.value.tags || []).includes(filter));
      list.replaceChildren(...rowsNow.slice(0, shown).map(releaseRow));
      more.hidden = rowsNow.length <= shown;
    };
    const box = el("details", { class: "releases-box" }, el("summary", {}, "show releases, newest first"), list, more);
    section.append(box);
    paint();
    host.append(section);
  });

  function releaseRow(row) {
    const lead = row.items.find((r) => !r.project.includes("-") ) || row.items.find((r) => r.project === "fastmcp-ts") || row.items[0];
    const others = row.items.filter((r) => r !== lead).map((r) => shortName(r.project)).sort();
    const title = splitTitle(row.doc?.value.title);
    const wrap = el("div", { class: "release-row" });
    const notes = el("div", { class: "notes", hidden: true });
    const btn = el("button", { "aria-expanded": "false" },
      el("span", { class: "ver" }, `${lead.project === "fastmcp" ? "" : shortName(lead.project) + " "}${lead.version}`),
      el("span", {}, el("span", { class: "title" }, title || firstLine(row.doc)),
        others.length ? el("span", { class: "pkgs" }, `also ${others.join(", ")}`) : null),
      el("span", { class: "date" }, row.date ? day(row.date, { month: "short", day: "numeric", year: "numeric" }) : "no date"));
    btn.addEventListener("click", () => {
      const open = notes.hidden;
      notes.hidden = !open;
      btn.setAttribute("aria-expanded", String(open));
      if (open && !notes.childElementCount) fillNotes(notes, row, lead);
    });
    wrap.append(btn, notes);
    return wrap;
  }

  // untitled changelogs (fastmcp-ts) get their first change as a title
  function firstLine(doc) {
    const t = (doc?.value.textContent || "").split("\n").map((l) => l.trim())
      .find((l) => l && !/^(patch|minor|major) changes$/i.test(l));
    if (!t) return "";
    const s = t.replace(/^[0-9a-f]{7}: /, "");
    return s.length > 90 ? s.slice(0, 88).replace(/\s+\S*$/, "") + "…" : s;
  }

  function fillNotes(notes, row, lead) {
    const md = row.doc?.value.content?.text?.markdown || row.doc?.value.textContent || "";
    const body = el("div");
    if (!md) body.textContent = "No release notes for this version.";
    else if (window.marked && window.DOMPurify) body.innerHTML = DOMPurify.sanitize(marked.parse(md));
    else body.textContent = md;
    notes.append(body);
    const files = el("div", { class: "files" });
    for (const a of lead.manifest?.value.artifacts || []) {
      if (a.url) files.append(el("a", { href: a.url }, `${a.fileName}${a.size ? ` · ${compact(a.size)}B` : ""}`));
      else if (a.commit) {
        const repo = a.repository.replace(/\.git$/, "");
        files.append(el("a", { href: `${repo}/commit/${a.commit.digest}` }, `commit ${a.commit.digest.slice(0, 8)}`));
      }
    }
    const recUri = lead.uri.replace("at://", "");
    files.append(el("a", { href: `https://pdsls.dev/at://${recUri}` }, "record"));
    notes.append(files);
  }

  // ---------- boot ----------

  // fill named slots on an existing page: { config, slots: { panelType: elementId } }
  // each panel loads and fails on its own; one marked `records: false` never
  // waits for the release records
  async function mount(cfg, slots) {
    const model = loadModel(cfg);
    await Promise.all(cfg.panels.map(async (p) => {
      const slot = document.getElementById(slots[p.type]);
      if (!slot || !panels.has(p.type)) return;
      try {
        await panels.get(p.type)(slot, { cfg, model: p.records === false ? null : await model }, p);
      } catch (err) {
        slot.append(el("p", { class: "notice" }, `${p.type}: ${err.message}`));
      }
    }));
  }

  window.ReleaseSite = {
    register: (type, render) => panels.set(type, render),
    mount,
    kit: { el, svgEl, compact, full, day, ago, getJSON, listRecords, stackChart, legend, tile, panelShell },
  };

  const theme = () => {
    const saved = localStorage.getItem("theme");
    const dark = saved ? saved === "dark" : matchMedia("(prefers-color-scheme: dark)").matches;
    document.documentElement.dataset.theme = dark ? "dark" : "light";
  };
  async function boot() {
    if (!document.getElementById("panels")) return;
    theme();
    document.getElementById("theme").addEventListener("click", () => {
      localStorage.setItem("theme", document.documentElement.dataset.theme === "dark" ? "light" : "dark");
      theme();
    });
    const cfg = await getJSON("site.json");
    document.title = cfg.title;
    const t = document.getElementById("site-title");
    t.textContent = cfg.title;
    t.href = cfg.repo || "#";
    const status = document.getElementById("freshness");
    const host = document.getElementById("panels");
    let model;
    try {
      model = await loadModel(cfg);
      status.textContent = `${model.releases.length} versions of ${model.projects.size} packages, read from ${cfg.handle || cfg.did}'s release records`;
    } catch (err) {
      status.textContent = `could not read release records: ${err.message}`;
      return;
    }
    const ctx = { cfg, model };
    for (const p of cfg.panels) {
      if (p.module && !panels.has(p.type)) {
        await new Promise((ok, bad) => document.head.append(el("script", { src: p.module, onload: ok, onerror: bad })));
      }
      const slot = el("div");
      host.append(slot);
      try {
        await panels.get(p.type)?.(slot, ctx, p);
      } catch (err) {
        slot.append(el("p", { class: "notice" }, `${p.type}: ${err.message}`));
      }
    }
    const foot = document.getElementById("footer");
    foot.append(
      el("a", { href: `https://pdsls.dev/at://${cfg.did}` }, "records"),
      el("a", { href: "site.json" }, "site.json"),
      cfg.repo ? el("a", { href: cfg.repo }, "github") : null);
    const anchor = location.hash.split("?")[0];
    if (anchor.length > 1) document.getElementById(anchor.slice(1))?.scrollIntoView();
  }
  addEventListener("DOMContentLoaded", boot);
})();
