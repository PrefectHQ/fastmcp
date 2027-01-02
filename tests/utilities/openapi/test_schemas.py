"""Unit tests for schema processing and parameter mapping."""

from typing import Any

import pytest

from fastmcp.utilities.json_schema import compress_schema
from fastmcp.utilities.openapi.models import (
    HTTPRoute,
    ParameterInfo,
    RequestBodyInfo,
    ResponseInfo,
)
from fastmcp.utilities.openapi.schemas import (
    _combine_schemas,
    _combine_schemas_and_map_params,
    _replace_ref_with_defs,
    extract_output_schema_from_responses,
)


@pytest.mark.parametrize(
    "body_schema,param_name,body_name",
    [
        pytest.param(None, "body", None, id="no-body"),
        pytest.param(
            {"type": "object", "properties": {"body": {"type": "string"}}},
            "body",
            "body",
            id="named-property",
        ),
        pytest.param(
            {"$ref": "#/components/schemas/Values", "title": "Other"},
            "body",
            "body",
            id="whole-body-reference",
        ),
        pytest.param(
            {"type": "string", "title": "Value List"},
            "value_list",
            "value_list",
            id="normalized-title",
        ),
        pytest.param(
            {"type": "string", "title": "123Values"},
            "body_data",
            "body_data",
            id="numeric-title",
        ),
        pytest.param(
            {"type": "string", "title": ""},
            "body_data",
            "body_data",
            id="empty-title",
        ),
    ],
)
def test_body_names_preserve_required_query_parameters(
    body_schema: dict[str, Any] | None, param_name: str, body_name: str | None
) -> None:
    route = HTTPRoute(
        path="/values",
        method="POST",
        parameters=[
            ParameterInfo(
                name=param_name,
                location="query",
                required=True,
                schema={"type": "string"},
            )
        ],
        request_body=RequestBodyInfo(content_schema={"application/json": body_schema})
        if body_schema is not None
        else None,
        request_schemas={"Values": {"type": "array", "items": {"type": "integer"}}},
    )

    schema, param_map = _combine_schemas_and_map_params(route)
    query_name = f"{param_name}__query" if body_name else param_name
    expected_map = {query_name: {"location": "query", "openapi_name": param_name}}
    if body_name:
        expected_map[body_name] = {"location": "body", "openapi_name": body_name}
    assert param_map == expected_map
    assert set(schema["properties"]) == set(expected_map)
    assert schema["required"] == [query_name]


