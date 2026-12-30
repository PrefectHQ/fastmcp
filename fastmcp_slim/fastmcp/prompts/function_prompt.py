"""Standalone @prompt decorator for FastMCP."""

from __future__ import annotations

import functools
import inspect
import json
import logging
from collections.abc import Callable
from dataclasses import dataclass, field
from types import MethodType
from typing import (
    Any,
    Literal,
    Protocol,
    TypeVar,
    cast,
    get_type_hints,
    overload,
    runtime_checkable,
)

import pydantic_core
from mcp_types import Icon
from pydantic.fields import FieldInfo
from pydantic.json_schema import SkipJsonSchema

from fastmcp.exceptions import PromptError, ValidationError
from fastmcp.prompts.base import Prompt, PromptArgument, PromptResult
from fastmcp.utilities.async_utils import (
    call_sync_fn_in_threadpool,
    is_coroutine_function,
)
from fastmcp.utilities.authorization import AuthCheck
from fastmcp.utilities.components import apply_enabled_visibility
from fastmcp.utilities.docstring_parsing import ParsedDocstring, parse_docstring
from fastmcp.utilities.json_schema import compress_schema
from fastmcp.utilities.logging import get_logger
from fastmcp.utilities.types import (
    ParameterJsonSchema,
    get_cached_typeadapter,
    get_function_type_hints,
)

F = TypeVar("F", bound=Callable[..., Any])

logger = get_logger(__name__)


class _PromptBodyError(Exception):
    """Carries a pydantic ValidationError raised inside a sync prompt body."""

    def __init__(self, original: pydantic_core.ValidationError) -> None:
        self.original = original


@functools.lru_cache(maxsize=5000)
def _wrap_sync_body_errors(fn: Callable[..., Any]) -> Callable[..., Any]:
    """Wrap a sync prompt callable so body ValidationErrors are distinguishable
    from argument-validation errors raised by TypeAdapter.validate_python()."""

    def wrapper(*args: Any, **kwargs: Any) -> Any:
        try:
            return fn(*args, **kwargs)
        except pydantic_core.ValidationError as e:
            raise _PromptBodyError(e) from None

    try:
        resolved_hints = get_type_hints(fn, include_extras=True)
    except Exception:
        resolved_hints = {}
    sig = inspect.signature(fn)
    annotations: dict[str, Any] = {}
    for param_name, param in sig.parameters.items():
        if param_name in resolved_hints:
            annotations[param_name] = resolved_hints[param_name]
        elif param.annotation is not inspect.Parameter.empty:
            annotations[param_name] = param.annotation
    if "return" in resolved_hints:
        annotations["return"] = resolved_hints["return"]
    elif sig.return_annotation is not inspect.Signature.empty:
        annotations["return"] = sig.return_annotation

    cast(Any, wrapper).__signature__ = sig
    wrapper.__annotations__ = annotations
    wrapper.__name__ = getattr(fn, "__name__", "wrapper")
    wrapper.__doc__ = getattr(fn, "__doc__", None)
    wrapper.__module__ = getattr(fn, "__module__", wrapper.__module__)
    wrapper.__qualname__ = getattr(fn, "__qualname__", wrapper.__qualname__)
    return wrapper


@runtime_checkable
class DecoratedPrompt(Protocol):
    """Protocol for functions decorated with @prompt."""

    __fastmcp__: PromptMeta

    def __call__(self, *args: Any, **kwargs: Any) -> Any: ...


@dataclass(frozen=True, kw_only=True)
class PromptMeta:
    """Metadata attached to functions by the @prompt decorator."""

    type: Literal["prompt"] = field(default="prompt", init=False)
    name: str | None = None
    version: str | int | None = None
    title: str | None = None
    description: str | None = None
    icons: list[Icon] | None = None
    tags: set[str] | None = None
    meta: dict[str, Any] | None = None
    auth: AuthCheck | list[AuthCheck] | None = None
    enabled: bool = True


