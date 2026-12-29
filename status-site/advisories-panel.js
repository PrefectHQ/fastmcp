// published security advisories per month, by severity. Reads the
// io.prefect.security.advisory records on the PDS, never GitHub.
(() => {
  const { el, day, stackChart, legend, tile, panelShell, listRecords } = ReleaseSite.kit;

  const SEVERITIES = ["critical", "high", "medium", "low"];
  const COLORS = Object.fromEntries(SEVERITIES.map((s) => [s, `var(--sev-${s})`]));
  const FULL_DATE = { month: "short", day: "numeric", year: "numeric" };
  // Chicago time, like the rest of the page
  const monthOf = (t) => new Date(t).toLocaleDateString("en-CA", { timeZone: "America/Chicago" }).slice(0, 7);
  const monthName = (month, opts = { month: "long", year: "numeric" }) => day(`${month}-15`, opts);
  const plural = (n) => `${n} ${n === 1 ? "advisory" : "advisories"}`;

  // every month from the first advisory to now, so quiet months show as gaps
  function monthsBetween(first, last) {
    const out = [];
    let [y, m] = first.split("-").map(Number);
    for (let key = first; key <= last; ) {
      out.push(key);
      if (++m > 12) (m = 1), y++;
      key = `${y}-${String(m).padStart(2, "0")}`;
    }
    return out;
  }

  function packagesOf(advisory) {
    const names = (advisory.packages || []).map((p) => p.name?.toLowerCase()).filter(Boolean);
    return [...new Set(names)].join(", ");
  }

  ReleaseSite.register("advisories", (host, { cfg }, opts) => {
    let drawn;
    let open = false;
    const load = async () => {
      try {
        const records = await listRecords(cfg, opts.collection);
        const advisories = records
          .map((r) => r.value)
          .filter((a) => a.repo === opts.repo && !a.withdrawnAt)
          .sort((a, b) => b.publishedAt.localeCompare(a.publishedAt));
        const version = JSON.stringify(advisories) + monthOf(Date.now());
        if (version === drawn) return;
        open = host.querySelector("details")?.open ?? open;
        draw(host, advisories, open);
        drawn = version;
      } catch (err) {
        // keep the last good chart up when a reload fails
        if (!drawn) host.replaceChildren(el("p", { class: "notice" }, `security advisories: ${err.message}`));
      }
    };
    setInterval(load, 3600000);
    document.getElementById("refresh")?.addEventListener("click", load);
    return load();
  });

  function draw(host, advisories, open) {
    if (!advisories.length) return host.replaceChildren();
    const severities = [...SEVERITIES];
    if (advisories.some((a) => !SEVERITIES.includes(a.severity))) severities.push("unrated");
    const severityOf = (a) => (SEVERITIES.includes(a.severity) ? a.severity : "unrated");
    const colorOf = (s) => COLORS[s] || "var(--dim)";
    const count = (rows, s) => rows.filter((a) => severityOf(a) === s).length;
    const parts = (rows) =>
      severities.filter((s) => count(rows, s)).map((s) => `${count(rows, s)} ${s}`).join(" · ");

    const now = monthOf(Date.now());
    const months = monthsBetween(monthOf(advisories[advisories.length - 1].publishedAt), now);
    const byMonth = new Map(months.map((m) => [m, []]));
    for (const a of advisories) byMonth.get(monthOf(a.publishedAt))?.push(a);
    const thisMonth = byMonth.get(now);
    const newest = advisories[0];

    const { section } = panelShell("security-advisories", "published security advisories", "per month, by severity");
    const chart = el("div", { class: "chart-container" });
    const readout = el("div", { class: "readout", "aria-live": "polite" });
    const idle = `${plural(advisories.length)} since ${monthName(months[0])} · ${parts(advisories)}`;
    const list = el("div", {}, advisories.map((a) =>
      el("div", { class: "work-row advisory-row" },
        el("span", {}, el("i", { class: "key", style: `background:${colorOf(severityOf(a))}` }), severityOf(a)),
        el("p", {}, el("a", { href: a.url }, a.summary), el("small", {}, [packagesOf(a), a.cveId].filter(Boolean).join(" · "))),
        el("span", { class: "state" }, day(a.publishedAt, FULL_DATE)))));
    section.append(
      el("div", { class: "totals" },
        tile("published", String(advisories.length), `since ${monthName(months[0], { month: "short", year: "numeric" })}`, "", "Every security advisory published on PrefectHQ/fastmcp, for every library in the repository."),
        tile(monthName(now, { month: "long" }).toLowerCase(), String(thisMonth.length), "this month so far", "", "Advisories published this calendar month, Chicago time."),
        tile("newest", day(newest.publishedAt), `${severityOf(newest)} severity`, "", newest.summary)),
      chart,
      legend(severities.map((s) => ({ label: s, color: colorOf(s), value: String(count(advisories, s)) }))),
      readout,
      el("details", { open }, el("summary", {}, "every advisory, newest first"), list));
    host.replaceChildren(section);

    stackChart(chart, {
      kind: "bars",
      label: "Published security advisories per month by severity",
      x: months,
      xFormat: (m) => monthName(m, { month: "short", year: "2-digit" }),
      series: severities.map((s) => ({ key: s, label: s, color: colorOf(s), values: months.map((m) => count(byMonth.get(m), s)) })),
      onHover: (i) => {
        if (i == null) return (readout.textContent = idle);
        const rows = byMonth.get(months[i]);
        readout.textContent = [monthName(months[i]), plural(rows.length), parts(rows)].filter(Boolean).join(" · ");
      },
    });
  }
})();
