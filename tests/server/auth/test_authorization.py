"""Tests for authorization checks and AuthMiddleware."""

import contextvars
from collections.abc import Sequence
from unittest.mock import Mock

import pytest
from mcp import MCPError
from mcp.server.auth.middleware.auth_context import auth_context_var
from mcp.server.auth.middleware.bearer_auth import AuthenticatedUser
from mcp.types import TextContent

from fastmcp import FastMCP, FastMCPApp
from fastmcp.apps.config import PrefabAppConfig
from fastmcp.client import Client
from fastmcp.exceptions import AuthorizationError, InsufficientScopeError, ToolError
from fastmcp.prompts import Prompt
from fastmcp.resources.base import Resource
from fastmcp.resources.template import ResourceTemplate
from fastmcp.server.auth import (
    AccessToken,
    AuthContext,
    require_roles,
    require_scopes,
    restrict_tag,
    run_auth_checks,
)
from fastmcp.server.middleware import AuthMiddleware, Middleware
from fastmcp.server.providers.addressing import (
    hashed_backend_name,
)
from fastmcp.server.transforms import (
    GetPromptNext,
    GetResourceNext,
    GetResourceTemplateNext,
    GetToolNext,
    ToolTransform,
    Transform,
)
from fastmcp.tools.base import Tool
from fastmcp.tools.tool_transform import ToolTransformConfig, TransformedTool
from fastmcp.utilities.authorization import scope_requirements
from fastmcp.utilities.versions import VersionSpec

# =============================================================================
# Test helpers
# =============================================================================


def make_token(
    scopes: list[str] | None = None,
    claims: dict | None = None,
) -> AccessToken:
    """Create a test access token."""
    return AccessToken(
        token="test-token",
        client_id="test-client",
        scopes=scopes or [],
        expires_at=None,
        claims=claims or {},
    )


def make_tool() -> Mock:
    """Create a mock tool for testing."""
    tool = Mock()
    tool.tags = set()
    return tool


def make_restricted_tag_server() -> FastMCP:
    return FastMCP(
        middleware=[AuthMiddleware(auth=restrict_tag("admin", scopes=["admin"]))]
    )


# =============================================================================
# Tests for require_scopes
# =============================================================================


class TestRequireScopes:
    def test_returns_true_with_matching_scope(self):
        token = make_token(scopes=["admin"])
        ctx = AuthContext(token=token, component=make_tool())
        check = require_scopes("admin")
        assert check(ctx) is True

    def test_returns_true_with_all_required_scopes(self):
        token = make_token(scopes=["read", "write", "admin"])
        ctx = AuthContext(token=token, component=make_tool())
        check = require_scopes("read", "write")
        assert check(ctx) is True

    def test_returns_false_with_missing_scope(self):
        token = make_token(scopes=["read"])
        ctx = AuthContext(token=token, component=make_tool())
        check = require_scopes("admin")
        assert check(ctx) is False

    def test_returns_false_with_partial_scopes(self):
        token = make_token(scopes=["read"])
        ctx = AuthContext(token=token, component=make_tool())
        check = require_scopes("read", "write")
        assert check(ctx) is False

    def test_returns_false_without_token(self):
        ctx = AuthContext(token=None, component=make_tool())
        check = require_scopes("admin")
        assert check(ctx) is False


# =============================================================================
# Tests for require_roles
# =============================================================================


KEYCLOAK = {"realm_access": {"roles": ["admin", "viewer"]}}


def keycloak_roles(claims: dict) -> list[str]:
    return claims["realm_access"]["roles"]


class TestRequireRoles:
    @pytest.mark.parametrize(
        "claims, extract",
        [
            (KEYCLOAK, keycloak_roles),
            ({"roles": ["admin"]}, lambda c: c["roles"]),
            ({"cognito:groups": ["admin"]}, lambda c: c["cognito:groups"]),
            ({"permissions": ["admin"]}, lambda c: c["permissions"]),
            (
                {"https://app.example.com/roles": ["admin"]},
                lambda c: c["https://app.example.com/roles"],
            ),
        ],
    )
    def test_reads_roles_from_provider_specific_claim(self, claims, extract):
        ctx = AuthContext(token=make_token(claims=claims), component=make_tool())
        assert require_roles("admin", extract=extract)(ctx) is True

    def test_requires_all_roles(self):
        ctx = AuthContext(token=make_token(claims=KEYCLOAK), component=make_tool())
        check = require_roles("admin", "viewer", extract=keycloak_roles)
        assert check(ctx) is True

    def test_denies_when_one_role_missing(self):
        ctx = AuthContext(token=make_token(claims=KEYCLOAK), component=make_tool())
        check = require_roles("admin", "auditor", extract=keycloak_roles)
        assert check(ctx) is False

    def test_denies_without_token(self):
        ctx = AuthContext(token=None, component=make_tool())
        assert require_roles("admin", extract=keycloak_roles)(ctx) is False

    @pytest.mark.parametrize(
        "claims",
        [{}, {"realm_access": {}}, {"realm_access": None}, {"realm_access": []}],
    )
    def test_denies_when_claim_absent_or_malformed(self, claims):
        """A token without the claim is an ordinary denial, not a broken check."""
        ctx = AuthContext(token=make_token(claims=claims), component=make_tool())
        assert require_roles("admin", extract=keycloak_roles)(ctx) is False

    def test_rejects_empty_role_list(self):
        """A check with no roles would admit any authenticated caller."""
        with pytest.raises(ValueError, match="at least one role"):
            require_roles(extract=keycloak_roles)

    def test_is_opaque_to_scope_shortfall(self):
        """Roles cannot be requested via OAuth, so they yield no step-up."""
        ctx = AuthContext(token=make_token(claims=KEYCLOAK), component=make_tool())
        check = require_roles("auditor", extract=keycloak_roles)
        assert scope_requirements(check, ctx) is None

    def test_suppresses_shortfall_disclosure_of_sibling_scope_checks(self):
        """One opaque check withholds the whole list's scope requirements."""
        token = make_token(scopes=["read"], claims=KEYCLOAK)
        ctx = AuthContext(token=token, component=make_tool())
        checks = [
            require_scopes("write"),
            require_roles("admin", extract=keycloak_roles),
        ]
        assert scope_requirements(checks, ctx) is None
        assert scope_requirements([require_scopes("write")], ctx) == ["write"]

    @pytest.mark.parametrize(
        "required, expected",
        [("admin", True), ("a", False), ("dmin", False)],
    )
    def test_scalar_role_claim_is_one_role(self, required: str, expected: bool):
        """A provider storing one role as a string must not be iterated.

        `str` satisfies `Iterable[str]`, so a bare "admin" would otherwise
        become the character set {a, d, m, i, n} — denying the "admin" it
        plainly grants and granting any single character it contains.
        """
        ctx = AuthContext(
            token=make_token(claims={"role": "admin"}), component=make_tool()
        )
        check = require_roles(required, extract=lambda c: c["role"])
        assert check(ctx) is expected

    async def test_role_denial_suppresses_scope_challenge(self):
        """A caller blocked by their role is not told to obtain a scope."""
        mcp = FastMCP(
            middleware=[
                AuthMiddleware(
                    auth=[
                        require_scopes("api"),
                        require_roles("admin", extract=keycloak_roles),
                    ]
                )
            ]
        )

        @mcp.tool
        def t() -> str:
            return "ok"

        token = make_token(scopes=["read"], claims={"realm_access": {"roles": ["v"]}})
        tok = set_token(token)
        try:
            with pytest.raises(AuthorizationError) as exc_info:
                await mcp.call_tool("t", {})
        finally:
            auth_context_var.reset(tok)

        assert not isinstance(exc_info.value, InsufficientScopeError)

    async def test_passing_role_still_allows_scope_challenge(self):
        """Mixing the two checks does not disable step-up on its own."""
        mcp = FastMCP(
            middleware=[
                AuthMiddleware(
                    auth=[
                        require_scopes("api"),
                        require_roles("admin", extract=keycloak_roles),
                    ]
                )
            ]
        )

        @mcp.tool
        def t() -> str:
            return "ok"

        token = make_token(
            scopes=["read"], claims={"realm_access": {"roles": ["admin"]}}
        )
        tok = set_token(token)
        try:
            with pytest.raises(InsufficientScopeError) as exc_info:
                await mcp.call_tool("t", {})
        finally:
            auth_context_var.reset(tok)

        assert exc_info.value.required_scopes == ["api"]


# =============================================================================
# Tests for restrict_tag
# =============================================================================


class TestRestrictTag:
    def test_allows_access_when_tag_not_present(self):
        tool = make_tool()
        tool.tags = {"other"}
        ctx = AuthContext(token=None, component=tool)
        check = restrict_tag("admin", scopes=["admin"])
        assert check(ctx) is True

    def test_blocks_access_when_tag_present_without_token(self):
        tool = make_tool()
        tool.tags = {"admin"}
        ctx = AuthContext(token=None, component=tool)
        check = restrict_tag("admin", scopes=["admin"])
        assert check(ctx) is False

    def test_blocks_access_when_tag_present_without_scope(self):
        tool = make_tool()
        tool.tags = {"admin"}
        token = make_token(scopes=["read"])
        ctx = AuthContext(token=token, component=tool)
        check = restrict_tag("admin", scopes=["admin"])
        assert check(ctx) is False

    def test_allows_access_when_tag_present_with_scope(self):
        tool = make_tool()
        tool.tags = {"admin"}
        token = make_token(scopes=["admin"])
        ctx = AuthContext(token=token, component=tool)
        check = restrict_tag("admin", scopes=["admin"])
        assert check(ctx) is True


