"""Common types used across FastMCP."""

import base64
import inspect
import mimetypes
import os
from collections.abc import Callable, Iterator
from dataclasses import is_dataclass
from functools import lru_cache
from pathlib import Path
from types import EllipsisType, UnionType
from typing import (
    Annotated,
    Any,
    Literal,
    Protocol,
    TypeAlias,
    Union,
    cast,
    get_args,
    get_origin,
    get_type_hints,
)
from urllib.parse import quote

import mcp_types
from mcp_types import Annotations, ContentBlock, ModelPreferences, SamplingMessage
from pydantic import AnyUrl, BaseModel, ConfigDict, Field, TypeAdapter, UrlConstraints
from pydantic.json_schema import GenerateJsonSchema, JsonSchemaMode, JsonSchemaValue
from pydantic_core import CoreSchema, core_schema
from typing_extensions import TypeAliasType, TypeVar

T = TypeVar("T", default=Any)

CacheScope = Literal["public", "private"]
"""Whether a cached result may be shared across authorization contexts ("public") or reused only within the one that produced it ("private")."""

# MCP SDK v2 dropped the `AnyFunction` alias; FastMCP owns it now with the same `Callable[..., Any]` meaning.
AnyFunction: TypeAlias = Callable[..., Any]

# sentinel values for optional arguments
NotSet = ...
NotSetT: TypeAlias = EllipsisType


def get_fn_name(fn: Callable[..., Any]) -> str:
    return fn.__name__  # ty: ignore[missing-attribute]


class FastMCPBaseModel(BaseModel):
    """Base model for FastMCP models."""

    model_config = ConfigDict(extra="forbid")


def is_plain_iterator(value: Any) -> bool:
    """Check whether a value is an iterator without its own serialization.

    Generators, `map()`, `zip()`, and `csv.DictReader` can be read only once, so
    a result has to collect them before it is serialized. A model, dataclass, or
    type with a Pydantic schema defines its own output, even if it can also be
    iterated.
    """
    return (
        isinstance(value, Iterator)
        and not is_dataclass(value)
        and not hasattr(type(value), "__get_pydantic_core_schema__")
    )


def has_own_serializer(annotation: Any) -> bool:
    """Check whether `Annotated` metadata decides how a value is serialized.

    `PlainSerializer`, `WrapSerializer`, and similar metadata expect the value
    the function returned, which its runtime type alone can't reveal.
    """
    if isinstance(annotation, TypeAliasType):
        return has_own_serializer(annotation.__value__)
    origin = get_origin(annotation)
    if origin is Union or origin is UnionType:
        return any(has_own_serializer(arg) for arg in get_args(annotation))
    if origin is not Annotated:
        return False
    try:
        # A type Pydantic can't build a schema for never runs its serializer.
        get_cached_typeadapter(annotation)
        # `Any` adds no serialization, so any that appears is the metadata's.
        schema: Any = TypeAdapter(Annotated[Any, *annotation.__metadata__]).core_schema
    except Exception:
        return False
    while isinstance(schema, dict):
        if "serialization" in schema:
            return True
        schema = schema.get("schema")
    return has_own_serializer(annotation.__origin__)


def get_function_type_hints(fn: Callable[..., Any]) -> dict[str, Any]:
    """Resolve a function's type hints, keeping `Annotated` metadata."""
    return get_type_hints(fn, include_extras=True)


