import json
import os
import shutil
import subprocess
import sys
import tomllib
from pathlib import Path

import pytest
import yaml
from packaging.requirements import Requirement
from prefect.server.events.schemas.automations import AutomationCore

ROOT = Path(__file__).resolve().parents[1]
TRIGGERS = ("fastmcp-triage-on-github-issue", "fastmcp-triage-on-github-pr")

FAKE_UV = """\
import json, os, pathlib, sys
if sys.argv[1] == "export":
    print("prefect==3.9.8")
    print("pywin32==312 ; sys_platform == 'win32'")
    print("pendulum==3.3.0 ; python_full_version < '3.13'")
    if "--group=memory-server" in sys.argv:
        print("fastmcp==4.2.11")
    sys.exit(0)
if sys.argv[1:4] == ["run", "--locked", "python"]:
    os.execv(sys.executable, [sys.executable, *sys.argv[4:]])
state = pathlib.Path(os.environ["STATE"])
args = sys.argv[sys.argv.index("--no-prompt") + 1 :]
automations = json.loads((state / "automations.json").read_text())
if args[0] == "deploy":
    prefect_file = json.loads(pathlib.Path(args[2]).read_text())
    (state / "deploy.json").write_text(
        json.dumps({
            "ref": os.environ["FASTMCP_AGENTIC_REF"],
            "args": args[1:],
            "prefect_file": prefect_file,
        })
    )
    with (state / "calls.jsonl").open("a") as calls:
        calls.write(json.dumps({"method": "DEPLOY", "path": "", "body": None}) + "\\n")
    sys.exit(0)
method, path = args[1], args[2]
body = json.loads(pathlib.Path(args[4][1:]).read_text()) if len(args) > 4 else None
with (state / "calls.jsonl").open("a") as calls:
    calls.write(json.dumps({"method": method, "path": path, "body": body}) + "\\n")
if path == "/execution-plans/validate":
    print(json.dumps({"valid": body["plan"] != {"invalid": True}}))
elif path == "/automations/filter":
    print(json.dumps(automations))
elif path == "/flow_runs/filter":
    (state / "active-filter.json").write_text(json.dumps(body))
    print(os.environ.get("ACTIVE_RUNS", "[]"))
elif method == "POST" and path == "/flows/":
    print(json.dumps({"id": "flow-" + body["name"]}))
elif method == "POST" and path.endswith("/execution-plan/versions"):
    print(json.dumps({"id": "version-of-" + path.split("/")[2]}))
elif path.endswith("/activate"):
    print("{}")
elif method == "GET" and path.endswith("/execution-plan/schedules"):
    # Each flow already has one schedule the file keeps and one it dropped.
    print(json.dumps({"schedules": [
        {"id": "kept", "name": "morning" if "digest" in path else "daily"},
        {"id": "stale", "name": "retired-schedule"},
    ]}))
elif "/execution-plan/schedules" in path:
    print("{}")
elif method == "GET" and path.startswith("/deployments/name/"):
    if "digest" not in path:
        sys.exit("404 Not Found")
    print(json.dumps({"id": "old-digest-deployment"}))
elif method == "DELETE" and path.startswith("/deployments/"):
    print("")
elif method == "GET" and path.startswith("/flows/name/"):
    if "audit" not in path:
        sys.exit("404 Not Found")
    print(json.dumps({"id": "old-audit-flow"}))
elif method == "DELETE" and path.startswith("/flows/"):
    print("")
elif path == "/variables/name/fastmcp_triage_config":
    config = json.loads((state / "config.json").read_text())
    if method == "PATCH":
        config.update(body)
        (state / "config.json").write_text(json.dumps(config))
    print(json.dumps(config))
elif method == "PUT" and path.startswith("/automations/"):
    automation_id = path.rsplit("/", 1)[1]
    (state / f"put-{automation_id}.json").write_text(json.dumps(body))
    for automation in automations:
        if automation["id"] == automation_id:
            automation.update(body)
    (state / "automations.json").write_text(json.dumps(automations))
else:
    sys.exit(f"unexpected call {args}")
"""

