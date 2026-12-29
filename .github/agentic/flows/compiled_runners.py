"""Test runners for the compiled languages in this repository (go/, rust/, zig/).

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
# "Running tests/tools.rs (target/debug/deps/tools-1a2b)" or
# "Running unittests src/lib.rs (...)": the source of the tests that follow.
RUNNING_LINE = re.compile(r"^\s+Running (?:unittests )?(?P<source>\S+)", re.M)


def package_of(repo: Path, path: str) -> tuple[str, str | None]:
    """The Cargo package that owns a test file, and the test target to run.

    A file under the package's tests/ directory is its own integration test
    target, named after the file's stem. A file under src/ (a `tests` module,
    say) is compiled into the library's unit tests, so the target is None and
    the runner passes `--lib`.
    """
    directory = PurePosixPath(path).parent
    for candidate in (directory, *directory.parents):
        manifest = repo / candidate / "Cargo.toml"
        if manifest.is_file():
            with manifest.open("rb") as stream:
                package = tomllib.load(stream).get("package", {}).get("name")
            if package:
                inside = PurePosixPath(path).relative_to(candidate).parts
                if inside[0] == "tests":
                    return package, PurePosixPath(path).stem
                return package, None
        if candidate == PurePosixPath("."):
            break
    raise ValueError(f"No Cargo package above {path}")


def cargo_result(command: dict, output: str, package: str = "") -> dict:
    """Read libtest's text output the way pytest_result reads a JUnit report.

    A target that never prints "running N tests" did not compile, which is a
    collection failure, not a test outcome. Case ids carry the package and the
    test source ("fastmcp-sdk::tests/tools.rs::name"), so the same test name in
    the library and an integration target stays two cases.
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
    sources = [(m.start(), m["source"]) for m in RUNNING_LINE.finditer(output)]
    for match in TEST_LINE.finditer(output):
        source = next(
            (name for start, name in reversed(sources) if start < match.start()), ""
        )
        name = "::".join(part for part in (package, source, match["name"]) if part)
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

        # One cargo run per package, so each case id can name its package.
        targets: dict[str, dict[str | None, None]] = {}
        for path in paths:
            package, target = package_of(repo, path)
            targets.setdefault(package, {})[target] = None
        results: list[dict] = []
        logs: list[str] = []
        remaining = timeout
        for package, names in targets.items():
            flags = [
                flag
                for name in names
                for flag in (["--test", name] if name else ["--lib"])
            ]
            stream = report.parent / f"{report.stem}.{package}.log"
            command = execute(
                [
                    "sh",
                    "-c",
                    'exec cargo test --locked --no-fail-fast "$@" > "$CARGO_TEST_LOG" 2>&1',
                    "cargo-test",
                    "-p",
                    package,
                    *flags,
                ],
                repo / "rust",
                {**env, "CARGO_TEST_LOG": str(stream)},
                timeout=max(int(remaining), 1),
                address_space=None,
            )
            remaining -= command.get("seconds", 0)
            output = stream.read_text(errors="replace") if stream.is_file() else ""
            logs.append(output)
            results.append(cargo_result(command, output, package))
            if results[-1]["status"] not in {"passed", "test_failure"}:
                break
        report.write_text("\n".join(logs)[-5_000_000:])
        return combine_cargo_results(results)


def combine_cargo_results(results: list[dict]) -> dict:
    """One verification result for several per-package cargo runs: the first
    run that could not report decides, then any test failure, else passed."""
    combined = {**results[-1], "cases": [c for r in results for c in r["cases"]]}
    for result in results:
        if result["status"] not in {"passed", "test_failure"}:
            return {**combined, "status": result["status"], "reason": result["reason"]}
    if any(r["status"] == "test_failure" for r in results):
        combined["status"] = "test_failure"
    return combined


ZIG_SUMMARY = re.compile(
    r"^Build Summary: .*?(?P<passed>\d+)/(?P<total>\d+) tests passed", re.M
)
ZIG_FAILURE = re.compile(
    r"^error: '(?P<name>[^']+)' (?P<how>failed|crashed|timed out)", re.M
)


