"""Tests for OpenAPI discriminator handling in OpenAPIProvider."""

import json
from typing import Any

import httpx2
import pytest

from fastmcp import FastMCP
from fastmcp.client import Client
from fastmcp.server.providers.openapi import OpenAPIProvider


def create_openapi_server(openapi_spec: dict, client) -> FastMCP:
    """Helper to create a FastMCP server with OpenAPIProvider."""
    mcp = FastMCP("OpenAPI Server")
    mcp.add_provider(OpenAPIProvider(openapi_spec=openapi_spec, client=client))
    return mcp


def discriminator_spec(
    mapping: dict[str, str] | None = None,
    body_ref: str = "Pet",
) -> dict[str, Any]:
    """A parent schema with a discriminator mapping onto two allOf subtypes."""
    if mapping is None:
        mapping = {
            "cat": "#/components/schemas/Cat",
            "dog": "#/components/schemas/Dog",
        }
    return {
        "openapi": "3.1.0",
        "info": {"title": "Pet API", "version": "1.0.0"},
        "servers": [{"url": "https://api.example.com"}],
        "paths": {
            "/pets": {
                "post": {
                    "operationId": "create_pet",
                    "requestBody": {
                        "required": True,
                        "content": {
                            "application/json": {
                                "schema": {"$ref": f"#/components/schemas/{body_ref}"}
                            }
                        },
                    },
                    "responses": {"200": {"description": "Created"}},
                }
            }
        },
        "components": {
            "schemas": {
                "Pet": {
                    "type": "object",
                    "properties": {"petType": {"type": "string"}},
                    "required": ["petType"],
                    "discriminator": {
                        "propertyName": "petType",
                        "mapping": mapping,
                    },
                },
                "Cat": {
                    "allOf": [
                        {"$ref": "#/components/schemas/Pet"},
                        {
                            "type": "object",
                            "properties": {"meowVolume": {"type": "integer"}},
                            "required": ["meowVolume"],
                        },
                    ]
                },
                "Dog": {
                    "allOf": [
                        {"$ref": "#/components/schemas/Pet"},
                        {
                            "type": "object",
                            "properties": {"packSize": {"type": "integer"}},
                            "required": ["packSize"],
                        },
                    ]
                },
            }
        },
    }


def colliding_variant_spec() -> dict[str, Any]:
    """Subtypes that disagree about the shape of the discriminator property.

    The parent marks ``kind`` required without declaring it, so each subtype's
    own ``const`` is the only schema available for that field.
    """
    return {
        "openapi": "3.1.0",
        "info": {"title": "Pet API", "version": "1.0.0"},
        "servers": [{"url": "https://api.example.com"}],
        "paths": {
            "/pets": {
                "post": {
                    "operationId": "create_pet",
                    "requestBody": {
                        "required": True,
                        "content": {
                            "application/json": {
                                "schema": {"$ref": "#/components/schemas/Pet"}
                            }
                        },
                    },
                    "responses": {"200": {"description": "Created"}},
                }
            }
        },
        "components": {
            "schemas": {
                "Pet": {
                    "type": "object",
                    "required": ["kind"],
                    "discriminator": {
                        "propertyName": "kind",
                        "mapping": {"cat": "Cat", "dog": "Dog"},
                    },
                },
                "Cat": {
                    "allOf": [
                        {"$ref": "#/components/schemas/Pet"},
                        {
                            "type": "object",
                            "properties": {
                                "kind": {"const": "cat"},
                                "meowVolume": {"type": "integer"},
                            },
                        },
                    ]
                },
                "Dog": {
                    "allOf": [
                        {"$ref": "#/components/schemas/Pet"},
                        {
                            "type": "object",
                            "properties": {
                                "kind": {"const": "dog"},
                                "packSize": {"type": "integer"},
                            },
                        },
                    ]
                },
            }
        },
    }


def propertyless_variant_spec() -> dict[str, Any]:
    """Subtypes that add nothing beyond the parent they compose."""
    spec = discriminator_spec()
    for name in ("Cat", "Dog"):
        spec["components"]["schemas"][name] = {
            "allOf": [{"$ref": "#/components/schemas/Pet"}]
        }
    return spec


async def tool_schema(spec: dict[str, Any]) -> dict[str, Any]:
    """Build the server and return the generated input schema for create_pet."""
    async with httpx2.AsyncClient(
        transport=httpx2.MockTransport(
            lambda request: httpx2.Response(200, json={"ok": True})
        ),
        base_url="https://api.example.com",
    ) as client:
        server = create_openapi_server(spec, client)
        async with Client(server) as mcp_client:
            tools = await mcp_client.list_tools()
            return next(t for t in tools if t.name == "create_pet").input_schema


