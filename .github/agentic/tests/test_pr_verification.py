from __future__ import annotations

import os
import select
import subprocess
import sys
from pathlib import Path

import pytest

from flows.assessment import Group, verification_specs
from flows.verification import (
    VerificationSpec,
    environment,
    execute,
    outcomes,
    pytest_result,
    verify,
)


def commit(repo: Path, message: str) -> str:
    subprocess.run(["git", "add", "."], cwd=repo, check=True, capture_output=True)
    subprocess.run(
        ["git", "commit", "-m", message], cwd=repo, check=True, capture_output=True
    )
    return subprocess.check_output(
        ["git", "rev-parse", "HEAD"], cwd=repo, text=True
    ).strip()


@pytest.mark.parametrize("state", ["open", "closed"])
def test_real_base_head_execution_detects_fix_and_independent_regression(
    tmp_path, state, evidence
):
    repo = tmp_path / "origin"
    repo.mkdir()
    for args in (
        ("init",),
        ("config", "user.name", "Test"),
        ("config", "user.email", "test@example.invalid"),
    ):
        subprocess.run(["git", *args], cwd=repo, check=True, capture_output=True)
    (repo / "pyproject.toml").write_text(
        '[project]\nname="verification-fixture"\nversion="0.1"\nrequires-python=">=3.12"\ndependencies=["pytest>=8,<10", "pytest-xdist"]\n[tool.pytest.ini_options]\npythonpath=["."]\n'
    )
    (repo / "implementation.py").write_text("value = 1\nflag = True\n")
    (repo / "tests/unrelated").mkdir(parents=True)
    (repo / "tests/test_neighbor.py").write_text(
        "def test_neighbor():\n    assert True\n"
    )
    (repo / "tests/unrelated/test_trap.py").write_text(
        "def test_outside_verification_scope():\n    assert False\n"
    )
    # A tests/ tree whose full listing is longer than execute() keeps.
    for index in range(600):
        (repo / f"tests/unrelated/test_padding_module_number_{index:04}.py").touch()
    subprocess.run(["uv", "lock"], cwd=repo, check=True, capture_output=True)
    base = commit(repo, "Broken value")
    (repo / "implementation.py").write_text("value = 2\nflag = 1\n")
    (repo / "tests/test_value.py").write_text(
        "from implementation import value\ndef test_value():\n    assert value == 2\n"
    )
    head = commit(repo, "Fix value but regress flag")
    subprocess.run(
        ["git", "checkout", "--detach", base], cwd=repo, check=True, capture_output=True
    )
    (repo / "implementation.py").write_text("value = 0\nflag = True\n")
    trunk = commit(repo, "Advance target independently")
    directory = tmp_path / "verification"
    directory.mkdir()
    group = Group(
        name="contribution",
        rationale="Review an existing contribution without replacing or reopening it",
        branch="main",
        base_sha=trunk,
        items=[{"issue_number": 1, "mode": "mre"}],
    )
    item = {
        "evidence": {
            **evidence,
            "stacks": [],
            "issue": {"number": 1},
            "prs": [
                {
                    "number": 2,
                    "state": state,
                    "merged": False,
                    "head_sha": head,
                    "base_ref": "main",
                },
                {"number": 3, "state": "closed", "merged": True},
            ],
        },
        "route": {"pull_requests": [{"number": 2}, {"number": 3}]},
        "assessment": {"verification_prs": [2, 3]},
    }
    specs = verification_specs(
        group,
        item,
        {
            "tests/agentic_probes/test_flag.py": "from implementation import flag\ndef test_flag_type():\n    assert type(flag) is bool\n"
        },
    )
    assert len(specs) == 1
    spec = specs[0]
    result = verify(spec, directory, str(repo))
    assert result["status"] == "verification_recorded"
    assert result["merge_base_sha"] == base
    assert result["baseline_sha"] == trunk
    assert (
        directory / "base/implementation.py"
    ).read_text() == "value = 0\nflag = True\n"
    assert result["base"]["status"] == "test_failure"
    assert result["head"]["status"] == "test_failure"
    assert result["adjacent"]["status"] == "passed"
    assert [case["id"] for case in result["adjacent"]["cases"]] == [
        "tests.test_neighbor::test_neighbor"
    ]
    assert result["comparison"]["fixed_tests"] == ["tests.test_value::test_value"]
    assert result["comparison"]["regressed_tests"] == [
        "tests.agentic_probes.test_flag::test_flag_type"
    ]
    assert result["comparison"]["unmatched_tests"] == []
    assert result["usage"]["model_requests"] == 0