class TestSchemaProcessing:
    """Test schema processing utilities."""

    @pytest.fixture
    def simple_route(self):
        """Create a simple route for testing."""
        return HTTPRoute(
            path="/users/{id}",
            method="GET",
            operation_id="get_user",
            parameters=[
                ParameterInfo(
                    name="id",
                    location="path",
                    required=True,
                    schema={"type": "integer"},
                )
            ],
        )

    @pytest.fixture
    def collision_route(self):
        """Create a route with parameter name collisions."""
        return HTTPRoute(
            path="/users/{id}",
            method="PUT",
            operation_id="update_user",
            parameters=[
                ParameterInfo(
                    name="id",
                    location="path",
                    required=True,
                    schema={"type": "integer"},
                    description="User ID in path",
                )
            ],
            request_body=RequestBodyInfo(
                required=True,
                content_schema={
                    "application/json": {
                        "type": "object",
                        "properties": {
                            "id": {"type": "integer", "description": "User ID in body"},
                            "name": {"type": "string"},
                            "email": {"type": "string"},
                        },
                        "required": ["name"],
                    }
                },
            ),
        )

    @pytest.fixture
    def complex_route(self):
        """Create a complex route with multiple parameter types."""
        return HTTPRoute(
            path="/items/{id}",
            method="PATCH",
            operation_id="update_item",
            parameters=[
                ParameterInfo(
                    name="id",
                    location="path",
                    required=True,
                    schema={"type": "string"},
                ),
                ParameterInfo(
                    name="version",
                    location="query",
                    required=False,
                    schema={"type": "integer", "default": 1},
                ),
                ParameterInfo(
                    name="X-Client-Version",
                    location="header",
                    required=False,
                    schema={"type": "string"},
                ),
            ],
            request_body=RequestBodyInfo(
                required=True,
                content_schema={
                    "application/json": {
                        "type": "object",
                        "properties": {
                            "title": {"type": "string"},
                            "description": {"type": "string"},
                            "tags": {
                                "type": "array",
                                "items": {"type": "string"},
                            },
                        },
                        "required": ["title"],
                    }
                },
            ),
        )

    def test_combine_schemas_simple(self, simple_route):
        """Test combining schemas for a simple route."""
        combined_schema = _combine_schemas(simple_route)

        assert combined_schema["type"] == "object"
        assert "properties" in combined_schema

        properties = combined_schema["properties"]
        assert "id" in properties
        assert properties["id"]["type"] == "integer"

        required = combined_schema.get("required", [])
        assert "id" in required

    def test_combine_schemas_with_collisions(self, collision_route):
        """Test combining schemas with parameter name collisions."""
        combined_schema = _combine_schemas(collision_route)

        assert combined_schema["type"] == "object"
        properties = combined_schema["properties"]

        # Should handle collision by suffixing
        id_params = [key for key in properties.keys() if "id" in key]
        assert len(id_params) >= 2  # Should have both path and body id

        # Should have other body parameters
        assert "name" in properties
        assert "email" in properties

    def test_combine_schemas_complex(self, complex_route):
        """Test combining schemas for complex route."""
        combined_schema = _combine_schemas(complex_route)

        properties = combined_schema["properties"]

        # Should have path parameter
        assert "id" in properties

        # Should have query parameter
        assert "version" in properties
        assert properties["version"].get("default") == 1

        # Should have header parameter
        assert "X-Client-Version" in properties

        # Should have body parameters
        assert "title" in properties
        assert "description" in properties
        assert "tags" in properties

        # Check required fields
        required = combined_schema.get("required", [])
        assert "id" in required  # Path parameters are required
        assert "title" in required  # Required body parameter

    def test_combine_schemas_and_map_params_simple(self, simple_route):
        """Test combining schemas and creating parameter map."""
        combined_schema, param_map = _combine_schemas_and_map_params(simple_route)

        # Check schema
        assert combined_schema["type"] == "object"
        assert "id" in combined_schema["properties"]

        # Check parameter map
        assert len(param_map) == 1
        assert "id" in param_map
        assert param_map["id"]["location"] == "path"
        assert param_map["id"]["openapi_name"] == "id"

    def test_combine_schemas_and_map_params_with_collisions(self, collision_route):
        """Test parameter mapping with collisions."""
        combined_schema, param_map = _combine_schemas_and_map_params(collision_route)

        # Check that we have entries for both conflicting parameters
        path_id_key = None
        body_id_key = None

        for key, mapping in param_map.items():
            if mapping["location"] == "path" and mapping["openapi_name"] == "id":
                path_id_key = key
            elif mapping["location"] == "body" and mapping["openapi_name"] == "id":
                body_id_key = key

        assert path_id_key is not None
        assert body_id_key is not None
        assert path_id_key != body_id_key  # Should be different keys

        # Both should exist in schema
        assert path_id_key in combined_schema["properties"]
        assert body_id_key in combined_schema["properties"]

        # Should also have non-conflicting parameters
        assert "name" in param_map
        assert "email" in param_map

    def test_combine_schemas_and_map_params_complex(self, complex_route):
        """Test parameter mapping for complex route."""
        combined_schema, param_map = _combine_schemas_and_map_params(complex_route)

        # Should have all parameters mapped
        actual_locations = {mapping["location"] for mapping in param_map.values()}

        # Should have representatives from each location
        assert "path" in actual_locations
        assert "body" in actual_locations
        # May or may not have query/header depending on whether they're included

        # Check specific mappings
        id_mapping = param_map["id"]
        assert id_mapping["location"] == "path"
        assert id_mapping["openapi_name"] == "id"

        title_mapping = param_map["title"]
        assert title_mapping["location"] == "body"
        assert title_mapping["openapi_name"] == "title"

    def test_replace_ref_with_defs(self):
        """Test replacing $ref with $defs for JSON Schema compatibility."""

        schema_with_ref = {
            "type": "object",
            "properties": {
                "user": {"$ref": "#/components/schemas/User"},
                "items": {
                    "type": "array",
                    "items": {"$ref": "#/components/schemas/Item"},
                },
            },
        }

        # Use our recursive replacement approach
        result = _replace_ref_with_defs(schema_with_ref)

        assert result["properties"]["user"]["$ref"] == "#/$defs/User"
        assert result["properties"]["items"]["items"]["$ref"] == "#/$defs/Item"

    def test_replace_ref_with_defs_nested(self):
        """Test replacing $ref in deeply nested structures."""

        nested_schema = {
            "type": "object",
            "properties": {
                "data": {
                    "type": "object",
                    "properties": {
                        "nested": {"$ref": "#/components/schemas/Nested"},
                    },
                },
                "items": {
                    "type": "array",
                    "items": {
                        "type": "object",
                        "properties": {
                            "ref_prop": {"$ref": "#/components/schemas/RefProp"},
                        },
                    },
                },
            },
        }

        # Use our recursive replacement approach
        result = _replace_ref_with_defs(nested_schema)

        # Check nested object property
        nested_prop = result["properties"]["data"]["properties"]["nested"]
        assert nested_prop["$ref"] == "#/$defs/Nested"

        # Check array item property
        array_item_prop = result["properties"]["items"]["items"]["properties"][
            "ref_prop"
        ]
        assert array_item_prop["$ref"] == "#/$defs/RefProp"

    def test_replace_ref_with_defs_in_additional_properties(self):
        """Test replacing $ref deeply in 'additionalProperties'."""

        add_props_schema = {
            "description": "An invoice with a fixed header and a flexible set of line items.",
            "type": "object",
            "properties": {
                "invoice_number": {
                    "type": "string",
                    "description": "The unique identifier for the invoice.",
                },
                "customer_name": {
                    "type": "string",
                    "description": "The name of the customer.",
                },
                "total_amount": {
                    "type": "number",
                    "description": "The total amount of the invoice.",
                },
            },
            "required": ["invoice_number", "customer_name", "total_amount"],
            "additionalProperties": {"$ref": "#/components/schemas/Link"},
        }

        # Use our recursive replacement approach
        result = _replace_ref_with_defs(add_props_schema)

        # Check additional properties
        add_props = result["additionalProperties"]
        assert add_props["$ref"] == "#/$defs/Link"

    def test_replace_ref_with_defs_with_bool_additional_properties(self):
        """Test replacing a bool 'additionalProperties'."""

        add_props_schema = {
            "description": "An invoice with a fixed header and a flexible set of line items.",
            "type": "object",
            "properties": {
                "invoice_number": {
                    "type": "string",
                    "description": "The unique identifier for the invoice.",
                },
                "customer_name": {
                    "type": "string",
                    "description": "The name of the customer.",
                },
                "total_amount": {
                    "type": "number",
                    "description": "The total amount of the invoice.",
                },
            },
            "required": ["invoice_number", "customer_name", "total_amount"],
            "additionalProperties": False,
        }

        # Use our recursive replacement approach
        result = _replace_ref_with_defs(add_props_schema)

        # Check additional properties
        add_props = result["additionalProperties"]
        assert add_props is False

    def test_replace_ref_with_defs_with_inner_schema_additional_properties(self):
        """Test replacing a inner schema 'additionalProperties'."""

        add_props_schema = {
            "description": "An invoice with a fixed header and a flexible set of line items.",
            "type": "object",
            "properties": {
                "invoice_number": {
                    "type": "string",
                    "description": "The unique identifier for the invoice.",
                },
                "customer_name": {
                    "type": "string",
                    "description": "The name of the customer.",
                },
                "total_amount": {
                    "type": "number",
                    "description": "The total amount of the invoice.",
                },
            },
            "required": ["invoice_number", "customer_name", "total_amount"],
            "additionalProperties": {
                "type": "integer",
                "format": "int32",
                "description": "The total amount of the invoice.",
            },
        }

        # Use our recursive replacement approach
        result = _replace_ref_with_defs(add_props_schema)

        # Check additional properties
        add_props = result["additionalProperties"]
        assert add_props == {
            "type": "integer",
            "format": "int32",
            "description": "The total amount of the invoice.",
        }

    def test_parameter_collision_suffixing_logic(self):
        """Test the specific logic for parameter collision suffixing."""
        # Create a route that would definitely cause collisions
        route = HTTPRoute(
            path="/test/{id}",
            method="POST",
            operation_id="test_collision",
            parameters=[
                ParameterInfo(
                    name="id", location="path", required=True, schema={"type": "string"}
                ),
                ParameterInfo(
                    name="name",
                    location="query",
                    required=False,
                    schema={"type": "string"},
                ),
                ParameterInfo(
                    name="name",
                    location="header",
                    required=False,
                    schema={"type": "string"},
                ),
            ],
            request_body=RequestBodyInfo(
                required=True,
                content_schema={
                    "application/json": {
                        "type": "object",
                        "properties": {
                            "id": {"type": "integer"},
                            "name": {"type": "string"},
                            "description": {"type": "string"},
                        },
                    }
                },
            ),
        )

        combined_schema, param_map = _combine_schemas_and_map_params(route)

        # Check that all parameters are included with unique keys
        param_keys = list(param_map.keys())
        assert len(param_keys) == len(set(param_keys))  # All keys should be unique

        # Should have some form of id and name parameters
        id_keys = [key for key in param_keys if "id" in key]
        name_keys = [key for key in param_keys if "name" in key]

        assert len(id_keys) >= 2  # Path id and body id
        assert len(name_keys) >= 3  # Query name, header name, and body name

        # Check that locations are correctly mapped
        path_params = [
            key for key, mapping in param_map.items() if mapping["location"] == "path"
        ]
        query_params = [
            key for key, mapping in param_map.items() if mapping["location"] == "query"
        ]
        header_params = [
            key for key, mapping in param_map.items() if mapping["location"] == "header"
        ]
        body_params = [
            key for key, mapping in param_map.items() if mapping["location"] == "body"
        ]

        assert len(path_params) == 1
        assert len(query_params) == 1
        assert len(header_params) == 1
        assert len(body_params) >= 3  # id, name, description from body


