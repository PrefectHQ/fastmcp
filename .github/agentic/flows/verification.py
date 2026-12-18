"""Contribution verification: run a PR's changed tests on its base and head and compare.

`python -m flows.verification` is what the sandboxed process runs.
"""

from __future__ import annotations

import hashlib
import json
import logging
import os
import re
import shutil
import signal
import stat
import subprocess
import sys
import tarfile
import tempfile
import time
import urllib.request
import xml.etree.ElementTree as ET
from collections.abc import Callable
from dataclasses import dataclass, field
from pathlib import Path, PurePosixPath

from prefect import flow, get_run_logger, task
from prefect.client.orchestration import get_client
from prefect.client.schemas.actions import ArtifactCreate
from prefect.exceptions import MissingContextError
from prefect.runtime import flow_run
from pydantic import BaseModel, ConfigDict, Field, field_validator

from flows.plans import digest, language_of_test_file, languages
from flows.plans import git as stack_git
from flows.sandbox import isolated_verification


def run_command(
    command: list[str],
    directory: Path,
    timeout: int = 900,
    environment_overrides: dict[str, str] | None = None,
) -> dict:
    started = time.monotonic()
    try:
        logger = get_run_logger()
    except MissingContextError:
        logger = logging.getLogger(__name__)
    logger.info("Running %s", " ".join(command))
    environment = dict(os.environ)
    environment.update(environment_overrides or {})
    for name in (
        "PREFECT_API_KEY",
        "PREFECT_API_AUTH_STRING",
        "GH_TOKEN",
        "GITHUB_TOKEN",
    ):
        environment.pop(name, None)
    result = subprocess.run(
        command,
        cwd=directory,
        env=environment,
        text=True,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        timeout=timeout,
        check=False,
    )
    logger.info("%s", result.stdout[-24000:])
    if result.returncode:
        raise RuntimeError(
            f"Check exited {result.returncode}: {command!r}\n{result.stdout[-20000:]}"
        )
    return {
        "command": command,
        "directory": str(directory),
        "exit_code": result.returncode,
        "elapsed_seconds": round(time.monotonic() - started, 3),
        "output": result.stdout[-24000:],
    }


def apply_patch(repository: Path, patch: str) -> list[str]:
    if not patch.strip() or len(patch.encode()) > 200_000:
        raise ValueError("Expected a nonempty patch of at most 200 KB")
    with tempfile.NamedTemporaryFile(mode="w", suffix=".patch") as candidate:
        candidate.write(patch)
        candidate.flush()
        run_command(
            ["git", "apply", "--recount", "--check", candidate.name], repository
        )
        run_command(["git", "apply", "--recount", candidate.name], repository)
    run_command(["git", "add", "--intent-to-add", "."], repository)
    paths = (
        subprocess.check_output(["git", "diff", "--name-only", "-z"], cwd=repository)
        .decode()
        .split("\0")
    )
    paths = [path for path in paths if path]
    allowed = (
        "docs/",
        "tests/",
        "fastmcp_slim/",
        "fastmcp_remote/",
        "fastmcp_tasks/",
        "fastmcp_events/",
    )
    generated = (
        "docs/python-sdk/",
        "docs/public/schemas/",
        "fastmcp_slim/fastmcp/utilities/mcp_server_config/v1/schema.json",
    )
    if not paths or any(
        not path.startswith(allowed) or path.startswith(generated) for path in paths
    ):
        raise ValueError(
            "Patch must only change maintained FastMCP source, tests, or docs"
        )
    run_command(["git", "diff", "--check"], repository)
    return paths


@task(retries=3, retry_delay_seconds=[2, 5, 10], retry_jitter_factor=1)
def install_tools(directory: Path) -> list[Path]:
    """Download uv, gitleaks and Node, put them on PATH, and return their directories."""
    downloads = (
        (
            "uv",
            "https://github.com/astral-sh/uv/releases/download/0.11.14/",
            "uv-x86_64-unknown-linux-gnu.tar.gz",
            "uv-x86_64-unknown-linux-gnu.tar.gz.sha256",
        ),
        (
            "gitleaks",
            "https://github.com/gitleaks/gitleaks/releases/download/v8.30.1/",
            "gitleaks_8.30.1_linux_x64.tar.gz",
            "gitleaks_8.30.1_checksums.txt",
        ),
        (
            "node",
            "https://nodejs.org/dist/v22.24.0/",
            "node-v22.24.0-linux-x64.tar.xz",
            "SHASUMS256.txt",
        ),
    )
    directory.mkdir(exist_ok=True)
    for executable, prefix, filename, checksums in downloads:
        if shutil.which(executable):
            continue
        with urllib.request.urlopen(prefix + checksums, timeout=60) as response:
            lines = response.read().decode().splitlines()
        expected = next(
            line.split()[0]
            for line in lines
            if line.strip()
            and (len(line.split()) == 1 or line.split()[-1].lstrip("*") == filename)
        )
        with urllib.request.urlopen(prefix + filename, timeout=120) as response:
            content = response.read()
        if hashlib.sha256(content).hexdigest() != expected:
            raise ValueError(f"Checksum mismatch for {filename}")
        archive = directory / filename
        archive.write_bytes(content)
        with tarfile.open(archive) as bundle:
            bundle.extractall(directory, filter="data")
    bins = [directory, directory / "uv-x86_64-unknown-linux-gnu"]
    bins.append(directory / "node-v22.24.0-linux-x64" / "bin")
    os.environ["PATH"] = (
        os.pathsep.join(map(str, bins)) + os.pathsep + os.environ["PATH"]
    )
    for executable in ("uv", "gitleaks", "node", "npx"):
        if not shutil.which(executable):
            raise RuntimeError(f"Missing required executable: {executable}")
    return bins