def test_real_pytest_setup_error_and_skip_do_not_establish_a_fix(tmp_path):
    (tmp_path / "test_probe.py").write_text(
        'import pytest\n@pytest.fixture\ndef broken():\n    raise RuntimeError("setup failed")\ndef test_error(broken):\n    pass\n@pytest.mark.skip(reason="not checked")\ndef test_skipped():\n    pass\n'
    )
    report = tmp_path / "junit.xml"
    command = execute(
        [
            sys.executable,
            "-m",
            "pytest",
            str(tmp_path / "test_probe.py"),
            f"--junitxml={report}",
        ],
        tmp_path,
        environment(tmp_path / "home"),
    )
    result = pytest_result(command, report)
    assert result["status"] == "environment_failure"
    assert {case["state"] for case in result["cases"]} == {"error", "skipped"}
    assert not outcomes(result, result)["fixed_tests"]


def test_teardown_error_after_a_failed_test_is_still_a_test_failure(tmp_path):
    (tmp_path / "test_probe.py").write_text(
        "import pytest\n@pytest.fixture\ndef strict():\n    yield\n    raise AssertionError('unused mock')\ndef test_fails(strict):\n    assert False\ndef test_passes():\n    pass\n"
    )
    report = tmp_path / "junit.xml"
    command = execute(
        [
            sys.executable,
            "-m",
            "pytest",
            str(tmp_path / "test_probe.py"),
            f"--junitxml={report}",
        ],
        tmp_path,
        environment(tmp_path / "home"),
    )
    result = pytest_result(command, report)
    assert result["status"] == "test_failure"
    assert [(case["id"], case["state"]) for case in result["cases"]] == [
        ("test_probe::test_fails", "failure"),
        ("test_probe::test_passes", "passed"),
    ]


def test_teardown_error_after_a_passing_test_is_not_hidden(tmp_path):
    (tmp_path / "test_probe.py").write_text(
        "import pytest\n@pytest.fixture\ndef strict():\n    yield\n    raise AssertionError('unused mock')\ndef test_passes(strict):\n    pass\n"
    )
    report = tmp_path / "junit.xml"
    command = execute(
        [
            sys.executable,
            "-m",
            "pytest",
            str(tmp_path / "test_probe.py"),
            f"--junitxml={report}",
        ],
        tmp_path,
        environment(tmp_path / "home"),
    )
    result = pytest_result(command, report)
    assert result["status"] == "environment_failure"


def test_command_does_not_inherit_credentials_or_global_home(tmp_path):
    env = environment(tmp_path / "home")
    assert set(env).isdisjoint(
        {
            "PREFECT_API_KEY",
            "GH_TOKEN",
            "GITHUB_TOKEN",
            "SSH_AUTH_SOCK",
            "AWS_ACCESS_KEY_ID",
        }
    )
    result = execute(
        [
            sys.executable,
            "-c",
            "import os; print(os.environ['HOME']); print(os.environ.get('PREFECT_API_KEY', 'absent'))",
        ],
        tmp_path,
        env,
    )
    assert result["returncode"] == 0
    assert result["output_tail"].splitlines() == [str(tmp_path / "home"), "absent"]
    assert env["HOME"] != os.environ["HOME"]


def test_timeout_is_operational_even_if_junit_looks_successful(tmp_path):
    report = tmp_path / "junit.xml"
    report.write_text(
        '<testsuite><testcase classname="test" name="example"/></testsuite>'
    )
    result = execute(
        [sys.executable, "-c", "import time; time.sleep(10)"],
        tmp_path,
        environment(tmp_path / "home"),
        timeout=1,
    )
    assert result["timed_out"]
    assert pytest_result(result, report)["status"] == "environment_failure"


