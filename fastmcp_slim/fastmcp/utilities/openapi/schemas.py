"""Schema manipulation utilities for OpenAPI operations."""

import re
from collections import Counter
from collections.abc import Iterator
from typing import Any
from urllib.parse import unquote

from fastmcp.utilities.json_schema import (
    _SUBSCHEMA_LIST_KEYS,
    _SUBSCHEMA_MAP_KEYS,
    _SUBSCHEMA_VALUE_KEYS,
    _copy_schema,
    ref_target_name,
)
from fastmcp.utilities.json_schema_type import _json_values_equal
from fastmcp.utilities.logging import get_logger

from .json_schema_converter import (
    _scope_schemas,
    convert_openapi_schema_to_json_schema,
    resolve_definition_pointer,
)
from .models import HTTPRoute, JsonSchema, ResponseInfo

logger = get_logger(__name__)


def clean_schema_for_display(schema: JsonSchema | None) -> JsonSchema | None:
    """
    Clean up a schema dictionary for display by removing internal/complex fields.
    """
    if not schema or not isinstance(schema, dict):
        return schema

    # Make a copy to avoid modifying the input schema
    cleaned = schema.copy()

    # Fields commonly removed for simpler display to LLMs or users
    fields_to_remove = [
        "allOf",
        "anyOf",
        "oneOf",
        "not",  # Composition keywords
        "nullable",  # Handled by type unions usually
        "discriminator",
        "readOnly",
        "writeOnly",
        "deprecated",
        "xml",
        "externalDocs",
        # Can be verbose, maybe remove based on flag?
        # "pattern", "minLength", "maxLength",
        # "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum",
        # "multipleOf", "minItems", "maxItems", "uniqueItems",
        # "minProperties", "maxProperties"
    ]

    for field in fields_to_remove:
        if field in cleaned:
            cleaned.pop(field)

    # Recursively clean properties and items
    if "properties" in cleaned:
        cleaned["properties"] = {
            k: clean_schema_for_display(v) for k, v in cleaned["properties"].items()
        }
        # Remove properties section if empty after cleaning
        if not cleaned["properties"]:
            cleaned.pop("properties")

    if "items" in cleaned:
        cleaned["items"] = clean_schema_for_display(cleaned["items"])
        # Remove items section if empty after cleaning
        if not cleaned["items"]:
            cleaned.pop("items")

    if "additionalProperties" in cleaned:
        # Often verbose, can be simplified
        if isinstance(cleaned["additionalProperties"], dict):
            cleaned["additionalProperties"] = clean_schema_for_display(
                cleaned["additionalProperties"]
            )
        elif cleaned["additionalProperties"] is True:
            # Maybe keep 'true' or represent as 'Allows additional properties' text?
            pass  # Keep simple boolean for now

    return cleaned


# Keywords whose value is a single subschema
_SUBSCHEMA_KEYWORDS = (
    "propertyNames",
    "contentSchema",
    "not",
    "if",
    "then",
    "else",
    "contains",
    "unevaluatedItems",
    "unevaluatedProperties",
)


def _ref_component_name(ref: str) -> str | None:
    """Return the component schema a local `$ref` points into, if any.

    The name is the decoded segment after `#/$defs/` or
    `#/components/schemas/`, so `#/$defs/Pet/properties/status` needs the
    `Pet` definition and `#/$defs/a~1b` needs `a/b`.
    """
    if not ref.startswith("#/"):
        return None
    return ref_target_name(ref, roots=(("$defs",), ("components", "schemas")))


def _replace_ref_with_defs(
    info: dict[str, Any], description: str | None = None
) -> dict[str, Any]:
    """
    Replace openapi $ref with jsonschema $defs recursively.

    Examples:
    - {"type": "object", "properties": {"$ref": "#/components/schemas/..."}}
    - {"type": "object", "additionalProperties": {"$ref": "#/components/schemas/..."}, "properties": {...}}
    - {"$ref": "#/components/schemas/..."}
    - {"items": {"$ref": "#/components/schemas/..."}}
    - {"anyOf": [{"$ref": "#/components/schemas/..."}]}
    - {"allOf": [{"$ref": "#/components/schemas/..."}]}
    - {"oneOf": [{"$ref": "#/components/schemas/..."}]}

    Args:
        info: dict[str, Any]
        description: str | None

    Returns:
        dict[str, Any]
    """
    schema = info.copy()
    if ref_path := schema.get("$ref"):
        if isinstance(ref_path, str):
            if ref_path.startswith("#/components/schemas/"):
                # Keep the whole pointer: one into a component, such as
                # #/components/schemas/Pet/properties/status, has the same path
                # under $defs.
                pointer = ref_path.removeprefix("#/components/schemas/")
                schema["$ref"] = f"#/$defs/{pointer}"
            elif not ref_path.startswith("#/"):
                raise ValueError(
                    f"External or non-local reference not supported: {ref_path}. "
                    f"FastMCP only supports local schema references starting with '#/'. "
                    f"Please include all schema definitions within the OpenAPI document."
                )
    if properties := schema.get("properties"):
        # A string `$ref` directly under `properties` is a reference standing in
        # for the properties map. A property merely *named* `$ref` holds a
        # schema, so it must be rewritten like any other property.
        if isinstance(properties.get("$ref"), str):
            schema["properties"] = _replace_ref_with_defs(properties)
        else:
            schema["properties"] = {
                prop_name: _replace_ref_with_defs(prop_schema)
                for prop_name, prop_schema in properties.items()
            }
    if item_schema := schema.get("items"):
        schema["items"] = _replace_ref_with_defs(item_schema)
    if "prefixItems" in schema:
        schema["prefixItems"] = [
            _replace_ref_with_defs(item) if isinstance(item, dict) else item
            for item in schema["prefixItems"]
        ]
    for section in ["anyOf", "allOf", "oneOf"]:
        if section in schema:
            schema[section] = [_replace_ref_with_defs(item) for item in schema[section]]
    if additionalProperties := schema.get("additionalProperties"):
        if not isinstance(additionalProperties, bool):
            schema["additionalProperties"] = _replace_ref_with_defs(
                additionalProperties
            )
    # Handle single-schema keywords
    for keyword in _SUBSCHEMA_KEYWORDS:
        if isinstance(schema.get(keyword), dict):
            schema[keyword] = _replace_ref_with_defs(schema[keyword])
    # Handle patternProperties and dependentSchemas
    for keyword in ("patternProperties", "dependentSchemas"):
        if isinstance(schema.get(keyword), dict):
            schema[keyword] = {
                name: _replace_ref_with_defs(subschema)
                if isinstance(subschema, dict)
                else subschema
                for name, subschema in schema[keyword].items()
            }
    if info.get("description", description) and not schema.get("description"):
        schema["description"] = description
    return schema


