import json

from flows.compiled_runners import GoRunner, gotest_result, module_of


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