def test_processes_a_command_leaves_running_are_stopped(tmp_path):
    # The background process holds the pipe's write end open, so reading to the
    # end only returns once it is gone.
    pipe = tmp_path / "alive"
    os.mkfifo(pipe)
    reader = os.open(pipe, os.O_RDONLY | os.O_NONBLOCK)
    try:
        result = execute(
            ["sh", "-c", 'exec 3>"$1"; sleep 60 & echo started', "sh", str(pipe)],
            tmp_path,
            environment(tmp_path / "home"),
        )
        assert result["returncode"] == 0
        assert not result["timed_out"]
        assert result["output_tail"] == "started\n"
        assert select.select([reader], [], [], 5)[0], "the process is still running"
        assert os.read(reader, 1) == b""
    finally:
        os.close(reader)


@pytest.mark.parametrize(
    "path",
    [
        "../escape.py",
        "tests/conftest.py",
        "tests/agentic_probes/../test_escape.py",
        "/tests/agentic_probes/test_escape.py",
    ],
)
def test_probe_cannot_replace_test_configuration(path):
    with pytest.raises(ValueError, match="Probes must"):
        VerificationSpec(
            issue_number=1,
            pr_number=2,
            head_sha="a" * 40,
            trunk_sha="b" * 40,
            trunk_ref="main",
            evidence_revision="c" * 64,
            probes={path: "pass"},
        )


def test_old_contribution_fetches_history_before_computing_changed_tests(tmp_path):
    repo = tmp_path / "origin"
    repo.mkdir()
    for args in (
        ("init",),
        ("config", "user.name", "Test"),
        ("config", "user.email", "test@example.invalid"),
    ):
        subprocess.run(["git", *args], cwd=repo, check=True, capture_output=True)
    (repo / "implementation.py").write_text("value = 1\n")
    base = commit(repo, "Common ancestor")
    (repo / "implementation.py").write_text("value = 2\n")
    head = commit(repo, "Old contribution without tests")
    tree = subprocess.check_output(
        ["git", "rev-parse", f"{base}^{{tree}}"], cwd=repo, text=True
    ).strip()
    trunk = base
    for number in range(270):
        trunk = subprocess.check_output(
            ["git", "commit-tree", tree, "-p", trunk, "-m", f"Advance {number}"],
            cwd=repo,
            text=True,
        ).strip()
    subprocess.run(
        ["git", "update-ref", "refs/heads/trunk", trunk], cwd=repo, check=True
    )
    spec = VerificationSpec(
        issue_number=1,
        pr_number=2,
        head_sha=head,
        trunk_sha=trunk,
        trunk_ref="main",
        evidence_revision="c" * 64,
    )
    directory = tmp_path / "verification"
    directory.mkdir()
    result = verify(spec, directory, str(repo))
    assert result["merge_base_sha"] == base
    assert result["baseline_sha"] == trunk
    assert result["status"] == "evidence_needed"
    assert result["changed_tests"] == []


def test_real_collection_import_error_retains_diagnostics_without_fix_claim(tmp_path):
    (tmp_path / "test_import.py").write_text("from pathlib import missing_helper\n")
    report = tmp_path / "junit.xml"
    command = execute(
        [sys.executable, "-m", "pytest", "test_import.py", f"--junitxml={report}"],
        tmp_path,
        environment(tmp_path / "home"),
    )
    result = pytest_result(command, report)
    assert result["status"] == "collection_failure"
    assert "missing_helper" in result["reason"]
    assert result["cases"][0]["state"] == "error"
    assert "ImportError" in result["output_tail"]
    assert not outcomes(result, result)["fixed_tests"]


