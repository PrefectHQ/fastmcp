// fastmcp's downloads panel: one data set (downloads per day, by version
// line, plus fastmcp-ts from npm), and each view of it as a tab.
(() => {
  const { el, compact, full, day, getJSON, stackChart, legend, panelShell, tile } = ReleaseSite.kit;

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
    { id: "version", label: "by version" },
  ];
  // the by-version view names this many versions; the rest are one gray series
  const VERSION_COLORS = [1, 2, 3, 4, 5].map((n) => `var(--dl-v${n})`);
  const RANGES = [["30d", 30], ["90d", 90], ["1y", 365], ["all", Infinity]];

  ReleaseSite.register("downloads", (host, ctx, opts) => {
    const params = new URLSearchParams(location.hash.split("?")[1] || "");
    // kept across reloads, so new data never resets what the reader picked
    const picked = {
      view: (VIEWS.find((v) => v.id === params.get("view")) || VIEWS[0]).id,
      range: 90,
      prereleases: false,
    };
    let drawn;
    const load = async () => {
      try {
        const data = await Promise.all([getJSON(opts.stats), getJSON(opts.downloads)]);
        const version = JSON.stringify(data);
        if (version === drawn) return;
        draw(host, picked, ...data);
        drawn = version;
      } catch (err) {
        // keep the last good chart up when a reload fails
        if (!drawn) host.replaceChildren(el("p", { class: "notice" }, `downloads: ${err.message}`));
      }
    };
    setInterval(load, 3600000);
    document.getElementById("refresh")?.addEventListener("click", load);
    return load();
  });

  function draw(host, picked, stats, dl) {
    const ts = new Map(stats.daily.map((d) => [d.day, d.typescript || 0]));
    const days = dl.daily.map((d) => ({
      day: d.day,
      "4.x": d.lines["4.x"] || 0,
      "3.x": d.lines["3.x"] || 0,
      "2.x and older": d.lines["2.x and older"] || 0,
      ts: ts.get(d.day) || 0,
    }));
    const versions = dl.versions || {}; // absent until the data's next daily refresh
    const views = VIEWS.filter((v) => v.id !== "version" || Object.keys(versions).length);
    const sum = (d) => SERIES.reduce((a, s) => a + d[s.key], 0);
    const tsTag = "@prefecthq/fastmcp-ts@";
    const releases = dl.releases.map((r) => ({
      ...r,
      day: r.published_at.slice(0, 10),
      name: r.version.startsWith(tsTag) ? `ts ${r.version.slice(tsTag.length)}` : r.version,
    }));
    let { view, range, prereleases } = picked;
    if (!views.some((v) => v.id === view)) view = VIEWS[0].id;
    const releasesIn = (rows) =>
      releases.filter((r) => (prereleases || !r.prerelease) && r.day >= rows[0].day && r.day <= rows[rows.length - 1].day);

    const { section, head } = panelShell("downloads", "downloads", `pypi + npm · through ${day(stats.through)} UTC`);
    const ranges = el("div", { class: "ranges", role: "group", "aria-label": "Time range" });
    for (const [label, n] of RANGES) {
      ranges.append(el("button", { "data-n": n, "aria-pressed": n === range ? "true" : "false", onclick: () => { range = n; paint(); } }, label));
    }
    const pre = el("button", { "aria-pressed": "false", title: "Mark alpha, beta and rc releases too", onclick: () => { prereleases = !prereleases; paint(); } }, "prereleases");
    head.append(el("div", { class: "ranges" }, ranges, pre));

    // each tab carries its own headline number, so the figures and the chart are one control
    const last = days.length - 1;
    const span = (from, to) => days.slice(Math.max(0, from), to + 1).reduce((a, d) => a + sum(d), 0);
    const life = span(0, last) + preHistory(stats, days);
    const w7 = span(last - 6, last), p7 = span(last - 13, last - 7);
    const share4 = days.slice(-7).reduce((a, d) => a + d["4.x"], 0) / w7;
    const chg = (w7 - p7) / p7;
    const [topVersion, topCount] = Object.entries(versions)
      .map(([v, counts]) => [v, counts.slice(-7).reduce((a, n) => a + n, 0)])
      .reduce((a, b) => (b[1] > a[1] ? b : a), ["", 0]);
    const topShare = `${Math.round((topCount / w7) * 100)}%`;
    const trend = el("small", { class: chg >= 0 ? "up" : "down" }, `${chg >= 0 ? "↑" : "↓"}${Math.abs(chg * 100).toFixed(0)}%`);
    const figures = {
      day: [`${compact(w7 / 7)}/day`, trend.cloneNode(true), `about ${full(Math.round(w7 / 7))} a day over the last 7 days, vs the 7 before`],
      week: [compact(w7), trend.cloneNode(true), `${full(w7)} in the last 7 days, vs the 7 before`],
      total: [compact(life), null, `${full(life)}: fastmcp from PyPI plus @prefecthq/fastmcp-ts from npm, since the first release`],
      share: [`${Math.round(share4 * 100)}% 4.x`, null, "share of the last 7 days on the 4.x line"],
      version: [`${topShare} ${topVersion}`, null, `${topVersion} was ${topShare} of the last 7 days, more than any other version. One automated pipeline pinned to a version can do that.`],
    };

    const tabs = el("div", { class: "tabs stat-tabs", role: "tablist", "aria-label": "Downloads view" });
    for (const v of views) {
      const [fig, note, title] = figures[v.id];
      tabs.append(el("button", { role: "tab", "data-view": v.id, title, onclick: () => { view = v.id; paint(); } },
        el("span", { class: "tab-label" }, v.label),
        el("strong", {}, fig, ...(note ? [" ", note] : []))));
    }
    const versionColor = new Map();
    const chart = el("div", { class: "chart-container", role: "tabpanel" });
    const legendSlot = el("div");
    const readout = el("div", { class: "readout", "aria-live": "polite" });
    // the last full calendar month (UTC), so a partial month never reads low
    const nextDay = new Date(Date.parse(days[last].day + "T00:00:00Z") + 864e5);
    const month = new Date(Date.UTC(nextDay.getUTCFullYear(), nextDay.getUTCMonth() - 1, 1)).toISOString().slice(0, 7);
    const last30 = span(last - 29, last);
    const monthTotal = days.filter((d) => d.day.startsWith(month)).reduce((a, d) => a + sum(d), 0);
    const totals = el("div", { class: "totals downloads-totals" },
      tile("last full day", compact(sum(days[last])), day(days[last].day), "", "PyPI counts days in UTC and publishes each one the next morning."),
      tile("last 30 days", compact(last30), full(last30), "", "Downloads over the last 30 full days."),
      tile(day(`${month}-15`, { month: "long" }).toLowerCase(), compact(monthTotal), "last full month", "", `${full(monthTotal)} downloads in the last full calendar month, UTC.`),
      tile("github stars", compact(stats.github.stars), `${full(stats.github.contributors)} contributors`, "", `${full(stats.github.stars)} stars on PrefectHQ/fastmcp as of ${day(stats.github_as_of)}. Contributors are everyone with a commit on main, bots included.`));
    const listTitle = el("summary");
    const list = el("div");
    section.append(tabs, chart, legendSlot, readout, totals, el("details", {}, listTitle, list));
    host.replaceChildren(section);

    function paint() {
      Object.assign(picked, { view, range, prereleases });
      for (const b of tabs.children) b.setAttribute("aria-selected", b.dataset.view === view ? "true" : "false");
      for (const b of ranges.children) b.setAttribute("aria-pressed", String(+b.dataset.n === range || (b.dataset.n === "Infinity" && range === Infinity)));
      pre.setAttribute("aria-pressed", String(prereleases));
      const rows = range === Infinity ? days : days.slice(-range);
      const shown = releasesIn(rows);
      listTitle.textContent = `${shown.length} ${prereleases ? "releases" : "stable releases"} in range`;
      list.replaceChildren(...shown.reverse().map((r) =>
        el("div", { class: "work-row" },
          el("a", { href: r.url }, r.name),
          el("p", {}, r.title || ""),
          el("span", { class: "state" }, `${day(r.day, { month: "short", day: "numeric", year: "numeric" })}${r.prerelease ? " · prerelease" : ""}`))));
      ({ day: perDay, week: perWeek, total: running, share: shareView, version: byVersion })[view](rows);
    }

    const legendFor = (totals) =>
      legendSlot.replaceChildren(legend(SERIES.map((s) => ({ label: s.label, color: s.color, value: totals ? compact(totals[s.key]) : null }))));
    const totalsOf = (rows) => Object.fromEntries(SERIES.map((s) => [s.key, rows.reduce((a, d) => a + d[s.key], 0)]));
    const parts = (d, fmt = compact) => SERIES.map((s) => `${s.label} ${fmt(d[s.key])}`).join(" · ");
    const rangeText = (rows) => `${day(rows[0].day)} – ${day(rows[rows.length - 1].day)}`;

    function perDay(rows) {
      const shown = releasesIn(rows);
      // over a year, patch releases would cover the chart, so only x.y.0 is marked
      const marked = range >= 365 ? shown.filter((r) => /^\d+\.\d+(\.0)?$/.test(r.version)) : shown;
      const lineOf = (r) => (r.version.startsWith("4.") ? "4" : r.version.startsWith("3.") ? "3" : null);
      const markers = marked.map((r) => ({
        x: r.day,
        color: lineOf(r) ? `var(--dl-${lineOf(r)})` : "var(--dim)",
        textColor: lineOf(r) ? `var(--dl-${lineOf(r)}-text)` : "var(--dim)",
        text: r.name,
      }));
      const total = rows.reduce((a, d) => a + sum(d), 0);
      const idle = `${rangeText(rows)} · ${full(total)} downloads · ${shown.length} releases`;
      stackChart(chart, {
        label: "Downloads per day by version line",
        x: rows.map((d) => d.day),
        series: SERIES.map((s) => ({ ...s, values: rows.map((d) => d[s.key]) })),
        markers,
        onHover: (i) => {
          if (i == null) return (readout.textContent = idle);
          const d = rows[i];
          readout.textContent = `${day(d.day, { weekday: "short", month: "short", day: "numeric", year: "numeric" })} · ${full(sum(d))} · ${parts(d)}`;
          for (const r of shown.filter((x) => x.day === d.day))
            readout.append(" · released ", el("a", { href: r.url }, r.name), r.title ? ` ${r.title}` : "");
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
        ? `${full(sum(end))} downloads since the first release · python ${compact(sum(end) - end.ts)} · typescript ${compact(end.ts)}`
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

    // the versions with the busiest single week in range, so one that takes
    // off shows up even when the range is long
    function byVersion(rows) {
      const from = days.length - rows.length;
      const named = Object.entries(versions)
        .map(([label, all]) => {
          const values = all.slice(from);
          let week = 0, best = 0;
          values.forEach((n, i) => (best = Math.max(best, (week += n - (values[i - 7] || 0)))));
          return { label, values, best, total: values.reduce((a, n) => a + n, 0) };
        })
        .filter((s) => s.total)
        .sort((a, b) => b.best - a.best)
        .slice(0, VERSION_COLORS.length)
        .sort((a, b) => b.total - a.total);
      // a version keeps its color when the range changes
      for (const v of versionColor.keys()) if (!named.some((s) => s.label === v)) versionColor.delete(v);
      for (const s of named) {
        if (!versionColor.has(s.label)) versionColor.set(s.label, VERSION_COLORS.find((c) => ![...versionColor.values()].includes(c)));
        s.color = versionColor.get(s.label);
      }
      const rest = rows.map((d, i) => sum(d) - named.reduce((a, s) => a + s.values[i], 0));
      const total = rows.reduce((a, d) => a + sum(d), 0);
      const series = [{ label: "everything else", color: "var(--dl-older)", values: rest, total: rest.reduce((a, n) => a + n, 0) }, ...named];
      const pct = (n, of) => `${Math.round((100 * n) / (of || 1))}%`;
      const listed = [...named, series[0]];
      const idle = `${rangeText(rows)} · ${listed.map((s) => `${s.label} ${pct(s.total, total)}`).join(" · ")}`;
      stackChart(chart, {
        label: "Downloads per day by version",
        x: rows.map((d) => d.day),
        series,
        onHover: (i) => {
          if (i == null) return (readout.textContent = idle);
          const d = rows[i];
          readout.textContent = `${day(d.day, { weekday: "short", month: "short", day: "numeric", year: "numeric" })} · ${full(sum(d))} · ${listed.map((s) => `${s.label} ${compact(s.values[i])}`).join(" · ")}`;
        },
      });
      legendSlot.replaceChildren(legend(listed.map((s) => ({ label: s.label, color: s.color, value: compact(s.total) }))));
    }

    paint();
  }

  // stats.json may start earlier than downloads.json; count the gap once
  function preHistory(stats, days) {
    const first = days[0]?.day;
    return stats.daily.filter((d) => d.day < first).reduce((a, d) => a + d.python + (d.typescript || 0), 0);
  }
})();
