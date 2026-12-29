"""The fix writer, a scheduled plan that writes the fixes triage already decided on.

    pick -> write (agent, once per issue) -> check (once per issue) -> deliver

The plan is built in `plans.py`; every other step here is one of its code nodes.
"""

from __future__ import annotations

import re
import subprocess
import tempfile
from collections.abc import Callable
from datetime import UTC, datetime, timedelta
from pathlib import Path, PurePosixPath

from pydantic import ValidationError

from flows import pressure, settings
from flows.backlog import (
    MAINTAINERS,
    asked_author,
    author_mark,
    bundle,
    claimed,
    is_bot,
    is_pr,
    latest_records,
    security_related,
)
from flows.fix_batch import finished_items, proof, running, snapshot
from flows.fix_batch import problem as first_problem
from flows.github import (
    FIX_BRANCH,
    REPOSITORY,
    GitHub,
    directly_addresses,
    referenced_issues,
)
from flows.plans import FixAttempt, digest, is_library, language_of_test_file

# The backlog pass answers FIX for a real, reproducible bug nobody has a usable pull
# request for, once a second agent agrees. This plan writes that fix.
#
# - `pick` takes as many of those issues as there is room for under the goal for open
#   pull requests (`.github/goals.json`), longest-waiting first. At or over the goal it
#   writes nothing: a pile of finished fixes nobody has merged doesn't need more.
#   It also takes over pull requests worth landing (TAKEOVER) whose author was asked
#   three days ago whether they want to finish and hasn't answered, or who is one of
#   several accounts with nobody behind them. The new pull request
#   replaces theirs and credits them, so these don't wait for room.
# - `write` reads the issue, the decision and the repository's skills, fixes the cause
#   and adds a test.
# - `check` applies the change to main and runs its test with and without it, whatever
#   the agent claimed: it has to fail on main and pass with the fix, and the change has
#   to pass the linter and the type checker. Code decides this, not an agent.
# - `deliver` keeps every attempt as a `fastmcp-fix-attempt-<n>` artifact.
#
# This plan can't push to the repository. `.github/workflows/open-triage-fixes.yml` opens
# a pull request for each attempt that passed (`flows.open_fixes`). From there it is a
# pull request like any other: CI, the triage reviewer, and the fix batch, which asks
# again whether we want it. One that any of them turns down is closed, not left waiting.
#
# An issue gets one attempt until a person says something new on it or POLICY changes.

ROOT = f"repos/{REPOSITORY}"
FLOW = "fastmcp-fixes"
ATTEMPT_TYPE = "fastmcp-fix-attempt"
# How long the author of an unfinished pull request has to answer.
ANSWER_TIME = timedelta(days=3)
# Bump to try every issue again after changing how fixes are written.
POLICY = 1
# Besides the libraries and their tests (`.github/languages.json`), a fix may write docs
# and a release note. CI, triage, packaging and generated files stay out: a fix that
# needs them is not one a person should first see finished.
DOCS = ("docs/", "ts/docs/", ".changeset/")
GENERATED = (
    "docs/python-sdk/",
    "docs/public/schemas/",
    "fastmcp_slim/fastmcp/utilities/mcp_server_config/v1/schema.json",
)
NOT_CODE = {".toml", ".lock", ".yml", ".yaml", ".cfg", ".sh"}
MAX_CHANGE = 150_000
# What a public pull request never says. Code is left out of the mention check, since a
# decorator there notifies nobody.
NOT_PUBLIC = re.compile(r"(?i)horizon|prefect(?!hq)|<!--")
MENTION = re.compile(r"(?<![\w/])@[A-Za-z0-9]")
CODE = re.compile(r"```.*?```|`[^`\n]*`", re.S)


# --- pick ------------------------------------------------------------------------


def branch_of(attempt: dict) -> str:
    """The branch an attempt is opened from, a new one for each attempt."""
    return f"{FIX_BRANCH}{attempt['number']}-{digest(attempt['patch'])[:8]}"


def closers(open_items: list[dict]) -> dict[int, set[int]]:
    """The open pull requests that say they close each issue."""
    found: dict[int, set[int]] = {}
    for item in open_items:
        body = item.get("body") or ""
        if is_pr(item):
            for number in referenced_issues(body):
                if directly_addresses(body, number):
                    found.setdefault(number, set()).add(item["number"])
    return found


