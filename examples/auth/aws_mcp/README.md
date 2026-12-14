# AWS Cognito DCR/CIMD Example

Protects a FastMCP server with an AWS Cognito user pool that registers MCP clients itself. Cognito handles sign-in and client registration; FastMCP validates access tokens.

## Cognito setup

1. Use a user pool on the Essentials or Plus feature plan, with a domain that uses managed login.
2. Create a resource server whose identifier is `http://localhost:8000/mcp` (must match the URL logged at server startup).
3. Under **Applications → MCP auth**, turn on dynamic client registration with open registration and the authorization code grant.

See AWS's [dynamic client registration guide](https://docs.aws.amazon.com/cognito/latest/developerguide/cognito-user-pools-dynamic-client-registration.html) for details.

## Running

```bash
export COGNITO_CONFIG_URL="https://cognito-idp.YOUR_REGION.amazonaws.com/YOUR_USER_POOL_ID/.well-known/openid-configuration"
python server.py
```

In another terminal:

```bash
python client.py
```

Use `localhost` consistently — mixing `localhost` and `127.0.0.1` breaks audience validation.

For the fixed app client alternative and more detail, see the [AWS Cognito integration guide](https://gofastmcp.com/integrations/aws-cognito).
