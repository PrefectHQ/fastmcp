"""The daily fix batch, a scheduled plan that prepares library fixes for one yes.

    gather -> judge (agent, once per PR) -> sort -> prove (once per PR)
        -> collect -> compose -> deliver

The plan is built in `plans.py`; every step here is one of its code nodes. Nothing
in it merges, comments on or labels a PR.
"""

from __future__ import annotations

import os
import re
import subprocess
import tempfile
import time
from collections.abc import Callable, Iterable
from datetime import UTC, datetime, timedelta
from pathlib import Path

from pydantic import ValidationError

from flows import settings
from flows.backlog import MAINTAINERS, bundle, is_bot, security_related
from flows.github import (
    REPOSITORY,
    GitHub,
    directly_addresses,
    hold_reason,
    labels_of,
    referenced_issues,
)
from flows.plans import (
    FixVerdict,
    digest,
    language_of_test_file,
    languages,
    read_feedback,
)
from flows.settings import FixBatchConfig

# The PR reviewer answers "is this change correct?" and finds nothing wrong with most
# of what it reads. A maintainer saying yes to a batch needs three more things, and
# used to dig for them by hand on every item:
#
# - do we want it? `judge` applies the review-pr skill's "who hits this in supported
#   use" test and argues against the change. User error and fixes not worth carrying
#   come out of the batch and are listed on their own.
# - is it true? The judge writes its own test of the behavior. `prove` runs that test
#   on main and on the PR: it has to fail on main and pass on the PR, whatever the
#   judge claimed. Code decides this, not an agent.
# - does the lot work together? `compose` merges every proven PR onto today's main and
#   runs their tests as one.
#
# An item reaches the batch only by passing every step. Anything missing, failed or
# unreadable keeps it out, with the reason.
#
# This is the only place that asks whether we want a ready fix. The backlog pass skips
# what `why_not` lets through. The batch isn't posted from here: the morning digest
# (`digest.py`) opens with it, and the floor's queue sorts PRs by the item records.

ROOT = f"repos/{REPOSITORY}"
FLOW = "fastmcp-fix-batch"
ITEM_TYPE = "fastmcp-fix-batch-item"
SUMMARY_KEY = "fastmcp-fix-batch"
LATEST_KEY = "fastmcp-fix-batch-latest"
# Bump to judge every PR again after changing what the judge is asked.
POLICY = 2
REVISIT = timedelta(days=14)
LIBRARY = (
    "fastmcp_slim/",
    "fastmcp_tasks/",
    "fastmcp_events/",
    "fastmcp_remote/",
    "ts/src/",
    "go/",
    "rust/crates/",
    "zig/src/",
)
# What compiles all of a compiled library, where its tests alone wouldn't.
COMPILE = {
    "go": ["go", "vet", "./..."],
    "rust": ["cargo", "check", "--locked", "--workspace", "--all-targets"],
}
NOT_FIXES = frozenset({"enhancement", "feature", "breaking change", "proposal"})
GATE_CHECK = "check-issue-link"
GATE_BYPASS = "bypass-issue-check"
PASSING = frozenset({"success", "skipped", "neutral"})
# The labelers' jobs (label-pr-type.yml). They fail when GitHub or the model does, and
# say nothing about the code.
LABELERS = frozenset({"label", "language", "format"})
STRIPPED = {
    "user_error": "User error, not a FastMCP bug",
    "not_worth_it": "Real, but not worth carrying",
    "needs_decision": "Needs your call",
    "needs_work": "Needs changes first",
    "unproven": "Couldn't be proven",
}

Read = Callable[[str], object]


# --- gather ----------------------------------------------------------------------


def review_outcome(reviews: list[dict], reviewer: str, number: int, head: str) -> str:
    """What the reviewer's newest review says about this exact head."""
    from flows.pr_review import review_state

    mine = [r for r in reviews if (r.get("user") or {}).get("login") == reviewer]
    if not mine:
        return "missing"
    latest = max(mine, key=lambda review: review["id"])
    if latest.get("commit_id") != head:
        return "stale"
    body = latest.get("body") or ""
    if feedback := read_feedback(body, number, head):
        return str(feedback["outcome"])
    return review_state(body)[1] or "unreadable"


