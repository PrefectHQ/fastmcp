# Runnable examples

Run `cargo test --locked -p fastmcp-sdk-examples --example simple_echo` from
the repository root to see a client call the echo tool. To connect your own
MCP client over stdio, configure it to launch
`cargo run --locked -p fastmcp-sdk-examples --example simple_echo`.
The server waits for a client message on stdin.

Replace `simple_echo` with another target below. To run the whole collection,
use `cargo test --locked -p fastmcp-sdk-examples --examples`.
The `user_specific_skills` server listens on loopback HTTP. The `auth`
example runs local discovery checks and exits.

For a complete server, start with [`unit_converter`](unit_converter.rs) or
[`kitchen_sink`](kitchen_sink.rs). The smaller examples below follow the
[Python examples](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples)
from FastMCP 4.2.8. Some programs cover several related Python examples.

## Tools, resources and prompts

Python | Rust | What to try
--- | --- | ---
[`simple_echo.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/simple_echo.py) | [`simple_echo`](simple_echo.rs) | Call one typed echo tool.
[`echo.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/echo.py) | [`echo`](echo.rs) | Use a tool, a fixed resource, a template and a prompt on one server.
[`complex_inputs.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/complex_inputs.py) | [`complex_inputs`](complex_inputs.rs) | Validate a nested shrimp tank input.
[`custom_tool_serializer_decorator.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/custom_tool_serializer_decorator.py) | [`custom_tool_serializer_decorator`](custom_tool_serializer_decorator.rs) | Compare custom and default serialization through typed results.
[`tool_result_echo.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/tool_result_echo.py) | [`tool_result_echo`](tool_result_echo.rs) | Return structured data with text.
[`elicitation.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/elicitation.py) | [`elicitation`](elicitation.rs) | Ask the client for input during a tool call.
[`get_file.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/get_file.py) | [`get_file`](get_file.rs) | Serve the embedded Cargo manifest as a file.
[`desktop.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/desktop.py) | [`desktop`](desktop.rs) | List a scratch directory and serve a greeting without exposing the real desktop.

## Configuration and testing

Python | Rust | What to try
--- | --- | ---
[`config_server.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/config_server.py) | [`config_server`](config_server.rs) | Try `--name Demo --debug` after the Cargo `--` separator.
[`fastmcp_config`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/fastmcp_config) | [`fastmcp_config`](fastmcp_config.rs) | Use native project and server settings in place of the Python launcher.
[`fastmcp_config_demo`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/fastmcp_config_demo) | [`screenshot`](screenshot.rs) | Analyze colors from a local image, with dependencies declared in the native build.
[`screenshot.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/screenshot.py) | [`screenshot`](screenshot.rs) | Return image content from a fixture without capturing the desktop.
[`testing_demo`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/testing_demo) | [`testing_demo`](testing_demo.rs) | Exercise tools, resources and prompts through an in-process client.

## Composition and discovery

Python | Rust | What to try
--- | --- | ---
[`mount_example.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/mount_example.py) | [`mount_example`](mount_example.rs) | Combine weather and news servers under separate namespaces.
[`in_memory_proxy_example.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/in_memory_proxy_example.py) | [`in_memory_proxy_example`](in_memory_proxy_example.rs) | Call a proxied backend without a remote service.
[`namespace_activation`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/namespace_activation) | [`namespace_activation`](namespace_activation.rs) | Enable a tagged group of tools for one caller.
[`persistent_state`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/persistent_state) | [`persistent_state`](persistent_state.rs) | Pass a data directory after `--` to keep sessions on disk. The default is `.fastmcp-sessions`.
[`prompts_as_tools`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/prompts_as_tools) | [`prompts_as_tools`](prompts_as_tools.rs) | List and render prompts through tools.
[`resources_as_tools`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/resources_as_tools) | [`resources_as_tools`](resources_as_tools.rs) | List and read resources through tools.
[`search/server_regex.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/search/server_regex.py), [`search/client_regex.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/search/client_regex.py) | [`regex_search`](regex_search.rs) | Find tools by regular expression.
[`search/server_bm25.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/search/server_bm25.py), [`search/client_bm25.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/search/client_bm25.py) | [`bm25_search`](bm25_search.rs) | Rank tool matches with BM25.
[`skills/server.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/skills/server.py), [`skills/client.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/skills/client.py) | [`skills`](skills.rs) | Discover skills and read their supporting files.
[`skills/user_specific.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/skills/user_specific.py) | [`user_specific_skills`](user_specific_skills.rs) | Compare two identities on a loopback HTTP server.
[`tags_example.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/tags_example.py) | [`tags_example`](tags_example.rs) | Inspect tools and resources selected by tag. The placeholder backend only supports discovery.

## Versions, events and tasks

Python | Rust | What to try
--- | --- | ---
[`versioning/versioned_components.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/versioning/versioned_components.py) | [`versioning`](versioning.rs) | Register several versions of a component.
[`versioning/client_version_selection.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/versioning/client_version_selection.py) | [`versioning`](versioning.rs) | Request a particular version from a client.
[`versioning/version_filters.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/versioning/version_filters.py) | [`versioning`](versioning.rs) | Run the client tests to compare filtered versions.
[`events/jetstream.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/events/jetstream.py) | [`events`](events.rs) | Poll from cursor `0` to replay a local Jetstream event.
[`tasks`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/tasks) | [`tasks`](tasks.rs) | Start a background calculation and check its result.
[`task_elicitation.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/task_elicitation.py) | [`task_elicitation`](task_elicitation.rs) | Provide input to a background task.

## Diagnostics and tracing

Python | Rust | What to try
--- | --- | ---
[`diagnostics`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/diagnostics) | [`diagnostics`](diagnostics.rs) | Inspect successes and errors across client and server calls.
[`run_with_tracing.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/run_with_tracing.py) | [`run_with_tracing`](run_with_tracing.rs) | Configure tracing in the application without a Python CLI wrapper.

## Local integrations and Apps

Python | Rust | What to try
--- | --- | ---
[`providers/sqlite`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/providers/sqlite) | [`dynamic_provider`](dynamic_provider.rs) | Change the in-memory catalog with `load_weekend`. No SQLite database is required.
[`atproto_mcp`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/atproto_mcp) | [`atproto`](atproto.rs) | Use local timeline data and a draft post instead of a live social account.
[`smart_home`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/smart_home) | [`smart_home`](smart_home.rs) | Mount simulated light and TV controllers with stateful commands.
[`memory.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/memory.py) | [`memory`](memory.rs) | Rank local vectors by similarity without an embedding service or PostgreSQL.
[`text_me.py`](https://github.com/PrefectHQ/fastmcp/blob/v4.2.8/examples/text_me.py) | [`text_me`](text_me.rs) | Prepare an SMS in a local outbox without sending it.
[`apps/qr_server`](https://github.com/PrefectHQ/fastmcp/tree/v4.2.8/examples/apps/qr_server) | [`qr_server`](qr_server.rs) | Link an Apps view to a tool returning a QR image for a fixed URL.

## Authentication

Run [`auth`](auth/main.rs) with a provider name. For example,
`cargo run --locked -p fastmcp-sdk-examples --example auth -- github_oauth`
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
