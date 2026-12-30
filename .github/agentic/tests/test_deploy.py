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
REVIEW_PLAN = "workflows/fastmcp-stack-pr_review.plan.json"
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
    if (state / "edited-config.json").exists():
        (state / "edited-config.json").replace(state / "config.json")
    asked = (state / "calls.jsonl").read_text().count(path)
    busy = asked <= int(os.environ["BUSY_CHECKS"])
    print(os.environ["ACTIVE_RUNS"] if busy else "[]")
elif path == "/flows/flow-fastmcp-stack-backlog-preview/execution-plan/runs":
    print(json.dumps({"id": "run-1"}))
elif path == "/flow_runs/run-1/execution-plan":
    asked = (state / "calls.jsonl").read_text().count(f'"{path}"')
    output = {"status": "available" if asked > 1 else "pending"}
    print(json.dumps({"status": os.environ["RUN_ENDS"], "outputs": [output]}))
elif path == "/flow_runs/run-1/execution-plan/outputs/result":
    items = [{"number": 7}]
    print(json.dumps({"delivery": {"mode": "preview", "items": items}}))
elif method == "POST" and path == "/flows/":
    print(json.dumps({"id": "flow-" + body["name"]}))
elif method == "POST" and path.endswith("/execution-plan/versions"):
    print(json.dumps({"id": "version-of-" + path.split("/")[2]}))
elif path.endswith("/activate"):
    print("{}")
elif method == "GET" and path.endswith("/execution-plan/schedules"):
    # Each flow already has one schedule the file keeps and one it dropped.
    print(json.dumps({"schedules": [
        {"id": "kept", "name": "morning" if "digest" in path else "previous"},
        {"id": "stale", "name": "retired-schedule"},
    ]}))
elif "/execution-plan/schedules" in path:
    print("{}")
elif path == "/flows/filter":
    print(json.dumps([{"id": "flow-" + n} for n in body["flows"]["name"]["any_"]]))
elif path == "/deployments/filter":
    print((state / "deployments.json").read_text())