class TestEdgeCases:
    """Test edge cases in schema processing."""

    def test_empty_route(self):
        """Test schema processing with empty route."""
        empty_route = HTTPRoute(
            path="/empty",
            method="GET",
            operation_id="empty_op",
            parameters=[],
        )

        combined_schema = _combine_schemas(empty_route)

        assert combined_schema["type"] == "object"
        assert combined_schema["properties"] == {}
        assert combined_schema.get("required", []) == []

    def test_route_without_request_body(self):
        """Test route with only parameters, no request body."""
        route = HTTPRoute(
            path="/test/{id}",
            method="GET",
            operation_id="test_get",
            parameters=[
                ParameterInfo(
                    name="id", location="path", required=True, schema={"type": "string"}
                ),
                ParameterInfo(
                    name="filter",
                    location="query",
                    required=False,
                    schema={"type": "string"},
                ),
            ],
        )

        combined_schema, param_map = _combine_schemas_and_map_params(route)

        assert "id" in combined_schema["properties"]
        assert "filter" in combined_schema["properties"]
        assert len(param_map) == 2

    def test_route_with_only_request_body(self):
        """Test route with only request body, no parameters."""
        route = HTTPRoute(
            path="/create",
            method="POST",
            operation_id="create_item",
            parameters=[],
            request_body=RequestBodyInfo(
                required=True,
                content_schema={
                    "application/json": {
                        "type": "object",
                        "properties": {
                            "name": {"type": "string"},
                            "description": {"type": "string"},
                        },
                        "required": ["name"],
                    }
                },
            ),
        )

        combined_schema, param_map = _combine_schemas_and_map_params(route)

        assert "name" in combined_schema["properties"]
        assert "description" in combined_schema["properties"]
        assert "name" in combined_schema["required"]
        assert len(param_map) == 2

    def test_parameter_without_schema(self):
        """Test handling parameters without schema."""
        # Use minimal schema to avoid validation error
        route = HTTPRoute(
            path="/test",
            method="GET",
            operation_id="test_no_schema",
            parameters=[
                ParameterInfo(
                    name="param1", location="query", required=False, schema={}
                ),  # Empty schema
            ],
        )

        combined_schema, param_map = _combine_schemas_and_map_params(route)

        # Should handle gracefully
        assert combined_schema["type"] == "object"
        assert isinstance(param_map, dict)

    def test_request_body_multiple_content_types(self):
        """Test request body with multiple content types."""
        route = HTTPRoute(
            path="/upload",
            method="POST",
            operation_id="upload_file",
            request_body=RequestBodyInfo(
                required=True,
                content_schema={
                    "application/json": {
                        "type": "object",
                        "properties": {"metadata": {"type": "string"}},
                    },
                    "multipart/form-data": {
                        "type": "object",
                        "properties": {"file": {"type": "string", "format": "binary"}},
                    },
                },
            ),
        )

        combined_schema, param_map = _combine_schemas_and_map_params(route)

        # Should use the first content type found
        properties = combined_schema["properties"]
        assert (
            len(properties) > 0
        )  # Should have some properties from one of the content types

    def test_oneof_reference_dereferenced(self):
        """Test that schemas referenced in oneOf are preserved and unused defs pruned."""

        schema = {
            "type": "object",
            "properties": {"data": {"oneOf": [{"$ref": "#/$defs/TestSchema"}]}},
            "$defs": {
                "TestSchema": {"type": "string"},
                "UnusedSchema": {"type": "number"},
            },
        }

        result = compress_schema(schema)

        # UnusedSchema should be pruned, TestSchema should be kept
        assert "UnusedSchema" not in result.get("$defs", {})
        assert result["$defs"]["TestSchema"] == {"type": "string"}

        # $ref should be preserved in oneOf
        assert result["properties"]["data"]["oneOf"] == [{"$ref": "#/$defs/TestSchema"}]

    def test_anyof_reference_dereferenced(self):
        """Test that schemas referenced in anyOf are preserved and unused defs pruned."""

        schema = {
            "type": "object",
            "properties": {"data": {"anyOf": [{"$ref": "#/$defs/TestSchema"}]}},
            "$defs": {
                "TestSchema": {"type": "string"},
                "UnusedSchema": {"type": "number"},
            },
        }

        result = compress_schema(schema)

        # UnusedSchema should be pruned, TestSchema should be kept
        assert "UnusedSchema" not in result.get("$defs", {})
        assert result["$defs"]["TestSchema"] == {"type": "string"}

        # $ref should be preserved in anyOf
        assert result["properties"]["data"]["anyOf"] == [{"$ref": "#/$defs/TestSchema"}]

    def test_allof_reference_dereferenced(self):
        """Test that schemas referenced in allOf are preserved and unused defs pruned."""

        schema = {
            "type": "object",
            "properties": {"data": {"allOf": [{"$ref": "#/$defs/TestSchema"}]}},
            "$defs": {
                "TestSchema": {"type": "string"},
                "UnusedSchema": {"type": "number"},
            },
        }

        result = compress_schema(schema)

        # UnusedSchema should be pruned, TestSchema should be kept
        assert "UnusedSchema" not in result.get("$defs", {})
        assert result["$defs"]["TestSchema"] == {"type": "string"}

        # $ref should be preserved in allOf
        assert result["properties"]["data"]["allOf"] == [{"$ref": "#/$defs/TestSchema"}]