def changes_requested(reviews: list[dict]) -> str | None:
    """A person whose latest verdict on the PR asks for changes."""
    latest: dict[str, str] = {}
    for review in sorted(reviews, key=lambda r: r["id"]):
        if not is_bot(review.get("user")) and review.get("state") in (
            "APPROVED",
            "CHANGES_REQUESTED",
            "DISMISSED",
        ):
            latest[review["user"]["login"]] = review["state"]
    return next((who for who, s in latest.items() if s == "CHANGES_REQUESTED"), None)


def ci_problem(runs: list[dict], labels: set[str]) -> str | None:
    """Why CI doesn't vouch for this head, or None."""
    latest: dict[str, dict] = {}
    for run in sorted(runs, key=lambda r: r["id"]):
        latest[run["name"]] = run
    if not any(
        run.get("conclusion") == "success"
        # CI's reusable workflows put their own name first: "Python / Tests: ...",
        # "Go / test (...)".
        and re.match(r"(TS )?tests?\b", name.split(" / ")[-1], re.IGNORECASE)
        for name, run in latest.items()
    ):
        return "its tests never ran on the latest commit"
    for name, run in latest.items():
        if name == GATE_CHECK and GATE_BYPASS in labels:
            continue
        if name in LABELERS:
            continue
        outcome = run.get("conclusion") or run.get("status")
        if outcome not in PASSING:
            return f"CI isn't green ({name}: {outcome})"
    return None


def out_of_scope(pull: dict, config: FixBatchConfig) -> str | None:
    """Why this PR isn't a ready library fix, from the PR alone."""
    if is_bot(pull.get("user")):
        return "opened by a bot"
    if pull["base"]["ref"] != "main":
        return "not based on main"
    if pull["number"] in config.parked:
        return f"parked: {config.parked[pull['number']]}"
    if security_related(pull):
        return "looks like security work, which never goes in a batch"
    if why := hold_reason(pull):
        return why
    if found := labels_of(pull) & NOT_FIXES:
        return f"labeled {sorted(found)[0]}, not a fix"
    return None


def is_library_code(path: str) -> bool:
    """Whether a changed file ships. Go and Zig keep tests and docs beside the code."""
    return (
        path.startswith(LIBRARY)
        and not path.endswith(".md")
        and language_of_test_file(path) is None
    )


def not_ready(
    pull: dict, files: list[dict], reviews: list[dict], runs: list[dict], reviewer: str
) -> str | None:
    """Why this fix can't be judged yet, from its files, reviews and CI."""
    if not any(is_library_code(f["filename"]) for f in files):
        return "doesn't change library code"
    if pull.get("mergeable") is False:
        return "conflicts with main"
    if why := ci_problem(runs, labels_of(pull)):
        return why
    if who := changes_requested(reviews):
        return f"{who} asked for changes"
    outcome = review_outcome(reviews, reviewer, pull["number"], pull["head"]["sha"])
    if outcome != "no_findings":
        return f"adversarial review of the latest commit: {outcome.replace('_', ' ')}"
    return None


def why_not(
    read: Read,
    pages: Callable[[str], list[dict]],
    number: int,
    config: FixBatchConfig,
    reviewer: str,
) -> str | None:
    """Why an open PR isn't a library fix ready to be judged, or None when it is."""
    pull = read(f"{ROOT}/pulls/{number}")
    assert isinstance(pull, dict)
    if why := out_of_scope(pull, config):
        return why
    # GitHub works out whether a PR merges only after someone asks, and says null until
    # then. Still null after this, `compose` finds out by merging it.
    for _ in range(3):
        if pull.get("mergeable") is not None:
            break
        time.sleep(3)
        pull = read(f"{ROOT}/pulls/{number}")
        assert isinstance(pull, dict)
    checks = read(f"{ROOT}/commits/{pull['head']['sha']}/check-runs?per_page=100")
    assert isinstance(checks, dict)
    return not_ready(
        pull,
        pages(f"{ROOT}/pulls/{number}/files"),
        pages(f"{ROOT}/pulls/{number}/reviews"),
        checks["check_runs"],
        reviewer,
    )


