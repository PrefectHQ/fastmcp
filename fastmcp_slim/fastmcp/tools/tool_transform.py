from __future__ import annotations

import inspect
import logging
from collections.abc import Callable
from contextvars import ContextVar
from copy import deepcopy
from dataclasses import dataclass
from typing import Annotated, Any, Literal, LiteralString, cast

import mcp_types
from mcp_types import ToolAnnotations
from pydantic import ConfigDict, PrivateAttr
from pydantic import ValidationError as PydanticValidationError
from pydantic.fields import Field, FieldInfo
from pydantic.functional_validators import BeforeValidator
from pydantic.json_schema import SkipJsonSchema
from pydantic_core import (
    InitErrorDetails,
    PydanticCustomError,
    PydanticSerializationError,
    PydanticUndefined,
    to_jsonable_python,
)

from fastmcp.exceptions import ValidationError
from fastmcp.tools.base import (
    InputRequiredToolResult,
    Tool,
    ToolResult,
)
from fastmcp.tools.function_parsing import ParsedFunction, _strip_input_required
from fastmcp.tools.function_tool import (
    FunctionTool,
    _is_json_data,
    _strict_input_validation,
    _ToolBodyError,
    _validate_input,
    _wrap_body_errors,
)
from fastmcp.utilities.async_utils import (
    call_sync_fn_in_threadpool,
    is_coroutine_function,
)
from fastmcp.utilities.components import _convert_set_default_none
from fastmcp.utilities.json_schema import (
    _METADATA_KEYS,
    compress_schema,
    is_object_schema,
)
from fastmcp.utilities.logging import get_logger
from fastmcp.utilities.types import (
    FastMCPBaseModel,
    NotSet,
    NotSetT,
    ParameterJsonSchema,
    get_cached_typeadapter,
    issubclass_safe,
)

logger = get_logger(__name__)

# Metadata preserved when replacing a property's JSON Schema type.
_PROPERTY_PRESERVE_KEYS = _METADATA_KEYS | frozenset({"default", "examples", "example"})


def _is_preserved_property_key(key: str) -> bool:
    # `x-` extension keys are annotations (UI and vendor hints), not validation.
    return key in _PROPERTY_PRESERVE_KEYS or key.startswith("x-")


def _without_titles(definition: Any) -> dict[str, Any]:
    """Wrap a `$defs` entry in a schema with titles pruned, for comparison."""
    return compress_schema({"items": definition}, prune_titles=True)


def _strip_structural_schema_keys(schema: dict[str, Any]) -> dict[str, Any]:
    return {k: v for k, v in schema.items() if _is_preserved_property_key(k)}


def _schema_has_structural_keys(schema: dict[str, Any]) -> bool:
    return any(not _is_preserved_property_key(key) for key in schema)


def _structural_kind(schema: dict[str, Any]) -> tuple[Any, ...]:
    """Type identity, excluding validation constraints and property metadata."""
    for key in ("anyOf", "oneOf", "allOf"):
        if key in schema:
            branch_kinds: set[tuple[Any, ...]] = set()
            for branch in schema[key]:
                kind = _structural_kind(branch)
                if key == "anyOf" and kind and kind[0] == "anyOf":
                    branch_kinds.update(kind[1])
                else:
                    branch_kinds.add(kind)
            if key == "anyOf" and len(branch_kinds) == 1:
                return next(iter(branch_kinds))
            return (key, frozenset(branch_kinds))
    if "$ref" in schema:
        return ("$ref", schema["$ref"])

    schema_type = schema.get("type")
    if schema_type is None:
        # Mixed Literals omit type, so their values supply the primitive types.
        values = schema.get("enum", [schema["const"]] if "const" in schema else [])
        literal_types = {
            type(None): "null",
            bool: "boolean",
            int: "integer",
            float: "number",
            str: "string",
        }
        if any(type(value) not in literal_types for value in values):
            return ()
        kinds = frozenset(("type", literal_types[type(value)]) for value in values)
        if len(kinds) == 1:
            return next(iter(kinds))
        return ("anyOf", kinds) if kinds else ()

    if isinstance(schema_type, list):
        return (
            "anyOf",
            frozenset(
                _structural_kind({**schema, "type": branch}) for branch in schema_type
            ),
        )
    if schema_type == "array":
        items = schema.get("items", {})
        return (
            "type",
            "array",
            _structural_kind(items) if isinstance(items, dict) else items,
            tuple(_structural_kind(item) for item in schema.get("prefixItems", [])),
        )
    if schema_type == "object":
        # Constrained dictionary keys put their value schema under patterns.
        # The patterns constrain keys, but do not change their value types.
        values = list(schema.get("patternProperties", {}).values())
        if not values or "additionalProperties" in schema:
            values.append(schema.get("additionalProperties", True))
        return (
            "type",
            "object",
            frozenset(
                _structural_kind(value) if isinstance(value, dict) else value
                for value in values
            ),
        )
    return ("type", schema_type)


def _relocated_errors(
    exc: PydanticValidationError,
    relocate: Callable[[tuple[int | str, ...]], tuple[int | str, ...]],
) -> list[InitErrorDetails]:
    """The errors in `exc`, each with its location passed through `relocate`."""
    return [
        {
            # Custom errors: pydantic only rebuilds built-in error types by name.
            "type": PydanticCustomError(
                cast(LiteralString, error["type"]),
                cast(LiteralString, error["msg"]),
            ),
            "loc": relocate(error["loc"]),
            "input": error["input"],
        }
        for error in exc.errors(include_url=False)
    ]


def _rename_error_locations(
    exc: PydanticValidationError, old_to_new: dict[str, str]
) -> PydanticValidationError:
    """Rebuild a parent tool's validation error using the transformed argument names."""

    def rename(loc: tuple[int | str, ...]) -> tuple[int | str, ...]:
        if loc and loc[0] in old_to_new:
            return (old_to_new[loc[0]], *loc[1:])
        return loc

    return PydanticValidationError.from_exception_data(
        exc.title, _relocated_errors(exc, rename)
    )


# Context variable to store current transformed tool
_current_tool: ContextVar[TransformedTool | None] = ContextVar(
    "_current_tool", default=None
)
# What the running transform_fn received, set alongside `_current_tool`
_received_arguments: ContextVar[_ReceivedArguments | None] = ContextVar(
    "_received_arguments", default=None
)


def _as_sent(arguments: dict[str, Any]) -> dict[str, Any]:
    """Forwarded arguments, with values passed on unchanged turned back into
    what the client sent.

    A transform_fn receives validated Python values, such as a date, an enum
    member or a model instance. A parent that takes JSON arguments, such as an
    OpenAPI tool, can't send those, so each value the function received and
    passes on unchanged is replaced with what the client sent for it. Values
    the function built or changed are passed as they are.

    Under strict input validation, a parent validates a mix of JSON and Python
    values as Python, which rejects JSON spellings such as a UUID string. There
    the replacements are used only if every argument is then JSON data.
    """
    received = _received_arguments.get()
    if received is None or not received.snapshots:
        return arguments
    sent = {name: received.as_sent(name, value) for name, value in arguments.items()}
    if _strict_input_validation() and not _is_json_data(sent):
        return arguments
    return sent


