# Inspect an authentication provider

Run from the repository root.

```sh
cargo run -p fastmcp-sdk-examples --example auth -- mounted
cargo test -p fastmcp-sdk-examples --example auth
```

Use a Python example directory name as the argument. The default is
`github_oauth`.

| Configuration | Examples |
| --- | --- |
| Remote authorization server | `auth0_mcp`, `authkit`, `keycloak_oauth`, `propelauth_oauth`, `scalekit_oauth` |
| OAuth proxy | `aws_oauth`, `azure_oauth`, `clerk_oauth`, `discord_oauth`, `github_oauth`, `google_oauth`, `huggingface_oauth`, `oci_oauth`, `workos_oauth` |
| Two independent proxies | `mounted` |

The program sends a request without a token, checks the HTTP 401 challenge,
reads the advertised protected resource metadata and prints the authorization
servers. With `mounted`, it also checks that GitHub and Google publish distinct
issuer metadata for `/api/mcp/github/mcp` and `/api/mcp/google/mcp`.
A separate in-memory MCP client calls `echo` directly. This call exercises
the tool independently of HTTP authentication.

The example exits after these checks. The URLs on port 8000 illustrate
routing in memory. Providers that fetch discovery documents at startup use a
temporary loopback service. No vendor calls or credentials are needed.
The examples use a common echo tool and omit browser login, token exchange,
and the Python tools that read account details or token claims.