def _make_optional_parameter_nullable(schema: dict[str, Any]) -> dict[str, Any]:
    """
    Make an optional parameter schema nullable to allow None values.

    For optional parameters, we need to allow null values in addition to the
    specified type to handle cases where None is passed for optional parameters.
    """
    # If schema already has multiple types or is already nullable, don't modify
    if "anyOf" in schema or "oneOf" in schema or "allOf" in schema:
        return schema

    # If it's already nullable (type includes null), don't modify
    if isinstance(schema.get("type"), list) and "null" in schema["type"]:
        return schema

    # Create a new schema that allows null in addition to the original type
    if "type" in schema:
        original_type = schema["type"]
        if isinstance(original_type, str):
            # Handle different types appropriately
            if original_type in ("array", "object"):
                # For complex types (array/object), preserve the full structure
                # and allow null as an alternative
                if original_type == "array" and "items" in schema:
                    # Array with items - preserve items in anyOf branch
                    array_schema = schema.copy()
                    top_level_fields = ["default", "description", "title", "example"]
                    nullable_schema = {}

                    # Move top-level fields to the root
                    for field in top_level_fields:
                        if field in array_schema:
                            nullable_schema[field] = array_schema.pop(field)

                    nullable_schema["anyOf"] = [array_schema, {"type": "null"}]
                    return nullable_schema

                elif original_type == "object" and "properties" in schema:
                    # Object with properties - preserve properties in anyOf branch
                    object_schema = schema.copy()
                    top_level_fields = ["default", "description", "title", "example"]
                    nullable_schema = {}

                    # Move top-level fields to the root
                    for field in top_level_fields:
                        if field in object_schema:
                            nullable_schema[field] = object_schema.pop(field)

                    nullable_schema["anyOf"] = [object_schema, {"type": "null"}]
                    return nullable_schema
                else:
                    # Simple object/array without items/properties
                    nullable_schema = {}
                    original_schema = schema.copy()
                    top_level_fields = ["default", "description", "title", "example"]

                    for field in top_level_fields:
                        if field in original_schema:
                            nullable_schema[field] = original_schema.pop(field)

                    nullable_schema["anyOf"] = [original_schema, {"type": "null"}]
                    return nullable_schema
            else:
                # Simple types (string, integer, number, boolean)
                top_level_fields = ["default", "description", "title", "example"]
                nullable_schema = {}
                original_schema = schema.copy()

                for field in top_level_fields:
                    if field in original_schema:
                        nullable_schema[field] = original_schema.pop(field)

                nullable_schema["anyOf"] = [original_schema, {"type": "null"}]
                return nullable_schema

    return schema


_MAX_COMPOSITION_MEMBERS = 100_000


def _allof_members(
    schema: dict[str, Any],
    schema_defs: dict[str, Any],
    resolving: set[str] | None = None,
) -> list[dict[str, Any]]:
    """Collect local composition members, reusing shared definition results."""
    cached: dict[int, tuple[dict[str, Any], list[dict[str, Any]], frozenset[str]]] = {}
    active: set[tuple[int, frozenset[str]]] = set()
    retained = 0
    visits = 0
    merged = 0

    def collect(
        node: dict[str, Any], refs: set[str]
    ) -> tuple[list[dict[str, Any]], frozenset[str], bool]:
        nonlocal retained, visits, merged
        visits += 1
        if visits > _MAX_COMPOSITION_MEMBERS:
            raise ValueError("Schema composition has too many visited members")
        identity = id(node)
        context = (identity, frozenset(refs))
        if context in active:
            return [node], frozenset(), True
        cached_entry = cached.get(identity)
        if cached_entry is not None and not refs.intersection(cached_entry[2]):
            return cached_entry[1], cached_entry[2], False
        active.add(context)
        members: dict[int, dict[str, Any]] = {}
        dependencies: set[str] = set()
        contextual = False

        def append(items: list[dict[str, Any]]) -> None:
            nonlocal merged
            merged += len(items)
            if merged > _MAX_COMPOSITION_MEMBERS:
                raise ValueError("Schema composition has too many merged members")
            # Preserve the last occurrence's position, which determines the
            # existing property merge order when definitions share a field.
            for item in items:
                key = id(item)
                members.pop(key, None)
                members[key] = item

        ref = node.get("$ref")
        referenced = None
        name = ""
        if isinstance(ref, str):
            for prefix in ("#/$defs/", "#/components/schemas/"):
                if ref.startswith(prefix):
                    name = ref.removeprefix(prefix)
                    dependencies.add(name)
                    referenced = (
                        resolve_definition_pointer(schema_defs, name)
                        if name not in refs
                        else None
                    )
                    contextual |= name in refs
                    break
        children: list[tuple[dict[str, Any], set[str]]] = []
        trailing: list[dict[str, Any]] = []
        if isinstance(referenced, dict):
            children.append((referenced, refs | {name}))
            siblings = {key: value for key, value in node.items() if key != "$ref"}
            if siblings:
                children.append((siblings, refs))
        elif isinstance(node.get("allOf"), list):
            children.extend(
                (member, refs) for member in node["allOf"] if isinstance(member, dict)
            )
            siblings = {key: value for key, value in node.items() if key != "allOf"}
            if siblings:
                trailing.append(siblings)
        else:
            trailing.append(node)
        for child, child_refs in children:
            items, child_dependencies, child_contextual = collect(child, child_refs)
            merged += len(child_dependencies)
            append(items)
            dependencies.update(child_dependencies)
            contextual |= child_contextual
        append(trailing)
        active.remove(context)
        result = list(members.values())
        dependency_names = frozenset(dependencies)
        retained += len(result) + len(dependency_names)
        if retained > _MAX_COMPOSITION_MEMBERS:
            raise ValueError("Schema composition has too many collected members")
        # A cycle cut depends on this traversal's ancestors. Only reuse complete
        # results, and only when none of their references is currently active.
        if not contextual:
            cached[identity] = (node, result, dependency_names)
        return result, dependency_names, contextual

    return collect(schema, resolving or set())[0]


