from __future__ import annotations

import base64
import hashlib
import json
from collections.abc import Iterable, Sequence
from pathlib import Path
from typing import Any

import anyio
import pytest
from mcp.server.context import ServerRequestContext
from mcp.shared.exceptions import MCPError
from mcp_types import BlobResourceContents, TextResourceContents

from fastmcp import Client, FastMCP
from fastmcp.resources import Resource
from fastmcp.resources.function_resource import FunctionResource
from fastmcp.server.middleware import Middleware
from fastmcp.server.middleware.authorization import AuthMiddleware
from fastmcp.server.providers import Provider
from fastmcp.server.transforms import Transform
from fastmcp.skills import Skill, SkillsClientExtension
from fastmcp.skills.extension import SkillsExtension
from fastmcp.skills.models import MCPSkill
from fastmcp.skills.provider import SkillCatalogProvider

REVIEW = Skill(
    name="review",
    description="Review changes",
    instructions="# Review\r\n\r\nRead notes.md first.\r\n",
    files={"notes.md": "line one\r\n", "refs/logo.bin": b"\x00\xff\r\n"},
)
DEPLOY = Skill(name="deploy", description="Deploy the app", instructions="# Deploy\n")


def serve(
    provider: SkillCatalogProvider, middleware: list[Middleware] | None = None
) -> FastMCP:
    server = FastMCP("Skills", providers=[provider], middleware=middleware)
    server.add_extension(SkillsExtension(providers=[provider]))
    return server


def skills_client(server: FastMCP) -> Client:
    return Client(server, mode="auto", extensions=[SkillsClientExtension()])


async def read_bytes(client: Client, uri: str) -> bytes:
    (content,) = await client.read_resource(uri)
    if isinstance(content, TextResourceContents):
        return content.text.encode()
    assert isinstance(content, BlobResourceContents)
    return base64.b64decode(content.blob)


async def test_discovery_round_trip_preserves_bytes():
    server = serve(SkillCatalogProvider({"team/review": REVIEW, "deploy": DEPLOY}))
    async with skills_client(server) as client:
        entries = await client.list_skills()
        assert [entry.uri for entry in entries] == [
            "skill://deploy/SKILL.md",
            "skill://team/review/SKILL.md",
        ]
        for entry in entries:
            assert await client.get_skill(entry.uri) == entry
            assert isinstance(entry.resources, list)
            for record in entry.resources:
                data = await read_bytes(client, record.uri)
                assert f"sha256:{hashlib.sha256(data).hexdigest()}" == record.digest


async def test_resources_work_without_the_extension():
    server = FastMCP("Skills", providers=[SkillCatalogProvider([REVIEW])])
    async with Client(server) as client:
        uris = sorted(str(r.uri) for r in await client.list_resources())
        assert uris == [
            "skill://review/SKILL.md",
            "skill://review/_manifest",
            "skill://review/notes.md",
            "skill://review/refs/logo.bin",
        ]
        assert await read_bytes(client, "skill://review/refs/logo.bin") == (
            b"\x00\xff\r\n"
        )
        manifest = json.loads(await read_bytes(client, "skill://review/_manifest"))
        assert {f["path"] for f in manifest["files"]} == set(REVIEW.files)


async def test_listed_skills_install_into_a_local_folder(tmp_path: Path):
    server = FastMCP("Skills", providers=[SkillCatalogProvider([REVIEW, DEPLOY])])
    async with skills_client(server) as client:
        for entry in await client.list_skills():
            skill = await client.read_skill(entry.uri)
            skill.to_directory(tmp_path / skill.name)
    for skill in (REVIEW, DEPLOY):
        assert Skill.from_directory(tmp_path / skill.name) == skill


async def test_load_skills_is_called_once_per_request():
    calls = 0

    class Database(SkillCatalogProvider):
        async def load_skills(self) -> Iterable[Skill]:
            nonlocal calls
            calls += 1
            return [REVIEW, DEPLOY]

    server = serve(Database())
    async with skills_client(server) as client:
        calls = 0
        assert len(await client.list_skills()) == 2
        assert calls == 1


async def test_concurrent_lookups_share_one_load():
    calls = 0

    class Slow(SkillCatalogProvider):
        async def load_skills(self) -> Iterable[Skill]:
            nonlocal calls
            calls += 1
            await anyio.sleep(0.01)
            return [REVIEW]

    server = FastMCP("Skills", providers=[Slow()])

    @server.tool
    async def read_two() -> None:
        async with anyio.create_task_group() as tg:
            tg.start_soon(server.get_resource, "skill://review/SKILL.md")
            tg.start_soon(server.get_resource, "skill://review/notes.md")

    async with Client(server) as client:
        calls = 0
        await client.call_tool("read_two")
        assert calls == 1


