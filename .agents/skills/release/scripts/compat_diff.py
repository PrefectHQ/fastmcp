"""List what a release changes about the installed surface, between two refs.

Usage (from the repository root):
    uv run .agents/skills/release/scripts/compat_diff.py v4.2.5 origin/main

Prints two sections for the release classification step:

- Dependencies: for each thing a user installs (`fastmcp`, `fastmcp[openai]`,
  `fastmcp-slim[server]`, ...), the third-party requirements it pulls in that
  were removed, added, or re-pinned. A removed requirement is no longer
  installed for users who got it from FastMCP, so their own `import` of it can
  fail after upgrading even though FastMCP's API did not change.
- Exports: names dropped from a public module's `__all__`, and public modules
  that no longer exist.

Every line needs a sentence in the release notes with what to do, or a short
reason it reaches no user. Read-only; it only runs `git`.
"""

from __future__ import annotations

import argparse
import ast
import subprocess
import tomllib
from collections.abc import Iterator

from packaging.requirements import Requirement

HOOK = ("tool", "hatch", "metadata", "hooks", "uv-dynamic-versioning")

Graph = dict[str, dict[str, list[Requirement]]]  # package -> extra ("" = base) -> reqs


def git(*args: str) -> str:
    return subprocess.run(
        ["git", *args], check=True, capture_output=True, text=True
    ).stdout


def show(ref: str, path: str) -> str | None:
    result = subprocess.run(
        ["git", "show", f"{ref}:{path}"], capture_output=True, text=True
    )
    return result.stdout if result.returncode == 0 else None


def dig(data: dict, keys: tuple[str, ...]) -> dict:
    for key in keys:
        data = data.get(key, {})
    return data


def load(ref: str, path: str) -> dict | None:
    text = show(ref, path)
    return None if text is None else tomllib.loads(text)


def workspace(ref: str) -> dict[str, dict]:
    """Every pyproject in the uv workspace at `ref`, by its directory ("" = root).

    Read from the root's `[tool.uv.workspace]`, so a package added to the
    workspace is covered without editing this script.
    """
    root = load(ref, "pyproject.toml") or {}
    members = dig(root, ("tool", "uv", "workspace")).get("members", [])
    found = {"": root} if root else {}
    for member in members:
        data = load(ref, f"{member}/pyproject.toml")
        if data is not None:
            found[member] = data
    return found


def source_roots(ref: str) -> dict[str, str]:
    """Each workspace package's source directory at `ref`, mapped to its import name."""
    roots = {}
    for member, data in workspace(ref).items():
        if not member:
            continue
        wheel = dig(data, ("tool", "hatch", "build", "targets", "wheel"))
        default = data.get("project", {}).get("name", member).replace("-", "_")
        for package in wheel.get("packages", [default]):
            roots[f"{member}/{package}"] = package.replace("/", ".")
    return roots


def requirement(text: str) -> Requirement:
    return Requirement(text.replace("{{ version }}", "0"))


def graph(ref: str) -> Graph:
    packages: Graph = {}
    for data in workspace(ref).values():
        project, hook = data.get("project", {}), dig(data, HOOK)
        extras: dict[str, list[Requirement]] = {"": []}
        for source in (project, hook):
            for value in source.get("dependencies", []):
                extras[""].append(requirement(value))
            for extra, values in source.get("optional-dependencies", {}).items():
                extras.setdefault(extra, []).extend(requirement(v) for v in values)
        packages[project["name"]] = extras
    return packages