def credit(read: Read, pull: dict) -> list[str]:
    """Who reported what this PR fixes, when it wasn't its author or a maintainer.
    The merge commit has to name them."""
    body = pull.get("body") or ""
    found = []
    for number in referenced_issues(body):
        issue = (
            read(f"{ROOT}/issues/{number}")
            if directly_addresses(body, number)
            else None
        )
        if (
            isinstance(issue, dict)
            and not is_bot(issue.get("user"))
            and issue.get("author_association") not in MAINTAINERS
            and issue["user"]["login"] != pull["user"]["login"]
        ):
            found.append(issue["user"]["login"])
    return sorted(set(found))


def reusable(record: dict | None, head: str, now: datetime) -> bool:
    """Whether an earlier verdict still stands. One whose run broke never does."""
    return bool(
        record
        and not record.get("broke")
        and record.get("head_sha") == head
        and record.get("policy") == POLICY
        and datetime.fromisoformat(record["at"]) > now - REVISIT
    )


def gather(limit: int, numbers: list[int]) -> dict:
    """Every open PR that is a ready library fix, and why each other one isn't.

    `numbers` judges just those PRs, again if need be, and keeps the earlier verdicts on
    the rest; the readiness checks still apply.
    """
    from flows import instructions
    from flows.runtime import secret_sync

    current = settings.load()
    config, reviewer = current.fix_batch, current.reviewer
    github = GitHub(secret_sync("fastmcp-triage-gh-token"))
    read, pages = github.request, github.pages
    now = datetime.now(UTC)
    main = read(f"{ROOT}/commits/main")
    assert isinstance(main, dict)
    records = latest_items()
    candidates: list[dict] = []
    kept: list[dict] = []
    out: list[dict] = []
    waiting = 0
    # Oldest first: a fix that has been ready longest is judged first.
    for listed in pages(f"{ROOT}/pulls?state=open&sort=created&direction=asc"):
        number, head = listed["number"], listed["head"]["sha"]
        why = out_of_scope(listed, config) or why_not(
            read, pages, number, config, reviewer
        )
        if why is not None:
            out.append({"number": number, "title": listed["title"], "why": why})
            continue
        if number not in numbers and reusable(records.get(number), head, now):
            kept.append(records[number])
            continue
        if len(candidates) >= limit or (numbers and number not in numbers):
            waiting += 1
            continue
        issue = read(f"{ROOT}/issues/{number}")
        assert isinstance(issue, dict)
        candidates.append(
            {
                "number": number,
                "head_sha": head,
                "base_sha": main["sha"],
                "title": listed["title"],
                "author": listed["user"]["login"],
                "credit": credit(read, listed),
                "evidence": bundle(read, pages, issue, None, []),
            }
        )
    return {
        "candidates": candidates,
        "instructions": instructions.load(read, main["sha"])["fix_batch_instructions"],
        "pool": {
            "main_sha": main["sha"],
            "at": now.isoformat(),
            "kept": kept,
            "out": out,
            "waiting": waiting,
        },
    }


# --- sort ------------------------------------------------------------------------


def own_run() -> dict:
    """This plan run's live snapshot. A code node isn't told its run, so take the one
    run of this flow that is going, and refuse to guess between two."""
    from flows.runtime import api

    flow = api("GET", f"/flows/name/{FLOW}")
    running = api(
        "POST",
        "/flow_runs/filter",
        {
            "flows": {"id": {"any_": [flow["id"]]}},
            "flow_runs": {"state": {"type": {"any_": ["RUNNING"]}}},
        },
    )
    if len(running) != 1:
        raise RuntimeError(f"Expected one running {FLOW} run, found {len(running)}")
    return api("GET", f"/flow_runs/{running[0]['id']}/execution-plan")