# Keywords the properties/required merge represents, or that only annotate.
# A discriminator is carried through and expanded by
# _flatten_discriminator_subtypes, which also accounts for its oneOf.
_MERGEABLE_OBJECT_KEYWORDS = frozenset(
    {
        "type",
        "properties",
        "required",
        "title",
        "description",
        "example",
        "examples",
        "deprecated",
        "discriminator",
        "oneOf",
    }
)


def _is_mergeable_object(schema: dict[str, Any]) -> bool:
    """Whether flattening *schema* into ``properties``/``required`` loses nothing.

    Only keywords the merge fully represents are allowed; any other constraint
    (``anyOf``, ``not``, ``patternProperties``, ``additionalProperties``, ...)
    would vanish from the merged schema, so the ``$ref`` is kept instead. A
    ``oneOf`` is representable only beside a discriminator mapping, whose
    subtype fields are flattened in afterwards.
    """
    if schema.get("type", "object") != "object":
        return False
    if not set(schema) <= _MERGEABLE_OBJECT_KEYWORDS:
        return False
    if "oneOf" in schema:
        discriminator = schema.get("discriminator")
        return (
            isinstance(discriminator, dict)
            and isinstance(discriminator.get("propertyName"), str)
            and isinstance(discriminator.get("mapping"), dict)
        )
    return True


def _ref_is_mergeable_object(
    schema: dict[str, Any], schema_defs: dict[str, Any]
) -> bool:
    """Whether *schema*'s ``$ref`` (if any) can be dropped by a property merge."""
    if "$ref" not in schema:
        return True
    return all(
        _is_mergeable_object(member)
        for member in _allof_members({"$ref": schema["$ref"]}, schema_defs)
    )


def _json_body_accepts_extra_properties(route: HTTPRoute) -> bool:
    """Whether arguments outside the parameter map belong in the JSON body.

    True for a JSON body flattened into one argument per property whose own
    schema allows `additionalProperties` (as `true` or as a schema). Extra
    fields allowed only by a referenced or composed schema are not covered.
    """
    request_body = route.request_body
    if request_body is None or not request_body.content_schema:
        return False
    content_type = next(iter(request_body.content_schema))
    media_type = content_type.split(";")[0].strip().lower()
    if media_type != "application/json" and not media_type.endswith("+json"):
        return False
    body_schema = request_body.content_schema[content_type]
    if not isinstance(body_schema, dict) or not body_schema.get("properties"):
        return False
    if not _ref_is_mergeable_object(body_schema, route.request_schemas):
        return False
    extra = body_schema.get("additionalProperties")
    return extra is True or isinstance(extra, dict)


def _discriminator_target_name(target: str) -> str | None:
    """Resolve a ``discriminator.mapping`` value to a local schema name.

    Mapping values hold "schema names or references", so a bare ``"Cat"`` means
    the ``Cat`` component just as ``"#/components/schemas/Cat"`` does. Anything
    else — a remote URL, a pointer outside the component schemas — has no local
    definition to flatten.
    """
    for prefix in ("#/$defs/", "#/components/schemas/"):
        if target.startswith(prefix):
            return target.removeprefix(prefix) or None
    if target.startswith("#") or "/" in target:
        return None
    return target or None


def _with_implicit_discriminator_mappings(
    schema_defs: dict[str, Any],
) -> dict[str, Any]:
    """Spell out the implicit ``discriminator.mapping`` of each component schema.

    ``mapping`` is optional: a component that composes a discriminated parent
    through ``allOf`` is selected by its own schema name (``petType: Dog``
    means ``#/components/schemas/Dog``). Writing those entries into the mapping
    lets every later step treat implicit and explicit mappings alike. Explicit
    entries win, and a schema an explicit entry already targets gets no second
    implicit value.
    """
    children: dict[str, list[str]] = {}
    for name, def_schema in schema_defs.items():
        members = def_schema.get("allOf") if isinstance(def_schema, dict) else None
        if not isinstance(members, list):
            continue
        for member in members:
            ref = member.get("$ref") if isinstance(member, dict) else None
            parent = _discriminator_target_name(ref) if isinstance(ref, str) else None
            if parent and parent != name and name not in children.get(parent, []):
                children.setdefault(parent, []).append(name)

    completed = dict(schema_defs)
    for parent, child_names in children.items():
        parent_schema = schema_defs.get(parent)
        if not isinstance(parent_schema, dict):
            continue
        discriminator = parent_schema.get("discriminator")
        if not isinstance(discriminator, dict) or not isinstance(
            discriminator.get("propertyName"), str
        ):
            continue
        explicit = discriminator.get("mapping")
        if explicit is None:
            explicit = {}
        elif not isinstance(explicit, dict):
            continue
        targeted = {
            _discriminator_target_name(target)
            for target in explicit.values()
            if isinstance(target, str)
        }
        implicit = {
            child: f"#/components/schemas/{child}"
            for child in child_names
            if child not in explicit and child not in targeted
        }
        if not implicit:
            continue
        completed[parent] = {
            **parent_schema,
            "discriminator": {**discriminator, "mapping": {**explicit, **implicit}},
        }
    return completed


