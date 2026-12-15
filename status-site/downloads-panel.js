// fastmcp's downloads panel: one data set (downloads per day, by version
// line, plus fastmcp-ts from npm), four views of it as tabs.
(() => {
  const { el, compact, full, day, getJSON, stackChart, legend, panelShell } = ReleaseSite.kit;

  const SERIES = [
    { key: "4.x", label: "4.x", color: "var(--dl-4)" },
    { key: "3.x", label: "3.x", color: "var(--dl-3)" },
    { key: "2.x and older", label: "2.x and older", color: "var(--dl-older)" },
    { key: "ts", label: "typescript", color: "var(--dl-ts)" },
  ];
  const VIEWS = [
    { id: "day", label: "daily" },
    { id: "week", label: "weekly" },
    { id: "total", label: "running total" },
    { id: "share", label: "share" },
  ];
  const RANGES = [["30d", 30], ["90d", 90], ["1y", 365], ["all", Infinity]];

  ReleaseSite.register("downloads", async (host, ctx, opts) => {
    const [stats, dl] = await Promise.all([getJSON(opts.stats), getJSON(opts.downloads)]);
    const ts = new Map(stats.daily.map((d) => [d.day, d.typescript || 0]));
    const days = dl.daily.map((d) => ({
      day: d.day,
      "4.x": d.lines["4.x"] || 0,
      "3.x": d.lines["3.x"] || 0,
      "2.x and older": d.lines["2.x and older"] || 0,
      ts: ts.get(d.day) || 0,
    }));
    const sum = (d) => SERIES.reduce((a, s) => a + d[s.key], 0);
    const releases = dl.releases.filter((r) => !r.prerelease);

    const params = new URLSearchParams(location.hash.split("?")[1] || "");
    let view = params.get("view") || "day";
    let range = 90;

    const { section, head } = panelShell("downloads", "downloads", `pypi + npm · through ${day(stats.through)} UTC`);
    const ranges = el("div", { class: "ranges", role: "group", "aria-label": "Time range" });
    for (const [label, n] of RANGES) {
      ranges.append(el("button", { "data-n": n, "aria-pressed": n === range ? "true" : "false", onclick: () => { range = n; paint(); } }, label));
    }
    head.append(ranges);

    // each tab carries its own headline number, so the figures and the chart are one control
    const last = days.length - 1;
    const span = (from, to) => days.slice(Math.max(0, from), to + 1).reduce((a, d) => a + sum(d), 0);
    const life = stats.daily.reduce((a, d) => a + d.python + (d.typescript || 0), 0);
    const w7 = span(last - 6, last), p7 = span(last - 13, last - 7);
    const share4 = days.slice(-7).reduce((a, d) => a + d["4.x"], 0) / w7;
    const chg = (w7 - p7) / p7;
    const trend = el("small", { class: chg >= 0 ? "up" : "down" }, `${chg >= 0 ? "↑" : "↓"}${Math.abs(chg * 100).toFixed(0)}%`);
    const figures = {
      day: [`${compact(w7 / 7)}/day`, trend.cloneNode(true), `about ${full(Math.round(w7 / 7))} a day over the last 7 days, vs the 7 before`],
      week: [compact(w7), trend.cloneNode(true), `${full(w7)} in the last 7 days, vs the 7 before`],
      total: [compact(life), null, `${full(life)}: fastmcp from PyPI plus @prefecthq/fastmcp-ts from npm, since the first release`],
      share: [`${Math.round(share4 * 100)}% 4.x`, null, "share of the last 7 days on the 4.x line"],
    };

    const tabs = el("div", { class: "tabs stat-tabs", role: "tablist", "aria-label": "Downloads view" });
    for (const v of VIEWS) {
      const [fig, note, title] = figures[v.id];
      tabs.append(el("button", { role: "tab", "data-view": v.id, title, onclick: () => { view = v.id; paint(); } },
        el("span", { class: "tab-label" }, v.label),
        el("strong", {}, fig, ...(note ? [" ", note] : []))));
    }
    const chart = el("div", { class: "chart-container", role: "tabpanel" });
    const legendSlot = el("div");
    const readout = el("div", { class: "readout", "aria-live": "polite" });
    section.append(tabs, chart, legendSlot, readout);
    host.append(section);

    function paint() {
      for (const b of tabs.children) b.setAttribute("aria-selected", b.dataset.view === view ? "true" : "false");
      for (const b of ranges.children) b.setAttribute("aria-pressed", String(+b.dataset.n === range || (b.dataset.n === "Infinity" && range === Infinity)));
      const rows = range === Infinity ? days : days.slice(-range);
      ({ day: perDay, week: perWeek, total: running, share: shareView })[view](rows);
    }

    const legendFor = (totals) =>
      legendSlot.replaceChildren(legend(SERIES.map((s) => ({ label: s.label, color: s.color, value: totals ? compact(totals[s.key]) : null }))));
    const totalsOf = (rows) => Object.fromEntries(SERIES.map((s) => [s.key, rows.reduce((a, d) => a + d[s.key], 0)]));
    const parts = (d, fmt = compact) => SERIES.map((s) => `${s.label} ${fmt(d[s.key])}`).join(" · ");
    const rangeText = (rows) => `${day(rows[0].day)} – ${day(rows[rows.length - 1].day)}`;

    function perDay(rows) {
      const markers = releases
        .filter((r) => r.published_at.slice(0, 10) >= rows[0].day)
        .map((r) => ({ x: r.published_at.slice(0, 10), color: r.version.startsWith("4.") ? "var(--dl-4)" : r.version.startsWith("3.") ? "var(--dl-3)" : "var(--dim)", label: r.version }));
      const total = rows.reduce((a, d) => a + sum(d), 0);
      const idle = `${rangeText(rows)} · ${full(total)} downloads · ${markers.length} releases (marks along the top)`;
      stackChart(chart, {
        label: "Downloads per day by version line",
        x: rows.map((d) => d.day),
        series: SERIES.map((s) => ({ ...s, values: rows.map((d) => d[s.key]) })),
        markers,
        onHover: (i, mk) => {
          if (i == null) return (readout.textContent = idle);
          const d = rows[i];
          readout.textContent = `${day(d.day, { weekday: "short", month: "short", day: "numeric", year: "numeric" })} · ${full(sum(d))} · ${parts(d)}${mk.length ? ` · released ${mk.map((m) => m.label).join(", ")}` : ""}`;
        },
      });
      legendFor(totalsOf(rows));
    }

    function perWeek(rows) {
      // calendar weeks starting Monday; the newest one is usually partial
      const weeks = [];
      for (const d of rows) {
        const t = new Date(d.day + "T00:00:00Z");
        const monday = new Date(t - ((t.getUTCDay() + 6) % 7) * 864e5).toISOString().slice(0, 10);
        let w = weeks[weeks.length - 1];
        if (!w || w.day !== monday) weeks.push((w = { day: monday, n: 0, ...Object.fromEntries(SERIES.map((s) => [s.key, 0])) }));
        w.n++;
        for (const s of SERIES) w[s.key] += d[s.key];
      }
      if (weeks.length > 1 && weeks[0].n < 7) weeks.shift();
      const partial = (i) => weeks[i].n < 7;
      const idle = `${weeks.length} weeks · ${full(weeks.reduce((a, w) => a + sum(w), 0))} downloads${partial(weeks.length - 1) ? ` · the latest week has ${weeks[weeks.length - 1].n} of 7 days so far` : ""}`;
      stackChart(chart, {
        kind: "bars",
        label: "Downloads per week by version line",
        x: weeks.map((w) => w.day),
        series: SERIES.map((s) => ({ ...s, values: weeks.map((w) => w[s.key]) })),
        dim: partial,
        onHover: (i) => {
          if (i == null) return (readout.textContent = idle);
          const w = weeks[i];
          readout.textContent = `week of ${day(w.day, { month: "short", day: "numeric", year: "numeric" })}${partial(i) ? ` (${w.n} of 7 days)` : ""} · ${full(sum(w))} · ${parts(w)}`;
        },
      });
      legendFor(totalsOf(rows));
    }

    function running(rows) {
      // within a range: downloads since the range started. "all": lifetime.
      const base = range === Infinity ? preHistory(stats, days) : 0;
      const acc = Object.fromEntries(SERIES.map((s) => [s.key, 0]));
      acc["2.x and older"] += base;
      const cum = rows.map((d) => {
        for (const s of SERIES) acc[s.key] += d[s.key];
        return { day: d.day, ...acc };
      });
      const end = cum[cum.length - 1];
      const idle = range === Infinity
        ? `${full(sum(end))} downloads since the first release`
        : `${full(sum(end))} downloads since ${day(rows[0].day, { month: "short", day: "numeric", year: "numeric" })}`;
      stackChart(chart, {
        label: "Running total of downloads",
        x: cum.map((d) => d.day),
        series: SERIES.map((s) => ({ ...s, values: cum.map((d) => d[s.key]) })),
        onHover: (i) => {
          if (i == null) return (readout.textContent = idle);
          const d = cum[i];
          readout.textContent = `${day(d.day, { weekday: "short", month: "short", day: "numeric", year: "numeric" })} · ${full(sum(d))} so far · ${parts(d)}`;
        },
      });
      legendFor(end);
    }

    function shareView(rows) {
      // 7-day rolling share, so weekday/weekend swings don't dominate
      const pct = rows.map((_, i) => {
        const win = days.slice(Math.max(0, days.length - rows.length + i - 6), days.length - rows.length + i + 1);
        const t = win.reduce((a, d) => a + sum(d), 0) || 1;
        return { day: rows[i].day, ...Object.fromEntries(SERIES.map((s) => [s.key, (100 * win.reduce((a, d) => a + d[s.key], 0)) / t])) };
      });
      const end = pct[pct.length - 1];
      const fmt = (v) => (v > 0 && v < 0.1 ? "<0.1%" : `${v.toFixed(v < 10 ? 1 : 0)}%`);
      const idle = `share of downloads over the trailing 7 days · now ${parts(end, fmt)}`;
      stackChart(chart, {
        label: "Share of downloads by version line",
        x: pct.map((d) => d.day),
        series: SERIES.map((s) => ({ ...s, values: pct.map((d) => d[s.key]) })),
        yMax: 100,
        yFormat: (v) => `${v}%`,
        onHover: (i) => {
          if (i == null) return (readout.textContent = idle);
          readout.textContent = `7 days to ${day(pct[i].day, { month: "short", day: "numeric", year: "numeric" })} · ${parts(pct[i], fmt)}`;
        },
      });
      legendSlot.replaceChildren(legend(SERIES.map((s) => ({ label: s.label, color: s.color, value: fmt(end[s.key]) }))));
    }

    paint();
  });

  // stats.json may start earlier than downloads.json; count the gap once
  function preHistory(stats, days) {
    const first = days[0]?.day;
    return stats.daily.filter((d) => d.day < first).reduce((a, d) => a + d.python + (d.typescript || 0), 0);
  }
})();
