import json
import shlex
import subprocess
import sys
from collections.abc import Awaitable, Callable
from pathlib import Path
from unittest.mock import Mock

import pytest

from fastmcp.cli.install import claude_code, codex_cli, gemini_cli, install_app
from fastmcp.cli.install.claude_desktop import install_claude_desktop
from fastmcp.cli.install.mcp_json import install_mcp_json
from fastmcp.cli.install.shared import process_common_args, validate_server_name
from fastmcp.cli.install.stdio import install_stdio


class TestInstallApp:
    """Test the install subapp."""

    def test_install_app_exists(self):
        """Test that the install app is properly configured."""
        # install_app.name is a tuple in cyclopts
        assert "install" in install_app.name
        assert "Install MCP servers" in install_app.help

    def test_install_commands_registered(self):
        """Test that all install commands are registered."""
        # Check that the app has the expected help text and structure
        # This is a simpler check that doesn't rely on internal methods
        assert hasattr(install_app, "help")
        assert "Install MCP servers" in install_app.help

        # We can test that the commands parse without errors
        try:
            install_app.parse_args(["claude-code", "--help"])
            install_app.parse_args(["claude-desktop", "--help"])
            install_app.parse_args(["cursor", "--help"])
            install_app.parse_args(["gemini-cli", "--help"])
            install_app.parse_args(["goose", "--help"])
            install_app.parse_args(["mcp-json", "--help"])
            install_app.parse_args(["stdio", "--help"])
        except SystemExit:
            # Help commands exit with 0, that's expected
            pass


class TestClaudeCodeInstall:
    """Test claude-code install command."""

    def test_claude_code_basic(self):
        """Test basic claude-code install command parsing."""
        # Parse command with correct parameter names
        command, bound, _ = install_app.parse_args(
            ["claude-code", "server.py", "--name", "test-server"]
        )

        # Verify parsing was successful
        assert command is not None
        assert bound.arguments["server_spec"] == "server.py"
        assert bound.arguments["server_name"] == "test-server"

    def test_claude_code_with_options(self):
        """Test claude-code install with various options."""
        command, bound, _ = install_app.parse_args(
            [
                "claude-code",
                "server.py",
                "--name",
                "test-server",
                "--with",
                "package1",
                "--with",
                "package2",
                "--env",
                "VAR1=value1",
            ]
        )

        assert bound.arguments["with_packages"] == ["package1", "package2"]
        assert bound.arguments["env_vars"] == ["VAR1=value1"]

    def test_claude_code_with_new_options(self):
        """Test claude-code install with new uv options."""
        from pathlib import Path

        command, bound, _ = install_app.parse_args(
            [
                "claude-code",
                "server.py",
                "--python",
                "3.11",
                "--project",
                "/workspace",
                "--with-requirements",
                "requirements.txt",
            ]
        )

        assert bound.arguments["python"] == "3.11"
        assert bound.arguments["project"] == Path("/workspace")
        assert bound.arguments["with_requirements"] == Path("requirements.txt")


class TestClaudeDesktopInstall:
    """Test claude-desktop install command."""

    def test_claude_desktop_basic(self):
        """Test basic claude-desktop install command parsing."""
        command, bound, _ = install_app.parse_args(
            ["claude-desktop", "server.py", "--name", "test-server"]
        )

        assert command is not None
        assert bound.arguments["server_spec"] == "server.py"
        assert bound.arguments["server_name"] == "test-server"

    def test_claude_desktop_with_env_vars(self):
        """Test claude-desktop install with environment variables."""
        command, bound, _ = install_app.parse_args(
            [
                "claude-desktop",
                "server.py",
                "--name",
                "test-server",
                "--env",
                "VAR1=value1",
                "--env",
                "VAR2=value2",
            ]
        )

        assert bound.arguments["env_vars"] == ["VAR1=value1", "VAR2=value2"]

    def test_claude_desktop_with_new_options(self):
        """Test claude-desktop install with new uv options."""
        from pathlib import Path

        command, bound, _ = install_app.parse_args(
            [
                "claude-desktop",
                "server.py",
                "--python",
                "3.10",
                "--project",
                "/my/project",
                "--with-requirements",
                "reqs.txt",
            ]
        )

        assert bound.arguments["python"] == "3.10"
        assert bound.arguments["project"] == Path("/my/project")
        assert bound.arguments["with_requirements"] == Path("reqs.txt")

    def test_claude_desktop_with_config_path(self):
        """Test claude-desktop install with custom config path."""
        command, bound, _ = install_app.parse_args(
            ["claude-desktop", "server.py", "--config-path", "/custom/path/Claude"]
        )

        assert bound.arguments["config_path"] == Path("/custom/path/Claude")

    def test_claude_desktop_without_config_path(self):
        """Test claude-desktop install without config path defaults to None."""
        command, bound, _ = install_app.parse_args(["claude-desktop", "server.py"])

        assert bound.arguments.get("config_path") is None


