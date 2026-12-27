//! rmcp's OAuth client, for [`ClientBuilder::oauth`](super::ClientBuilder::oauth).
//!
//! fastmcp-sdk does not run an OAuth flow.  rmcp discovers the server's
//! authorization metadata, registers the client, runs the authorization
//! code flow with PKCE, stores and refreshes tokens.  This module names the
//! rmcp types that drive that flow: build an [`AuthorizationManager`], or
//! run the flow with an [`OAuthState`], and pass the manager to the
//! builder.  rmcp's documentation and examples describe each step.

pub use rmcp::transport::auth::{
    AuthError, AuthorizationManager, AuthorizationMetadata, AuthorizationSession, CredentialStore,
    InMemoryCredentialStore, OAuthClientConfig, OAuthState, StoredCredentials,
};

/// An authorization manager that has a stored access token, which rmcp
/// sends as a bearer token without running a flow.
#[cfg(test)]
pub(super) async fn holding_a_token(token: &str, server_url: &str) -> AuthorizationManager {
    let mut manager = AuthorizationManager::new(server_url).await.unwrap();
    let metadata: AuthorizationMetadata = serde_json::from_value(serde_json::json!({
        "authorization_endpoint": "http://localhost/authorize",
        "token_endpoint": "http://localhost/token",
        "issuer": "http://localhost"
    }))
    .unwrap();
    manager.set_metadata(metadata);
    let credentials: StoredCredentials = serde_json::from_value(serde_json::json!({
        "client_id": "fastmcp-test",
        "issuer": "http://localhost",
        "token_response": { "access_token": token, "token_type": "bearer" },
        "token_received_at": 4_000_000_000_u64
    }))
    .unwrap();
    let store = InMemoryCredentialStore::new();
    store.save(credentials).await.unwrap();
    manager.set_credential_store(store);
    assert!(manager.initialize_from_store().await.unwrap());
    manager
}

#[cfg(test)]
mod tests {
    use rmcp::transport::streamable_http_client::StreamableHttpClientTransportConfig;
    use rstest::rstest;
    use schemars::JsonSchema;
    use serde::Deserialize;
    use serde_json::json;
    use tokio::{net::TcpListener, sync::oneshot};

    use super::holding_a_token;
    use crate::{
        Context, FastMCP,
        client::{Client, ClientBuilder},
        tools::Tool,
        transport::HttpConfig,
    };

    #[derive(Deserialize, JsonSchema)]
    struct Empty {}

    fn reporting_authorization() -> FastMCP {
        let tool = Tool::new("authorization", |ctx: Context, _: Empty| async move {
            let headers = ctx.snapshot().http_headers.unwrap_or_default();
            let found = headers
                .into_iter()
                .find(|(name, _)| name == "authorization");
            found.map_or_default(|(_, value)| value)
        });
        FastMCP::new("oauth").tool(tool)
    }

    #[tokio::test]
    async fn the_oauth_client_supplies_the_token() {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let url = format!("http://{}/mcp", listener.local_addr().unwrap());
        let (stop, stopped) = oneshot::channel::<()>();
        let server = reporting_authorization();
        let serving = tokio::spawn(async move {
            let shutdown = async move { drop(stopped.await) };
            server
                .serve_http(listener, HttpConfig::default(), shutdown)
                .await
        });
        let manager = holding_a_token("from-oauth", &url).await;

        let client = Client::builder()
            .oauth(manager)
            .connect(url.as_str())
            .await
            .unwrap();
        let seen = client.call_tool("authorization", json!({})).await.unwrap();

        assert_eq!(seen.text(), Some("Bearer from-oauth"));
        client.close().await.unwrap();
        stop.send(()).unwrap();
        serving.await.unwrap().unwrap();
    }

    fn auth_header_config() -> StreamableHttpClientTransportConfig {
        let mut config = StreamableHttpClientTransportConfig::default();
        config.auth_header = Some("from-config".to_owned());
        config
    }

    #[rstest]
    #[case::a_bearer_token(Client::builder().bearer_token("static"))]
    #[case::an_authorization_header(Client::builder().header("Authorization", "Basic static"))]
    #[case::an_auth_header_in_the_config(Client::builder().http_config(auth_header_config()))]
    #[tokio::test]
    async fn oauth_cannot_be_combined_with_another_credential(#[case] builder: ClientBuilder) {
        let url = "http://127.0.0.1:1/mcp";
        let manager = holding_a_token("from-oauth", url).await;

        let error = builder.oauth(manager).connect(url).await.unwrap_err();

        assert_eq!(
            error.to_string(),
            "invalid client settings: send one credential: a bearer_token or auth_header, an Authorization header, or oauth"
        );
    }

    #[tokio::test]
    async fn oauth_with_a_header_the_protocol_owns_is_a_settings_error() {
        let url = "http://127.0.0.1:1/mcp";
        let manager = holding_a_token("from-oauth", url).await;

        let error = Client::builder()
            .oauth(manager)
            .header("Accept", "text/plain")
            .connect(url)
            .await
            .unwrap_err();

        assert_eq!(
            error.to_string(),
            "invalid client settings: the protocol owns the accept header"
        );
    }
}