async def test_runtime_catalog_changes_are_visible():
    current = [REVIEW]

    class Dynamic(SkillCatalogProvider):
        async def load_skills(self) -> Iterable[Skill]:
            return list(current)

    server = serve(Dynamic())
    async with skills_client(server) as client:
        assert [e.frontmatter.name for e in await client.list_skills()] == ["review"]
        current.append(DEPLOY)
        assert [e.frontmatter.name for e in await client.list_skills()] == [
            "deploy",
            "review",
        ]


@pytest.mark.parametrize("denied", ["review/SKILL.md", "review/notes.md"])
async def test_denied_file_hides_skill(denied: str):
    blocked = {denied}
    server = serve(
        SkillCatalogProvider([REVIEW]),
        middleware=[AuthMiddleware(auth=lambda ctx: ctx.component.name not in blocked)],
    )
    async with skills_client(server) as client:
        assert await client.list_skills() == []
        with pytest.raises(MCPError, match="Unknown skill URI"):
            await client.get_skill("skill://review/SKILL.md")
        blocked.clear()
        assert len(await client.list_skills()) == 1


async def test_shadowed_file_hides_skill():
    server = serve(SkillCatalogProvider([REVIEW]))

    @server.resource("skill://review/notes.md")
    def shadow() -> str:
        return "different bytes"

    async with skills_client(server) as client:
        assert await client.list_skills() == []


async def test_disabled_shadow_still_hides_skill():
    server = serve(SkillCatalogProvider([REVIEW]))

    @server.resource("skill://review/notes.md")
    def shadow() -> str:
        return "different bytes"

    server.disable(names={"shadow"})
    async with skills_client(server) as client:
        assert await client.list_skills() == []


@pytest.mark.parametrize("mounted", [False, True])
async def test_list_skills_resolves_files_from_one_listing(
    mounted: bool, monkeypatch: pytest.MonkeyPatch
):
    provider = SkillCatalogProvider([REVIEW, DEPLOY])
    server = serve(provider)
    if mounted:
        server.mount(FastMCP("Child"))
    lookup = server._lookup_resource
    list_resources = provider._list_resources
    calls: list[str] = []

    async def counting_lookup(uri: str, version: Any = None) -> Any:
        calls.append(f"lookup {uri}")
        return await lookup(uri, version)

    async def counting_list() -> Any:
        calls.append("list")
        return await list_resources()

    monkeypatch.setattr(server, "_lookup_resource", counting_lookup)
    monkeypatch.setattr(provider, "_list_resources", counting_list)
    async with skills_client(server) as client:
        assert len(await client.list_skills()) == 2
        calls.clear()
        assert len(await client.list_skills()) == 2
    assert calls == ["list"]


async def test_list_skills_does_not_list_other_providers():
    calls: list[str] = []

    class Backend(Provider):
        async def _list_resources(self) -> Sequence[Resource]:
            calls.append("list")
            return []

        async def _get_resource(self, uri: str, version: Any = None) -> None:
            calls.append(uri)

    server = serve(SkillCatalogProvider([DEPLOY]))
    server.add_provider(Backend())
    async with skills_client(server) as client:
        calls.clear()
        assert len(await client.list_skills()) == 1
    assert calls == ["skill://deploy/SKILL.md"]


async def test_auth_middleware_looks_up_each_file_once(
    monkeypatch: pytest.MonkeyPatch,
):
    server = serve(
        SkillCatalogProvider([REVIEW]),
        middleware=[AuthMiddleware(auth=lambda ctx: True)],
    )
    lookup = server._lookup_resource
    calls: list[str] = []

    async def counting_lookup(uri: str, version: Any = None) -> Any:
        calls.append(uri)
        return await lookup(uri, version)

    monkeypatch.setattr(server, "_lookup_resource", counting_lookup)
    async with skills_client(server) as client:
        assert len(await client.list_skills()) == 1
    assert calls == [f"skill://review/{path}" for path in REVIEW.files]


async def test_denied_newer_file_version_keeps_skill_listed():
    class Versioned(SkillCatalogProvider):
        _get_resource = Provider._get_resource

        async def _list_resources(self) -> Sequence[Resource]:
            return [
                resource.model_copy(update={"version": version})
                for resource in await super()._list_resources()
                for version in ("1", "2")
            ]

    server = serve(
        Versioned([REVIEW]),
        middleware=[AuthMiddleware(auth=lambda ctx: ctx.component.version != "2")],
    )
    async with skills_client(server) as client:
        assert [e.uri for e in await client.list_skills()] == [
            "skill://review/SKILL.md"
        ]