async def forward(**kwargs: Any) -> ToolResult:
    """Forward to parent tool with argument transformation applied.

    This function can only be called from within a transformed tool's custom
    function. It applies argument transformation (renaming, validation) before
    calling the parent tool.

    For example, if the parent tool has args `x` and `y`, but the transformed
    tool has args `a` and `b`, and an `transform_args` was provided that maps `x` to
    `a` and `y` to `b`, then `forward(a=1, b=2)` will call the parent tool with
    `x=1` and `y=2`.

    Args:
        **kwargs: Arguments to forward to the parent tool (using transformed names).

    Returns:
        The ToolResult from the parent tool execution.

    Raises:
        RuntimeError: If called outside a transformed tool context.
        ValidationError: If provided arguments don't match the transformed schema.
    """
    tool = _current_tool.get()
    if tool is None:
        raise RuntimeError("forward() can only be called within a transformed tool")

    # Use the forwarding function that handles mapping
    return await tool.forwarding_fn(**_as_sent(kwargs))


async def forward_raw(**kwargs: Any) -> ToolResult:
    """Forward directly to parent tool without transformation.

    This function bypasses all argument transformation and validation, calling the parent
    tool directly with the provided arguments. Use this when you need to call the parent
    with its original parameter names and structure.

    For example, if the parent tool has args `x` and `y`, then `forward_raw(x=1,
    y=2)` will call the parent tool with `x=1` and `y=2`.

    Args:
        **kwargs: Arguments to pass directly to the parent tool (using original names).

    Returns:
        The ToolResult from the parent tool execution.

    Raises:
        RuntimeError: If called outside a transformed tool context.
    """
    tool = _current_tool.get()
    if tool is None:
        raise RuntimeError("forward_raw() can only be called within a transformed tool")

    return await tool.parent_tool.run(_as_sent(kwargs))


@dataclass(kw_only=True)
class ArgTransform:
    """Configuration for transforming a parent tool's argument.

    This class allows fine-grained control over how individual arguments are transformed
    when creating a new tool from an existing one. You can rename arguments, change their
    descriptions, add default values, or hide them from clients while passing constants.

    Attributes:
        name: New name for the argument. Use None to keep original name, or ... for no change.
        description: New description for the argument. Use None to remove description, or ... for no change.
        default: New default value for the argument. Use ... for no change.
        default_factory: Callable that returns a default value. Cannot be used with default.
        type: New type for the argument. Use ... for no change.
        hide: If True, hide this argument from clients but pass a constant value to parent.
        required: If True, make argument required (remove default). Use ... for no change.
        examples: Examples for the argument. Use ... for no change.

    Examples:
        Rename argument 'old_name' to 'new_name'
        ```python
        ArgTransform(name="new_name")
        ```

        Change description only
        ```python
        ArgTransform(description="Updated description")
        ```

        Add a default value (makes argument optional)
        ```python
        ArgTransform(default=42)
        ```

        Add a default factory (makes argument optional)
        ```python
        ArgTransform(default_factory=lambda: time.time())
        ```

        Change the type
        ```python
        ArgTransform(type=str)
        ```

        Hide the argument entirely from clients
        ```python
        ArgTransform(hide=True)
        ```

        Hide argument but pass a constant value to parent
        ```python
        ArgTransform(hide=True, default="constant_value")
        ```

        Hide argument but pass a factory-generated value to parent
        ```python
        ArgTransform(hide=True, default_factory=lambda: uuid.uuid4().hex)
        ```

        Make an optional parameter required (removes any default)
        ```python
        ArgTransform(required=True)
        ```

        Combine multiple transformations
        ```python
        ArgTransform(name="new_name", description="New desc", default=None, type=int)
        ```
    """

    name: str | NotSetT = NotSet
    description: str | NotSetT = NotSet
    default: Any | NotSetT = NotSet
    default_factory: Callable[[], Any] | NotSetT = NotSet
    type: Any | NotSetT = NotSet
    hide: bool = False
    required: Literal[True] | NotSetT = NotSet
    examples: Any | NotSetT = NotSet

    def __post_init__(self):
        """Validate that only one of default or default_factory is provided."""
        has_default = self.default is not NotSet
        has_factory = self.default_factory is not NotSet

        if has_default and has_factory:
            raise ValueError(
                "Cannot specify both 'default' and 'default_factory' in ArgTransform. "
                "Use either 'default' for a static value or 'default_factory' for a callable."
            )

        if has_factory and not self.hide:
            raise ValueError(
                "default_factory can only be used with hide=True. "
                "Visible parameters must use static 'default' values since JSON schema "
                "cannot represent dynamic factories."
            )

        if self.required is True and (has_default or has_factory):
            raise ValueError(
                "Cannot specify 'required=True' with 'default' or 'default_factory'. "
                "Required parameters cannot have defaults."
            )

        if self.hide and self.required is True:
            raise ValueError(
                "Cannot specify both 'hide=True' and 'required=True'. "
                "Hidden parameters cannot be required since clients cannot provide them."
            )

        if self.required is False:
            raise ValueError(
                "Cannot specify 'required=False'. Set a default value instead."
            )


class ArgTransformConfig(FastMCPBaseModel):
    """A model for requesting a single argument transform."""

    name: str | None = Field(default=None, description="The new name for the argument.")
    description: str | None = Field(
        default=None, description="The new description for the argument."
    )
    default: str | int | float | bool | None = Field(
        default=None, description="The new default value for the argument."
    )
    hide: bool = Field(
        default=False, description="Whether to hide the argument from the tool."
    )
    required: Literal[True] | None = Field(
        default=None, description="Whether the argument is required."
    )
    examples: Any | None = Field(default=None, description="Examples of the argument.")

    def to_arg_transform(self) -> ArgTransform:
        """Convert the argument transform to a FastMCP argument transform."""

        return ArgTransform(**self.model_dump(exclude_unset=True))  # pyright: ignore[reportAny]


#: Meta namespaces the framework owns. An override replaces the caller-facing
#: meta wholesale, but these carry a component's app membership, identity, and
#: visibility — what intermediaries use to recognize a tool they are
#: forwarding. Both are needed together: an identity that survives a rename
#: while its ``ui.visibility`` marker does not leaves a tool that can be named
#: but no longer answers to its identity.
_FRAMEWORK_META_NAMESPACES = ("fastmcp", "ui")