FAKE_GH = """\
import sys
print(sys.argv[sys.argv.index("api") + 1].rsplit("/", 1)[1])
"""


def git(repo: Path, *args: str) -> str:
    return subprocess.run(
        ["git", "-C", str(repo), *args], check=True, capture_output=True, text=True
    ).stdout.strip()


def automation(name: str, number: int, source_sha: str) -> dict:
    return {
        "id": f"{number}1111111-1111-4111-8111-111111111111",
        "created": "2026-11-01T00:00:00Z",
        "workspace": "w",
        "name": name,
        "description": "",
        "enabled": True,
        "trigger": {
            "type": "event",
            "posture": "Reactive",
            "threshold": 1,
            "within": 60,
            "expect": ["fastmcp.github.issues.opened"],
            "match": {},
            "match_related": {},
            "after": [],
            "for_each": ["prefect.resource.id"],
        },
        "actions": [
            {
                "type": "run-deployment",
                "source": "selected",
                "deployment_id": "22222222-2222-4222-8222-222222222222",
                "job_variables": None,
                "parameters": {
                    "controller_id": "c",
                    "runtime": {
                        "source_sha": source_sha,
                        "plans": {
                            role: {"flow_id": f"{role}-flow", "version_id": "old"}
                            for role in ("assess", "reproduce", "triage_review")
                        },
                        "triage_plan": {"flow_id": "triage-flow", "version_id": "old"},
                        # Retired since: deploy drops them from the runtime.
                        "triage_verify_id": "v",
                        "triage_finalize_id": "f",
                    },
                },
            }
        ],
        "actions_on_trigger": [],
        "actions_on_resolve": [],
    }