def finished_items(
    results: dict | None, items: list[dict], step: str, output: str
) -> dict[int, dict]:
    """What a mapped step returned for each PR. When one PR's item fails, the step
    fails as a whole and hands on nothing, so read the finished ones one by one."""
    from flows.runtime import api

    if results is not None:
        return {int(key): value for key, value in results.items()}
    if not items:
        return {}
    run = own_run()
    (node,) = [n for n in run["nodes"] if n["node"] == step]
    path = f"/flow_runs/{run['snapshot']['flow_run_id']}/execution-plan/activations"
    return {
        int(item["key"]): api("GET", f"{path}/{item['activation_id']}/outputs/{output}")
        for item in node.get("items") or []
        if item["status"] == "completed"
    }


def item_record(candidate: dict, status: str, why: str, **details: object) -> dict:
    return {
        **{k: candidate[k] for k in ("number", "head_sha", "title", "author")},
        "credit": candidate.get("credit") or [],
        "status": status,
        "why": why,
        "policy": POLICY,
        "at": datetime.now(UTC).isoformat(),
        **details,
    }


def sort_verdicts(
    candidates: list[dict], results: dict[int, dict]
) -> tuple[list[dict], list[dict]]:
    """(PRs to prove, records of the ones the judge took out)."""
    work, stripped = [], []
    for candidate in candidates:
        number = candidate["number"]
        if number not in results:
            why = "its review didn't pass Prefect Cloud's checks or didn't finish"
            stripped.append(item_record(candidate, "unproven", why, broke=True))
            continue
        try:
            verdict = FixVerdict.model_validate(results[number])
        except ValidationError as error:
            why = f"its review was incomplete: {error.errors()[0]['msg']}"
            stripped.append(item_record(candidate, "unproven", why))
            continue
        if (verdict.number, verdict.head_sha) != (number, candidate["head_sha"]):
            why = "its review was of another commit"
            stripped.append(item_record(candidate, "unproven", why))
            continue
        said = verdict.model_dump(mode="json")
        if verdict.verdict != "ship":
            stripped.append(
                item_record(candidate, verdict.verdict, verdict.why, verdict=said)
            )
            continue
        slim = {k: v for k, v in candidate.items() if k != "evidence"}
        work.append({**slim, "verdict": said})
    return work, stripped


def sort(candidates: list, pool: dict, judged: dict | None = None) -> dict:
    """Send what the judge would ship to be proven; keep the rest with its reason.

    A PR an earlier batch proved, at the same commit, only needs composing again.
    """
    work, stripped = sort_verdicts(
        candidates, finished_items(judged, candidates, "judge", "result")
    )
    return {"work": work, "sorted": {**pool, "stripped": stripped}}


# --- prove -----------------------------------------------------------------------


def probe_path(number: int) -> str:
    return f"tests/agentic_probes/test_fix_batch_{number}.py"


def is_probe(case: str) -> bool:
    return "agentic_probes" in case


def proof(outcome: dict, wants_probe: bool) -> tuple[bool, str]:
    """Whether the tests show the bug on main and the fix on the PR, in plain words."""
    if outcome["status"] != "verification_recorded":
        reason = (outcome.get("reason") or outcome["status"]).splitlines()[0]
        return False, f"the test run didn't settle it: {reason[:300]}"
    compared = outcome["comparison"]
    if broke := compared["regressed_tests"]:
        return False, f"{len(broke)} test(s) pass on main and fail on the PR"
    for stage in ("head", "adjacent", "probe_head"):
        status = (outcome.get(stage) or {}).get("status", "not_run")
        if status not in ("passed", "not_run"):
            return False, f"tests on the PR ended as {status.replace('_', ' ')}"
    for stage in ("probe_base", "base"):
        status = (outcome.get(stage) or {}).get("status", "not_run")
        if status not in ("passed", "test_failure", "not_run"):
            return False, (
                f"the test run on main ended as {status.replace('_', ' ')}, so it "
                "can't show the bug either way"
            )
    fixed = compared["fixed_tests"]
    if wants_probe:
        ours = [case for case in fixed if is_probe(case)]
        if not ours:
            return (
                False,
                "our own test of the bug doesn't fail on main, so no bug shown",
            )
        theirs = len(fixed) - len(ours)
        return True, (
            f"our own test fails on main and passes on the PR; {theirs} of the "
            "PR's tests do too"
        )
    if not fixed:
        return False, "none of its tests fail on main, so no bug shown"
    return True, f"{len(fixed)} of the PR's tests fail on main and pass on the PR"


