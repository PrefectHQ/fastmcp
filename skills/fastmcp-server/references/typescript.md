# TypeScript: FastMCP TS

The package is `@prefecthq/fastmcp-ts`, built on the official MCP TypeScript
SDK. It runs on Node.js only.

## Version and docs

Check the installed version with `npm ls @prefecthq/fastmcp-ts` or the
project's package manager. Start at
https://fastmcp-ts.docs.prefect.io/llms.txt and read pages through their `.md`
URLs.

## Schemas

Tools take a Standard Schema (Zod, Valibot, ArkType, and others) as `input`,
with the handler as a separate argument:

```typescript
mcp.tool(
  { name: 'search_notes', input: z.object({ query: z.string(), limit: z.number().max(50) }) },
  async ({ query, limit }) => searchNotes(query, limit),
)
```

Use `z.enum` or literal unions for closed choices and `.describe()` for
parameter meaning. An optional `output` schema validates what the handler
returns.

## Errors

An ordinary thrown error becomes a tool result with `isError: true` and the
error's message as its content, so the client sees that message: keep backend
details out of it. Throw `ProtocolError` only when the client broke the
protocol contract, not when the work failed.

## Protocol eras

A server serves both the 2025 and the 2026-07-28 protocol generations. Prefer
returning `inputRequired(...)` over the deprecated push-style `ctx.sample()`
and `ctx.elicit()`. Read
https://fastmcp-ts.docs.prefect.io/concepts/protocol-eras.md before relying on
session state or server-to-client requests.

## Testing

`Client.connect()` accepts a `FastMCP` instance and connects in process.
That connection uses the 2025 era unless you pin the modern one with
`versionNegotiation: { mode: { pin: '2026-07-28' } }`, so test both when
behavior differs by era. See
https://fastmcp-ts.docs.prefect.io/clients/transports.md.

## Skills

Build skills with `Skill.create()` or `Skill.fromDirectory()` and register them
with `mcp.skills()`. Read https://fastmcp-ts.docs.prefect.io/servers/skills.md.