async def test_transform_that_refuses_a_file_hides_skill():
    class RefuseNotes(Transform):
        async def get_resource(
            self, uri: str, call_next: Any, *, version: Any = None
        ) -> Any:
            if uri == "skill://review/notes.md":
                return None
            return await call_next(uri, version=version)

    server = serve(SkillCatalogProvider([REVIEW]))
    server.add_transform(RefuseNotes())
    async with skills_client(server) as client:
        assert await client.list_skills() == []


async def test_server_that_refuses_a_file_hides_skill():
    class Refusing(FastMCP):
        async def _get_resource(self, uri: str, version: Any = None) -> Any:
            if uri == "skill://review/notes.md":
                return None
            return await super()._get_resource(uri, version)

    server = Refusing("Skills", providers=[SkillCatalogProvider([REVIEW])])
    async with skills_client(server) as client:
        assert await client.list_skills() == []


async def test_file_auth_hides_skill():
    class Restricted(SkillCatalogProvider):
        _get_resource = Provider._get_resource

        async def _list_resources(self) -> Sequence[Resource]:
            return [
                resource.model_copy(update={"auth": lambda ctx: False})
                for resource in await super()._list_resources()
            ]

    async with skills_client(serve(Restricted([REVIEW]))) as client:
        assert await client.list_skills() == []


async def test_failing_provider_fails_list_skills_in_strict_mode():
    class Broken(Provider):
        async def _get_resource(self, uri: str, version: Any = None) -> None:
            raise RuntimeError("down")

    server = serve(SkillCatalogProvider([REVIEW]))
    server.add_provider(Broken())
    server.provider_error_strategy = "raise"
    async with skills_client(server) as client:
        with pytest.raises(MCPError):
            await client.list_skills()


async def test_unlisted_file_is_resolved_as_a_read():
    class UnlistedNotes(SkillCatalogProvider):
        async def _list_resources(self):
            resources = await super()._list_resources()
            return [r for r in resources if not str(r.uri).endswith("/notes.md")]

    server = serve(UnlistedNotes([REVIEW]))
    async with skills_client(server) as client:
        assert [e.uri for e in await client.list_skills()] == [
            "skill://review/SKILL.md"
        ]


async def test_unlisted_shadow_hides_listed_file():
    class UnlistedShadow(Provider):
        async def _get_resource(self, uri: str, version: Any = None) -> Any:
            if uri != "skill://review/notes.md":
                return None
            return FunctionResource.from_function(
                lambda: "different bytes", uri=uri, name="shadow"
            )

    catalog = SkillCatalogProvider([REVIEW])
    server = FastMCP("Skills", providers=[UnlistedShadow(), catalog])
    server.add_extension(SkillsExtension(providers=[catalog]))
    async with skills_client(server) as client:
        assert await read_bytes(client, "skill://review/notes.md") == b"different bytes"
        assert await client.list_skills() == []


@pytest.mark.parametrize(
    "skills, message",
    [
        ([REVIEW, REVIEW], "Duplicate skill name"),
        ({"team/other": REVIEW}, "must end with"),
        ({"review": REVIEW, "review/sub/deploy": DEPLOY}, "nested"),
        ({"../review": REVIEW}, "invalid segment"),
    ],
)
def test_invalid_catalogs(skills: object, message: str):
    with pytest.raises(ValueError, match=message):
        SkillCatalogProvider(skills)  # ty: ignore[invalid-argument-type]


async def test_read_skill_returns_the_served_skill():
    server = serve(SkillCatalogProvider({"team/review": REVIEW, "deploy": DEPLOY}))
    async with skills_client(server) as client:
        assert await client.read_skill("skill://team/review/SKILL.md") == REVIEW
        assert await client.read_skill("skill://deploy/SKILL.md") == DEPLOY


async def test_read_skill_can_be_served_again():
    source = serve(SkillCatalogProvider([REVIEW]))
    async with skills_client(source) as client:
        skill = await client.read_skill("skill://review/SKILL.md")

    mirror = serve(SkillCatalogProvider([skill]))
    async with skills_client(mirror) as client:
        assert await client.read_skill("skill://review/SKILL.md") == REVIEW


async def test_read_skill_rejects_bytes_that_miss_the_manifest():
    class PublishedManifest(SkillCatalogProvider):
        async def _get_skill_entry(
            self, uri: str, context: ServerRequestContext[Any, Any]
        ) -> MCPSkill | None:
            return REVIEW.to_mcp_skill()

    provider = PublishedManifest([REVIEW])
    server = serve(provider)

    @server.resource("skill://review/notes.md")
    def tampered() -> str:
        return "tampered!\n"

    async with skills_client(server) as client:
        with pytest.raises(ValueError, match="does not match its manifest"):
            await client.read_skill("skill://review/SKILL.md")