def prove(item: dict) -> dict:
    """Run the judge's test and the PR's own on main and on the PR.

    Contributor code runs here, so this step gets no credentials. It never raises: one
    broken PR must not cost the others their proof.
    """
    from flows.item import install_git
    from flows.verification import VerificationSpec, install_tools, verify

    number, probe = item["number"], item["verdict"]["probe"]
    try:
        with tempfile.TemporaryDirectory(prefix="fastmcp-fix-batch-") as temporary:
            root = Path(temporary)
            install_git(root / "git")
            install_tools.fn(root / "tools")
            work = root / "work"
            work.mkdir()
            outcome = verify(
                VerificationSpec(
                    issue_number=number,
                    pr_number=number,
                    head_sha=item["head_sha"],
                    trunk_sha=item["base_sha"],
                    trunk_ref="main",
                    evidence_revision=digest(item["verdict"]),
                    probes={probe_path(number): probe} if probe else {},
                ),
                work,
            )
        proven, why = proof(outcome, bool(probe))
        failing = [
            case["detail"][-1500:]
            for stage in ("probe_base", "base")
            for case in (outcome.get(stage) or {}).get("cases", [])
            if is_probe(case["id"]) and case["state"] == "failure"
        ]
        detail = {
            "tests": outcome.get("changed_tests", []),
            "comparison": outcome.get("comparison"),
            "failure_on_main": failing[:1],
            "problem": None if proven else problem(outcome),
        }
    except (RuntimeError, ValueError, OSError, subprocess.SubprocessError) as error:
        proven, why = False, f"the test run broke: {type(error).__name__}"
        detail = {"problem": str(error)[-2000:], "broke": True}
    return {"proven": {"number": number, "ok": proven, "why": why, **detail}}


def problem(outcome: dict) -> str:
    """The output of the first stage on the PR that didn't pass, else main's."""
    for stage in ("probe_head", "head", "adjacent", "probe_base", "base"):
        ran = outcome.get(stage) or {}
        if ran.get("status", "not_run") not in ("passed", "not_run"):
            return (
                f"{stage}: {str(ran.get('output_tail') or ran.get('reason'))[-2000:]}"
            )
    return ""


def collect(work: list, proven: dict | None = None) -> dict:
    """Every PR's proof. `compose` has no credentials to look up a finished one itself."""
    found = finished_items(proven, work, "prove", "proven")
    crashed = {"ok": False, "why": "the test run crashed", "broke": True}
    return {
        "proofs": {
            str(item["number"]): found.get(item["number"])
            or {"number": item["number"], **crashed}
            for item in work
        }
    }


# --- compose --------------------------------------------------------------------


def check_together(
    repo: Path, tests: Iterable[str], probes: dict[str, str], env: dict[str, str]
) -> list[dict]:
    """Install, type-check and test the merged batch, per language it touches.

    CI linted each PR, and lint problems don't come from combining them. The probes
    are written after the type check, which only the PRs have to pass.
    """
    from flows.verification import RUNNERS, execute

    by_language: dict[str, list[str]] = {"python": []}
    for test in sorted({*tests, *probes}):
        if language := language_of_test_file(test):
            by_language.setdefault(language, []).append(test)
    checks: list[dict] = []

    def check(name: str, ran: dict) -> bool:
        ok = not ran["returncode"] and not ran.get("timed_out")
        tail = ran["output_tail"].strip()
        output = tail.splitlines()[-1:] if ok else tail[-4000:]
        checks.append({"name": name, "ok": ok, "output": output})
        return ok

    uv = ["uv", "run", "--no-sync"]
    if check("Python setup", RUNNERS["python"].setup(repo, env)):
        check("Python types", execute([*uv, "ty", "check"], repo, env, 900, None))
        for path, source in probes.items():
            (repo / path).parent.mkdir(parents=True, exist_ok=True)
            (repo / path).write_text(source)
        if folders := sorted({str(Path(t).parent) for t in by_language["python"]}):
            pytest = [*uv, "pytest", "-q", "-n", "2", *folders]
            check("Python tests", execute(pytest, repo, env, 1500, None))
    if (typescript := by_language.get("ts")) and check(
        "TypeScript setup", RUNNERS["ts"].setup(repo, env)
    ):
        ts = repo / "ts"
        types = ["npm", "run", "typecheck"]
        check("TypeScript types", execute(types, ts, env, 600, None))
        folders = sorted({str(Path(t).parent.relative_to("ts")) for t in typescript})
        vitest = ["npx", "--no-install", "vitest", "run", "--maxWorkers=2", *folders]
        check("TypeScript tests", execute(vitest, ts, env, 1500, None))
    for language, paths in by_language.items():
        if language in ("python", "ts"):
            continue
        name, runner = languages()[language]["name"], RUNNERS[language]
        if not check(f"{name} setup", runner.setup(repo, env)):
            continue
        if command := COMPILE.get(language):
            check(f"{name} types", execute(command, repo / language, env, 1500, None))
        # A runner's report names its failures, so go by its status.
        report = repo.parent / f"{language}-tests"
        ran = runner.run(repo, paths, env, report, "", 1500)
        failed = [case["id"] for case in ran["cases"] if case["state"] == "failure"]
        why = ran["reason"] or "\n".join(failed) or ran["output_tail"]
        passed = ran["status"] == "passed"
        check(f"{name} tests", {**ran, "returncode": not passed, "output_tail": why})
    return checks


