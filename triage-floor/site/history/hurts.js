// Where it hurts: every open item sits in one group that says who acts next and
// what they have to do (fastmcp scripts/triage_floor_queue.py writes the
// io.prefect.triage.floor.queue record). This board shows those groups as they
// are, biggest pain first, with the oldest items named, so nothing needs a
// hover or a click to read.

import { state } from "../data.js";

const GH = "https://github.com/PrefectHQ/fastmcp";
export const OWNER = {
  maintainer: { word: "maintainer", c: "#f2c14e" },
  triage: { word: "triage", c: "#8fb7ff" },
  contributor: { word: "contributor", c: "#7fd69a" },
  follows: { word: "no action", c: "#7f8f8a" },
};
const esc = (s) => String(s).replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);
const age = (ms) => (ms < 864e5 ? `${Math.max(1, Math.round(ms / 36e5))}h` : `${Math.floor(ms / 864e5)}d`);

// totals by owner, for the headline
export function owners(q) {
  const out = { maintainer: 0, triage: 0, contributor: 0, follows: 0 };
  for (const g of q?.groups || []) out[g.owner] = (out[g.owner] || 0) + g.items.length;
  return out;
}

// the headline: how much waits on a maintainer, and the oldest of it
export function headline(q, now) {
  const o = owners(q);
  const mine = (q.groups || []).filter((g) => g.owner === "maintainer").flatMap((g) => g.items);
  const oldest = mine.reduce((a, i) => (!a || i.since < a.since ? i : a), null);
  const old = mine.filter((i) => now - Date.parse(i.since) > 7 * 864e5).length;
  return {
    state: !o.maintainer ? "good" : old ? "warn" : "idle",
    word: `${o.maintainer} waiting on a maintainer`,
    why: [`${old} of them over a week`, `${o.triage} on triage`, `${o.contributor} on contributors`].join(" · "),
    oldest,
  };
}

const row = (g, max, now) => {
  const ow = OWNER[g.owner] || OWNER.maintainer;
  const items = g.items.slice(0, 3).map((i) => {
    const it = state.open.get(i.n);
    const url = it?.url || `${GH}/issues/${i.n}`;
    return `<a href="${esc(url)}" target="_blank" rel="noopener" title="${esc(it?.title || "")}"><b>#${i.n}</b> ${age(now - Date.parse(i.since))}</a>`;
  }).join("");
  const more = g.items.length > 3 ? `<span class="hr-more">+${g.items.length - 3}</span>` : "";
  return `<li class="hr" data-owner="${esc(g.owner)}" style="--c:${ow.c}">`
    + `<span class="hr-n">${g.items.length}</span>`
    + `<span class="hr-bar"><i style="width:${Math.max(3, (100 * g.items.length) / max).toFixed(1)}%"></i></span>`
    + `<span class="hr-label">${esc(g.label)}</span>`
    + `<span class="hr-act"><em>${esc(ow.word)}</em> ${esc(g.action)}</span>`
    + `<span class="hr-items">${items}${more}</span></li>`;
};

let expanded = false;
// the board starts folded to one line on every screen so the town stays in view;
// the choice to open it sticks across visits
const KEY = "floor.groups.open";
let open = (() => { try { return localStorage.getItem(KEY) === "1"; } catch { return false; } })();
export function renderBoard(el, q, now, hidden) {
  if (!el) return;
  if (hidden || !q?.groups?.length) { el.hidden = true; el.dataset.html = ""; return; }
  const groups = q.groups.filter((g) => g.items.length);
  const max = Math.max(...groups.map((g) => g.items.length));
  const o = owners(q);
  const legend = Object.entries(OWNER).filter(([k]) => o[k]).map(([k, v]) => `<span style="--c:${v.c}"><i></i>${esc(v.word)} <b>${o[k]}</b></span>`).join("");
  const updated = Date.parse(q.updatedAt);
  const html = `<div class="hb-sum"><div class="hb-legend">${legend}</div>`
    + `<button type="button" class="hb-fold" aria-expanded="${open}">${open ? "hide groups" : `show ${groups.length} groups`}</button></div>`
    + `<div class="hb-body">`
    + `<ol class="hb-rows${expanded ? " open" : ""}">${groups.map((g) => row(g, max, now)).join("")}</ol>`
    + `<p class="hb-foot"><button type="button" class="hb-toggle">${expanded ? "fewer groups" : `all ${groups.length} groups`}</button>`
    + `<span>every open item counts once · days are how long it has waited in its group · checked ${age(now - updated)} ago</span></p></div>`;
  el.hidden = false;
  el.classList.toggle("folded", !open);
  if (el.dataset.html === html) return;
  el.dataset.html = html;
  el.innerHTML = html;
  el.querySelector(".hb-toggle").addEventListener("click", () => { expanded = !expanded; el.dataset.html = ""; renderBoard(el, q, Date.now(), false); });
  el.querySelector(".hb-fold").addEventListener("click", () => {
    open = !open;
    try { localStorage.setItem(KEY, open ? "1" : "0"); } catch {}
    el.dataset.html = ""; renderBoard(el, q, Date.now(), false);
  });
}
