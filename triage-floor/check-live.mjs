// Opens the live floor the way a person does and fails if it shows old news.
// It compares the page with GitHub rather than with a clock, so a quiet night
// passes and a missed event doesn't. Needs playwright, and GH_TOKEN for the
// API's rate limit. URL= points it at another build.
import { chromium } from "playwright";

const PAGE = process.env.URL || "https://sites.wisp.place/fastmcp-triage.prefect.io/triage-floor/";
const RECORDS = "https://pds.prefect.io/xrpc/com.atproto.repo.getRecord?repo=did:plc:p4mkz4tnb5fd5oulmwug2e4n&rkey=prefecthq.fastmcp&collection=io.prefect.triage.floor.";
const MIN = 60e3;
const GRACE = 15 * MIN; // a webhook delivery, and GitHub's own lag
const SNAPSHOT = 90 * MIN; // written twice an hour; scheduled runs have landed 47 minutes apart
const JOBS = 90 * MIN;
const ago = (t) => `${Math.round((Date.now() - t) / MIN)} minutes ago`;
const problems = [];

const github = async (path) => {
  const res = await fetch(`https://api.github.com/repos/PrefectHQ/fastmcp/${path}`, { headers: process.env.GH_TOKEN ? { authorization: `Bearer ${process.env.GH_TOKEN}` } : {} });
  if (!res.ok) throw new Error(`GitHub answered ${res.status} for ${path}`);
  return res.json();
};
// what the "latest" tab must know about: the newest item opened and the newest comment by a person
const settled = (x) => Date.parse(x.created_at) < Date.now() - GRACE;
const [items, comments] = await Promise.all([
  github("issues?state=all&sort=created&direction=desc&per_page=50"),
  github("issues/comments?sort=created&direction=desc&per_page=100"),
]);
const expected = [items.find(settled), comments.find((c) => settled(c) && c.user?.type === "User")].filter(Boolean)
  .map((x) => ({ at: Date.parse(x.created_at), url: x.html_url })).sort((a, b) => b.at - a.at)[0];
if (!expected) throw new Error("GitHub returned nothing to compare with");

const browser = await chromium.launch();
try {
  const page = await browser.newPage({ viewport: { width: 390, height: 844 }, reducedMotion: "reduce" });
  page.on("pageerror", (e) => problems.push(`the page threw: ${e.message}`));
  await page.goto(`${PAGE}?d=latest:`);
  const newest = await page.waitForSelector("#pane [data-at]", { timeout: 90e3 }).then((el) => el.getAttribute("data-at")).then(Number, () => 0);
  if (!newest) problems.push('the "latest" tab never showed an event');
  else if (newest < expected.at - MIN) problems.push(`"latest" stops ${ago(newest)}, but GitHub has ${expected.url} from ${ago(expected.at)}`);
  else console.log(`latest: shows ${ago(newest)}; GitHub's newest is ${ago(expected.at)}`);
  const written = Date.parse(await page.getAttribute("#sub time", "datetime", { timeout: 5e3 }).catch(() => ""));
  if (!(Date.now() - written < SNAPSHOT)) problems.push(`the header's counts are from ${written ? ago(written) : "nowhere"}`);
  else console.log(`header: written ${ago(written)}`);
} finally {
  await browser.close();
}

for (const [name, limit] of [["queue", SNAPSHOT], ["jobs", JOBS]]) {
  const res = await fetch(RECORDS + name);
  const body = await res.json();
  // the jobs record starts with PrefectHQ/fastmcp#7561; until then it's a warning, not a failure
  if (name === "jobs" && body.error === "RecordNotFound") { console.log("::warning::no job status: nothing publishes it yet"); continue; }
  const at = Date.parse(body.value?.updatedAt);
  if (!(Date.now() - at < limit)) problems.push(`the ${name} record is from ${at ? ago(at) : `nowhere (${res.status})`}`);
  else console.log(`${name}: written ${ago(at)}`);
}

for (const p of problems) console.log(`::error::stale floor: ${p}`);
process.exit(problems.length ? 1 : 0);