class TestClaudeDesktopConfigFile:
    """Claude Desktop only creates its config file once the user opens Edit Config."""

    @pytest.fixture
    def server_file(self, tmp_path: Path) -> Path:
        server_file = tmp_path / "server.py"
        server_file.write_text(
            "from fastmcp import FastMCP\n\nmcp = FastMCP('demo')\n", encoding="utf-8"
        )
        return server_file

    @pytest.fixture
    def config_dir(self, tmp_path: Path) -> Path:
        config_dir = tmp_path / "claude"
        config_dir.mkdir()
        return config_dir

    @pytest.mark.parametrize("existing", [None, "", "  \n\t\n"])
    def test_install_creates_missing_or_blank_config_file(
        self, server_file: Path, config_dir: Path, existing: str | None
    ):
        config_file = config_dir / "claude_desktop_config.json"
        if existing is not None:
            config_file.write_text(existing, encoding="utf-8")

        assert install_claude_desktop(
            server_file, "mcp", "demo", config_path=config_dir
        )

        saved = json.loads(config_file.read_text(encoding="utf-8"))
        assert list(saved["mcpServers"]) == ["demo"]
        assert saved["mcpServers"]["demo"]["args"][-1] == f"{server_file.resolve()}:mcp"

    def test_install_keeps_other_settings_in_existing_config_file(
        self, server_file: Path, config_dir: Path
    ):
        config_file = config_dir / "claude_desktop_config.json"
        config_file.write_text(
            json.dumps(
                {
                    "preferences": {"theme": "dark"},
                    "mcpServers": {"other": {"command": "npx", "args": ["other"]}},
                }
            ),
            encoding="utf-8",
        )

        assert install_claude_desktop(
            server_file, "mcp", "demo", config_path=config_dir
        )

        saved = json.loads(config_file.read_text(encoding="utf-8"))
        assert saved["preferences"] == {"theme": "dark"}
        assert saved["mcpServers"]["other"]["command"] == "npx"
        assert saved["mcpServers"]["demo"]["args"][-1] == f"{server_file.resolve()}:mcp"


class TestInstallConfigEncoding:
    """MCP config files are UTF-8 (RFC 8259), so installers must not decode them via the locale."""

    def test_claude_desktop_preserves_non_ascii_values_from_existing_config(
        self, tmp_path: Path
    ):
        """Re-installing a server must not rewrite its env values through the locale codec."""
        import json

        from fastmcp.cli.install.claude_desktop import install_claude_desktop

        server_file = tmp_path / "server.py"
        server_file.write_text(
            "from fastmcp import FastMCP\n\nmcp = FastMCP('demo')\n", encoding="utf-8"
        )
        config_dir = tmp_path / "claude"
        config_dir.mkdir()
        config = config_dir / "claude_desktop_config.json"
        api_key = "Привет-ключ"
        config.write_text(
            json.dumps(
                {
                    "mcpServers": {
                        "demo": {
                            "command": "uvx",
                            "args": ["some-package"],
                            "env": {"API_KEY": api_key},
                        }
                    }
                },
                ensure_ascii=False,
                indent=2,
            ),
            encoding="utf-8",
        )

        assert install_claude_desktop(
            server_file, "mcp", "demo", config_path=config_dir
        )

        saved = json.loads(config.read_text(encoding="utf-8"))
        assert saved["mcpServers"]["demo"]["env"]["API_KEY"] == api_key

    async def test_process_common_args_reads_json_spec_as_utf8(self, tmp_path: Path):
        """A fastmcp.json spec with a non-ASCII path must survive the read."""
        import json

        from fastmcp.cli.install.shared import process_common_args

        server_file = tmp_path / "服务器.py"
        server_file.write_text(
            "from fastmcp import FastMCP\n\nmcp = FastMCP('demo')\n", encoding="utf-8"
        )
        spec = tmp_path / "fastmcp.json"
        spec.write_text(
            json.dumps({"source": {"path": server_file.name}}, ensure_ascii=False),
            encoding="utf-8",
        )

        file, _, _, _, _ = await process_common_args(str(spec), None, [], [], None)
        assert file.name == "服务器.py"


