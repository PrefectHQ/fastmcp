from typing import Literal

import pytest
from opentelemetry.context import Context
from opentelemetry.sdk.trace import Span, SpanProcessor, TracerProvider
from opentelemetry.sdk.trace.export.in_memory_span_exporter import InMemorySpanExporter
from opentelemetry.trace import SpanKind

from fastmcp import Client, FastMCP
from fastmcp.client.telemetry import client_span
from fastmcp.skills import Skill, SkillsClientExtension
from fastmcp.skills.provider import SkillCatalogProvider


@pytest.mark.parametrize("mode", ["auto", "legacy", "2026-07-28"])
async def test_client_spans_report_negotiated_protocol_version(
    mode: Literal["auto", "legacy", "2026-07-28"], trace_exporter: InMemorySpanExporter
) -> None:
    server = FastMCP("test-server")

    @server.tool
    def greet() -> str:
        return "hello"

    @server.resource("data://config")
    def config() -> str:
        return "config"

    @server.resource("data://items/{name}")
    def item(name: str) -> str:
        return name

    @server.prompt
    def welcome() -> str:
        return "welcome"

    async with Client(server, mode=mode) as client:
        protocol_version = client.protocol_version
        assert isinstance(protocol_version, str)
        await client.list_tools()
        assert (await client.call_tool("greet")).data == "hello"
        await client.list_resources()
        await client.list_resource_templates()
        await client.read_resource("data://config")
        await client.list_prompts()
        await client.get_prompt("welcome")

    spans = [
        span
        for span in trace_exporter.get_finished_spans()
        if span.kind == SpanKind.CLIENT
        and span.attributes is not None
        and "fastmcp.component.key" in span.attributes
    ]
    assert {
        span.attributes["mcp.method.name"] for span in spans if span.attributes
    } == {
        "tools/list",
        "tools/call",
        "resources/list",
        "resources/templates/list",
        "resources/read",
        "prompts/list",
        "prompts/get",
    }
    for span in spans:
        assert span.attributes is not None
        assert span.attributes["mcp.protocol.version"] == protocol_version


async def test_skills_client_spans_report_negotiated_protocol_version(
    trace_exporter: InMemorySpanExporter,
) -> None:
    skill = Skill(name="review", description="Review a change", instructions="# Hi\n")
    server = FastMCP("skills", providers=[SkillCatalogProvider([skill])])

    async with Client(server, extensions=[SkillsClientExtension()]) as client:
        protocol_version = client.protocol_version
        assert isinstance(protocol_version, str)
        await client.list_skills()
        await client.get_skill("skill://review/SKILL.md")

    spans = [
        span
        for span in trace_exporter.get_finished_spans()
        if span.kind == SpanKind.CLIENT
        and span.attributes is not None
        and "fastmcp.component.key" in span.attributes
    ]
    assert {
        span.attributes["mcp.method.name"] for span in spans if span.attributes
    } == {
        "skills/list",
        "skills/get",
    }
    for span in spans:
        assert span.attributes is not None
        assert span.attributes["mcp.protocol.version"] == protocol_version


def test_client_span_omits_unknown_protocol_version(
    trace_exporter: InMemorySpanExporter,
) -> None:
    with client_span("test", "tools/list", ""):
        pass

    (span,) = trace_exporter.get_finished_spans()
    assert span.attributes is not None
    assert "mcp.protocol.version" not in span.attributes


@pytest.mark.parametrize("protocol_version", ["2025-11-25", None])
def test_protocol_version_available_when_client_span_starts(
    protocol_version: str | None, monkeypatch: pytest.MonkeyPatch
) -> None:
    observed: dict[str, object] = {}

    class OnStartRecorder(SpanProcessor):
        def on_start(self, span: Span, parent_context: Context | None = None) -> None:
            observed.update(span.attributes or {})

    provider = TracerProvider()
    provider.add_span_processor(OnStartRecorder())
    monkeypatch.setattr(
        "fastmcp.client.telemetry.get_tracer", lambda: provider.get_tracer("test")
    )

    with client_span("test", "tools/list", "", protocol_version=protocol_version):
        if protocol_version is None:
            assert "mcp.protocol.version" not in observed
        else:
            assert observed["mcp.protocol.version"] == protocol_version
