# Documentation

The user guide for fastmcp-sdk. Start with the [quickstart](quickstart.md).
The API reference comes from the crate's doc comments; build it with
`just doc` in this repository, or `cargo doc --open -p fastmcp-sdk` in a
project that depends on it. [llms.txt](llms.txt) lists the same pages for
coding agents.

Servers:

- [Quickstart](quickstart.md)
- [Tools](tools.md)
- [Resources](resources.md)
- [Prompts](prompts.md)
- [Completion](completion.md)
- [Skills](skills.md)
- [Context](context.md)
- [Elicitation](elicitation.md)
- [Apps](apps.md)
- [Middleware](middleware.md)
- [Built-in middleware](builtin-middleware.md)
- [Running](running.md)
- [Server Cards](server-cards.md)
- [Manifest](manifest.md)
- [Telemetry](telemetry.md)

Clients and testing:

- [Client](client.md)
- [Testing](testing.md)

Concepts:

- [Protocol](protocol.md)

Every Rust block in these pages is a complete program.
`crates/fastmcp-sdk/src/doc_examples.rs` includes each page, so `just test`
compiles every block and runs every block not marked `no_run`.
