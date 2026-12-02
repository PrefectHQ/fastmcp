import base64
import json
from pathlib import Path

import pytest
from mcp_types import BlobResourceContents, TextContent, TextResourceContents

from fastmcp import Client, FastMCP
from fastmcp.apps.file_upload import FileUpload
from fastmcp.resources import FileResource
from fastmcp.server.providers.addressing import hashed_backend_name
from fastmcp.skills import Skill
from fastmcp.skills.provider import SkillCatalogProvider, SkillFileResource
from fastmcp.utilities.types import File


@pytest.fixture(
    params=[
        ("text/plain", True),
        ("Text/Plain", True),
        ("TEXT/PLAIN; charset=UTF-8", True),
        ("APPLICATION/OCTET-STREAM", False),
    ]
)
def media_type(request: pytest.FixtureRequest) -> tuple[str, bool]:
    return request.param


async def test_file_resource_classifies_text_without_changing_mime(
    tmp_path: Path, media_type: tuple[str, bool]
):
    mime, is_text = media_type
    path = tmp_path / "notes.txt"
    path.write_bytes(b"hello")
    resource = FileResource(uri="data://notes", name="notes", path=path, mime_type=mime)
    server = FastMCP("Files")
    server.add_resource(resource)
    async with Client(server) as client:
        (content,) = await client.read_resource("data://notes")

    assert resource.is_binary is not is_text
    assert content.mime_type == mime
    if is_text:
        assert isinstance(content, TextResourceContents)
        assert content.text == "hello"
    else:
        assert isinstance(content, BlobResourceContents)
        assert base64.b64decode(content.blob) == b"hello"


def test_file_helper_classifies_text_without_changing_mime(
    media_type: tuple[str, bool],
):
    mime, is_text = media_type
    content = (
        File(data=b"hello", format="txt").to_resource_content(mime_type=mime).resource
    )
    assert content.mime_type == mime
    if is_text:
        assert isinstance(content, TextResourceContents)
        assert content.text == "hello"
    else:
        assert isinstance(content, BlobResourceContents)
        assert base64.b64decode(content.blob) == b"hello"


async def test_uploaded_file_classifies_text_without_changing_mime(
    media_type: tuple[str, bool],
):
    mime, is_text = media_type
    server = FastMCP("Files", providers=[FileUpload()])
    await server.call_tool(
        hashed_backend_name("Files", "store_files"),
        {
            "files": [
                {
                    "name": "notes.bin",
                    "size": 5,
                    "type": mime,
                    "data": base64.b64encode(b"hello").decode(),
                }
            ]
        },
    )
    result = await server.call_tool("read_file", {"name": "notes.bin"})
    assert isinstance(result.content[0], TextContent)
    decoded = json.loads(result.content[0].text)
    assert decoded["type"] == mime
    if is_text:
        assert decoded["content"] == "hello"
    else:
        assert "content_base64" in decoded


async def test_skill_file_classifies_text_without_changing_mime(
    media_type: tuple[str, bool],
):
    mime, is_text = media_type
    skill = Skill(
        name="review",
        description="Review",
        instructions="",
        files={"notes.txt": "hello"},
    )
    provider = SkillCatalogProvider([skill])
    resource = SkillFileResource(
        uri="skill://review/notes.txt",
        name="notes",
        mime_type=mime,
        provider=provider,
        skill_path="review",
        file_path="notes.txt",
        file=skill.manifest.files["notes.txt"],
    )
    server = FastMCP("Files")
    server.add_resource(resource)
    async with Client(server) as client:
        (content,) = await client.read_resource("skill://review/notes.txt")

    assert content.mime_type == mime
    if is_text:
        assert isinstance(content, TextResourceContents)
        assert content.text == "hello"
    else:
        assert isinstance(content, BlobResourceContents)
        assert base64.b64decode(content.blob) == b"hello"


@pytest.mark.parametrize("is_binary", [True, False])
async def test_explicit_file_binary_override_still_wins(
    tmp_path: Path, is_binary: bool
):
    path = tmp_path / "notes.txt"
    path.write_bytes(b"hello")
    resource = FileResource(
        uri="data://notes",
        name="notes",
        path=path,
        mime_type="Text/Plain",
        is_binary=is_binary,
    )
    result = await resource.read()
    assert type(result.contents[0].content) is (bytes if is_binary else str)


def test_file_helper_default_mime_still_uses_format():
    content = (
        File(data=b"hello", format="txt").to_resource_content(mime_type=None).resource
    )
    assert isinstance(content, TextResourceContents)
    assert content.mime_type == "text/plain"
