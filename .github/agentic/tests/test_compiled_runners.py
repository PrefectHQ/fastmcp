import json
from pathlib import Path

from flows.compiled_runners import (
    GoRunner,
    RustRunner,
    cargo_result,
    gotest_result,
    module_of,
    package_of,
    zig_result,
)


def go_command(returncode, timed_out=False):
    return {
        "command": ["go", "test"],
        "returncode": returncode,
        "timed_out": timed_out,
        "seconds": 1.0,
        "output_tail": "",
        "output_truncated": False,
    }


def event(action, test=None, package="example.com/m/pkg", **extra):
    return {"Action": action, "Package": package, "Test": test, **extra}


def test_go_events_map_to_the_same_statuses_as_pytest():
    passing = [event("run", "TestA"), event("pass", "TestA"), event("pass")]
    result = gotest_result(go_command(0), passing)
    assert result["status"] == "passed"
    assert result["cases"] == [
        {"id": "example.com/m/pkg::TestA", "state": "passed", "detail": ""}
    ]

    failing = [
        event("output", "TestB", Output="want 1, got 2\n"),
        event("fail", "TestB"),
        event("pass", "TestA"),
        event("fail"),
    ]
    result = gotest_result(go_command(1), failing)
    assert result["status"] == "test_failure"
    assert result["cases"][0]["detail"] == "want 1, got 2\n"

    assert gotest_result(go_command(0, timed_out=True), passing)["status"] == (
        "environment_failure"
    )
    assert gotest_result(go_command(2), passing)["status"] == "environment_failure"
    assert gotest_result(go_command(0), [])["status"] == "environment_failure"


def test_a_go_package_that_does_not_build_is_a_collection_failure():
    for events in (
        [event("build-fail", ImportPath="example.com/m/pkg [example.com/m/pkg.test]")],
        [
            event("output", Output="FAIL\texample.com/m/pkg [build failed]\n"),
            event("fail"),
        ],
    ):
        result = gotest_result(go_command(1), events)
        assert result["status"] == "collection_failure"
        assert "example.com/m/pkg" in result["reason"]


def test_go_test_files_run_in_the_module_that_holds_them(tmp_path):
    (tmp_path / "go/oauth/providers").mkdir(parents=True)
    (tmp_path / "go/go.mod").write_text("module example.com/m\n")
    (tmp_path / "go/oauth/go.mod").write_text("module example.com/m/oauth\n")
    assert module_of(tmp_path, "go/server_test.go") == ("go", ".")
    assert module_of(tmp_path, "go/middleware/caching_test.go") == (
        "go",
        "./middleware",
    )
    assert module_of(tmp_path, "go/oauth/providers/github_test.go") == (
        "go/oauth",
        "./providers",
    )


def test_go_runner_reads_events_from_a_file_not_the_output_tail(tmp_path, monkeypatch):
    import flows.verification as verification

    (tmp_path / "go/pkg").mkdir(parents=True)
    (tmp_path / "go/go.mod").write_text("module example.com/m\n")
    calls = []

    def fake_execute(command, directory, env, timeout, address_space):
        calls.append((command, directory))
        lines = [event("pass", f"Test{index}") for index in range(2000)]
        with open(env["GO_TEST_EVENTS"], "w") as stream:
            stream.write("\n".join(json.dumps(line) for line in lines))
        return {**go_command(0), "output_tail": "x" * 24000, "output_truncated": True}

    monkeypatch.setattr(verification, "execute", fake_execute)
    result = GoRunner().run(
        tmp_path, ["go/pkg/a_test.go"], {}, tmp_path / "report.json", "", 60
    )
    assert result["status"] == "passed"
    assert len(result["cases"]) == 2000
    assert calls[0][1] == tmp_path / "go"
    assert calls[0][0][-1] == "./pkg"


def cargo_command(returncode, timed_out=False):
    return {**go_command(returncode, timed_out), "command": ["cargo", "test"]}


CARGO_PASS = """   Compiling fastmcp-sdk v0.1.0
     Running tests/tools.rs (target/debug/deps/tools-abc)

running 2 tests
test tool_calls_return_text ... ok
test tool_errors_are_results ... ignored

test result: ok. 1 passed; 0 failed; 1 ignored
"""


def test_cargo_output_maps_to_the_same_statuses_as_pytest():
    result = cargo_result(cargo_command(0), CARGO_PASS)
    assert result["status"] == "passed"
    assert [case["state"] for case in result["cases"]] == ["passed", "skipped"]

    failing = CARGO_PASS.replace("tool_calls_return_text ... ok", "x ... FAILED")
    assert cargo_result(cargo_command(101), failing)["status"] == "test_failure"
    assert cargo_result(cargo_command(0, True), CARGO_PASS)["status"] == (
        "environment_failure"
    )
    assert cargo_result(cargo_command(1), CARGO_PASS)["status"] == (
        "environment_failure"
    )


def test_a_cargo_target_that_does_not_compile_is_a_collection_failure():
    output = "error[E0425]: cannot find value `x` in this scope\n"
    result = cargo_result(cargo_command(101), output)
    assert result["status"] == "collection_failure"
    assert "E0425" in result["reason"]