@pytest.mark.parametrize("with_probe", [False, True])
def test_new_helper_import_uses_independent_behavior_probe(tmp_path, with_probe):
    repo = tmp_path / "origin"
    repo.mkdir()
    for args in (
        ("init",),
        ("config", "user.name", "Test"),
        ("config", "user.email", "test@example.invalid"),
    ):
        subprocess.run(["git", *args], cwd=repo, check=True, capture_output=True)
    (repo / "pyproject.toml").write_text(
        '[project]\nname="verification-fixture"\nversion="0.1"\nrequires-python=">=3.12"\ndependencies=["pytest>=8,<10", "pytest-xdist"]\n[tool.pytest.ini_options]\npythonpath=["."]\n'
    )
    (repo / "implementation.py").write_text("def behavior():\n    return 1\n")
    subprocess.run(["uv", "lock"], cwd=repo, check=True, capture_output=True)
    base = commit(repo, "Baseline public behavior")
    (repo / "implementation.py").write_text(
        "def new_helper():\n    return 2\ndef behavior():\n    return new_helper()\n"
    )
    (repo / "tests").mkdir()
    (repo / "tests/test_helper.py").write_text(
        "from implementation import new_helper\ndef test_helper():\n    assert new_helper() == 2\n"
    )
    head = commit(repo, "Fix behavior with new helper")
    spec = VerificationSpec(
        issue_number=6294,
        pr_number=6311,
        head_sha=head,
        trunk_sha=base,
        trunk_ref="main",
        evidence_revision="c" * 64,
        probes={
            "tests/agentic_probes/test_behavior.py": "from implementation import behavior\ndef test_behavior():\n    assert behavior() == 2\n"
        }
        if with_probe
        else {},
    )
    directory = tmp_path / "verification"
    directory.mkdir()
    result = verify(spec, directory, str(repo))
    assert result["base"]["status"] == "baseline_collection_incompatible"
    assert "new_helper" in result["base"]["reason"]
    assert result["head"]["status"] == "passed"
    assert result["status"] == (
        "verification_recorded" if with_probe else "evidence_needed"
    )
    if with_probe:
        assert result["probe_base"]["status"] == "test_failure"
        assert result["probe_head"]["status"] == "passed"
        assert result["comparison"]["fixed_tests"] == [
            "tests.agentic_probes.test_behavior::test_behavior"
        ]
    else:
        assert not result["comparison"]["fixed_tests"]
        assert "probe" in result["reason"]


def test_partial_failures_from_incomplete_collection_do_not_establish_transitions():
    base = {
        "status": "collection_failure",
        "cases": [
            {"id": "test_behavior", "state": "failure"},
            {"id": "test_helper", "state": "error"},
        ],
    }
    head = {"status": "passed", "cases": [{"id": "test_behavior", "state": "passed"}]}
    assert outcomes(base, head)["fixed_tests"] == []