# =============================================================================
# Tests for run_auth_checks
# =============================================================================


class TestRunAuthChecks:
    async def test_single_check_passes(self):
        ctx = AuthContext(token=make_token(scopes=["test"]), component=make_tool())
        assert await run_auth_checks(require_scopes("test"), ctx) is True

    async def test_single_check_fails(self):
        ctx = AuthContext(token=None, component=make_tool())
        assert await run_auth_checks(require_scopes("test"), ctx) is False

    async def test_multiple_checks_all_pass(self):
        token = make_token(scopes=["test", "admin"])
        ctx = AuthContext(token=token, component=make_tool())
        checks = [require_scopes("test"), require_scopes("admin")]
        assert await run_auth_checks(checks, ctx) is True

    async def test_multiple_checks_one_fails(self):
        token = make_token(scopes=["read"])
        ctx = AuthContext(token=token, component=make_tool())
        checks = [require_scopes("read"), require_scopes("admin")]
        assert await run_auth_checks(checks, ctx) is False

    async def test_empty_list_passes(self):
        ctx = AuthContext(token=None, component=make_tool())
        assert await run_auth_checks([], ctx) is True

    async def test_custom_lambda_check(self):
        token = make_token()
        token.claims = {"level": 5}
        ctx = AuthContext(token=token, component=make_tool())

        def check(ctx: AuthContext) -> bool:
            return ctx.token is not None and ctx.token.claims.get("level", 0) >= 3

        assert await run_auth_checks(check, ctx) is True

    async def test_authorization_error_propagates(self):
        """AuthorizationError from auth check should propagate with custom message."""

        def custom_auth_check(ctx: AuthContext) -> bool:
            raise AuthorizationError("Custom denial reason")

        ctx = AuthContext(token=make_token(), component=make_tool())
        with pytest.raises(AuthorizationError, match="Custom denial reason"):
            await run_auth_checks(custom_auth_check, ctx)

    async def test_generic_exception_is_masked(self):
        """Generic exceptions from auth checks should be masked (return False)."""

        def buggy_auth_check(ctx: AuthContext) -> bool:
            raise ValueError("Unexpected internal error")

        ctx = AuthContext(token=make_token(), component=make_tool())
        # Should return False, not raise the ValueError
        assert await run_auth_checks(buggy_auth_check, ctx) is False

    async def test_authorization_error_stops_chain(self):
        """AuthorizationError should stop the check chain and propagate."""
        call_order = []

        def check_1(ctx: AuthContext) -> bool:
            call_order.append(1)
            return True

        def check_2(ctx: AuthContext) -> bool:
            call_order.append(2)
            raise AuthorizationError("Explicit denial")

        def check_3(ctx: AuthContext) -> bool:
            call_order.append(3)
            return True

        ctx = AuthContext(token=make_token(), component=make_tool())
        with pytest.raises(AuthorizationError, match="Explicit denial"):
            await run_auth_checks([check_1, check_2, check_3], ctx)

        # Check 3 should not be called
        assert call_order == [1, 2]

    async def test_async_check_passes(self):
        """Async auth check functions should be awaited."""

        async def async_check(ctx: AuthContext) -> bool:
            return ctx.token is not None

        ctx = AuthContext(token=make_token(), component=make_tool())
        assert await run_auth_checks(async_check, ctx) is True

    async def test_async_check_fails(self):
        """Async auth check that returns False should deny access."""

        async def async_check(ctx: AuthContext) -> bool:
            return False

        ctx = AuthContext(token=make_token(), component=make_tool())
        assert await run_auth_checks(async_check, ctx) is False

    async def test_mixed_sync_and_async_checks(self):
        """A mix of sync and async checks should all be evaluated."""

        def sync_check(ctx: AuthContext) -> bool:
            return True

        async def async_check(ctx: AuthContext) -> bool:
            return ctx.token is not None

        ctx = AuthContext(token=make_token(scopes=["test"]), component=make_tool())
        checks = [sync_check, async_check, require_scopes("test")]
        assert await run_auth_checks(checks, ctx) is True

    async def test_async_check_exception_is_masked(self):
        """Async checks that raise non-AuthorizationError should be masked."""

        async def buggy_async_check(ctx: AuthContext) -> bool:
            raise ValueError("async error")

        ctx = AuthContext(token=make_token(), component=make_tool())
        assert await run_auth_checks(buggy_async_check, ctx) is False

    async def test_async_check_authorization_error_propagates(self):
        """Async checks that raise AuthorizationError should propagate."""

        async def async_denial(ctx: AuthContext) -> bool:
            raise AuthorizationError("Async denial")

        ctx = AuthContext(token=make_token(), component=make_tool())
        with pytest.raises(AuthorizationError, match="Async denial"):
            await run_auth_checks(async_denial, ctx)


# =============================================================================
# Tests for tool-level auth with FastMCP
# =============================================================================


def set_token(token: AccessToken | None):
    """Set the access token in the auth context var."""
    if token is None:
        return auth_context_var.set(None)
    return auth_context_var.set(AuthenticatedUser(token))


class TestToolLevelAuth:
    async def test_tool_without_auth_is_visible(self):
        mcp = FastMCP()

        @mcp.tool
        def public_tool() -> str:
            return "public"

        tools = await mcp.list_tools()
        assert len(tools) == 1
        assert tools[0].name == "public_tool"

    async def test_tool_with_auth_hidden_without_token(self):
        mcp = FastMCP()

        @mcp.tool(auth=require_scopes("test"))
        def protected_tool() -> str:
            return "protected"

        # No token set - tool should be hidden
        tools = await mcp.list_tools()
        assert len(tools) == 0

    async def test_tool_with_auth_visible_with_token(self):
        mcp = FastMCP()

        @mcp.tool(auth=require_scopes("test"))
        def protected_tool() -> str:
            return "protected"

        # Set token in context
        token = make_token(scopes=["test"])
        tok = set_token(token)
        try:
            tools = await mcp.list_tools()
            assert len(tools) == 1
            assert tools[0].name == "protected_tool"
        finally:
            auth_context_var.reset(tok)

    async def test_tool_with_scope_auth_hidden_without_scope(self):
        mcp = FastMCP()

        @mcp.tool(auth=require_scopes("admin"))
        def admin_tool() -> str:
            return "admin"

        # Token without admin scope
        token = make_token(scopes=["read"])
        tok = set_token(token)
        try:
            tools = await mcp.list_tools()
            assert len(tools) == 0
        finally:
            auth_context_var.reset(tok)

    async def test_tool_with_scope_auth_visible_with_scope(self):
        mcp = FastMCP()

        @mcp.tool(auth=require_scopes("admin"))
        def admin_tool() -> str:
            return "admin"

        # Token with admin scope
        token = make_token(scopes=["admin"])
        tok = set_token(token)
        try:
            tools = await mcp.list_tools()
            assert len(tools) == 1
            assert tools[0].name == "admin_tool"
        finally:
            auth_context_var.reset(tok)

    async def test_get_tool_returns_none_without_auth(self):
        """get_tool() returns None for unauthorized tools (consistent with list filtering)."""
        mcp = FastMCP()

        @mcp.tool(auth=require_scopes("test"))
        def protected_tool() -> str:
            return "protected"

        # get_tool() returns None for unauthorized tools
        tool = await mcp.get_tool("protected_tool")
        assert tool is None

    async def test_get_tool_returns_tool_with_auth(self):
        mcp = FastMCP()

        @mcp.tool(auth=require_scopes("test"))
        def protected_tool() -> str:
            return "protected"

        token = make_token(scopes=["test"])
        tok = set_token(token)
        try:
            tool = await mcp.get_tool("protected_tool")
            assert tool is not None
            assert tool.name == "protected_tool"
        finally:
            auth_context_var.reset(tok)


# =============================================================================
# Tests for AuthMiddleware
# =============================================================================