@pytest.fixture
def stack(tmp_path):
    repo = tmp_path / "repo"
    agentic = repo / ".github/agentic"
    agentic.mkdir(parents=True)
    # The checkout under deploy has no copy of the driver, like a rollback target
    # that predates it.
    shutil.copytree(ROOT / "workflows", agentic / "workflows")
    shutil.copytree(ROOT / "code-plans", agentic / "code-plans")
    shutil.copy(ROOT / "prefect.yaml", agentic)
    git(repo, "init", "-q")
    git(repo, "-c", "user.name=t", "-c", "user.email=t@t", "add", ".")
    git(repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "live")
    live = git(repo, "rev-parse", "HEAD")

    state = tmp_path / "state"
    state.mkdir()
    automations = [automation(name, i, live) for i, name in enumerate(TRIGGERS, 1)]
    (state / "automations.json").write_text(json.dumps(automations))
    pr_review_plan = {"flow_id": "pr_review-flow", "version_id": "old"}
    config = {
        "value": {
            "github_writes": "on",
            "pr_review": {"plan": pr_review_plan},
            "memory_server": {"url": "https://memory.example/mcp"},
        }
    }
    (state / "config.json").write_text(json.dumps(config))
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    for name, source in (("uv", FAKE_UV), ("gh", FAKE_GH)):
        executable = bin_dir / name
        executable.write_text(f"#!{sys.executable}\n{source}")
        executable.chmod(0o755)

    def commit(path: str, content: str) -> str:
        (agentic / path).parent.mkdir(parents=True, exist_ok=True)
        (agentic / path).write_text(content)
        git(repo, "-c", "user.name=t", "-c", "user.email=t@t", "add", ".")
        git(repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", path)
        return git(repo, "rev-parse", "HEAD")

    def pin(name: str, source_sha: str) -> None:
        current = json.loads((state / "automations.json").read_text())
        for item in current:
            if item["name"] == name:
                item["actions"][0]["parameters"]["runtime"]["source_sha"] = source_sha
        (state / "automations.json").write_text(json.dumps(current))

    def deploy(active_runs: list | None = None) -> subprocess.CompletedProcess:
        return subprocess.run(
            ["bash", str(ROOT / "scripts/agentic_stack.sh"), "deploy"],
            env={
                **os.environ,
                "FASTMCP_AGENTIC_DIR": str(agentic),
                "PATH": str(bin_dir) + os.pathsep + os.environ["PATH"],
                "STATE": str(state),
                "ACTIVE_RUNS": json.dumps(active_runs or []),
                "PREFECT_API_URL": "https://api.prefect.cloud/api/accounts/a/workspaces/w",
            },
            capture_output=True,
            text=True,
        )

    deploy.pin = pin
    return commit, deploy, state, live


def test_deploy_registers_and_repins_both_automations(stack):
    commit, deploy, state, live = stack
    revision = commit("notes.txt", "code change\n")

    result = deploy()

    assert result.returncode == 0, result.stderr
    assert f"Deployed {revision} (was {live})" in result.stdout
    registered = json.loads((state / "deploy.json").read_text())
    assert registered["ref"] == revision
    assert registered["args"][0] == "--prefect-file"
    names = registered["args"][2:][1::2]
    drained = set(
        json.loads((state / "active-filter.json").read_text())["deployments"]["name"][
            "any_"
        ]
    )
    # Scheduled flows always have a run queued, so deploys don't wait on them;
    # contributor-reassess is a manual run; a PR review clones its own
    # pinned revision, so a deploy doesn't need to wait for one either; the
    # stats flow never touches triage state.
    assert set(names) == drained | {
        "fastmcp-stats",
        "cloud-triage-memory-sync",
        "cloud-triage-follow-through",
        "cloud-pr-review",
        "cloud-triage-health",
        "contributor-reassess",
    }
    # Every deployment in prefect.yaml is registered, so a new one can't be left out.
    declared = yaml.safe_load((ROOT / "prefect.yaml").read_text())["deployments"]
    assert set(names) == {deployment["name"] for deployment in declared}
    puts = sorted(state.glob("put-*.json"))
    assert len(puts) == 2
    for put in puts:
        body = json.loads(put.read_text())
        assert body["actions"][0]["parameters"]["runtime"]["source_sha"] == revision
        assert "id" not in body and "workspace" not in body
        AutomationCore.model_validate(body)


def test_deploy_installs_the_locked_versions(stack):
    commit, deploy, state, _ = stack
    commit("notes.txt", "code change\n")

    assert deploy().returncode == 0
    # Markers are settled for Cloud's Linux and Python 3.12.
    flows = ["prefect==3.9.8", "pendulum==3.3.0"]
    registered = json.loads((state / "deploy.json").read_text())["prefect_file"]
    for deployment in registered["deployments"]:
        variables = deployment["work_pool"]["job_variables"]
        assert variables["pip_packages"] == flows
        # Cloud's managed pool refuses exact versions such as 3.9.8-python3.12.
        assert variables["image"] == "prefecthq/prefect:3-python3.12"
    calls = map(json.loads, (state / "calls.jsonl").read_text().splitlines())
    declared = [
        tomllib.loads(
            "\n".join(
                line.removeprefix("# ")
                for line in node["script"].split("# ///", 2)[1].splitlines()[1:]
            )
        )["dependencies"]
        for call in calls
        if call["path"].endswith("/execution-plan/versions")
        for node in call["body"]["plan"]["nodes"].values()
        if node["kind"] == "CodeNode"
    ]
    assert flows in declared and [*flows, "fastmcp==4.2.11"] in declared
    assert all(d in (flows, [*flows, "fastmcp==4.2.11"]) for d in declared)


def test_deploy_of_a_commit_without_placeholders_keeps_its_packages(stack):
    commit, deploy, state, _ = stack
    old = yaml.safe_load((ROOT / "prefect.yaml").read_text())
    for deployment in old["deployments"]:
        deployment["work_pool"]["job_variables"] |= {
            "image": "prefecthq/prefect:3-python3.12",
            "pip_packages": ["prefect==3.8.2"],
        }
    commit("prefect.yaml", yaml.safe_dump(old))

    assert deploy().returncode == 0
    registered = json.loads((state / "deploy.json").read_text())["prefect_file"]
    for deployment in registered["deployments"]:
        variables = deployment["work_pool"]["job_variables"]
        assert variables["pip_packages"] == ["prefect==3.8.2"]
        assert variables["image"] == "prefecthq/prefect:3-python3.12"


def test_servers_accept_the_locked_versions():
    # The two MCP servers deploy from their own package lists, not from uv.lock.
    locked = {
        package["name"]: package["version"]
        for package in tomllib.loads((ROOT / "uv.lock").read_text())["package"]
    }
    declared = (ROOT / "contributor_graph/requirements.txt").read_text().split()
    for path in ("fastmcp.json", "contributor_graph/fastmcp.json"):
        config = json.loads((ROOT / path).read_text())
        declared += config["environment"]["dependencies"]
    for line in declared:
        requirement = Requirement(line)
        assert requirement.specifier.contains(locked[requirement.name]), line


def test_deploy_publishes_code_plans_at_the_deployed_commit(stack):
    commit, deploy, state, _ = stack
    revision = commit("notes.txt", "code change\n")

    result = deploy()

    assert result.returncode == 0, result.stderr
    calls = [
        json.loads(line) for line in (state / "calls.jsonl").read_text().splitlines()
    ]
    published = {
        call["path"]: call["body"]["plan"]
        for call in calls
        if call["path"].endswith("/execution-plan/versions")
    }
    assert set(published) == {
        "/flows/flow-fastmcp-stack-digest/execution-plan/versions",
        "/flows/flow-fastmcp-stack-backlog/execution-plan/versions",
        "/flows/flow-fastmcp-triage-item/execution-plan/versions",
        "/flows/flow-fastmcp-fix-batch/execution-plan/versions",
        "/flows/flow-fastmcp-goals/execution-plan/versions",
    }
    # The audit's flow was folded into the digest, so deploy removes it.
    assert {"method": "DELETE", "path": "/flows/old-audit-flow", "body": None} in calls
    for plan in published.values():
        scripts = [
            node["script"]
            for node in plan["nodes"].values()
            if node["kind"] == "CodeNode"
        ]
        assert scripts and all(f'SOURCE_SHA = "{revision}"' in s for s in scripts)
        # No workspace detail is committed; deploy fills it in.
        text = json.dumps(plan)
        assert "__PREFECT_API_URL__" not in text
        assert "__MEMORY_SERVER_URL__" not in text
        assert "https://api.prefect.cloud/api/accounts/a/workspaces/w" in text
    schedules = [
        (
            call["method"],
            call["path"].rsplit("/", 1)[1],
            (call["body"] or {}).get("name"),
        )
        for call in calls
        if "/execution-plan/schedules" in call["path"] and call["method"] != "GET"
    ]
    # The digest keeps "morning", gains "monday" and "check"; the backlog gains
    # and the goals check "hourly" and the fix batch "weekday". A schedule its file
    # doesn't name is removed from each flow, so those three and the unscheduled item
    # flow drop both existing ones.
    assert sorted(schedules) == sorted(
        [
            ("PATCH", "kept", "morning"),
            ("POST", "schedules", "monday"),
            ("POST", "schedules", "check"),
            ("POST", "schedules", "hourly"),
            ("POST", "schedules", "hourly"),
            ("POST", "schedules", "weekday"),
            ("DELETE", "kept", None),
            ("DELETE", "kept", None),
            ("DELETE", "kept", None),
            ("DELETE", "kept", None),
            ("DELETE", "stale", None),
            ("DELETE", "stale", None),
            ("DELETE", "stale", None),
            ("DELETE", "stale", None),
            ("DELETE", "stale", None),
        ]
    )
    assert {
        "method": "DELETE",
        "path": "/deployments/old-digest-deployment",
        "body": None,
    } in calls
    assert (
        "removed deployment fastmcp-triage-digest/cloud-triage-digest" in result.stdout
    )


def test_deploy_without_code_plans_changes_nothing(stack):
    commit, deploy, state, _ = stack
    repo = state.parent / "repo"
    git(repo, "rm", "-rq", ".github/agentic/code-plans")
    commit("notes.txt", "code change\n")

    result = deploy()

    assert result.returncode != 0
    assert "No code-node plans" in result.stderr
    assert not list(state.glob("put-*.json"))
    assert not (state / "calls.jsonl").exists() or not any(
        "/execution-plan/" in line
        for line in (state / "calls.jsonl").read_text().splitlines()
    )


def test_deploy_retry_finishes_a_partial_repin(stack):
    commit, deploy, state, live = stack
    revision = commit("notes.txt", "code change\n")
    deploy.pin(TRIGGERS[0], revision)

    result = deploy()

    assert result.returncode == 0, result.stderr
    assert f"Deployed {revision} (was {live})" in result.stdout
    assert len(list(state.glob("put-*.json"))) == 2


def test_deploy_refuses_automations_on_several_other_commits(stack):
    commit, deploy, state, _ = stack
    other = commit("other.txt", "x\n")
    commit("notes.txt", "code change\n")
    deploy.pin(TRIGGERS[0], other)

    result = deploy()

    assert result.returncode != 0
    assert "pinned to several commits" in result.stderr
    assert not (state / "deploy.json").exists()


def test_deploy_proceeds_when_plan_modules_change_but_no_plan_does(stack):
    # #7187 only touched an output validator in plans.py.
    commit, deploy, state, live = stack
    revision = commit("flows/plans.py", "# runtime-only change\n")

    result = deploy()

    assert result.returncode == 0, result.stderr
    assert f"Deployed {revision} (was {live})" in result.stdout


def test_deploy_is_a_no_op_for_the_live_commit(stack):
    _, deploy, state, live = stack

    result = deploy()

    assert result.returncode == 0, result.stderr
    assert f"Already deployed {live}" in result.stdout
    assert not (state / "deploy.json").exists()


def test_deploy_waits_for_in_flight_runs(stack):
    commit, deploy, state, _ = stack
    commit("notes.txt", "code change\n")

    result = deploy([{"name": "fastmcp-stack-intake-1", "state_type": "RUNNING"}])

    assert result.returncode == 1
    assert "fastmcp-stack-intake-1 RUNNING" in result.stderr
    assert not (state / "deploy.json").exists()
    assert not list(state.glob("put-*.json"))


def calls(state: Path) -> list[dict]:
    return [
        json.loads(line) for line in (state / "calls.jsonl").read_text().splitlines()
    ]


def test_deploy_leaves_plans_alone_when_none_changed(stack):
    commit, deploy, state, _ = stack
    commit("workflows/stack-models.json", "{}")

    result = deploy()

    assert result.returncode == 0, result.stderr
    made = calls(state)
    assert not any(
        call["path"].startswith(("/flows/assess", "/flows/triage")) for call in made
    )
    # The config is read for the memory server URL, never changed.
    assert not any(
        call["path"].startswith("/variables/") and call["method"] != "GET"
        for call in made
    )
    for put in sorted(state.glob("put-*.json")):
        runtime = json.loads(put.read_text())["actions"][0]["parameters"]["runtime"]
        assert runtime["plans"]["triage_review"]["version_id"] == "old"
        assert "triage_plan" not in runtime


def test_deploy_refuses_a_changed_plan_without_a_pinned_flow(stack):
    commit, deploy, state, _ = stack
    commit("workflows/fastmcp-stack-newrole.plan.json", "{}")

    result = deploy()

    assert result.returncode == 1
    assert (
        "No pinned flow for workflows/fastmcp-stack-newrole.plan.json" in result.stderr
    )
    assert not (state / "deploy.json").exists()


def test_deploy_skips_plans_of_retired_roles(stack):
    commit, deploy, state, _ = stack
    commit("workflows/fastmcp-stack-assess.plan.json", "{}")

    result = deploy()

    assert result.returncode == 0, result.stderr
    assert not any(call["path"].startswith("/flows/assess") for call in calls(state))


def test_deploy_publishes_activates_and_pins_changed_plans(stack):
    commit, deploy, state, _ = stack
    commit(
        "workflows/fastmcp-stack-triage_review.plan.json",
        '{"changed": "review", "url": "__MEMORY_SERVER_URL__"}',
    )
    revision = commit(
        "workflows/fastmcp-stack-pr_review.plan.json", '{"changed": "pr"}'
    )

    result = deploy()

    assert result.returncode == 0, result.stderr
    made = calls(state)
    published = {
        call["path"].split("/")[2]: call["body"]["plan"]
        for call in made
        if call["path"].endswith("/execution-plan/versions")
        and call["path"].startswith("/flows/")
        and not call["path"].startswith("/flows/flow-")
    }
    assert published == {
        "triage_review-flow": {
            "changed": "review",
            "url": "https://memory.example/mcp",
        },
        "pr_review-flow": {"changed": "pr"},
    }
    activated = [
        call["path"]
        for call in made
        if call["path"].endswith("/activate")
        and not call["path"].startswith("/flows/flow-")
    ]
    assert sorted(activated) == sorted(
        f"/flows/{role}-flow/execution-plan/versions/version-of-{role}-flow/activate"
        for role in ("triage_review", "pr_review")
    )
    # Plans go live only after registration, right before the repin.
    order = [call["method"] for call in made]
    first_activation = next(
        i for i, call in enumerate(made) if call["path"] in activated
    )
    assert order.index("DEPLOY") < first_activation
    for put in sorted(state.glob("put-*.json")):
        runtime = json.loads(put.read_text())["actions"][0]["parameters"]["runtime"]
        assert runtime["source_sha"] == revision
        assert runtime["plans"] == {
            "triage_review": {
                "flow_id": "triage_review-flow",
                "version_id": "version-of-triage_review-flow",
            }
        }
        assert "triage_verify_id" not in runtime
        assert "triage_finalize_id" not in runtime
        assert "triage_plan" not in runtime
    config = json.loads((state / "config.json").read_text())["value"]
    assert config["pr_review"]["plan"] == {
        "flow_id": "pr_review-flow",
        "version_id": "version-of-pr_review-flow",
    }
    assert config["github_writes"] == "on"


def test_deploy_refuses_an_invalid_changed_plan_before_registering(stack):
    commit, deploy, state, _ = stack
    commit("workflows/fastmcp-stack-pr_review.plan.json", '{"changed": "pr"}')
    commit("workflows/fastmcp-stack-triage_review.plan.json", '{"invalid": true}')

    result = deploy()

    assert result.returncode == 1
    assert (
        "workflows/fastmcp-stack-triage_review.plan.json is not a valid plan"
        in result.stderr
    )
    assert not (state / "deploy.json").exists()
    assert not any(call["path"].endswith("/activate") for call in calls(state))


def test_rolling_back_to_a_checkout_with_the_audit_plan_keeps_its_flow(stack):
    commit, deploy, state, _ = stack
    digest = json.loads((ROOT / "code-plans/digest.json").read_text())
    commit(
        "code-plans/audit.json", json.dumps({**digest, "flow": "fastmcp-stack-audit"})
    )

    result = deploy()

    assert result.returncode == 0, result.stderr
    calls = [
        json.loads(line) for line in (state / "calls.jsonl").read_text().splitlines()
    ]
    assert {
        "method": "DELETE",
        "path": "/flows/old-audit-flow",
        "body": None,
    } not in calls