@lru_cache(maxsize=5000)
def get_cached_typeadapter(cls: T) -> TypeAdapter[T]:
    """
    TypeAdapters are heavy objects, and in an application context we'd typically
    create them once in a global scope and reuse them as often as possible.
    However, this isn't feasible for user-generated functions. Instead, we use a
    cache to minimize the cost of creating them as much as possible.
    """
    # For functions, process annotations to handle forward references and convert
    # Annotated[Type, "string"] to Annotated[Type, Field(description="string")]
    if inspect.isfunction(cls) or inspect.ismethod(cls):
        if hasattr(cls, "__annotations__") and cls.__annotations__:
            try:
                # Resolve forward references first
                resolved_hints = get_function_type_hints(cls)
            except Exception:
                # If forward reference resolution fails, use original annotations
                resolved_hints = cls.__annotations__

            # Process annotations to convert string descriptions to Fields
            processed_hints = {}

            for name, annotation in resolved_hints.items():
                # Check if this is Annotated[Type, "string"] and convert to Annotated[Type, Field(description="string")]
                if (
                    get_origin(annotation) is Annotated
                    and len(get_args(annotation)) == 2
                    and isinstance(get_args(annotation)[1], str)
                ):
                    base_type, description = get_args(annotation)
                    processed_hints[name] = Annotated[
                        base_type, Field(description=description)
                    ]
                else:
                    processed_hints[name] = annotation

            # Create new function if annotations changed
            if processed_hints != cls.__annotations__:
                import types

                # Handle both functions and methods
                if inspect.ismethod(cls):
                    actual_func = cls.__func__
                    code = actual_func.__code__  # ty: ignore[missing-attribute]
                    globals_dict = actual_func.__globals__  # ty: ignore[missing-attribute]
                    name = actual_func.__name__  # ty: ignore[missing-attribute]
                    defaults = actual_func.__defaults__  # ty: ignore[missing-attribute]
                    kwdefaults = actual_func.__kwdefaults__  # ty: ignore[missing-attribute]
                    closure = actual_func.__closure__  # ty: ignore[missing-attribute]
                else:
                    code = cls.__code__
                    globals_dict = cls.__globals__
                    name = cls.__name__
                    defaults = cls.__defaults__
                    kwdefaults = cls.__kwdefaults__
                    closure = cls.__closure__

                new_func = types.FunctionType(
                    code,
                    globals_dict,
                    name,
                    defaults,
                    closure,
                )
                new_func.__dict__.update(cls.__dict__)
                new_func.__module__ = cls.__module__
                new_func.__qualname__ = getattr(cls, "__qualname__", cls.__name__)
                new_func.__annotations__ = processed_hints
                new_func.__kwdefaults__ = kwdefaults

                if inspect.ismethod(cls):
                    new_method = types.MethodType(new_func, cls.__self__)
                    return TypeAdapter(new_method)  # ty:ignore[invalid-type-form]
                else:
                    return TypeAdapter(new_func)  # ty:ignore[invalid-type-form]

    return TypeAdapter(cls)


class ParameterJsonSchema(GenerateJsonSchema):
    """JSON schema generator for the parameters of tools, prompts and templates.

    A parameter can default to `None` without accepting `None`, as in
    `Annotated[int, Field(default=None)]`: callers may omit it, but may not send
    null. Pydantic still writes `"default": null` next to `"type": "integer"`,
    advertising a default the schema itself rejects. This generator leaves
    `"default": null` out whenever the value's own schema rejects `None`, so the
    parameter reads as optional and non-nullable. Defaults of types that do
    accept `None` (`int | None`, `Any`) are kept.
    """

    _definitions: list[CoreSchema]

    def generate(
        self, schema: CoreSchema, mode: JsonSchemaMode = "validation"
    ) -> JsonSchemaValue:
        self._definitions = (
            list(schema["definitions"]) if schema["type"] == "definitions" else []
        )
        return super().generate(schema, mode=mode)

    def default_schema(self, schema: core_schema.WithDefaultSchema) -> JsonSchemaValue:
        json_schema = super().default_schema(schema)
        if json_schema.get("default", ...) is None and not self._accepts_none(
            schema["schema"]
        ):
            json_schema.pop("default")
        return json_schema

    def _accepts_none(
        self, core: CoreSchema, seen: frozenset[str] = frozenset()
    ) -> bool:
        """Whether `core` accepts `None`, read from its structure.

        Validators are never run here: they are application code and may fail
        or have side effects on a value nobody sent. Any schema whose answer
        depends on a validator (or that isn't recognized) counts as accepting
        `None`, so its default is kept.
        """
        # Read as a plain mapping: the keys checked depend on the schema type.
        schema = cast(dict[str, Any], core)
        kind = schema["type"]
        if kind in _REJECTS_NONE:
            return False
        if kind == "literal":
            return None in schema["expected"]
        if kind == "union":
            return any(
                self._accepts_none(
                    choice[0] if isinstance(choice, tuple) else choice, seen
                )
                for choice in schema["choices"]
            )
        if kind in ("default", "function-after", "definitions"):
            return self._accepts_none(schema["schema"], seen)
        if kind == "model":
            if schema.get("root_model"):
                return self._accepts_none(schema["schema"], seen)
            return False
        if kind == "lax-or-strict":
            return self._accepts_none(schema["lax_schema"], seen)
        if kind == "json-or-python":
            return self._accepts_none(schema["python_schema"], seen)
        if kind == "definition-ref":
            ref = schema["schema_ref"]
            if ref in seen:
                return True
            for definition in self._definitions:
                if definition.get("ref") == ref:
                    return self._accepts_none(definition, seen | {ref})
            return True
        return True