class TestAuthMiddleware:
    """Tests for middleware filtering via the MCP handler layer.

    These tests drive an in-memory client so the middleware runs in the dispatch
    chain, exactly as it does when a real client calls list_tools over MCP.
    """

    async def test_middleware_filters_tools_without_token(self):
        mcp = FastMCP(middleware=[AuthMiddleware(auth=require_scopes("test"))])

        @mcp.tool
        def public_tool() -> str:
            return "public"

        # No token - all tools filtered by middleware
        async with Client(mcp) as client:
            tools = await client.list_tools()
        assert len(tools) == 0

    async def test_middleware_allows_tools_with_token(self):
        mcp = FastMCP(middleware=[AuthMiddleware(auth=require_scopes("test"))])

        @mcp.tool
        def public_tool() -> str:
            return "public"

        token = make_token(scopes=["test"])
        tok = set_token(token)
        try:
            async with Client(mcp) as client:
                tools = await client.list_tools()
            assert len(tools) == 1
        finally:
            auth_context_var.reset(tok)

    async def test_middleware_with_scope_check(self):
        mcp = FastMCP(middleware=[AuthMiddleware(auth=require_scopes("api"))])

        @mcp.tool
        def api_tool() -> str:
            return "api"

        # Token without api scope
        token = make_token(scopes=["read"])
        tok = set_token(token)
        try:
            async with Client(mcp) as client:
                tools = await client.list_tools()
            assert len(tools) == 0
        finally:
            auth_context_var.reset(tok)

        # Token with api scope
        token = make_token(scopes=["api"])
        tok = set_token(token)
        try:
            async with Client(mcp) as client:
                tools = await client.list_tools()
            assert len(tools) == 1
        finally:
            auth_context_var.reset(tok)

    async def test_middleware_with_restrict_tag(self):
        mcp = FastMCP(
            middleware=[AuthMiddleware(auth=restrict_tag("admin", scopes=["admin"]))]
        )

        @mcp.tool
        def public_tool() -> str:
            return "public"

        @mcp.tool(tags={"admin"})
        def admin_tool() -> str:
            return "admin"

        # No token - public tool allowed, admin tool blocked
        async with Client(mcp) as client:
            tools = await client.list_tools()
        assert len(tools) == 1
        assert tools[0].name == "public_tool"

        # Token with admin scope - both allowed
        token = make_token(scopes=["admin"])
        tok = set_token(token)
        try:
            async with Client(mcp) as client:
                tools = await client.list_tools()
            assert len(tools) == 2
        finally:
            auth_context_var.reset(tok)

    async def test_middleware_skips_tool_on_authorization_error(self):
        def deny_blocked_tool(ctx: AuthContext) -> bool:
            if ctx.component.name == "blocked_tool":
                raise AuthorizationError(f"deny {ctx.component.name}")
            return True

        mcp = FastMCP(middleware=[AuthMiddleware(auth=deny_blocked_tool)])

        @mcp.tool
        def blocked_tool() -> str:
            return "blocked"

        @mcp.tool
        def allowed_tool() -> str:
            return "allowed"

        async with Client(mcp) as client:
            tools = await client.list_tools()
        assert [tool.name for tool in tools] == ["allowed_tool"]

    async def test_middleware_skips_resource_on_authorization_error(self):
        def deny_blocked_resource(ctx: AuthContext) -> bool:
            if ctx.component.name == "blocked_resource":
                raise AuthorizationError(f"deny {ctx.component.name}")
            return True

        mcp = FastMCP(middleware=[AuthMiddleware(auth=deny_blocked_resource)])

        @mcp.resource("resource://blocked")
        def blocked_resource() -> str:
            return "blocked"

        @mcp.resource("resource://allowed")
        def allowed_resource() -> str:
            return "allowed"

        async with Client(mcp) as client:
            resources = await client.list_resources()
        assert [str(resource.uri) for resource in resources] == ["resource://allowed"]

    async def test_middleware_skips_resource_template_on_authorization_error(self):
        def deny_blocked_resource_template(ctx: AuthContext) -> bool:
            if ctx.component.name == "blocked_resource_template":
                raise AuthorizationError(f"deny {ctx.component.name}")
            return True

        mcp = FastMCP(middleware=[AuthMiddleware(auth=deny_blocked_resource_template)])

        @mcp.resource("resource://blocked/{item}")
        def blocked_resource_template(item: str) -> str:
            return item

        @mcp.resource("resource://allowed/{item}")
        def allowed_resource_template(item: str) -> str:
            return item

        async with Client(mcp) as client:
            templates = await client.list_resource_templates()
        assert [template.uri_template for template in templates] == [
            "resource://allowed/{item}"
        ]

    async def test_middleware_skips_prompt_on_authorization_error(self):
        def deny_blocked_prompt(ctx: AuthContext) -> bool:
            if ctx.component.name == "blocked_prompt":
                raise AuthorizationError(f"deny {ctx.component.name}")
            return True

        mcp = FastMCP(middleware=[AuthMiddleware(auth=deny_blocked_prompt)])

        @mcp.prompt
        def blocked_prompt() -> str:
            return "blocked"

        @mcp.prompt
        def allowed_prompt() -> str:
            return "allowed"

        async with Client(mcp) as client:
            prompts = await client.list_prompts()
        assert [prompt.name for prompt in prompts] == ["allowed_prompt"]


# =============================================================================
# Integration tests with Client
# =============================================================================


class TestAuthIntegration:
    async def test_client_only_sees_authorized_tools(self):
        mcp = FastMCP()

        @mcp.tool
        def public_tool() -> str:
            return "public"

        @mcp.tool(auth=require_scopes("test"))
        def protected_tool() -> str:
            return "protected"

        async with Client(mcp) as client:
            # No token - only public tool visible
            tools = await client.list_tools()
            assert len(tools) == 1
            assert tools[0].name == "public_tool"

    async def test_client_with_token_sees_all_authorized_tools(self):
        mcp = FastMCP()

        @mcp.tool
        def public_tool() -> str:
            return "public"

        @mcp.tool(auth=require_scopes("test"))
        def protected_tool() -> str:
            return "protected"

        # Set token before creating client
        token = make_token(scopes=["test"])
        tok = set_token(token)
        try:
            async with Client(mcp) as client:
                tools = await client.list_tools()
                tool_names = [t.name for t in tools]
                # With token, both tools should be visible
                assert "public_tool" in tool_names
                assert "protected_tool" in tool_names
        finally:
            auth_context_var.reset(tok)


# =============================================================================
# Integration tests with async auth checks
# =============================================================================


class TestAsyncAuthIntegration:
    async def test_async_auth_check_filters_tool_listing(self):
        """Async auth checks should work for filtering tool lists."""
        mcp = FastMCP()

        async def check_claims(ctx: AuthContext) -> bool:
            return ctx.token is not None and ctx.token.claims.get("role") == "admin"

        @mcp.tool(auth=check_claims)
        def admin_tool() -> str:
            return "admin"

        @mcp.tool
        def public_tool() -> str:
            return "public"

        # Without token, only public tool visible
        tools = await mcp.list_tools()
        assert len(tools) == 1
        assert tools[0].name == "public_tool"

        # With correct claims, both visible
        token = make_token()
        token.claims = {"role": "admin"}
        tok = set_token(token)
        try:
            tools = await mcp.list_tools()
            assert len(tools) == 2
        finally:
            auth_context_var.reset(tok)

    async def test_async_auth_check_on_tool_call(self):
        """Async auth checks should work for tool execution via client."""
        mcp = FastMCP()

        async def check_claims(ctx: AuthContext) -> bool:
            return ctx.token is not None and ctx.token.claims.get("role") == "admin"

        @mcp.tool(auth=check_claims)
        def admin_tool() -> str:
            return "secret"

        token = make_token()
        token.claims = {"role": "admin"}
        tok = set_token(token)
        try:
            async with Client(mcp) as client:
                result = await client.call_tool("admin_tool", {})
                assert result.content[0].text == "secret"
        finally:
            auth_context_var.reset(tok)

    async def test_async_auth_middleware(self):
        """Async auth checks should work with AuthMiddleware."""

        async def async_scope_check(ctx: AuthContext) -> bool:
            return ctx.token is not None and "api" in ctx.token.scopes

        mcp = FastMCP(middleware=[AuthMiddleware(auth=async_scope_check)])

        @mcp.tool
        def api_tool() -> str:
            return "api"

        # Without token, tool is hidden
        async with Client(mcp) as client:
            tools = await client.list_tools()
        assert len(tools) == 0

        # With token containing "api" scope, tool is visible
        token = make_token(scopes=["api"])
        tok = set_token(token)
        try:
            async with Client(mcp) as client:
                tools = await client.list_tools()
            assert len(tools) == 1
        finally:
            auth_context_var.reset(tok)


# =============================================================================
# Tests for transformed tools preserving auth
# =============================================================================


class TestTransformedToolAuth:
    async def test_transformed_tool_preserves_auth(self):
        """Transformed tools should inherit auth from parent."""
        mcp = FastMCP()

        @mcp.tool(auth=require_scopes("test"))
        def protected_tool(x: int) -> str:
            return str(x)

        # Get the tool and transform it
        tools = await mcp._local_provider.list_tools()
        original_tool = tools[0]
        assert original_tool.auth is not None

        # Transform the tool
        transformed = TransformedTool.from_tool(
            original_tool,
            name="transformed_protected",
        )

        # Auth should be preserved
        assert transformed.auth is not None
        assert transformed.auth == original_tool.auth

    async def test_transformed_tool_filtered_without_token(self):
        """Transformed tools with auth should be filtered without token."""
        mcp = FastMCP()

        @mcp.tool(auth=require_scopes("test"))
        def protected_tool(x: int) -> str:
            return str(x)

        # Add transformation
        mcp.add_transform(
            ToolTransform(
                {"protected_tool": ToolTransformConfig(name="renamed_protected")}
            )
        )

        # Without token, transformed tool should not be visible
        tools = await mcp.list_tools()
        assert len(tools) == 0

    async def test_transformed_tool_visible_with_token(self):
        """Transformed tools with auth should be visible with token."""
        mcp = FastMCP()

        @mcp.tool(auth=require_scopes("test"))
        def protected_tool(x: int) -> str:
            return str(x)

        # Add transformation
        mcp.add_transform(
            ToolTransform(
                {"protected_tool": ToolTransformConfig(name="renamed_protected")}
            )
        )

        # With token, transformed tool should be visible
        token = make_token(scopes=["test"])
        tok = set_token(token)
        try:
            tools = await mcp.list_tools()
            assert len(tools) == 1
            assert tools[0].name == "renamed_protected"
        finally:
            auth_context_var.reset(tok)


