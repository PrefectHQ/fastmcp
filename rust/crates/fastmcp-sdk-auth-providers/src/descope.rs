//! Descope project and per-server discovery.

use std::{sync::Arc, time::Duration};

use axum::{
    body::Body,
    http::{HeaderValue, Method, Request, header},
    routing::any,
};
use fastmcp::auth::AuthRoute;
use fastmcp_auth::{JwtVerifier, ProtectedResourceMetadata};
use reqwest::{Client, Url};
use serde_json::Value;
use tokio::{sync::Mutex, time::Instant};
use tower::ServiceExt;

use crate::{
    ConfigError, RemoteProvider, RemoteProviderBuilder, ScopeDefault,
    vendors::check_id,
    verifier::{JwtKind, Verifier},
};

const OPENID: &str = "/.well-known/openid-configuration";

impl RemoteProvider {
    /// Descope project. A host without a scheme uses HTTPS.
    ///
    /// # Errors
    ///
    /// The project ID must be a single nonempty segment.
    pub fn descope(base: &str, project: &str) -> Result<RemoteProviderBuilder, ConfigError> {
        if base.is_empty() {
            return Err(ConfigError::Invalid("missing Descope host"));
        }
        let base = base.trim_end_matches('/');
        let base = if base.contains("://") {
            base.to_owned()
        } else {
            format!("https://{base}")
        };
        project_builder(&base, project, &format!("{base}/v1/apps/{project}"))
    }

    /// Descope project or agentic MCP server discovery URL.
    ///
    /// # Errors
    ///
    /// The issuer must contain a project ID.
    pub fn descope_config(url: &str) -> Result<RemoteProviderBuilder, ConfigError> {
        let issuer = url.trim_end_matches('/').trim_end_matches(OPENID);
        let invalid = ConfigError::Invalid("expected a Descope project or agentic URL");
        let Ok(url) = Url::parse(issuer) else {
            return Err(invalid);
        };
        let segments = url.path().trim_matches('/').split('/').collect::<Vec<_>>();
        let project = match segments.as_slice() {
            ["v1", "apps", "agentic", project, server] => {
                check_id(server)?;
                *project
            }
            ["v1", "apps", project] if *project != "agentic" => *project,
            _ => return Err(invalid),
        };
        project_builder(&url.origin().ascii_serialization(), project, issuer)
    }
}

fn project_builder(
    base: &str,
    id: &str,
    issuer: &str,
) -> Result<RemoteProviderBuilder, ConfigError> {
    check_id(id)?;
    let project = format!("{base}/v1/apps/{id}");
    let agentic = format!("{base}/v1/apps/agentic/{id}");
    let jwt = JwtVerifier::builder()
        .jwks_uri(format!("{base}/{id}/.well-known/jwks.json"))
        .audience(id);
    let kind = JwtKind::Descope {
        project: project.clone(),
        agentic,
    };
    let mut builder =
        RemoteProviderBuilder::new("Descope", issuer.into(), Verifier::Jwt(jwt, kind))
            .forward(issuer);
    builder.scope_default = ScopeDefault::Discover;
    if issuer != project {
        builder = builder.forward(&project);
    }
    Ok(builder)
}

#[derive(Debug, Clone)]
pub(super) struct Discovery {
    client: Client,
    url: String,
    metadata: ProtectedResourceMetadata,
    cache: Arc<Mutex<Cache>>,
}

#[derive(Debug, Default)]
enum Cache {
    #[default]
    Empty,
    Retry(Instant),
    Ready(Vec<String>),
}

impl Discovery {
    pub(super) fn new(
        issuer: String,
        name: Option<String>,
        docs: Option<String>,
        client: Option<Client>,
    ) -> Result<Self, ConfigError> {
        let client = match client {
            Some(client) => client,
            None => Client::builder()
                .redirect(reqwest::redirect::Policy::none())
                .build()?,
        };
        let url = format!("{issuer}{OPENID}");
        let mut metadata = ProtectedResourceMetadata::new("", [issuer]);
        metadata.resource_name = name;
        metadata.resource_documentation = docs;
        Ok(Self {
            client,
            url,
            metadata,
            cache: Arc::default(),
        })
    }

    pub(super) fn route(&self, original: &AuthRoute, resource: String) -> AuthRoute {
        let mut discovery = self.clone();
        discovery.metadata.resource = resource;
        let fallback = original.clone();
        let handler = any(move |request: Request<Body>| {
            let this = discovery.clone();
            let fallback = fallback.clone();
            async move {
                let mut metadata = this.metadata.clone();
                let discover = matches!(*request.method(), Method::GET | Method::HEAD);
                if discover {
                    metadata.scopes_supported = this.scopes().await;
                }
                // The remote provider already validated every URL here.
                let route = metadata.route().unwrap_or(fallback);
                let response = route.handler().clone().oneshot(request).await;
                let mut response = response.unwrap_or_else(|never| match never {});
                if discover && metadata.scopes_supported.is_none() {
                    response
                        .headers_mut()
                        .insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
                }
                response
            }
        });
        AuthRoute::public(original.path(), handler)
    }