# Core schema types that never accept `None` on their own.
_REJECTS_NONE = frozenset(
    {
        "int",
        "float",
        "decimal",
        "str",
        "bytes",
        "bool",
        "complex",
        "date",
        "time",
        "datetime",
        "timedelta",
        "list",
        "tuple",
        "set",
        "frozenset",
        "dict",
        "typed-dict",
        "dataclass",
        "dataclass-args",
        "model-fields",
        "tagged-union",
        "url",
        "multi-host-url",
        "uuid",
        "enum",
        "is-instance",
        "is-subclass",
    }
)


def issubclass_safe(cls: type, base: type) -> bool:
    """Check if cls is a subclass of base, even if cls is a type variable."""
    try:
        if origin := get_origin(cls):
            return issubclass_safe(origin, base)
        return issubclass(cls, base)
    except TypeError:
        return False


def is_class_member_of_type(cls: Any, base: type) -> bool:
    """
    Check if cls is a member of base, even if cls is a type variable.

    Base can be a type, a UnionType, or an Annotated type. Generic types are not
    considered members (e.g. T is not a member of list[T]).
    """
    origin = get_origin(cls)
    # Handle both types of unions: UnionType (from types module, used with | syntax)
    # and typing.Union (used with Union[] syntax)
    if origin is UnionType or origin == Union:
        return any(is_class_member_of_type(arg, base) for arg in get_args(cls))
    elif origin is Annotated:
        # For Annotated[T, ...], check if T is a member of base
        args = get_args(cls)
        if args:
            return is_class_member_of_type(args[0], base)
        return False
    else:
        return issubclass_safe(cls, base)


def find_kwarg_by_type(fn: Callable, kwarg_type: type) -> str | None:
    """
    Find the name of the kwarg that is of type kwarg_type.

    Includes union types that contain the kwarg_type, as well as Annotated types.
    """
    if inspect.ismethod(fn) and hasattr(fn, "__func__"):
        fn = fn.__func__

    # Try to get resolved type hints
    try:
        # Use include_extras=True to preserve Annotated metadata
        type_hints = get_type_hints(fn, include_extras=True)
    except Exception:
        # If resolution fails, use raw annotations if they exist
        type_hints = getattr(fn, "__annotations__", {})

    sig = inspect.signature(fn)
    for name, param in sig.parameters.items():
        # Use resolved hint if available, otherwise raw annotation
        annotation = type_hints.get(name, param.annotation)
        if is_class_member_of_type(annotation, kwarg_type):
            return name
    return None


def create_function_without_params(
    fn: Callable[..., Any], exclude_params: list[str]
) -> Callable[..., Any]:
    """
    Create a new function with the same code but without the specified parameters in annotations.

    This is used to exclude parameters from type adapter processing when they can't be serialized.
    The excluded parameters are removed from the function's __annotations__ dictionary.
    """
    import types

    if inspect.ismethod(fn):
        actual_func = fn.__func__
        code = actual_func.__code__  # ty: ignore[missing-attribute]
        globals_dict = actual_func.__globals__  # ty: ignore[missing-attribute]
        name = actual_func.__name__  # ty: ignore[missing-attribute]
        defaults = actual_func.__defaults__  # ty: ignore[missing-attribute]
        closure = actual_func.__closure__  # ty: ignore[missing-attribute]
    else:
        code = fn.__code__  # ty: ignore[missing-attribute]
        globals_dict = fn.__globals__  # ty: ignore[missing-attribute]
        name = fn.__name__  # ty: ignore[missing-attribute]
        defaults = fn.__defaults__  # ty: ignore[missing-attribute]
        closure = fn.__closure__  # ty: ignore[missing-attribute]

    # Create a copy of annotations without the excluded parameters
    original_annotations = getattr(fn, "__annotations__", {})
    new_annotations = {
        k: v for k, v in original_annotations.items() if k not in exclude_params
    }

    # Create new signature without the excluded parameters
    sig = inspect.signature(fn)
    new_params = [
        param for name, param in sig.parameters.items() if name not in exclude_params
    ]
    new_sig = inspect.Signature(new_params, return_annotation=sig.return_annotation)

    new_func = types.FunctionType(
        code,
        globals_dict,
        name,
        defaults,
        closure,
    )
    new_func.__dict__.update(fn.__dict__)
    new_func.__module__ = fn.__module__
    new_func.__qualname__ = getattr(fn, "__qualname__", fn.__name__)  # ty: ignore[missing-attribute]
    new_func.__annotations__ = new_annotations
    new_func.__signature__ = new_sig  # type: ignore[attr-defined]  # ty:ignore[missing-attribute]

    if inspect.ismethod(fn):
        return types.MethodType(new_func, fn.__self__)
    else:
        return new_func