def nobody_else(item: dict, closing: set[int], takes_over: dict | None) -> bool:
    """Whether an issue has no assignee and no open pull request, besides the one being
    taken over and the people it is taken over from."""
    people = {person["login"] for person in item.get("assignees") or []}
    if not takes_over:
        return not people and not closing
    return people <= taken_from(takes_over) and closing <= {takes_over["number"]}


def taken_from(takes_over: dict) -> set[str]:
    """Its author, and the other accounts it is taken over from at once, if any."""
    return {takes_over["author"], *(takes_over.get("others") or [])}


def still_quiet(pages: Callable[[str], list[dict]], takes_over: dict) -> bool:
    """Whether an author has neither pushed nor written since triage took over."""
    number, at = takes_over["number"], datetime.fromisoformat(takes_over["at"])
    commits = pages(f"{ROOT}/pulls/{number}/commits")
    if not commits or commits[-1]["sha"] != takes_over["head_sha"]:
        return False
    return not any(
        (comment.get("user") or {}).get("login") == takes_over["author"]
        and datetime.fromisoformat(comment["created_at"]) > at
        for kind in ("issues", "pulls")
        for comment in pages(f"{ROOT}/{kind}/{number}/comments")
    )


def unopened(
    attempts: dict[int, dict],
    open_items: list[dict],
    pages: Callable[[str], list[dict]],
) -> list[dict]:
    """Finished fixes that never became a pull request and still could."""
    closing = closers(open_items)
    found = []
    for item in open_items:
        number = item["number"]
        attempt = attempts.get(number) or {}
        takes_over = attempt.get("takes_over")
        if (
            attempt.get("status") != "ready"
            or is_pr(item)
            or not nobody_else(item, closing.get(number, set()), takes_over)
        ):
            continue
        head = f"{REPOSITORY.split('/')[0]}:{branch_of(attempt)}"
        if pages(f"{ROOT}/pulls?state=all&head={head}"):
            continue
        if takes_over and not still_quiet(pages, takes_over):
            continue
        found.append(attempt)
    return found


def heard_since(
    pages: Callable[[str], list[dict]], number: int, attempt: dict | None
) -> bool:
    """Whether an issue is due an attempt: it had none, or a person wrote since."""
    if attempt is None or attempt.get("policy") != POLICY:
        return True
    at = datetime.fromisoformat(attempt["at"])
    return any(
        not is_bot(comment.get("user"))
        and datetime.fromisoformat(comment["created_at"]) > at
        for comment in pages(f"{ROOT}/issues/{number}/comments")
    )


def agreed(item: dict, record: dict, held: set[int]) -> bool:
    """Whether a verdict on an item can be acted on as it stands."""
    return (
        not is_bot(item.get("user"))
        and not security_related(item)
        and item["number"] not in held
        and bool(record.get("upheld"))
        # Someone said something since. The backlog pass reads it first.
        and record.get("item_updated_at") == item.get("updated_at")
    )


def wanted(
    open_items: list[dict],
    records: dict[int, dict],
    held: set[int],
) -> list[dict]:
    """Issues whose upheld verdict is to write the fix, or to finish one its author left
    in a closed pull request, longest-waiting first."""
    closing = closers(open_items)
    found = []
    for item in open_items:
        number = item["number"]
        record = records.get(number) or {}
        if (
            is_pr(item)
            or not agreed(item, record, held)
            or not nobody_else(item, closing.get(number, set()), None)
        ):
            continue
        if record["verdict"] == "FIX" or (
            record["verdict"] == "TAKEOVER" and record.get("pr")
        ):
            found.append(item)
    return sorted(found, key=lambda item: item["created_at"])


def left(github: GitHub, number: int) -> dict:
    """The pull request an attempt starts from. `at` comes before anything is read, so
    whatever its author does from here on counts as them coming back."""
    at = datetime.now(UTC).isoformat()
    pull = github.request(f"{ROOT}/pulls/{number}")
    if not isinstance(pull, dict):
        raise ValueError(f"GitHub didn't return #{number}")
    return {
        "number": number,
        "at": at,
        "author": pull["user"]["login"],
        "head_sha": pull["head"]["sha"],
        "credit": reporter(pull),
    }


