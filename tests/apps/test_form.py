"""Tests for the FormInput provider."""

import json
from typing import Any

import pydantic
import pytest

from fastmcp import Client, FastMCP
from fastmcp.apps.form import (
    _FORM_SUPPORTS_DEFAULTS,
    FormInput,
    _backfill_boolean_defaults,
)
from fastmcp.exceptions import ToolError
from fastmcp.server.providers.addressing import hashed_backend_name


class Contact(pydantic.BaseModel):
    name: str
    email: str
    phone: str | None = None


class NoteForm(pydantic.BaseModel):
    title: str
    content: str
    archived: bool = False


class TestFormInputProvider:
    async def test_collect_returns_structured_content(self):
        server = FastMCP("test", providers=[FormInput(model=Contact)])

        result = await server.call_tool(
            "collect_contact",
            {"prompt": "Enter your details"},
        )
        assert result.structured_content is not None

    async def test_tool_name_derived_from_model(self):
        server = FastMCP("test", providers=[FormInput(model=Contact)])

        tools = await server.list_tools()
        tool_names = [t.name for t in tools]
        assert "collect_contact" in tool_names

    async def test_custom_tool_name(self):
        server = FastMCP(
            "test",
            providers=[FormInput(model=Contact, tool_name="new_contact")],
        )

        tools = await server.list_tools()
        tool_names = [t.name for t in tools]
        assert "new_contact" in tool_names

    async def test_submit_validates_and_returns_json(self):
        server = FastMCP("test", providers=[FormInput(model=Contact)])

        result = await server.call_tool(
            hashed_backend_name("Contact", "submit_form"),
            {"data": {"name": "Alice", "email": "alice@example.com"}},
        )
        text = result.content[0].text  # type: ignore[union-attr]  # ty:ignore[missing-union-attribute]
        parsed = json.loads(text)
        assert parsed["name"] == "Alice"
        assert parsed["email"] == "alice@example.com"
        assert parsed["phone"] is None

    async def test_submit_with_callback(self):
        saved: list[Contact] = []

        def on_submit(contact: Contact) -> str:
            saved.append(contact)
            return f"Saved {contact.name}"

        server = FastMCP(
            "test",
            providers=[FormInput(model=Contact, on_submit=on_submit)],
        )

        result = await server.call_tool(
            hashed_backend_name("Contact", "submit_form"),
            {"data": {"name": "Bob", "email": "bob@example.com"}},
        )
        text = result.content[0].text  # type: ignore[union-attr]  # ty:ignore[missing-union-attribute]
        assert "Saved Bob" in text
        assert len(saved) == 1
        assert saved[0].name == "Bob"

    async def test_backend_tool_hidden(self):
        server = FastMCP("test", providers=[FormInput(model=Contact)])

        tools = await server.list_tools()
        tool_names = [t.name for t in tools]
        assert "_submit_form" not in tool_names

    async def test_submit_boolean_false_omitted(self):
        """Unchecked checkboxes omit the field; submit_form should still succeed."""
        server = FastMCP("test", providers=[FormInput(model=NoteForm)])

        result = await server.call_tool(
            hashed_backend_name("NoteForm", "submit_form"),
            {"data": {"title": "My Note", "content": "Hello"}},
        )
        text = result.content[0].text  # type: ignore[union-attr]  # ty:ignore[missing-union-attribute]
        parsed = json.loads(text)
        assert parsed["title"] == "My Note"
        assert parsed["archived"] is False

    async def test_submit_boolean_true_preserved(self):
        """When a boolean field is explicitly True, it should be preserved."""
        server = FastMCP("test", providers=[FormInput(model=NoteForm)])

        result = await server.call_tool(
            hashed_backend_name("NoteForm", "submit_form"),
            {"data": {"title": "My Note", "content": "Hello", "archived": True}},
        )
        text = result.content[0].text  # type: ignore[union-attr]  # ty:ignore[missing-union-attribute]
        parsed = json.loads(text)
        assert parsed["archived"] is True

    async def test_submit_no_data_does_not_crash(self):
        """When data is omitted entirely, the tool should not raise a missing argument error."""
        server = FastMCP("test", providers=[FormInput(model=NoteForm)])

        # Should reach model validation (not crash with "missing required argument"
        # for the data parameter itself). Pydantic will still reject missing
        # required fields like title/content, but that's expected.
        with pytest.raises(ToolError, match="title"):
            await server.call_tool(hashed_backend_name("NoteForm", "submit_form"), {})

    async def test_multiple_models(self):
        class Address(pydantic.BaseModel):
            street: str
            city: str

        server = FastMCP(
            "test",
            providers=[
                FormInput(model=Contact),
                FormInput(model=Address),
            ],
        )

        tools = await server.list_tools()
        tool_names = [t.name for t in tools]
        assert "collect_contact" in tool_names
        assert "collect_address" in tool_names


def _find_submit_action(node: Any) -> dict[str, Any] | None:
    """Return the tool call that the rendered form's submit button makes."""
    if isinstance(node, dict):
        if node.get("action") == "toolCall":
            return node
        node = list(node.values())
    if isinstance(node, list):
        for item in node:
            if (action := _find_submit_action(item)) is not None:
                return action
    return None


