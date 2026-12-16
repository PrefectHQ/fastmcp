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


def parse_docstring(fn: Callable[..., Any]) -> ParsedDocstring:
    """Parse a function's docstring into a summary and parameter descriptions.

    Tries Google, NumPy, and Sphinx parsers in order, using the first one that
    recognizes a structured section (parameters, returns, raises, and so on).
    The description is the free-form text before the first such section. If no
    parser recognizes a section, returns the full docstring as the description
    with no parameter descriptions.
    """
    doc = inspect.getdoc(fn)
    if not doc:
        return ParsedDocstring()

    # Griffe is only needed for functions that actually have docstrings. This
    # keeps its parser and model graph out of ordinary server startup.
    from griffe import Docstring, DocstringSectionKind

    # Try each parser and use the first one that recognizes some structure
    # (parameters, returns, raises, etc.) — not just a parameter section.
    # A parameterless function can still have a Returns/Raises section that
    # should be split out of the description, same as Args is for functions
    # that take arguments.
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
                    parameters[param.name] = param.description
                found_structured_section = True
            elif section.kind == DocstringSectionKind.admonition:
                if section.value.kind in _SECTION_ADMONITIONS:
                    found_structured_section = True
                elif not found_structured_section:
                    description_parts.append(_render_free_form_admonition(section))
            else:
                found_structured_section = True

        description = "\n\n".join(p for p in description_parts if p).strip() or None

        if parameters or found_structured_section:
            return ParsedDocstring(description=description, parameters=parameters)

    # No parser recognized any structure — return the full docstring unchanged.
    return ParsedDocstring(description=doc)