def unfinished(
    open_items: list[dict],
    records: dict[int, dict],
    held: set[int],
    github: GitHub,
    now: datetime,
) -> list[tuple[dict, dict]]:
    """(issue, pull request) for each one worth landing whose author was asked days ago
    whether they want to finish it and hasn't answered."""
    issues = {item["number"]: item for item in open_items if not is_pr(item)}
    closing = closers(open_items)
    found = []
    for item in open_items:
        number = item["number"]
        record = records.get(number) or {}
        if (
            not is_pr(item)
            or item.get("author_association") in MAINTAINERS
            or record.get("verdict") != "TAKEOVER"
            or not agreed(item, record, held)
        ):
            continue
        # One that closes no issue, or several, is left for a person.
        closes = [issue for issue, pulls in closing.items() if number in pulls]
        issue = issues.get(closes[0]) if len(closes) == 1 else None
        if issue is None or issue["number"] in held or security_related(issue):
            continue
        pull = left(github, number)
        # An issue one of several machines holds is freed along with the author's.
        pull["others"] = record.get("at_once") or []
        if not nobody_else(issue, closing[issue["number"]], pull):
            continue
        if record.get("at_once"):
            found.append((issue, pull))
            continue
        asked = asked_author(
            github.pages(f"{ROOT}/issues/{number}/comments")
            + github.pages(f"{ROOT}/pulls/{number}/comments"),
            author_mark("takeover", number, pull),
            item["user"]["id"],
        )
        if asked and now - asked >= ANSWER_TIME:
            found.append((issue, pull))
    return found


def reporter(item: dict) -> str | None:
    """The co-author line that credits whoever reported it, unless a maintainer did."""
    if item.get("author_association") in MAINTAINERS:
        return None
    user = item["user"]
    login = user["login"]
    return f"Co-authored-by: {login} <{user['id']}+{login}@users.noreply.github.com>"


def credit(item: dict, pull: dict | None) -> str | None:
    """The co-author lines for whoever reported it and whoever started the fix."""
    lines = [reporter(item), (pull or {}).get("credit")]
    return "\n".join(dict.fromkeys(line for line in lines if line)) or None


def latest_attempts() -> dict[int, dict]:
    from flows.fix_batch import latest_items

    return latest_items(ATTEMPT_TYPE)


def own_run() -> dict:
    """The run doing the work: the first one started, since `pick` gives a second none."""
    return snapshot(running(FLOW)[0])


def pick(numbers: list[int]) -> dict:
    """The issues to write a fix for now. `numbers` picks some by hand, whatever is open;
    everything else about them still has to hold."""
    from flows import instructions
    from flows.runtime import secret_sync

    current = settings.load()
    github = GitHub(secret_sync("fastmcp-triage-gh-token"))
    read, pages = github.request, github.pages
    records, attempts = latest_records(), latest_attempts()
    open_items = pages(f"{ROOT}/issues?state=open")
    goals = pressure.measure(pressure.fetch_goals(), open_items, records)
    room = goals["pr"]["goal"] - goals["pr"]["open"]
    if not numbers:
        room -= len(unopened(attempts, open_items, pages))
    held = claimed(current)
    # Each issue, the pull request it finishes if any, and the verdict behind it.
    chosen: list[tuple[dict, dict | None, dict]] = []
    # A run still going hasn't recorded its attempts, so a second would repeat them.
    if len(running(FLOW)) > 1:
        open_items = []
    for item in wanted(open_items, records, held):
        number = item["number"]
        if numbers:
            take = number in numbers
        else:
            take = len(chosen) < room and heard_since(
                pages, number, attempts.get(number)
            )
        if take:
            record = records[number]
            started = record["verdict"] == "TAKEOVER"
            pull = left(github, record["pr"]) if started else None
            chosen.append((item, pull, record))
    for item, pull in unfinished(open_items, records, held, github, datetime.now(UTC)):
        number = item["number"]
        if number in numbers or (
            not numbers and heard_since(pages, number, attempts.get(number))
        ):
            chosen.append((item, pull, records[pull["number"]]))
    main = read(f"{ROOT}/commits/main")
    if not isinstance(main, dict):
        raise ValueError("GitHub didn't return main's latest commit")
    return {
        "work": [
            {
                "number": item["number"],
                "base_sha": main["sha"],
                "credit": credit(item, pull),
                "takes_over": pull,
                "decision": {
                    key: record.get(key) for key in ("why", "change", "challenge")
                },
                "evidence": bundle(read, pages, item, None, []),
            }
            for item, pull, record in chosen
        ],
        "instructions": instructions.load(read, main["sha"])["write_fix_instructions"],
    }


# --- check -----------------------------------------------------------------------