@task(retries=3, retry_delay_seconds=[2, 5, 10], retry_jitter_factor=1)
def fetch_source(directory: Path, base_sha: str) -> None:
    if not (directory / ".git").exists():
        run_command(["git", "init", str(directory)], directory.parent)
        run_command(
            [
                "git",
                "remote",
                "add",
                "origin",
                "https://github.com/PrefectHQ/fastmcp.git",
            ],
            directory,
        )
    run_command(["git", "fetch", "--depth=1", "origin", base_sha], directory)
    run_command(["git", "checkout", "--detach", "FETCH_HEAD"], directory)


# Python's bytecode caches. The runner turns them off, but a subprocess started
# with a clean environment (an MCP stdio server, say) writes them anyway, into the
# checkout and into installed packages. They're derived from sources the manifest
# already hashes, so a new one says nothing about changed inputs (#644).
BYTECODE_CACHE = "__pycache__"


def manifest(
    root: Path, *, source: bool, skip: frozenset[str] = frozenset()
) -> dict[str, tuple[int, str]]:
    """Every file under root with its mode and content hash.

    A source manifest leaves out `.git` and the installed directories in skip
    (relative paths such as `.venv` or `ts/node_modules`); those are hashed
    separately.
    """
    files = {}
    for directory, names, leaves in os.walk(root, followlinks=False):
        parent = Path(directory)
        if BYTECODE_CACHE in names:
            names.remove(BYTECODE_CACHE)
        files[parent.relative_to(root).as_posix() + "/"] = (
            parent.stat().st_mode,
            "directory",
        )
        for name in list(names):
            path = parent / name
            if source and path.relative_to(root).as_posix() in {".git", *skip}:
                names.remove(name)
            elif path.is_symlink():
                names.remove(name)
                leaves.append(name)
        for name in leaves:
            path = parent / name
            relative = path.relative_to(root).as_posix()
            try:
                mode = path.lstat().st_mode
                if stat.S_ISLNK(mode):
                    content = os.readlink(path).encode()
                elif stat.S_ISREG(mode):
                    with path.open("rb") as source_file:
                        fingerprint = hashlib.file_digest(
                            source_file, "sha256"
                        ).hexdigest()
                    files[relative] = (mode, fingerprint)
                    continue
                else:
                    content = b"special file"
                files[relative] = (mode, hashlib.sha256(content).hexdigest())
            except OSError:
                files[relative] = (0, "unreadable")
    return files