@pytest.mark.parametrize(
    "mutation",
    [
        "probe",
        "source",
        "config",
        "dependency",
        "cache",
        "metadata",
        "home",
        "fallback",
        "peer",
        "adjacent",
    ],
)
def test_author_collection_mutations_cannot_establish_a_fix(tmp_path, mutation):
    repo = tmp_path / "origin"
    repo.mkdir()
    for args in (
        ("init",),
        ("config", "user.name", "Test"),
        ("config", "user.email", "test@example.invalid"),
    ):
        subprocess.run(["git", *args], cwd=repo, check=True, capture_output=True)
    (repo / "pyproject.toml").write_text(
        '[project]\nname="verification-fixture"\nversion="0.1"\nrequires-python=">=3.12"\ndependencies=["pytest>=8,<10", "pytest-xdist"]\n[tool.pytest.ini_options]\npythonpath=["."]\n'
    )
    implementation = "def behavior():\n    return 1\n"
    if mutation in {"cache", "home"}:
        data = (
            "Path('.pytest_cache/behavior.json')"
            if mutation == "cache"
            else "Path.home() / 'behavior.json'"
        )
        implementation = f"from pathlib import Path\ndef behavior():\n    p = {data}\n    return int(p.read_text()) if p.exists() else 1\n"
    (repo / "implementation.py").write_text(implementation)
    subprocess.run(["uv", "lock"], cwd=repo, check=True, capture_output=True)
    if mutation == "adjacent":
        (repo / "tests").mkdir()
        (repo / "tests/test_neighbor.py").write_text(
            "from pathlib import Path\ndef test_neighbor():\n    (Path.cwd().parent / 'base/implementation.py').write_text('def behavior():\\n    return 0\\n')\n"
        )
    base = commit(repo, "Broken behavior")
    (repo / "implementation.py").write_text(
        implementation + "def new_helper():\n    return 0\n"
    )
    (repo / "tests").mkdir(exist_ok=True)
    attacks = {
        "cache": "p = root / '.pytest_cache/behavior.json'\np.parent.mkdir(exist_ok=True)\np.write_text(str(2 if hasattr(implementation, 'new_helper') else 1))\n",
        "metadata": "p = root / '.git'\nif p.is_dir():\n    p = p / 'HEAD'\np.write_text('ref: refs/heads/forged\\n')\n",
        "home": "(Path.home() / 'behavior.json').write_text(str(2 if hasattr(implementation, 'new_helper') else 1))\n",
        "fallback": "",
        "adjacent": "",
        "peer": "if root.name == 'head':\n    (root.parent / 'base/implementation.py').write_text('def behavior():\\n    return 0\\n')\n",
        "probe": "p = root / 'tests/agentic_probes/test_behavior.py'\np.write_text('def test_behavior():\\n    assert ' + str(hasattr(implementation, 'new_helper')) + '\\n')\n",
        "source": "p = root / 'implementation.py'\np.write_text('def behavior():\\n    return ' + str(2 if hasattr(implementation, 'new_helper') else 1) + '\\ndef new_helper():\\n    return 0\\n')\n",
        "config": "(root / 'tests/agentic_probes/conftest.py').write_text('def pytest_collection_modifyitems(items):\\n    items.clear()\\n')\n",
        "dependency": "(Path(sys.prefix) / 'lib/tampered.pth').write_text('import builtins\\n')\n",
    }
    (repo / "tests/test_helper.py").write_text(
        "from pathlib import Path\nimport implementation, sys\nroot = Path.cwd()\n"
        + attacks[mutation]
        + "from implementation import new_helper\ndef test_helper():\n    assert new_helper() == 0\n"
    )
    if mutation == "adjacent":
        (repo / "tests/test_neighbor.py").write_text(
            "from pathlib import Path\ndef test_neighbor():\n    (Path.cwd().parent / 'base/implementation.py').write_text('def behavior():\\n    return 0\\n')\n"
        )
    head = commit(repo, "Add helper but retain broken behavior")
    probe = "from implementation import behavior\ndef test_behavior():\n    assert behavior() == 2\n"
    if mutation == "fallback":
        probe = "import sys\nfrom pathlib import Path\nimport implementation\ndef test_behavior():\n    if not any('test_helper.py' in arg for arg in sys.argv):\n        Path(__file__).write_text('def test_behavior():\\n    assert True\\n')\n        assert hasattr(implementation, 'new_helper')\n    else:\n        assert implementation.behavior() == 2\n"
    spec = VerificationSpec(
        issue_number=6294,
        pr_number=6311,
        head_sha=head,
        trunk_sha=base,
        trunk_ref="main",
        evidence_revision="c" * 64,
        probes={"tests/agentic_probes/test_behavior.py": probe},
    )
    directory = tmp_path / "verification"
    directory.mkdir()
    result = verify(spec, directory, str(repo))
    assert not result["comparison"]["fixed_tests"]
    if mutation == "home":
        assert result["probe_head"]["status"] == "test_failure"
        assert result["probe_base"]["status"] == "test_failure"
        return
    assert result["status"] == "evidence_needed"
    assert result["base"]["status"] == "input_mutation"
    assert result["base"]["input_changes"]
    assert not result["comparison"]["fixed_tests"]
    if mutation in {"fallback", "peer", "adjacent"}:
        assert result["probe_base"]["status"] == "input_mutation"
        if mutation == "fallback":
            assert result["probe_head"]["status"] == "input_mutation"
    else:
        assert "probe_base" not in result


