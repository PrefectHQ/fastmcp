# Runnable examples

Run `go test -v ./examples/simple-echo` from the repository root to see a
client call the echo tool. To connect your own MCP client over stdio,
configure it to launch `go run ./examples/simple-echo`. The server waits
for a client message on stdin.

Replace `simple-echo` with another directory below. Run `go test ./examples/...`
in the root module and again in each of `oauth`, `otel` and `openapi` to test
the whole collection. For example, run `(cd openapi && go run ./examples/tags-example)`
for the OpenAPI server.

For a complete server, start with [`unit-converter`](unit-converter/main.go) or
[`kitchen-sink`](kitchen-sink/main.go). The smaller examples below follow the
[Python examples](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples)
from FastMCP 4.2.8. Some programs cover several related Python examples.

## Tools, resources and prompts

Python | Go | What to try
--- | --- | ---
[`simple_echo.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/simple_echo.py) | [`simple-echo`](simple-echo/main.go) | Call one typed echo tool.
[`echo.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/echo.py) | [`echo`](echo/main.go) | Use a tool, a fixed resource, a template and a prompt on one server.
[`complex_inputs.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/complex_inputs.py) | [`complex-inputs`](complex-inputs/main.go) | Validate a nested shrimp tank input.
[`custom_tool_serializer_decorator.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/custom_tool_serializer_decorator.py) | [`custom-tool-serializer`](custom-tool-serializer/main.go) | Compare custom and default serialization through typed results.
[`tool_result_echo.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/tool_result_echo.py) | [`tool-result-echo`](tool-result-echo/main.go) | Return structured data with text.
[`elicitation.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/elicitation.py) | [`elicitation`](elicitation/main.go) | Ask the client for input during a tool call.
[`get_file.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/get_file.py) | [`get-file`](get-file/main.go) | Serve a bundled file or set `SAMPLE_PDF_URL` to a trusted PDF.
[`desktop.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/desktop.py) | [`desktop`](desktop/main.go) | List a scratch directory and serve a greeting without exposing the real desktop.

## Configuration and testing

Python | Go | What to try
--- | --- | ---
[`config_server.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/config_server.py) | [`config-server`](config-server/main.go) | Try `--name Demo --debug` after the directory name.
[`fastmcp_config`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/fastmcp_config) | [`fastmcp-config`](fastmcp-config/main.go) | Use native project and server settings in place of the Python launcher.
[`fastmcp_config_demo`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/fastmcp_config_demo) | [`screenshot`](screenshot/main.go) | Analyze colors from a local image, with dependencies declared in the native build.
[`screenshot.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/screenshot.py) | [`screenshot`](screenshot/main.go) | Return image content from a fixture without capturing the desktop.
[`testing_demo`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/testing_demo) | [`testing-demo`](testing-demo/main.go) | Exercise tools, resources and prompts through an in-process client.

## Composition and discovery

Python | Go | What to try
--- | --- | ---
[`mount_example.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/mount_example.py) | [`mount-example`](mount-example/main.go) | Combine weather and news servers under separate namespaces.
[`in_memory_proxy_example.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/in_memory_proxy_example.py) | [`in-memory-proxy`](in-memory-proxy/main.go) | Call a proxied backend without a remote service.
[`namespace_activation`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/namespace_activation) | [`namespace-activation`](namespace-activation/main.go) | Enable a tagged group of tools for one caller.
[`persistent_state`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/persistent_state) | [`persistent-state`](persistent-state/main.go) | Call `create_session`, then use its `session_id` to store and read values in memory.
[`prompts_as_tools`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/prompts_as_tools) | [`prompts-as-tools`](prompts-as-tools/main.go) | List and render prompts through tools.
[`resources_as_tools`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/resources_as_tools) | [`resources-as-tools`](resources-as-tools/main.go) | List and read resources through tools.
[`search/server_regex.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/search/server_regex.py), [`search/client_regex.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/search/client_regex.py) | [`search`](search/main.go) | Find tools by regular expression. Use `-mode=regex`.
[`search/server_bm25.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/search/server_bm25.py), [`search/client_bm25.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/search/client_bm25.py) | [`search`](search/main.go) | Rank tool matches with BM25. Use `-mode=bm25` (default).
[`skills/server.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/skills/server.py), [`skills/client.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/skills/client.py) | [`skills`](skills/main.go) | Discover skills and read their supporting files.
[`skills/user_specific.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/skills/user_specific.py) | [`skills`](skills/main.go) | Compare two identities with `go test -v -run TestProjectSkills ./examples/skills`.
[`tags_example.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/tags_example.py) | [`openapi/examples/tags-example`](../openapi/examples/tags-example/main.go) | Compare `-strategy=admin`, `exclude`, `pattern` and `all` against a local API fixture.