class TestExtractOutputSchema:
    """Test output schema extraction from a route's success responses."""

    invitation_schema: dict[str, Any] = {
        "type": "object",
        "properties": {"id": {"type": "integer"}},
    }

    @pytest.fixture
    def invitation(self) -> ResponseInfo:
        return ResponseInfo(
            description="Invitation created",
            content_schema={"application/json": self.invitation_schema},
        )

    @pytest.mark.parametrize(
        "bodiless_code", ["200", "202", "204", "2XX"], ids=lambda code: f"with-{code}"
    )
    def test_bodiless_success_response_next_to_json_success(
        self, invitation: ResponseInfo, bodiless_code: str
    ):
        responses = {
            "201": invitation,
            bodiless_code: ResponseInfo(description="No content"),
        }

        assert extract_output_schema_from_responses(responses) is None

    def test_only_bodiless_success_response(self):
        responses = {"204": ResponseInfo(description="No content")}

        assert extract_output_schema_from_responses(responses) is None

    @pytest.mark.parametrize("bodiless_code", ["302", "404", "default"])
    def test_bodiless_non_success_response_is_ignored(
        self, invitation: ResponseInfo, bodiless_code: str
    ):
        responses = {
            "200": invitation,
            bodiless_code: ResponseInfo(description="Not a success"),
        }

        assert extract_output_schema_from_responses(responses) == self.invitation_schema

    def test_json_success_responses(self, invitation: ResponseInfo):
        responses = {"200": invitation, "201": invitation}

        assert extract_output_schema_from_responses(responses) == self.invitation_schema