class TestProcessCommonArgsNameDetection:
    """The server name is only a default: failing to import the server must not abort an install."""

    async def test_uses_server_name_when_import_succeeds(self, tmp_path: Path):
        server_file = tmp_path / "weather.py"
        server_file.write_text(
            "from fastmcp import FastMCP\n\nmcp = FastMCP('demo')\n", encoding="utf-8"
        )

        _, _, name, _, _ = await process_common_args(
            str(server_file), None, [], [], None
        )

        assert name == "demo"

    @pytest.mark.parametrize(
        "failing_import",
        [
            'import os\n\nAPI_KEY = os.environ["FASTMCP_TEST_MISSING_KEY"]\n',
            'raise RuntimeError("could not connect")\n',
            "raise SystemExit(1)\n",
        ],
        ids=["missing-env-var", "runtime-error", "system-exit"],
    )
    async def test_falls_back_to_file_stem_when_import_raises(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch, failing_import: str
    ):
        """Servers that read config at import time still install without `--name`."""
        monkeypatch.delenv("FASTMCP_TEST_MISSING_KEY", raising=False)
        server_file = tmp_path / "weather.py"
        server_file.write_text(
            failing_import + "from fastmcp import FastMCP\n\nmcp = FastMCP('demo')\n",
            encoding="utf-8",
        )

        file, _, name, _, _ = await process_common_args(
            str(server_file), None, [], ["API_KEY=secret"], None
        )

        assert file == server_file
        assert name == "weather"

    async def test_keyboard_interrupt_during_import_propagates(self, tmp_path: Path):
        server_file = tmp_path / "weather.py"
        server_file.write_text("raise KeyboardInterrupt\n", encoding="utf-8")

        with pytest.raises(KeyboardInterrupt):
            await process_common_args(str(server_file), None, [], [], None)


Install = Callable[..., Awaitable[list[str]]]


