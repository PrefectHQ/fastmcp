# fastmcp conformance

checks that every FastMCP implementation does the same thing, over HTTP and stdio, as a server and as a client. it covers the [MCP specification](https://modelcontextprotocol.io/specification/2026-07-28) and what FastMCP adds on top of it. each language also runs the [official MCP conformance suite](https://github.com/modelcontextprotocol/conformance) on its own.

**live:** [the results on main](https://sites.wisp.place/prefect.io/fastmcp/#sdk-conformance)

## install

you need [uv](https://docs.astral.sh/uv/), [node](https://nodejs.org) 22 or later and [just](https://just.systems).

```sh
uv sync
npm ci
```

## use

```sh
just conformance                                     # everything
just conformance --only typescript --case progress   # one check in one language
just conformance --url python=https://host/mcp       # a fixture server that is already deployed
just conformance -v                                  # also explain the known failures
```

a check is a request and the answer it must get, written once as data. most new checks need no code in any language. a failure that isn't on the known list fails the run, and so does a known failure that starts passing, so the list only gets shorter.

[schema-refs.json](schema-refs.json) is separate from those checks: it lists what a local `$ref` in a JSON Schema points at, for a language's own unit tests to run against its resolver. Python's is `tests/utilities/test_schema_refs.py`.

## docs

[docs/](docs/) explains how the suite decides who is wrong and what a new language has to provide.
