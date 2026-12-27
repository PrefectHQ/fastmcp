"""Visual identity shared by the HTML pages a FastMCP server serves."""

from __future__ import annotations

import re
from dataclasses import dataclass

_HEX_COLOR = re.compile(r"#(?:[0-9a-fA-F]{3}|[0-9a-fA-F]{6})")


@dataclass(frozen=True, kw_only=True)
class Branding:
    """Customize the landing, consent, and OAuth error pages of a server.

    The pages also use the server's `name`, `icons`, and `website_url`.

    Args:
        accent_color: Hex color such as `#7c3aed`, used for buttons and links.
    """

    accent_color: str | None = None

    def __post_init__(self) -> None:
        # The value is written into a stylesheet, so only a hex color is safe.
        if self.accent_color is not None and not _HEX_COLOR.fullmatch(
            self.accent_color
        ):
            raise ValueError(
                f"accent_color must be a hex color like '#7c3aed', "
                f"got {self.accent_color!r}"
            )

    def styles(self) -> str:
        """Return the CSS that applies this branding to a FastMCP page."""
        if self.accent_color is None:
            return ""
        return f"""
            .btn-approve, .btn-primary {{
                background: {self.accent_color};
                color: {_text_color_on(self.accent_color)};
            }}
            .info-box strong, .info-box .server-name-link,
            .warning-box strong, .warning-box a, .accent, summary::before, .client-row::before {{
                color: {self.accent_color};
            }}
        """


def _text_color_on(background: str) -> str:
    """Pick dark or white text, whichever reads better on a hex background."""
    digits = background.removeprefix("#")
    if len(digits) == 3:
        digits = "".join(digit * 2 for digit in digits)
    red, green, blue = (int(digits[i : i + 2], 16) for i in (0, 2, 4))
    brightness = (red * 299 + green * 587 + blue * 114) / 1000
    return "#111827" if brightness > 150 else "#ffffff"