# A pointer into a component, next to a component named like its last segment.
PET_STATUS_DEFS: dict[str, Any] = {
    "Pet": {
        "type": "object",
        "properties": {"status": {"type": "string", "enum": ["a", "b"]}},
    },
    "status": {"type": "integer"},
}


def test_request_defs_keep_the_component_a_pointer_reaches_into():
    route = HTTPRoute(
        path="/pets",
        method="POST",
        request_body=RequestBodyInfo(
            required=True,
            content_schema={
                "application/json": {
                    "type": "object",
                    "properties": {"status": {"$ref": "#/$defs/Pet/properties/status"}},
                }
            },
        ),
        request_schemas=PET_STATUS_DEFS,
    )

    schema, _ = _combine_schemas_and_map_params(route)

    assert set(schema["$defs"]) == {"Pet"}


def test_output_schema_does_not_inline_a_component_named_like_the_pointer_tail():
    responses = {
        "200": ResponseInfo(
            description="ok",
            content_schema={
                "application/json": {"$ref": "#/$defs/Pet/properties/status"}
            },
        )
    }

    schema = extract_output_schema_from_responses(responses, PET_STATUS_DEFS, "3.1.0")

    assert schema is not None
    assert schema["properties"]["result"] == {"$ref": "#/$defs/Pet/properties/status"}


