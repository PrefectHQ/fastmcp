"""Test runners for the compiled languages in this repository (go/, rust/).

Each runner installs its toolchain on first use, into a directory next to the
verification's home, so a verification that never touches the language never
downloads it. verification.RUNNERS lists them with the Python and TypeScript
runners; tests/test_pr_verification.py checks that every language in
.github/languages.json has one.
"""

from __future__ import annotations

import hashlib
import json
import re
import tarfile
import tomllib
import urllib.request
from pathlib import Path, PurePosixPath


def download(url: str, sha256: str, directory: Path) -> Path:
    """Fetch an archive, check it against sha256, and unpack it into directory."""
    directory.mkdir(parents=True, exist_ok=True)
    with urllib.request.urlopen(url, timeout=300) as response:
        content = response.read()
    if hashlib.sha256(content).hexdigest() != sha256:
        raise ValueError(f"Checksum mismatch for {url}")
    archive = directory / url.rsplit("/", 1)[-1]
    archive.write_bytes(content)
    with tarfile.open(archive) as bundle:
        bundle.extractall(directory, filter="data")
    archive.unlink()
    return directory


def toolchains(env: dict[str, str]) -> Path:
    """Where toolchains go: beside the verification's home, outside any checkout."""
    return Path(env["HOME"]).parent / "toolchains"


def module_of(repo: Path, path: str) -> tuple[str, str]:
    """The Go module directory holding a test file, and the file's package
    directory relative to it, both as repository-relative POSIX paths."""
    directory = PurePosixPath(path).parent
    for candidate in (directory, *directory.parents):
        if candidate == PurePosixPath("."):
            break
        if (repo / candidate / "go.mod").is_file():
            relative = directory.relative_to(candidate)
            return str(candidate), "./" + str(relative) if str(relative) != "." else "."
    raise ValueError(f"No go.mod above {path}")


def gotest_result(command: dict, events: list[dict]) -> dict:
    """Read `go test -json` events the way pytest_result reads a JUnit report.

    A package that fails without any test result failed to build, which is a
    collection failure, not a test outcome.
    """
    result = {
        **command,
        "status": "environment_failure",
        "cases": [],
        "reason": "go test did not produce a valid completed test report",
    }
    if command["timed_out"]:
        result["reason"] = "go test timed out"
        return result
    if command["returncode"] not in {0, 1}:
        result["reason"] = f"go test exited with code {command['returncode']}"
        return result
    states = {"pass": "passed", "fail": "failure", "skip": "skipped"}
    tested: set[str] = set()
    broken: list[str] = []
    output: dict[tuple[str, str], list[str]] = {}
    for event in events:
        package, test = event.get("Package", ""), event.get("Test")
        if event.get("Action") == "output" and test:
            output.setdefault((package, test), []).append(event.get("Output", ""))
        if event.get("Action") == "build-fail":
            broken.append(event.get("ImportPath", package))
        if event.get("Action") not in states:
            continue
        if test:
            tested.add(package)
            result["cases"].append(
                {
                    "id": f"{package}::{test}",
                    "state": states[event["Action"]],
                    "detail": "".join(output.get((package, test), []))[-2000:]
                    if event["Action"] == "fail"
                    else "",
                }
            )
        elif event["Action"] == "fail" and package not in tested:
            broken.append(package)
    if broken:
        result["status"] = "collection_failure"
        result["reason"] = "go test could not build: " + ", ".join(sorted(set(broken)))
        return result
    states_seen = [case["state"] for case in result["cases"]]
    ids = [case["id"] for case in result["cases"]]
    if not states_seen or len(states_seen) > 5000 or len(ids) != len(set(ids)):
        return result
    if command["returncode"] == 1 and "failure" in states_seen:
        result["status"] = "test_failure"
    elif (
        command["returncode"] == 0
        and "failure" not in states_seen
        and "passed" in states_seen
    ):
        result["status"] = "passed"
    if result["status"] != "environment_failure":
        result["reason"] = None
    return result