@dataclass
class VerificationInputs:
    repo: Path
    # Where the language's setup installs dependencies and build output, relative
    # to the checkout: `.venv` for Python, `node_modules` and `ts/dist` for
    # TypeScript. Hashed apart from the source so a change there is attributed.
    installed_dirs: tuple[str, ...] = (".venv",)
    source: dict = field(init=False)
    installed: dict | None = None
    metadata: dict | None = None

    def __post_init__(self) -> None:
        self.source = manifest(self.repo, source=True, skip=self.skip)

    @property
    def skip(self) -> frozenset[str]:
        return frozenset(self.installed_dirs)

    def installed_manifest(self) -> dict:
        files = {}
        for directory in self.installed_dirs:
            for name, entry in manifest(self.repo / directory, source=False).items():
                files[f"{directory}/{name}"] = entry
        return files

    def installed_inputs(self) -> None:
        self.installed = self.installed_manifest()

    def seal_metadata(self) -> None:
        if (self.repo / ".git").is_dir():
            self.metadata = manifest(self.repo / ".git", source=False)

    def changes(self) -> list[str]:
        changed = []
        for prefix, expected, actual in (
            ("", self.source, manifest(self.repo, source=True, skip=self.skip)),
            (
                ".git/",
                self.metadata,
                manifest(self.repo / ".git", source=False)
                if self.metadata is not None
                else None,
            ),
            (
                "",
                self.installed,
                self.installed_manifest() if self.installed is not None else None,
            ),
        ):
            if expected is not None and actual is not None:
                changed.extend(
                    prefix + name
                    for name in expected.keys() | actual.keys()
                    if expected.get(name) != actual.get(name)
                )
        return sorted(changed)

    def tool_output(self, changes: list[str]) -> bool:
        """Whether every change is an untracked file the repository ignores.

        Caches and databases that test tools write next to the code (`.hypothesis/`,
        `.pytest_cache/`, `__pycache__/`) land here. Their results are discarded either
        way; this only decides who is asked to fix it: the runner, not the contributor.
        """
        paths = [
            name
            for name in changes
            if not name.startswith((".git/", *(f"{d}/" for d in self.installed_dirs)))
            and name != "./"
        ]
        if not paths or len(paths) != len(changes):
            return False
        try:
            found = subprocess.run(
                ["git", "check-ignore", "--stdin", "-z"],
                cwd=self.repo,
                input="\0".join(paths) + "\0",
                capture_output=True,
                text=True,
                timeout=60,
                env={
                    "PATH": os.environ.get("PATH", ""),
                    "GIT_CONFIG_NOSYSTEM": "1",
                    "GIT_CONFIG_GLOBAL": os.devnull,
                },
            )
        except (OSError, subprocess.SubprocessError):
            return False
        # Tracked files are never reported as ignored, so they always count as mutations.
        ignored = set(found.stdout.split("\0")) if found.returncode == 0 else set()
        return all(path in ignored for path in paths)


def reject_mutations(
    result: dict, changes: list[str], inputs: VerificationInputs | None = None
) -> dict:
    if not changes:
        return result
    if inputs is not None and inputs.tool_output(changes):
        return {
            **result,
            "test_status": result.get("test_status", result["status"]),
            "status": "environment_failure",
            "reason": "Tests left ignored tool output in the checkout; isolate it in the verification runner and retry. The contribution is not at fault.",
            "input_changes": changes[:100],
            "input_changes_truncated": len(changes) > 100,
        }
    return {
        **result,
        "test_status": result.get("test_status", result["status"]),
        "status": "input_mutation",
        "reason": "Verification inputs changed during execution; discard transitions and repair the test inputs.",
        "input_changes": changes[:100],
        "input_changes_truncated": len(changes) > 100,
    }


class VerificationSpec(BaseModel):
    model_config = ConfigDict(extra="forbid", frozen=True)
    issue_number: int = Field(gt=0)
    pr_number: int = Field(gt=0)
    head_sha: str = Field(pattern=r"^[a-f0-9]{40}$")
    trunk_sha: str = Field(pattern=r"^[a-f0-9]{40}$")
    trunk_ref: str = Field(pattern=r"^(main|release/[23]\.x)$")
    evidence_revision: str = Field(pattern=r"^[a-f0-9]{64}$")
    probes: dict[str, str] = Field(default_factory=dict, max_length=5)

    @field_validator("probes")
    @classmethod
    def test_files(cls, value: dict[str, str]) -> dict[str, str]:
        for name in value:
            path = PurePosixPath(name)
            if (
                str(path) != name
                or path.is_absolute()
                or ".." in path.parts
                or path.parts[:2] != ("tests", "agentic_probes")
                or not path.name.startswith("test_")
                or path.suffix != ".py"
            ):
                raise ValueError("Probes must be test files under tests/agentic_probes")
        if sum(len(text.encode()) for text in value.values()) > 50000:
            raise ValueError("Probe source exceeds 50 KB")
        return value


def environment(home: Path) -> dict[str, str]:
    home.mkdir(parents=True, exist_ok=True)
    return {
        "PATH": os.environ["PATH"],
        "HOME": str(home),
        "LANG": "C.UTF-8",
        "UV_PYTHON": sys.executable,
        "GIT_CONFIG_NOSYSTEM": "1",
        "GIT_CONFIG_GLOBAL": os.devnull,
        "GIT_TERMINAL_PROMPT": "0",
        "GIT_AUTHOR_NAME": "Verification",
        "GIT_AUTHOR_EMAIL": "verification@example.invalid",
        "GIT_COMMITTER_NAME": "Verification",
        "GIT_COMMITTER_EMAIL": "verification@example.invalid",
        "PYTEST_XDIST_AUTO_NUM_WORKERS": "4",
        "PYTHONDONTWRITEBYTECODE": "1",
        "PYTHONNOUSERSITE": "1",
        "NODE_OPTIONS": "--max-old-space-size=3072",
        "npm_config_update_notifier": "false",
    }


# Address space for each command the runner starts. Node reserves far more
# virtual memory than it uses (WebAssembly alone wants tens of gigabytes), so
# Node commands bound their heap with --max-old-space-size instead.
ADDRESS_SPACE = 4 * 1024**3


