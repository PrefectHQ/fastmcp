"""AWS Cognito client example for user pools that register MCP clients.

The client registers itself with the user pool through Dynamic Client
Registration, then opens the managed login page in your browser.
"""

import asyncio

from fastmcp import Client


async def main() -> None:
    async with Client("http://localhost:8000/mcp", auth="oauth") as client:
        result = await client.call_tool("whoami")
        print(result.data)


if __name__ == "__main__":
    asyncio.run(main())