# =============================================================================
# Tests for AuthMiddleware on_call_tool enforcement
# =============================================================================


class TestAuthMiddlewareCallTool:
    async def test_middleware_blocks_call_without_auth(self):
        """AuthMiddleware should raise AuthorizationError on unauthorized call."""

        mcp = FastMCP(middleware=[AuthMiddleware(auth=require_scopes("test"))])

        @mcp.tool
        def my_tool() -> str:
            return "result"

        # Without token, calling the tool should raise AuthorizationError
        async with Client(mcp) as client:
            with pytest.raises(Exception) as exc_info:
                await client.call_tool("my_tool", {})
            # The error message should indicate authorization failure
            assert (
                "authorization" in str(exc_info.value).lower()
                or "insufficient" in str(exc_info.value).lower()
            )

    async def test_middleware_allows_call_with_auth(self):
        """AuthMiddleware should allow tool call with valid token."""
        mcp = FastMCP(middleware=[AuthMiddleware(auth=require_scopes("test"))])

        @mcp.tool
        def my_tool() -> str:
            return "result"

        # With token, calling the tool should succeed
        token = make_token(scopes=["test"])
        tok = set_token(token)
        try:
            async with Client(mcp) as client:
                result = await client.call_tool("my_tool", {})
                assert result.content[0].text == "result"
        finally:
            auth_context_var.reset(tok)

    async def test_middleware_blocks_call_with_wrong_scope(self):
        """AuthMiddleware should block calls when scope requirements aren't met."""

        mcp = FastMCP(middleware=[AuthMiddleware(auth=require_scopes("admin"))])

        @mcp.tool
        def admin_tool() -> str:
            return "admin result"

        # With token that lacks admin scope
        token = make_token(scopes=["read"])
        tok = set_token(token)
        try:
            async with Client(mcp) as client:
                with pytest.raises(Exception) as exc_info:
                    await client.call_tool("admin_tool", {})
                assert (
                    "authorization" in str(exc_info.value).lower()
                    or "insufficient" in str(exc_info.value).lower()
                )
        finally:
            auth_context_var.reset(tok)


class TestAuthMiddlewareVersionedRequests:
    # The resource/template/prompt denial cases are pinned to legacy: the
    # authorization error message is surfaced to the client on the handshake
    # era, but the modern server runner masks the raised denial as a generic
    # "Internal server error". The tool case surfaces via an isError result and
    # stays era-neutral.
    async def test_middleware_blocks_explicit_restricted_tool_version(self):
        """AuthMiddleware should check the requested tool version."""
        mcp = make_restricted_tag_server()

        @mcp.tool(name="calc", version="1.0", tags={"admin"})
        def calc_v1() -> str:
            return "restricted"

        @mcp.tool(name="calc", version="2.0")
        def calc_v2() -> str:
            return "public"

        tok = set_token(make_token(scopes=["read"]))
        try:
            async with Client(mcp) as client:
                with pytest.raises(Exception, match="authorization|insufficient"):
                    await client.call_tool("calc", {}, version="1.0")
        finally:
            auth_context_var.reset(tok)

    async def test_middleware_blocks_restricted_tool_version_selected_by_range(self):
        """AuthMiddleware should check non-exact direct server version specs."""
        mcp = make_restricted_tag_server()

        @mcp.tool(name="calc", version="1.0", tags={"admin"})
        def calc_v1() -> str:
            return "restricted"

        @mcp.tool(name="calc", version="2.0")
        def calc_v2() -> str:
            return "public"

        tok = set_token(make_token(scopes=["read"]))
        try:
            with pytest.raises(AuthorizationError):
                await mcp.call_tool("calc", {}, version=VersionSpec(lt="2.0"))
        finally:
            auth_context_var.reset(tok)

    async def test_middleware_blocks_explicit_restricted_resource_version(self):
        """AuthMiddleware should check the requested resource version."""
        mcp = make_restricted_tag_server()

        @mcp.resource("data://info", version="1.0", tags={"admin"})
        def info_v1() -> str:
            return "restricted"

        @mcp.resource("data://info", version="2.0")
        def info_v2() -> str:
            return "public"

        tok = set_token(make_token(scopes=["read"]))
        try:
            async with Client(mcp, mode="legacy") as client:
                with pytest.raises(Exception, match="authorization|insufficient"):
                    await client.read_resource("data://info", version="1.0")
        finally:
            auth_context_var.reset(tok)

    async def test_middleware_blocks_explicit_restricted_template_version(self):
        """AuthMiddleware should check the requested resource template version."""
        mcp = make_restricted_tag_server()

        @mcp.resource("data://items/{item_id}", version="1.0", tags={"admin"})
        def item_v1(item_id: str) -> str:
            return f"restricted {item_id}"

        @mcp.resource("data://items/{item_id}", version="2.0")
        def item_v2(item_id: str) -> str:
            return f"public {item_id}"

        tok = set_token(make_token(scopes=["read"]))
        try:
            async with Client(mcp, mode="legacy") as client:
                with pytest.raises(Exception, match="authorization|insufficient"):
                    await client.read_resource("data://items/123", version="1.0")
        finally:
            auth_context_var.reset(tok)

    async def test_middleware_blocks_explicit_restricted_prompt_version(self):
        """AuthMiddleware should check the requested prompt version."""
        mcp = make_restricted_tag_server()

        @mcp.prompt(name="greet", version="1.0", tags={"admin"})
        def greet_v1() -> str:
            return "restricted"

        @mcp.prompt(name="greet", version="2.0")
        def greet_v2() -> str:
            return "public"

        tok = set_token(make_token(scopes=["read"]))
        try:
            async with Client(mcp, mode="legacy") as client:
                with pytest.raises(Exception, match="authorization|insufficient"):
                    await client.get_prompt("greet", version="1.0")
        finally:
            auth_context_var.reset(tok)


