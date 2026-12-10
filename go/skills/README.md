# Agent skills and the skills package

This directory holds two things:

- The `skills` Go package, which builds, serves, and reads Agent Skills
  under the `io.modelcontextprotocol/skills` extension.
  [Skills](../docs/skills.md) describes it.
- `fastmcp-server/`, an agent skill that teaches coding agents to build MCP
  servers with FastMCP. It is a directory with a `SKILL.md` file, in the
  same format as the
  [skills in the Python repository](https://github.com/PrefectHQ/fastmcp/tree/main/skills),
  and its `references/go.md` covers FastMCP for Go.