class TestDiscriminatorRequestBodies:
    """Subtypes named by a discriminator mapping are flattened in as optional."""

    async def test_subtype_fields_are_advertised(self):
        """Fields reachable only through discriminator.mapping reach the schema."""
        schema = await tool_schema(discriminator_spec())

        assert schema["properties"].keys() >= {"petType", "meowVolume", "packSize"}

    async def test_subtype_fields_are_optional(self):
        """Only the discriminator is required; variant fields never are."""
        schema = await tool_schema(discriminator_spec())

        assert schema["required"] == ["petType"]

    async def test_discriminator_property_describes_the_variants(self):
        """The discriminator names which fields belong to which variant."""
        schema = await tool_schema(discriminator_spec())

        description = schema["properties"]["petType"]["description"]
        assert "meowVolume" in description
        assert "packSize" in description

    async def test_discriminator_keyword_is_dropped(self):
        """The mapping points at $defs that get pruned, so it cannot survive."""
        schema = await tool_schema(discriminator_spec())

        assert "discriminator" not in schema
        assert "discriminator" not in schema["properties"]["petType"]

    @pytest.mark.parametrize(
        "mapping",
        [
            pytest.param({"cat": "#/components/schemas/Missing"}, id="missing_ref"),
            pytest.param({"cat": "Missing"}, id="missing_name"),
            pytest.param({"cat": "https://example.com/Cat"}, id="remote_target"),
            pytest.param({"cat": "#/definitions/Cat"}, id="unsupported_pointer"),
        ],
    )
    async def test_unresolvable_mapping_is_ignored(self, mapping: dict[str, str]):
        """An unusable mapping entry is skipped, not advertised as a tag.

        Cat and Dog compose Pet, so they are still reachable by their implicit
        schema-name values.
        """
        schema = await tool_schema(discriminator_spec(mapping=mapping))

        description = schema["properties"]["petType"]["description"]
        assert "'cat'" not in description
        assert "Accepted values: 'Cat', 'Dog'." in description

    async def test_bare_schema_name_mapping_resolves(self):
        """Mapping values may be schema names, not just references."""
        schema = await tool_schema(
            discriminator_spec(mapping={"cat": "Cat", "dog": "Dog"})
        )

        assert schema["properties"].keys() >= {"petType", "meowVolume", "packSize"}

    async def test_selected_variant_field_reaches_the_request_body(self):
        """The reported failure: meowVolume must reach the upstream API."""
        received: dict[str, object] = {}

        def handler(request):
            received["body"] = json.loads(request.content)
            return httpx2.Response(200, json={"ok": True})

        async with httpx2.AsyncClient(
            transport=httpx2.MockTransport(handler),
            base_url="https://api.example.com",
        ) as client:
            server = create_openapi_server(discriminator_spec(), client)
            async with Client(server) as mcp_client:
                result = await mcp_client.call_tool(
                    "create_pet", {"petType": "cat", "meowVolume": 11}
                )

        assert result.structured_content == {"ok": True}
        assert received["body"] == {"petType": "cat", "meowVolume": 11}

    async def test_accepted_values_are_advertised(self):
        """The legal tags are named even when no variant adds a field."""
        schema = await tool_schema(propertyless_variant_spec())

        description = schema["properties"]["petType"]["description"]
        assert "'cat'" in description
        assert "'dog'" in description

    async def test_propertyless_variant_is_still_named(self):
        """A variant adding no fields remains a legal discriminator value."""
        spec = discriminator_spec()
        spec["components"]["schemas"]["Dog"] = {
            "allOf": [{"$ref": "#/components/schemas/Pet"}]
        }

        schema = await tool_schema(spec)

        description = schema["properties"]["petType"]["description"]
        assert "'dog'" in description
        assert "meowVolume" in description

    async def test_conflicting_variant_schemas_are_unioned(self):
        """No variant's constraint may be advertised as if it applied to all."""
        schema = await tool_schema(colliding_variant_spec())

        kind = schema["properties"]["kind"]
        assert [alternative.get("const") for alternative in kind["anyOf"]] == [
            "cat",
            "dog",
        ]

    async def test_subtype_body_is_unaffected(self):
        """A body referencing the child still resolves through allOf only."""
        schema = await tool_schema(discriminator_spec(body_ref="Cat"))

        assert set(schema["properties"]) == {"petType", "meowVolume"}
        assert sorted(schema["required"]) == ["meowVolume", "petType"]


