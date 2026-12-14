//! Inspect a provider's challenge and metadata without logging in.
mod providers;
#[cfg(test)]
mod tests;

use axum::{
    Router,
    body::{Body, to_bytes},
    http::{Request, StatusCode},
};
use fastmcp::{
    FastMCP,
    auth::{AuthProvider, DynAuthProvider},
    client::Client,
    tool, tools,
    transport::HttpConfig,
};
use serde_json::{Value, json};
use std::io::Write;
use tower::ServiceExt;

type Error = Box<dyn std::error::Error>;
const ROOT: &str = "http://127.0.0.1:8000";

/// Echo a message.
#[tool]
fn echo(message: String) -> String {
    message
}

fn server(name: &str, provider: DynAuthProvider) -> FastMCP {
    FastMCP::new(name.to_owned())
        .auth(provider)
        .tools(tools![echo])
}

async fn run(name: &str) -> Result<Vec<String>, Error> {
    let mounts: &[(&str, &str)] = if name == "mounted" {
        &[
            ("github_oauth", "/api/mcp/github"),
            ("google_oauth", "/api/mcp/google"),
        ]
    } else {
        &[(name, "")]
    };
    let mut app = Router::new();
    let mut servers = Vec::new();
    for &(vendor, prefix) in mounts {
        let provider = providers::provider(vendor, &format!("{ROOT}{prefix}")).await?;
        let s = server(vendor, provider.clone());
        let config = HttpConfig::default();
        let routes = s
            .auth_routes(&config)?
            .nest_service("/mcp", s.http_service_with(&config)?);
        if prefix.is_empty() {
            app = app.merge(routes);
        } else {
            app = app.nest(prefix, routes);
            // Only path-specific metadata belongs at the shared root.
            for route in provider.well_known_routes("/mcp") {
                if route.path().contains(prefix) {
                    app = app.route(route.path(), route.handler().clone());
                }
            }
        }
        servers.push((s, prefix));
    }
    let mut urls = Vec::new();
    for (s, prefix) in servers {
        if !prefix.is_empty() {
            let doc = metadata(
                &app,
                &format!("/.well-known/oauth-authorization-server{prefix}"),
            )
            .await?;
            if doc["issuer"] != format!("{ROOT}{prefix}") {
                return Err("unexpected issuer".into());
            }
        }
        urls.push(inspect(&app, &s, prefix).await?);
    }
    Ok(urls)
}

async fn metadata(app: &Router, path: &str) -> Result<Value, Error> {
    let request = Request::get(path)
        .header("host", "127.0.0.1:8000")
        .body(Body::empty())?;
    let response = app.clone().oneshot(request).await?;
    if response.status() != StatusCode::OK {
        return Err(format!("GET {path} returned {}", response.status()).into());
    }
    Ok(serde_json::from_slice(
        &to_bytes(response.into_body(), 65536).await?,
    )?)
}

async fn inspect(app: &Router, s: &FastMCP, prefix: &str) -> Result<String, Error> {
    let path = format!("{prefix}/mcp");
    let request = Request::post(&path)
        .header("host", "127.0.0.1:8000")
        .body(Body::empty())?;
    let response = app.clone().oneshot(request).await?;
    let challenge = response
        .headers()
        .get("www-authenticate")
        .ok_or_else(|| format!("missing challenge on {}", response.status()))?
        .to_str()?;
    let discovery = format!("/.well-known/oauth-protected-resource{path}");
    if response.status() != StatusCode::UNAUTHORIZED
        || !challenge.contains(&format!("{ROOT}{discovery}"))
    {
        return Err(format!("unexpected challenge {challenge}").into());
    }
    let doc = metadata(app, &discovery).await?;
    let resource = format!("{ROOT}{path}");
    if doc["resource"] != resource {
        return Err("unexpected resource".into());
    }
    // The in-memory transport exercises the tool separately from HTTP auth.
    let client = Client::connect(s).await?;
    let result = client.call_tool("echo", json!({"message":"hello"})).await;
    client.close().await?;
    if result?.text() != Some("hello") {
        return Err("unexpected echo".into());
    }
    writeln!(
        std::io::stdout(),
        "hello {challenge} {}",
        doc["authorization_servers"]
    )?;
    Ok(resource)
}

#[tokio::main]
async fn main() -> Result<(), Error> {
    let name = std::env::args()
        .nth(1)
        .unwrap_or_else(|| "github_oauth".to_owned());
    run(&name).await?;
    Ok(())
}
