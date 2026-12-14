import json
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]

FAKE_GH = """\
import json, re, sys
from urllib.parse import parse_qsl

routes = json.load(open(sys.argv[1]))
args = sys.argv[2:]
assert args[0] == "api"
fields, positional, rest = {}, [], iter(args[1:])
for arg in rest:
    if arg == "-f":
        name, _, value = next(rest).partition("=")
        fields[name] = value
    elif arg.startswith("-"):
        next(rest)
    else:
        positional.append(arg)
endpoint = positional[0]
path, _, query = endpoint.partition("?")
if path == "search/issues":
    key = "search:" + fields["q"]
else:
    key = path
    if dict(parse_qsl(query)).get("page", "1") != "1":
        print("[]")
        sys.exit(0)
if key not in routes:
    print("unrouted " + key, file=sys.stderr)
    sys.exit(1)
print(json.dumps(routes[key]))
"""


def pr(number, body):
    return {
        "number": number,
        "title": f"Change {number}",
        "body": body,
        "state": "open",
        "draft": False,
        "merged": False,
        "html_url": f"https://github.com/PrefectHQ/fastmcp/pull/{number}",
        "updated_at": "2026-10-21T00:00:00Z",
        "user": {"id": 1, "login": "contributor", "type": "User"},
        "labels": [],
        "base": {"ref": "main", "sha": "b" * 40},
        "head": {"ref": "fix", "sha": "c" * 40, "repo": {"full_name": "a/fastmcp"}},
    }


def test_route_evidence_links_referencing_prs_and_summarizes_keyword_matches(tmp_path):
    repo = "repos/PrefectHQ/fastmcp"
    linked = pr(9001, "Related to #2026")
    unrelated = [
        {"number": n, "body": f"Released 2026-10-{n % 28 + 1:02d}"}
        for n in range(100, 140)
    ]
    routes = {
        f"{repo}/issues/2026": {
            "number": 2026,
            "title": "ProxyClient double-serializes objects",
            "body": "",
            "state": "open",
            "html_url": "https://github.com/PrefectHQ/fastmcp/issues/2026",
            "updated_at": "2026-10-21T00:00:00Z",
            "author_association": "NONE",
            "user": {"id": 2, "login": "reporter", "type": "User"},
            "assignees": [],
            "labels": [],
            "pull_request": None,
        },
        f"{repo}/issues/2026/comments": [],
        f"{repo}/issues/2026/timeline": [],
        f"{repo}/labels": [],
        f"{repo}/stacks": [],
        f"{repo}/commits/main": {"sha": "b" * 40},
        "search:repo:PrefectHQ/fastmcp is:pr 2026 in:body": {
            "total_count": len(unrelated) + 1,
            "incomplete_results": False,
            "items": [*unrelated, {"number": 9001, "body": "Related to #2026"}],
        },
        'search:repo:PrefectHQ/fastmcp is:pr "ProxyClient" "serializes" "objects" "double"': {
            "total_count": 1,
            "incomplete_results": False,
            "items": [{"number": 9100, "body": "Large unrelated ProxyClient work"}],
        },
        f"{repo}/pulls/9001": linked,
        f"{repo}/pulls/9100": pr(9100, "Large unrelated ProxyClient work"),
        f"{repo}/issues/9001/comments": [],
        f"{repo}/issues/9001/timeline": [],
        f"{repo}/pulls/9001/reviews": [],
        f"{repo}/pulls/9001/comments": [],
        f"{repo}/commits/{'c' * 40}/check-runs": {"check_runs": []},
        f"{repo}/commits/{'c' * 40}/statuses": [],
    }
    (tmp_path / "routes.json").write_text(json.dumps(routes))
    (tmp_path / "fake_gh.py").write_text(FAKE_GH)
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    gh = bin_dir / "gh"
    gh.write_text(
        f'#!/bin/sh\nexec "{sys.executable}" "{tmp_path / "fake_gh.py"}" '
        f'"{tmp_path / "routes.json"}" "$@"\n'
    )
    gh.chmod(0o755)

    result = subprocess.run(
        ["bash", str(ROOT / "scripts/collect_fastmcp_stack_evidence.sh"), "2026"],
        env={"PATH": f"{bin_dir}:/usr/bin:/bin:/opt/homebrew/bin:/usr/local/bin"},
        capture_output=True,
        text=True,
        timeout=60,
    )

    assert result.returncode == 0, result.stderr
    evidence = json.loads(result.stdout)
    assert [p["number"] for p in evidence["prs"]] == [9001, 9100]
    full, summary = evidence["prs"]
    assert "reviews" in full and "discussion_collected" not in full
    assert summary["discussion_collected"] is False and "reviews" not in summary
    publication = subprocess.run(
        [
            "bash",
            str(ROOT / "scripts/collect_fastmcp_stack_evidence.sh"),
            "2026",
            "main",
            "publication",
        ],
        env={"PATH": f"{bin_dir}:/usr/bin:/bin:/opt/homebrew/bin:/usr/local/bin"},
        capture_output=True,
        text=True,
        timeout=60,
    )
    assert publication.returncode == 0, publication.stderr
    fresh = json.loads(publication.stdout)
    assert fresh["prs"] == evidence["prs"]
    assert fresh["searches"] == evidence["searches"]


