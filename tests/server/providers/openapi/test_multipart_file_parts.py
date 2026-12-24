"""OpenAPI binary multipart fields arrive as uploaded files."""

import httpx2
import pytest
from fastapi import FastAPI, File, Form, UploadFile

from fastmcp import Client, FastMCP


@pytest.mark.parametrize("source", ["fastapi", "openapi", "openapi-3.0"])
@pytest.mark.parametrize("content", ["hello", "用,例\n", ""])
async def test_binary_string_is_sent_as_a_file(content: str, source: str) -> None:
    app = FastAPI()

    @app.post("/upload", operation_id="upload")
    async def upload(
        attachment: UploadFile = File(...), note: str = Form(...)
    ) -> dict[str, str | list[int]]:
        assert attachment.filename is not None
        assert attachment.content_type is not None
        return {
            "filename": attachment.filename,
            "content_type": attachment.content_type,
            "bytes": list(await attachment.read()),
            "note": note,
        }

    content_type = "application/octet-stream" if source == "fastapi" else "text/csv"
    note = "cmVndWxhciB0ZXh0" if source == "openapi" else "regular text"
    async with httpx2.AsyncClient(
        transport=httpx2.ASGITransport(app=app), base_url="http://test"
    ) as http:
        if source == "fastapi":
            server = FastMCP.from_fastapi(app)
        else:
            spec = app.openapi()
            media = spec["paths"]["/upload"]["post"]["requestBody"]["content"]
            multipart = media["multipart/form-data"]
            multipart["encoding"] = {"attachment": {"contentType": content_type}}
            schema_name = multipart["schema"]["$ref"].rsplit("/", 1)[-1]
            properties = spec["components"]["schemas"][schema_name]["properties"]
            if source == "openapi-3.0":
                spec["openapi"] = "3.0.3"
                properties["attachment"] = {"type": "string", "format": "binary"}
            else:
                properties["note"] = {
                    "type": "string",
                    "contentMediaType": "application/octet-stream",
                    "contentEncoding": "base64",
                }
            server = FastMCP.from_openapi(openapi_spec=spec, client=http)

        async with Client(server) as client:
            result = await client.call_tool(
                "upload", {"attachment": content, "note": note}
            )

    assert result.structured_content == {
        "filename": "attachment",
        "content_type": content_type,
        "bytes": list(content.encode()),
        "note": note,
    }