def limit_address_space(limit: int | None) -> Callable[[], None] | None:
    if limit is None or sys.platform != "linux":
        return None
    import resource

    def apply() -> None:
        resource.setrlimit(resource.RLIMIT_AS, (limit, limit))

    return apply


def execute(
    command: list[str],
    directory: Path,
    env: dict[str, str],
    timeout: int = 180,
    address_space: int | None = ADDRESS_SPACE,
) -> dict:
    started = time.monotonic()
    with tempfile.TemporaryFile() as output:
        process = subprocess.Popen(
            command,
            cwd=directory,
            env=env,
            stdout=output,
            stderr=subprocess.STDOUT,
            start_new_session=True,
            preexec_fn=limit_address_space(address_space),
        )
        timed_out = False
        try:
            process.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            timed_out = True
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            process.wait()
        output.seek(0, os.SEEK_END)
        size = output.tell()
        output.seek(max(0, size - 24000))
        tail = output.read().decode(errors="replace")
    return {
        "command": command,
        "returncode": process.returncode,
        "timed_out": timed_out,
        "seconds": round(time.monotonic() - started, 3),
        "output_tail": tail,
        "output_truncated": size > 24000,
    }


def git(directory: Path, env: dict[str, str], *args: str) -> str:
    result = execute(["git", *args], directory, env)
    if result["returncode"] or result["output_truncated"]:
        raise RuntimeError(f"Git verification failed: {result}")
    return result["output_tail"].strip()


def merge_base(directory: Path, env: dict[str, str], head: str, trunk: str) -> str:
    result = execute(["git", "merge-base", head, trunk], directory, env)
    if (
        result["returncode"] == 1
        and not result["timed_out"]
        and git(directory, env, "rev-parse", "--is-shallow-repository") == "true"
    ):
        git(directory, env, "fetch", "--unshallow", "origin", head, trunk)
        return git(directory, env, "merge-base", head, trunk)
    if result["returncode"] or result["output_truncated"]:
        raise RuntimeError(f"Git verification failed: {result}")
    return result["output_tail"].strip()


TIMEOUT_BANNER = re.compile(r"^\+{3,} Timeout \+{3,}$", re.MULTILINE)


def pytest_result(command: dict, report: Path) -> dict:
    result = {
        **command,
        "status": "environment_failure",
        "cases": [],
        "reason": "Pytest did not produce a valid completed test report",
    }
    if command["timed_out"]:
        result["reason"] = "Pytest timed out"
        return result
    # pytest-timeout's thread method prints this banner and the hung stack, then
    # exits without a report. A test that hangs is a test outcome, not a runner fault.
    if TIMEOUT_BANNER.search(command["output_tail"]):
        result["status"] = "test_timeout"
        result["reason"] = (
            "A test exceeded the per-test timeout; output_tail holds its stack"
        )
        return result
    if command["returncode"] not in {0, 1, 2}:
        result["reason"] = f"Pytest exited with code {command['returncode']}"
        return result
    if not report.is_file() or report.stat().st_size > 5_000_000:
        return result
    try:
        root = ET.parse(report).getroot()
    except ET.ParseError:
        return result
    if root.tag != "testsuites" or not list(root):
        return result
    for case in root.iter("testcase"):
        state = "passed"
        detail = ""
        teardown = False
        for kind in ("error", "failure", "skipped"):
            node = case.find(kind)
            if node is not None:
                state = kind
                detail = (node.text or node.get("message", ""))[-2000:]
                teardown = node.get("message", "").startswith("failed on teardown")
                break
        case_id = f"{case.get('classname', '')}::{case.get('name', '')}"
        previous = result["cases"][-1] if result["cases"] else None
        # Pytest reports a teardown error as a second case with the same id. When
        # the test body already failed, that error is fallout from the failure.
        if (
            teardown
            and previous is not None
            and previous["id"] == case_id
            and previous["state"] == "failure"
        ):
            continue
        result["cases"].append({"id": case_id, "state": state, "detail": detail})
    if command["returncode"] == 2:
        errors = [
            case["detail"] for case in result["cases"] if case["state"] == "error"
        ]
        if errors:
            result["status"] = "collection_failure"
            result["reason"] = "Pytest collection failed: " + "\n".join(errors)[-6000:]
        return result
    states = [case["state"] for case in result["cases"]]
    ids = [case["id"] for case in result["cases"]]
    if (
        not states
        or "error" in states
        or len(states) > 5000
        or len(ids) != len(set(ids))
    ):
        return result
    if command["returncode"] == 1 and "failure" in states:
        result["status"] = "test_failure"
    elif command["returncode"] == 0 and "failure" not in states and "passed" in states:
        result["status"] = "passed"
    if result["status"] != "environment_failure":
        result["reason"] = None
    return result