class Image:
    """Helper class for returning images from tools."""

    def __init__(
        self,
        path: str | Path | None = None,
        data: bytes | None = None,
        format: str | None = None,
        annotations: Annotations | None = None,
    ):
        if path is None and data is None:
            raise ValueError("Either path or data must be provided")
        if path is not None and data is not None:
            raise ValueError("Only one of path or data can be provided")

        self.path = self._get_expanded_path(path)
        self.data = data
        self._format = format
        self._mime_type = self._get_mime_type()
        self.annotations = annotations

    @staticmethod
    def _get_expanded_path(path: str | Path | None) -> Path | None:
        """Expand environment variables and user home in path."""
        return Path(os.path.expandvars(str(path))).expanduser() if path else None

    def _get_mime_type(self) -> str:
        """Get MIME type from format or guess from file extension."""
        mapping = {
            "jpg": "image/jpeg",
            "svg": "image/svg+xml",
            "tif": "image/tiff",
        }

        if self._format:
            return mapping.get(self._format.lower(), f"image/{self._format.lower()}")

        if self.path:
            # Workaround for WEBP in Py3.10
            mimetypes.add_type("image/webp", ".webp")
            mime_type, _ = mimetypes.guess_type(self.path, strict=False)
            if mime_type is not None:
                return mime_type
            return "application/octet-stream"
        return "image/png"  # default for raw binary data

    def _get_data(self) -> str:
        """Get raw image data as base64-encoded string."""
        if self.path:
            with open(self.path, "rb") as f:
                data = base64.b64encode(f.read()).decode()
        elif self.data is not None:
            data = base64.b64encode(self.data).decode()
        else:
            raise ValueError("No image data available")
        return data

    def to_image_content(
        self,
        mime_type: str | None = None,
        annotations: Annotations | None = None,
    ) -> mcp_types.ImageContent:
        """Convert to MCP ImageContent."""
        data = self._get_data()

        return mcp_types.ImageContent(
            type="image",
            data=data,
            mime_type=mime_type or self._mime_type,
            annotations=annotations or self.annotations,
        )

    def to_data_uri(self, mime_type: str | None = None) -> str:
        """Get image as a data URI."""
        data = self._get_data()
        return f"data:{mime_type or self._mime_type};base64,{data}"


class Audio:
    """Helper class for returning audio from tools."""

    def __init__(
        self,
        path: str | Path | None = None,
        data: bytes | None = None,
        format: str | None = None,
        annotations: Annotations | None = None,
    ):
        if path is None and data is None:
            raise ValueError("Either path or data must be provided")
        if path is not None and data is not None:
            raise ValueError("Only one of path or data can be provided")

        self.path = Path(os.path.expandvars(str(path))).expanduser() if path else None
        self.data = data
        self._format = format
        self._mime_type = self._get_mime_type()
        self.annotations = annotations

    def _get_mime_type(self) -> str:
        """Get MIME type from format or guess from file extension."""
        mapping = {
            "wav": "audio/wav",
            "mp3": "audio/mpeg",
            "ogg": "audio/ogg",
            "m4a": "audio/mp4",
            "flac": "audio/flac",
            "opus": "audio/ogg",
            "aac": "audio/aac",
            "webm": "audio/webm",
            "aiff": "audio/aiff",
            "aif": "audio/aiff",
        }

        if self._format:
            return mapping.get(self._format.lower(), f"audio/{self._format.lower()}")

        if self.path:
            return mapping.get(
                self.path.suffix.lower().lstrip("."), "application/octet-stream"
            )
        return "audio/wav"  # default for raw binary data

    def to_audio_content(
        self,
        mime_type: str | None = None,
        annotations: Annotations | None = None,
    ) -> mcp_types.AudioContent:
        if self.path:
            with open(self.path, "rb") as f:
                data = base64.b64encode(f.read()).decode()
        elif self.data is not None:
            data = base64.b64encode(self.data).decode()
        else:
            raise ValueError("No audio data available")

        return mcp_types.AudioContent(
            type="audio",
            data=data,
            mime_type=mime_type or self._mime_type,
            annotations=annotations or self.annotations,
        )