def _flatten_discriminator_subtypes(
    schema: dict[str, Any],
    schema_defs: dict[str, Any],
) -> dict[str, Any] | None:
    """Flatten the subtypes named by an OpenAPI ``discriminator.mapping``.

    A parent schema carrying a discriminator describes its children only
    through ``mapping``, so the child fields are unreachable from the parent's
    own ``properties``. Rather than emitting a branch per subtype, the fields
    are merged in as optional and the variants are spelled out on the
    discriminator property's description. Top-level ``oneOf`` is filled in
    poorly by LLM tool-calling APIs, and the upstream API remains the real
    validator either way: a field from the wrong variant is rejected there
    rather than locally.

    Only the mapping on *schema* itself is expanded. A subtype carrying its own
    discriminator is left alone, which also keeps the parent/child reference
    cycle from recursing.

    Returns replacement ``properties`` for *schema*, or None when there is no
    usable discriminator mapping to flatten.
    """
    discriminator = schema.get("discriminator")
    if not isinstance(discriminator, dict):
        return None

    property_name = discriminator.get("propertyName")
    mapping = discriminator.get("mapping")
    if not isinstance(property_name, str) or not isinstance(mapping, dict):
        return None

    own_props = schema.get("properties", {})
    # Variants that disagree about a property are unioned rather than resolved:
    # keeping whichever came first would advertise one variant's constraint
    # (a `const` tag, say) while claiming to accept all of them.
    alternatives: dict[str, list[Any]] = {}
    values: list[str] = []
    variants: list[str] = []

    for value, target in mapping.items():
        if not isinstance(target, str):
            continue

        name = _discriminator_target_name(target)
        subtype = schema_defs.get(name) if name else None
        if not isinstance(subtype, dict):
            continue

        # Fields the parent already declares are shared, not variant-specific.
        variant_fields: list[str] = []
        for member in _allof_members(subtype, schema_defs):
            for prop_name, prop_schema in member.get("properties", {}).items():
                if prop_name in own_props:
                    continue
                if prop_name not in variant_fields:
                    variant_fields.append(prop_name)
                seen = alternatives.setdefault(prop_name, [])
                if prop_schema not in seen:
                    seen.append(prop_schema)

        values.append(repr(value))
        if variant_fields:
            variants.append(f"{value!r} uses {', '.join(variant_fields)}")

    # Every resolved variant is a legal tag even when it adds no fields of its
    # own, so the accepted values are worth advertising on their own.
    if not values:
        return None

    subtype_props = {
        prop_name: schemas[0] if len(schemas) == 1 else {"anyOf": schemas}
        for prop_name, schemas in alternatives.items()
    }
    properties = {**own_props, **subtype_props}

    note = f"Selects the variant. Accepted values: {', '.join(values)}."
    if variants:
        note += (
            f" {'; '.join(variants)}."
            " Send only the fields belonging to the selected variant."
        )

    # A discriminator names a property of the payload, so give it a schema even
    # when the parent left it undeclared — it is otherwise required and unusable.
    tag_schema = properties.get(property_name)
    if not isinstance(tag_schema, dict):
        tag_schema = {"type": "string"}
    existing = tag_schema.get("description")
    properties[property_name] = {
        **tag_schema,
        "description": f"{existing} {note}" if existing else note,
    }

    return properties


def _flatten_discriminator_definition(schema: Any, schema_defs: dict[str, Any]) -> Any:
    """Return a copy of *schema* with its discriminator subtypes flattened in.

    A parent with ``oneOf`` or ``anyOf`` already references its subtypes, so
    it is returned unchanged.
    """
    if not isinstance(schema, dict) or "oneOf" in schema or "anyOf" in schema:
        return schema
    flattened_props = _flatten_discriminator_subtypes(schema, schema_defs)
    if flattened_props is None:
        return schema
    flattened = {k: v for k, v in schema.items() if k != "discriminator"}
    flattened["properties"] = flattened_props
    return flattened


def _flatten_discriminator_definitions(
    schema_defs: dict[str, Any],
) -> dict[str, Any]:
    """Flatten discriminated parents in *schema_defs*, keeping subtypes exact.

    A parent reached through a ``$ref`` (an envelope property, array items)
    links its subtypes only through the mapping, which is dropped in
    conversion, so its definition gets the subtype fields the same way as the
    body. A subtype composing the parent through ``allOf`` still means "the
    parent's own fields plus mine", so those ``allOf`` references are pointed
    at an unflattened copy; otherwise ``Cat`` would advertise ``Dog``'s fields.
    """
    flattened = {
        name: _flatten_discriminator_definition(def_schema, schema_defs)
        for name, def_schema in schema_defs.items()
    }
    base_refs: dict[str, str] = {}
    for name, def_schema in schema_defs.items():
        if flattened[name] is def_schema:
            continue
        base_name = f"{name}Base"
        while base_name in schema_defs or base_name in flattened:
            base_name += "_"
        flattened[base_name] = {
            k: v for k, v in def_schema.items() if k != "discriminator"
        }
        escaped = base_name.replace("~", "~0").replace("/", "~1")
        base_refs[name] = f"#/$defs/{escaped}"
    if not base_refs:
        return flattened

    def compose_with_base(member: Any) -> Any:
        ref = member.get("$ref") if isinstance(member, dict) else None
        name = _discriminator_target_name(ref) if isinstance(ref, str) else None
        if name not in base_refs:
            return member
        return {**member, "$ref": base_refs[name]}

    for name, def_schema in flattened.items():
        if isinstance(def_schema, dict) and isinstance(def_schema.get("allOf"), list):
            members = [compose_with_base(member) for member in def_schema["allOf"]]
            flattened[name] = {**def_schema, "allOf": members}
    return flattened


def _describe_as_required(
    schema: dict[str, Any], definitions: dict[str, Any]
) -> dict[str, Any]:
    """Return a copy of *schema* whose description says the request body needs it."""
    # A description beside a $ref replaces the target's, so carry that one over.
    described = (
        _scope_schemas({**schema, "$ref": unquote(schema["$ref"])}, definitions)
        if isinstance(schema.get("$ref"), str)
        else [schema]
    )
    existing = next((s["description"] for s in described if s.get("description")), None)
    note = "(Required in the request body)"
    return {**schema, "description": f"{existing} {note}" if existing else note}