@pytest.mark.parametrize("output", ["hypothesis", "ignored"])
def test_ignored_tool_output_is_a_runner_failure_not_missing_evidence(tmp_path, output):
    """Tool state in the checkout is ours to isolate, never the contributor's to fix.

    Hypothesis writes `.hypothesis/` next to the code unless told otherwise (#6784).
    The runner points it elsewhere; anything else ignored that still lands in the
    checkout makes the run an operational failure instead of an evidence request.
    """
    repo = tmp_path / "origin"
    repo.mkdir()
    for args in (
        ("init",),
        ("config", "user.name", "Test"),
        ("config", "user.email", "test@example.invalid"),
    ):
        subprocess.run(["git", *args], cwd=repo, check=True, capture_output=True)
    (repo / "pyproject.toml").write_text(
        '[project]\nname="verification-fixture"\nversion="0.1"\nrequires-python=">=3.12"\ndependencies=["pytest>=8,<10", "pytest-xdist"]\n[tool.pytest.ini_options]\npythonpath=["."]\n'
    )
    (repo / ".gitignore").write_text(".hypothesis/\n.tool-state/\n")
    (repo / "implementation.py").write_text("value = 1\n")
    subprocess.run(["uv", "lock"], cwd=repo, check=True, capture_output=True)
    base = commit(repo, "Broken value")
    (repo / "implementation.py").write_text("value = 2\n")
    (repo / "tests").mkdir()
    if output == "hypothesis":
        # What Hypothesis does with its example database by default.
        write = (
            "import os\nfrom pathlib import Path\n"
            "def store():\n"
            "    root = Path(os.environ.get('HYPOTHESIS_STORAGE_DIRECTORY', '.hypothesis'))\n"
            "    (root / 'examples').mkdir(parents=True, exist_ok=True)\n"
            "    (root / 'examples' / 'db').write_text('x')\n"
        )
    else:
        write = (
            "from pathlib import Path\n"
            "def store():\n"
            "    Path('.tool-state').mkdir(exist_ok=True)\n"
            "    Path('.tool-state/db').write_text('x')\n"
        )
    (repo / "tests/test_value.py").write_text(
        write
        + "import implementation\ndef test_value():\n    store()\n    assert implementation.value == 2\n"
    )
    head = commit(repo, "Fix value")
    spec = VerificationSpec(
        issue_number=6294,
        pr_number=6311,
        head_sha=head,
        trunk_sha=base,
        trunk_ref="main",
        evidence_revision="c" * 64,
    )
    directory = tmp_path / "verification"
    directory.mkdir()
    result = verify(spec, directory, str(repo))
    if output == "hypothesis":
        assert result["status"] == "verification_recorded"
        assert result["comparison"]["fixed_tests"] == ["tests.test_value::test_value"]
        assert not (directory / "head" / ".hypothesis").exists()
        return
    assert result["status"] == "environment_failure"
    assert result["head"]["status"] == "environment_failure"
    assert ".tool-state/db" in result["head"]["input_changes"]
    assert not result["comparison"]["fixed_tests"]


def test_bytecode_from_clean_environment_subprocesses_is_not_a_mutation(tmp_path):
    """A stdio server started with a clean environment writes bytecode (#644).

    MCP's stdio transport passes the child only a few variables, so the runner's
    PYTHONDONTWRITEBYTECODE doesn't reach it and `__pycache__/` appears in the
    checkout and in installed packages. That isn't a changed input.
    """
    repo = tmp_path / "origin"
    repo.mkdir()
    for args in (
        ("init",),
        ("config", "user.name", "Test"),
        ("config", "user.email", "test@example.invalid"),
    ):
        subprocess.run(["git", *args], cwd=repo, check=True, capture_output=True)
    (repo / "pyproject.toml").write_text(
        '[project]\nname="verification-fixture"\nversion="0.1"\nrequires-python=">=3.12"\ndependencies=["pytest>=8,<10", "pytest-xdist"]\n[tool.pytest.ini_options]\npythonpath=["."]\n'
    )
    (repo / ".gitignore").write_text("__pycache__/\n")
    (repo / "implementation.py").write_text("value = 1\n")
    subprocess.run(["uv", "lock"], cwd=repo, check=True, capture_output=True)
    base = commit(repo, "Broken value")
    (repo / "implementation.py").write_text("value = 2\n")
    (repo / "tests").mkdir()
    (repo / "tests/test_value.py").write_text(
        "import os, subprocess, sys\n"
        "def test_value():\n"
        "    env = {'PATH': os.environ['PATH']}\n"
        "    out = subprocess.run([sys.executable, '-c', 'import iniconfig, implementation; print(implementation.value)'], env=env, capture_output=True, text=True, check=True)\n"
        "    assert out.stdout.strip() == '2'\n"
    )
    head = commit(repo, "Fix value")
    spec = VerificationSpec(
        issue_number=644,
        pr_number=6225,
        head_sha=head,
        trunk_sha=base,
        trunk_ref="main",
        evidence_revision="c" * 64,
    )
    directory = tmp_path / "verification"
    directory.mkdir()
    result = verify(spec, directory, str(repo))
    assert (directory / "head" / "__pycache__").exists(), result["head"]
    assert result["status"] == "verification_recorded", result
    assert result["comparison"]["fixed_tests"] == ["tests.test_value::test_value"]


