"""FastAPI's `Depends()` on a component is refused instead of becoming an argument."""

import functools
from dataclasses import dataclass
from typing import Annotated

import pytest
from fastapi import Depends as FastAPIDepends
from fastapi import Header, Security
from pydantic import BaseModel

from fastmcp import FastMCP
from fastmcp.client import Client
from fastmcp.dependencies import Depends, Shared
from fastmcp.server.context import Context


def get_token() -> str:
    return "token"


def get_user() -> str:
    return "real-user"


def user_from_default(token: str = FastAPIDepends(get_token)) -> str:
    return f"user:{token}"


def user_from_annotation(token: Annotated[str, FastAPIDepends(get_token)]) -> str:
    return f"user:{token}"


class UserFromInit:
    def __init__(self, token: str = FastAPIDepends(get_token)):
        self.token = token


def supplies_token(fn):
    @functools.wraps(fn)
    async def wrapper():
        return fn(token="supplied")

    return wrapper


def annotated(user: Annotated[str, FastAPIDepends(get_user)]) -> str:
    return user


def default(user: str = FastAPIDepends(get_user)) -> str:
    return user


def security(user: Annotated[str, Security(get_user)]) -> str:
    return user


def string_annotation(
    ctx: Context, user: "Annotated[str, FastAPIDepends(get_user)]"
) -> str:
    return user


@pytest.mark.parametrize("fn", [annotated, default, security, string_annotation])
def test_tool_with_only_fastapi_depends_is_refused(fn):
    mcp = FastMCP()

    with pytest.raises(TypeError, match=rf"'user' of {fn.__name__}\(\) uses FastAPI"):
        mcp.tool(fn)


def test_other_components_are_refused():
    mcp = FastMCP()

    with pytest.raises(TypeError, match="uses FastAPI's Depends"):
        mcp.prompt(annotated)
    with pytest.raises(TypeError, match="uses FastAPI's Depends"):
        mcp.resource("data://user")(annotated)
    with pytest.raises(TypeError, match="uses FastAPI's Depends"):
        mcp.resource("data://{user}")(annotated)


@pytest.mark.parametrize("marker", [Depends, Shared])
@pytest.mark.parametrize("factory", [user_from_default, UserFromInit])
def test_fastapi_depends_inside_a_dependency_is_refused(marker, factory):
    mcp = FastMCP()

    def whoami(user: Annotated[object, marker(factory)]) -> str:
        return str(user)

    with pytest.raises(
        TypeError,
        match=rf"'token' of {factory.__name__}\(\), a dependency of whoami\(\)",
    ):
        mcp.tool(whoami)


def test_fastapi_depends_inside_a_binding_is_refused():
    mcp = FastMCP()

    def greet(user: str) -> str:
        return f"hello {user}"

    def welcome(
        greeting: Annotated[str, Depends(greet, user=Depends(user_from_default))],
    ) -> str:
        return greeting

    with pytest.raises(TypeError, match="'token' of user_from_default"):
        mcp.tool(welcome)


async def test_both_markers_resolve_and_stay_out_of_the_schema():
    mcp = FastMCP()

    def user_from_both(
        token: Annotated[str, FastAPIDepends(get_token), Depends(get_token)],
    ) -> str:
        return f"user:{token}"

    @mcp.tool
    def whoami(
        user: Annotated[str, FastAPIDepends(user_from_both), Depends(user_from_both)],
    ) -> str:
        return user

    async with Client(mcp) as client:
        [tool] = await client.list_tools()
        assert not tool.input_schema.get("properties")
        assert (await client.call_tool("whoami")).data == "user:token"


@pytest.mark.parametrize(
    "dependency",
    [
        Depends(user_from_default, token="bound"),
        Depends(functools.partial(user_from_default, token="bound")),
    ],
)
async def test_supplied_parameters_are_allowed(dependency):
    """The marker is never used when the caller already supplies the parameter."""
    mcp = FastMCP()

    @mcp.tool
    def whoami(user: str = dependency) -> str:
        return user

    async with Client(mcp) as client:
        assert (await client.call_tool("whoami")).data == "user:bound"


async def test_annotated_marker_inside_a_dependency_is_allowed():
    """The function gets its real default or its decorator's value, not the marker."""
    mcp = FastMCP()

    def with_fallback(
        token: Annotated[str, FastAPIDepends(get_token)] = "fallback",
    ) -> str:
        return f"user:{token}"

    @mcp.tool
    def whoami(
        fallback: Annotated[str, Depends(with_fallback)],
        supplied: Annotated[str, Depends(supplies_token(user_from_annotation))],
    ) -> list[str]:
        return [fallback, supplied]

    async with Client(mcp) as client:
        [tool] = await client.list_tools()
        assert not tool.input_schema.get("properties")
        result = await client.call_tool("whoami")
        assert result.data == ["user:fallback", "user:supplied"]


async def test_shared_dependency_still_resolves():
    mcp = FastMCP()

    @mcp.tool
    def whoami(user: str = Shared(get_user)) -> str:
        return user

    async with Client(mcp) as client:
        assert (await client.call_tool("whoami")).data == "real-user"


class Filters(BaseModel):
    limit: int = 10


def bare(filters: Annotated[Filters, FastAPIDepends()]) -> int:
    return filters.limit


def names_the_class(filters: Annotated[Filters, FastAPIDepends(Filters)]) -> int:
    return filters.limit


@pytest.mark.parametrize("fn", [bare, names_the_class])
async def test_grouped_request_parameters_are_still_an_argument(fn):
    """FastAPI builds the class from the request, so the client supplies it."""
    mcp = FastMCP()
    mcp.tool(fn)

    async with Client(mcp) as client:
        result = await client.call_tool(fn.__name__, {"filters": {"limit": 3}})
        assert result.data == 3


class CommonModel(BaseModel):
    user: Annotated[str, FastAPIDepends(get_user)]
    limit: int = 10


@dataclass
class CommonDataclass:
    user: Annotated[str, FastAPIDepends(get_user)]
    limit: int = 10


@dataclass
class Outer:
    common: Annotated[CommonDataclass, FastAPIDepends()]


@pytest.mark.parametrize("common_type", [CommonModel, CommonDataclass, Outer])
def test_dependency_inside_grouped_parameters_is_refused(common_type):
    mcp = FastMCP()

    def whoami(common: Annotated[common_type, FastAPIDepends()]) -> str:
        return str(common)

    with pytest.raises(TypeError, match=r"'user' of Common\w+\(\) uses FastAPI"):
        mcp.tool(whoami)


async def test_other_fastapi_markers_are_still_arguments():
    mcp = FastMCP()

    @mcp.tool
    def echo(value: Annotated[str, Header()]) -> str:
        return value

    async with Client(mcp) as client:
        assert (await client.call_tool("echo", {"value": "hi"})).data == "hi"