class File:
    """Helper class for returning file data from tools."""

    def __init__(
        self,
        path: str | Path | None = None,
        data: bytes | None = None,
        format: str | None = None,
        name: str | None = None,
        annotations: Annotations | None = None,
    ):
        if path is None and data is None:
            raise ValueError("Either path or data must be provided")
        if path is not None and data is not None:
            raise ValueError("Only one of path or data can be provided")

        self.path = Path(os.path.expandvars(str(path))).expanduser() if path else None
        self.data = data
        self._format = format
        self._mime_type = self._get_mime_type()
        self._name = name
        self.annotations = annotations

    def _get_mime_type(self) -> str:
        """Get MIME type from format or guess from file extension."""
        # Text formats whose canonical MIME type is text/*, not application/*
        mapping = {
            "plain": "text/plain",
            "txt": "text/plain",
            "text": "text/plain",
            "csv": "text/csv",
            "html": "text/html",
            "htm": "text/html",
            "md": "text/markdown",
            "markdown": "text/markdown",
        }

        if self._format:
            fmt = self._format.lower()
            return mapping.get(fmt, f"application/{fmt}")

        if self.path:
            mime_type, _ = mimetypes.guess_type(self.path)
            if mime_type:
                return mime_type

        return "application/octet-stream"

    def to_resource_content(
        self,
        mime_type: str | None = None,
        annotations: Annotations | None = None,
    ) -> mcp_types.EmbeddedResource:
        if self.path:
            with open(self.path, "rb") as f:
                raw_data = f.read()
                uri_str = self.path.resolve().as_uri()
        elif self.data is not None:
            raw_data = self.data
            # The URI extension follows the requested format, not the MIME
            # subtype (format="txt" is text/plain but should stay .txt).
            extension = (
                f".{self._format.lower()}"
                if self._format
                else f".{self._mime_type.split('/')[1]}"
            )
            if self._name:
                if Path(self._name).suffix:
                    uri_str = f"file:///{quote(self._name)}"
                else:
                    uri_str = f"file:///{quote(self._name + extension)}"
            else:
                uri_str = f"file:///resource{extension}"
        else:
            raise ValueError("No resource data available")

        mime = mime_type or self._mime_type
        # Validate the URI shape, then pass the string form to the SDK types
        # (their `uri` fields are plain `str` in the v2 SDK).
        UriType = Annotated[AnyUrl, UrlConstraints(host_required=False)]
        uri = str(TypeAdapter(UriType).validate_python(uri_str))

        if mime.startswith("text/"):
            try:
                text = raw_data.decode("utf-8")
            except UnicodeDecodeError:
                text = raw_data.decode("latin-1")
            resource = mcp_types.TextResourceContents(
                text=text,
                mime_type=mime,
                uri=uri,
            )
        else:
            data = base64.b64encode(raw_data).decode()
            resource = mcp_types.BlobResourceContents(
                blob=data,
                mime_type=mime,
                uri=uri,
            )

        return mcp_types.EmbeddedResource(
            type="resource",
            resource=resource,
            annotations=annotations or self.annotations,
        )


def replace_type(type_, type_map: dict[type, type]):
    """
    Given a (possibly generic, nested, or otherwise complex) type, replaces all
    instances of keys in type_map with their corresponding values.

    This is useful for transforming types when creating tools.

    Args:
        type_: The type to transform.
        type_map: A mapping of types to replace (keys are replaced by values).

    Examples:
    ```python
    >>> replace_type(list[int | bool], {int: str})
    list[str | bool]

    >>> replace_type(list[list[int]], {int: str})
    list[list[str]]
    ```
    """
    if type_ in type_map:
        return type_map[type_]

    origin = get_origin(type_)
    if not origin:
        return type_

    args = get_args(type_)
    new_args = tuple(replace_type(arg, type_map) for arg in args)

    if origin is UnionType:
        return Union[new_args]  # noqa: UP007
    else:
        return origin[new_args]


class ContextSamplingFallbackProtocol(Protocol):
    async def __call__(
        self,
        messages: str | list[str | SamplingMessage],
        system_prompt: str | None = None,
        temperature: float | None = None,
        max_tokens: int | None = None,
        model_preferences: ModelPreferences | str | list[str] | None = None,
    ) -> ContentBlock: ...
