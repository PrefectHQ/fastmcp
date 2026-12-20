# Cross-language conformance

FastMCP has more than one implementation, and they should behave the same.
This directory checks that by running. Every implementation serves the same
small fixture server, every implementation's client calls every server, and
the driver grades what each client saw against one list of scenarios.
[RESULTS.md](RESULTS.md) is generated from that run. Nothing in it is typed by
hand.

```bash
uv run python conformance/driver.py
uv run python conformance/driver.py --server typescript --client python
```

The official MCP conformance suite (`tests/conformance/` and the TypeScript
`ts/tests/conformance/`) checks each SDK against the protocol on its own. This
checks the implementations against each other, including FastMCP behavior the
protocol says nothing about, such as wrapping a bare return value as
`{"result": ...}`.

## Files

| File | What it holds |
| --- | --- |
| `implementations.toml` | Each implementation, the commands that start its agent, and features it leaves out on purpose. |
| `scenarios.toml` | What is checked: the observation, the expected fields, and the feature it covers. |
| `features.toml` | Every Python FastMCP behavior. Each becomes a row in the feature table, marked "not checked" until a scenario covers it. |
| `driver.py` | Starts the servers, runs the clients, grades the results and writes `RESULTS.md`, `results.json` and `conformance.json`, the copy the [status page](https://prefecthq.github.io/fastmcp/#sdk-conformance) reads. Standard library only. |
| `agents/<language>/` | Each language's agent. |

## How the grading works

Python is the reference. A server scenario checks an implementation's server
with the Python client, and a client scenario checks its client with the
Python server, so a failure points at the implementation being checked and not
at its partner. The pair table in RESULTS.md shows every server with every
client, which is how a problem between two non-Python implementations shows up.

Scenarios come in two groups, and the tables list them in this order:
`basics` is what any MCP server with tools, resources and prompts does on the
happy path, and `edge` is errors, odd inputs and FastMCP's own behavior.

A scenario's `expect` fields must match exactly. Its `observe` fields are only
compared across implementations and listed when they differ. That keeps
differences like `5.0` against `5` visible without failing anyone over them.
Make a field an expectation only when the specification or FastMCP's own
documentation says what it must be.

## The agent contract

Each language ships one agent program with two commands. The driver runs them
from the repository root.

```
<agent> serve --port PORT
<agent> observe --url URL
```

`serve` runs the fixture server on Streamable HTTP at
`http://127.0.0.1:PORT/mcp` until it gets SIGTERM. The driver waits for the
port to accept connections. The fixture server has exactly these components,
written the way a user of that language would write them:

| Component | Behavior |
| --- | --- |
| Tool `echo(text: string)` | Returns `text`. |
| Tool `add(a: number, b: number)` | Returns `a + b` as a number. |
| Tool `fail()` | Raises an error with the message `boom`. |
| Resource `fixture://greeting` | `text/plain`, the text `hello`. |
| Template `fixture://users/{user_id}/profile` | `application/json`, `{"id": user_id, "name": "user-" + user_id}`. |
| Prompt `greet(name)` | One user message, `Say hello to {name}.` |

`observe` connects to the server at `URL` with the language's FastMCP client,
runs the calls below in this order, and prints one JSON object on the last line
of standard output, keyed by observation name. Logs go to standard error.

| Observation | Call | Fields |
| --- | --- | --- |
| `handshake` | connect with default options | `era`: `"modern"` for 2026-07-28 or later, else `"legacy"` |
| `tools-list` | list tools | `names`: sorted tool names |
| `tool-schemas` | list tools | per tool: input schema `type`, `properties` (name to type), sorted `required` |
| `resources-list` | list resources | `uris`: sorted |
| `templates-list` | list resource templates | `uri_templates`: sorted |
| `prompts-list` | list prompts | `names`: sorted; `arguments`: per prompt, `{name, required}` in order |
| `tool-echo` | `echo(text="hi")` | a tool result (below) |
| `tool-add-integers` | `add(a=2, b=3)` | a tool result |
| `tool-add-floats` | `add(a=0.1, b=0.2)` | a tool result |
| `tool-error` | `fail()` | a tool result |
| `tool-unknown` | `no_such_tool()` | a tool result |
| `tool-bad-arguments` | `add(a="two")` | a tool result |
| `resource-read` | read `fixture://greeting` | `mime_type`, `text` |
| `resource-template` | read `fixture://users/42/profile` | `mime_type`, `json`: the parsed text |
| `resource-missing` | read `fixture://missing` | `outcome`, and `code` for a protocol error |
| `prompt-get` | get `greet(name="Ada")` | `messages`: list of `{role, text}` |
| `prompt-unknown` | get `no_such_prompt()` | `outcome`, and `code` for a protocol error |
| `prompt-missing-argument` | get `greet()` with no arguments | `outcome`, and `code` for a protocol error |

A tool result is `{"outcome": "ok" | "tool_error", "text": [...], "value": ...,
"structured": ...}`, where `text` is the text blocks in order, `structured` is
the structured content or `null`, and `value` is `structured.result` when it is
a number, else the first text block that parses as a number, else `null`. When
the server answers with a JSON-RPC error instead, it is
`{"outcome": "protocol_error", "code": <the error code>}`. Any other failure,
such as not connecting, should crash the agent, which the driver reports as
missing results.

To add a scenario, add its call to every agent's `observe` and its entry to
`scenarios.toml`. A scenario that one language can't do yet fails for that
language until it can; a feature a language leaves out on purpose goes in its
`excluded` table in `implementations.toml` with the reason.

## Adding Rust, Go and Zig

`implementations.toml` already lists them with `available = false`. When a port
moves into this repository under `rs/`, `go/` or `zig/`, give it an agent that
follows the contract above, check its commands in `implementations.toml`, and
set `available = true`. Its column fills in on the next run. No port is pulled
in from another repository: the driver only runs code that is in this tree.

## What comes next

- Fail CI on a new failure, with the current failures recorded as known, the
  way `ts/conformance-baseline.yml` does. `conformance.yml` already runs the
  driver and publishes the table, but only fails when a pair passes nothing.
- Client scenarios: elicitation and sampling handlers, `subscriptions/listen`,
  and reconnecting.
- Run each pair on both protocol eras by passing an era to `observe`.
- Scenarios for the features marked "not checked", starting with completion,
  metadata, and the events extension.