def _combine_schemas_and_map_params(
    route: HTTPRoute,
    convert_refs: bool = True,
) -> tuple[dict[str, Any], dict[str, dict[str, str]]]:
    """
    Combines parameter and request body schemas into a single schema.
    Handles parameter name collisions by adding location suffixes.
    Also returns parameter mapping for request director.

    Args:
        route: HTTPRoute object

    Returns:
        Tuple of (combined schema dictionary, parameter mapping)
        Parameter mapping format: {'flat_arg_name': {'location': 'path', 'openapi_name': 'id'}}
    """
    properties = {}
    required = []
    parameter_map = {}  # Track mapping from flat arg names to OpenAPI locations

    # First pass: collect parameter names by location and body properties
    param_names_by_location = {
        "path": set(),
        "query": set(),
        "header": set(),
        "cookie": set(),
    }
    body_schema: dict[str, Any] = {}
    body_props: dict[str, Any] = {}
    body_defs: dict[str, Any] = {}

    for param in route.parameters:
        param_names_by_location[param.location].add(param.name)

    if route.request_body and route.request_body.content_schema:
        content_type = next(iter(route.request_body.content_schema))

        # Convert refs if needed
        if convert_refs:
            body_schema = _replace_ref_with_defs(
                route.request_body.content_schema[content_type]
            )
        else:
            body_schema = route.request_body.content_schema[content_type]
        # The body schema's own $defs resolve its #/$defs/... references
        # alongside the component schemas, so refs inside them are rewritten
        # to #/$defs/... as well.
        body_defs = {
            name: _replace_ref_with_defs(def_schema)
            if isinstance(def_schema, dict)
            else def_schema
            for name, def_schema in (body_schema.get("$defs") or {}).items()
        }

        if route.request_body.description and not body_schema.get("description"):
            body_schema["description"] = route.request_body.description

        # Handle allOf at the top level by merging all schemas. A $ref that
        # sits beside its own properties is merged the same way; there, a
        # property defined by both sides must satisfy both definitions.
        has_all_of = isinstance(body_schema.get("allOf"), list)
        ref_is_object = _ref_is_mergeable_object(body_schema, route.request_schemas)
        has_ref_with_properties = (
            "$ref" in body_schema
            and isinstance(body_schema.get("properties"), dict)
            and ref_is_object
        )
        if has_all_of or has_ref_with_properties:
            merged_props = {}
            merged_required = []

            for sub_schema in _allof_members(body_schema, route.request_schemas):
                # Merge properties
                for prop_name, prop_schema in sub_schema.get("properties", {}).items():
                    if (
                        not has_all_of
                        and prop_name in merged_props
                        and merged_props[prop_name] != prop_schema
                    ):
                        prop_schema = {"allOf": [merged_props[prop_name], prop_schema]}
                    merged_props[prop_name] = prop_schema
                # Merge required fields
                if "required" in sub_schema:
                    merged_required.extend(sub_schema["required"])
                # The referenced schema's discriminator is kept so its subtypes
                # are flattened below; the sibling schema comes last and wins.
                if not has_all_of and isinstance(sub_schema.get("discriminator"), dict):
                    body_schema["discriminator"] = sub_schema["discriminator"]

            # Update body_schema with merged properties
            body_schema["properties"] = merged_props
            if merged_required:
                body_schema["required"] = list(dict.fromkeys(merged_required))
            # The $ref is dropped only when the merge represents the whole
            # referenced schema; otherwise it keeps carrying the target's type.
            body_schema.pop("allOf", None)
            if ref_is_object:
                body_schema.pop("$ref", None)

        # A kept $ref is paired with its siblings through allOf: resolving a
        # $ref that has siblings lets the siblings overwrite the target's keywords.
        # The allOf is built from a copy: with convert_refs=False body_schema is
        # the route's stored schema, and the director reads its $ref at call time
        # to send the whole body.
        if not ref_is_object:
            ref = body_schema["$ref"]
            siblings = {
                keyword: value
                for keyword, value in body_schema.items()
                if keyword != "$ref"
            }
            if not siblings.get("properties"):
                siblings.pop("properties", None)
            body_schema = (
                {"allOf": [{"$ref": ref}, siblings]} if siblings else {"$ref": ref}
            )

        # Merge discriminated subtype fields in as optional. The discriminator
        # itself is dropped: its mapping points at definitions that are pruned
        # from $defs once nothing references them, which would leave the
        # emitted schema with dangling refs.
        flattened_props = _flatten_discriminator_subtypes(
            body_schema, route.request_schemas
        )
        if flattened_props is not None:
            body_schema["properties"] = flattened_props
            body_schema.pop("discriminator", None)

        # A kept $ref still carries constraints the properties cannot express,
        # so the whole schema is exposed as one argument.
        body_props = {} if not ref_is_object else body_schema.get("properties", {})

    # Detect collisions: parameters that exist in multiple non-body locations
    # or between body and path/query/header/cookie.
    all_non_body_params = set()
    for location_params in param_names_by_location.values():
        all_non_body_params.update(location_params)

    body_param_names = set(body_props.keys())
    body_param_name = "body"
    if route.request_body and route.request_body.content_schema and not body_props:
        # Whole-body arguments participate in collision detection too. References
        # keep the name "body"; other schemas use their normalized title.
        if "$ref" not in body_schema:
            body_param_name = re.sub(
                r"[^a-zA-Z0-9_]", "_", body_schema.get("title", "body").lower()
            )
            if not body_param_name or body_param_name[0].isdigit():
                body_param_name = "body_data"
        body_param_names.add(body_param_name)
    non_body_param_counts = Counter(param.name for param in route.parameters)
    colliding_params = (all_non_body_params & body_param_names) | {
        name for name, count in non_body_param_counts.items() if count > 1
    }

    # Add parameters with suffixes for collisions
    for param in route.parameters:
        if param.name in colliding_params:
            # Add suffix for non-body parameters when collision detected
            suffixed_name = f"{param.name}__{param.location}"
            if param.required:
                required.append(suffixed_name)

            # Track parameter mapping
            parameter_map[suffixed_name] = {
                "location": param.location,
                "openapi_name": param.name,
            }

            # Convert refs if needed
            if convert_refs:
                param_schema = _replace_ref_with_defs(param.schema_, param.description)
            else:
                param_schema = param.schema_.copy()
                if param.description and not param_schema.get("description"):
                    param_schema["description"] = param.description
            original_desc = param_schema.get("description", "")
            location_desc = f"({param.location.capitalize()} parameter)"
            if original_desc:
                param_schema["description"] = f"{original_desc} {location_desc}"
            else:
                param_schema["description"] = location_desc

            # Don't make optional parameters nullable - they can simply be omitted
            # The OpenAPI specification doesn't require optional parameters to accept null values

            properties[suffixed_name] = param_schema
        else:
            # No collision, use original name
            if param.required:
                required.append(param.name)

            # Track parameter mapping
            parameter_map[param.name] = {
                "location": param.location,
                "openapi_name": param.name,
            }

            # Convert refs if needed
            if convert_refs:
                param_schema = _replace_ref_with_defs(param.schema_, param.description)
            else:
                param_schema = param.schema_.copy()
                if param.description and not param_schema.get("description"):
                    param_schema["description"] = param.description

            # Don't make optional parameters nullable - they can simply be omitted
            # The OpenAPI specification doesn't require optional parameters to accept null values

            properties[param.name] = param_schema

    # Add request body properties (no suffixes for body parameters)
    if route.request_body and route.request_body.content_schema:
        if body_props:
            # Normal case: body has properties
            body_required = body_schema.get("required", [])
            for prop_name, prop_schema in body_props.items():
                # A body that isn't marked required can be left out, so its fields
                # stay optional and their descriptions say which ones it needs.
                if (
                    not route.request_body.required
                    and isinstance(body_required, list)
                    and prop_name in body_required
                    and isinstance(prop_schema, dict)
                ):
                    prop_schema = _describe_as_required(
                        prop_schema, {**route.request_schemas, **body_defs}
                    )
                properties[prop_name] = prop_schema

                # Track parameter mapping for body properties
                parameter_map[prop_name] = {
                    "location": "body",
                    "openapi_name": prop_name,
                }

            if route.request_body.required:
                required.extend(body_required)
        else:
            properties[body_param_name] = body_schema
            if route.request_body.required:
                required.append(body_param_name)
            parameter_map[body_param_name] = {
                "location": "body",
                "openapi_name": body_param_name,
            }

    result = {
        "type": "object",
        "properties": properties,
        "required": required,
    }
    # Arguments beyond the declared ones are sent as extra body fields when
    # the flattened JSON body allows them, so the tool accepts them too.
    if body_props and _json_body_accepts_extra_properties(route):
        result["additionalProperties"] = body_schema["additionalProperties"]
    # Add schema definitions if available
    schema_defs = _flatten_discriminator_definitions(
        {**route.request_schemas, **body_defs}
    )
    if schema_defs:
        if convert_refs:
            # Need to convert refs and prune
            all_defs = schema_defs.copy()
            # Convert each schema definition recursively
            for name, schema in all_defs.items():
                if isinstance(schema, dict):
                    all_defs[name] = _replace_ref_with_defs(schema)

            # Prune to only needed schemas
            used_refs = set()

            def find_refs_in_value(value):
                """Recursively find all $ref references."""
                if isinstance(value, dict):
                    if "$ref" in value and isinstance(value["$ref"], str):
                        ref = value["$ref"]
                        if ref.startswith("#/$defs/") and (
                            name := _ref_component_name(ref)
                        ):
                            used_refs.add(name)
                    for v in value.values():
                        find_refs_in_value(v)
                elif isinstance(value, list):
                    for item in value:
                        find_refs_in_value(item)

            # Find refs in properties and in the extra body field schema
            find_refs_in_value(properties)
            find_refs_in_value(result.get("additionalProperties"))

            # Collect transitive dependencies
            if used_refs:
                collected_all = False
                while not collected_all:
                    initial_count = len(used_refs)
                    for name in list(used_refs):
                        if name in all_defs:
                            find_refs_in_value(all_defs[name])
                    collected_all = len(used_refs) == initial_count

                result["$defs"] = {
                    name: def_schema
                    for name, def_schema in all_defs.items()
                    if name in used_refs
                }
        else:
            # From parser - already converted and pruned
            result["$defs"] = schema_defs

    if route.openapi_version and route.openapi_version.startswith("3"):
        result = _convert_input_schema(result, set(body_props), route.openapi_version)

    return result, parameter_map


