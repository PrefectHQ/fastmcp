use super::Error;
use axum::{Router, routing::get};
use fastmcp::{auth::DynAuthProvider, store::MemoryStore};
use fastmcp_auth_providers::{AzureProvider, OAuthProfile, OidcProvider, RemoteProvider};
use fastmcp_oauth::OidcConfiguration;
use serde_json::json;

const APP: &str = "demo-app";
const LOCAL_SECRET: &str = "local-example-only";
const TENANT: &str = "https://tenant.example.com";

pub(super) async fn provider(name: &str, base: &str) -> Result<DynAuthProvider, Error> {
    let remote = match name {
        "auth0_mcp" => {
            let configuration: OidcConfiguration = serde_json::from_value(json!({
                "issuer":format!("{TENANT}/"),"jwks_uri":format!("{TENANT}/jwks")
            }))?;
            RemoteProvider::auth0_mcp(&configuration)?
        }
        "authkit" => RemoteProvider::authkit(TENANT),
        "keycloak_oauth" => RemoteProvider::keycloak("https://tenant.example.com/realms/demo")
            .audience(format!("{base}/mcp")),
        "propelauth_oauth" => RemoteProvider::propelauth(TENANT, APP, LOCAL_SECRET)?,
        "scalekit_oauth" => RemoteProvider::scalekit(TENANT, "res_92015146095")?,
        _ => return proxy(name, base).await,
    };
    Ok(DynAuthProvider::new(remote.base_url(base).build()?))
}

async fn proxy(name: &str, base: &str) -> Result<DynAuthProvider, Error> {
    let builder = match name {
        "aws_oauth" | "oci_oauth" => discover(name, base).await?,
        "azure_oauth" => AzureProvider::new("11111111-2222-3333-4444-555555555555", APP, ["read"])?
            .proxy(LOCAL_SECRET, base)?,
        _ => {
            let profile = match name {
                "clerk_oauth" => OAuthProfile::clerk(TENANT)?,
                "discord_oauth" => OAuthProfile::discord(),
                "github_oauth" => OAuthProfile::github(),
                "google_oauth" => OAuthProfile::google(),
                "huggingface_oauth" => OAuthProfile::hugging_face(),
                "workos_oauth" => OAuthProfile::workos(TENANT)?,
                _ => return Err(format!("unknown auth example {name:?} (see README.md)").into()),
            };
            profile.proxy(APP, Some(LOCAL_SECRET), base)?
        }
    };
    Ok(DynAuthProvider::new(
        builder.store(MemoryStore::new()).build()?,
    ))
}

// These profiles fetch an OIDC document during construction. Supply it on loopback.
async fn discover(name: &str, base: &str) -> Result<fastmcp_oauth::OAuthProxyBuilder, Error> {
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await?;
    let issuer = format!("http://{}", listener.local_addr()?);
    let path = "/.well-known/openid-configuration";
    let url = format!("{issuer}{path}");
    let document = json!({
        "issuer":issuer,
        "authorization_endpoint":format!("{issuer}/authorize"),
        "token_endpoint":format!("{issuer}/token"),
        "jwks_uri":format!("{issuer}/jwks"),
        "response_types_supported":["code"],"subject_types_supported":["public"],
        "id_token_signing_alg_values_supported":["RS256"]
    });
    let app = Router::new().route(path, get(move || async move { document.to_string() }));
    let task = tokio::spawn(async move { axum::serve(listener, app).await });
    let oidc = if name == "aws_oauth" {
        OidcProvider::aws_cognito_at(&url)
    } else {
        OidcProvider::oci(&url, Some(APP))
    };
    let result = oidc.discover(APP, base).await;
    task.abort();
    Ok(result?.upstream_client_secret(LOCAL_SECRET))
}