class TestReplaceRefWithDefsPropertyNamedRef:
    """A property literally named `$ref` is a property, not a JSON Reference."""

    def test_property_named_ref_keeps_sibling_refs_rewritten(self):
        schema = {
            "type": "object",
            "properties": {
                "$ref": {"type": "string"},
                "user": {"$ref": "#/components/schemas/User"},
            },
            "$defs": {"User": {"type": "object"}},
        }

        result = _replace_ref_with_defs(schema)

        assert result == {
            "type": "object",
            "properties": {
                "$ref": {"type": "string"},
                "user": {"$ref": "#/$defs/User"},
            },
            "$defs": {"User": {"type": "object"}},
        }

    def test_property_named_ref_beside_property_named_any_of(self):
        schema = {
            "type": "object",
            "properties": {
                "$ref": {"type": "string"},
                "anyOf": {"type": "string"},
            },
        }

        assert _replace_ref_with_defs(schema) == schema

    def test_property_named_ref_whose_schema_is_a_reference(self):
        schema = {
            "type": "object",
            "properties": {
                "$ref": {"$ref": "#/components/schemas/Target"},
                "other": {"$ref": "#/components/schemas/Other"},
            },
        }

        result = _replace_ref_with_defs(schema)

        assert result["properties"]["$ref"] == {"$ref": "#/$defs/Target"}
        assert result["properties"]["other"] == {"$ref": "#/$defs/Other"}

    def test_property_named_ref_with_nested_object_schema(self):
        schema = {
            "type": "object",
            "properties": {
                "$ref": {
                    "type": "object",
                    "properties": {
                        "inner": {"$ref": "#/components/schemas/Inner"},
                        "$ref": {"$ref": "#/components/schemas/Nested"},
                    },
                },
                "items": {
                    "type": "array",
                    "items": {"$ref": "#/components/schemas/Item"},
                },
            },
        }

        result = _replace_ref_with_defs(schema)

        nested = result["properties"]["$ref"]["properties"]
        assert nested["inner"] == {"$ref": "#/$defs/Inner"}
        assert nested["$ref"] == {"$ref": "#/$defs/Nested"}
        assert result["properties"]["items"]["items"] == {"$ref": "#/$defs/Item"}

    def test_normal_ref_resolution_unchanged(self):
        schema = {
            "$ref": "#/components/schemas/Root",
            "properties": {
                "user": {"$ref": "#/components/schemas/User"},
            },
        }

        result = _replace_ref_with_defs(schema)

        assert result["$ref"] == "#/$defs/Root"
        assert result["properties"]["user"] == {"$ref": "#/$defs/User"}

    def test_properties_that_are_themselves_a_reference_still_rewritten(self):
        schema = {
            "type": "object",
            "properties": {"$ref": "#/components/schemas/ObjectFoo"},
        }

        result = _replace_ref_with_defs(schema)

        assert result["properties"] == {"$ref": "#/$defs/ObjectFoo"}