def test_too_many_keyword_matches_are_bounded_instead_of_failing(tmp_path):
    repo = "repos/PrefectHQ/fastmcp"
    leads = list(range(200, 240))
    routes = {
        f"{repo}/issues/2026": {
            "number": 2026,
            "title": "server name list call",
            "body": "",
            "state": "open",
            "html_url": "https://github.com/PrefectHQ/fastmcp/issues/2026",
            "updated_at": "2026-10-21T00:00:00Z",
            "author_association": "NONE",
            "user": {"id": 2, "login": "reporter", "type": "User"},
            "assignees": [],
            "labels": [],
            "pull_request": None,
        },
        f"{repo}/issues/2026/comments": [],
        f"{repo}/issues/2026/timeline": [],
        f"{repo}/labels": [],
        f"{repo}/stacks": [],
        f"{repo}/commits/main": {"sha": "b" * 40},
        "search:repo:PrefectHQ/fastmcp is:pr 2026 in:body": {
            "total_count": 1,
            "incomplete_results": False,
            "items": [{"number": 9001, "body": "Related to #2026"}],
        },
        'search:repo:PrefectHQ/fastmcp is:pr "server" "call" "list" "name"': {
            "total_count": len(leads),
            "incomplete_results": False,
            # Search ranks newer PRs first; the bound must keep that order.
            "items": [{"number": n, "body": "unrelated"} for n in reversed(leads)],
        },
        f"{repo}/pulls/9001": pr(9001, "Related to #2026"),
        f"{repo}/issues/9001/comments": [],
        f"{repo}/issues/9001/timeline": [],
        f"{repo}/pulls/9001/reviews": [],
        f"{repo}/pulls/9001/comments": [],
        f"{repo}/commits/{'c' * 40}/check-runs": {"check_runs": []},
        f"{repo}/commits/{'c' * 40}/statuses": [],
        **{f"{repo}/pulls/{n}": pr(n, "unrelated") for n in leads},
    }
    (tmp_path / "routes.json").write_text(json.dumps(routes))
    (tmp_path / "fake_gh.py").write_text(FAKE_GH)
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    gh = bin_dir / "gh"
    gh.write_text(
        f'#!/bin/sh\nexec "{sys.executable}" "{tmp_path / "fake_gh.py"}" '
        f'"{tmp_path / "routes.json"}" "$@"\n'
    )
    gh.chmod(0o755)

    result = subprocess.run(
        ["bash", str(ROOT / "scripts/collect_fastmcp_stack_evidence.sh"), "2026"],
        env={"PATH": f"{bin_dir}:/usr/bin:/bin:/opt/homebrew/bin:/usr/local/bin"},
        capture_output=True,
        text=True,
        timeout=120,
    )

    assert result.returncode == 0, result.stderr
    evidence = json.loads(result.stdout)
    numbers = [p["number"] for p in evidence["prs"]]
    assert 9001 in numbers and len(numbers) == 30
    assert set(numbers) - {9001} == set(leads[-29:])
    assert evidence["unlisted_search_matches"] == len(leads) - 29
