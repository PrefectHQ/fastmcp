#!/usr/bin/env node
/**
 * Cost numbers for a visual test run: how many pages and screenshots, how many PNG bytes, how long
 * it took, and what the upload sent.
 *
 *   node scripts/cogs.mjs collect --out stats.json [--results test-results] [--shard 1/3]
 *        [--capture-seconds N] [--upload-log upload.log] [--upload-seconds N]
 *   node scripts/cogs.mjs combine stats-1.json stats-2.json ...
 *
 * `collect` reads one run's screenshots (the PNGs that have a visualtests sidecar) and writes their
 * numbers as JSON; `combine` merges the JSON of every shard. Both print a Markdown report, and
 * append it to $GITHUB_STEP_SUMMARY when that is set.
 */
import { appendFileSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { docsPages } from "../pages.mjs";

const SIDECAR = ".png.visualtests.json";

/** @param {string} dir @returns {string[]} */
function sidecars(dir) {
	/** @type {string[]} */
	const out = [];
	for (const entry of readdirSync(dir, { withFileTypes: true, recursive: true })) {
		if (entry.isFile() && entry.name.endsWith(SIDECAR)) out.push(join(entry.parentPath, entry.name));
	}
	return out.sort();
}

/** @param {string} log */
function parseUpload(log) {
	// "Uploading 12 of 143 images in 1 pack(s)": only images the service doesn't already have are sent.
	const uploading = [...log.matchAll(/Uploading (\d+) of (\d+) images in (\d+) pack/g)].map((m) => ({
		sent: Number(m[1]),
		of: Number(m[2]),
		packs: Number(m[3]),
	}));
	// "Build #7 changes_requested (1 changed, 0 added, 0 removed, 142 unchanged)"
	const build = /Build #(\d+) ([a-z_]+)(?::[^(]*)? \((\d+) changed, (\d+) added, (\d+) removed, (\d+) unchanged\)/.exec(log);
	const error = /^error: (.*)$/m.exec(log)?.[1];
	if (!uploading.length && !build) return { error: error ?? "no result in the upload log" };
	return {
		images_sent: uploading.reduce((sum, u) => sum + u.sent, 0),
		images_registered: uploading.reduce((sum, u) => sum + u.of, 0),
		packs: uploading.reduce((sum, u) => sum + u.packs, 0),
		build: build
			? {
					number: Number(build[1]),
					status: build[2],
					changed: Number(build[3]),
					added: Number(build[4]),
					removed: Number(build[5]),
					unchanged: Number(build[6]),
				}
			: null,
	};
}

/** @param {number[]} sorted @param {number} p */
function percentile(sorted, p) {
	if (!sorted.length) return 0;
	return sorted[Math.min(sorted.length - 1, Math.ceil((p / 100) * sorted.length) - 1)];
}

/** @param {number} n */
function bytes(n) {
	if (n >= 1024 ** 3) return `${(n / 1024 ** 3).toFixed(2)} GiB`;
	if (n >= 1024 ** 2) return `${(n / 1024 ** 2).toFixed(2)} MiB`;
	if (n >= 1024) return `${(n / 1024).toFixed(1)} KiB`;
	return `${n} B`;
}

/** @param {any[]} runs */
function report(runs) {
	const shots = runs.flatMap((run) => run.screenshots).sort((a, b) => a.bytes - b.bytes);
	const sizes = shots.map((s) => s.bytes);
	const total = sizes.reduce((sum, n) => sum + n, 0);
	const pixels = shots.reduce((sum, s) => sum + s.width * s.height, 0);
	const tallest = shots.reduce((best, s) => (s.height > (best?.height ?? 0) ? s : best), undefined);
	const unstable = shots.filter((s) => s.unstable).map((s) => s.name);
	const max = (/** @type {string} */ key) => Math.max(0, ...runs.map((run) => run[key] ?? 0));
	const uploads = runs.map((run) => run.upload).filter((u) => u && !u.error);
	const failures = [...new Set(runs.map((run) => run.upload?.error).filter(Boolean))];
	const builds = uploads.map((u) => u.build).filter(Boolean);
	// Every shard reports the same build; the last one to finish has its final counts.
	const build = builds.find((b) => b.status !== "pending") ?? builds[0];
	const started = Math.min(...runs.map((run) => run.started_at ?? Infinity));
	const finished = Math.max(...runs.map((run) => run.finished_at ?? 0));

	const rows = [
		["Pages selected", String(runs[0].pages)],
		["Screenshots taken", String(shots.length)],
		["Shards", String(runs.length)],
		["Total PNG bytes", `${bytes(total)} (${total.toLocaleString("en-US")} B)`],
		["Mean / median / p95 PNG", `${bytes(Math.round(total / (shots.length || 1)))} / ${bytes(percentile(sizes, 50))} / ${bytes(percentile(sizes, 95))}`],
		["Smallest / largest PNG", `${bytes(sizes[0] ?? 0)} / ${bytes(sizes.at(-1) ?? 0)}`],
		["Total pixels", `${(pixels / 1e6).toFixed(1)} MP`],
		["Tallest page", tallest ? `${tallest.name} (${tallest.width}×${tallest.height})` : "-"],
		["Unstable (two captures differed)", unstable.length ? unstable.join(", ") : "none"],
		["Capture time (slowest shard)", `${max("capture_seconds")} s`],
		["Upload time (slowest shard)", `${max("upload_seconds")} s`],
	];
	if (Number.isFinite(started) && finished) rows.push(["Wall time (first start to last finish)", `${Math.round(finished - started)} s`]);
	if (uploads.length) {
		const sent = uploads.reduce((acc, u) => acc + u.images_sent, 0);
		const registered = uploads.reduce((acc, u) => acc + u.images_registered, 0);
		rows.push(["Images sent / registered", `${sent} / ${registered} (${registered - sent} already stored)`]);
		rows.push(["Packs uploaded", String(uploads.reduce((acc, u) => acc + u.packs, 0))]);
	}
	if (failures.length) rows.push(["Upload failed", failures.join("; ")]);
	if (build) {
		rows.push([
			"visualtests build",
			`#${build.number} ${build.status}: ${build.changed} changed, ${build.added} added, ${build.removed} removed, ${build.unchanged} unchanged`,
		]);
	}

	const largest = shots.slice(-5).reverse();
	return [
		"## Docs visual tests: run numbers",
		"",
		"| | |",
		"| --- | --- |",
		...rows.map(([k, v]) => `| ${k} | ${v} |`),
		"",
		"<details><summary>Five largest screenshots</summary>",
		"",
		"| Screenshot | Size | Bytes |",
		"| --- | --- | --- |",
		...largest.map((s) => `| ${s.name} | ${s.width}×${s.height} | ${bytes(s.bytes)} |`),
		"",
		"</details>",
		"",
	].join("\n");
}

function emit(/** @type {string} */ markdown) {
	process.stdout.write(markdown);
	if (process.env.GITHUB_STEP_SUMMARY) appendFileSync(process.env.GITHUB_STEP_SUMMARY, markdown);
}

const [command, ...rest] = process.argv.slice(2);
if (command === "collect") {
	const { values } = parseArgs({
		args: rest,
		options: {
			results: { type: "string", default: "test-results" },
			out: { type: "string" },
			shard: { type: "string" },
			"capture-seconds": { type: "string" },
			"upload-log": { type: "string" },
			"upload-seconds": { type: "string" },
			"started-at": { type: "string" },
		},
	});
	const screenshots = sidecars(values.results).map((path) => {
		const sidecar = JSON.parse(readFileSync(path, "utf8"));
		const png = path.slice(0, -".visualtests.json".length);
		const head = readFileSync(png).subarray(16, 24);
		return {
			name: sidecar.name,
			bytes: statSync(png).size,
			width: head.readUInt32BE(0),
			height: head.readUInt32BE(4),
			unstable: sidecar.unstable === true,
		};
	});
	/** @type {string | undefined} */
	let log;
	try {
		log = values["upload-log"] ? readFileSync(values["upload-log"], "utf8") : undefined;
	} catch {
		log = undefined;
	}
	const run = {
		shard: values.shard ?? "1/1",
		pages: docsPages().length,
		capture_seconds: Number(values["capture-seconds"] ?? 0),
		upload_seconds: Number(values["upload-seconds"] ?? 0),
		started_at: values["started-at"] ? Number(values["started-at"]) : undefined,
		finished_at: Math.round(Date.now() / 1000),
		upload: log === undefined ? null : parseUpload(log),
		screenshots,
	};
	if (values.out) writeFileSync(values.out, `${JSON.stringify(run, null, "\t")}\n`);
	emit(report([run]));
} else if (command === "combine") {
	emit(report(rest.map((path) => JSON.parse(readFileSync(path, "utf8")))));
} else {
	process.stderr.write("usage: cogs.mjs collect --out stats.json [options] | cogs.mjs combine <stats.json>...\n");
	process.exit(2);
}