def vitest_result(command: dict, report: Path) -> dict:
    """Read a Vitest JUnit report the way pytest_result reads pytest's.

    Vitest reports a test file that fails to load as one case named after the file
    itself, so such a case is a collection failure, not a test outcome.
    """
    result = {
        **command,
        "status": "environment_failure",
        "cases": [],
        "reason": "Vitest did not produce a valid completed test report",
    }
    if command["timed_out"]:
        result["reason"] = "Vitest timed out"
        return result
    if command["returncode"] not in {0, 1}:
        result["reason"] = f"Vitest exited with code {command['returncode']}"
        return result
    if not report.is_file() or report.stat().st_size > 5_000_000:
        return result
    try:
        root = ET.parse(report).getroot()
    except ET.ParseError:
        return result
    if root.tag != "testsuites":
        return result
    collection = []
    for case in root.iter("testcase"):
        state = "passed"
        detail = ""
        for kind in ("error", "failure", "skipped"):
            node = case.find(kind)
            if node is not None:
                state = kind
                detail = (node.text or node.get("message", ""))[-2000:]
                break
        classname, name = case.get("classname", ""), case.get("name", "")
        if name == classname and state in {"error", "failure"}:
            collection.append(f"{classname}: {detail}")
            continue
        result["cases"].append(
            {"id": f"{classname}::{name}", "state": state, "detail": detail}
        )
    if collection:
        result["status"] = "collection_failure"
        result["reason"] = "Vitest could not load: " + "\n".join(collection)[-6000:]
        return result
    states = [case["state"] for case in result["cases"]]
    ids = [case["id"] for case in result["cases"]]
    if (
        not states
        or "error" in states
        or len(states) > 5000
        or len(ids) != len(set(ids))
    ):
        return result
    if command["returncode"] == 1 and "failure" in states:
        result["status"] = "test_failure"
    elif command["returncode"] == 0 and "failure" not in states and "passed" in states:
        result["status"] = "passed"
    if result["status"] != "environment_failure":
        result["reason"] = None
    return result


class PythonRunner:
    """pytest under uv, from the repository root."""

    language = "python"
    installed_dirs = (".venv",)
    lockfile = "uv.lock"

    def setup(self, repo: Path, env: dict[str, str]) -> dict:
        return execute(["uv", "sync", "--frozen"], repo, env, timeout=300)

    def run(
        self,
        repo: Path,
        paths: list[str],
        env: dict[str, str],
        report: Path,
        cache: str,
        timeout: int,
    ) -> dict:
        command = execute(
            [
                "uv",
                "run",
                "--no-sync",
                "--no-config",
                "--no-env-file",
                "pytest",
                "-n",
                "0",
                "-o",
                f"cache_dir={cache}",
                # The signal method fires once per test, so a hang that Hypothesis
                # retries while shrinking outlives it; the thread method always stops it.
                "-o",
                "timeout_method=thread",
                f"--junitxml={report}",
                *paths,
            ],
            repo,
            env,
            timeout=timeout,
        )
        return pytest_result(command, report)


class TypeScriptRunner:
    """Vitest in ts/. Setup installs the npm workspace and builds the package,
    because the test suite's global setup runs the built CLI."""

    language = "ts"
    installed_dirs = ("node_modules", "ts/node_modules", "ts/dist")
    lockfile = "package-lock.json"
    package = "ts"

    def setup(self, repo: Path, env: dict[str, str]) -> dict:
        steps = []
        for command in (
            ["npm", "ci", "--no-audit", "--no-fund"],
            ["npm", "run", "build"],
        ):
            step = execute(
                command, repo / self.package, env, timeout=300, address_space=None
            )
            steps.append(step)
            if step["returncode"]:
                break
        else:
            # Vite bundles vitest.config.ts into this directory on every run and
            # deletes the file but not the directory. Made here, it is part of
            # the installed inputs rather than a change the tests made.
            (repo / "node_modules" / ".vite-temp").mkdir(exist_ok=True)
        return {**steps[-1], "steps": steps}

    def run(
        self,
        repo: Path,
        paths: list[str],
        env: dict[str, str],
        report: Path,
        cache: str,
        timeout: int,
    ) -> dict:
        prefix = self.package + "/"
        command = execute(
            [
                "npx",
                "--no-install",
                "vitest",
                "run",
                # Vitest's result cache lives in node_modules; keep it unwritten.
                "--cache=false",
                "--maxWorkers=2",
                "--reporter=junit",
                f"--outputFile={report}",
                *(path.removeprefix(prefix) for path in paths),
            ],
            repo / self.package,
            env,
            timeout=timeout,
            address_space=None,
        )
        return vitest_result(command, report)


# How to run each language's tests. tests/test_pr_verification.py checks
# that every language in .github/languages.json has one.
RUNNERS = {runner.language: runner for runner in (PythonRunner(), TypeScriptRunner())}