def path_problem(name: str) -> str | None:
    path = PurePosixPath(name)
    if str(path) != name or path.is_absolute() or ".." in path.parts:
        return f"{name} isn't a plain path in the repository"
    known = is_library(name) or language_of_test_file(name) or name.startswith(DOCS)
    if not known or name.startswith(GENERATED):
        return f"a fix may not change {name}"
    if path.suffix in NOT_CODE or path.name.startswith("conftest"):
        return f"a fix may not change {name}"
    return None


def apply_edits(repo: Path, attempt: FixAttempt) -> list[str]:
    """Write the attempt's edits into a checkout; the paths it touched."""
    if sum(len(edit.new) for edit in attempt.edits) > MAX_CHANGE:
        raise ValueError("the change is too large to be one fix")
    for edit in attempt.edits:
        if why := path_problem(edit.path):
            raise ValueError(why)
        target = repo / edit.path
        if any(part.is_symlink() for part in (target, *target.parents)):
            raise ValueError(f"{edit.path} goes through a link")
        if not edit.old:
            if target.exists():
                raise ValueError(f"{edit.path} already exists")
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text(edit.new)
            continue
        text = target.read_text() if target.is_file() else ""
        if text.count(edit.old) != 1:
            raise ValueError(f"an edit to {edit.path} doesn't match one place in it")
        target.write_text(text.replace(edit.old, edit.new))
    return sorted({edit.path for edit in attempt.edits})


def lint(repo: Path, env: dict[str, str], paths: list[str]) -> str | None:
    """Format the Python files and check them the way CI does; what failed, if any."""
    from flows.verification import RUNNERS, execute

    python = [path for path in paths if path.endswith(".py")]
    if not python:
        return None
    if RUNNERS["python"].setup(repo, env)["returncode"]:
        raise RuntimeError("Python setup failed")
    uv = ["uv", "run", "--no-sync"]
    execute([*uv, "ruff", "check", "--fix", *python], repo, env)
    execute([*uv, "ruff", "format", *python], repo, env)
    for command in (["ruff", "check", *python], ["ty", "check"]):
        ran = execute([*uv, *command], repo, env, 900, None)
        if ran["returncode"]:
            return f"{' '.join(command[:2])}: {ran['output_tail'][-1500:]}"
    return None


def try_out(item: dict, attempt: FixAttempt, root: Path) -> dict:
    """Commit the change on main and run its tests on both. The result to record."""
    from flows.verification import VerificationSpec, environment, git, verify

    number, base = item["number"], item["base_sha"]
    env = environment(root / "home")
    repo = root / "fix"
    repo.mkdir()
    git(repo, env, "init")
    git(repo, env, "remote", "add", "origin", f"https://github.com/{REPOSITORY}.git")
    git(repo, env, "fetch", "--depth=1", "origin", base)
    git(repo, env, "checkout", "--detach", base)
    paths = apply_edits(repo, attempt)
    if not any(language_of_test_file(path) for path in paths):
        return {"ok": False, "why": "it has no test"}
    if failed := lint(repo, env, paths):
        return {"ok": False, "why": "it doesn't pass the checks", "problem": failed}
    git(repo, env, "add", "--", *paths)
    git(repo, env, "commit", "-m", f"Fix #{number}")
    git(repo, env, "config", "uploadpack.allowAnySHA1InWant", "true")
    head = git(repo, env, "rev-parse", "HEAD").strip()
    work = root / "work"
    work.mkdir()
    outcome = verify(
        VerificationSpec(
            issue_number=number,
            # The check reads the commit; there is no pull request yet.
            pr_number=number,
            head_sha=head,
            trunk_sha=base,
            trunk_ref="main",
            evidence_revision=digest(attempt.model_dump(mode="json")),
        ),
        work,
        source=repo.as_uri(),
    )
    ok, why = proof(outcome, False)
    if not ok:
        return {"ok": False, "why": why, "problem": first_problem(outcome)}
    # A file's worth of patch is longer than git() keeps, so read it whole.
    patch = subprocess.run(
        ["git", "diff", "--binary", base, head],
        cwd=repo,
        env=env,
        check=True,
        capture_output=True,
        text=True,
        timeout=60,
    ).stdout
    return {
        "ok": True,
        "why": why,
        "patch": patch,
        "tests": outcome.get("changed_tests", []),
    }


