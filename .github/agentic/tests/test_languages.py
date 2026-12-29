import inspect
import json
import re
from pathlib import Path

import yaml

from flows.plans import (
    is_library,
    keys,
    label,
    language_of_test_file,
    languages,
)
from flows.verification import RUNNERS

REPO = Path(__file__).resolve().parents[3]


def test_languages_come_from_the_shared_map():
    configured = json.loads((REPO / ".github/languages.json").read_text())
    assert keys() == tuple(configured)
    assert label("ts") == "lang:ts"


def test_test_files_map_to_their_language():
    assert language_of_test_file("tests/server/test_tools.py") == "python"
    assert language_of_test_file("tests/test_x.py") == "python"
    assert language_of_test_file("ts/tests/server/server.test.ts") == "ts"
    assert language_of_test_file("ts/tests/cli.test.ts") == "ts"
    assert language_of_test_file("tests/conftest.py") is None
    assert language_of_test_file("ts/tests/helpers/http.ts") is None
    assert language_of_test_file("fastmcp_slim/fastmcp/server.py") is None


def test_every_language_testing_skill_reaches_the_roles_that_run_tests():
    manifest = json.loads(
        (REPO / ".github/agentic/workflows/stack-skills.json").read_text()
    )
    for path in [language["skill"] for language in languages().values()]:
        assert (REPO / path).is_file(), path
        for role in ("reproduce", "pr_review", "triage_review"):
            assert path in manifest["roles"][role], (role, path)


def test_every_language_can_be_tested_judged_and_fixed():
    assert set(RUNNERS) == set(languages())
    for key, language in languages().items():
        assert re.compile(language["tests"]), key
        for folder in language["library"]:
            assert (REPO / folder).is_dir(), (key, folder)
            assert is_library(f"{folder}x"), (key, folder)
    assert not is_library("tests/test_x.py") and not is_library(".github/x.py")
    # Go and Zig keep these beside the code people install.
    for path in ("go/server_test.go", "zig/src/tests.zig", "go/README.md"):
        assert not is_library(path), path


def test_typescript_roles_can_install_the_verifier_node_release():
    from flows.plans import COMMON, NODE_SETUP, OBJECTIVES
    from flows.verification import install_tools

    for role in ("reproduce", "pr_review"):
        assert NODE_SETUP in OBJECTIVES[role]
    prompts = COMMON + "".join(OBJECTIVES.values())
    assert "NODE_SETUP" not in prompts and "TIME_BUDGET" not in prompts
    assert "node-v22.24.0-linux-x64" in inspect.getsource(install_tools)
    assert "node-v22.24.0-linux-x64" in NODE_SETUP


def test_every_language_publishes_release_records():
    workflow = yaml.safe_load(
        (REPO / ".github/workflows/publish-release-records.yml").read_text()
    )
    # YAML 1.1 reads the `on` key as true.
    publishers = workflow[True]["workflow_run"]["workflows"]
    released = {name.removesuffix(" release") for name in publishers}
    names = {language["name"] for language in languages().values()}
    # Python's packages each have their own PyPI workflow.
    assert "Publish fastmcp to PyPI" in publishers
    assert names - {"Python"} <= released