def nested_discriminator_spec() -> dict[str, Any]:
    """The discriminated parent sits below the body: a property and array items."""
    spec = discriminator_spec(body_ref="PetEnvelope")
    spec["components"]["schemas"]["PetEnvelope"] = {
        "type": "object",
        "properties": {
            "pet": {"$ref": "#/components/schemas/Pet"},
            "friends": {
                "type": "array",
                "items": {"$ref": "#/components/schemas/Pet"},
            },
        },
        "required": ["pet"],
    }
    return spec


class TestNestedDiscriminatorRequestBodies:
    """A discriminated parent reached through a reference is flattened too."""

    @pytest.mark.parametrize(
        "path",
        [
            pytest.param(("pet",), id="property"),
            pytest.param(("friends", "items"), id="array_items"),
        ],
    )
    async def test_subtype_fields_are_advertised(self, path: tuple[str, ...]):
        """The reported failure: a nested Pet exposed only petType."""
        schema = await tool_schema(nested_discriminator_spec())

        pet = schema["properties"][path[0]]
        for key in path[1:]:
            pet = pet[key]
        assert set(pet["properties"]) == {"petType", "meowVolume", "packSize"}
        assert pet["required"] == ["petType"]
        assert "meowVolume" in pet["properties"]["petType"]["description"]

    async def test_selected_variant_field_reaches_the_request_body(self):
        """The nested variant field is sent upstream unchanged."""
        received: dict[str, object] = {}

        def handler(request):
            received["body"] = json.loads(request.content)
            return httpx2.Response(200, json={"ok": True})

        async with httpx2.AsyncClient(
            transport=httpx2.MockTransport(handler),
            base_url="https://api.example.com",
        ) as client:
            server = create_openapi_server(nested_discriminator_spec(), client)
            async with Client(server) as mcp_client:
                await mcp_client.call_tool(
                    "create_pet", {"pet": {"petType": "cat", "meowVolume": 11}}
                )

        assert received["body"] == {"pet": {"petType": "cat", "meowVolume": 11}}

    async def test_parent_with_one_of_is_unchanged(self):
        """A oneOf already links the subtypes, so its definition is left alone."""
        spec = nested_discriminator_spec()
        spec["components"]["schemas"]["Pet"]["oneOf"] = [
            {"$ref": "#/components/schemas/Cat"},
            {"$ref": "#/components/schemas/Dog"},
        ]

        schema = await tool_schema(spec)

        pet = schema["$defs"]["Pet"]
        assert set(pet["properties"]) == {"petType"}

    async def test_directly_referenced_subtype_keeps_only_its_own_fields(self):
        """A subtype composes the unflattened parent, not its siblings' fields."""
        spec = nested_discriminator_spec()
        spec["components"]["schemas"]["PetEnvelope"]["properties"]["cat"] = {
            "$ref": "#/components/schemas/Cat"
        }

        schema = await tool_schema(spec)

        cat_props = {
            prop
            for member in schema["properties"]["cat"]["allOf"]
            for prop in member["properties"]
        }
        assert cat_props == {"petType", "meowVolume"}
        assert set(schema["properties"]["pet"]["properties"]) == {
            "petType",
            "meowVolume",
            "packSize",
        }

    async def test_self_referencing_parent_keeps_subtypes_exact(self):
        """A parent that references itself is flattened once, without recursion."""
        spec = nested_discriminator_spec()
        schemas = spec["components"]["schemas"]
        schemas["Pet"]["properties"]["parent"] = {"$ref": "#/components/schemas/Pet"}

        schema = await tool_schema(spec)

        defs = schema["$defs"]
        assert set(defs["Pet"]["properties"]) == {
            "petType",
            "parent",
            "meowVolume",
            "packSize",
        }
        assert defs["Cat"]["allOf"][0] == {"$ref": "#/$defs/PetBase"}
        assert set(defs["PetBase"]["properties"]) == {"petType", "parent"}


def tagged_union_spec() -> dict[str, Any]:
    """A tagged union of references, as FastAPI generates it.

    ``Card`` lists its tag in ``required``. ``Bank`` gives the tag a default, so
    only the discriminator makes it mandatory.
    """
    method = {
        "oneOf": [
            {"$ref": "#/components/schemas/Card"},
            {"$ref": "#/components/schemas/Bank"},
        ],
        "discriminator": {
            "propertyName": "kind",
            "mapping": {
                "card": "#/components/schemas/Card",
                "bank": "#/components/schemas/Bank",
            },
        },
    }
    spec = discriminator_spec(body_ref="Order")
    spec["components"]["schemas"] = {
        "Order": {
            "type": "object",
            "properties": {
                "method": method,
                "backups": {"type": "array", "items": method},
            },
            "required": ["method"],
        },
        "Card": {
            "type": "object",
            "properties": {
                "kind": {"type": "string", "const": "card"},
                "number": {"type": "string"},
                "cvc": {"type": "string"},
            },
            "required": ["kind", "number", "cvc"],
        },
        "Bank": {
            "type": "object",
            "properties": {
                "kind": {"type": "string", "const": "bank", "default": "bank"},
                "iban": {"type": "string"},
            },
            "required": ["iban"],
        },
    }
    return spec


