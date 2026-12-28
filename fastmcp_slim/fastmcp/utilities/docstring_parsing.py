"""Extract descriptions from function docstrings.

Uses griffelib to parse Google, NumPy, and Sphinx-style docstrings. The
interface is intentionally narrow — a single function returning a
`ParsedDocstring` — so the implementation can be swapped without touching
callers.
"""

from __future__ import annotations

import inspect
import logging
from collections.abc import Callable
from dataclasses import dataclass, field
from typing import Any

_PARSERS = ("google", "numpy", "sphinx")

# Griffe's Google parser reads any unindented `word:` line followed by an
# indented block as an admonition, so prose such as `if enabled:` or `Rules:`
# parses the same way as `Note:`. Only the Google-style headings griffe leaves
# as admonitions (Napoleon's section names with no griffe section kind) count
# as structure that ends the free-form description.
_SECTION_ADMONITIONS = frozenset(
    {
        "attention",
        "caution",
        "danger",
        "error",
        "example",
        "hint",
        "important",
        "note",
        "notes",
        "raise",
        "references",
        "return",
        "see-also",
        "tip",
        "todo",
        "warning",
        "yield",
    }
)

logger = logging.getLogger("griffe")
# Griffe warns about missing type annotations in docstrings, which is noisy
# and irrelevant — we only care about descriptions.
logger.setLevel(logging.ERROR)


@dataclass(frozen=True)
class ParsedDocstring:
    """The extracted description and per-parameter descriptions from a docstring."""

    description: str | None = None
    parameters: dict[str, str] = field(default_factory=dict)


def _render_free_form_admonition(section: Any) -> str:
    """Render a non-section ``Heading:`` block back into description text.

    Griffe reports any unindented ``word:`` line followed by an indented block
    as an admonition, so prose headings such as ``Rules:`` or ``Use this tool
    when:`` arrive as one. They carry no parameter information, so they belong
    in the description rather than being discarded. The heading is the
    section's original title, so its spelling (case, hyphens) is preserved.
    """
    heading = section.title or section.value.kind
    contents = (section.value.contents or "").strip()
    if not contents:
        return f"{heading}:"
    indented = "\n".join(
        f"    {line}" if line else "" for line in contents.splitlines()
    )
    return f"{heading}:\n{indented}"


def _trim_section_tail(description: str) -> str:
    """Drop a trailing Google-style ``Heading:`` section from a description.

    Griffe's Sphinx parser reads every line up to the next ``:field:`` line as
    continuation text, so a Sphinx-style docstring that also carries a
    Google-style section (``Example:``, ``Note:``, ``Returns:``, ...) ends up
    with that section appended to the preceding parameter description. Those
    headings are sections, not parameter text, so cut the description there.
    Only unindented known section headings count; prose such as ``Rules:`` is
    kept.
    """
    lines = description.splitlines()
    for index, line in enumerate(lines):
        heading = line.strip()
        if line != heading or not heading.endswith(":"):
            continue
        name = heading.removesuffix(":").strip().lower().replace(" ", "-")
        if (
            name in _SECTION_ADMONITIONS
            or name.removesuffix("s") in _SECTION_ADMONITIONS
        ):
            trimmed = "\n".join(lines[:index]).rstrip()
            if trimmed:
                return trimmed
    return description


def parse_docstring(fn: Callable[..., Any]) -> ParsedDocstring:
    """Parse a function's docstring into a summary and parameter descriptions.

    Tries Google, NumPy, and Sphinx parsers in order. The result that extracts
    the most parameter descriptions wins; when no parser extracts parameters,
    the first one that recognizes a structured section (returns, raises, and so
    on) is used. The description is the free-form text before the first such
    section. If no parser recognizes a section, returns the full docstring as
    the description with no parameter descriptions.
    """
    doc = inspect.getdoc(fn)
    if not doc:
        return ParsedDocstring()

    # Griffe is only needed for functions that actually have docstrings. This
    # keeps its parser and model graph out of ordinary server startup.
    from griffe import Docstring, DocstringSectionKind

    # Try each parser and keep the best result. A parser that only recognized
    # a section such as Example: must not shadow a later parser that can
    # extract parameters from the same docstring (for example a Sphinx-style
    # docstring with a trailing Google-style Example: section).
    best: ParsedDocstring | None = None
    best_param_count = 0
    fallback: ParsedDocstring | None = None

    for parser in _PARSERS:
        docstring = Docstring(doc, lineno=1, parser=parser)
        sections = docstring.parse()

        description_parts: list[str] = []
        parameters: dict[str, str] = {}
        found_structured_section = False

        for section in sections:
            if section.kind == DocstringSectionKind.text:
                if not found_structured_section:
                    description_parts.append(section.value)
            elif section.kind in (
                DocstringSectionKind.parameters,
                DocstringSectionKind.other_parameters,
            ):
                for param in section.value:
                    param_description = param.description
                    if parser == "sphinx":
                        param_description = _trim_section_tail(param_description)
                    parameters[param.name] = param_description
                found_structured_section = True
            elif section.kind == DocstringSectionKind.admonition:
                if section.value.kind in _SECTION_ADMONITIONS:
                    found_structured_section = True
                elif not found_structured_section:
                    description_parts.append(_render_free_form_admonition(section))
            else:
                found_structured_section = True

        if parameters or found_structured_section:
            description = "\n\n".join(p for p in description_parts if p).strip() or None
            result = ParsedDocstring(description=description, parameters=parameters)
            if len(parameters) > best_param_count:
                best, best_param_count = result, len(parameters)
            if fallback is None:
                fallback = result

    if best is not None:
        return best
    if fallback is not None:
        return fallback

    # No parser recognized any structure — return the full docstring unchanged.
    return ParsedDocstring(description=doc)