def _convert_input_schema(
    schema: dict[str, Any], body_property_names: set[str], openapi_version: str
) -> dict[str, Any]:
    """Convert a combined tool input schema to JSON Schema.

    readOnly properties are removed: the server sets them, so a request does
    not send them, and OpenAPI applies their ``required`` entries to responses
    only. readOnly describes a property of an object, so at the top level only
    the request body properties flattened into arguments (``body_property_names``)
    can be removed. Parameters and a whole-body argument stay arguments even
    when their own schema is marked readOnly; the objects inside them, and the
    component schemas in ``$defs``, lose their readOnly properties.
    """
    properties = schema["properties"]
    definitions = schema.get("$defs")

    def convert(sub_schema: Any) -> Any:
        return convert_openapi_schema_to_json_schema(
            sub_schema, openapi_version, remove_read_only=True, definitions=definitions
        )

    body = convert(
        {
            "properties": {
                k: v for k, v in properties.items() if k in body_property_names
            },
            "required": [n for n in schema["required"] if n in body_property_names],
        }
    )
    converted = {
        name: body["properties"][name]
        if name in body_property_names
        else convert(prop_schema)
        for name, prop_schema in properties.items()
        if name not in body_property_names or name in body["properties"]
    }
    result: dict[str, Any] = {
        "type": "object",
        "properties": converted,
        "required": [
            name
            for name in schema["required"]
            if name not in body_property_names or name in body.get("required", [])
        ],
    }
    additional_properties = schema.get("additionalProperties")
    if isinstance(additional_properties, dict):
        result["additionalProperties"] = convert(additional_properties)
    elif additional_properties is not None:
        result["additionalProperties"] = additional_properties
    if definitions is not None:
        result["$defs"] = {name: convert(d) for name, d in definitions.items()}
    return result


