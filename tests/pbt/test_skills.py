"""Skill discovery: `skills/list` shows a skill exactly when its files can be read.

The docs promise that FastMCP "checks whether the caller can read every file in
the manifest" before it lists a skill (docs/servers/skills.mdx). `skills/list`
answers that from one resource listing where it can, so the two can drift apart
wherever a listing and a lookup differ. The model is the read itself: each file
of each skill is read through the client and compared with the authored bytes.
"""

import asyncio
from collections.abc import Sequence
from dataclasses import dataclass

from hypothesis import event, example, given, note
from hypothesis import strategies as st
from mcp.shared.exceptions import MCPError
from mcp.types import TextResourceContents

from fastmcp import Client, FastMCP
from fastmcp.resources import Resource
from fastmcp.server.middleware import AuthMiddleware
from fastmcp.server.providers import LocalProvider, Provider
from fastmcp.server.transforms import GetResourceNext, Transform
from fastmcp.skills import Skill, SkillsClientExtension
from fastmcp.skills.provider import SkillCatalogProvider
from fastmcp.utilities.versions import VersionSpec

SKILLS = [
    Skill(name="a", description="d", instructions="A", files={"x.md": "ax"}),
    Skill(name="b", description="d", instructions="B"),
]
FILES = {
    f"skill://{skill.name}/{path}": data.decode()
    for skill in SKILLS
    for path, data in skill.files.items()
}
ONE_FILE = frozenset({"skill://a/x.md"})

# ---------------------------------------------------------------------------
# what can stand between a listed file and its read
# ---------------------------------------------------------------------------


class Unlisted(Provider):
    """Serves URIs it never lists."""

    def __init__(self, uris: frozenset[str]) -> None:
        super().__init__()
        self.uris = uris

    async def _get_resource(
        self, uri: str, version: VersionSpec | None = None
    ) -> Resource | None:
        return shadow(uri) if uri in self.uris else None


class HideFromListings(Transform):
    def __init__(self, uris: frozenset[str]) -> None:
        self.uris = uris

    async def list_resources(self, resources: Sequence[Resource]) -> Sequence[Resource]:
        return [r for r in resources if str(r.uri) not in self.uris]


class RefuseLookups(Transform):
    def __init__(self, uris: frozenset[str]) -> None:
        self.uris = uris

    async def get_resource(
        self,
        uri: str,
        call_next: GetResourceNext,
        *,
        version: VersionSpec | None = None,
    ) -> Resource | None:
        return None if uri in self.uris else await call_next(uri, version=version)


class ShadowLookups(Transform):
    def __init__(self, uris: frozenset[str]) -> None:
        self.uris = uris

    async def get_resource(
        self,
        uri: str,
        call_next: GetResourceNext,
        *,
        version: VersionSpec | None = None,
    ) -> Resource | None:
        if uri in self.uris:
            return shadow(uri)
        return await call_next(uri, version=version)


def shadow(uri: str) -> Resource:
    return Resource.from_function(lambda: "shadow", uri=uri, name="shadow")


def shadows(uris: frozenset[str]) -> LocalProvider:
    provider = LocalProvider()
    for uri in sorted(uris):
        provider.add_resource(shadow(uri))
    return provider


@dataclass(frozen=True)
class Layer:
    kind: str
    uris: frozenset[str]

    def add_to(self, server: FastMCP) -> None:
        uris = self.uris
        match self.kind:
            case "mount":
                server.mount(FastMCP("Child", providers=[shadows(uris)]))
            case "unlisted":
                server.add_provider(Unlisted(uris))
            case "shadow":
                server.add_provider(shadows(uris))
            case "hidden shadow":
                provider = shadows(uris)
                provider.add_transform(HideFromListings(uris))
                server.add_provider(provider)
            case "lookup-only shadow":
                provider = LocalProvider()
                provider.add_transform(ShadowLookups(uris))
                server.add_provider(provider)
            case "hide":
                server.add_transform(HideFromListings(uris))
            case "refuse":
                server.add_transform(RefuseLookups(uris))
            case "disable":
                server.disable(keys={Resource.make_key(uri) + "@" for uri in uris})
            case "deny":
                server.add_middleware(
                    AuthMiddleware(
                        auth=lambda ctx: (
                            str(getattr(ctx.component, "uri", "")) not in uris
                        )
                    )
                )


KINDS = [
    "mount",
    "unlisted",
    "shadow",
    "hidden shadow",
    "lookup-only shadow",
    "hide",
    "refuse",
    "disable",
    "deny",
]
layers = st.lists(
    st.builds(
        Layer,
        kind=st.sampled_from(KINDS),
        uris=st.frozensets(st.sampled_from(sorted(FILES)), min_size=1, max_size=2),
    ),
    max_size=2,
)


async def reads_as_authored(client: Client, uri: str) -> bool:
    try:
        (content,) = await client.read_resource(uri)
    except MCPError as e:
        # A crash is not a refusal.
        if "not found" not in str(e) and "Authorization failed" not in str(e):
            raise
        return False
    assert isinstance(content, TextResourceContents)
    return content.text == FILES[uri]


@given(before=layers, after=layers, mounted=st.booleans())
@example(before=[], after=[Layer("refuse", ONE_FILE)], mounted=False)
@example(before=[], after=[Layer("disable", ONE_FILE)], mounted=False)
@example(before=[Layer("hidden shadow", ONE_FILE)], after=[], mounted=False)
@example(before=[Layer("lookup-only shadow", ONE_FILE)], after=[], mounted=False)
def test_a_skill_is_listed_when_every_file_can_be_read(before, after, mounted):
    note(f"before={before} after={after} mounted={mounted}")
    server = FastMCP("s")
    for layer in before:
        layer.add_to(server)
    catalog = SkillCatalogProvider(SKILLS)
    if mounted:
        server.mount(FastMCP("Skills", providers=[catalog]))
    else:
        server.add_provider(catalog)
    for layer in after:
        layer.add_to(server)

    async def run() -> None:
        async with Client(server, extensions=[SkillsClientExtension()]) as client:
            readable = {uri for uri in FILES if await reads_as_authored(client, uri)}
            want = {
                f"skill://{skill.name}/SKILL.md"
                for skill in SKILLS
                if all(
                    f"skill://{skill.name}/{path}" in readable for path in skill.files
                )
            }
            listed = {entry.uri for entry in await client.list_skills()}
            note(f"readable {readable}, listed {listed}")
            event(f"{len(listed)}/{len(SKILLS)} listed")
            assert listed == want, "skills/list disagrees with reads"

    asyncio.run(run())