def compose(work: list, sorted: dict, proofs: dict) -> dict:
    """Merge every proven PR onto main, oldest first, and test the result as one.

    Contributor code runs here, so this step gets no credentials.
    """
    from flows.item import install_git
    from flows.verification import environment, execute, git, install_tools

    ready = [
        {**i, "tests": proofs[str(i["number"])]["tests"]}
        for i in work
        if proofs[str(i["number"])]["ok"]
    ]
    # Proven at this commit by an earlier batch and not merged yet.
    ready += [k for k in sorted["kept"] if k["status"] == "ready"]
    ready.sort(key=lambda item: item["number"])
    if not ready:
        return {"composed": {"merged": [], "conflicts": [], "checks": [], "ok": True}}
    with tempfile.TemporaryDirectory(prefix="fastmcp-fix-batch-") as temporary:
        root = Path(temporary)
        install_git(root / "git")
        install_tools.fn(root / "tools")
        env = environment(root / "home")
        repo = root / "repo"
        repo.mkdir()
        heads = [item["head_sha"] for item in ready]
        git(repo, env, "init")
        git(
            repo, env, "remote", "add", "origin", f"https://github.com/{REPOSITORY}.git"
        )
        shas = [sorted["main_sha"], *heads]
        # Merges need each PR's fork point, which can be months back.
        fetched = execute(
            ["git", "fetch", "--filter=blob:none", "origin", *shas],
            repo,
            env,
            600,
            None,
        )
        if fetched["returncode"]:
            raise RuntimeError(f"Fetch failed: {fetched['output_tail'][-1000:]}")
        git(repo, env, "checkout", "--detach", sorted["main_sha"])
        merged, conflicts = [], []
        for item in ready:
            done = execute(
                [
                    "git",
                    "merge",
                    "--no-ff",
                    "-m",
                    f"#{item['number']}",
                    item["head_sha"],
                ],
                repo,
                env,
                300,
                None,
            )
            if done["returncode"]:
                execute(["git", "merge", "--abort"], repo, env)
                conflicts.append(item["number"])
                continue
            merged.append(item["number"])
        chosen = [i for i in ready if i["number"] in merged]
        tests = {t for i in chosen for t in i["tests"]}
        probes = {
            probe_path(i["number"]): i["verdict"]["probe"]
            for i in chosen
            if i["verdict"]["probe"]
        }
        checks = check_together(repo, tests, probes, env)
    return {
        "composed": {
            "merged": merged,
            "conflicts": conflicts,
            "checks": checks,
            "ok": all(check["ok"] for check in checks),
        }
    }


# --- deliver --------------------------------------------------------------------