def _combine_schemas(route: HTTPRoute) -> dict[str, Any]:
    """
    Combines parameter and request body schemas into a single schema.
    Handles parameter name collisions by adding location suffixes.

    This is a backward compatibility wrapper around _combine_schemas_and_map_params.

    Args:
        route: HTTPRoute object

    Returns:
        Combined schema dictionary
    """
    schema, _ = _combine_schemas_and_map_params(route)
    return schema


def _is_binary_string_schema(schema: dict[str, Any]) -> bool:
    """Raw file content, declared with `format: binary`.

    `contentMediaType` and `contentEncoding` describe data inside a JSON string,
    which is still an ordinary JSON string with its own output schema.
    """
    return schema.get("type") == "string" and schema.get("format") == "binary"


# JSON-compatible media types, in order of preference for the output schema
_JSON_COMPATIBLE_TYPES = (
    "application/json",
    "application/vnd.api+json",
    "application/hal+json",
    "application/ld+json",
    "text/json",
)


def _is_json_media_type(content_type: str) -> bool:
    bare = content_type.split(";")[0].strip().lower()
    return bare in _JSON_COMPATIBLE_TYPES or bare.endswith("+json")


def _declares_json_document(content_type: str, schema: Any) -> bool:
    """Whether a response media type carries a JSON document rather than a file."""
    if not _is_json_media_type(content_type):
        return False
    return not (isinstance(schema, dict) and _is_binary_string_schema(schema))


def extract_output_schema_from_responses(
    responses: dict[str, ResponseInfo],
    schema_definitions: dict[str, Any] | None = None,
    openapi_version: str | None = None,
) -> dict[str, Any] | None:
    """
    Extract output schema from OpenAPI responses for use as MCP tool output schema.

    The primary success response keeps its schema, and distinct JSON schemas
    from other declared successes form a union, since any of them can be
    returned. Non-object results are wrapped to comply with MCP requirements.
    When any successful response has no content, or can return a non-JSON body
    (files, text) through any of its media types, there is no output schema,
    since the operation may answer without structured content.

    Args:
        responses: Dictionary of ResponseInfo objects keyed by status code
        schema_definitions: Optional schema definitions to include in the output schema
        openapi_version: OpenAPI version string, used to optimize nullable field handling

    Returns:
        dict: MCP-compliant output schema with potential wrapping, or None if no suitable schema found
    """
    if not responses:
        return None

    # MCP requires structured content from a tool that advertises an output
    # schema, which a bodiless success response (e.g. 204) or a non-JSON body
    # (a file or text, returned as content blocks) cannot provide.
    if any(
        status_code.startswith("2")
        and (
            not resp_info.content_schema
            or not all(
                _declares_json_document(content_type, content_schema)
                for content_type, content_schema in resp_info.content_schema.items()
            )
        )
        for status_code, resp_info in responses.items()
    ):
        return None

    # Priority order for success status codes
    success_codes = ["200", "201", "202", "204"]

    # Find the first successful response
    response_info = None
    for status_code in success_codes:
        if status_code in responses:
            response_info = responses[status_code]
            break

    # If no explicit success codes, try any 2xx response
    if response_info is None:
        for status_code, resp_info in responses.items():
            if status_code.startswith("2"):
                response_info = resp_info
                break

    if response_info is None or not response_info.content_schema:
        return None

    primary_schema = _extract_response_output_schema(
        response_info, schema_definitions, openapi_version
    )
    if primary_schema is None:
        return None

    # Every success response is JSON by now, so each one joins the union.
    output_schemas = [primary_schema]
    for status_code, alternative in responses.items():
        if alternative is response_info or not status_code.startswith("2"):
            continue
        schema = _extract_response_output_schema(
            alternative, schema_definitions, openapi_version
        )
        if schema is None:
            return None
        if not any(_json_values_equal(schema, existing) for existing in output_schemas):
            output_schemas.append(schema)

    if len(output_schemas) == 1:
        return primary_schema
    return _combine_response_output_schemas(output_schemas)


def _extract_response_output_schema(
    response_info: ResponseInfo,
    schema_definitions: dict[str, Any] | None,
    openapi_version: str | None,
) -> dict[str, Any] | None:
    """Convert one response using the established media-type and wrapping rules."""
    # Declared types may carry parameters or odd casing (`Application/JSON;
    # charset=utf-8`), so compare on the bare lowercase media type.
    bare_types = {
        content_type.split(";")[0].strip().lower(): content_schema
        for content_type, content_schema in reversed(
            list(response_info.content_schema.items())
        )
    }

    schema = None
    # Prefer application/json, then fall back to other JSON-compatible types
    for content_type in _JSON_COMPATIBLE_TYPES:
        if content_type in bare_types:
            schema = bare_types[content_type]
            break

    # Any other structured-syntax JSON type (e.g. application/vnd.acme+json)
    if schema is None:
        for content_type, content_schema in bare_types.items():
            if content_type.endswith("+json"):
                schema = content_schema
                break

    if not schema or not isinstance(schema, dict):
        return None

    # Convert refs if needed
    output_schema = _replace_ref_with_defs(schema)

    # If schema has a $ref, resolve it first before processing nullable fields
    if "$ref" in output_schema and schema_definitions:
        ref_path = output_schema["$ref"]
        if ref_path.startswith("#/$defs/"):
            # Only a reference to a whole definition can be replaced by it.
            schema_name = ref_path.removeprefix("#/$defs/")
            if schema_name in schema_definitions:
                # Replace $ref with the actual schema definition
                output_schema = _replace_ref_with_defs(schema_definitions[schema_name])

    # Unconverted definitions, so $ref targets still carry their access annotations
    definitions = {
        name: _replace_ref_with_defs(def_schema)
        if isinstance(def_schema, dict)
        else def_schema
        for name, def_schema in (schema_definitions or {}).items()
    }

    if openapi_version and openapi_version.startswith("3"):
        # Convert OpenAPI 3.x schema to JSON Schema format for proper handling
        # of constructs like oneOf, anyOf, and nullable fields. writeOnly
        # properties belong to requests only, so responses never contain them.
        output_schema = convert_openapi_schema_to_json_schema(
            output_schema,
            openapi_version,
            remove_write_only=True,
            definitions=definitions,
        )

    # The schema's own $defs must be caught before wrapping hides them one
    # level down; its #/$defs/... references keep resolving against the root,
    # so refs inside them are rewritten to #/$defs/... as well.
    inline_defs = {
        name: _replace_ref_with_defs(def_schema)
        if isinstance(def_schema, dict)
        else def_schema
        for name, def_schema in (output_schema.get("$defs") or {}).items()
    }

    # MCP requires output schemas to be objects. If this schema is not an object,
    # we need to wrap it similar to how ParsedFunction.from_function() does it
    if output_schema.get("type") != "object":
        # Create a wrapped schema that contains the original schema under a "result" key
        wrapped_schema = {
            "type": "object",
            "properties": {"result": output_schema},
            "required": ["result"],
            "x-fastmcp-wrap-result": True,
        }
        output_schema = wrapped_schema

    # Reattach the definitions at the root even when there are no component
    # schemas: the non-object wrap moves the schema's own $defs one level down,
    # while its #/$defs/... references keep resolving against the root.
    processed_defs: dict[str, Any] = {}
    if schema_definitions:
        processed_defs = definitions.copy()

        # Convert OpenAPI schema definitions to JSON Schema format if needed
        if openapi_version and openapi_version.startswith("3"):
            for def_name in list(processed_defs.keys()):
                processed_defs[def_name] = convert_openapi_schema_to_json_schema(
                    processed_defs[def_name],
                    openapi_version,
                    remove_write_only=True,
                    definitions=definitions,
                )

    if processed_defs or inline_defs:
        # Same-named inline $defs win: the schema's #/$defs/... references
        # are local to it, not to the component schemas.
        output_schema["$defs"] = {**processed_defs, **inline_defs}

    return output_schema


