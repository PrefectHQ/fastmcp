import asyncio
import base64
import json
import re
import time
from urllib.parse import parse_qs, urlsplit

import httpx
import pytest
from cryptography.hazmat.primitives import hashes
from cryptography.hazmat.primitives.asymmetric import ec, utils
from fastmcp import Client
from fastmcp.skills.client import SkillsClientExtension

import lore_server as lore

OWNER = "did:plc:owner"
MEMBER = "did:plc:member"
SPACE = f"at:space/{OWNER}/{lore.SPACE_TYPE}/notes"


def public_key(did: str) -> ec.EllipticCurvePublicKey:
    number = 0
    for char in did.removeprefix("did:key:z"):
        number = number * 58 + lore.BASE58.index(char)
    raw = number.to_bytes(35, "big")
    assert raw[:2] == b"\x80\x24"
    return ec.EllipticCurvePublicKey.from_encoded_point(ec.SECP256R1(), raw[2:])


class FakePds:
    """Both accounts' servers: the calls lore_server makes, and what they refuse."""

    def __init__(self) -> None:
        self.records: dict[tuple[str, str, str], dict] = {}
        self.token = 0
        self.key: ec.EllipticCurvePublicKey | None = None
        self.down: set[str] = set()
        self.revoked = False

    def __call__(self, request: httpx.Request) -> httpx.Response:
        url = urlsplit(str(request.url))
        if url.netloc == "plc.directory":
            did = url.path[1:]
            name = did.rsplit(":", 1)[1]
            service = {"id": "#atproto_pds", "serviceEndpoint": f"https://{name}.test"}
            return httpx.Response(
                200, json={"alsoKnownAs": [f"at://{name}.test"], "service": [service]}
            )
        nsid = url.path.removeprefix("/xrpc/")
        query = {key: value[0] for key, value in parse_qs(url.query).items()}
        body = json.loads(request.content) if request.content else {}
        if nsid == "com.atproto.server.createSession":
            assert body == {"identifier": OWNER, "password": "secret"}
            self.token += 1
            return httpx.Response(200, json={"accessJwt": f"session-{self.token}"})
        if nsid == "com.atproto.space.authorizeSpaceSync":
            assert body["delegationToken"] == "delegated"
            self.key = public_key(body["credentialKey"])
            claims = json.dumps({"exp": time.time() + 3600}).encode()
            middle = base64.urlsafe_b64encode(claims).decode().rstrip("=")
            return httpx.Response(200, json={"credential": f"x.{middle}.x"})
        if request.headers["authorization"].startswith("Bearer "):
            if request.headers["authorization"] != f"Bearer session-{self.token}":
                return httpx.Response(400, json={"error": "ExpiredToken"})
            caller = OWNER
        else:
            caller = None
            if self.revoked:
                self.revoked = False
                return httpx.Response(401, json={"error": "InvalidToken"})
            self.verify(request)
        return getattr(self, nsid.rsplit(".", 1)[1])(caller, {**query, **body})

    def verify(self, request: httpx.Request) -> None:
        assert self.key is not None
        params = request.headers["signature-input"].removeprefix("sig=")
        signed = (
            f'"authorization": {request.headers["authorization"]}\n'
            f'"atproto-space-audience": {request.headers["atproto-space-audience"]}\n'
            f'"@signature-params": {params}'
        )
        raw = base64.b64decode(request.headers["signature"][len("sig=:") : -1])
        r, s = int.from_bytes(raw[:32], "big"), int.from_bytes(raw[32:], "big")
        assert s <= lore.P256_ORDER // 2
        self.key.verify(
            utils.encode_dss_signature(r, s),
            signed.encode(),
            ec.ECDSA(hashes.SHA256()),
        )

    def getDelegationToken(self, caller, _):
        return httpx.Response(200, json={"token": "delegated"})

    def listWriters(self, caller, _):
        kind = "com.atproto.space.defs#repoWrite"
        repos = sorted({repo for repo, _, _ in self.records})
        return httpx.Response(
            200, json={"repos": [{"$type": kind, "repo": repo} for repo in repos]}
        )

    def listRecords(self, caller, args):
        if args["repo"] in self.down:
            return httpx.Response(500, json={"error": "InternalServerError"})
        assert caller == OWNER or args["repo"] != OWNER
        found = [
            {"collection": collection, "rkey": rkey, "value": value}
            for (repo, collection, rkey), value in sorted(self.records.items())
            if repo == args["repo"] and collection == args["collection"]
        ]
        # one record a page, so every test pages
        at = int(args.get("cursor", 0))
        page = {"records": found[at : at + 1]}
        if at + 1 < len(found):
            page["cursor"] = str(at + 1)
        return httpx.Response(200, json=page)

    def getRecord(self, caller, args):
        value = self.records.get((args["repo"], args["collection"], args["rkey"]))
        if value is None:
            return httpx.Response(400, json={"error": "RecordNotFound"})
        return httpx.Response(200, json={"value": value})

    def applyWrites(self, caller, args):
        for write in args["writes"]:
            key = (args["repo"], write["collection"], write["rkey"])
            if write["$type"].endswith("#create") == (key in self.records):
                return httpx.Response(400, json={"error": "RecordAlreadyExists"})
        for write in args["writes"]:
            key = (args["repo"], write["collection"], write["rkey"])
            self.records[key] = write["value"]
        return httpx.Response(200, json={})

    def add(self, repo: str, slug: str, content: str, **extra) -> None:
        rkey = slug.replace("/", ":")
        value = {"name": slug, "description": "when testing", "content": content}
        self.records[repo, lore.FILE, rkey] = {
            **value,
            "updatedAt": "2026-01-01T00:00:00.000Z",
            **extra,
        }


