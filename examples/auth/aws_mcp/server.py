"""AWS Cognito server example for user pools that register MCP clients (DCR/CIMD).

Required environment variables:
- COGNITO_CONFIG_URL: OIDC discovery URL of your user pool

To run:
    export COGNITO_CONFIG_URL="https://cognito-idp.YOUR_REGION.amazonaws.com/YOUR_USER_POOL_ID/.well-known/openid-configuration"
    python server.py
"""

import os
import sys

from fastmcp import FastMCP
from fastmcp.server.auth.providers.aws import AWSCognitoMCPProvider
from fastmcp.server.dependencies import get_access_token

config_url = os.getenv("COGNITO_CONFIG_URL")
if not config_url:
    sys.exit(
        "COGNITO_CONFIG_URL must be set to your user pool's OIDC discovery URL, e.g. "
        '"https://cognito-idp.YOUR_REGION.amazonaws.com/YOUR_USER_POOL_ID/.well-known/openid-configuration"'
    )

auth = AWSCognitoMCPProvider(
    config_url=config_url,
    base_url="http://localhost:8000",
)

mcp = FastMCP("AWS Cognito MCP Example Server", auth=auth)


@mcp.tool
def whoami() -> dict:
    """Return who Cognito says is calling, and through which client."""
    token = get_access_token()
    if token is None:
        return {}
    return {
        "username": token.claims.get("username"),
        "client_id": token.client_id,
        "audience": token.claims.get("aud"),
        "scopes": token.scopes,
    }


if __name__ == "__main__":
    mcp.run(transport="http", port=8000)