def _combine_response_output_schemas(schemas: list[dict[str, Any]]) -> dict[str, Any]:
    """Union response contracts without dropping validation or duplicating $defs."""
    # Keep the primary response's wire format. When it is an object, only
    # non-object alternatives use the runtime's existing "result" fallback.
    wrap_result = bool(schemas[0].get("x-fastmcp-wrap-result"))
    branches = []
    definitions: dict[str, Any] = {}
    conflicting_defs = False
    for schema in schemas:
        response_schema = (
            schema["properties"]["result"]
            if schema.get("x-fastmcp-wrap-result")
            else schema
        )
        # A named schema is its own resource: its definitions cannot be hoisted
        # into the surrounding union without changing local reference targets.
        if "$id" in response_schema:
            continue
        for name, definition in schema.get("$defs", {}).items():
            if name in definitions and not _json_values_equal(
                definitions[name], definition
            ):
                conflicting_defs = True
            definitions[name] = definition

    # Usually all responses share the operation's component definitions. Inline
    # $defs may instead use the same name for different schemas; those need
    # separate roots so one successful response cannot overwrite another.
    if conflicting_defs:
        definitions = {}
    for index, schema in enumerate(schemas):
        # A standalone union gets a wrapper even when some of its values are
        # objects. With an object primary, _structure_json returns those directly.
        branch = schema
        split_by_type = False
        if schema.get("x-fastmcp-wrap-result"):
            value_schema = schema["properties"]["result"]
            value_type = value_schema.get("type")
            split_by_type = not wrap_result and (
                value_type is None
                or (isinstance(value_type, list) and "object" in value_type)
            )
            if wrap_result or split_by_type:
                branch = value_schema
        branch = _copy_schema(branch)
        branch.pop("x-fastmcp-wrap-result", None)
        if "$id" not in branch:
            if conflicting_defs:
                branch["$defs"] = _copy_schema(schema.get("$defs", {}))
            else:
                branch.pop("$defs", None)

        # A local pointer into a response's own properties must also keep that
        # root after nesting under anyOf (shared #/$defs pointers can stay put).
        local_refs = [
            node
            for node in _response_schema_nodes(branch)
            if isinstance(ref := node.get("$ref"), str)
            and ref.startswith("#/")
            and (conflicting_defs or not ref.startswith("#/$defs/"))
        ]
        if local_refs or split_by_type:
            name = f"Response{index}"
            while name in definitions:
                name = f"_{name}"
            prefix = f"#/$defs/{name}"
            for node in local_refs:
                node["$ref"] = prefix + node["$ref"][1:]
            definitions[name] = branch
            branch = {"$ref": prefix}
        branches.append(branch)
        if split_by_type:
            # The union root already restricts the direct branch to objects.
            # Keep the value schema intact for client-side type conversion.
            branches.append(
                {
                    "type": "object",
                    "properties": {"result": branch},
                    "required": ["result"],
                    "not": {"properties": {"result": {"type": "object"}}},
                }
            )

    union: dict[str, Any] = {"anyOf": branches}
    if wrap_result:
        result: dict[str, Any] = {
            "type": "object",
            "properties": {"result": union},
            "required": ["result"],
            "x-fastmcp-wrap-result": True,
        }
    else:
        result = {"type": "object", **union}
    if definitions:
        result["$defs"] = definitions
    return result


def _response_schema_nodes(schema: dict[str, Any]) -> Iterator[dict[str, Any]]:
    """Walk one schema resource, excluding named resources and literal data."""
    stack: list[Any] = [schema]
    while stack:
        node = stack.pop()
        if isinstance(node, dict):
            if "$id" in node:
                continue
            yield node
            for key, value in node.items():
                if key in _SUBSCHEMA_MAP_KEYS and isinstance(value, dict):
                    stack.extend(value.values())
                elif key in _SUBSCHEMA_VALUE_KEYS or key in _SUBSCHEMA_LIST_KEYS:
                    stack.append(value)
        elif isinstance(node, list):
            stack.extend(node)


# Export public symbols
__all__ = [
    "_combine_schemas",
    "_combine_schemas_and_map_params",
    "_make_optional_parameter_nullable",
    "clean_schema_for_display",
    "extract_output_schema_from_responses",
]