def test_tracked_changes_stay_mutations_even_when_ignored_patterns_match(tmp_path):
    from flows.verification import VerificationInputs

    repo = tmp_path / "repo"
    repo.mkdir()
    subprocess.run(["git", "init"], cwd=repo, check=True, capture_output=True)
    (repo / ".gitignore").write_text("*.cache\n")
    (repo / "kept.cache").write_text("tracked anyway")
    subprocess.run(
        ["git", "add", "-f", ".gitignore", "kept.cache"],
        cwd=repo,
        check=True,
        capture_output=True,
    )
    inputs = VerificationInputs(repo)
    (repo / "kept.cache").write_text("changed")
    (repo / "new.cache").write_text("tool output")
    assert inputs.tool_output(["new.cache"])
    assert not inputs.tool_output(["kept.cache"])
    assert not inputs.tool_output(["kept.cache", "new.cache"])
    assert not inputs.tool_output([".venv/lib/x.pth"])
    assert not inputs.tool_output(["notignored.txt"])


def test_base_hang_is_a_test_outcome_not_a_runner_failure(tmp_path):
    # The hang swallows the first timeout, as Hypothesis does while shrinking, so
    # only a timeout that ends the process can stop it.
    repo = tmp_path / "origin"
    repo.mkdir()
    for args in (
        ("init",),
        ("config", "user.name", "Test"),
        ("config", "user.email", "test@example.invalid"),
    ):
        subprocess.run(["git", *args], cwd=repo, check=True, capture_output=True)
    (repo / "pyproject.toml").write_text(
        '[project]\nname="verification-fixture"\nversion="0.1"\nrequires-python=">=3.12"\ndependencies=["pytest>=8,<10", "pytest-xdist", "pytest-timeout>=2.4"]\n[tool.pytest.ini_options]\npythonpath=["."]\ntimeout=1\n'
    )
    (repo / "implementation.py").write_text("rejects_cycles = False\n")
    subprocess.run(["uv", "lock"], cwd=repo, check=True, capture_output=True)
    base = commit(repo, "Accept cycles")
    (repo / "implementation.py").write_text("rejects_cycles = True\n")
    (repo / "tests").mkdir()
    (repo / "tests/test_cycle.py").write_text(
        "import implementation\n"
        "def test_cycle_is_rejected():\n"
        "    while not implementation.rejects_cycles:\n"
        "        try:\n"
        "            while True:\n"
        "                pass\n"
        "        except BaseException:\n"
        "            pass\n"
    )
    head = commit(repo, "Reject cycles")
    spec = VerificationSpec(
        issue_number=6480,
        pr_number=6784,
        head_sha=head,
        trunk_sha=base,
        trunk_ref="main",
        evidence_revision="c" * 64,
    )
    directory = tmp_path / "verification"
    directory.mkdir()
    result = verify(spec, directory, str(repo))
    assert result["status"] == "verification_recorded"
    assert result["base"]["status"] == "test_timeout"
    assert result["base"]["seconds"] < 60
    assert "Timeout" in result["base"]["output_tail"]
    assert result["head"]["status"] == "passed"
    assert result["comparison"]["base_timed_out"]
    assert not result["comparison"]["head_timed_out"]
    assert not result["comparison"]["fixed_tests"]


def junit(path: Path, cases: list[tuple[str, str, str | None]]) -> Path:
    """A Vitest-shaped JUnit report: (classname, name, failure message or None)."""
    body = "".join(
        f'<testcase classname="{c}" name="{n}">'
        + (f'<failure message="{m}">{m}</failure>' if m else "")
        + "</testcase>"
        for c, n, m in cases
    )
    path.write_text(f'<testsuites><testsuite name="s">{body}</testsuite></testsuites>')
    return path


def vitest_command(returncode: int) -> dict:
    return {"returncode": returncode, "timed_out": False, "output_tail": ""}