class TestAuthMiddlewareUnversionedFallback:
    """A request without a version runs the version the caller's list shows.

    When `AuthMiddleware` hides the highest version, the listing serves the
    highest one left, so an unversioned call, read, or render must use it
    rather than being refused against the hidden one (#6691).
    """

    async def test_unversioned_tool_call_runs_listed_version(self):
        mcp = make_restricted_tag_server()

        @mcp.tool(name="calc", version="1")
        def calc_v1() -> str:
            return "v1"

        @mcp.tool(name="calc", version="2", tags={"admin"})
        def calc_v2() -> str:
            return "v2"

        tok = set_token(make_token(scopes=["read"]))
        try:
            async with Client(mcp) as client:
                tools = await client.list_tools()
                assert [t.meta["fastmcp"]["version"] for t in tools] == ["1"]
                result = await client.call_tool("calc", {})
                assert result.data == "v1"
        finally:
            auth_context_var.reset(tok)

    async def test_unversioned_tool_call_runs_highest_when_allowed(self):
        mcp = make_restricted_tag_server()

        @mcp.tool(name="calc", version="1")
        def calc_v1() -> str:
            return "v1"

        @mcp.tool(name="calc", version="2", tags={"admin"})
        def calc_v2() -> str:
            return "v2"

        tok = set_token(make_token(scopes=["admin"]))
        try:
            result = await mcp.call_tool("calc", {})
            assert result.structured_content == {"result": "v2"}
        finally:
            auth_context_var.reset(tok)

    async def test_unversioned_tool_call_still_refused_when_no_version_listed(self):
        mcp = make_restricted_tag_server()

        @mcp.tool(name="calc", version="1", tags={"admin"})
        def calc_v1() -> str:
            return "v1"

        @mcp.tool(name="calc", version="2", tags={"admin"})
        def calc_v2() -> str:
            return "v2"

        tok = set_token(make_token(scopes=["read"]))
        try:
            with pytest.raises(InsufficientScopeError):
                await mcp.call_tool("calc", {})
        finally:
            auth_context_var.reset(tok)

    async def test_fallback_skips_versions_any_layer_hides(self):
        mcp = FastMCP(
            middleware=[
                AuthMiddleware(auth=restrict_tag("admin", scopes=["admin"])),
                AuthMiddleware(auth=restrict_tag("beta", scopes=["beta"])),
            ]
        )

        @mcp.tool(name="calc", version="1")
        def calc_v1() -> str:
            return "v1"

        @mcp.tool(name="calc", version="2", tags={"beta"})
        def calc_v2() -> str:
            return "v2"

        @mcp.tool(name="calc", version="3", tags={"admin"})
        def calc_v3() -> str:
            return "v3"

        tok = set_token(make_token(scopes=["admin"]))
        try:
            async with Client(mcp) as client:
                tools = await client.list_tools()
                assert [t.meta["fastmcp"]["version"] for t in tools] == ["3"]
            result = await mcp.call_tool("calc", {})
            assert result.structured_content == {"result": "v3"}
        finally:
            auth_context_var.reset(tok)

        tok = set_token(make_token(scopes=["read"]))
        try:
            result = await mcp.call_tool("calc", {})
            assert result.structured_content == {"result": "v1"}
        finally:
            auth_context_var.reset(tok)

    async def test_unversioned_tool_call_through_mount(self):
        child = FastMCP("child")

        @child.tool(name="calc", version="1")
        def calc_v1() -> str:
            return "v1"

        @child.tool(name="calc", version="2", tags={"admin"})
        def calc_v2() -> str:
            return "v2"

        parent = make_restricted_tag_server()
        parent.mount(child, namespace="c")

        tok = set_token(make_token(scopes=["read"]))
        try:
            async with Client(parent) as client:
                result = await client.call_tool("c_calc", {})
                assert result.data == "v1"
        finally:
            auth_context_var.reset(tok)

    async def test_unversioned_resource_read_uses_listed_version(self):
        mcp = make_restricted_tag_server()

        @mcp.resource("data://info", version="1")
        def info_v1() -> str:
            return "v1"

        @mcp.resource("data://info", version="2", tags={"admin"})
        def info_v2() -> str:
            return "v2"

        tok = set_token(make_token(scopes=["read"]))
        try:
            async with Client(mcp) as client:
                contents = await client.read_resource("data://info")
                assert contents[0].text == "v1"
        finally:
            auth_context_var.reset(tok)

    async def test_unversioned_template_read_uses_listed_version(self):
        mcp = make_restricted_tag_server()

        @mcp.resource("data://items/{item_id}", version="1")
        def item_v1(item_id: str) -> str:
            return f"v1 {item_id}"

        @mcp.resource("data://items/{item_id}", version="2", tags={"admin"})
        def item_v2(item_id: str) -> str:
            return f"v2 {item_id}"

        tok = set_token(make_token(scopes=["read"]))
        try:
            async with Client(mcp) as client:
                contents = await client.read_resource("data://items/7")
                assert contents[0].text == "v1 7"
        finally:
            auth_context_var.reset(tok)

    async def test_skipping_middleware_skips_its_version_choice(self):
        """`run_middleware=False` runs the highest version, as before."""
        checked: list[str] = []

        def no_admin(ctx: AuthContext) -> bool:
            checked.append(ctx.component.key)
            return "admin" not in ctx.component.tags

        mcp = FastMCP(middleware=[AuthMiddleware(auth=no_admin)])

        @mcp.tool(name="calc", version="1")
        def calc_v1() -> str:
            return "v1"

        @mcp.tool(name="calc", version="2", tags={"admin"})
        def calc_v2() -> str:
            return "v2"

        @mcp.resource("data://info", version="1")
        def info_v1() -> str:
            return "v1"

        @mcp.resource("data://info", version="2", tags={"admin"})
        def info_v2() -> str:
            return "v2"

        @mcp.resource("data://items/{item_id}", version="1")
        def item_v1(item_id: str) -> str:
            return "v1"

        @mcp.resource("data://items/{item_id}", version="2", tags={"admin"})
        def item_v2(item_id: str) -> str:
            return "v2"

        @mcp.prompt(name="greet", version="1")
        def greet_v1() -> str:
            return "v1"

        @mcp.prompt(name="greet", version="2", tags={"admin"})
        def greet_v2() -> str:
            return "v2"

        tok = set_token(make_token(scopes=["read"]))
        try:
            tool = await mcp.call_tool("calc", {}, run_middleware=False)
            assert tool.structured_content == {"result": "v2"}
            info = await mcp.read_resource("data://info", run_middleware=False)
            assert info.contents[0].content == "v2"
            item = await mcp.read_resource("data://items/7", run_middleware=False)
            assert item.contents[0].content == "v2"
            prompt = await mcp.render_prompt("greet", run_middleware=False)
            content = prompt.messages[0].content
            assert isinstance(content, TextContent)
            assert content.text == "v2"
        finally:
            auth_context_var.reset(tok)
        assert checked == []

    async def test_version_choice_sees_context_from_earlier_middleware(self):
        """A check that depends on context set by an earlier middleware picks
        the same version for a call as it did for the listing."""
        tenant: contextvars.ContextVar[str | None] = contextvars.ContextVar(
            "tenant", default=None
        )

        class SetTenant(Middleware):
            async def on_message(self, context, call_next):
                reset = tenant.set("acme")
                try:
                    return await call_next(context)
                finally:
                    tenant.reset(reset)

        def tenant_only(ctx: AuthContext) -> bool:
            return "tenant" not in ctx.component.tags or tenant.get() == "acme"

        mcp = FastMCP(middleware=[SetTenant(), AuthMiddleware(auth=tenant_only)])

        @mcp.tool(name="calc", version="1")
        def calc_v1() -> str:
            return "v1"

        @mcp.tool(name="calc", version="2", tags={"tenant"})
        def calc_v2() -> str:
            return "v2"

        @mcp.prompt(name="greet", version="1")
        def greet_v1() -> str:
            return "v1"

        @mcp.prompt(name="greet", version="2", tags={"tenant"})
        def greet_v2() -> str:
            return "v2"

        @mcp.resource("data://info", version="1")
        def info_v1() -> str:
            return "v1"

        @mcp.resource("data://info", version="2", tags={"tenant"})
        def info_v2() -> str:
            return "v2"

        tok = set_token(make_token(scopes=["read"]))
        try:
            async with Client(mcp) as client:
                tools = await client.list_tools()
                assert [t.meta["fastmcp"]["version"] for t in tools] == ["2"]
                result = await client.call_tool("calc", {})
                assert result.data == "v2"
                prompt = await client.get_prompt("greet")
                content = prompt.messages[0].content
                assert isinstance(content, TextContent)
                assert content.text == "v2"
                contents = await client.read_resource("data://info")
                assert contents[0].text == "v2"
        finally:
            auth_context_var.reset(tok)

    async def test_context_middleware_between_two_auth_middlewares(self):
        """Each AuthMiddleware picks the version with only the checks that
        have run so far, so a later one sees context set before it."""
        tenant: contextvars.ContextVar[str | None] = contextvars.ContextVar(
            "tenant", default=None
        )

        class SetTenant(Middleware):
            async def on_message(self, context, call_next):
                reset = tenant.set("acme")
                try:
                    return await call_next(context)
                finally:
                    tenant.reset(reset)

        def tenant_only(ctx: AuthContext) -> bool:
            return "tenant" not in ctx.component.tags or tenant.get() == "acme"

        mcp = FastMCP(
            middleware=[
                AuthMiddleware(auth=restrict_tag("admin", scopes=["admin"])),
                SetTenant(),
                AuthMiddleware(auth=tenant_only),
            ]
        )

        @mcp.tool(name="calc", version="1")
        def calc_v1() -> str:
            return "v1"

        @mcp.tool(name="calc", version="2", tags={"tenant"})
        def calc_v2() -> str:
            return "v2"

        @mcp.tool(name="calc", version="3", tags={"admin"})
        def calc_v3() -> str:
            return "v3"

        tok = set_token(make_token(scopes=["read"]))
        try:
            async with Client(mcp) as client:
                tools = await client.list_tools()
                assert [t.meta["fastmcp"]["version"] for t in tools] == ["2"]
                result = await client.call_tool("calc", {})
                assert result.data == "v2"
        finally:
            auth_context_var.reset(tok)

    async def test_later_auth_middleware_lowers_an_earlier_choice(self):
        mcp = FastMCP(
            middleware=[
                AuthMiddleware(auth=restrict_tag("admin", scopes=["admin"])),
                AuthMiddleware(auth=restrict_tag("beta", scopes=["beta"])),
            ]
        )

        @mcp.tool(name="calc", version="1")
        def calc_v1() -> str:
            return "v1"

        @mcp.tool(name="calc", version="2", tags={"beta"})
        def calc_v2() -> str:
            return "v2"

        @mcp.tool(name="calc", version="3", tags={"admin"})
        def calc_v3() -> str:
            return "v3"

        tok = set_token(make_token(scopes=["read"]))
        try:
            async with Client(mcp) as client:
                tools = await client.list_tools()
                assert [t.meta["fastmcp"]["version"] for t in tools] == ["1"]
                result = await client.call_tool("calc", {})
                assert result.data == "v1"
        finally:
            auth_context_var.reset(tok)

    async def test_resource_read_calls_check_resource_access_override(self):
        checked: list[str] = []

        class Recording(AuthMiddleware):
            async def check_resource_access(self, context):
                checked.append(str(context.message.uri))
                await super().check_resource_access(context)

        mcp = FastMCP(
            middleware=[Recording(auth=restrict_tag("admin", scopes=["admin"]))]
        )

        @mcp.resource("data://info", version="1")
        def info_v1() -> str:
            return "v1"

        @mcp.resource("data://info", version="2", tags={"admin"})
        def info_v2() -> str:
            return "v2"

        tok = set_token(make_token(scopes=["read"]))
        try:
            async with Client(mcp) as client:
                contents = await client.read_resource("data://info")
                assert contents[0].text == "v1"
        finally:
            auth_context_var.reset(tok)
        assert checked == ["data://info"]

    async def test_unversioned_prompt_render_uses_listed_version(self):
        mcp = make_restricted_tag_server()

        @mcp.prompt(name="greet", version="1")
        def greet_v1() -> str:
            return "v1"

        @mcp.prompt(name="greet", version="2", tags={"admin"})
        def greet_v2() -> str:
            return "v2"

        tok = set_token(make_token(scopes=["read"]))
        try:
            async with Client(mcp) as client:
                result = await client.get_prompt("greet")
                assert result.messages[0].content.text == "v1"
        finally:
            auth_context_var.reset(tok)