## Versions, events and tasks

Python | Go | What to try
--- | --- | ---
[`versioning/versioned_components.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/versioning/versioned_components.py) | [`versioning`](versioning/main.go) | Register several versions of a component.
[`versioning/client_version_selection.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/versioning/client_version_selection.py) | [`versioning`](versioning/main.go) | Request a particular version from a client.
[`versioning/version_filters.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/versioning/version_filters.py) | [`versioning`](versioning/main.go) | Pass `-before=2.0` to expose only earlier versions.
[`events/jetstream.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/events/jetstream.py) | [`events`](events/main.go) | Poll from cursor `0` to replay a local Jetstream event.
[`tasks`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/tasks) | [`tasks`](tasks/main.go) | Start a background calculation and check its result.
[`task_elicitation.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/task_elicitation.py) | [`task-elicitation`](task-elicitation/main.go) | Provide input to a background task.

## Diagnostics and tracing

Python | Go | What to try
--- | --- | ---
[`diagnostics`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/diagnostics) | [`otel/examples/diagnostics`](../otel/examples/diagnostics/main.go) | Inspect successes and errors across client and server calls.
[`run_with_tracing.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/run_with_tracing.py) | [`otel/examples/diagnostics`](../otel/examples/diagnostics/main.go) | Configure tracing in the application without a Python CLI wrapper.

## Local integrations and Apps

Python | Go | What to try
--- | --- | ---
[`providers/sqlite`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/providers/sqlite) | [`dynamic-provider`](dynamic-provider/main.go) | Change the in-memory catalog with `reload`. No SQLite database is required.
[`atproto_mcp`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/atproto_mcp) | [`atproto`](atproto/main.go) | Use local timeline data and a draft post instead of a live social account.
[`smart_home`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/smart_home) | [`smart-home`](smart-home/main.go) | Mount simulated light and TV controllers with stateful commands.
[`memory.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/memory.py) | [`memory`](memory/main.go) | Rank local vectors by similarity without an embedding service or PostgreSQL.
[`text_me.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/text_me.py) | [`text-me`](text-me/main.go) | Prepare an SMS in a local outbox without sending it.
[`apps/qr_server`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/apps/qr_server) | [`qr-server`](qr-server/main.go) | Link an Apps view to a tool returning a QR image for a fixed URL.

## Authentication

Run [`oauth/examples/auth`](../oauth/examples/auth/main.go) with a provider name. For example,
`(cd oauth && go run ./examples/auth github_oauth)`
checks the HTTP challenge and discovery metadata, then calls an echo tool
separately in memory. It skips browser login and token exchange.

Python | Selector
--- | ---
[`auth/auth0_mcp`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/auth/auth0_mcp) | `auth0_mcp`
[`auth/authkit`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/auth/authkit) | `authkit`
[`auth/aws_oauth`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/auth/aws_oauth) | `aws_oauth`
[`auth/azure_oauth`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/auth/azure_oauth) | `azure_oauth`
[`auth/clerk_oauth`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/auth/clerk_oauth) | `clerk_oauth`
[`auth/discord_oauth`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/auth/discord_oauth) | `discord_oauth`
[`auth/github_oauth`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/auth/github_oauth) | `github_oauth`
[`auth/google_oauth`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/auth/google_oauth) | `google_oauth`
[`auth/huggingface_oauth`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/auth/huggingface_oauth) | `huggingface_oauth`
[`auth/keycloak_oauth`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/auth/keycloak_oauth) | `keycloak_oauth`
[`auth/mounted`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/auth/mounted) | `mounted`
[`auth/oci_oauth`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/auth/oci_oauth) | `oci_oauth`
[`auth/propelauth_oauth`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/auth/propelauth_oauth) | `propelauth_oauth`
[`auth/scalekit_oauth`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/auth/scalekit_oauth) | `scalekit_oauth`
[`auth/workos_oauth`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/auth/workos_oauth) | `workos_oauth`

## Python-specific examples

The ports omit the Python launcher files for memory, screenshots and mounting,
the filesystem provider that imports Python modules, and experimental CodeMode.
The other Python Apps examples use Prefab UI, GenerativeUI or Python widget
classes. The QR example demonstrates the underlying MCP Apps resource link.