def _apply_meta_override(
    source_meta: dict[str, Any] | None,
    override: dict[str, Any] | None | NotSetT,
) -> dict[str, Any] | None:
    """Apply a transform's ``meta=`` override, preserving framework namespaces.

    An override replaces the caller-facing meta wholesale, which is what users
    expect. Framework-owned namespaces are carried across regardless, since a
    transform that renames a tool must not silently unwire it — values the
    override supplies for those namespaces still win key by key.
    """
    if isinstance(override, NotSetT):
        return source_meta

    source = source_meta or {}
    preserved = {
        namespace: dict(source[namespace])
        for namespace in _FRAMEWORK_META_NAMESPACES
        if isinstance(source.get(namespace), dict) and source[namespace]
    }

    if override is None:
        return preserved or None

    merged = dict(override)
    for namespace, source_values in preserved.items():
        override_values = override.get(namespace)
        merged[namespace] = (
            {**source_values, **override_values}
            if isinstance(override_values, dict)
            else source_values
        )
    return merged


def _with_parameter_overrides(
    fn: Callable[..., Any], types: dict[str, Any], defaults: dict[str, Any]
) -> Callable[..., Any]:
    """Return a wrapper of `fn` that validates as if its signature declared
    the given parameter types and defaults.

    Validating against the wrapper checks the named parameters as `types` and
    fills omitted ones from `defaults` without validating them, then records the
    validated arguments for `forward()` and calls `fn`. Arguments arrive by
    keyword, so the parameters are made keyword-only, which lets any of them
    take a default.
    """
    sig = inspect.signature(fn)
    annotations = dict(getattr(fn, "__annotations__", {}))

    def wrapper(*args: Any, **kwargs: Any) -> Any:
        received = _received_arguments.get()
        if received is not None:
            received.record(kwargs)
        return fn(*args, **kwargs)

    parameters = []
    for name, param in sig.parameters.items():
        if param.kind is inspect.Parameter.POSITIONAL_OR_KEYWORD:
            param = param.replace(kind=inspect.Parameter.KEYWORD_ONLY)
        if name in types:
            annotations[name] = types[name]
            if isinstance(param.default, FieldInfo):
                # The override replaces the annotation, constraints and all,
                # so only the Field's default is kept.
                param = param.replace(default=_field_default(param.default))
        if name in defaults:
            field = param.default
            if isinstance(field, FieldInfo):
                # Move the Field's constraints into the annotation, so they
                # still apply once the override replaces its default.
                metadata = (field,) if field.default_factory is None else field.metadata
                if metadata:
                    base_type: Any = annotations.get(name, Any)
                    annotations[name] = Annotated[base_type, *metadata]
            param = param.replace(default=defaults[name])
        if name in annotations:
            param = param.replace(annotation=annotations[name])
        parameters.append(param)
    # Parameter kinds are ordered as a signature requires them.
    parameters.sort(key=lambda param: param.kind)

    wrapper.__signature__ = sig.replace(parameters=parameters)  # type: ignore[attr-defined]  # ty: ignore[missing-attribute]
    wrapper.__annotations__ = annotations
    wrapper.__name__ = getattr(fn, "__name__", "wrapper")
    wrapper.__qualname__ = getattr(fn, "__qualname__", wrapper.__qualname__)
    wrapper.__module__ = getattr(fn, "__module__", wrapper.__module__)
    return wrapper


def _field_default(field: FieldInfo) -> Any:
    """A `Field`'s default, without the constraints it carries."""
    if field.default_factory is not None:
        return Field(default_factory=field.default_factory)
    if field.default is PydanticUndefined:
        return inspect.Parameter.empty
    return field.default


def _is_json_form_of(python_default: Any, schema_default: Any) -> bool:
    """Whether `schema_default` is the JSON form of a parameter's own default."""
    if isinstance(python_default, FieldInfo):
        python_default = python_default.default
    if python_default is inspect.Parameter.empty or python_default is PydanticUndefined:
        return False
    try:
        return to_jsonable_python(python_default) == schema_default
    except PydanticSerializationError:
        return False


@dataclass(frozen=True)
class _ValidationTarget:
    """The callable a transform_fn's arguments validate against.

    Built from the tool's `parameters` and `transform_args`, and rebuilt if a
    copy of the tool replaces either.
    """

    fn: Callable[..., Any]
    # Parameters whose default the target's signature supplies when omitted.
    defaulted: frozenset[str]
    parameters: dict[str, Any]
    transform_args: dict[str, ArgTransform]


# The JSON form of a value Pydantic can't serialize.
_NO_JSON_FORM = object()


def _json_form(value: Any) -> Any:
    try:
        return to_jsonable_python(value)
    except ValueError:  # PydanticSerializationError or a circular reference
        return _NO_JSON_FORM


@dataclass
class _ReceivedArguments:
    """The arguments of one transform_fn call, as sent and as received.

    `sent` is what the client sent; an omitted argument counts as sending its
    advertised default from `properties`. `values` holds what the function
    received once its arguments were validated. `snapshots` holds the JSON
    form of each received value that isn't JSON data, taken before the
    function runs, so a value it changes in place can be told apart.
    """

    sent: dict[str, Any]
    properties: dict[str, Any]
    values: dict[str, Any]
    snapshots: dict[str, Any]

    def record(self, values: dict[str, Any]) -> None:
        self.values.update(values)
        for name, value in values.items():
            if value is None or isinstance(value, (str, int, float)):
                continue
            snapshot = _json_form(value)
            if snapshot is _NO_JSON_FORM:
                continue
            try:
                # A value equal to its JSON form is JSON already.
                is_json = bool(snapshot == value)
            except (TypeError, ValueError):  # an __eq__ that isn't a bool
                is_json = False
            if not is_json:
                self.snapshots[name] = snapshot

    def as_sent(self, name: str, value: Any) -> Any:
        """What the client sent for `value`, if the function received `value`
        and hasn't changed it; otherwise `value` itself."""
        if self.values.get(name, _NO_JSON_FORM) is not value:
            # forward_raw() names arguments as the parent does.
            matches = (key for key in self.snapshots if self.values[key] is value)
            name = next(matches, "")
        snapshot = self.snapshots.get(name, _NO_JSON_FORM)
        if snapshot is _NO_JSON_FORM or _json_form(value) != snapshot:
            return value
        if name in self.sent:
            return self.sent[name]
        default = self.properties.get(name, {}).get("default", _NO_JSON_FORM)
        if default is not _NO_JSON_FORM and default == snapshot:
            return deepcopy(default)
        return value