class TestRenderedSubmitAction:
    """The rendered form's own submit action must carry the user's input."""

    class Booking(pydantic.BaseModel):
        name: str
        guests: int | None = None
        note: str | None = None
        window_seat: bool = False

    async def _submit(self, values: dict[str, Any], **kwargs: Any) -> dict[str, Any]:
        """Render the form, then make its submit call the way the renderer does."""
        server = FastMCP("test", providers=[FormInput(model=self.Booking, **kwargs)])
        async with Client(server) as client:
            form = await client.call_tool("collect_booking", {"prompt": "Book"})
            action = _find_submit_action(form.structured_content)
            assert action is not None
            # Each argument is a "{{ field }}" template the renderer replaces
            # with the value of the input of that name.
            data = {
                key: values[template.strip("{} ")]
                for key, template in action["arguments"]["data"].items()
            }
            result = await client.call_tool(action["tool"], {"data": data})
        return json.loads(result.content[0].text)

    @pytest.mark.parametrize("send_message", [False, True])
    async def test_submits_field_values(self, send_message: bool):
        submitted = await self._submit(
            {"name": "Ada", "guests": "2", "note": "Hi", "window_seat": "on"},
            send_message=send_message,
        )
        assert submitted == {
            "name": "Ada",
            "guests": 2,
            "note": "Hi",
            "window_seat": True,
        }

    async def test_blank_optional_number_submits_as_none(self):
        submitted = await self._submit(
            {"name": "Ada", "guests": "", "note": "Hi", "window_seat": False}
        )
        assert submitted == {
            "name": "Ada",
            "guests": None,
            "note": "Hi",
            "window_seat": False,
        }

    async def test_blank_optional_string_reaches_callback_unchanged(self):
        """An empty string is valid for `str | None`, so it is not read as None."""
        received: list[Any] = []

        def on_submit(booking: Any) -> str:
            received.append(booking)
            return booking.model_dump_json()

        await self._submit(
            {"name": "Ada", "guests": "", "note": "", "window_seat": False},
            on_submit=on_submit,
        )
        assert received[0].note == ""
        assert received[0].guests is None

    async def test_blank_optional_does_not_hide_other_errors(self):
        with pytest.raises(ToolError, match="window_seat"):
            await self._submit(
                {"name": "Ada", "guests": "", "note": "", "window_seat": "maybe"}
            )

    async def test_blank_required_field_is_kept(self):
        """A blank required string is the user's value, not a missing field."""
        submitted = await self._submit(
            {"name": "", "guests": "", "note": "", "window_seat": False}
        )
        assert submitted["name"] == ""


class TestCollectInputDefault:
    """The `default` arg pre-fills the form for the user to confirm/edit."""

    @pytest.mark.skipif(
        not _FORM_SUPPORTS_DEFAULTS,
        reason="prefab-ui<0.19.1 does not support Form.from_model(defaults=...)",
    )
    async def test_default_prefills_form_fields(self):
        server = FastMCP("test", providers=[FormInput(model=Contact)])

        result = await server.call_tool(
            "collect_contact",
            {
                "prompt": "Confirm your details",
                "default": {"name": "Alice", "email": "alice@example.com"},
            },
        )
        # The form view should serialize with the prefilled values.
        payload = json.dumps(result.structured_content)
        assert "Alice" in payload
        assert "alice@example.com" in payload

    async def test_default_absent_still_renders_blank_form(self):
        """Sanity: omitting `default` keeps the existing blank-form behavior."""
        server = FastMCP("test", providers=[FormInput(model=Contact)])

        result = await server.call_tool(
            "collect_contact",
            {"prompt": "Enter your details"},
        )
        assert result.structured_content is not None

    async def test_default_silent_on_older_prefab(self):
        """When the sniff says False, `default` is accepted but no-ops.

        This test's real value is that `default` is part of the tool
        signature regardless of prefab version, so agents can always pass
        it without runtime errors.
        """
        server = FastMCP("test", providers=[FormInput(model=Contact)])

        result = await server.call_tool(
            "collect_contact",
            {
                "prompt": "Confirm your details",
                "default": {"name": "Bob"},
            },
        )
        assert result.structured_content is not None


class TestBackfillBooleanDefaults:
    def test_missing_bool_with_default_gets_backfilled(self):
        data = {"title": "Note", "content": "Body"}
        result = _backfill_boolean_defaults(NoteForm, data)
        assert result["archived"] is False

    def test_present_bool_not_overwritten(self):
        data = {"title": "Note", "content": "Body", "archived": True}
        result = _backfill_boolean_defaults(NoteForm, data)
        assert result["archived"] is True

    def test_required_bool_without_default_gets_false(self):
        class FormWithRequiredBool(pydantic.BaseModel):
            name: str
            active: bool

        data = {"name": "Test"}
        result = _backfill_boolean_defaults(FormWithRequiredBool, data)
        assert result["active"] is False

    def test_non_bool_fields_untouched(self):
        data = {"title": "Note"}
        result = _backfill_boolean_defaults(NoteForm, data)
        assert "content" not in result