class FunctionPrompt(Prompt):
    """A prompt that is a function."""

    fn: SkipJsonSchema[Callable[..., Any]]

    @classmethod
    def from_function(
        cls,
        fn: Callable[..., Any],
        *,
        metadata: PromptMeta | None = None,
        # Keep individual params for backwards compat
        name: str | None = None,
        version: str | int | None = None,
        title: str | None = None,
        description: str | None = None,
        icons: list[Icon] | None = None,
        tags: set[str] | None = None,
        meta: dict[str, Any] | None = None,
        auth: AuthCheck | list[AuthCheck] | None = None,
    ) -> FunctionPrompt:
        """Create a Prompt from a function.

        Args:
            fn: The function to wrap
            metadata: PromptMeta object with all configuration. If provided,
                individual parameters must not be passed.
            name, title, etc.: Individual parameters for backwards compatibility.
                Cannot be used together with metadata parameter.

        The function can return:
        - str: wrapped as single user Message
        - list[Message | str]: converted to list[Message]
        - PromptResult: used directly
        """
        # Check mutual exclusion
        individual_params_provided = any(
            x is not None
            for x in [name, version, title, description, icons, tags, meta, auth]
        )

        if metadata is not None and individual_params_provided:
            raise TypeError(
                "Cannot pass both 'metadata' and individual parameters to from_function(). "
                "Use metadata alone or individual parameters alone."
            )

        # Build metadata from kwargs if not provided
        if metadata is None:
            metadata = PromptMeta(
                name=name,
                version=version,
                title=title,
                description=description,
                icons=icons,
                tags=tags,
                meta=meta,
                auth=auth,
            )

        func_name = (
            metadata.name or getattr(fn, "__name__", None) or fn.__class__.__name__
        )

        if func_name == "<lambda>":
            raise ValueError("You must provide a name for lambda functions")

        # Reject signatures that cannot be represented by MCP's named
        # prompt arguments
        sig = inspect.signature(fn)
        for param in sig.parameters.values():
            if param.kind == inspect.Parameter.POSITIONAL_ONLY:
                raise ValueError(
                    "Functions with positional-only parameters are not "
                    "supported as prompts because MCP passes prompt arguments "
                    "by name. Replace them with standard parameters that can be "
                    "passed as keywords."
                )
            if param.kind == inspect.Parameter.VAR_POSITIONAL:
                raise ValueError("Functions with *args are not supported as prompts")
            if param.kind == inspect.Parameter.VAR_KEYWORD:
                raise ValueError("Functions with **kwargs are not supported as prompts")

        # Parse the outer docstring (before unwrapping) to preserve the class
        # docstring as the prompt description for callable class instances.
        outer_docstring = parse_docstring(fn)

        # if the fn is a callable class, we need to get the __call__ method from here out
        if not inspect.isroutine(fn) and not isinstance(fn, functools.partial):
            fn = fn.__call__
        # if the fn is a staticmethod, we need to work with the underlying function
        if isinstance(fn, staticmethod):
            fn = fn.__func__

        # Resolve annotations on the normalized callable. A partial keeps its
        # exposed signature above, but its annotations live on the wrapped fn.
        hint_source = fn.func if isinstance(fn, functools.partial) else fn
        try:
            param_hints = get_type_hints(hint_source, include_extras=True)
        except Exception:
            param_hints = {}

        # For callable classes, argument descriptions must come from
        # __call__'s docstring — where the exposed parameters are actually
        # declared. The class docstring's Args section, if any, typically
        # describes __init__, so falling back to it would risk injecting
        # constructor docs into __call__'s arguments on overlapping names.
        # The description, however, comes from the class docstring (which
        # describes what the prompt IS) when present.
        inner_docstring = parse_docstring(fn)
        parsed_docstring = ParsedDocstring(
            description=outer_docstring.description or inner_docstring.description,
            parameters=inner_docstring.parameters,
        )
        description = (
            metadata.description
            if metadata.description is not None
            else parsed_docstring.description
        )

        # Transform Context type annotations to Depends() for unified DI
        from fastmcp.server.dependencies import (
            transform_context_annotations,
            without_injected_parameters,
        )

        fn = transform_context_annotations(fn)

        # Wrap fn to handle dependency resolution internally
        wrapped_fn = without_injected_parameters(fn)
        type_adapter = get_cached_typeadapter(wrapped_fn)
        parameters = type_adapter.json_schema(schema_generator=ParameterJsonSchema)
        parameters = compress_schema(parameters, prune_titles=True)

        # Inject parameter descriptions from the docstring into the schema.
        # Explicit annotations (Field(description=...), Annotated[x, "..."])
        # already have a "description" key and take precedence.
        if parsed_docstring.parameters:
            properties = parameters.get("properties", {})
            for param_name, param_desc in parsed_docstring.parameters.items():
                if (
                    param_name in properties
                    and "description" not in properties[param_name]
                ):
                    properties[param_name]["description"] = param_desc

        titles = _explicit_parameter_titles(fn)

        # Convert parameters to PromptArguments
        arguments: list[PromptArgument] = []
        if "properties" in parameters:
            for param_name, param in parameters["properties"].items():
                arg_description = param.get("description")

                # For non-string parameters, append JSON schema info to help users
                # understand the expected format when passing as strings (MCP requirement)
                if param_name in sig.parameters:
                    sig_param = sig.parameters[param_name]
                    annotation = param_hints.get(param_name, sig_param.annotation)
                    if annotation != inspect.Parameter.empty and annotation is not str:
                        # Get the JSON schema for this specific parameter type
                        try:
                            param_adapter = get_cached_typeadapter(annotation)
                            param_schema = param_adapter.json_schema()

                            # Create compact schema representation
                            schema_str = json.dumps(param_schema, separators=(",", ":"))

                            # Append schema info to description
                            schema_note = (
                                "Provide a value matching the following JSON schema: "
                                f"{schema_str}. Encode non-string values as JSON."
                            )
                            if arg_description:
                                arg_description = f"{arg_description}\n\n{schema_note}"
                            else:
                                arg_description = schema_note
                        except Exception as e:
                            # If schema generation fails, skip enhancement
                            logger.debug(
                                "Failed to generate schema for prompt argument %s: %s",
                                param_name,
                                e,
                            )

                arguments.append(
                    PromptArgument(
                        name=param_name,
                        title=titles.get(param_name),
                        description=arg_description,
                        required=param_name in parameters.get("required", []),
                    )
                )

        return cls(
            name=func_name,
            version=str(metadata.version) if metadata.version is not None else None,
            title=metadata.title,
            description=description,
            icons=metadata.icons,
            arguments=arguments,
            tags=metadata.tags or set(),
            fn=wrapped_fn,
            meta=apply_enabled_visibility(metadata.meta, metadata.enabled),
            auth=metadata.auth,
        )

    def _convert_string_arguments(self, kwargs: dict[str, Any]) -> dict[str, Any]:
        """Convert string arguments to expected types based on function signature."""
        from fastmcp.server.dependencies import without_injected_parameters

        wrapper_fn = without_injected_parameters(self.fn)
        sig = inspect.signature(wrapper_fn)
        try:
            type_hints = get_function_type_hints(wrapper_fn)
        except Exception:
            # Preserve the existing fallback for unresolved forward references.
            type_hints = getattr(wrapper_fn, "__annotations__", {})
        converted_kwargs = {}

        for param_name, param_value in kwargs.items():
            if param_name in sig.parameters:
                param = sig.parameters[param_name]
                annotation = type_hints.get(param_name, param.annotation)

                if annotation == inspect.Parameter.empty or not isinstance(
                    param_value, str
                ):
                    converted_kwargs[param_name] = param_value
                else:
                    # Try to convert string argument using type adapter
                    try:
                        adapter = get_cached_typeadapter(annotation)
                        # Preserve the MCP wire string when validation keeps it
                        # as a string. Non-string results still prefer JSON
                        # decoding so coercible types such as bytes and Path do
                        # not retain JSON quote characters.
                        try:
                            python_value = adapter.validate_python(param_value)
                        except (
                            ValueError,
                            TypeError,
                            pydantic_core.ValidationError,
                        ) as python_error:
                            try:
                                converted_kwargs[param_name] = adapter.validate_json(
                                    param_value
                                )
                            except pydantic_core.ValidationError:
                                # A raw error from a validator is a server fault;
                                # don't let the JSON retry's rejection mask it
                                if not isinstance(
                                    python_error, pydantic_core.ValidationError
                                ):
                                    raise python_error from None
                                raise
                        else:
                            if isinstance(python_value, str):
                                converted_kwargs[param_name] = python_value
                            else:
                                try:
                                    converted_kwargs[param_name] = (
                                        adapter.validate_json(param_value)
                                    )
                                except (
                                    ValueError,
                                    TypeError,
                                    pydantic_core.ValidationError,
                                ):
                                    converted_kwargs[param_name] = python_value
                    except pydantic_core.ValidationError as e:
                        # An unconvertible argument is a client error. Not chained,
                        # because ErrorHandlingMiddleware classifies by __cause__.
                        raise ValidationError(
                            f"Could not convert argument '{param_name}' with value '{param_value}' "
                            f"to expected type {param.annotation}. Error: {e}",
                            log_level=logging.WARNING,
                        ) from None
                    except (ValueError, TypeError) as e:
                        # Pydantic doesn't wrap these, so they signal a server-side
                        # fault such as a broken validator, not bad input
                        raise PromptError(
                            f"Could not convert argument '{param_name}' with value '{param_value}' "
                            f"to expected type {annotation}. Error: {e}"
                        ) from e
            else:
                # Parameter not in function signature, pass as-is
                converted_kwargs[param_name] = param_value

        return converted_kwargs

    async def render(
        self,
        arguments: dict[str, Any] | None = None,
    ) -> PromptResult:
        """Render the prompt with arguments."""
        # Validate required arguments
        if self.arguments:
            required = {arg.name for arg in self.arguments if arg.required}
            provided = set(arguments or {})
            missing = required - provided
            if missing:
                raise ValidationError(
                    f"Missing required arguments: {missing}",
                    log_level=logging.WARNING,
                )

        # Prepare arguments
        kwargs = arguments.copy() if arguments else {}

        # Convert string arguments to expected types BEFORE validation
        kwargs = self._convert_string_arguments(kwargs)

        # Filter out arguments that aren't in the function signature
        # This is important for security: dependencies should not be overridable
        # from external callers. self.fn is wrapped by without_injected_parameters,
        # so we only accept arguments that are in the wrapped function's signature.
        sig = inspect.signature(self.fn)
        valid_params = set(sig.parameters.keys())
        kwargs = {k: v for k, v in kwargs.items() if k in valid_params}

        # Use type adapter to validate arguments and handle Field() defaults.
        # Wrap pydantic argument-validation errors as fastmcp ValidationError
        # so they are classified as client errors, matching FunctionTool.
        # self.fn is wrapped by without_injected_parameters which handles
        # dependency resolution internally.
        if is_coroutine_function(self.fn):
            type_adapter = get_cached_typeadapter(self.fn)
            try:
                coro = type_adapter.validate_python(kwargs)
            except pydantic_core.ValidationError as e:
                raise ValidationError(str(e), log_level=logging.WARNING) from None
            result = await coro
        else:
            type_adapter = get_cached_typeadapter(_wrap_sync_body_errors(self.fn))
            try:
                # Run sync functions in threadpool to avoid blocking the event loop
                result = await call_sync_fn_in_threadpool(
                    type_adapter.validate_python, kwargs
                )
            except pydantic_core.ValidationError as e:
                raise ValidationError(str(e), log_level=logging.WARNING) from None
            except _PromptBodyError as e:
                raise e.original from None
            # Handle sync wrappers that return awaitables (e.g., partial(async_fn))
            if inspect.isawaitable(result):
                result = await result

        return self.convert_result(result)


