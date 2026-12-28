"""Prints the sequence number of each event a Python client receives, one per line."""

import asyncio
import sys

from fastmcp_events.client import EventsClientExtension

import fastmcp_events
from fastmcp import Client


async def main(url: str, delivery: str, count: int) -> None:
    async with Client(url, extensions=[EventsClientExtension()]) as client:
        subscription = fastmcp_events.subscribe_events(
            client, "row", cursor="0", delivery=delivery, min_poll_interval=0.05
        )
        received = 0
        async for event in subscription:
            print(event.data["seq"], flush=True)
            received += 1
            if received == count:
                break


asyncio.run(main(sys.argv[1], sys.argv[2], int(sys.argv[3])))
