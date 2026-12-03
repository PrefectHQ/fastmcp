---
"@prefecthq/fastmcp-ts": minor
---

Trace every MCP request with OpenTelemetry. Each request a server handles becomes one SERVER span, named and attributed per the OpenTelemetry MCP semantic conventions, including the tool and the caller's `enduser.id`. Spans go to the application's registered tracer provider and cost nothing without one. `@opentelemetry/api` (`^1.9.0`) is now a peer dependency. See the new Telemetry page for what each span records.