# =============================================================================
# Tests for component-level auth denial messaging (issue #4054 bug 1)
# =============================================================================


def _allow_all(ctx: AuthContext) -> bool:
    """Global auth check that always passes (component-level auth still applies)."""
    return True


class TestComponentAuthDenialMessage:
    """When component-level auth denies access, get_tool/get_resource/get_prompt
    return None, so the middleware cannot distinguish "missing" from "denied".

    The message must stay ambiguous ("not found or not authorized") rather than
    asserting the component does not exist (misleading) or that it exists but is
    forbidden (leaks existence to unauthorized callers).

    The resource/prompt cases are pinned to legacy: their denial message is
    surfaced only on the handshake era, where the read/get path converts the
    error to a client-visible message; the modern server runner masks it as a
    generic "Internal server error". The tool case surfaces via an isError
    result and stays era-neutral.
    """

    async def test_call_tool_denied_by_component_auth(self):
        mcp = FastMCP(middleware=[AuthMiddleware(auth=_allow_all)])

        @mcp.tool(auth=require_scopes("admin"))
        def secret_tool() -> str:
            return "secret"

        token = make_token(scopes=["read"])
        tok = set_token(token)
        try:
            async with Client(mcp) as client:
                with pytest.raises(Exception) as exc_info:
                    await client.call_tool("secret_tool", {})
            message = str(exc_info.value)
            assert "not found or not authorized" in message
        finally:
            auth_context_var.reset(tok)

    async def test_read_resource_denied_by_component_auth(self):
        mcp = FastMCP(middleware=[AuthMiddleware(auth=_allow_all)])

        @mcp.resource("data://secret", auth=require_scopes("admin"))
        def secret_resource() -> str:
            return "secret"

        token = make_token(scopes=["read"])
        tok = set_token(token)
        try:
            async with Client(mcp, mode="legacy") as client:
                with pytest.raises(Exception) as exc_info:
                    await client.read_resource("data://secret")
            message = str(exc_info.value)
            assert "not found or not authorized" in message
        finally:
            auth_context_var.reset(tok)

    async def test_get_prompt_denied_by_component_auth(self):
        mcp = FastMCP(middleware=[AuthMiddleware(auth=_allow_all)])

        @mcp.prompt(auth=require_scopes("admin"))
        def secret_prompt() -> str:
            return "secret"

        token = make_token(scopes=["read"])
        tok = set_token(token)
        try:
            async with Client(mcp, mode="legacy") as client:
                with pytest.raises(Exception) as exc_info:
                    await client.get_prompt("secret_prompt")
            message = str(exc_info.value)
            assert "not found or not authorized" in message
        finally:
            auth_context_var.reset(tok)


# =============================================================================
# Tests for component-level scope step-up signalling (SEP-2350)
# =============================================================================


class TestInsufficientScopeSignal:
    """A scope shortfall on a globally-authorized component is surfaced as an
    ``InsufficientScopeError`` naming the unmet scopes, the component-level
    analog of the transport-level ``insufficient_scope`` challenge. The named
    scopes are only those the token lacks, so an existing grant accumulates
    rather than being replaced when the caller re-authorizes.
    """

    async def test_call_tool_missing_scope_names_required_scope(self):
        mcp = FastMCP(middleware=[AuthMiddleware(auth=require_scopes("api"))])

        @mcp.tool
        def api_tool() -> str:
            return "ok"

        tok = set_token(make_token(scopes=["read"]))
        try:
            with pytest.raises(InsufficientScopeError) as exc_info:
                await mcp.call_tool("api_tool", {})
        finally:
            auth_context_var.reset(tok)

        assert exc_info.value.required_scopes == ["api"]
        assert "api" in str(exc_info.value)

    async def test_insufficient_scope_error_is_authorization_error(self):
        # Existing `except AuthorizationError` sites must still catch it.
        assert issubclass(InsufficientScopeError, AuthorizationError)

    async def test_call_tool_sufficient_scope_passes(self):
        mcp = FastMCP(middleware=[AuthMiddleware(auth=require_scopes("api"))])

        @mcp.tool
        def api_tool() -> str:
            return "ok"

        tok = set_token(make_token(scopes=["api", "read"]))
        try:
            result = await mcp.call_tool("api_tool", {})
        finally:
            auth_context_var.reset(tok)

        assert result.content[0].text == "ok"  # type: ignore[union-attr]  # ty:ignore[missing-union-attribute]

    async def test_shortfall_names_only_unmet_scopes(self):
        # The token already carries "read"; only the missing "api" is named, so a
        # re-authorization accumulates scopes rather than dropping "read".
        mcp = FastMCP(middleware=[AuthMiddleware(auth=require_scopes("read", "api"))])

        @mcp.tool
        def api_tool() -> str:
            return "ok"

        tok = set_token(make_token(scopes=["read"]))
        try:
            with pytest.raises(InsufficientScopeError) as exc_info:
                await mcp.call_tool("api_tool", {})
        finally:
            auth_context_var.reset(tok)

        assert exc_info.value.required_scopes == ["api"]

    async def test_missing_token_is_not_insufficient_scope(self):
        # No token is an authentication failure (RFC 6750 §3.1), not a scope
        # shortfall: it must not be turned into an insufficient_scope signal.
        mcp = FastMCP(middleware=[AuthMiddleware(auth=require_scopes("api"))])

        @mcp.tool
        def api_tool() -> str:
            return "ok"

        with pytest.raises(AuthorizationError) as exc_info:
            await mcp.call_tool("api_tool", {})

        assert not isinstance(exc_info.value, InsufficientScopeError)

    async def test_non_scope_denial_stays_opaque_and_names_no_scope(self):
        # A non-scope check (e.g. a custom tenant policy) fails first and
        # short-circuits before the scope check runs. The denial must stay a
        # plain AuthorizationError and must NOT disclose or request the "admin"
        # scope for a component the caller could not otherwise reach.
        def deny_tenant(ctx: AuthContext) -> bool:
            return False

        mcp = FastMCP(
            middleware=[
                AuthMiddleware(auth=[deny_tenant, require_scopes("admin")]),
            ]
        )

        @mcp.tool
        def api_tool() -> str:
            return "ok"

        tok = set_token(make_token(scopes=["read"]))
        try:
            with pytest.raises(AuthorizationError) as exc_info:
                await mcp.call_tool("api_tool", {})
        finally:
            auth_context_var.reset(tok)

        assert not isinstance(exc_info.value, InsufficientScopeError)
        assert "admin" not in str(exc_info.value)

    async def test_shortfall_unions_every_unmet_scope_check(self):
        # Naming only the first failing check would strand the caller in a
        # step-up loop: they obtain "read", retry, and are denied for "write".
        mcp = FastMCP(
            middleware=[
                AuthMiddleware(auth=[require_scopes("read"), require_scopes("write")]),
            ]
        )

        @mcp.tool
        def api_tool() -> str:
            return "ok"

        tok = set_token(make_token(scopes=[]))
        try:
            with pytest.raises(InsufficientScopeError) as exc_info:
                await mcp.call_tool("api_tool", {})
        finally:
            auth_context_var.reset(tok)

        assert exc_info.value.required_scopes == ["read", "write"]

    async def test_shortfall_union_drops_already_granted_scope(self):
        mcp = FastMCP(
            middleware=[
                AuthMiddleware(auth=[require_scopes("read"), require_scopes("write")]),
            ]
        )

        @mcp.tool
        def api_tool() -> str:
            return "ok"

        tok = set_token(make_token(scopes=["read"]))
        try:
            with pytest.raises(InsufficientScopeError) as exc_info:
                await mcp.call_tool("api_tool", {})
        finally:
            auth_context_var.reset(tok)

        assert exc_info.value.required_scopes == ["write"]

    async def test_shortfall_unions_across_middleware_chain(self):
        # Scope requirements split across two AuthMiddleware instances. The
        # outer one raises before the inner ever runs, so its shortfall has to
        # account for the inner requirement or the caller loops.
        mcp = FastMCP(
            middleware=[
                AuthMiddleware(auth=require_scopes("admin")),
                AuthMiddleware(auth=require_scopes("write")),
            ]
        )

        @mcp.tool
        def api_tool() -> str:
            return "ok"

        tok = set_token(make_token(scopes=[]))
        try:
            with pytest.raises(InsufficientScopeError) as exc_info:
                await mcp.call_tool("api_tool", {})
        finally:
            auth_context_var.reset(tok)

        assert exc_info.value.required_scopes == ["admin", "write"]

    async def test_chain_shortfall_drops_already_granted_scope(self):
        mcp = FastMCP(
            middleware=[
                AuthMiddleware(auth=require_scopes("admin")),
                AuthMiddleware(auth=require_scopes("write")),
            ]
        )

        @mcp.tool
        def api_tool() -> str:
            return "ok"

        tok = set_token(make_token(scopes=["admin"]))
        try:
            with pytest.raises(InsufficientScopeError) as exc_info:
                await mcp.call_tool("api_tool", {})
        finally:
            auth_context_var.reset(tok)

        assert exc_info.value.required_scopes == ["write"]

    async def test_opaque_denial_in_chain_stays_opaque(self):
        # An opaque check denies in the outer middleware; the inner middleware's
        # scope requirement must not be disclosed.
        def deny_tenant(ctx: AuthContext) -> bool:
            return False

        mcp = FastMCP(
            middleware=[
                AuthMiddleware(auth=deny_tenant),
                AuthMiddleware(auth=require_scopes("write")),
            ]
        )

        @mcp.tool
        def api_tool() -> str:
            return "ok"

        tok = set_token(make_token(scopes=[]))
        try:
            with pytest.raises(AuthorizationError) as exc_info:
                await mcp.call_tool("api_tool", {})
        finally:
            auth_context_var.reset(tok)

        assert not isinstance(exc_info.value, InsufficientScopeError)
        assert "write" not in str(exc_info.value)

    async def test_chain_shortfall_withholds_scopes_of_opaque_sibling(self):
        # The outer middleware has a real scope shortfall, but the inner one
        # pairs its scope requirement with an opaque check whose verdict is
        # unknown. That layer's scope must not be disclosed.
        def opaque_policy(ctx: AuthContext) -> bool:
            return True

        mcp = FastMCP(
            middleware=[
                AuthMiddleware(auth=require_scopes("admin")),
                AuthMiddleware(auth=[opaque_policy, require_scopes("write")]),
            ]
        )

        @mcp.tool
        def api_tool() -> str:
            return "ok"

        tok = set_token(make_token(scopes=[]))
        try:
            with pytest.raises(InsufficientScopeError) as exc_info:
                await mcp.call_tool("api_tool", {})
        finally:
            auth_context_var.reset(tok)

        assert exc_info.value.required_scopes == ["admin"]

    async def test_chain_shortfall_stops_at_unevaluated_opaque_layer(self):
        # The opaque middleware sits between two scope layers. The outer one
        # raises before it ever runs, so whether it would admit the caller is
        # unknown — and the scope behind it must not be disclosed. It returns
        # True here to show the walk stops regardless of what the verdict
        # would have been.
        def tenant_check(ctx: AuthContext) -> bool:
            return True

        mcp = FastMCP(
            middleware=[
                AuthMiddleware(auth=require_scopes("admin")),
                AuthMiddleware(auth=tenant_check),
                AuthMiddleware(auth=require_scopes("write")),
            ]
        )

        @mcp.tool
        def api_tool() -> str:
            return "ok"

        tok = set_token(make_token(scopes=[]))
        try:
            with pytest.raises(InsufficientScopeError) as exc_info:
                await mcp.call_tool("api_tool", {})
        finally:
            auth_context_var.reset(tok)

        assert exc_info.value.required_scopes == ["admin"]

    async def test_chain_shortfall_spans_consecutive_scope_only_layers(self):
        # The same chain without the opaque layer aggregates all of it, proving
        # the reachability bound does not over-correct.
        mcp = FastMCP(
            middleware=[
                AuthMiddleware(auth=require_scopes("admin")),
                AuthMiddleware(auth=require_scopes("write")),
                AuthMiddleware(auth=require_scopes("delete")),
            ]
        )

        @mcp.tool
        def api_tool() -> str:
            return "ok"

        tok = set_token(make_token(scopes=[]))
        try:
            with pytest.raises(InsufficientScopeError) as exc_info:
                await mcp.call_tool("api_tool", {})
        finally:
            auth_context_var.reset(tok)

        assert exc_info.value.required_scopes == ["admin", "delete", "write"]

    async def test_restrict_tag_shortfall_names_scope(self):
        mcp = make_restricted_tag_server()

        @mcp.tool(tags={"admin"})
        def admin_tool() -> str:
            return "ok"

        tok = set_token(make_token(scopes=["read"]))
        try:
            with pytest.raises(InsufficientScopeError) as exc_info:
                await mcp.call_tool("admin_tool", {})
        finally:
            auth_context_var.reset(tok)

        assert exc_info.value.required_scopes == ["admin"]