def run_tests(
    repo: Path,
    paths: list[str],
    env: dict[str, str],
    report: Path,
    *,
    setup: dict,
    inputs: VerificationInputs,
    runner: PythonRunner | TypeScriptRunner = RUNNERS["python"],
    timeout: int = 600,
) -> dict:
    if setup["returncode"]:
        return {
            "status": "environment_failure",
            "reason": "Dependency setup failed",
            "setup": setup,
            "cases": [],
        }
    if changes := inputs.changes():
        return reject_mutations(
            {"status": "not_run", "cases": [], "setup": setup}, changes, inputs
        )
    lock = repo / runner.lockfile
    lock_sha = hashlib.sha256(lock.read_bytes()).hexdigest() if lock.exists() else None
    stage_home = tempfile.mkdtemp(prefix=report.stem + "-home-", dir=report.parent)
    stage_tmp = tempfile.mkdtemp(prefix=report.stem + "-tmp-", dir=report.parent)
    stage_cache = tempfile.mkdtemp(prefix=report.stem + "-cache-", dir=report.parent)
    # Tools that keep state next to the code get it redirected out of the checkout,
    # so the input check only ever sees what the tests themselves changed.
    stage_env = {
        **env,
        "HOME": stage_home,
        "TMPDIR": stage_tmp,
        "HYPOTHESIS_STORAGE_DIRECTORY": os.path.join(stage_cache, "hypothesis"),
    }
    result = runner.run(repo, paths, stage_env, report, stage_cache, timeout)
    return reject_mutations(
        {
            **result,
            "setup": setup,
            "lock_sha256": lock_sha,
            "input_sha256": digest(
                {
                    "source": inputs.source,
                    "installed": inputs.installed,
                    "metadata": inputs.metadata,
                }
            ),
        },
        inputs.changes(),
        inputs,
    )


def outcomes(base: dict, head: dict) -> dict:
    if "test_timeout" in {base["status"], head["status"]} and {
        base["status"],
        head["status"],
    } <= {"passed", "test_failure", "test_timeout"}:
        return {
            "fixed_tests": [],
            "regressed_tests": [],
            "unmatched_tests": [],
            "base_timed_out": base["status"] == "test_timeout",
            "head_timed_out": head["status"] == "test_timeout",
            "interpretation": "A run that hit the per-test timeout hangs on these tests; compare its stack in output_tail with the other run. Test transitions are evidence for review, not proof of the contract or merge readiness.",
        }
    if base["status"] not in {"passed", "test_failure"} or head["status"] not in {
        "passed",
        "test_failure",
    }:
        return {
            "fixed_tests": [],
            "regressed_tests": [],
            "unmatched_tests": [],
            "interpretation": "Incomplete test runs cannot establish behavior transitions.",
        }
    before = {case["id"]: case for case in base["cases"]}
    after = {case["id"]: case for case in head["cases"]}
    return {
        "fixed_tests": sorted(
            name
            for name in before.keys() & after.keys()
            if before[name]["state"] == "failure" and after[name]["state"] == "passed"
        ),
        "regressed_tests": sorted(
            name
            for name in before.keys() & after.keys()
            if before[name]["state"] == "passed" and after[name]["state"] == "failure"
        ),
        "unmatched_tests": sorted(before.keys() ^ after.keys()),
        "interpretation": "Test transitions are evidence for review, not proof of the contract or merge readiness. Errors, skips and missing cases never establish a fix.",
    }