class GoRunner:
    """`go test -json` in the Go module that holds each changed test file."""

    language = "go"
    # Go keeps its module and build caches outside the checkout (GOMODCACHE and
    # GOCACHE below), so setup installs nothing into it.
    installed_dirs: tuple[str, ...] = ()
    lockfile = "go/go.sum"
    series = "go1.27"

    def toolchain(self, env: dict[str, str]) -> Path:
        root = toolchains(env)
        go = root / "go" / "bin" / "go"
        if go.is_file():
            return go.parent
        with urllib.request.urlopen("https://go.dev/dl/?mode=json", timeout=60) as r:
            releases = json.load(r)
        release = next(
            release
            for release in releases
            if release["stable"] and release["version"].startswith(self.series + ".")
        )
        archive = next(
            file
            for file in release["files"]
            if file["os"] == "linux"
            and file["arch"] == "amd64"
            and file["kind"] == "archive"
        )
        download("https://go.dev/dl/" + archive["filename"], archive["sha256"], root)
        return go.parent

    def setup(self, repo: Path, env: dict[str, str]) -> dict:
        from flows.verification import execute

        root = toolchains(env)
        env["PATH"] = f"{self.toolchain(env)}:{env['PATH']}"
        env["GOTOOLCHAIN"] = "local"
        env["GOWORK"] = "off"
        env["GOFLAGS"] = "-mod=readonly"
        env["GOMODCACHE"] = str(root / "gomodcache")
        env["GOCACHE"] = str(root / "gocache")
        return execute(
            ["go", "mod", "download"],
            repo / "go",
            env,
            timeout=300,
            address_space=None,
        )

    def run(
        self,
        repo: Path,
        paths: list[str],
        env: dict[str, str],
        report: Path,
        cache: str,
        timeout: int,
    ) -> dict:
        from flows.verification import execute

        by_module: dict[str, list[str]] = {}
        for path in paths:
            module, package = module_of(repo, path)
            if package not in by_module.setdefault(module, []):
                by_module[module].append(package)
        events: list[dict] = []
        command: dict = {}
        returncode = 0
        for index, (module, packages) in enumerate(by_module.items()):
            # The JSON events go to a file: execute keeps only the tail of the
            # output, and a package's events easily run past it.
            stream = report.with_suffix(f".{index}.jsonl")
            command = execute(
                [
                    "sh",
                    "-c",
                    'exec go test -json -count=1 "$@" > "$GO_TEST_EVENTS"',
                    "go-test",
                    *packages,
                ],
                repo / module,
                {**env, "GO_TEST_EVENTS": str(stream)},
                timeout=timeout,
                address_space=None,
            )
            returncode = max(returncode, command["returncode"] or 0)
            if stream.is_file():
                for line in stream.read_text(errors="replace").splitlines():
                    try:
                        events.append(json.loads(line))
                    except json.JSONDecodeError:
                        continue
            if command["timed_out"]:
                break
        report.write_text(json.dumps(events))
        return gotest_result({**command, "returncode": returncode}, events)


TEST_LINE = re.compile(
    r"^test (?P<name>\S+) \.\.\. (?P<state>ok|FAILED|ignored)\b", re.M
)


def package_of(repo: Path, path: str) -> tuple[str, str]:
    """The Cargo package that owns an integration test file, and the test
    target's name, which is the file's stem."""
    directory = PurePosixPath(path).parent
    for candidate in (directory, *directory.parents):
        manifest = repo / candidate / "Cargo.toml"
        if manifest.is_file():
            with manifest.open("rb") as stream:
                package = tomllib.load(stream).get("package", {}).get("name")
            if package:
                return package, PurePosixPath(path).stem
        if candidate == PurePosixPath("."):
            break
    raise ValueError(f"No Cargo package above {path}")


