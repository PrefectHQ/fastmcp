// The floor's replay: what was open at a moment, and which section it was in.
import assert from "node:assert/strict";
import test from "node:test";

// feed.js reads the records as soon as it loads; there are none here
globalThis.fetch = async () => ({ ok: false, status: 503 });
const { state } = await import("../../triage-floor/site/data.js");
const { floorAt, loadPast } = await import("../../triage-floor/site/past.js");

const at = (day, hour = 0) => Date.UTC(2026, 11, day, hour);
const event = (kind, num, time, more = {}) => ({ id: `${kind}${num}${time}`, kind, num, at: time, title: `item ${num}`, pr: false, actor: "someone", ...more });
const item = (number, more = {}) => ({ number, title: `item ${number}`, pr: false, draft: false, bot: false, labels: [], created: at(1), author: "someone", ...more });
const numbers = (floor) => floor.open.map((x) => x.number).sort();

state.open = new Map([[1, item(1, { labels: ["bug"] })], [3, item(3, { pr: true, created: at(12) })]]);
state.days = [{ day: "2026-12-08", issues: 2, ready: 1, gated: 0, drafts: 1, bots: 0, opened: 7, closed: 7, merged: 0 }, { day: "2026-12-09", issues: 9, ready: 9 }];
state.queue = {
  updatedAt: new Date(at(14)).toISOString(),
  sections: [{ id: "a", groups: ["other"] }, { id: "b", groups: ["merge"] }],
  groups: [{ id: "merge", label: "merge", items: [{ n: 3, since: new Date(at(13)).toISOString() }] }],
  left: [{ n: 3, at: new Date(at(13)).toISOString(), group: "other" }, { n: 1, at: new Date(at(13)).toISOString(), group: "gone" }, { n: 9, at: new Date(at(12, 20)).toISOString(), group: "other" }],
};
state.events = [
  event("opened", 2, at(10)), event("labeled", 1, at(11), { label: "bug" }), event("closed", 2, at(12)),
  event("opened", 3, at(12), { pr: true }), event("updated", 3, at(12, 6), { pr: true }),
];
state.loadedAt.events = 1;
await loadPast();
const groupOf = (floor, n) => floor.groups.find((g) => g.items.some((i) => i.n === n)).id;

test("a moment shows what was open then, as it was then", () => {
  const floor = floorAt(at(11, -1));
  assert.deepEqual(numbers(floor), [1, 2]);
  assert.deepEqual(floor.open.find((x) => x.number === 1).labels, []);
  assert.deepEqual(numbers(floorAt(at(12, 1))), [1, 3]);
  assert.equal(floorAt(at(12, 1)).open.find((x) => x.number === 3).draft, true);
  assert.equal(floorAt(at(12, 7)).open.find((x) => x.number === 3).draft, false);
});

test("an item is in the group it left next, or the one it has been in since", () => {
  assert.equal(groupOf(floorAt(at(12, 23)), 3), "other");
  assert.equal(groupOf(floorAt(at(13, 12)), 3), "merge");
});

test("what left a group says nothing about before the departures were kept", () => {
  assert.equal(groupOf(floorAt(at(12, 7)), 3), "then-ready");
});

test("where the records don't say, the group says so", () => {
  const group = floorAt(at(12, 12)).groups.find((g) => g.items.some((i) => i.n === 1));
  assert.equal(group.id, "then-issues");
  assert.match(group.note, /records don't say/);
});

test("a pull request closed as a draft was one", () => {
  state.events = [...state.events, event("drafted", 4, at(12), { pr: true }), event("closed", 4, at(13), { pr: true })];
  assert.equal(floorAt(at(12, 12)).open.find((x) => x.number === 4).draft, true);
});

test("an event that comes in during a replay doesn't change the past", () => {
  const before = numbers(floorAt(at(12, 12)));
  state.open = new Map([[3, state.open.get(3)], [5, item(5)]]);
  state.events = [...state.events, event("closed", 1, at(15)), event("opened", 5, at(15))];
  assert.deepEqual(numbers(floorAt(at(12, 12))), before);
});

test("before item-level events, a day shows how it began, without names", () => {
  const { days } = state; state.days = [];
  assert.equal(floorAt(at(9, 12)).blank, true);
  state.days = days;
  const floor = floorAt(at(9, 12));
  assert.equal(floor.blank, false);
  assert.equal(floor.open.length, 4);
  assert.ok(floor.open.every((x) => x.number < 0));
  assert.equal(floor.open.filter((x) => x.pr).length, 2);
});
