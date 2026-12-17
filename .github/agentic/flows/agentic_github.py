from __future__ import annotations

import json
import time
import urllib.error
import urllib.request
from collections.abc import Callable

REPOSITORY = "PrefectHQ/fastmcp"
WRITE_ROLES = frozenset({"admin", "maintain", "write"})
RETRY_STATUSES = frozenset({500, 502, 503, 504})
READ_DELAYS = (2.0, 10.0)


def can_write(read: Callable[[str], object], login: str) -> bool:
    """Whether `login` has write, maintain or admin access to the repository."""
    grant = read(f"repos/{REPOSITORY}/collaborators/{login}/permission")
    if not isinstance(grant, dict):
        raise ValueError("Invalid collaborator permission")
    # `permission` folds maintain into write; `role_name` names the actual role.
    return (
        grant.get("role_name") in WRITE_ROLES or grant.get("permission") in WRITE_ROLES
    )


class GitHub:
    def __init__(self, token: str, url: str = "https://api.github.com") -> None:
        self.token = token
        self.url = url.rstrip("/")

    def request(
        self, path: str, body: dict | None = None, *, method: str | None = None
    ) -> dict | list | None:
        request = urllib.request.Request(
            self.url + "/" + path,
            data=json.dumps(body).encode() if body is not None else None,
            method=method,
            headers={
                "Authorization": "Bearer " + self.token,
                "Accept": "application/vnd.github+json",
                "Content-Type": "application/json",
                "X-GitHub-Api-Version": "2026-03-10",
            },
        )
        # Reads retry GitHub's brief 5xx outages; writes are not idempotent.
        delays = READ_DELAYS if body is None else ()
        for attempt in range(len(delays) + 1):
            try:
                with urllib.request.urlopen(request, timeout=60) as response:
                    return None if response.status == 204 else json.load(response)
            except urllib.error.HTTPError as error:
                # Absent (404) or deleted (410): a read finds nothing.
                if error.code in (404, 410) and body is None:
                    return None
                if error.code not in RETRY_STATUSES or attempt == len(delays):
                    raise
                time.sleep(delays[attempt])
        raise AssertionError("unreachable")

    def pages(self, path: str) -> list[dict]:
        result = []
        for page in range(1, 11):
            separator = "&" if "?" in path else "?"
            batch = self.request(f"{path}{separator}per_page=100&page={page}")
            if not isinstance(batch, list):
                raise ValueError("Expected a complete GitHub collection")
            result.extend(batch)
            if len(batch) < 100:
                return result
        raise ValueError("GitHub collection exceeded the publication bound")
