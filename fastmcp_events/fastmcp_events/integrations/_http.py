from __future__ import annotations

from datetime import UTC, datetime

import httpx2


def client(
    base_url: str,
    headers: dict[str, str] | None = None,
    transport: httpx2.AsyncBaseTransport | None = None,
) -> httpx2.AsyncClient:
    return httpx2.AsyncClient(
        base_url=base_url, headers=headers or {}, timeout=20, transport=transport
    )


def parse_time(value: str) -> datetime:
    return datetime.fromisoformat(value)


def at(seconds: float) -> datetime:
    return datetime.fromtimestamp(seconds, UTC)