def installed(packages: Graph, name: str, extra: str) -> dict[str, str]:
    """Third-party requirements `pip install name[extra]` pulls in, by name."""
    found: dict[str, set[str]] = {}
    seen: set[tuple[str, str]] = set()
    todo = [(name, ""), (name, extra)]
    while todo:
        package, wanted = todo.pop()
        if (package, wanted) in seen:
            continue
        seen.add((package, wanted))
        for req in packages.get(package, {}).get(wanted, []):
            if req.marker is not None and "extra" in str(req.marker):
                continue
            if req.name in packages:
                todo.extend((req.name, e) for e in ["", *sorted(req.extras)])
            else:
                spec = str(req.specifier) or "any"
                if req.extras:
                    spec = f"[{','.join(sorted(req.extras))}] {spec}"
                if req.marker is not None:
                    spec += f"; {req.marker}"
                found.setdefault(req.name.lower(), set()).add(spec)
    return {dep: " and ".join(sorted(specs)) for dep, specs in found.items()}


def targets(before: Graph, after: Graph) -> Iterator[tuple[str, str]]:
    for package in sorted(set(before) | set(after)):
        extras = set(before.get(package, {})) | set(after.get(package, {}))
        for extra in sorted(extras):
            yield package, extra


def dependency_lines(prev: str, target: str) -> list[str]:
    before, after = graph(prev), graph(target)
    changes: dict[str, list[str]] = {}
    for package, extra in targets(before, after):
        label = f"`{package}[{extra}]`" if extra else f"`{package}`"
        old, new = installed(before, package, extra), installed(after, package, extra)
        for dep in set(old) | set(new):
            if dep not in new:
                change = f"`{dep}` ({old[dep]}) no longer installed by"
            elif dep not in old:
                change = f"`{dep}` ({new[dep]}) now installed by"
            elif old[dep] != new[dep]:
                change = f"`{dep}` {old[dep]} -> {new[dep]} in"
            else:
                continue
            changes.setdefault(change, []).append(label)
    return [
        f"- {change} {', '.join(labels)}" for change, labels in sorted(changes.items())
    ]


def public(path: str) -> bool:
    parts = path.removesuffix(".py").split("/")
    return path.endswith(".py") and not any(
        p.startswith("_") and p != "__init__" for p in parts
    )


def modules(ref: str) -> dict[str, tuple[str, str]]:
    """Public module files at `ref`: path -> (module name, source)."""
    found = {}
    for root, package in source_roots(ref).items():
        files = git("ls-tree", "-r", "--name-only", ref, "--", root).split()
        for path in files:
            if public(path.removeprefix(f"{root}/")):
                found[path] = (module_name(root, package, path), show(ref, path) or "")
    return found


def exports(source: str) -> set[str]:
    try:
        tree = ast.parse(source)
    except SyntaxError:
        return set()
    for node in tree.body:
        targets = (
            node.targets
            if isinstance(node, ast.Assign)
            else [node.target]
            if isinstance(node, ast.AnnAssign)
            else []
        )
        if any(isinstance(t, ast.Name) and t.id == "__all__" for t in targets):
            try:
                return set(ast.literal_eval(node.value))
            except ValueError:
                return set()
    return set()


def module_name(root: str, package: str, path: str) -> str:
    rest = path.removeprefix(root).removesuffix(".py").removesuffix("/__init__")
    return package + rest.replace("/", ".")


def export_lines(prev: str, target: str) -> list[str]:
    old, new = modules(prev), modules(target)
    lines = []
    for path in sorted(old):
        name, source = old[path]
        if path not in new:
            lines.append(f"- module `{name}` removed")
            continue
        dropped = exports(source) - exports(new[path][1])
        if dropped:
            names = ", ".join(f"`{n}`" for n in sorted(dropped))
            lines.append(f"- `{name}` no longer exports {names}")
    return lines


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("prev", help="last released tag on the line, e.g. v4.2.5")
    parser.add_argument("target", help="the ref being released, e.g. origin/main")
    args = parser.parse_args()

    for title, lines in (
        ("Dependencies", dependency_lines(args.prev, args.target)),
        ("Exports", export_lines(args.prev, args.target)),
    ):
        print(f"## {title}\n")
        print("\n".join(lines) if lines else "- no changes")
        print()


if __name__ == "__main__":
    main()