class TransformedTool(Tool):
    """A tool that is transformed from another tool.

    This class represents a tool that has been created by transforming another tool.
    It supports argument renaming, schema modification, custom function injection,
    structured output control, and provides context for the forward() and forward_raw() functions.

    The transformation can be purely schema-based (argument renaming, dropping, etc.)
    or can include a custom function that uses forward() to call the parent tool
    with transformed arguments. Output schemas and structured outputs are automatically
    inherited from the parent tool but can be overridden or disabled.

    Attributes:
        parent_tool: The original tool that this tool was transformed from.
        fn: The function to execute when this tool is called (either the forwarding
            function for pure transformations or a custom user function).
        forwarding_fn: Internal function that handles argument transformation and
            validation when forward() is called from custom functions.
    """

    model_config = ConfigDict(extra="allow", arbitrary_types_allowed=True)

    parent_tool: SkipJsonSchema[Tool]
    fn: SkipJsonSchema[Callable[..., Any]]
    forwarding_fn: SkipJsonSchema[
        Callable[..., Any]
    ]  # Always present, handles arg transformation
    transform_args: dict[str, ArgTransform]
    # Validation targets built for the transform_fn, keyed by the callable they
    # wrap. A dict, so copies made with `model_copy` share it and build once.
    _validation_targets: dict[Callable[..., Any], _ValidationTarget] = PrivateAttr(
        default_factory=dict
    )

    async def run(self, arguments: dict[str, Any]) -> ToolResult:
        """Run the tool with context set for forward() functions.

        This method executes the tool's function while setting up the context
        that allows forward() and forward_raw() to work correctly within custom
        functions.

        Args:
            arguments: Dictionary of arguments to pass to the tool's function.

        Returns:
            ToolResult object containing content and optional structured output.
        """

        self._check_retyped_arguments(arguments)

        from fastmcp.server.dependencies import without_injected_parameters

        body_fn = _wrap_body_errors(self.fn, materialize_generators=True)
        fn = without_injected_parameters(body_fn)
        # A custom transform_fn's validation target supplies its own defaults
        # for omitted arguments, so those are not filled in below.
        target = (
            None
            if self.fn is self.forwarding_fn
            else self._get_validation_target(_wrap_body_errors(fn))
        )

        # Fill in missing arguments with schema defaults to ensure
        # ArgTransform defaults take precedence over function defaults.
        # Without a transform_fn, the parent applies its own defaults: their
        # schema form can lose the value (a SecretStr shows as "**********").
        arguments = arguments.copy()
        properties = self.parameters.get("properties", {})
        forwards_directly = self.fn is self.forwarding_fn
        transform_defaults = {
            transform.name if isinstance(transform.name, str) else old_name
            for old_name, transform in self.transform_args.items()
            if not transform.hide and transform.default is not NotSet
        }
        for param_name, param_schema in properties.items():
            if param_name in arguments or "default" not in param_schema:
                continue
            if forwards_directly and param_name not in transform_defaults:
                continue
            # A transform_fn's validation target supplies these itself.
            if target is not None and param_name in target.defaulted:
                continue
            arguments[param_name] = deepcopy(param_schema["default"])

        # forward() passes on what the client sent for arguments the function
        # left unchanged; see `_as_sent`.
        received = (
            None
            if target is None
            else _ReceivedArguments(
                sent=arguments, properties=properties, values={}, snapshots={}
            )
        )
        token = _current_tool.set(self)
        received_token = _received_arguments.set(received)
        try:
            try:
                if target is None:
                    result = await fn(**arguments)
                else:
                    result = await self._validate_and_call(fn, target, arguments)
                    if inspect.isawaitable(result):
                        result = await result
                result = await FunctionTool._materialize_generator(result)
            except PydanticValidationError as exc:
                raise _ToolBodyError(str(exc)) from exc

            # A multi-round-trip ask (SEP-2322) is not output data: it must
            # reach the wire handler intact, never reshaped by output_schema
            # (which would rebuild it as a plain empty ToolResult and drop the
            # input_required payload). A custom transform fn may return the raw
            # `InputRequiredResult`, like any tool body; wrap it the same way.
            if isinstance(result, InputRequiredToolResult):
                return result
            if isinstance(result, mcp_types.InputRequiredResult):
                return InputRequiredToolResult(result)

            # If transform function returns ToolResult, respect our output_schema setting
            if isinstance(result, ToolResult):
                if self.output_schema == self.parent_tool.output_schema:
                    # A forwarding transform inherits its parent's result
                    # shape, including modern raw values and legacy wrappers.
                    return result
                if self.output_schema is None:
                    return result
                elif not is_object_schema(
                    self.output_schema
                ) and not self.output_schema.get("x-fastmcp-wrap-result"):
                    # Non-object explicit schemas disable structured content
                    return ToolResult(
                        content=result.content,
                        structured_content=None,
                        is_error=result.is_error,
                        meta=result.meta,
                    )
                else:
                    return result

            return self.convert_result(result)
        finally:
            _received_arguments.reset(received_token)
            _current_tool.reset(token)

    async def _validate_and_call(
        self,
        fn: Callable[..., Any],
        target: _ValidationTarget,
        arguments: dict[str, Any],
    ) -> Any:
        """Validate a custom transform_fn's arguments, then call it.

        Mirrors `FunctionTool`: the arguments are validated against the
        function's signature before its body runs, so a bare pydantic error
        here is a bad call. The target fills omitted arguments from their
        advertised defaults unvalidated, as a plain tool's defaults are. The
        body's own pydantic errors are tagged by `_wrap_body_errors` and stay
        server-side errors. An async body's coroutine is returned unawaited, so
        the caller awaits it under its body-error handling.
        """
        type_adapter = get_cached_typeadapter(target.fn)
        strict = _strict_input_validation()
        try:
            if is_coroutine_function(fn):
                return _validate_input(type_adapter, arguments, strict=strict)
            return await call_sync_fn_in_threadpool(
                _validate_input, type_adapter, arguments, strict=strict
            )
        except PydanticValidationError as exc:
            raise ValidationError(str(exc), log_level=logging.WARNING) from exc

    def _get_validation_target(self, exec_fn: Callable[..., Any]) -> _ValidationTarget:
        """The signature the transform_fn's arguments validate against.

        A parameter covered by `ArgTransform(type=...)` validates as that
        advertised type. A parameter whose default the parent or an
        `ArgTransform` advertises takes that default, unless it is the JSON form
        of the function's own; otherwise the function's own default applies.
        """
        cached = self._validation_targets.get(exec_fn)
        if (
            cached is not None
            and cached.parameters is self.parameters
            and cached.transform_args is self.transform_args
        ):
            return cached

        parameters = inspect.signature(exec_fn).parameters
        types = {
            name: arg_type
            for name, arg_type in self._retyped_arguments(self.transform_args).items()
            if name in parameters
        }
        transform_defaults = {
            name: transform.default
            for name, transform in self._visible_arg_transforms(self.transform_args)
            if transform.default is not NotSet
        }
        forwarded_schema, _ = self._create_forwarding_transform(
            self.parent_tool, self.transform_args
        )
        forwarded_properties = forwarded_schema.get("properties", {})
        defaults: dict[str, Any] = {}
        defaulted: set[str] = set()
        for name, schema in self.parameters.get("properties", {}).items():
            param = parameters.get(name)
            if (
                "default" not in schema
                or param is None
                or param.kind
                not in (
                    inspect.Parameter.POSITIONAL_OR_KEYWORD,
                    inspect.Parameter.KEYWORD_ONLY,
                )
            ):
                continue
            defaulted.add(name)
            if name in transform_defaults:
                defaults[name] = transform_defaults[name]
            elif "default" in forwarded_properties.get(
                name, {}
            ) and not _is_json_form_of(param.default, schema["default"]):
                defaults[name] = schema["default"]

        target = _ValidationTarget(
            fn=_with_parameter_overrides(exec_fn, types, defaults),
            defaulted=frozenset(defaulted),
            parameters=self.parameters,
            transform_args=self.transform_args,
        )
        self._validation_targets[exec_fn] = target
        return target

    @staticmethod
    def _visible_arg_transforms(
        transform_args: dict[str, ArgTransform] | None,
    ) -> list[tuple[str, ArgTransform]]:
        """Each non-hidden ArgTransform with the name its argument is shown under."""
        visible: list[tuple[str, ArgTransform]] = []
        for old_name, transform in (transform_args or {}).items():
            if transform.hide:
                continue
            if transform.name is not NotSet and transform.name is not None:
                visible.append((transform.name, transform))
            else:
                visible.append((old_name, transform))
        return visible

    def _check_retyped_arguments(self, arguments: dict[str, Any]) -> None:
        """Reject arguments that don't fit the type their `ArgTransform` advertises.

        The parent only validates against its own types, which may accept more.
        The arguments are checked but not converted: the parent still gets what
        the caller sent, since it may need JSON (an OpenAPI tool does).
        """
        strict = _strict_input_validation()
        errors: list[InitErrorDetails] = []
        for name, arg_type in self._retyped_arguments(self.transform_args).items():
            if name not in arguments:
                continue
            value = arguments[name]
            if _is_json_data(value):
                # A validator may change its input, which is still to be forwarded.
                value = deepcopy(value)
            try:
                _validate_input(get_cached_typeadapter(arg_type), value, strict=strict)
            except PydanticValidationError as exc:
                errors += _relocated_errors(exc, lambda loc, name=name: (name, *loc))
        if errors:
            exc = PydanticValidationError.from_exception_data(
                f"call[{self.name}]", errors
            )
            raise ValidationError(str(exc), log_level=logging.WARNING) from exc

    @classmethod
    def from_tool(
        cls,
        tool: Tool | Callable[..., Any],
        name: str | None = None,
        version: str | NotSetT | None = NotSet,
        title: str | NotSetT | None = NotSet,
        description: str | NotSetT | None = NotSet,
        tags: set[str] | None = None,
        transform_fn: Callable[..., Any] | None = None,
        transform_args: dict[str, ArgTransform] | None = None,
        annotations: ToolAnnotations | NotSetT | None = NotSet,
        output_schema: dict[str, Any] | NotSetT | None = NotSet,
        meta: dict[str, Any] | NotSetT | None = NotSet,
    ) -> TransformedTool:
        """Create a transformed tool from a parent tool.

        Args:
            tool: The parent tool to transform.
            transform_fn: Optional custom function. Can use forward() and forward_raw()
                to call the parent tool. Functions with **kwargs receive transformed
                argument names.
            name: New name for the tool. Defaults to parent tool's name.
            version: New version for the tool. Defaults to parent tool's version.
            title: New title for the tool. Defaults to parent tool's title.
            transform_args: Optional transformations for parent tool arguments.
                Only specified arguments are transformed, others pass through unchanged.
                Use ArgTransform for rename, description, default, or hide operations.
            description: New description. Defaults to parent's description.
            tags: New tags. Defaults to parent's tags.
            annotations: New annotations. Defaults to parent's annotations.
            output_schema: Control output schema for structured outputs:
                - None (default): Inherit from transform_fn if available, then parent tool
                - dict: Use custom output schema
            meta: Control meta information:
                - NotSet (default): Inherit from parent tool
                - dict: Use custom meta information
                - None: Remove meta information

        Returns:
            TransformedTool with the specified transformations.

        Examples:
            # Transform specific arguments only
            ```python
            Tool.from_tool(parent, transform_args={"old": "new"})  # Others unchanged
            ```

            # Custom function with partial transforms
            ```python
            async def custom(x: int, y: int) -> str:
                result = await forward(x=x, y=y)
                return f"Custom: {result}"

            Tool.from_tool(parent, transform_fn=custom, transform_args={"a": "x", "b": "y"})
            ```

            # Using **kwargs (gets all args, transformed and untransformed)
            ```python
            async def flexible(**kwargs) -> str:
                result = await forward(**kwargs)
                return f"Got: {kwargs}"

            Tool.from_tool(parent, transform_fn=flexible, transform_args={"a": "x"})
            ```

            # Control structured outputs and schemas
            ```python
            # Custom output schema
            Tool.from_tool(parent, output_schema={
                "type": "object",
                "properties": {"status": {"type": "string"}}
            })

            # Disable structured outputs
            Tool.from_tool(parent, output_schema=None)

            # Return ToolResult for full control
            async def custom_output(**kwargs) -> ToolResult:
                result = await forward(**kwargs)
                return ToolResult(
                    content=[TextContent(text="Summary")],
                    structured_content={"processed": True}
                )
            ```
        """
        tool = Tool._ensure_tool(tool)

        transform_args = transform_args or {}

        if transform_fn is not None:
            parsed_fn = ParsedFunction.from_function(transform_fn, validate=False)
        else:
            parsed_fn = None

        # Validate transform_args
        parent_params = set(tool.parameters.get("properties", {}).keys())
        unknown_args = set(transform_args.keys()) - parent_params
        if unknown_args:
            raise ValueError(
                f"Unknown arguments in transform_args: {', '.join(sorted(unknown_args))}. "
                f"Parent tool `{tool.name}` has: {', '.join(sorted(parent_params))}"
            )

        # Always create the forwarding transform
        schema, forwarding_fn = cls._create_forwarding_transform(tool, transform_args)

        # Handle output schema
        if output_schema is NotSet:
            # Use smart fallback: try custom function, then parent
            if transform_fn is not None:
                # parsed fn is not none here
                final_output_schema = cast(ParsedFunction, parsed_fn).output_schema
                if final_output_schema is None:
                    # Explicit no-data returns must not inherit the parent schema.
                    # Use resolved hints so postponed annotations behave the same way.
                    return_type = _strip_input_required(
                        cast(ParsedFunction, parsed_fn).return_type
                    )
                    if return_type in (None, type(None)) or issubclass_safe(
                        return_type, ToolResult
                    ):
                        final_output_schema = None
                    else:
                        final_output_schema = tool.output_schema
            else:
                final_output_schema = tool.output_schema
        else:
            final_output_schema = cast(dict | None, output_schema)

        if transform_fn is None:
            # User wants pure transformation - use forwarding_fn as the main function
            final_fn = forwarding_fn
            final_schema = schema
        else:
            # parsed fn is not none here
            parsed_fn = cast(ParsedFunction, parsed_fn)
            # User provided custom function - merge schemas
            final_fn = transform_fn

            has_kwargs = cls._function_has_kwargs(transform_fn)

            # Validate function parameters against transformed schema
            fn_params = set(parsed_fn.input_schema.get("properties", {}).keys())
            transformed_params = set(schema.get("properties", {}).keys())

            if not has_kwargs:
                # Without **kwargs, function must declare all transformed params
                # Check if function is missing any parameters required after transformation
                missing_params = transformed_params - fn_params
                if missing_params:
                    raise ValueError(
                        f"Function missing parameters required after transformation: "
                        f"{', '.join(sorted(missing_params))}. "
                        f"Function declares: {', '.join(sorted(fn_params))}"
                    )

                # ArgTransform takes precedence over function signature
                # Start with function schema as base, then override with transformed schema
                final_schema = cls._merge_schema_with_precedence(
                    parsed_fn.input_schema,
                    schema,
                    structural_override_properties=frozenset(
                        cls._retyped_arguments(transform_args)
                    ),
                    explicit_required_properties=cls._arg_transform_explicit_required_names(
                        transform_args
                    ),
                )
            else:
                # With **kwargs, function can access all transformed params
                # ArgTransform takes precedence over function signature
                # No validation needed - kwargs makes everything accessible

                # Start with function schema as base, then override with transformed schema
                final_schema = cls._merge_schema_with_precedence(
                    parsed_fn.input_schema,
                    schema,
                    structural_override_properties=frozenset(
                        cls._retyped_arguments(transform_args)
                    ),
                    explicit_required_properties=cls._arg_transform_explicit_required_names(
                        transform_args
                    ),
                )

        # Additional validation: check for naming conflicts after transformation
        if transform_args:
            new_names = []
            for old_name in parent_params:
                transform = transform_args.get(old_name, ArgTransform())

                if transform.hide:
                    continue

                if transform.name is not NotSet:
                    new_names.append(transform.name)
                else:
                    new_names.append(old_name)

            # Check for duplicate names after transformation
            name_counts = {}
            for arg_name in new_names:
                name_counts[arg_name] = name_counts.get(arg_name, 0) + 1

            duplicates = [
                arg_name for arg_name, count in name_counts.items() if count > 1
            ]
            if duplicates:
                raise ValueError(
                    f"Multiple arguments would be mapped to the same names: "
                    f"{', '.join(sorted(duplicates))}"
                )

        final_name = name or tool.name
        final_version = version if not isinstance(version, NotSetT) else tool.version
        final_description = (
            description if not isinstance(description, NotSetT) else tool.description
        )
        final_title = title if not isinstance(title, NotSetT) else tool.title
        final_meta = _apply_meta_override(tool.meta, meta)
        final_annotations = (
            annotations if not isinstance(annotations, NotSetT) else tool.annotations
        )

        transformed_tool = cls(
            fn=final_fn,
            return_type=parsed_fn.return_type if parsed_fn is not None else None,
            forwarding_fn=forwarding_fn,
            parent_tool=tool,
            name=final_name,
            version=final_version,
            title=final_title,
            description=final_description,
            icons=tool.icons,
            parameters=final_schema,
            output_schema=final_output_schema,
            tags=tags or tool.tags,
            annotations=final_annotations,
            meta=final_meta,
            transform_args=transform_args,
            auth=tool.auth,
            task_config=tool.task_config,
            execution=tool.execution,
        )
        transformed_tool._result_transforms = tool._result_transforms

        return transformed_tool

    @classmethod
    def _create_forwarding_transform(
        cls,
        parent_tool: Tool,
        transform_args: dict[str, ArgTransform] | None,
    ) -> tuple[dict[str, Any], Callable[..., Any]]:
        """Create schema and forwarding function that encapsulates all transformation logic.

        This method builds a new JSON schema for the transformed tool and creates a
        forwarding function that validates arguments against the new schema and maps
        them back to the parent tool's expected arguments.

        Args:
            parent_tool: The original tool to transform.
            transform_args: Dictionary defining how to transform each argument.

        Returns:
            A tuple containing:
            - The new JSON schema for the transformed tool as a dictionary
            - Async function that validates and forwards calls to the parent tool
        """

        # Build transformed schema and mapping
        # Deep copy to prevent mutations from corrupting the parent tool's schema
        parent_defs = deepcopy(parent_tool.parameters.get("$defs", {}))
        parent_props = deepcopy(parent_tool.parameters.get("properties", {}))
        parent_required = set(parent_tool.parameters.get("required", []))

        new_props = {}
        new_required = set()
        new_to_old = {}
        hidden_defaults = {}  # Track hidden parameters with constant values

        for old_name, old_schema in parent_props.items():
            # Check if parameter is in transform_args
            if transform_args and old_name in transform_args:
                transform = transform_args[old_name]
            else:
                # Default behavior - pass through (no transformation)
                transform = ArgTransform()  # Default ArgTransform with no changes

            # Handle hidden parameters with defaults
            if transform.hide:
                # Validate that hidden parameters without user defaults have parent defaults
                has_user_default = (
                    transform.default is not NotSet
                    or transform.default_factory is not NotSet
                )
                if not has_user_default and old_name in parent_required:
                    raise ValueError(
                        f"Hidden parameter '{old_name}' has no default value in parent tool "
                        f"and no default or default_factory provided in ArgTransform. Either provide a default "
                        f"or default_factory in ArgTransform or don't hide required parameters."
                    )
                if has_user_default:
                    # Store info for later factory calling or direct value
                    hidden_defaults[old_name] = transform
                # Skip adding to schema (not exposed to clients)
                continue

            transform_result = cls._apply_single_transform(
                old_name,
                old_schema,
                transform,
                old_name in parent_required,
            )

            if transform_result:
                new_name, new_schema, is_required, extracted_defs = transform_result
                new_props[new_name] = new_schema
                new_to_old[new_name] = old_name
                if is_required:
                    new_required.add(new_name)
                # Hoist any $defs introduced by an ArgTransform(type=...) so that
                # $ref values like "#/$defs/..." resolve at the schema root.
                # Fail loudly on key collisions whose schemas differ, since
                # silently overwriting would point earlier $ref values at the
                # wrong type. Function tools prune generated titles from their
                # definitions, so titles don't count as a difference.
                for def_name, def_schema in extracted_defs.items():
                    existing = parent_defs.setdefault(def_name, def_schema)
                    if _without_titles(existing) != _without_titles(def_schema):
                        raise ValueError(
                            f"$defs collision for '{def_name}': an ArgTransform "
                            f"introduces a definition with the same name as an "
                            f"existing $defs entry but a different schema. "
                            f"Rename one of the colliding types to avoid the "
                            f"conflict."
                        )

        schema = {
            "type": "object",
            "properties": new_props,
            # Iterate props (not the set) for deterministic ordering
            "required": [p for p in new_props if p in new_required],
            "additionalProperties": False,
        }

        if parent_defs:
            schema["$defs"] = parent_defs
            schema = compress_schema(schema)

        renamed_args = {old: new for new, old in new_to_old.items() if old != new}

        # Create forwarding function that closes over everything it needs
        async def _forward(**kwargs: Any):
            # Validate arguments
            valid_args = set(new_props.keys())
            provided_args = set(kwargs.keys())
            unknown_args = provided_args - valid_args

            if unknown_args:
                raise ValidationError(
                    f"Got unexpected keyword argument(s): {', '.join(sorted(unknown_args))}",
                    log_level=logging.WARNING,
                )

            # Check required arguments
            missing_args = new_required - provided_args
            if missing_args:
                raise ValidationError(
                    f"Missing required argument(s): {', '.join(sorted(missing_args))}",
                    log_level=logging.WARNING,
                )

            # Map arguments to parent names
            parent_args = {}
            for new_name, value in kwargs.items():
                old_name = new_to_old.get(new_name, new_name)
                parent_args[old_name] = value

            # Add hidden defaults (constant values for hidden parameters)
            for old_name, transform in hidden_defaults.items():
                if transform.default is not NotSet:
                    parent_args[old_name] = transform.default
                elif transform.default_factory is not NotSet:
                    # Type check to ensure default_factory is callable
                    if callable(transform.default_factory):
                        parent_args[old_name] = transform.default_factory()

            try:
                return await parent_tool.run(parent_args)
            except ValidationError as exc:
                # Report the parent's errors under this tool's argument names.
                cause = exc.__cause__
                if not renamed_args or not isinstance(cause, PydanticValidationError):
                    raise
                renamed = _rename_error_locations(cause, renamed_args)
                raise ValidationError(
                    str(renamed), log_level=exc.log_level
                ) from renamed

        return schema, _forward

    @staticmethod
    def _apply_single_transform(
        old_name: str,
        old_schema: dict[str, Any],
        transform: ArgTransform,
        is_required: bool,
    ) -> tuple[str, dict[str, Any], bool, dict[str, Any]] | None:
        """Apply transformation to a single parameter.

        This method handles the transformation of a single argument according to
        the specified transformation rules.

        Args:
            old_name: Original name of the parameter.
            old_schema: Original JSON schema for the parameter.
            transform: ArgTransform object specifying how to transform the parameter.
            is_required: Whether the original parameter was required.

        Returns:
            Tuple of (new_name, new_schema, new_is_required, extracted_defs) if
            parameter should be kept, None if parameter should be dropped.
            extracted_defs contains any $defs pulled off a type transform so the
            caller can hoist them to the schema root.
        """
        if transform.hide:
            return None

        # Handle name transformation - ensure we always have a string
        if transform.name is not NotSet:
            new_name = transform.name if transform.name is not None else old_name
        else:
            new_name = old_name

        # Ensure new_name is always a string
        if not isinstance(new_name, str):
            new_name = old_name

        new_schema = old_schema.copy()

        # Handle description transformation
        if transform.description is not NotSet:
            if transform.description is None:
                new_schema.pop("description", None)  # Remove description
            else:
                new_schema["description"] = transform.description

        # Handle required transformation first
        if transform.required is not NotSet:
            is_required = bool(transform.required)
            if transform.required is True:
                # Remove any existing default when making required
                new_schema.pop("default", None)

        # Handle default value transformation (only if not making required)
        if transform.default is not NotSet and transform.required is not True:
            new_schema["default"] = transform.default
            is_required = False

        # Handle type transformation
        extracted_defs: dict[str, Any] = {}
        if transform.type is not NotSet:
            # Use TypeAdapter to get proper JSON schema for the type
            type_schema = get_cached_typeadapter(transform.type).json_schema(
                schema_generator=ParameterJsonSchema
            )
            # Strip $defs from the type schema so they can be hoisted to the
            # root of the parent schema by the caller. Otherwise they would be
            # nested inside this property while $ref values still point to
            # "#/$defs/..." at the root, leaving the references dangling.
            extracted_defs = type_schema.pop("$defs", {})
            preserved = _strip_structural_schema_keys(new_schema)
            new_schema = {**type_schema, **preserved}

        # Handle examples transformation
        if transform.examples is not NotSet:
            new_schema["examples"] = transform.examples

        return new_name, new_schema, is_required, extracted_defs

    @staticmethod
    def _retyped_arguments(
        transform_args: dict[str, ArgTransform] | None,
    ) -> dict[str, Any]:
        """Types set by `ArgTransform(type=...)`, by the argument's visible name."""
        types: dict[str, Any] = {}
        for old_name, transform in (transform_args or {}).items():
            if transform.hide or transform.type is NotSet:
                continue
            if transform.name is not NotSet and transform.name is not None:
                types[transform.name] = transform.type
            else:
                types[old_name] = transform.type
        return types

    @staticmethod
    def _arg_transform_explicit_required_names(
        transform_args: dict[str, ArgTransform] | None,
    ) -> frozenset[str]:
        if not transform_args:
            return frozenset()
        names: set[str] = set()
        for old_name, transform in transform_args.items():
            if transform.hide or transform.required is NotSet or not transform.required:
                continue
            if transform.name is not NotSet and transform.name is not None:
                names.add(transform.name)
            else:
                names.add(old_name)
        return frozenset(names)

    @staticmethod
    def _merge_schema_with_precedence(
        base_schema: dict[str, Any],
        override_schema: dict[str, Any],
        *,
        structural_override_properties: frozenset[str] | None = None,
        explicit_required_properties: frozenset[str] | None = None,
    ) -> dict[str, Any]:
        """Merge two schemas, with the override schema taking precedence.

        Args:
            base_schema: Base schema to start with
            override_schema: Schema that takes precedence for overlapping properties
            structural_override_properties: Property names whose structural schema
                comes from the override (e.g. ArgTransform(type=...) on the parent).
            explicit_required_properties: Property names marked
                ArgTransform(required=True), which never inherit a base default.

        Returns:
            Merged schema with override taking precedence
        """
        merged_props = base_schema.get("properties", {}).copy()
        merged_required = set(base_schema.get("required", []))

        override_props = override_schema.get("properties", {})
        override_required = set(override_schema.get("required", []))
        structural_override_properties = structural_override_properties or frozenset()
        explicit_required_properties = explicit_required_properties or frozenset()

        # Override properties
        for param_name, param_schema in override_props.items():
            if param_name in merged_props:
                base_param = merged_props[param_name].copy()
                if param_name in structural_override_properties:
                    structural = {
                        key: value
                        for key, value in param_schema.items()
                        if not _is_preserved_property_key(key)
                    }
                    preserved_override = _strip_structural_schema_keys(param_schema)
                    preserved_base = _strip_structural_schema_keys(base_param)
                    base_param = {**structural, **preserved_override}
                    for key, value in preserved_base.items():
                        if key in preserved_override:
                            continue
                        if (
                            key == "default"
                            and param_name in explicit_required_properties
                        ):
                            continue
                        base_param[key] = value
                elif _schema_has_structural_keys(base_param) and _structural_kind(
                    base_param
                ) != _structural_kind(param_schema):
                    param_schema = _strip_structural_schema_keys(param_schema)
                    base_param.update(param_schema)
                else:
                    if "enum" in base_param or "const" in base_param:
                        # A Literal in the transform_fn signature declares its
                        # own value set, which replaces the parent's.
                        param_schema = {
                            key: value
                            for key, value in param_schema.items()
                            if key not in ("enum", "const")
                        }
                    base_param.update(param_schema)
                merged_props[param_name] = base_param
            else:
                merged_props[param_name] = param_schema.copy()

        # Handle required parameters - override takes complete precedence
        # Start with override's required set
        final_required = override_required.copy()

        # For parameters not in override, inherit base requirement status
        # but only if they don't have a default in the final merged properties
        for param_name in merged_required:
            if param_name not in override_props:
                # Parameter not mentioned in override, keep base requirement status
                final_required.add(param_name)
            elif (
                param_name in override_props
                and "default" not in merged_props[param_name]
            ):
                # Parameter in override but no default, keep required if it was required in base
                if param_name not in override_required:
                    # Override doesn't specify it as required, and it has no default,
                    # so inherit from base
                    final_required.add(param_name)

        # Remove any parameters that have defaults (they become optional)
        for param_name, param_schema in merged_props.items():
            if "default" in param_schema:
                final_required.discard(param_name)

        # Merge $defs from both schemas, with override taking precedence
        merged_defs = base_schema.get("$defs", {}).copy()
        override_defs = override_schema.get("$defs", {})

        for def_name, def_schema in override_defs.items():
            if def_name in merged_defs:
                base_def = merged_defs[def_name].copy()
                base_def.update(def_schema)
                merged_defs[def_name] = base_def
            else:
                merged_defs[def_name] = def_schema.copy()

        result = {
            "type": "object",
            "properties": merged_props,
            # Iterate props (not the set) for deterministic ordering; keep any
            # required names not present in properties (sorted) rather than
            # silently dropping them.
            "required": [p for p in merged_props if p in final_required]
            + sorted(final_required - set(merged_props)),
            "additionalProperties": False,
        }

        if merged_defs:
            result["$defs"] = merged_defs
            result = compress_schema(result)

        return result

    @staticmethod
    def _function_has_kwargs(fn: Callable[..., Any]) -> bool:
        """Check if function accepts **kwargs.

        This determines whether a custom function can accept arbitrary keyword arguments,
        which affects how schemas are merged during tool transformation.

        Args:
            fn: Function to inspect.

        Returns:
            True if the function has a **kwargs parameter, False otherwise.
        """
        sig = inspect.signature(fn)
        return any(
            p.kind == inspect.Parameter.VAR_KEYWORD for p in sig.parameters.values()
        )