@overload
def prompt(fn: F) -> F: ...
@overload
def prompt(
    name_or_fn: str,
    *,
    version: str | int | None = None,
    title: str | None = None,
    description: str | None = None,
    icons: list[Icon] | None = None,
    tags: set[str] | None = None,
    meta: dict[str, Any] | None = None,
    auth: AuthCheck | list[AuthCheck] | None = None,
) -> Callable[[F], F]: ...
@overload
def prompt(
    name_or_fn: None = None,
    *,
    name: str | None = None,
    version: str | int | None = None,
    title: str | None = None,
    description: str | None = None,
    icons: list[Icon] | None = None,
    tags: set[str] | None = None,
    meta: dict[str, Any] | None = None,
    auth: AuthCheck | list[AuthCheck] | None = None,
) -> Callable[[F], F]: ...


def prompt(
    name_or_fn: str | Callable[..., Any] | None = None,
    *,
    name: str | None = None,
    version: str | int | None = None,
    title: str | None = None,
    description: str | None = None,
    icons: list[Icon] | None = None,
    tags: set[str] | None = None,
    meta: dict[str, Any] | None = None,
    auth: AuthCheck | list[AuthCheck] | None = None,
) -> Any:
    """Standalone decorator to mark a function as an MCP prompt.

    Returns the original function with metadata attached. Register with a server
    using mcp.add_prompt().
    """
    if isinstance(name_or_fn, classmethod):
        raise TypeError(
            "To decorate a classmethod, use @classmethod above @prompt. "
            "See https://gofastmcp.com/servers/prompts#using-with-methods"
        )

    def attach_metadata(fn: F, prompt_name: str | None) -> F:
        metadata = PromptMeta(
            name=prompt_name,
            version=version,
            title=title,
            description=description,
            icons=icons,
            tags=tags,
            meta=meta,
            auth=auth,
        )
        target = fn.__func__ if isinstance(fn, staticmethod | MethodType) else fn
        cast(Any, target).__fastmcp__ = metadata
        return fn

    def decorator(fn: F, prompt_name: str | None) -> F:
        return attach_metadata(fn, prompt_name)

    if inspect.isroutine(name_or_fn):
        return decorator(name_or_fn, name)
    elif isinstance(name_or_fn, str):
        if name is not None:
            raise TypeError("Cannot specify name both as first argument and keyword")
        prompt_name = name_or_fn
    elif name_or_fn is None:
        prompt_name = name
    else:
        raise TypeError(f"Invalid first argument: {type(name_or_fn)}")

    def wrapper(fn: F) -> F:
        return decorator(fn, prompt_name)

    return wrapper


def _explicit_parameter_titles(fn: Callable[..., Any]) -> dict[str, str]:
    """Return the titles set with `Field(title=...)` on fn's parameters.

    The parameter schema cannot tell these apart from the titles Pydantic
    generates for every parameter, and they are pruned from it, so read them
    from the annotations and defaults instead.
    """
    try:
        hints = get_type_hints(fn, include_extras=True)
    except Exception:
        # Unresolvable annotations: titles set as defaults still count.
        hints = {}
    titles: dict[str, str] = {}
    for name, param in inspect.signature(fn).parameters.items():
        annotation = hints.get(name, param.annotation)
        if annotation is inspect.Parameter.empty or isinstance(annotation, str):
            annotation = Any
        default = (
            pydantic_core.PydanticUndefined
            if param.default is inspect.Parameter.empty
            else param.default
        )
        title = FieldInfo.from_annotated_attribute(annotation, default).title
        if title is not None:
            titles[name] = title
    return titles