elif method == "PATCH" and path.startswith("/deployments/"):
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
                    # The controller id and plans are retired: deploy drops them.
                    "controller_id": "c",
                    "runtime": {
                        "source_sha": source_sha,
                        "publish_reviews": True,
                        "plans": {
                            "triage_review": {"flow_id": "f", "version_id": "old"}
                        },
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

    def commit(path: str, content: str | None) -> str:
        (agentic / path).parent.mkdir(parents=True, exist_ok=True)
        if content is None:
            (agentic / path).unlink()
        else:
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

    def deploy(
        active_runs: list | None = None,
        busy_checks: int = 1000,
        drain_wait: int = 60,
        command: tuple[str, ...] = ("deploy",),
        run_ends: str = "completed",
    ) -> subprocess.CompletedProcess:
        return subprocess.run(
            ["bash", str(ROOT / "scripts/agentic_stack.sh"), *command],
            env={
                **os.environ,
                "FASTMCP_AGENTIC_DIR": str(agentic),
                "PATH": str(bin_dir) + os.pathsep + os.environ["PATH"],
                "STATE": str(state),
                "ACTIVE_RUNS": json.dumps(active_runs or []),
                "BUSY_CHECKS": str(busy_checks),
                "DRAIN_WAIT": str(drain_wait),
                "DRAIN_POLL": "0.1",
                "RUN_ENDS": run_ends,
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
    # a PR review clones its own pinned revision, so a deploy doesn't need to wait
    # for one either; the stats flow never touches triage state.
    assert set(names) == drained | {
        "fastmcp-stats",
        "cloud-triage-memory-sync",
        "cloud-pr-review",
        "cloud-triage-health",
    }
    # Every deployment in prefect.yaml is registered, so a new one can't be left out.
    declared = yaml.safe_load((ROOT / "prefect.yaml").read_text())["deployments"]
    assert set(names) == {deployment["name"] for deployment in declared}
    puts = sorted(state.glob("put-*.json"))
    assert len(puts) == 2
    for put in puts:
        body = json.loads(put.read_text())
        assert body["actions"][0]["parameters"] == {"runtime": {"source_sha": revision}}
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


def test_a_preview_leaves_everything_live_alone(stack):
    commit, stack_script, state, _ = stack
    revision = commit("notes.txt", "code change\n")
    out = state / "preview.json"

    result = stack_script(command=("preview", "[7, 8]", str(out)))

    assert result.returncode == 0, result.stderr
    assert json.loads(out.read_text()) == {"run": "run-1", "items": [{"number": 7}]}
    calls = [
        json.loads(line) for line in (state / "calls.jsonl").read_text().splitlines()
    ]
    flow = "/flows/flow-fastmcp-stack-backlog-preview/execution-plan"
    assert [(c["method"], c["path"]) for c in calls if c["method"] != "GET"] == [
        ("POST", "/flows/"),
        ("POST", f"{flow}/versions"),
        (
            "POST",
            f"{flow}/versions/version-of-flow-fastmcp-stack-backlog-preview/activate",
        ),
        ("POST", f"{flow}/runs"),
    ]
    published = next(c["body"] for c in calls if c["path"] == f"{flow}/versions")
    assert f'SOURCE_SHA = \\"{revision}\\"' in json.dumps(published)
    run = next(c["body"] for c in calls if c["path"] == f"{flow}/runs")
    assert run["parameters"] == {"numbers": [7, 8], "preview": True}


def test_a_preview_whose_run_fails_says_so(stack):
    _, stack_script, state, _ = stack
    out = state / "preview.json"
    command = ("preview", "[7]", str(out))
    result = stack_script(command=command, run_ends="failed")
    assert result.returncode == 1
    assert "ended failed" in result.stderr
    assert not out.exists()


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
        "/flows/flow-fastmcp-waiting/execution-plan/versions",
    }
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
    # The digest keeps "morning" and gains "check"; the backlog and the waiting check
    # gain "hourly". A schedule its file doesn't name is removed from each flow, so
    # those two and the unscheduled item flow drop
    # both existing ones.
    assert sorted(schedules) == sorted(
        [
            ("PATCH", "kept", "morning"),
            ("POST", "schedules", "check"),
            ("POST", "schedules", "hourly"),
            ("POST", "schedules", "hourly"),
            ("DELETE", "kept", None),
            ("DELETE", "kept", None),
            ("DELETE", "kept", None),
            ("DELETE", "stale", None),
            ("DELETE", "stale", None),
            ("DELETE", "stale", None),
            ("DELETE", "stale", None),
        ]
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


def test_deploy_waits_until_no_run_is_in_flight(stack):
    commit, deploy, state, _ = stack
    commit("notes.txt", "code change\n")

    result = deploy(
        [{"name": "fastmcp-stack-intake-1", "state_type": "RUNNING"}], busy_checks=1
    )

    assert result.returncode == 0, result.stderr
    assert "Waiting for fastmcp-stack-intake-1 RUNNING" in result.stderr
    assert (state / "deploy.json").exists()


def test_deploy_gives_up_on_runs_that_never_finish(stack):
    commit, deploy, state, _ = stack
    commit("notes.txt", "code change\n")

    result = deploy(
        [{"name": "fastmcp-stack-intake-1", "state_type": "RUNNING"}], drain_wait=0
    )

    assert result.returncode == 1
    assert "fastmcp-stack-intake-1 RUNNING" in result.stderr
    assert not (state / "deploy.json").exists()
    assert not list(state.glob("put-*.json"))


def calls(state: Path) -> list[dict]:
    return [
        json.loads(line) for line in (state / "calls.jsonl").read_text().splitlines()
    ]


def test_deploy_leaves_the_review_plan_alone_when_it_did_not_change(stack):
    commit, deploy, state, _ = stack
    commit("workflows/stack-models.json", "{}")

    result = deploy()

    assert result.returncode == 0, result.stderr
    made = calls(state)
    assert not any(call["path"].startswith("/flows/pr_review") for call in made)
    # The config is read for the memory server URL, never changed.
    assert not any(
        call["path"].startswith("/variables/") and call["method"] != "GET"
        for call in made
    )


def test_deploy_publishes_activates_and_pins_a_changed_review_plan(stack):
    commit, deploy, state, _ = stack
    commit(REVIEW_PLAN, '{"changed": "pr", "url": "__MEMORY_SERVER_URL__"}')

    result = deploy()

    assert result.returncode == 0, result.stderr
    made = [(call["method"], call["path"]) for call in calls(state)]
    versions = "/flows/pr_review-flow/execution-plan/versions"
    published = [
        call["body"]["plan"] for call in calls(state) if call["path"] == versions
    ]
    assert published == [{"changed": "pr", "url": "https://memory.example/mcp"}]
    activated = ("POST", f"{versions}/version-of-pr_review-flow/activate")
    # The plan goes live only after registration.
    assert made.index(("DEPLOY", "")) < made.index(activated)
    config = json.loads((state / "config.json").read_text())["value"]
    assert config["pr_review"]["plan"] == {
        "flow_id": "pr_review-flow",
        "version_id": "version-of-pr_review-flow",
    }
    assert config["github_writes"] == "on"


def test_deploy_keeps_a_setting_changed_while_it_waited(stack):
    commit, deploy, state, _ = stack
    commit(REVIEW_PLAN, '{"changed": "pr"}')
    edited = json.loads((state / "config.json").read_text())
    edited["value"]["github_writes"] = "off"
    (state / "edited-config.json").write_text(json.dumps(edited))

    result = deploy()

    assert result.returncode == 0, result.stderr
    config = json.loads((state / "config.json").read_text())["value"]
    assert config["github_writes"] == "off"
    assert config["pr_review"]["plan"]["version_id"] == "version-of-pr_review-flow"


def retire_a_setting(state: Path) -> dict:
    config = json.loads((state / "config.json").read_text())
    live = config["value"]
    config["value"] = {**live, "github_writes": {"backlog": "on", "sweep": "secret"}}
    (state / "config.json").write_text(json.dumps(config))
    return {**live, "github_writes": {"backlog": "on"}}


def test_deploy_removes_the_settings_nothing_reads(stack):
    commit, deploy, state, _ = stack
    commit("flows/settings.py", (ROOT / "flows/settings.py").read_text())
    kept = retire_a_setting(state)

    result = deploy()

    assert result.returncode == 0, result.stderr
    assert json.loads((state / "config.json").read_text())["value"] == kept
    assert "removed unused setting github_writes.sweep\n" in result.stdout
    assert "secret" not in result.stdout + result.stderr


def test_a_rollback_keeps_the_settings_later_commits_read(stack):
    commit, deploy, state, _ = stack
    older = commit("flows/settings.py", (ROOT / "flows/settings.py").read_text())
    newer = commit("later.txt", "")
    git(state.parent / "repo", "checkout", "-q", older)
    for name in TRIGGERS:
        deploy.pin(name, newer)
    retire_a_setting(state)

    result = deploy()

    assert result.returncode == 0, result.stderr
    value = json.loads((state / "config.json").read_text())["value"]
    assert "sweep" in value["github_writes"]


def test_deploy_refuses_a_changed_review_plan_without_a_flow(stack):
    commit, deploy, state, _ = stack
    commit(REVIEW_PLAN, '{"changed": "pr"}')
    config = json.loads((state / "config.json").read_text())
    del config["value"]["pr_review"]
    (state / "config.json").write_text(json.dumps(config))

    result = deploy()

    assert result.returncode == 1
    assert "names no flow for the PR reviewer" in result.stderr
    assert not (state / "deploy.json").exists()


def test_deploy_refuses_an_invalid_plan_before_registering(stack):
    commit, deploy, state, _ = stack
    commit(REVIEW_PLAN, '{"invalid": true}')

    result = deploy()

    assert result.returncode == 1
    assert f"{REVIEW_PLAN} is not a valid plan" in result.stderr
    assert not (state / "deploy.json").exists()
    assert not any(call["path"].endswith("/activate") for call in calls(state))


def test_rolling_back_to_intake_that_takes_a_controller_pins_what_it_checks(stack):
    commit, deploy, state, _ = stack
    commit("flows/triage.py", "def triage_intake(config, runtime, controller_id): ...")

    result = deploy()

    assert result.returncode == 0, result.stderr
    for put in state.glob("put-*.json"):
        action = json.loads(put.read_text())["actions"][0]
        intake = action["deployment_id"]
        assert action["parameters"]["controller_id"] == intake
        assert action["parameters"]["runtime"]["plans"] == {
            "triage_review": {"flow_id": intake, "version_id": intake}
        }


def writes(state: Path) -> list[tuple[str, str, dict | None]]:
    calls = [json.loads(c) for c in (state / "calls.jsonl").read_text().splitlines()]
    return [(call["method"], call["path"], call["body"]) for call in calls]


def test_deploy_pauses_the_schedules_of_a_plan_the_checkout_dropped(stack):
    commit, deploy, state, _ = stack
    digest = json.loads((ROOT / "code-plans/digest.json").read_text())
    schedule = {**digest["schedules"][0], "name": "previous"}
    cut = {**digest, "flow": "fastmcp-cut-job", "schedules": [schedule]}
    live = commit("code-plans/cut.json", json.dumps(cut))
    for name in TRIGGERS:
        deploy.pin(name, live)
    commit("code-plans/cut.json", None)

    result = deploy()

    assert result.returncode == 0, result.stderr
    path = "/flows/flow-fastmcp-cut-job/execution-plan/schedules/"
    touched = [
        call
        for call in writes(state)
        if "cut-job" in call[1] and call[0] not in ("GET", "POST")
    ]
    # Only the schedule the live commit declared, and as it was written. The flow stays,
    # and so does "retired-schedule", which someone else may have added.
    assert touched == [("PATCH", path + "kept", {**schedule, "active": False})]
    assert "paused fastmcp-cut-job" in result.stdout


CUT_DEPLOYMENT = {
    "name": "cloud-cut-job",
    "entrypoint": "flows/cut.py:cut_job",
    "work_pool": {"name": "managed", "job_variables": {"pip_packages": []}},
}


@pytest.fixture
def cut_deployment(stack):
    """The live commit declares one more deployment than the checkout about to deploy."""
    commit, deploy, state, before = stack
    text = (ROOT / "prefect.yaml").read_text()
    config = yaml.safe_load(text)
    config["deployments"].append(CUT_DEPLOYMENT)
    live = commit("prefect.yaml", yaml.safe_dump(config))
    for name in TRIGGERS:
        deploy.pin(name, live)
    found = [
        {"id": "cut", **CUT_DEPLOYMENT},
        {"id": "other", "name": "cloud-cut-job", "entrypoint": "theirs.py:main"},
    ]
    (state / "deployments.json").write_text(json.dumps(found))
    commit("prefect.yaml", text)
    return stack


def test_deploy_pauses_a_deployment_the_checkout_dropped(cut_deployment):
    _, deploy, state, _ = cut_deployment

    result = deploy()

    assert result.returncode == 0, result.stderr
    # Another project's deployment of the same name runs other code, so it is left alone.
    changed = [c for c in writes(state) if c[1].startswith("/deployments/")]
    assert changed == [
        (
            "POST",
            "/deployments/filter",
            {"deployments": {"name": {"any_": ["cloud-cut-job"]}}},
        ),
        ("PATCH", "/deployments/cut", {"paused": True}),
    ]
    assert not [
        c for c in writes(state) if c[0] == "DELETE" and "schedules" not in c[1]
    ]
    assert "paused deployment cloud-cut-job" in result.stdout
    assert "::warning::" not in result.stdout


def test_deploy_names_an_automation_that_still_starts_a_cut_deployment(cut_deployment):
    _, deploy, state, live = cut_deployment
    automations = json.loads((state / "automations.json").read_text())
    starter = automation("starts-the-cut-job", 3, live)
    starter["actions"][0]["deployment_id"] = "cut"
    (state / "automations.json").write_text(json.dumps([*automations, starter]))

    result = deploy()

    assert result.returncode == 0, result.stderr
    assert (
        "::warning::the automation starts-the-cut-job still starts cloud-cut-job"
        in result.stdout
    )
    assert not (state / f"put-{starter['id']}.json").exists()


def test_deploying_a_checkout_that_declares_a_cut_job_again_starts_it(cut_deployment):
    commit, deploy, state, _ = cut_deployment
    assert deploy().returncode == 0
    config = yaml.safe_load((ROOT / "prefect.yaml").read_text())
    config["deployments"].append(CUT_DEPLOYMENT)
    commit("prefect.yaml", yaml.safe_dump(config))

    result = deploy()

    assert result.returncode == 0, result.stderr
    registered = json.loads((state / "deploy.json").read_text())
    assert "cloud-cut-job" in registered["args"]
    # Cloud keeps a deployment paused unless the deploy says otherwise.
    deployments = registered["prefect_file"]["deployments"]
    assert {d["name"]: d["paused"] for d in deployments}["cloud-cut-job"] is False


def test_a_deploy_that_cuts_nothing_pauses_nothing(stack):
    commit, deploy, state, _ = stack
    commit("notes.txt", "code change\n")

    result = deploy()

    assert result.returncode == 0, result.stderr
    assert "paused" not in result.stdout
    assert not [
        c
        for c in writes(state)
        if c[1].endswith(("/flows/filter", "/deployments/filter"))
    ]