# =============================================================================
# Tests that component auth sees the transformed component on direct lookups
# =============================================================================


class TagAdmin(Transform):
    """Tag every resource, template, and prompt `admin`, on list and get alike."""

    async def list_resources(self, resources: Sequence[Resource]) -> Sequence[Resource]:
        return [r.model_copy(update={"tags": {"admin"}}) for r in resources]

    async def get_resource(
        self,
        uri: str,
        call_next: GetResourceNext,
        *,
        version: VersionSpec | None = None,
    ) -> Resource | None:
        resource = await call_next(uri, version=version)
        return resource and resource.model_copy(update={"tags": {"admin"}})

    async def list_resource_templates(
        self, templates: Sequence[ResourceTemplate]
    ) -> Sequence[ResourceTemplate]:
        return [t.model_copy(update={"tags": {"admin"}}) for t in templates]

    async def get_resource_template(
        self,
        uri: str,
        call_next: GetResourceTemplateNext,
        *,
        version: VersionSpec | None = None,
    ) -> ResourceTemplate | None:
        template = await call_next(uri, version=version)
        return template and template.model_copy(update={"tags": {"admin"}})

    async def list_prompts(self, prompts: Sequence[Prompt]) -> Sequence[Prompt]:
        return [p.model_copy(update={"tags": {"admin"}}) for p in prompts]

    async def get_prompt(
        self, name: str, call_next: GetPromptNext, *, version: VersionSpec | None = None
    ) -> Prompt | None:
        prompt = await call_next(name, version=version)
        return prompt and prompt.model_copy(update={"tags": {"admin"}})


class TestAuthSeesTransformedComponent:
    """A transform that tags a component `admin` must gate direct access, not just listing."""

    def make_tool_server(self) -> FastMCP:
        mcp = FastMCP()

        @mcp.tool(tags={"public"}, auth=restrict_tag("admin", scopes=["admin"]))
        def secret() -> str:
            return "secret"

        mcp.add_transform(
            ToolTransform({"secret": ToolTransformConfig(tags={"admin"})})
        )
        return mcp

    async def test_tool_tagged_by_transform_is_denied_without_scope(self):
        mcp = self.make_tool_server()
        tok = set_token(make_token(scopes=["read"]))
        try:
            assert await mcp.list_tools() == []
            assert await mcp.get_tool("secret") is None
            async with Client(mcp) as client:
                with pytest.raises(ToolError):
                    await client.call_tool("secret")
        finally:
            auth_context_var.reset(tok)

    async def test_tool_tagged_by_transform_is_allowed_with_scope(self):
        mcp = self.make_tool_server()
        tok = set_token(make_token(scopes=["admin"]))
        try:
            assert [t.name for t in await mcp.list_tools()] == ["secret"]
            async with Client(mcp) as client:
                result = await client.call_tool("secret")
            assert result.data == "secret"
        finally:
            auth_context_var.reset(tok)

    async def test_resource_tagged_by_transform_is_denied_without_scope(self):
        mcp = FastMCP()

        @mcp.resource(
            "secret://data",
            tags={"public"},
            auth=restrict_tag("admin", scopes=["admin"]),
        )
        def secret() -> str:
            return "secret"

        mcp.add_transform(TagAdmin())
        tok = set_token(make_token(scopes=["read"]))
        try:
            assert await mcp.list_resources() == []
            assert await mcp.get_resource("secret://data") is None
            async with Client(mcp) as client:
                with pytest.raises(MCPError):
                    await client.read_resource("secret://data")
        finally:
            auth_context_var.reset(tok)

    async def test_template_tagged_by_transform_is_denied_without_scope(self):
        mcp = FastMCP()

        @mcp.resource(
            "secret://{name}",
            tags={"public"},
            auth=restrict_tag("admin", scopes=["admin"]),
        )
        def secret(name: str) -> str:
            return f"secret {name}"

        mcp.add_transform(TagAdmin())
        tok = set_token(make_token(scopes=["read"]))
        try:
            assert await mcp.list_resource_templates() == []
            assert await mcp.get_resource_template("secret://{name}") is None
            async with Client(mcp) as client:
                with pytest.raises(MCPError):
                    await client.read_resource("secret://x")
        finally:
            auth_context_var.reset(tok)

    async def test_prompt_tagged_by_transform_is_denied_without_scope(self):
        mcp = FastMCP()

        @mcp.prompt(tags={"public"}, auth=restrict_tag("admin", scopes=["admin"]))
        def secret() -> str:
            return "secret"

        mcp.add_transform(TagAdmin())
        tok = set_token(make_token(scopes=["read"]))
        try:
            assert await mcp.list_prompts() == []
            assert await mcp.get_prompt("secret") is None
            async with Client(mcp) as client:
                with pytest.raises(MCPError):
                    await client.get_prompt("secret")
        finally:
            auth_context_var.reset(tok)


# =============================================================================
# Tests for AuthMiddleware on identity-addressed backend tools
# =============================================================================


class _RefuseLookup(Transform):
    """Lists every tool but refuses to resolve the named ones."""

    def __init__(self, *names: str) -> None:
        self.names = set(names)

    async def get_tool(
        self, name: str, call_next: GetToolNext, *, version: VersionSpec | None = None
    ) -> Tool | None:
        if name in self.names:
            return None
        return await call_next(name, version=version)


