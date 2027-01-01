"""The environment that `fastmcp install` gives the command it registers."""

import base64
import json
import shlex
import subprocess
from collections.abc import Awaitable, Callable
from pathlib import Path
from unittest.mock import Mock
from urllib.parse import parse_qs, urlparse

import pytest

from fastmcp.cli.install import (
    claude_code,
    codex_cli,
    cursor,
    gemini_cli,
    goose,
    install_app,
)
from fastmcp.cli.install.shared import process_common_args

Install = Callable[..., Awaitable[list[str]]]

# Every install target except goose, which runs servers with uvx
UV_TARGETS = [
    "claude-code",
    "claude-desktop",
    "codex-cli",
    "cursor",
    "cursor-workspace",
    "gemini-cli",
    "mcp-json",
    "stdio",
]


@pytest.fixture
def app(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> Path:
    """A server directory that is not the working directory."""
    app = tmp_path.resolve() / "app"
    app.mkdir()
    (app / "server.py").write_text(
        "from fastmcp import FastMCP\n\nmcp = FastMCP('demo')\n", encoding="utf-8"
    )
    monkeypatch.chdir(tmp_path)
    return app


@pytest.fixture
def install(
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
    capsys: pytest.CaptureFixture[str],
) -> Install:
    """Run `fastmcp install` and return the command registered with the client."""
    client_dir = tmp_path / "client"
    client_dir.mkdir()
    run = Mock(return_value=subprocess.CompletedProcess([], 0, "", ""))
    for module, find_command in [
        (claude_code, "find_claude_command"),
        (codex_cli, "find_codex_command"),
        (gemini_cli, "find_gemini_command"),
    ]:
        monkeypatch.setattr(module, find_command, lambda: "client")
        monkeypatch.setattr(module, "run_cli_command", run)
    deeplink = Mock(return_value=True)
    monkeypatch.setattr(cursor, "open_deeplink", deeplink)
    monkeypatch.setattr(goose, "open_deeplink", deeplink)

    config_files = {
        "claude-desktop": client_dir / "claude_desktop_config.json",
        "cursor-workspace": client_dir / ".cursor" / "mcp.json",
    }
    options = {
        "claude-desktop": ["--config-path", str(client_dir)],
        "cursor-workspace": ["--workspace", str(client_dir)],
    }

    async def install(target: str, *arguments: str) -> list[str]:
        command = target.removesuffix("-workspace")
        await install_app.run_async(
            [command, *arguments, *options.get(target, [])],
            exit_on_error=False,
            result_action="return_value",
        )
        if run.called:
            # Each client CLI separates its own arguments with "--"
            registered = [arg for arg in run.call_args.args[0] if arg != "--"]
            return registered[registered.index("uv") :]
        if deeplink.called:
            query = parse_qs(urlparse(deeplink.call_args.args[0]).query)
            if target == "goose":
                return [*query["cmd"], *query["arg"]]
            server = json.loads(base64.urlsafe_b64decode(query["config"][0]))
            return [server["command"], *server["args"]]
        if target == "stdio":
            return shlex.split(capsys.readouterr().out)
        if target == "mcp-json":
            servers = json.loads(capsys.readouterr().out)
        else:
            servers = json.loads(config_files[target].read_text())["mcpServers"]
        (server,) = servers.values()
        return [server["command"], *server["args"]]

    return install


def write_config(app: Path, environment: dict[str, object]) -> None:
    (app / "fastmcp.json").write_text(
        json.dumps({"source": {"path": "server.py"}, "environment": environment})
    )


class TestCommandLineEnvironment:
    """Without a config file, the flags alone determine the command."""

    @pytest.mark.parametrize("target", UV_TARGETS)
    @pytest.mark.parametrize(
        "arguments,expected",
        [
            ("", "--with fastmcp"),
            ("--python 3.13", "--python 3.13 --with fastmcp"),
            # The project defines its own Python
            ("--project proj --python 3.13", "--project {cwd}/proj --with fastmcp"),
            (
                "--with-editable lib --with-editable a/../shared",
                "--with fastmcp --with-editable {cwd}/lib --with-editable {cwd}/shared",
            ),
            (
                "--with-requirements dev.txt",
                "--with fastmcp --with-requirements {cwd}/dev.txt",
            ),
            (
                "--with rich --with httpx --with rich",
                "--with fastmcp --with httpx --with rich",
            ),
            (
                "--with rich --with-editable lib --python 3.13 --with httpx "
                "--with-requirements dev.txt --project proj",
                "--project {cwd}/proj --with fastmcp --with httpx --with rich "
                "--with-requirements {cwd}/dev.txt --with-editable {cwd}/lib",
            ),
        ],
        ids=[
            "none",
            "python",
            "project-python",
            "editable",
            "requirements",
            "packages",
            "all",
        ],
    )
    async def test_uv_command(
        self, app: Path, install: Install, target: str, arguments: str, expected: str
    ):
        command = await install(target, "app/server.py", *arguments.split())

        # Split before filling in the directory, which may contain spaces
        options = [
            str(app.parent / option.removeprefix("{cwd}/"))
            if option.startswith("{cwd}/")
            else option
            for option in expected.split()
        ]
        server = str(app / "server.py")
        assert command == ["uv", "run", *options, "fastmcp", "run", server]

    @pytest.mark.parametrize(
        "arguments,expected",
        [
            ("", ""),
            ("--python 3.13", "--python 3.13"),
            (
                "--with rich --python 3.13 --with httpx --with rich",
                "--python 3.13 --with httpx --with rich",
            ),
        ],
        ids=["none", "python", "packages-python"],
    )
    async def test_goose_command(
        self, app: Path, install: Install, arguments: str, expected: str
    ):
        command = await install("goose", "app/server.py", *arguments.split())

        server = str(app / "server.py")
        assert command == ["uvx", *expected.split(), "fastmcp", "run", server]


class TestConfigEnvironment:
    """Installing a fastmcp.json uses its whole environment."""

    @pytest.mark.parametrize("target", UV_TARGETS)
    @pytest.mark.parametrize("field", ["python", "project"])
    async def test_carries_every_field(
        self, app: Path, install: Install, target: str, field: str
    ):
        # A project supplies its own Python, so the two fields are used separately
        value = {"python": "3.12", "project": "."}[field]
        write_config(
            app,
            {
                field: value,
                "dependencies": ["rich"],
                "requirements": "requirements.txt",
                "editable": ["lib", "../shared"],
            },
        )

        command = await install(target, "app/fastmcp.json")

        assert command == [
            "uv",
            "run",
            f"--{field}",
            str(app) if field == "project" else value,
            "--with",
            "fastmcp",
            "--with",
            "rich",
            "--with-requirements",
            str(app / "requirements.txt"),
            "--with-editable",
            str(app / "lib"),
            "--with-editable",
            str(app.parent / "shared"),
            "fastmcp",
            "run",
            str(app / "server.py"),
        ]

    @pytest.mark.parametrize("target", ["claude-code", "mcp-json"])
    @pytest.mark.parametrize(
        "field,configured,flag,override",
        [
            ("python", "3.11", "--python", "3.12"),
            ("project", ".", "--project", "other"),
            ("requirements", "dev.txt", "--with-requirements", "other.txt"),
            ("editable", ["lib"], "--with-editable", "other"),
        ],
    )
    async def test_flag_overrides_field(
        self,
        app: Path,
        install: Install,
        target: str,
        field: str,
        configured: str | list[str],
        flag: str,
        override: str,
    ):
        write_config(app, {field: configured, "dependencies": ["rich"]})

        command = await install(
            target, "app/fastmcp.json", flag, override, "--with", "httpx"
        )

        expected = override if field == "python" else str(app.parent / override)
        assert command.count(flag) == 1
        assert command[command.index(flag) + 1] == expected
        packages = [
            value
            for option, value in zip(command, command[1:], strict=False)
            if option == "--with"
        ]
        assert packages == ["fastmcp", "httpx", "rich"]

    @pytest.mark.parametrize("target", ["claude-code", "mcp-json"])
    async def test_server_changes_directory_on_import(
        self, app: Path, install: Install, target: str
    ):
        """Reading the server's name imports it, which must not redirect any path."""
        elsewhere = app.parent / "elsewhere"
        (elsewhere / "app").mkdir(parents=True)
        write_config(elsewhere / "app", {"project": "wrong"})
        write_config(app, {"project": ".", "editable": ["lib"]})
        with (app / "server.py").open("a") as f:
            f.write(f"import os\nos.chdir({str(elsewhere)!r})\n")

        command = await install(
            target, "app/fastmcp.json", "--with-requirements", "dev.txt"
        )

        assert Path.cwd() == elsewhere
        assert command[command.index("--project") + 1] == str(app)
        assert command[command.index("--with-editable") + 1] == str(app / "lib")
        assert command[command.index("--with-requirements") + 1] == str(
            app.parent / "dev.txt"
        )

    @pytest.mark.parametrize("target", ["claude-code", "mcp-json"])
    async def test_symlinked_config_anchors_beside_link(
        self, tmp_path: Path, app: Path, install: Install, target: str
    ):
        """A symlinked config's relative paths are beside the link, not its target."""
        shared_config = tmp_path.resolve() / "shared" / "fastmcp.json"
        shared_config.parent.mkdir()
        shared_config.write_text(
            json.dumps(
                {
                    # Absolute, so only the environment depends on the anchor
                    "source": {"path": str(app / "server.py")},
                    "environment": {
                        "project": ".",
                        "requirements": "requirements.txt",
                        "editable": ["lib"],
                    },
                }
            ),
            encoding="utf-8",
        )
        try:
            (app / "fastmcp.json").symlink_to(shared_config)
        except OSError:
            pytest.skip("Symlinks are not supported")

        command = await install(target, "app/fastmcp.json")

        assert command[command.index("--project") + 1] == str(app)
        assert command[command.index("--with-requirements") + 1] == str(
            app / "requirements.txt"
        )
        assert command[command.index("--with-editable") + 1] == str(app / "lib")

    @pytest.mark.parametrize("target", UV_TARGETS)
    @pytest.mark.parametrize(
        "environment,arguments,expected",
        [
            # An explicit --python applies to the config's project
            (
                {"project": "."},
                "--python 3.13",
                ["--project", "app", "--python", "3.13"],
            ),
            (
                {"project": ".", "python": "3.12"},
                "--python 3.13",
                ["--project", "app", "--python", "3.13"],
            ),
            # Otherwise the project defines its own Python
            ({"project": ".", "python": "3.12"}, "", ["--project", "app"]),
            ({"python": "3.12"}, "--project other", ["--project", "other"]),
        ],
        ids=["flag", "flag-over-field", "field", "project-flag"],
    )
    async def test_python_with_project(
        self,
        app: Path,
        install: Install,
        target: str,
        environment: dict[str, object],
        arguments: str,
        expected: list[str],
    ):
        write_config(app, environment)

        command = await install(target, "app/fastmcp.json", *arguments.split())

        flag, directory, *rest = expected
        options = command[2 : command.index("--with")]
        assert options == [flag, str(app.parent / directory), *rest]

    async def test_package_order(self, app: Path):
        """Command-line packages come first, and the first of a repeat is kept."""
        write_config(app, {"dependencies": ["rich", "httpx", "attrs"]})

        _, _, _, environment, _ = await process_common_args(
            str(app / "fastmcp.json"), None, ["pandas", "httpx"], [], None
        )

        assert environment.dependencies == ["pandas", "httpx", "rich", "attrs"]