def test_rust_test_files_run_as_their_package_test_target(tmp_path):
    (tmp_path / "rust/crates/fastmcp-sdk/tests").mkdir(parents=True)
    (tmp_path / "rust/Cargo.toml").write_text('[workspace]\nmembers = ["crates/*"]\n')
    (tmp_path / "rust/crates/fastmcp-sdk/Cargo.toml").write_text(
        '[package]\nname = "fastmcp-sdk"\n'
    )
    assert package_of(tmp_path, "rust/crates/fastmcp-sdk/tests/tools.rs") == (
        "fastmcp-sdk",
        "tools",
    )


def test_rust_unit_test_modules_run_as_the_library_target(tmp_path):
    (tmp_path / "rust/crates/fastmcp-sdk/src/tests").mkdir(parents=True)
    (tmp_path / "rust/crates/fastmcp-sdk/Cargo.toml").write_text(
        '[package]\nname = "fastmcp-sdk"\n'
    )
    assert package_of(tmp_path, "rust/crates/fastmcp-sdk/src/tests/tools.rs") == (
        "fastmcp-sdk",
        None,
    )


def test_cargo_case_ids_name_the_package_and_test_source():
    output = (
        "     Running unittests src/lib.rs (target/debug/deps/fastmcp_sdk-1)\n"
        "running 1 test\ntest same_name ... ok\n"
        "     Running tests/tools.rs (target/debug/deps/tools-2)\n"
        "running 1 test\ntest same_name ... ok\n"
    )
    result = cargo_result(cargo_command(0), output, "fastmcp-sdk")
    assert result["status"] == "passed"
    assert [case["id"] for case in result["cases"]] == [
        "fastmcp-sdk::src/lib.rs::same_name",
        "fastmcp-sdk::tests/tools.rs::same_name",
    ]


def test_rust_runner_runs_each_package_once_with_its_targets(tmp_path, monkeypatch):
    import flows.verification as verification

    for crate in ("fastmcp-sdk", "fastmcp-sdk-auth"):
        (tmp_path / f"rust/crates/{crate}/tests").mkdir(parents=True)
        (tmp_path / f"rust/crates/{crate}/Cargo.toml").write_text(
            f'[package]\nname = "{crate}"\n'
        )
    calls = []

    def fake_execute(command, cwd, env, timeout, address_space):
        calls.append(command[4:])
        Path(env["CARGO_TEST_LOG"]).write_text(CARGO_PASS)
        return cargo_command(0)

    monkeypatch.setattr(verification, "execute", fake_execute)
    result = RustRunner().run(
        tmp_path,
        [
            "rust/crates/fastmcp-sdk/tests/tools.rs",
            "rust/crates/fastmcp-sdk/src/tests/a.rs",
            "rust/crates/fastmcp-sdk-auth/tests/jwt.rs",
        ],
        {},
        tmp_path / "report.log",
        "",
        60,
    )
    assert calls == [
        ["-p", "fastmcp-sdk", "--test", "tools", "--lib"],
        ["-p", "fastmcp-sdk-auth", "--test", "jwt"],
    ]
    assert result["status"] == "passed"
    assert result["cases"][0]["id"] == (
        "fastmcp-sdk::tests/tools.rs::tool_calls_return_text"
    )


ZIG_PASS = """test
+- run test 50 pass (50 total) 518ms MaxRSS:16M
   +- compile test debug native success 3s MaxRSS:284M
Build Summary: 3/3 steps succeeded; 50/50 tests passed
"""

ZIG_FAIL = """test
+- run test 51 pass, 1 fail (52 total)
error: 'tests.test.one fails' failed:
       src/tests.zig:3:20: 0x1ef91b9 in test.one fails (root.zig)
Build Summary: 1/3 steps succeeded (1 failed); 51/52 tests passed (1 failed)
"""

ZIG_BROKEN = """error: 1 compilation errors
Build Summary: 0/3 steps succeeded (1 failed)
test transitive failure
"""


def test_zig_output_maps_to_the_same_statuses_as_pytest():
    passed = zig_result(go_command(0), ZIG_PASS, ["test"])
    assert passed["status"] == "passed"
    assert passed["cases"] == [
        {"id": "zig build test", "state": "passed", "detail": ""}
    ]

    failed = zig_result(go_command(1), ZIG_FAIL, ["test"])
    assert failed["status"] == "test_failure"
    assert [(case["id"], case["state"]) for case in failed["cases"]] == [
        ("zig build test", "failure"),
        ("tests.test.one fails", "failure"),
    ]
    assert "src/tests.zig:3:20" in failed["cases"][1]["detail"]

    assert zig_result(go_command(0, True), "", ["test"])["status"] == (
        "environment_failure"
    )


def test_zig_tests_that_do_not_compile_are_a_collection_failure():
    result = zig_result(go_command(1), ZIG_BROKEN, ["test"])
    assert result["status"] == "collection_failure"
    assert "compilation errors" in result["reason"]
