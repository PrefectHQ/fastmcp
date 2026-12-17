# FastMCP on Cloudflare Workers

This Worker serves a FastMCP echo tool at `/mcp` using `server.fetch()`. Hono checks the endpoint hostname and browser origin before answering preflight. An allowed preflight completes before bearer authentication, and an allowed browser can read the authentication challenge on a `401`. A native MCP client can connect without sending an `Origin` header.

## Run locally

From the repository root, use Node.js 22.22 or newer.

```sh
cd ts
npm ci
npm run build
cd examples/cloudflare-workers
npm ci
printf 'DEMO_TOKEN=local-example\n' > .dev.vars
npm start
```

In another terminal in the example directory, list the tools. The response includes `echo`.

```sh
. ./.dev.vars
npx fastmcp list --url http://127.0.0.1:8787/mcp --auth "$DEMO_TOKEN"
```

## Use the pattern in your app

Set `endpointHosts` in `worker.ts` to the MCP endpoint's hostname and `browserOrigins` to the exact origins of your browser clients, including scheme and any non-default port. These are separate lists. The example trusts `http://127.0.0.1:4173` as a browser origin and listens on port `8787`. Requests with any other `Origin` get a `403`, even if they have a valid token.

If your tools declare MCP parameters carried in headers, add their exact `Mcp-Param-<name>` headers to `allowHeaders`. Keep any application authentication in the route after the CORS middleware so the browser can read headers such as `WWW-Authenticate` and `Retry-After`. Replace the local demo token check with your application's credential verifier before exposing the endpoint.

## Verify

From this directory, run the smoke tests against a local Worker. They exercise both MCP protocol eras from Chromium and Node.

```sh
npx playwright install chromium
npm test
```
