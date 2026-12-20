"""Writes what python FastMCP answers for the servers in `mount_tests.zig`:

uv run --with fastmcp python src/testdata/composition.py > src/testdata/composition.txt
"""

import asyncio, json, logging

logging.disable(logging.CRITICAL)
from fastmcp import FastMCP, Client
from fastmcp.utilities.versions import VersionSpec


def build(**kw):
    c = FastMCP("child")

    @c.tool(name="calc", version="1.0", tags={"math"})
    def c1(a: int) -> int:
        return a + 1

    @c.tool(name="calc", version="2.0", tags={"math", "new"})
    def c2(a: int) -> int:
        return a + 2

    @c.tool(name="calc", version="10.0", tags={"internal"})
    def c10(a: int) -> int:
        return a + 10

    @c.tool
    def boom() -> str:
        raise ValueError("Nope")

    @c.resource("data://a", tags={"t"})
    def a() -> str:
        return "A"

    @c.resource("data://t/{x}")
    def t(x: str) -> str:
        return "T" + x

    @c.prompt
    def hi(who: str) -> str:
        return "hi " + who

    p = FastMCP("parent", **kw)

    @p.tool
    def own() -> str:
        return "own"

    @p.tool(name="calc", version="1.5")
    def calc(a: int) -> int:
        return a + 1500

    p.mount(c, namespace="kid", tool_names={"boom": "bang"})
    p.mount(c)
    return p, c


def slim(x):
    return {
        k: v
        for k, v in x.model_dump(by_alias=True, exclude_none=True, mode="json").items()
        if k in ("name", "title", "_meta", "uri", "uriTemplate")
    }


async def show(p, label):
    async with Client(p) as c:
        print("##", label)
        for n, f in (
            ("tools", c.list_tools),
            ("resources", c.list_resources),
            ("templates", c.list_resource_templates),
            ("prompts", c.list_prompts),
        ):
            print(
                n,
                json.dumps(
                    [slim(x) for x in await f()], sort_keys=True, separators=(",", ":")
                ),
            )
        for name, v in (
            ("calc", None),
            ("calc", "1.0"),
            ("calc", "1.5"),
            ("calc", "9"),
            ("kid_calc", None),
            ("kid_calc", "v1"),
            ("kid_bang", None),
            ("kid_boom", None),
        ):
            try:
                r = await c.call_tool_mcp(
                    name,
                    {"a": 0} if "calc" in name else {},
                    meta={"fastmcp": {"version": v}} if v else None,
                )
                print(
                    "call",
                    name,
                    v,
                    r.content[0].text,
                    r.meta.get("fastmcp") if r.meta else None,
                )
            except Exception as e:
                print("call", name, v, e, None)
        for u in (
            "data://a",
            "data://kid/a",
            "data://kid/t/9",
            "data://t/9",
            "data://kid/zz",
        ):
            try:
                print("read", u, (await c.read_resource(u))[0].text)
            except Exception as e:
                print("read", u, e)
        for n in ("hi", "kid_hi"):
            try:
                print(
                    "prompt",
                    n,
                    (await c.get_prompt(n, {"who": "x"})).messages[0].content.text,
                )
            except Exception as e:
                print("prompt", n, e)


async def main():
    p, c = build()
    await show(p, "plain")
    p, c = build()
    p.disable(tags={"internal"})
    p.disable(names={"data://kid/t/{x}", "data://a"})
    p.disable(keys={"tool:own@"})
    await show(p, "hidden")
    p, c = build()
    c.disable(tags={"math"})
    await show(p, "child hides")
    p, c = build()
    p.enable(version=VersionSpec(gte="2"), only=True)
    await show(p, "only")
    p, c = build()
    p.disable(names={"calc"})
    p.enable(names={"calc"}, version=VersionSpec(lt="2"))
    await show(p, "lt2")


asyncio.run(main())
