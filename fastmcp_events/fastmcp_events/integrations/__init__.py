"""Ready-made event types for outside systems.

Experimental: names and payloads may change in any release.

Each module covers one system. Call its `register()` to add its event types
to your server's `EventsExtension`, or run its `server()` on its own:

    fastmcp run fastmcp_events.integrations.dagster:server --transport http
"""