def settle(
    work: list[dict], sorted_: dict, proofs: dict, composed: dict
) -> tuple[list[dict], list[dict]]:
    """(records to keep, items in the batch)."""
    records = list(sorted_["stripped"])
    for item in work:
        shown = proofs[str(item["number"])]
        records.append(
            item_record(
                item,
                "ready" if shown["ok"] else "unproven",
                shown["why"],
                verdict=item["verdict"],
                tests=shown.get("tests") or [],
                proof=shown,
                broke=bool(shown.get("broke")),
            )
        )
    # Both are about today's main and today's other fixes, not the fix itself, so they
    # are noted, not judged: the next batch tries again.
    failed = [] if composed["ok"] else composed["merged"]
    for record in [*records, *sorted_["kept"]]:
        notes = {
            "conflicts": record["number"] in composed["conflicts"],
            "fails_together": record["number"] in failed,
        }
        if any(bool(record.get(note)) != now for note, now in notes.items()):
            record |= notes
            if record not in records:
                records.append(record)
    everything = {r["number"]: r for r in [*sorted_["kept"], *records]}
    return records, [everything[number] for number in sorted(composed["merged"])]


def link(number: int) -> str:
    return f"[#{number}](https://github.com/{REPOSITORY}/pull/{number})"


def report(batch: list[dict], others: list[dict], sorted_: dict, composed: dict) -> str:
    """The batch as the maintainer reads it."""
    good = composed["ok"]
    lines = [f"# Fix batch, {sorted_['at'][:10]}", ""]
    if not batch:
        lines.append("Nothing is ready today.")
    elif good:
        lines.append(
            f"Ready to merge: {len(batch)}. Merged together onto main at "
            f"`{sorted_['main_sha'][:9]}`, they pass the type check and their tests."
        )
    else:
        failed = ", ".join(c["name"] for c in composed["checks"] if not c["ok"])
        lines.append(
            f"Don't merge this batch: each fix passes alone, but the {len(batch)} "
            f"fail together ({failed})."
        )
    lines.append("")
    for r in batch:
        said = r["verdict"]
        lines += [
            f"## {link(r['number'])} {r['title']}",
            "",
            f"- **Problem:** {said['problem']}",
            f"- **Who hits it:** {said['who']}",
            f"- **What we promise:** {said['contract']}",
            f"- **What changes for working code:** {said['behavior_change']}",
            f"- **Proof:** {r['why']}.",
            f"- **Best case against:** {said['attacked']}",
        ]
        if r.get("credit"):
            named = ", ".join(f"@{login}" for login in r["credit"])
            lines.append(f"- **Credit in the merge commit:** {named}, who reported it")
        lines.append("")
    if composed["conflicts"]:
        named = ", ".join(link(n) for n in composed["conflicts"])
        lines += [f"Proven, but conflicts with main or a fix above: {named}", ""]
    for status, title in STRIPPED.items():
        rows = [r for r in others if r["status"] == status]
        if not rows:
            continue
        lines += [f"## Taken out: {title} ({len(rows)})", ""]
        for r in rows:
            question = (r.get("verdict") or {}).get("question") or ""
            lines.append(f"- {link(r['number'])} {r['title']}: {r['why']} {question}")
        lines.append("")
    if sorted_["waiting"]:
        lines += [f"{sorted_['waiting']} more ready PRs wait for the next run.", ""]
    lines += [f"## Never considered ({len(sorted_['out'])})", ""]
    lines += [f"- {link(o['number'])} {o['title']}: {o['why']}" for o in sorted_["out"]]
    for check in composed["checks"]:
        if not check["ok"]:
            lines += ["", f"### {check['name']} output", "", "```"]
            lines += [str(check["output"]), "```"]
    return "\n".join(lines) + "\n"


def noticeable(record: dict) -> bool:
    """Whether the judge said someone whose code works today could see a difference."""
    return bool((record.get("verdict") or {}).get("noticeable"))


