# /// script
# requires-python = ">=3.11"
# dependencies = ["fastmcp==4.2.8", "fastmcp-events[redis]==4.2.8"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Python FastMCP's side of the shared Redis event log.

crates/fastmcp-sdk-events/tests/interop_redis_python.rs runs this script with
`uv run --script`:

    events_redis_python.py append <url> <name> <type>
        Appends two events to <type>'s log with Python's RedisEventLog under
        the key prefix <name>, and prints the cursor before them in JSON.

    events_redis_python.py read <url> <name> <type> <cursor>
        Reads <type>'s log after <cursor> with Python's RedisEventLog, and
        prints each event's ID, data, timestamp, and meta, and whether the
        read reported a gap, in JSON.
"""

import asyncio
import json
import sys
from datetime import UTC, datetime

from fastmcp_events.extension import Event
from fastmcp_events.redis_log import RedisEventLog


async def append(url: str, name: str, event_type: str) -> None:
    log = RedisEventLog(url, name=name)
    async with log.lifespan():
        start = await log.head(event_type)
        await log.append(
            event_type,
            Event(
                data={"n": 1},
                event_id="py1",
                timestamp=datetime(2026, 12, 11, 3, 59, 34, 123456, tzinfo=UTC),
            ),
        )
        await log.append(
            event_type,
            Event(data={"n": 2}, event_id="py2", meta={"k": "v"}),
        )
    print(json.dumps(start))


async def read(url: str, name: str, event_type: str, cursor: str) -> None:
    log = RedisEventLog(url, name=name)
    async with log.lifespan():
        result = await log.read(event_type, cursor, count=10)
    print(
        json.dumps(
            {
                "events": [
                    {
                        "id": event.event_id,
                        "data": event.data,
                        "timestamp": event.timestamp.isoformat()
                        if event.timestamp
                        else None,
                        "meta": event.meta,
                    }
                    for _, event in result.entries
                ],
                "truncated": result.truncated,
            }
        )
    )


def main() -> None:
    command, *args = sys.argv[1:]
    if command == "append":
        asyncio.run(append(*args))
    else:
        asyncio.run(read(*args))


if __name__ == "__main__":
    main()
