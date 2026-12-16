"""The languages FastMCP ships, read from the repository's `.github/languages.json`.

CI, the `lang:` labelers and triage all read that one file, so adding a language
there reaches triage too: the assessor can name it, triage labels issues with it,
the skills loader hands its testing skill to the roles that run tests, and
contribution verification runs its changed tests.
"""

from __future__ import annotations

import json
import re
from functools import cache
from pathlib import Path
from typing import Literal

# The isolated verification runner gets a copy next to this module, since it
# only carries the flows package; everywhere else it's read from the repository.
_HERE = Path(__file__).resolve().parent
CONFIG = (
    _HERE / "languages.json"
    if (_HERE / "languages.json").is_file()
    else _HERE.parents[1] / "languages.json"
)
LABEL_PREFIX = "lang:"


@cache
def languages() -> dict[str, dict]:
    return json.loads(CONFIG.read_text())


def keys() -> tuple[str, ...]:
    return tuple(languages())


# What an assessment may name. Built from the file, so a new language needs no edit here.
Language = Literal[keys()]  # ty: ignore[invalid-type-form]


def label(key: str) -> str:
    return LABEL_PREFIX + key


def labels() -> frozenset[str]:
    return frozenset(label(key) for key in keys())


def language_of_test_file(path: str) -> str | None:
    """The language whose test files include this path, if any."""
    for key, language in languages().items():
        if re.search(language["tests"], path):
            return key
    return None


def skills() -> list[str]:
    return [language["skill"] for language in languages().values()]