def zig_result(command: dict, output: str, steps: list[str]) -> dict:
    """Read `zig build --summary all` output the way pytest_result reads a
    JUnit report.

    `zig build` runs every test block in one step and names only the failing
    ones, so each failing test is a case and the run as a whole is one more.
    A run whose summary reports no tests did not compile, which is a
    collection failure, not a test outcome.
    """
    result = {
        **command,
        "status": "environment_failure",
        "cases": [],
        "reason": "zig build did not produce a completed test report",
    }
    if command["timed_out"]:
        result["reason"] = "zig build timed out"
        return result
    if command["returncode"] not in {0, 1}:
        result["reason"] = f"zig build exited with code {command['returncode']}"
        return result
    summary = ZIG_SUMMARY.search(output)
    if summary is None:
        if command["returncode"] == 1:
            result["status"] = "collection_failure"
            result["reason"] = "zig build could not build the tests: " + output[-6000:]
        return result
    # The summary names failing tests but not passing ones, so the whole run
    # is also one case under a stable id: a test fixed between the base and
    # the head shows up as that case going from failure to passed.
    failures = list(ZIG_FAILURE.finditer(output))
    result["cases"].append(
        {
            "id": f"zig build {' '.join(steps)}",
            "state": "failure" if failures else "passed",
            "detail": "",
        }
    )
    for failure in failures:
        detail = output[failure.end() : failure.end() + 2000]
        result["cases"].append(
            {"id": failure["name"], "state": "failure", "detail": detail}
        )
    states_seen = [case["state"] for case in result["cases"]]
    ids = [case["id"] for case in result["cases"]]
    if not states_seen or len(ids) != len(set(ids)):
        return result
    if command["returncode"] == 1 and "failure" in states_seen:
        result["status"] = "test_failure"
    elif command["returncode"] == 0 and "failure" not in states_seen:
        result["status"] = "passed"
    if result["status"] != "environment_failure":
        result["reason"] = None
    return result


class ZigRunner:
    """`zig build test` in zig/, plus the property tests when pbt/ changed."""

    language = "zig"
    # Zig unpacks dependencies into zig/zig-pkg; its caches are pointed
    # outside the checkout (ZIG_GLOBAL_CACHE_DIR and --cache-dir below).
    installed_dirs: tuple[str, ...] = ("zig/zig-pkg",)
    lockfile = "zig/build.zig.zon"

    def toolchain(self, repo: Path, env: dict[str, str]) -> Path:
        root = toolchains(env)
        manifest = (repo / "zig" / "build.zig.zon").read_text()
        found = re.search(r'\.minimum_zig_version = "([^"]+)"', manifest)
        if found is None:
            raise ValueError("zig/build.zig.zon names no minimum_zig_version")
        version = found[1]
        directory = root / f"zig-{version}"
        if (directory / "zig").is_file():
            return directory
        with urllib.request.urlopen(
            "https://ziglang.org/download/index.json", timeout=60
        ) as r:
            release = json.load(r)[version]["x86_64-linux"]
        download(release["tarball"], release["shasum"], root)
        unpacked = root / release["tarball"].rsplit("/", 1)[-1].removesuffix(".tar.xz")
        unpacked.rename(directory)
        return directory

    def setup(self, repo: Path, env: dict[str, str]) -> dict:
        from flows.verification import execute

        root = toolchains(env)
        env["PATH"] = f"{self.toolchain(repo, env)}:{env['PATH']}"
        env["ZIG_GLOBAL_CACHE_DIR"] = str(root / "zig-global-cache")
        return execute(
            ["zig", "build", "--fetch=all", "-Dhegel"],
            repo / "zig",
            env,
            timeout=600,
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

        steps = ["test"]
        if any(path.startswith("zig/pbt/") for path in paths):
            steps += ["pbt", "-Dhegel"]
        stream = report.with_suffix(".log")
        command = execute(
            [
                "sh",
                "-c",
                'exec zig build --summary all --cache-dir "$ZIG_LOCAL_CACHE" "$@" > "$ZIG_TEST_LOG" 2>&1',
                "zig-build",
                *steps,
            ],
            repo / "zig",
            {
                **env,
                "ZIG_TEST_LOG": str(stream),
                "ZIG_LOCAL_CACHE": str(toolchains(env) / "zig-local-cache"),
            },
            timeout=timeout,
            address_space=None,
        )
        output = stream.read_text(errors="replace") if stream.is_file() else ""
        report.write_text(output[-5_000_000:])
        return zig_result(command, output, steps)
