# /// script
# requires-python = ">=3.11"
# dependencies = ["fastmcp==4.2.8", "fastmcp-events[redis]==4.2.8"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Exchange records, cursors and source state with Go's Redis event log."""

import asyncio
import json
import sys
from datetime import UTC, datetime
from pathlib import Path

from fastmcp_events.extension import Event
from fastmcp_events.redis_log import RedisEventLog


async def exchange(spec):
    log = RedisEventLog(spec["redis_url"], name=spec["name"])
    async with log.lifespan():
        page = await log.read("deploy", "0-0", count=1)
        assert page.cursor == spec["cursor"] and not page.truncated
        (_, event), = page.entries
        assert event.event_id == "go" and event.data == {"n": 1}
        assert event.timestamp is not None and event.meta == {"k": "v"}
        assert await log.source_position("builds") == "42"
        assert not await log.hold_source("builds", "python", 60)
        await log.save_source_position("builds", "43")
        await log.append(
            "deploy",
            Event(
                data={"n": 2},
                event_id="python",
                timestamp=datetime(2026, 12, 11, 3, 59, 34, 123456, tzinfo=UTC),
                meta={"k": "v", "build": 9007199254740993},
            ),
        )
        print(json.dumps(await log.head("deploy")))


if __name__ == "__main__":
    asyncio.run(exchange(json.loads(Path(sys.argv[2]).read_text())))