def verify(
    spec: VerificationSpec,
    directory: Path,
    source: str = "https://github.com/PrefectHQ/fastmcp.git",
) -> dict:
    env = environment(directory / "home")
    head = directory / "head"
    head.mkdir()
    git(head, env, "init")
    git(head, env, "remote", "add", "origin", source)
    git(head, env, "fetch", "--depth=256", "origin", spec.head_sha, spec.trunk_sha)
    git(head, env, "checkout", "--detach", spec.head_sha)
    base_sha = merge_base(head, env, spec.head_sha, spec.trunk_sha)
    changed = git(
        head, env, "diff", "--name-only", "--diff-filter=AM", base_sha, spec.head_sha
    ).splitlines()
    # Each language's changed test files, in .github/languages.json order. One
    # language runs per verification: the one the probes are written in (Python),
    # else the first with changed tests. CI runs the others.
    by_language: dict[str, list[str]] = {}
    for p in changed:
        if key := language_of_test_file(p):
            by_language.setdefault(key, []).append(p)
    language = (
        "python"
        if spec.probes
        else next((key for key in languages() if key in by_language), "python")
    )
    runner = RUNNERS[language]
    paths = by_language.get(language, [])
    probes = spec.probes
    if len(paths) > 20:
        raise ValueError(
            "More than twenty changed test modules need a narrower verification"
        )
    for path in paths:
        if git(head, env, "ls-tree", "HEAD", "--", path).split()[0] != "100644":
            raise ValueError("Changed tests must be regular files")
    result = {
        "spec": spec.model_dump(mode="json"),
        "spec_sha256": digest(spec.model_dump(mode="json")),
        "merge_base_sha": base_sha,
        "baseline_sha": spec.trunk_sha,
        "language": language,
        "changed_tests": paths,
        "usage": {
            "model_requests": 0,
            "input_tokens": 0,
            "output_tokens": 0,
            "compute_cost": None,
        },
    }
    if not paths and not probes:
        return {
            **result,
            "status": "evidence_needed",
            "reason": "No changed test modules or independent probe; author a regression before verification.",
        }
    base = directory / "base"
    git(head, env, "worktree", "add", "--detach", str(base), spec.trunk_sha)
    for path in paths:
        target = base / path
        relative_parents = [base / parent for parent in PurePosixPath(path).parents]
        if target.is_symlink() or any(p.is_symlink() for p in relative_parents):
            raise ValueError("Test overlay must not follow symlinks")
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes((head / path).read_bytes())
    for repo in (base, head):
        for path, source in probes.items():
            target = repo / path
            if target.exists() or (repo / "tests/agentic_probes").is_symlink():
                raise ValueError("Independent probes must not replace existing files")
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text(source)
    parents = sorted({str(PurePosixPath(p).parent) for p in paths})
    # List only the changed tests' own directories: the whole tests/ tree is
    # longer than execute() keeps, and git() refuses truncated output.
    tracked = (
        git(
            head,
            env,
            "ls-tree",
            "--name-only",
            "HEAD",
            "--",
            *(f"{p}/" for p in parents),
        ).splitlines()
        if parents
        else []
    )
    neighbors = [
        path
        for path in tracked
        if str(PurePosixPath(path).parent) in parents
        and language_of_test_file(path) == language
        and path not in paths
    ]
    base_inputs = VerificationInputs(base, runner.installed_dirs)
    head_inputs = VerificationInputs(head, runner.installed_dirs)
    setups = {}
    for repo, inputs in ((base, base_inputs), (head, head_inputs)):
        setups[repo] = runner.setup(repo, env)
        inputs.installed_inputs()
    head_inputs.seal_metadata()
    selected = [*paths, *probes]
    baseline = run_tests(
        base,
        selected,
        env,
        directory / "base.xml",
        setup=setups[base],
        inputs=base_inputs,
        runner=runner,
    )
    candidate = run_tests(
        head,
        selected,
        env,
        directory / "head.xml",
        setup=setups[head],
        inputs=head_inputs,
        runner=runner,
    )
    probe_results = {}
    comparison = outcomes(baseline, candidate)
    if baseline["status"] == "collection_failure" and candidate["status"] in {
        "passed",
        "test_failure",
    }:
        baseline["status"] = "baseline_collection_incompatible"
        baseline["reason"] += (
            "\nAuthor tests cannot collect on baseline. Supply a standalone baseline-compatible behavior probe; do not copy implementation helpers onto baseline."
        )
        if probes:
            probe_base = run_tests(
                base,
                list(probes),
                env,
                directory / "probe-base.xml",
                setup=baseline["setup"],
                inputs=base_inputs,
                timeout=60,
            )
            probe_head = run_tests(
                head,
                list(probes),
                env,
                directory / "probe-head.xml",
                setup=candidate["setup"],
                inputs=head_inputs,
                timeout=60,
            )
            probe_results = {"probe_base": probe_base, "probe_head": probe_head}
            comparison = outcomes(probe_base, probe_head)
    limitations = [
        "Current target-branch composition and full-suite/static validation remain separate checks.",
        "Author tests are not independent contract verification; supplied probes are identified separately.",
    ]
    for key, other in by_language.items():
        if key != language:
            limitations.append(
                f"Changed {languages()[key]['name']} tests were not run here: {', '.join(other[:5])}. CI runs them."
            )

    if len(neighbors) > 20:
        limitations.append(
            f"Adjacent verification omitted: {len(neighbors)} sibling modules exceeds the twenty-module budget."
        )
        neighbors = []
    adjacent = (
        run_tests(
            head,
            neighbors,
            env,
            directory / "adjacent.xml",
            setup=setups[head],
            inputs=head_inputs,
            runner=runner,
        )
        if neighbors
        else {
            "status": "not_run",
            "cases": [],
            "reason": "No sibling modules within the verification budget",
        }
    )
    base_changes = base_inputs.changes()
    head_changes = head_inputs.changes()
    baseline = reject_mutations(baseline, base_changes, base_inputs)
    candidate = reject_mutations(candidate, head_changes, head_inputs)
    if "probe_base" in probe_results:
        probe_results["probe_base"] = reject_mutations(
            probe_results["probe_base"], base_changes, base_inputs
        )
        probe_results["probe_head"] = reject_mutations(
            probe_results["probe_head"], head_changes, head_inputs
        )
    adjacent = reject_mutations(adjacent, head_changes, head_inputs)
    status = "verification_recorded"
    reason = None
    if baseline["status"] == "baseline_collection_incompatible" and not probe_results:
        status = "evidence_needed"
        reason = baseline["reason"]
    stages = (baseline, candidate, adjacent, *probe_results.values())
    if any(r["status"] == "collection_failure" for r in stages):
        status = "evidence_needed"
        reason = "Test collection failed; repair the test inputs before requesting verification again."
    if any(r["status"] == "input_mutation" for r in stages):
        status = "evidence_needed"
        reason = "Verification inputs were modified; retained test output cannot establish behavior transitions."
        comparison = outcomes({"status": "input_mutation"}, candidate)
    # A runner that couldn't finish says so, even when a stage also saw mutated
    # inputs: asking the contributor for evidence would hide our own failure.
    if any(r["status"] == "environment_failure" for r in stages):
        status = "environment_failure"
        reason = "Verification could not complete; inspect stage diagnostics before retrying."
        comparison = outcomes({"status": "environment_failure"}, candidate)
    return {
        **result,
        "status": status,
        "reason": reason,
        **probe_results,
        "base": baseline,
        "head": candidate,
        "adjacent": adjacent,
        "adjacent_tests": neighbors,
        "comparison": comparison,
        "limitations": limitations,
    }