class TestTaggedUnionRequestBodies:
    """A union of references keeps every variant's own constraints."""

    @pytest.mark.parametrize(
        "path",
        [
            pytest.param(("method",), id="property"),
            pytest.param(("backups", "items"), id="array_items"),
        ],
    )
    async def test_variants_keep_their_required_fields(self, path: tuple[str, ...]):
        """The reported failure: each variant advertised only its tag as required."""
        schema = await tool_schema(tagged_union_spec())

        union = schema["properties"][path[0]]
        for key in path[1:]:
            union = union[key]
        card, bank = union["anyOf"]
        assert card["required"] == ["kind", "number", "cvc"]
        assert bank["required"] == ["iban", "kind"]


def implicit_mapping_spec(body_ref: str = "Pet") -> dict[str, Any]:
    """The spec's Pet example: no `mapping`, so schema names are the values."""
    spec = discriminator_spec(body_ref=body_ref)
    del spec["components"]["schemas"]["Pet"]["discriminator"]["mapping"]
    return spec


class TestImplicitDiscriminatorMapping:
    """Without `mapping`, subtypes composing the parent are named by schema."""

    async def test_subtype_fields_are_advertised(self):
        schema = await tool_schema(implicit_mapping_spec())

        assert set(schema["properties"]) == {"petType", "meowVolume", "packSize"}
        assert schema["required"] == ["petType"]
        description = schema["properties"]["petType"]["description"]
        assert "'Cat' uses meowVolume" in description
        assert "'Dog' uses packSize" in description

    async def test_selected_variant_field_reaches_the_request_body(self):
        received: dict[str, object] = {}

        def handler(request):
            received["body"] = json.loads(request.content)
            return httpx2.Response(200, json={"ok": True})

        async with httpx2.AsyncClient(
            transport=httpx2.MockTransport(handler),
            base_url="https://api.example.com",
        ) as client:
            server = create_openapi_server(implicit_mapping_spec(), client)
            async with Client(server) as mcp_client:
                await mcp_client.call_tool(
                    "create_pet", {"petType": "Dog", "packSize": 3}
                )

        assert received["body"] == {"petType": "Dog", "packSize": 3}

    async def test_nested_parent_is_flattened(self):
        spec = nested_discriminator_spec()
        del spec["components"]["schemas"]["Pet"]["discriminator"]["mapping"]

        schema = await tool_schema(spec)

        pet = schema["properties"]["pet"]
        assert set(pet["properties"]) == {"petType", "meowVolume", "packSize"}

    async def test_partial_mapping_keeps_explicit_entries(self):
        """Explicit entries win; unmapped subtypes fall back to their names."""
        schema = await tool_schema(
            discriminator_spec(mapping={"cat": "#/components/schemas/Cat"})
        )

        description = schema["properties"]["petType"]["description"]
        assert "'cat' uses meowVolume" in description
        assert "'Dog' uses packSize" in description
        assert "'Cat'" not in description

    async def test_subtype_body_is_unaffected(self):
        schema = await tool_schema(implicit_mapping_spec(body_ref="Cat"))

        assert set(schema["properties"]) == {"petType", "meowVolume"}

    async def test_subschema_ref_keeps_its_own_discriminator(self):
        """A ref into a component keeps the subschema's discriminator."""
        spec = implicit_mapping_spec(body_ref="Pet/properties/payload")
        schemas = spec["components"]["schemas"]
        schemas["Pet"]["properties"]["payload"] = {
            "type": "object",
            "properties": {"kind": {"type": "string"}},
            "required": ["kind"],
            "discriminator": {
                "propertyName": "kind",
                "mapping": {"box": "#/components/schemas/Box"},
            },
        }
        schemas["Box"] = {
            "type": "object",
            "properties": {
                "kind": {"type": "string"},
                "width": {"type": "integer"},
            },
        }

        schema = await tool_schema(spec)

        assert set(schema["properties"]) == {"kind", "width"}
        assert "'box' uses width" in schema["properties"]["kind"]["description"]