class TestConfigEnvironment:
    """Installing a fastmcp.json uses its whole environment, as `fastmcp run` does."""

    @pytest.fixture
    def app(self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> Path:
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
        self,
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

        config_files = {
            "claude-desktop": client_dir / "claude_desktop_config.json",
            "cursor": client_dir / ".cursor" / "mcp.json",
        }
        options = {
            "claude-desktop": ["--config-path", str(client_dir)],
            "cursor": ["--workspace", str(client_dir)],
        }

        async def install(target: str, *arguments: str) -> list[str]:
            await install_app.run_async(
                [target, *arguments, *options.get(target, [])],
                exit_on_error=False,
                result_action="return_value",
            )
            if run.called:
                # Each client CLI separates its own arguments with "--"
                registered = [arg for arg in run.call_args.args[0] if arg != "--"]
                return registered[registered.index("uv") :]
            if target == "stdio":
                return shlex.split(capsys.readouterr().out)
            if target == "mcp-json":
                servers = json.loads(capsys.readouterr().out)
            else:
                servers = json.loads(config_files[target].read_text())["mcpServers"]
            (server,) = servers.values()
            return [server["command"], *server["args"]]

        return install

    def write_config(self, app: Path, environment: dict[str, object]) -> None:
        (app / "fastmcp.json").write_text(
            json.dumps({"source": {"path": "server.py"}, "environment": environment})
        )

    @pytest.mark.parametrize(
        "target",
        "claude-code claude-desktop codex-cli cursor gemini-cli mcp-json stdio".split(),
    )
    @pytest.mark.parametrize("field", ["python", "project"])
    async def test_carries_every_field(
        self, app: Path, install: Install, target: str, field: str
    ):
        # A project supplies its own Python, so the two fields are used separately
        value = {"python": "3.12", "project": "."}[field]
        self.write_config(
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
        self.write_config(app, {field: configured, "dependencies": ["rich"]})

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
        self.write_config(elsewhere / "app", {"project": "wrong"})
        self.write_config(app, {"project": ".", "editable": ["lib"]})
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


class TestCursorInstall:
    """Test cursor install command."""

    def test_cursor_basic(self):
        """Test basic cursor install command parsing."""
        command, bound, _ = install_app.parse_args(
            ["cursor", "server.py", "--name", "test-server"]
        )

        assert command is not None
        assert bound.arguments["server_spec"] == "server.py"
        assert bound.arguments["server_name"] == "test-server"

    def test_cursor_with_options(self):
        """Test cursor install with options."""
        command, bound, _ = install_app.parse_args(
            ["cursor", "server.py", "--name", "test-server"]
        )

        assert bound.arguments["server_spec"] == "server.py"
        assert bound.arguments["server_name"] == "test-server"


class TestGooseInstall:
    """Test goose install command."""

    def test_goose_basic(self):
        """Test basic goose install command parsing."""
        command, bound, _ = install_app.parse_args(
            ["goose", "server.py", "--name", "test-server"]
        )

        assert command is not None
        assert bound.arguments["server_spec"] == "server.py"
        assert bound.arguments["server_name"] == "test-server"

    def test_goose_with_options(self):
        """Test goose install with various options."""
        command, bound, _ = install_app.parse_args(
            [
                "goose",
                "server.py",
                "--name",
                "test-server",
                "--with",
                "package1",
                "--with",
                "package2",
                "--env",
                "VAR1=value1",
            ]
        )

        assert bound.arguments["with_packages"] == ["package1", "package2"]
        assert bound.arguments["env_vars"] == ["VAR1=value1"]

    def test_goose_with_python(self):
        """Test goose install with --python option."""
        command, bound, _ = install_app.parse_args(
            [
                "goose",
                "server.py",
                "--python",
                "3.11",
            ]
        )

        assert bound.arguments["python"] == "3.11"


class TestMcpJsonInstall:
    """Test mcp-json install command."""

    def test_mcp_json_basic(self):
        """Test basic mcp-json install command parsing."""
        command, bound, _ = install_app.parse_args(
            ["mcp-json", "server.py", "--name", "test-server"]
        )

        assert command is not None
        assert bound.arguments["server_spec"] == "server.py"
        assert bound.arguments["server_name"] == "test-server"

    def test_mcp_json_with_copy(self):
        """Test mcp-json install with copy to clipboard option."""
        command, bound, _ = install_app.parse_args(
            ["mcp-json", "server.py", "--name", "test-server", "--copy"]
        )

        assert bound.arguments["copy"] is True

    def test_install_mcp_json_stdout_is_valid_json(
        self, tmp_path: Path, capsys: pytest.CaptureFixture[str]
    ):
        """Long paths and bracketed values must reach stdout unchanged."""
        server_dir = tmp_path / "a-long-directory-name" / "another-long-directory-name"
        server_dir.mkdir(parents=True)
        server_file = server_dir / "server.py"
        server_file.write_text("# placeholder")

        result = install_mcp_json(
            file=server_file,
            server_object=None,
            name="test-server",
            env_vars={"PATTERN": "[red]value[/red]"},
        )

        assert result is True
        config = json.loads(capsys.readouterr().out)
        server_config = config["test-server"]
        assert server_config["args"][-1] == str(server_file.resolve())
        assert server_config["env"] == {"PATTERN": "[red]value[/red]"}


class TestStdioInstall:
    """Test stdio install command."""

    def test_stdio_basic(self):
        """Test basic stdio install command parsing."""
        command, bound, _ = install_app.parse_args(["stdio", "server.py"])

        assert command is not None
        assert bound.arguments["server_spec"] == "server.py"

    def test_stdio_with_copy(self):
        """Test stdio install with copy to clipboard option."""
        command, bound, _ = install_app.parse_args(["stdio", "server.py", "--copy"])

        assert bound.arguments["copy"] is True

    def test_stdio_with_packages(self):
        """Test stdio install with additional packages."""
        command, bound, _ = install_app.parse_args(
            ["stdio", "server.py", "--with", "requests", "--with", "httpx"]
        )

        assert bound.arguments["with_packages"] == ["requests", "httpx"]

    def test_install_stdio_generates_command(self, tmp_path: Path):
        """Test that install_stdio produces a shell command containing fastmcp run."""
        server_file = tmp_path / "server.py"
        server_file.write_text("# placeholder")

        # Capture stdout
        import io
        import sys

        captured = io.StringIO()
        old_stdout = sys.stdout
        sys.stdout = captured
        try:
            result = install_stdio(file=server_file, server_object=None)
        finally:
            sys.stdout = old_stdout

        assert result is True
        output = captured.getvalue()
        assert "fastmcp" in output
        assert "run" in output
        assert str(server_file.resolve()) in output

    def test_install_stdio_with_object(self, tmp_path: Path):
        """Test that install_stdio includes the :object suffix."""
        server_file = tmp_path / "server.py"
        server_file.write_text("# placeholder")

        import io
        import sys

        captured = io.StringIO()
        old_stdout = sys.stdout
        sys.stdout = captured
        try:
            result = install_stdio(file=server_file, server_object="app")
        finally:
            sys.stdout = old_stdout

        assert result is True
        output = captured.getvalue()
        assert f"{server_file.resolve()}:app" in output


class TestGeminiCliInstall:
    """Test gemini-cli install command."""

    def test_gemini_cli_basic(self):
        """Test basic gemini-cli install command parsing."""
        # Parse command with correct parameter names
        command, bound, _ = install_app.parse_args(
            ["gemini-cli", "server.py", "--name", "test-server"]
        )

        # Verify parsing was successful
        assert command is not None
        assert bound.arguments["server_spec"] == "server.py"
        assert bound.arguments["server_name"] == "test-server"

    def test_gemini_cli_with_options(self):
        """Test gemini-cli install with various options."""
        command, bound, _ = install_app.parse_args(
            [
                "gemini-cli",
                "server.py",
                "--name",
                "test-server",
                "--with",
                "package1",
                "--with",
                "package2",
                "--env",
                "VAR1=value1",
            ]
        )

        assert bound.arguments["with_packages"] == ["package1", "package2"]
        assert bound.arguments["env_vars"] == ["VAR1=value1"]

    def test_gemini_cli_with_new_options(self):
        """Test gemini-cli install with new uv options."""
        from pathlib import Path

        command, bound, _ = install_app.parse_args(
            [
                "gemini-cli",
                "server.py",
                "--python",
                "3.11",
                "--project",
                "/workspace",
                "--with-requirements",
                "requirements.txt",
            ]
        )

        assert bound.arguments["python"] == "3.11"
        assert bound.arguments["project"] == Path("/workspace")
        assert bound.arguments["with_requirements"] == Path("requirements.txt")


@pytest.mark.skipif(sys.platform == "win32", reason="Runs a POSIX shell script")
class TestCodexCliInstall:
    """Run `fastmcp install codex-cli` against a stand-in `codex` on PATH."""

    @pytest.fixture
    def server_file(self, tmp_path: Path) -> Path:
        server_file = tmp_path / "server.py"
        server_file.write_text(
            "from fastmcp import FastMCP\n\nmcp = FastMCP('Dice Roller')\n",
            encoding="utf-8",
        )
        return server_file

    @pytest.fixture
    def codex(self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> Path:
        """A `codex` that records its arguments, separated by NUL."""
        codex = tmp_path / "bin" / "codex"
        codex.parent.mkdir()
        codex.write_text('#!/bin/sh\nprintf "%s\\0" "$@" > "$0.argv"\n')
        codex.chmod(0o755)
        monkeypatch.setenv("PATH", str(codex.parent))
        return codex

    def recorded_arguments(self, codex: Path) -> list[str]:
        recorded = codex.with_name("codex.argv").read_text(encoding="utf-8")
        return recorded.split("\0")[:-1]

    async def install(self, *arguments: str) -> None:
        await install_app.run_async(
            ["codex-cli", *arguments], exit_on_error=False, result_action="return_value"
        )

    async def test_registers_server(
        self, server_file: Path, codex: Path, capsys: pytest.CaptureFixture[str]
    ):
        await self.install(
            f"{server_file}:mcp",
            "--with",
            "pandas>=2.0",
            "--env",
            "API_URL=https://example.com/?a=1",
            "--env",
            'GREETING=say "hi"',
        )

        # Codex rejects spaces in server names
        assert self.recorded_arguments(codex) == [
            "mcp",
            "add",
            "Dice-Roller",
            "--env",
            "API_URL=https://example.com/?a=1",
            "--env",
            'GREETING=say "hi"',
            "--",
            "uv",
            "run",
            "--with",
            "fastmcp",
            "--with",
            "pandas>=2.0",
            "fastmcp",
            "run",
            f"{server_file}:mcp",
        ]
        assert "installed 'Dice-Roller' in Codex CLI" in capsys.readouterr().out

    @pytest.mark.parametrize(
        "option", ["--python", "--project", "--with-requirements", "--with-editable"]
    )
    async def test_forwards_uv_option(
        self, server_file: Path, codex: Path, tmp_path: Path, option: str
    ):
        value = "3.12" if option == "--python" else str(tmp_path / "dependency")

        await self.install(str(server_file), option, value)

        arguments = self.recorded_arguments(codex)
        uv_command = arguments[arguments.index("--") + 1 :]
        assert uv_command[uv_command.index(option) + 1] == value

    @pytest.mark.parametrize(
        "program,reason",
        [
            # Codex quotes the config line it could not parse
            (
                "#!/bin/sh\necho '5 | [mcp_servers.demo]' >&2\nexit 1\n",
                "5 | [mcp_servers.demo]",
            ),
            ("#!/bin/sh\nexit 3\n", "exit code 3"),
            ("not a program", "Exec format error"),
        ],
        ids=["stderr", "no-stderr", "not-executable"],
    )
    async def test_reports_failed_registration(
        self,
        server_file: Path,
        codex: Path,
        capsys: pytest.CaptureFixture[str],
        program: str,
        reason: str,
    ):
        codex.write_text(program)

        with pytest.raises(SystemExit) as exc_info:
            await self.install(
                str(server_file), "--name", "demo", "--env", "API_KEY=secret"
            )

        assert exc_info.value.code == 1
        output = " ".join(capsys.readouterr().out.split())
        assert "Failed to install 'demo' in Codex CLI" in output
        assert reason in output
        assert "secret" not in output

    async def test_reports_missing_codex(
        self, server_file: Path, codex: Path, capsys: pytest.CaptureFixture[str]
    ):
        codex.unlink()

        with pytest.raises(SystemExit) as exc_info:
            await self.install(str(server_file))

        assert exc_info.value.code == 1
        assert "Codex CLI not found" in capsys.readouterr().out


class TestInstallCommandParsing:
    """Test command parsing and error handling."""

    def test_install_minimal_args(self):
        """Test install commands with minimal required arguments."""
        # Each command should work with just a server spec
        commands_to_test = [
            ["claude-code", "server.py"],
            ["claude-desktop", "server.py"],
            ["codex-cli", "server.py"],
            ["cursor", "server.py"],
            ["gemini-cli", "server.py"],
            ["goose", "server.py"],
            ["stdio", "server.py"],
        ]

        for cmd_args in commands_to_test:
            command, bound, _ = install_app.parse_args(cmd_args)
            assert command is not None
            assert bound.arguments["server_spec"] == "server.py"

    def test_mcp_json_minimal(self):
        """Test that mcp-json works with minimal arguments."""
        # Should work with just server spec
        command, bound, _ = install_app.parse_args(["mcp-json", "server.py"])
        assert command is not None
        assert bound.arguments["server_spec"] == "server.py"

    def test_stdio_minimal(self):
        """Test that stdio works with minimal arguments."""
        command, bound, _ = install_app.parse_args(["stdio", "server.py"])
        assert command is not None
        assert bound.arguments["server_spec"] == "server.py"

    def test_python_option(self):
        """Test --python option for all install commands."""
        commands_to_test = [
            ["claude-code", "server.py", "--python", "3.11"],
            ["claude-desktop", "server.py", "--python", "3.11"],
            ["codex-cli", "server.py", "--python", "3.11"],
            ["cursor", "server.py", "--python", "3.11"],
            ["gemini-cli", "server.py", "--python", "3.11"],
            ["goose", "server.py", "--python", "3.11"],
            ["mcp-json", "server.py", "--python", "3.11"],
            ["stdio", "server.py", "--python", "3.11"],
        ]

        for cmd_args in commands_to_test:
            command, bound, _ = install_app.parse_args(cmd_args)
            assert command is not None
            assert bound.arguments["python"] == "3.11"

    def test_with_requirements_option(self):
        """Test --with-requirements option for all install commands."""
        commands_to_test = [
            ["claude-code", "server.py", "--with-requirements", "requirements.txt"],
            ["claude-desktop", "server.py", "--with-requirements", "requirements.txt"],
            ["codex-cli", "server.py", "--with-requirements", "requirements.txt"],
            ["cursor", "server.py", "--with-requirements", "requirements.txt"],
            ["gemini-cli", "server.py", "--with-requirements", "requirements.txt"],
            ["mcp-json", "server.py", "--with-requirements", "requirements.txt"],
            ["stdio", "server.py", "--with-requirements", "requirements.txt"],
        ]

        for cmd_args in commands_to_test:
            command, bound, _ = install_app.parse_args(cmd_args)
            assert command is not None
            assert str(bound.arguments["with_requirements"]) == "requirements.txt"

    def test_project_option(self):
        """Test --project option for all install commands."""
        commands_to_test = [
            ["claude-code", "server.py", "--project", "/path/to/project"],
            ["claude-desktop", "server.py", "--project", "/path/to/project"],
            ["codex-cli", "server.py", "--project", "/path/to/project"],
            ["cursor", "server.py", "--project", "/path/to/project"],
            ["gemini-cli", "server.py", "--project", "/path/to/project"],
            ["mcp-json", "server.py", "--project", "/path/to/project"],
            ["stdio", "server.py", "--project", "/path/to/project"],
        ]

        for cmd_args in commands_to_test:
            command, bound, _ = install_app.parse_args(cmd_args)
            assert command is not None
            assert str(bound.arguments["project"]) == str(Path("/path/to/project"))


class TestServerNameValidation:
    """Test server name validation rejects shell metacharacters."""

    @pytest.mark.parametrize(
        "name",
        [
            "my-server",
            "my_server",
            "My Server",
            "server.v2",
            "test123",
        ],
    )
    def test_valid_names(self, name: str):
        assert validate_server_name(name) == name

    @pytest.mark.parametrize(
        "name",
        [
            "test&calc",
            "test|whoami",
            "test;ls",
            "test$(id)",
            "test`id`",
            'test"quoted',
            "test>file",
            "test<file",
            "test\n",
            "test\r\n",
        ],
    )
    def test_rejects_shell_metacharacters(self, name: str):
        with pytest.raises(SystemExit):
            validate_server_name(name)