@pytest.fixture
def pds(monkeypatch) -> FakePds:
    fake = FakePds()
    transport = httpx.MockTransport(fake)
    monkeypatch.setattr(
        lore, "_space", lore.Space(SPACE, "secret", transport=transport)
    )
    return fake


def run(steps):
    async def go():
        async with Client(lore.mcp, extensions=[SkillsClientExtension()]) as client:

            async def call(tool: str, **arguments):
                result = await client.call_tool(tool, arguments)
                content = result.structured_content
                return content.get("result", content)

            return await steps(call, client)

    return asyncio.run(go())


def note(slug: str, revision: int, content: str = "text") -> dict:
    return {
        "slug": slug,
        "name": "Title",
        "description": "when testing",
        "content": content,
        "revision": revision,
    }


def test_a_save_lands_only_on_the_revision_its_writer_read(pds):
    async def steps(call, _):
        first = await call(
            "lore_save", files=[note("Design Notes/Proxies", 0, "one"), note("b", 0)]
        )
        assert [(r["ref"], r["saved"]) for r in first] == [
            ("design-notes/proxies", True),
            ("b", True),
        ]
        second = await call(
            "lore_save",
            files=[
                note("design-notes/proxies", 1, "two"),
                note("b", 0, "blind"),
                note("new", 3),
                note("!", 0),
            ],
        )
        assert [r["saved"] for r in second] == [True, False, False, False]
        assert "is at revision 1" in second[1]["problem"]
        assert "doesn't exist yet" in second[2]["problem"]
        assert "slug must be" in second[3]["problem"]

        assert (await call("lore_read", ref="b"))["content"] == "text"
        history = await call("lore_history", ref="design-notes/proxies")
        assert [past["revision"] for past in history] == [2, 1]
        old = await call("lore_read", ref="design-notes/proxies", revision=1)
        assert (old["content"], old["revision"]) == ("one", 1)

    run(steps)
    rkeys = {(kind, rkey) for _, kind, rkey in pds.records}
    assert (lore.FILE, "design-notes:proxies") in rkeys
    assert (lore.REVISION, "design-notes:proxies~2") in rkeys


def test_two_saves_racing_on_one_revision_cannot_both_win(pds):
    async def steps(call, _):
        await call("lore_save", files=[note("a", 0)])
        saves = [call("lore_save", files=[note("a", 1, str(n))]) for n in range(3)]
        return [result[0]["saved"] for result in await asyncio.gather(*saves)]

    assert sorted(run(steps)) == [False, False, True]


def test_a_file_from_before_history_keeps_its_text(pds):
    pds.add(OWNER, "old", "before")

    async def steps(call, _):
        assert (await call("lore_save", files=[note("old", 0, "after")]))[0]["saved"]
        return await call("lore_read", ref="old", revision=0)

    assert run(steps)["content"] == "before"


def test_files_members_wrote_are_read_from_their_own_servers(pds):
    pds.add(OWNER, "plan", "ours", revision=1)
    pds.add(MEMBER, "plan", "theirs", revision=1)
    pds.add(MEMBER, "ideas", "smoke signals", revision=1)

    async def steps(call, _):
        index = await call("lore_index")
        refs = [file["ref"] for file in index["files"]]
        assert refs == ["ideas@member.test", "plan", "plan@member.test"]
        assert (await call("lore_read", ref="plan"))["content"] == "ours"
        assert (await call("lore_read", ref="plan@member.test"))["content"] == "theirs"
        assert (await call("lore_read", ref="ideas"))["content"] == "smoke signals"
        hits = await call("lore_search", query="signals smoke")
        assert [hit["ref"] for hit in hits] == ["ideas@member.test"]
        assert await call("lore_search", query="smoke absent") == []

    run(steps)


def test_one_unreachable_member_is_reported_and_hides_nothing_else(pds):
    pds.add(OWNER, "plan", "ours", revision=1)
    pds.add(MEMBER, "ideas", "theirs", revision=1)
    pds.down.add(MEMBER)

    async def steps(call, _):
        return await call("lore_index")

    index = run(steps)
    assert [file["ref"] for file in index["files"]] == ["plan"]
    assert re.search(f"{MEMBER}.*InternalServerError", index["problems"][0])


def test_a_refused_credential_is_replaced(pds):
    pds.add(MEMBER, "ideas", "theirs", revision=1)

    async def steps(call, _):
        await call("lore_index")
        pds.revoked = True
        return await call("lore_index")

    index = run(steps)
    assert len(index["files"]) == 1 and not index["problems"]


def test_an_expired_session_signs_in_again(pds):
    pds.add(OWNER, "plan", "ours", revision=1)

    async def steps(call, _):
        await call("lore_index")
        pds.token += 1
        return await call("lore_index")

    assert len(run(steps)["files"]) == 1


def test_files_under_skills_are_served_as_skills(pds):
    pds.add(OWNER, "skills/deploy", "Ship it. See routing.md.", revision=1)
    pds.add(OWNER, "skills/deploy/routing", "to production", revision=1)
    pds.add(OWNER, "skills/not--valid", "x", revision=1)
    pds.add(OWNER, "plan", "not a skill", revision=1)

    async def steps(_, client):
        skills = await client.list_skills()
        routing = await client.read_resource("skill://deploy/routing.md")
        return str(skills), str(routing)

    skills, routing = run(steps)
    assert "deploy" in skills and "plan" not in skills and "valid" not in skills
    assert "to production" in routing