def _set_visibility_metadata(tool: Tool, *, enabled: bool) -> None:
    """Set visibility state in tool metadata.

    This uses the same metadata format as the Visibility transform,
    so tools marked here will be filtered by the standard visibility system.

    Args:
        tool: Tool to mark.
        enabled: Whether the tool should be visible to clients.
    """
    # Import here to avoid circular imports
    from fastmcp.server.transforms.visibility import _FASTMCP_KEY, _INTERNAL_KEY

    if tool.meta is None:
        tool.meta = {_FASTMCP_KEY: {_INTERNAL_KEY: {"visibility": enabled}}}
    else:
        old_fastmcp = tool.meta.get(_FASTMCP_KEY, {})
        old_internal = old_fastmcp.get(_INTERNAL_KEY, {})
        new_internal = {**old_internal, "visibility": enabled}
        new_fastmcp = {**old_fastmcp, _INTERNAL_KEY: new_internal}
        tool.meta = {**tool.meta, _FASTMCP_KEY: new_fastmcp}


class ToolTransformConfig(FastMCPBaseModel):
    """Provides a way to transform a tool."""

    name: str | None = Field(default=None, description="The new name for the tool.")
    version: str | None = Field(
        default=None, description="The new version for the tool."
    )
    title: str | None = Field(
        default=None,
        description="The new title of the tool.",
    )
    description: str | None = Field(
        default=None,
        description="The new description of the tool.",
    )
    tags: Annotated[set[str], BeforeValidator(_convert_set_default_none)] = Field(
        default_factory=set,
        description="The new tags for the tool.",
    )
    meta: dict[str, Any] | None = Field(
        default=None,
        description="The new meta information for the tool.",
    )
    enabled: bool = Field(
        default=True,
        description="Whether the tool is enabled. If False, the tool will be hidden from clients.",
    )

    arguments: dict[str, ArgTransformConfig] = Field(
        default_factory=dict,
        description="A dictionary of argument transforms to apply to the tool.",
    )

    def apply(self, tool: Tool) -> TransformedTool:
        """Create a TransformedTool from a provided tool and this transformation configuration."""

        tool_changes: dict[str, Any] = self.model_dump(
            exclude_unset=True, exclude={"arguments", "enabled"}
        )

        transformed = TransformedTool.from_tool(
            tool=tool,
            **tool_changes,
            transform_args={k: v.to_arg_transform() for k, v in self.arguments.items()},
        )

        # Set visibility metadata if enabled was explicitly provided.
        # This allows enabled=True to override an earlier disable (later transforms win).
        if "enabled" in self.model_fields_set:
            _set_visibility_metadata(transformed, enabled=self.enabled)

        return transformed


def apply_transformations_to_tools(
    tools: dict[str, Tool],
    transformations: dict[str, ToolTransformConfig],
) -> dict[str, Tool]:
    """Apply a list of transformations to a list of tools. Tools that do not have any transformations
    are left unchanged.

    Note: tools dict is keyed by prefixed key (e.g., "tool:my_tool"),
    but transformations are keyed by tool name (e.g., "my_tool").
    """

    transformed_tools: dict[str, Tool] = {}

    for tool_key, tool in tools.items():
        # Look up transformation by tool name, not prefixed key
        if transformation := transformations.get(tool.name):
            transformed = transformation.apply(tool)
            transformed_tools[transformed.key] = transformed
            continue

        transformed_tools[tool_key] = tool

    return transformed_tools