def message(batch: list[dict], fresh: list[dict], composed: dict, url: str) -> str:
    """The batch as the morning post opens with it: what is ready, with the fixes
    someone could notice on their own, then what was taken out today."""
    from flows.github import clip, mrkdwn

    def row(number: int, text: str) -> str:
        pull = f"https://github.com/{REPOSITORY}/pull/{number}"
        return f"• <{pull}|#{number}> {mrkdwn(clip(text, 220))}"

    lines = []
    if batch and composed["ok"]:
        lines.append(f"*Fix batch: {len(batch)} ready for one yes* (<{url}|evidence>)")
    elif batch:
        lines.append(f"*Fix batch: not ready, the fixes fail together* (<{url}|why>)")
    else:
        lines.append(f"*Fix batch: nothing ready today* (<{url}|details>)")
    lines += [
        row(r["number"], r["verdict"]["problem"]) for r in batch if not noticeable(r)
    ]
    if seen := [r for r in batch if noticeable(r)]:
        lines.append("*In the batch, but someone could notice*")
        lines += [row(r["number"], r["verdict"]["behavior_change"]) for r in seen]
    for status, title in STRIPPED.items():
        rows = [r for r in fresh if r["status"] == status]
        if rows:
            lines.append(f"*Taken out: {title}*")
            lines += [
                row(r["number"], (r.get("verdict") or {}).get("question") or r["why"])
                for r in rows
            ]
    return "\n".join(lines)


def latest_items() -> dict[int, dict]:
    """The latest record of every PR a batch has judged."""
    from prefect.client.orchestration import get_client
    from prefect.client.schemas.filters import (
        ArtifactCollectionFilter,
        ArtifactCollectionFilterType,
    )

    found: dict[int, dict] = {}
    with get_client(sync_client=True) as client:
        while True:
            page = client.read_latest_artifacts(
                artifact_filter=ArtifactCollectionFilter(
                    type=ArtifactCollectionFilterType(any_=[ITEM_TYPE])
                ),
                limit=200,
                offset=len(found),
            )
            found |= {
                a.data["number"]: a.data for a in page if isinstance(a.data, dict)
            }
            if len(page) < 200:
                return found


def unposted(record: dict | None, posts: list[dict]) -> dict | None:
    """The latest batch, unless a recent post already carried it. One that finishes after
    the morning post goes out with the next check."""
    if record is None or not record["text"]:
        return None
    said = any(record["text"] in (post.get("text") or "") for post in posts)
    return None if said else record


def deliver(work: list, sorted: dict, composed: dict, proofs: dict) -> dict:
    """Keep every verdict and write the batch for the morning digest to open with.

    A day with nothing ready and nothing newly taken out has nothing to say.
    """
    from prefect.client.orchestration import get_client
    from prefect.client.schemas.actions import ArtifactCreate

    records, batch = settle(work, sorted, proofs, composed)
    shipped = {r["number"] for r in batch} | {*composed["conflicts"]}
    others = [r for r in [*sorted["kept"], *records] if r["number"] not in shipped]
    with get_client(sync_client=True) as client:
        for record in records:
            client.create_artifact(
                ArtifactCreate(
                    key=f"{ITEM_TYPE}-{record['number']}", type=ITEM_TYPE, data=record
                )
            )
        artifact = client.create_artifact(
            ArtifactCreate(
                key=SUMMARY_KEY,
                type="markdown",
                data=report(batch, others, sorted, composed),
            )
        )
    account, workspace = (
        os.environ["PREFECT_API_URL"].split("/accounts/")[1].split("/workspaces/")
    )
    url = (
        f"https://app.prefect.cloud/account/{account}/workspace/{workspace}"
        f"/artifacts/artifact/{artifact.id}"
    )
    fresh = [r for r in records if r["number"] not in shipped]
    with get_client(sync_client=True) as client:
        client.create_artifact(
            ArtifactCreate(
                key=LATEST_KEY,
                type=FLOW,
                data={
                    "at": datetime.now(UTC).isoformat(),
                    "text": message(batch, fresh, composed, url)
                    if batch or fresh
                    else "",
                    "judged": [r["number"] for r in [*batch, *others]],
                },
            )
        )
    return {
        "delivery": {
            "ok": composed["ok"],
            "batch": [
                {"number": r["number"], "head_sha": r["head_sha"]} for r in batch
            ],
            "taken_out": [
                {k: r[k] for k in ("number", "status", "why")} for r in others
            ],
            "url": url,
        }
    }