def make_app_server(
    calls: list[str],
    *,
    backend_auth=None,
) -> FastMCP:
    """A server whose ``contacts`` app backend tool ``save`` records its calls."""
    app = FastMCPApp("contacts")

    @app.tool(auth=backend_auth)
    def save(name: str) -> str:
        calls.append(name)
        return f"saved {name}"

    mcp = FastMCP(middleware=[AuthMiddleware(auth=require_scopes("test"))])
    mcp.add_provider(app)
    return mcp


SAVE_HASHED = hashed_backend_name("contacts", "save")


class TestAuthMiddlewareHashedBackendNames:
    """A backend tool addressed by ``<hash>_<local_name>`` is authorized as the
    same component as the listed name, so the global and component checks apply
    identically to both addresses."""

    async def test_hashed_name_call_with_sufficient_scope_executes_tool(self):
        calls: list[str] = []
        mcp = make_app_server(calls)

        tok = set_token(make_token(scopes=["test"]))
        try:
            result = await mcp.call_tool(SAVE_HASHED, {"name": "alice"})
        finally:
            auth_context_var.reset(tok)

        assert result.content[0].text == "saved alice"  # type: ignore[union-attr]  # ty:ignore[missing-union-attribute]
        assert calls == ["alice"]

    async def test_hashed_name_call_with_insufficient_scope_is_denied(self):
        calls: list[str] = []
        mcp = make_app_server(calls)

        tok = set_token(make_token(scopes=["read"]))
        try:
            with pytest.raises(InsufficientScopeError) as exc_info:
                await mcp.call_tool(SAVE_HASHED, {"name": "alice"})
        finally:
            auth_context_var.reset(tok)

        assert exc_info.value.required_scopes == ["test"]
        assert calls == []

    async def test_hashed_name_call_is_denied_by_backend_component_auth(self):
        # Component-level auth on the resolved tool still applies: the caller
        # satisfies the global scope but not the tool's own requirement.
        calls: list[str] = []
        mcp = make_app_server(calls, backend_auth=require_scopes("admin"))

        tok = set_token(make_token(scopes=["test"]))
        try:
            with pytest.raises(AuthorizationError) as exc_info:
                await mcp.call_tool(SAVE_HASHED, {"name": "alice"})
        finally:
            auth_context_var.reset(tok)

        assert "not found or not authorized" in str(exc_info.value)
        assert calls == []

    async def test_display_name_call_is_unchanged(self):
        calls: list[str] = []
        mcp = make_app_server(calls)

        tok = set_token(make_token(scopes=["test"]))
        try:
            result = await mcp.call_tool("save", {"name": "alice"})
        finally:
            auth_context_var.reset(tok)

        assert result.content[0].text == "saved alice"  # type: ignore[union-attr]  # ty:ignore[missing-union-attribute]
        assert calls == ["alice"]

    async def test_transform_refused_tool_stays_denied_under_hashed_name(self):
        # The transform refuses to resolve the listed name, so the hashed
        # fallback must not reach the tool either.
        calls: list[str] = []
        mcp = make_app_server(calls)
        mcp.add_transform(_RefuseLookup("save"))

        tok = set_token(make_token(scopes=["test"]))
        try:
            with pytest.raises(AuthorizationError) as exc_info:
                await mcp.call_tool(SAVE_HASHED, {"name": "alice"})
        finally:
            auth_context_var.reset(tok)

        assert "not found or not authorized" in str(exc_info.value)
        assert calls == []


# =============================================================================
# Tests for AuthMiddleware on synthesized Prefab renderer resources
# =============================================================================


class TestAuthMiddlewareSynthesizedPrefabResources:
    """Per-tool Prefab renderer resources are synthesized on demand rather than
    stored, so the middleware must resolve them the same way core read does."""

    @staticmethod
    def make_server() -> FastMCP:
        mcp = FastMCP(middleware=[AuthMiddleware(auth=require_scopes("ui"))])

        @mcp.tool(app=PrefabAppConfig())
        def show_widget() -> str:
            return "widget"

        return mcp

    @staticmethod
    async def renderer_uri(mcp: FastMCP) -> str:
        """Return the renderer URI the server lists to an authorized caller."""
        tok = set_token(make_token(scopes=["ui"]))
        try:
            resources = await mcp.list_resources()
        finally:
            auth_context_var.reset(tok)
        [uri] = [
            str(resource.uri)
            for resource in resources
            if str(resource.uri).startswith("ui://prefab/")
        ]
        return uri

    async def test_read_renderer_with_sufficient_scope(self):
        pytest.importorskip("prefab_ui")
        mcp = self.make_server()
        uri = await self.renderer_uri(mcp)

        tok = set_token(make_token(scopes=["ui"]))
        try:
            resources = await mcp.list_resources()
            assert any(str(resource.uri) == uri for resource in resources)

            result = await mcp.read_resource(uri)
        finally:
            auth_context_var.reset(tok)

        assert result.contents[0].mime_type == "text/html;profile=mcp-app"
        assert result.contents[0].content

    async def test_read_renderer_with_insufficient_scope_is_denied(self):
        pytest.importorskip("prefab_ui")
        mcp = self.make_server()
        uri = await self.renderer_uri(mcp)

        tok = set_token(make_token(scopes=["read"]))
        try:
            resources = await mcp.list_resources()
            assert not any(str(resource.uri) == uri for resource in resources)

            with pytest.raises(InsufficientScopeError) as exc_info:
                await mcp.read_resource(uri)
        finally:
            auth_context_var.reset(tok)

        assert exc_info.value.required_scopes == ["ui"]


# =============================================================================
# Tests for AuthMiddleware resource shadowing of templates (issue #7931)
# =============================================================================


class TestAuthMiddlewareResourceShadowing:
    """A disabled or auth-denied concrete resource must shadow matching
    resource templates in AuthMiddleware just as it does in core read_resource."""

    async def test_disabled_versioned_resource_does_not_fall_through_to_template(self):
        mcp = FastMCP(
            middleware=[AuthMiddleware(auth=restrict_tag("admin", scopes=["admin"]))]
        )

        @mcp.resource("data://secret", version="2")
        def secret() -> str:
            return "concrete secret"

        @mcp.resource("data://{name}", version="1")
        def template_v1(name: str) -> str:
            return f"template v1: {name}"

        @mcp.resource("data://{name}", version="2", tags={"admin"})
        def template_v2(name: str) -> str:
            return f"template v2: {name}"

        mcp.disable(names={"data://secret"}, components={"resource"})

        tok = set_token(make_token(scopes=["read"]))
        try:
            with pytest.raises(AuthorizationError) as exc_info:
                await mcp.read_resource("data://secret")

            assert type(exc_info.value) is AuthorizationError
            assert "not found or not authorized" in str(exc_info.value)

            # Neighboring non-shadowed URI still resolves to the listed template version
            public = await mcp.read_resource("data://public")
            assert public.contents[0].content == "template v1: public"
        finally:
            auth_context_var.reset(tok)

    async def test_disabled_resource_does_not_leak_template_scope_or_pass_check(self):
        mcp = FastMCP(
            middleware=[
                AuthMiddleware(auth=restrict_tag("special", scopes=["special"]))
            ]
        )

        @mcp.resource("data://secret")
        def secret() -> str:
            return "concrete secret"

        @mcp.resource("data://{name}", tags={"special"})
        def template(name: str) -> str:
            return f"template: {name}"

        mcp.disable(names={"data://secret"}, components={"resource"})

        # Without the template's scope: must raise plain AuthorizationError, not InsufficientScopeError
        tok = set_token(make_token(scopes=["read"]))
        try:
            with pytest.raises(AuthorizationError) as exc_info:
                await mcp.read_resource("data://secret")
            assert type(exc_info.value) is AuthorizationError
            assert "not found or not authorized" in str(exc_info.value)
        finally:
            auth_context_var.reset(tok)

        # With the template's scope: _check_resource_access and read_resource must still fail closed
        tok = set_token(make_token(scopes=["special"]))
        try:
            with pytest.raises(AuthorizationError) as exc_info:
                await mcp._check_resource_access("data://secret")
            assert type(exc_info.value) is AuthorizationError
            assert "not found or not authorized" in str(exc_info.value)

            with pytest.raises(AuthorizationError) as exc_info:
                await mcp.read_resource("data://secret")
            assert type(exc_info.value) is AuthorizationError
            assert "not found or not authorized" in str(exc_info.value)
        finally:
            auth_context_var.reset(tok)

    async def test_component_auth_denied_resource_shadows_matching_template(self):
        mcp = FastMCP(
            middleware=[
                AuthMiddleware(auth=restrict_tag("special", scopes=["special"]))
            ]
        )

        @mcp.resource("data://secret", auth=require_scopes("secret"))
        def secret() -> str:
            return "concrete secret"

        @mcp.resource("data://{name}", tags={"special"})
        def template(name: str) -> str:
            return f"template: {name}"

        tok = set_token(make_token(scopes=["special"]))
        try:
            with pytest.raises(AuthorizationError) as exc_info:
                await mcp.read_resource("data://secret")
            assert type(exc_info.value) is AuthorizationError
            assert "not found or not authorized" in str(exc_info.value)
        finally:
            auth_context_var.reset(tok)
