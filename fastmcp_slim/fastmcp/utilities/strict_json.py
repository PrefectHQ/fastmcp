"""Keep the JSON text sent to clients valid JSON."""

import json
from typing import NoReturn

from fastmcp.exceptions import FastMCPError


def reject_nonfinite(text: str, *, source: str, error: type[FastMCPError]) -> str:
    """Return JSON `text` unchanged, or raise if it holds NaN or Infinity.

    Python's JSON encoders write non-finite floats as bare `NaN` and `Infinity`.
    Those are not JSON, and parsers in other languages reject the whole document.

    Args:
        text: JSON text produced by a Python encoder.
        source: What the text was made from, for the error message.
        error: Exception type to raise.
    """

    def reject(constant: str) -> NoReturn:
        raise error(f"{source} contains {constant}, which JSON cannot represent")

    # Parse only when a constant may be present, so other text stays cheap.
    # Integers stay strings because Python refuses to convert very long ones.
    if "NaN" in text or "Infinity" in text:
        json.loads(text, parse_int=str, parse_constant=reject)
    return text