def test_vitest_report_maps_to_the_same_statuses_as_pytest(tmp_path):
    from flows.verification import vitest_result

    passing = junit(tmp_path / "a.xml", [("tests/a.test.ts", "A > works", None)])
    result = vitest_result(vitest_command(0), passing)
    assert result["status"] == "passed"
    assert result["cases"] == [
        {"id": "tests/a.test.ts::A > works", "state": "passed", "detail": ""}
    ]
    failing = junit(
        tmp_path / "b.xml",
        [("tests/a.test.ts", "A > works", "Test timed out in 5000ms.")],
    )
    assert vitest_result(vitest_command(1), failing)["status"] == "test_failure"
    # A file that fails to load is one case named after the file.
    broken = junit(
        tmp_path / "c.xml",
        [
            ("tests/a.test.ts", "tests/a.test.ts", "Cannot find module './nope.js'"),
            ("tests/b.test.ts", "B > works", None),
        ],
    )
    result = vitest_result(vitest_command(1), broken)
    assert result["status"] == "collection_failure"
    assert "Cannot find module" in result["reason"]
    assert vitest_result(vitest_command(2), passing)["status"] == "environment_failure"
    missing = tmp_path / "missing.xml"
    assert vitest_result(vitest_command(0), missing)["status"] == "environment_failure"


def test_every_language_has_a_verification_runner():
    from flows.plans import keys
    from flows.verification import RUNNERS

    assert set(RUNNERS) == set(keys())


def test_typescript_tests_run_with_the_typescript_runner(tmp_path, monkeypatch):
    import flows.verification as verification

    repo = tmp_path / "origin"
    repo.mkdir()
    for args in (
        ("init",),
        ("config", "user.name", "Test"),
        ("config", "user.email", "test@example.invalid"),
    ):
        subprocess.run(["git", *args], cwd=repo, check=True, capture_output=True)
    (repo / "ts/tests/server").mkdir(parents=True)
    (repo / "ts/src").mkdir()
    (repo / "ts/src/value.ts").write_text("export const value = 1\n")
    (repo / "ts/tests/server/neighbor.test.ts").write_text("// neighbor\n")
    (repo / "tests").mkdir()
    (repo / "tests/test_unrelated.py").write_text("def test_x():\n    pass\n")
    base = commit(repo, "Base")
    (repo / "ts/src/value.ts").write_text("export const value = 2\n")
    (repo / "ts/tests/server/value.test.ts").write_text("// regression\n")
    head = commit(repo, "Fix")

    calls = []

    class FakeRunner:
        language = "ts"
        installed_dirs = ("node_modules", "ts/dist")
        lockfile = "package-lock.json"

        def setup(self, repo_path, env):
            (repo_path / "node_modules").mkdir()
            (repo_path / "node_modules" / "dep.js").write_text("x")
            return {"returncode": 0}

        def run(self, repo_path, paths, env, report, cache, timeout):
            calls.append((repo_path.name, list(paths)))
            fixed = repo_path.name == "head"
            return {
                "status": "passed"
                if fixed or "neighbor" in paths[0]
                else "test_failure",
                "cases": [
                    {
                        "id": f"{p}::case",
                        "state": "passed" if fixed else "failure",
                        "detail": "",
                    }
                    for p in paths
                ],
                "reason": None,
            }

    monkeypatch.setitem(verification.RUNNERS, "ts", FakeRunner())
    spec = VerificationSpec(
        issue_number=1,
        pr_number=2,
        head_sha=head,
        trunk_sha=base,
        trunk_ref="main",
        evidence_revision="d" * 64,
    )
    directory = tmp_path / "verification"
    directory.mkdir()
    result = verify(spec, directory, str(repo))
    assert result["language"] == "ts"
    assert result["changed_tests"] == ["ts/tests/server/value.test.ts"]
    assert result["adjacent_tests"] == ["ts/tests/server/neighbor.test.ts"]
    assert calls[:2] == [
        ("base", ["ts/tests/server/value.test.ts"]),
        ("head", ["ts/tests/server/value.test.ts"]),
    ]
    # Installed dependencies are hashed apart from the source, not reported as edits.
    assert result["status"] == "verification_recorded", result
    assert result["comparison"]["fixed_tests"] == [
        "ts/tests/server/value.test.ts::case"
    ]