def cargo_result(command: dict, output: str) -> dict:
    """Read libtest's text output the way pytest_result reads a JUnit report.

    A target that never prints "running N tests" did not compile, which is a
    collection failure, not a test outcome.
    """
    result = {
        **command,
        "status": "environment_failure",
        "cases": [],
        "reason": "cargo test did not produce a completed test report",
    }
    if command["timed_out"]:
        result["reason"] = "cargo test timed out"
        return result
    if command["returncode"] not in {0, 101}:
        result["reason"] = f"cargo test exited with code {command['returncode']}"
        return result
    if "running " not in output:
        result["status"] = "collection_failure"
        result["reason"] = "cargo test could not build: " + output[-6000:]
        return result
    states = {"ok": "passed", "FAILED": "failure", "ignored": "skipped"}
    for match in TEST_LINE.finditer(output):
        name = match["name"]
        result["cases"].append(
            {"id": name, "state": states[match["state"]], "detail": ""}
        )
    states_seen = [case["state"] for case in result["cases"]]
    ids = [case["id"] for case in result["cases"]]
    if not states_seen or len(states_seen) > 5000 or len(ids) != len(set(ids)):
        return result
    if command["returncode"] == 101 and "failure" in states_seen:
        result["status"] = "test_failure"
    elif (
        command["returncode"] == 0
        and "failure" not in states_seen
        and "passed" in states_seen
    ):
        result["status"] = "passed"
    if result["status"] != "environment_failure":
        result["reason"] = None
    return result


class RustRunner:
    """`cargo test` for each changed integration test target in rust/."""

    language = "rust"
    # Cargo's registry, toolchains and build output live outside the checkout
    # (CARGO_HOME, RUSTUP_HOME and CARGO_TARGET_DIR below).
    installed_dirs: tuple[str, ...] = ()
    lockfile = "rust/Cargo.lock"
    rustup = (
        "https://static.rust-lang.org/rustup/dist/x86_64-unknown-linux-gnu/rustup-init"
    )

    def setup(self, repo: Path, env: dict[str, str]) -> dict:
        from flows.verification import execute

        root = toolchains(env)
        env["RUSTUP_HOME"] = str(root / "rustup")
        env["CARGO_HOME"] = str(root / "cargo")
        env["CARGO_TARGET_DIR"] = str(root / "cargo-target")
        env["CARGO_TERM_COLOR"] = "never"
        env["PATH"] = f"{root / 'cargo' / 'bin'}:{env['PATH']}"
        if not (root / "cargo" / "bin" / "cargo").is_file():
            with urllib.request.urlopen(self.rustup + ".sha256", timeout=60) as r:
                expected = r.read().decode().split()[0]
            with urllib.request.urlopen(self.rustup, timeout=300) as r:
                content = r.read()
            if hashlib.sha256(content).hexdigest() != expected:
                raise ValueError("Checksum mismatch for rustup-init")
            root.mkdir(parents=True, exist_ok=True)
            installer = root / "rustup-init"
            installer.write_bytes(content)
            installer.chmod(0o755)
            step = execute(
                [
                    str(installer),
                    "-y",
                    "--no-modify-path",
                    "--profile",
                    "minimal",
                    "--default-toolchain",
                    "none",
                ],
                root,
                env,
                timeout=300,
                address_space=None,
            )
            if step["returncode"]:
                return step
        # rust/rust-toolchain.toml names the toolchain; rustup installs it on
        # the first cargo command.
        return execute(
            ["cargo", "fetch", "--locked"],
            repo / "rust",
            env,
            timeout=900,
            address_space=None,
        )

    def run(
        self,
        repo: Path,
        paths: list[str],
        env: dict[str, str],
        report: Path,
        cache: str,
        timeout: int,
    ) -> dict:
        from flows.verification import execute

        targets: list[str] = []
        for path in paths:
            package, target = package_of(repo, path)
            targets += ["-p", package, "--test", target]
        stream = report.with_suffix(".log")
        command = execute(
            [
                "sh",
                "-c",
                'exec cargo test --locked --no-fail-fast "$@" > "$CARGO_TEST_LOG" 2>&1',
                "cargo-test",
                *targets,
            ],
            repo / "rust",
            {**env, "CARGO_TEST_LOG": str(stream)},
            timeout=timeout,
            address_space=None,
        )
        output = stream.read_text(errors="replace") if stream.is_file() else ""
        report.write_text(output[-5_000_000:])
        return cargo_result(command, output)