@flow(name="fastmcp-verify-contribution", timeout_seconds=3000)
def verify_contribution(spec: VerificationSpec) -> dict:
    with tempfile.TemporaryDirectory(prefix="fastmcp-contribution-") as temporary:
        directory = Path(temporary)
        # Node runs TypeScript tests; the isolated runner sees only these tools.
        tools = install_tools(directory / "tools")
        result = isolated_verification(spec, directory, tuple(tools))
    with get_client(sync_client=True) as client:
        client.create_artifact(
            ArtifactCreate(
                key=f"fastmcp-pr-{spec.pr_number}-{digest(spec.model_dump(mode='json'))[:16]}",
                flow_run_id=flow_run.id,
                type="fastmcp-contribution-verification",
                data=result,
            )
        )
    return result


if __name__ == "__main__":
    import argparse
    import resource

    if sys.platform == "linux":
        resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
        resource.setrlimit(resource.RLIMIT_CPU, (2400, 2400))
        # Address space is limited per command (execute), since Node needs more
        # virtual memory than any useful cap allows.
        resource.setrlimit(resource.RLIMIT_NPROC, (256, 256))
        resource.setrlimit(resource.RLIMIT_NOFILE, (512, 512))
        resource.setrlimit(resource.RLIMIT_FSIZE, (128 * 1024**2, 128 * 1024**2))

    parser = argparse.ArgumentParser()
    parser.add_argument("spec", type=Path)
    parser.add_argument("output", nargs="?", type=Path)
    args = parser.parse_args()
    spec = VerificationSpec.model_validate_json(args.spec.read_text())
    with tempfile.TemporaryDirectory(prefix="fastmcp-contribution-") as temporary:
        result = verify(spec, Path(temporary))
    rendered = json.dumps(result, indent=2) + "\n"
    if args.output is None:
        sys.stdout.write(rendered)
    else:
        args.output.write_text(rendered)


def validate_reproduction_patch(outcome: dict) -> dict:
    patch = outcome.get("regression_patch", "")
    if not patch:
        return {"status": "probe_only", "reason": "No serialized test patch supplied"}
    with tempfile.TemporaryDirectory(
        prefix="fastmcp-regression-evidence-"
    ) as temporary:
        repository = Path(temporary) / "source"
        fetch_source.fn(repository, outcome["base_sha"])
        return materialize_regression(repository, outcome)


def materialize_regression(repository: Path, outcome: dict) -> dict:
    patch = outcome["regression_patch"]
    if stack_git(repository, "rev-parse", "HEAD") != outcome["base_sha"]:
        raise ValueError("Regression checkout differs from its reported baseline")
    try:
        paths = apply_patch(repository, patch)
    except (RuntimeError, ValueError) as error:
        # A test patch the reproducer garbled is weak evidence, not a broken
        # run: the reviewer sees it was rejected and judges the rest.
        return {"status": "rejected", "reason": str(error)[:2000]}
    if any(not path.startswith("tests/") for path in paths):
        return {
            "status": "rejected",
            "reason": "Reproduction evidence must change tests only",
        }
    return {
        "status": "materialized",
        "base_sha": outcome["base_sha"],
        "patch_sha256": hashlib.sha256(patch.encode()).hexdigest(),
        "paths": paths,
    }
