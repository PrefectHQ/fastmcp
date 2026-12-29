# /// script
# requires-python = ">=3.11"
# dependencies = ["fastmcp==4.2.8", "fastmcp-events==4.2.8"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Python FastMCP events client for the Rust events server interop test.

crates/fastmcp-sdk-events/tests/interop_python.rs runs this script with
`uv run --script`:

    events_python_client.py list <url>
        Lists the event types of the server at url with Python's
        list_events, and prints each one's name, delivery, and input
        schema in JSON.

    events_python_client.py subscribe <url> <name> <arguments> <cursor> <delivery> <count>
        Subscribes to name with the JSON object arguments, from cursor,
        by delivery ("push" or "poll"), with Python's subscribe_events,
        and prints the first count events' IDs and data, and the
        subscription's cursor after them, in JSON.
"""

import asyncio
import json
import sys

from fastmcp import Client
from fastmcp_events import EventsClientExtension, list_events, subscribe_events


async def list_types(url: str) -> None:
    async with Client(url, extensions=[EventsClientExtension()]) as client:
        types = await list_events(client)
    print(
        json.dumps(
            [
                {"name": t.name, "delivery": t.delivery, "inputSchema": t.input_schema}
                for t in types
            ]
        )
    )


async def subscribe(
    url: str, name: str, arguments: str, cursor: str, delivery: str, count: int
) -> None:
    received = []
    async with Client(url, extensions=[EventsClientExtension()]) as client:
        subscription = subscribe_events(
            client,
            name,
            json.loads(arguments) or None,
            cursor=cursor,
            delivery=delivery,  # type: ignore[arg-type]
        )
        async for event in subscription:
            received.append({"id": event.event_id, "data": event.data})
            if len(received) == count:
                break
    print(json.dumps({"events": received, "cursor": subscription.cursor}))


def main() -> None:
    command, *args = sys.argv[1:]
    if command == "list":
        asyncio.run(list_types(args[0]))
    else:
        url, name, arguments, cursor, delivery, count = args
        asyncio.run(subscribe(url, name, arguments, cursor, delivery, int(count)))


if __name__ == "__main__":
    main()