def check(item: dict) -> dict:
    """Prove one attempt. It never raises: one bad fix must not cost the others theirs.

    The change was written from a stranger's report, so this step gets no credentials.
    """
    from flows.item import install_git
    from flows.verification import install_tools

    number = item["number"]
    try:
        attempt = FixAttempt.model_validate(item["attempt"])
        with tempfile.TemporaryDirectory(prefix="fastmcp-fix-") as temporary:
            root = Path(temporary)
            install_git(root / "git")
            install_tools.fn(root / "tools")
            found = try_out(item, attempt, root)
    except (ValueError, OSError) as error:
        found = {"ok": False, "why": str(error)[:500]}
    except (RuntimeError, subprocess.SubprocessError) as error:
        found = {
            "ok": False,
            "why": f"the check broke: {type(error).__name__}",
            "problem": str(error)[-1500:],
            "broke": True,
        }
    return {"checked": {"number": number, **found}}


# --- sort and deliver -------------------------------------------------------------


def attempt_record(item: dict, status: str, why: str, **details: object) -> dict:
    return {
        "number": item["number"],
        "status": status,
        "why": why,
        "base_sha": item["base_sha"],
        "credit": item.get("credit"),
        "takes_over": item.get("takes_over"),
        "policy": POLICY,
        "at": datetime.now(UTC).isoformat(),
        **details,
    }


def unfit_to_post(attempt: FixAttempt) -> str | None:
    """Why its title and body can't go on GitHub, or None."""
    if attempt.outcome != "fixed":
        return None
    text = f"{attempt.title}\n{attempt.body}"
    if NOT_PUBLIC.search(text) or MENTION.search(CODE.sub("", text)):
        return "its text names something that isn't public or mentions a person"
    numbers = {int(n) for n in re.findall(r"\d+", text)}
    closes = {n for n in numbers if directly_addresses(text, n)}
    if closes != {attempt.number}:
        return f"it has to close #{attempt.number} and nothing else"
    return None


def sort_attempts(
    work: list[dict], written: dict[int, dict]
) -> tuple[list[dict], list[dict]]:
    """(attempts to check, records of the issues that got none)."""
    ready, given_up = [], []
    for item in work:
        slim = {k: v for k, v in item.items() if k != "evidence"}
        said = written.get(item["number"])
        if said is None:
            # Nothing is recorded, so the next run tries again.
            continue
        try:
            attempt = FixAttempt.model_validate(said)
            if attempt.number != item["number"]:
                raise ValueError("it is about another issue")
            if why := unfit_to_post(attempt):
                raise ValueError(why)
        except ValueError as error:
            first = (
                error.errors()[0]["msg"]
                if isinstance(error, ValidationError)
                else str(error)
            )
            why = f"the attempt was incomplete: {first}"
            given_up.append(attempt_record(slim, "failed", why))
            continue
        if attempt.outcome == "gave_up":
            given_up.append(attempt_record(slim, "gave_up", attempt.why))
            continue
        ready.append({**slim, "attempt": attempt.model_dump(mode="json")})
    return ready, given_up


def sort(work: list, written: dict | None = None) -> dict:
    ready, given_up = sort_attempts(
        work, finished_items(written, work, "write", "result", own_run)
    )
    return {"attempts": ready, "given_up": given_up}


def settle(
    attempts: list[dict], given_up: list[dict], checked: dict[int, dict]
) -> list[dict]:
    """Every attempt's record. One whose check broke leaves none, so it runs again."""
    records = list(given_up)
    for item in attempts:
        found = checked.get(item["number"])
        if found is None or found.get("broke"):
            continue
        attempt = item["attempt"]
        records.append(
            attempt_record(
                item,
                "ready" if found["ok"] else "failed",
                found["why"],
                title=attempt["title"],
                body=attempt["body"],
                patch=found.get("patch"),
                tests=found.get("tests") or [],
                problem=found.get("problem"),
            )
        )
    return records


def deliver(attempts: list, given_up: list, checked: dict | None = None) -> dict:
    from prefect.client.orchestration import get_client
    from prefect.client.schemas.actions import ArtifactCreate

    records = settle(
        attempts,
        given_up,
        finished_items(checked, attempts, "check", "checked", own_run),
    )
    with get_client(sync_client=True) as client:
        for record in records:
            client.create_artifact(
                ArtifactCreate(
                    key=f"{ATTEMPT_TYPE}-{record['number']}",
                    type=ATTEMPT_TYPE,
                    data=record,
                )
            )
    return {
        "delivery": {
            "attempts": [
                {key: record[key] for key in ("number", "status", "why")}
                for record in records
            ]
        }
    }