    async fn scopes(&self) -> Option<Vec<String>> {
        let request = self.client.get(&self.url).timeout(Duration::from_secs(10));
        self.cached(async { request.send().await.ok() }).await
    }

    async fn cached(
        &self,
        response: impl Future<Output = Option<reqwest::Response>>,
    ) -> Option<Vec<String>> {
        // A single bounded fetch serves concurrent metadata requests.
        let mut state = self.cache.lock().await;
        match &*state {
            Cache::Ready(scopes) => return Some(scopes.clone()),
            Cache::Retry(at) if *at > Instant::now() => return None,
            _ => {}
        }
        // Keep the backoff even if the initiating client disconnects.
        *state = Cache::Retry(Instant::now() + Duration::from_secs(5));
        let scopes = Self::read(response.await).await;
        *state = match &scopes {
            Some(scopes) => Cache::Ready(scopes.clone()),
            None => Cache::Retry(Instant::now() + Duration::from_secs(5)),
        };
        scopes
    }

    async fn read(response: Option<reqwest::Response>) -> Option<Vec<String>> {
        let mut response = response?;
        if !response.status().is_success() {
            return None;
        }
        let mut body = Vec::new();
        while let Some(chunk) = response.chunk().await.ok()? {
            if body.len() + chunk.len() > 1 << 20 {
                return None;
            }
            body.extend_from_slice(&chunk);
        }
        let doc: Value = serde_json::from_slice(&body).ok()?;
        let values = doc.get("scopes_supported")?.as_array()?;
        let scopes: Vec<_> = values
            .iter()
            .filter_map(Value::as_str)
            .map(str::to_owned)
            .collect();
        (values.is_empty() || !scopes.is_empty()).then_some(scopes)
    }
}

#[cfg(test)]
mod tests {
    use super::Discovery;
    use crate::RemoteProvider;
    use axum::{
        body::{Body, to_bytes},
        http::{Request, Response, header},
    };
    use fastmcp::auth::AuthProvider;
    use serde_json::Value;
    use std::time::Duration;
    use tower::ServiceExt;

    const DOC: &str = include_str!("../tests/fixtures/descope.json");

    #[tokio::test(start_paused = true)]
    async fn discovery_retries_after_failure_and_keeps_success() {
        let builder = RemoteProvider::descope_config(
            "https://api.descope.com/v1/apps/agentic/P2abc123/M123/.well-known/openid-configuration",
        )
        .unwrap();
        assert_eq!(
            builder.metadata,
            [
                "https://api.descope.com/v1/apps/agentic/P2abc123/M123/.well-known/oauth-authorization-server",
                "https://api.descope.com/v1/apps/P2abc123/.well-known/oauth-authorization-server"
            ]
        );
        let mut provider = builder
            .http_client(reqwest::Client::new())
            .base_url("https://api.example.com")
            .build()
            .unwrap();
        provider.discovery.as_mut().unwrap().url = "invalid".into();
        let route = provider.routes("/mcp")[0].handler().clone();
        let preflight = Request::builder()
            .method("OPTIONS")
            .body(Body::empty())
            .unwrap();
        assert!(
            route
                .clone()
                .oneshot(preflight)
                .await
                .unwrap()
                .status()
                .is_success()
        );
        let response = route
            .clone()
            .oneshot(Request::new(Body::empty()))
            .await
            .unwrap();
        assert_eq!(response.headers()[header::CACHE_CONTROL], "no-store");
        let fixture = |doc: &'static str| async move { Some(Response::new(doc).into()) };
        let discovery = provider.discovery.as_ref().unwrap();
        assert_eq!(discovery.cached(fixture(DOC)).await, None);
        tokio::time::advance(Duration::from_secs(5)).await;
        assert_eq!(discovery.cached(fixture("invalid")).await, None);
        tokio::time::advance(Duration::from_secs(5)).await;
        assert!(discovery.cached(fixture(DOC)).await.is_some());
        assert!(discovery.cached(fixture("invalid")).await.is_some());
        let response = route.oneshot(Request::new(Body::empty())).await.unwrap();
        let body: Value =
            serde_json::from_slice(&to_bytes(response.into_body(), 8192).await.unwrap()).unwrap();
        assert_eq!(
            body["scopes_supported"],
            serde_json::from_str::<Value>(DOC).unwrap()["scopes_supported"]
        );
    }

    #[tokio::test]
    async fn failed_or_oversized_discovery() {
        let unavailable = Response::builder().status(503).body(DOC).unwrap();
        assert_eq!(Discovery::read(Some(unavailable.into())).await, None);
        let huge = Response::new(vec![0_u8; (1 << 20) + 1]);
        assert_eq!(Discovery::read(Some(huge.into())).await, None);
    }

    #[test]
    fn project_urls_and_invalid_settings() {
        let provider =
            RemoteProvider::descope_config("https://api.descope.com/v1/apps/P2abc123").unwrap();
        assert_eq!(provider.metadata.len(), 1);
        assert!(RemoteProvider::descope_config("https://api.descope.com/v1/apps/agentic").is_err());
        assert!(RemoteProvider::descope("", "id").is_err());
    }
}
