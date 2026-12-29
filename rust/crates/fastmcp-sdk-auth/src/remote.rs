//! [`RemoteAuthProvider`], the port of Python `FastMCP`'s
//! `RemoteAuthProvider`.

use std::{sync::Arc, time::Duration};

use axum::{
    body::Body,
    http::{Method, Request, StatusCode, header},
    response::{IntoResponse, Response},
    routing::any,
};
use fastmcp::{
    AccessToken,
    auth::{AuthProvider, AuthRoute, DynAuthProvider, VerifyError},
    protocol::JsonObject,
};
use tokio::{sync::watch, time::Instant};

use crate::{
    ConfigError, error_text, http_client, jwks::get, metadata::ProtectedResourceMetadata,
    multi::source_id, url::BaseUrls,
};

/// Where a [`RemoteAuthProvider`] serves forwarded authorization server
/// metadata, as Python `FastMCP`'s providers do.
const AUTHORIZATION_SERVER_METADATA: &str = "/.well-known/oauth-authorization-server";

/// How long a forwarded document is served without fetching it again, so
/// that requests to a public route do not each become a request to the
/// authorization server.
const FORWARDED_TTL: Duration = Duration::from_mins(5);

/// How long after a failed fetch no request fetches again.
const FORWARDED_RETRY: Duration = Duration::from_secs(5);

/// The timeout of each fetch, as `httpx`'s default in Python.
const FORWARDED_TIMEOUT: Duration = Duration::from_secs(5);

/// Protects a server with tokens that known authorization servers issue:
/// it verifies them with a verifier, such as a
/// [`JwtVerifier`](crate::JwtVerifier), and serves the RFC 9728 protected
/// resource metadata that tells a client where to get one.  It is Python
/// `FastMCP`'s `RemoteAuthProvider`.
///
/// ```
/// use fastmcp_auth::{JwtVerifier, RemoteAuthProvider};
///
/// let verifier = JwtVerifier::builder()
///     .jwks_uri("https://auth.example.com/.well-known/jwks.json")
///     .issuer("https://auth.example.com")
///     .audience("https://api.example.com/mcp")
///     .required_scopes(["notes:read"])
///     .build()?;
/// let provider = RemoteAuthProvider::builder(verifier)
///     .authorization_server("https://auth.example.com")
///     .base_url("https://api.example.com")
///     .resource_name("Notes API")
///     .build()?;
/// # Ok::<(), fastmcp_auth::ConfigError>(())
/// ```
#[derive(Debug)]
pub struct RemoteAuthProvider {
    verifier: DynAuthProvider,
    authorization_servers: Vec<String>,
    urls: BaseUrls,
    scopes_supported: Option<Vec<String>>,
    challenge_scopes: Option<Vec<String>>,
    required_scopes: Vec<String>,
    resource_name: Option<String>,
    resource_documentation: Option<String>,
    forwarder: Option<Arc<Forwarder>>,
}

/// Configures a [`RemoteAuthProvider`].
#[derive(Debug)]
#[must_use]
pub struct RemoteAuthProviderBuilder {
    verifier: DynAuthProvider,
    authorization_servers: Vec<String>,
    urls: BaseUrls,
    scopes_supported: Option<Vec<String>>,
    challenge_scopes: Option<Vec<String>>,
    required_scopes: Option<Vec<String>>,
    resource_name: Option<String>,
    resource_documentation: Option<String>,
    metadata_urls: Vec<String>,
    server_name: Option<String>,
    client: Option<reqwest::Client>,
    timeout: Duration,
}

fn strings<S: Into<String>>(items: impl IntoIterator<Item = S>) -> Vec<String> {
    items.into_iter().map(Into::into).collect()
}

impl RemoteAuthProviderBuilder {
    /// Adds an issuer of the tokens, which the metadata advertises.  It
    /// needs at least one.
    pub fn authorization_server(mut self, url: impl Into<String>) -> Self {
        self.authorization_servers.push(url.into());
        self
    }

    /// The server's public URL, such as `https://api.example.com`.  It is
    /// required.
    pub fn base_url(mut self, url: impl Into<String>) -> Self {
        self.urls.base_url = Some(url.into());
        self
    }

    /// The base of the advertised resource URL, in place of the base URL.
    /// It does not set the verifier's audience.
    pub fn resource_base_url(mut self, url: impl Into<String>) -> Self {
        self.urls.resource_base_url = Some(url.into());
        self
    }

    /// The scopes to advertise, in place of the verifier's.  Set them when
    /// clients request scopes in another form than tokens carry them, such
    /// as Microsoft Entra ID's full URIs.
    pub fn scopes_supported<S: Into<String>>(
        mut self,
        scopes: impl IntoIterator<Item = S>,
    ) -> Self {
        self.scopes_supported = Some(strings(scopes));
        self
    }

    /// The scopes a challenge asks for in place of the required scopes.
    /// Without them, the verifier translates the required scopes.
    pub fn challenge_scopes<S: Into<String>>(
        mut self,
        scopes: impl IntoIterator<Item = S>,
    ) -> Self {
        self.challenge_scopes = Some(strings(scopes));
        self
    }

    /// The scopes every request needs, in place of the verifier's.
    pub fn required_scopes<S: Into<String>>(mut self, scopes: impl IntoIterator<Item = S>) -> Self {
        self.required_scopes = Some(strings(scopes));
        self
    }

    /// A name for the resource that people read.
    pub fn resource_name(mut self, name: impl Into<String>) -> Self {
        self.resource_name = Some(name.into());
        self
    }

    /// The URL of the resource's documentation.
    pub fn resource_documentation(mut self, url: impl Into<String>) -> Self {
        self.resource_documentation = Some(url.into());
        self
    }

    /// Adds a URL of the authorization server's RFC 8414 metadata.  With
    /// any, the provider also serves `/.well-known/oauth-authorization-server`
    /// with the document of the first URL that answers, for clients that
    /// look for it on the resource server, as Python `FastMCP`'s Auth0 and
    /// Descope providers do.  The document is cached for five minutes, and
    /// after a failed fetch no request fetches again for five seconds.
    pub fn authorization_server_metadata_url(mut self, url: impl Into<String>) -> Self {
        self.metadata_urls.push(url.into());
        self
    }

    /// The name of the authorization server in the error a client gets when
    /// no metadata URL answers; `authorization server` by default.
    pub fn authorization_server_name(mut self, name: impl Into<String>) -> Self {
        self.server_name = Some(name.into());
        self
    }

    /// The client that fetches the authorization server metadata, in place
    /// of one that follows no redirects.  [`timeout`](Self::timeout) bounds
    /// each fetch whatever the client's own timeouts.
    pub fn http_client(mut self, client: reqwest::Client) -> Self {
        self.client = Some(client);
        self
    }

    /// How long a fetch of the authorization server metadata may take
    /// before it fails, whatever the client: 5 seconds by default, as
    /// Python's.
    pub fn timeout(mut self, timeout: Duration) -> Self {
        self.timeout = timeout;
        self
    }

    /// The provider.
    ///
    /// # Errors
    ///
    /// [`ConfigError`] without an authorization server or a base URL, or
    /// when a URL is not an http or https URL.
    pub fn build(self) -> Result<RemoteAuthProvider, ConfigError> {
        if self.authorization_servers.is_empty() {
            return Err(ConfigError::new(
                "a RemoteAuthProvider needs at least one authorization server",
            ));
        }
        if self.urls.base_url.is_none() {
            return Err(ConfigError::new("a RemoteAuthProvider needs a base URL"));
        }
        self.urls.check()?;
        let forwarder = if self.metadata_urls.is_empty() {
            None
        } else {
            let client = match self.client {
                Some(client) => client,
                None => http_client(self.timeout)?,
            };
            let name = self
                .server_name
                .unwrap_or_else(|| "authorization server".to_owned());
            let fetch = (client, self.timeout);
            Some(Arc::new(Forwarder::new(self.metadata_urls, name, fetch)))
        };
        let required = self.required_scopes;
        let provider = RemoteAuthProvider {
            required_scopes: required.unwrap_or_else(|| self.verifier.required_scopes()),
            verifier: self.verifier,
            authorization_servers: self.authorization_servers,
            urls: self.urls,
            scopes_supported: self.scopes_supported,
            challenge_scopes: self.challenge_scopes,
            resource_name: self.resource_name,
            resource_documentation: self.resource_documentation,
            forwarder,
        };
        // Check the metadata now rather than when the server starts.
        provider.metadata("/mcp").to_json()?;
        Ok(provider)
    }
}

impl RemoteAuthProvider {
    /// A builder for a provider that verifies tokens with `verifier`.
    pub fn builder(verifier: impl AuthProvider) -> RemoteAuthProviderBuilder {
        RemoteAuthProviderBuilder {
            verifier: DynAuthProvider::new(verifier),
            authorization_servers: Vec::new(),
            urls: BaseUrls::default(),
            scopes_supported: None,
            challenge_scopes: None,
            required_scopes: None,
            resource_name: None,
            resource_documentation: None,
            metadata_urls: Vec::new(),
            server_name: None,
            client: None,
            timeout: FORWARDED_TIMEOUT,
        }
    }

    fn metadata(&self, mcp_path: &str) -> ProtectedResourceMetadata {
        let mut metadata = ProtectedResourceMetadata::new(
            self.urls.resource_url(mcp_path).unwrap_or_default(),
            self.authorization_servers.clone(),
        );
        metadata.scopes_supported = Some(self.scopes_supported());
        metadata.resource_name.clone_from(&self.resource_name);
        metadata
            .resource_documentation
            .clone_from(&self.resource_documentation);
        metadata
    }
}

impl AuthProvider for RemoteAuthProvider {
    async fn verify_token(&self, token: &str) -> Result<AccessToken, VerifyError> {
        self.verifier.verify_token(token).await
    }

    fn required_scopes(&self) -> Vec<String> {
        self.required_scopes.clone()
    }

    /// The scopes given to the builder, or else the verifier's.
    fn scopes_supported(&self) -> Vec<String> {
        let configured = self.scopes_supported.clone();
        configured.unwrap_or_else(|| self.verifier.scopes_supported())
    }

    /// The challenge scopes given to the builder, for a challenge that needs
    /// the required scopes, and otherwise what the verifier translates
    /// `required` to.
    fn challenge_scopes(&self, required: Option<&[String]>) -> Vec<String> {
        let effective = required.unwrap_or(&self.required_scopes);
        match &self.challenge_scopes {
            Some(scopes) if effective == self.required_scopes.as_slice() => scopes.clone(),
            _ => self.verifier.challenge_scopes(required),
        }
    }

    fn resource_url(&self, mcp_path: &str) -> Option<String> {
        self.urls.resource_url(mcp_path)
    }

    /// The protected resource metadata route, and with metadata URLs, the
    /// route that forwards the authorization server metadata.
    fn routes(&self, mcp_path: &str) -> Vec<AuthRoute> {
        // The builder checked the URLs, so only an `mcp_path` that makes
        // the resource URL invalid fails here, and then there is no
        // metadata to serve.
        let metadata = self.metadata(mcp_path).route().ok();
        let forwarded = self.forwarder.clone().map(|forwarder| {
            let handler = any(move |request: Request<Body>| {
                let forwarder = forwarder.clone();
                async move { forwarder.serve(request.method()).await }
            });
            AuthRoute::public(AUTHORIZATION_SERVER_METADATA, handler)
        });
        metadata.into_iter().chain(forwarded).collect()
    }

    /// The verifier's source ID, as Python describes a
    /// `RemoteAuthProvider`.
    fn source_descriptor(&self) -> JsonObject {
        let mut descriptor = JsonObject::new();
        descriptor.insert("token_verifier".into(), source_id(&self.verifier).into());
        descriptor
    }
}

/// Serves the authorization server's metadata from a cache that one fetch
/// at a time refreshes, with the rules of Python `FastMCP`'s
/// `RemoteAuthProvider`: the first URL that answers 2xx with JSON wins, and
/// after a failed refresh the last document is served, or else 500.
#[derive(Debug)]
struct Forwarder {
    urls: Vec<String>,
    name: String,
    client: reqwest::Client,
    timeout: Duration,
    /// Held only to read or change the state, never across a fetch, so a
    /// request never waits for a refresh while the document is fresh.
    state: std::sync::Mutex<Forwarded>,
}

#[derive(Debug, Default)]
struct Forwarded {
    document: Option<String>,
    expires_at: Option<Instant>,
    retry_at: Option<Instant>,
    /// The end of the refresh that is running, which requests wait on.
    refresh: Option<watch::Receiver<bool>>,
}

impl Forwarder {
    fn new(
        urls: Vec<String>,
        name: String,
        (client, timeout): (reqwest::Client, Duration),
    ) -> Self {
        Self {
            urls,
            name,
            client,
            timeout,
            state: std::sync::Mutex::default(),
        }
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, Forwarded> {
        // Each change to the state is one assignment, so it is consistent
        // whatever panicked while it was held.
        self.state
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    /// Answers a GET or HEAD with the metadata, and any other method with
    /// 405, as Starlette does for a GET route.
    async fn serve(self: Arc<Self>, method: &Method) -> Response {
        if method != Method::GET && method != Method::HEAD {
            let headers = [
                (header::ALLOW, "GET, HEAD"),
                (header::CONTENT_TYPE, "text/plain; charset=utf-8"),
            ];
            return (
                StatusCode::METHOD_NOT_ALLOWED,
                headers,
                "Method Not Allowed",
            )
                .into_response();
        }
        let (status, body) = if let Some(document) = self.clone().current().await {
            (StatusCode::OK, document)
        } else {
            // The upstream error stays in the log: it can name internal
            // addresses, and this route answers anyone.
            let description = format!("Failed to fetch {} metadata", self.name);
            let body =
                serde_json::json!({"error": "server_error", "error_description": description});
            (StatusCode::INTERNAL_SERVER_ERROR, body.to_string())
        };
        (status, [(header::CONTENT_TYPE, "application/json")], body).into_response()
    }

    /// The cached document, refreshed when it has expired, unless the last
    /// refresh failed less than [`FORWARDED_RETRY`] ago.  After a failure it
    /// is the last document, if any.
    ///
    /// One refresh runs at a time, as its own task, so a client that hangs
    /// up during the fetch neither cancels it nor starts the retry wait on
    /// a fetch that never finished.  Every request that needs it waits on a
    /// channel for its end, so a request whose client hangs up leaves
    /// nothing behind.
    async fn current(self: Arc<Self>) -> Option<String> {
        let mut finished = {
            let mut state = self.lock();
            if state.expires_at.is_some_and(|at| Instant::now() < at) {
                return state.document.clone();
            }
            if let Some(running) = &state.refresh {
                running.clone()
            } else if state.retry_at.is_some_and(|at| Instant::now() < at) {
                return state.document.clone();
            } else {
                let (done, finished) = watch::channel(false);
                state.refresh = Some(finished.clone());
                tokio::spawn(self.clone().refresh(done));
                finished
            }
        };
        // The refresh ends with true, or drops the sender if it panics;
        // either way the state holds the document to serve.
        drop(finished.wait_for(|done| *done).await);
        self.lock().document.clone()
    }

    /// Fetches the document from the first URL that answers, and tells
    /// the requests waiting for it.
    async fn refresh(self: Arc<Self>, done: watch::Sender<bool>) {
        let running = Running(self.clone());
        let mut error = String::new();
        let mut fetched = None;
        for url in &self.urls {
            match fetch_json(&self.client, url, self.timeout).await {
                Ok(document) => {
                    fetched = Some(document);
                    break;
                }
                Err(failure) => error = failure,
            }
        }
        let mut state = self.lock();
        if let Some(document) = fetched {
            state.document = Some(document);
            state.expires_at = Some(Instant::now() + FORWARDED_TTL);
        } else {
            state.retry_at = Some(Instant::now() + FORWARDED_RETRY);
            tracing::warn!(name = self.name, %error, "failed to fetch authorization server metadata");
        }
        drop(state);
        drop(running);
        done.send_replace(true);
    }
}

/// Clears the running refresh when the refresh task ends, a panic
/// included, so a later request can start another.
struct Running(Arc<Forwarder>);

impl Drop for Running {
    fn drop(&mut self) {
        self.0.lock().refresh = None;
    }
}

/// Fetches `url` and returns its body as compact JSON, the form Starlette's
/// `JSONResponse` writes the document Python decoded, keys in their order.
async fn fetch_json(
    client: &reqwest::Client,
    url: &str,
    timeout: Duration,
) -> Result<String, String> {
    let body = get(client, url, timeout).await?;
    serde_json::from_slice::<serde_json::Value>(&body).map_err(error_text)?;
    Ok(compact(&String::from_utf8_lossy(&body)))
}

/// `json` with the whitespace between tokens removed.
fn compact(json: &str) -> String {
    let mut out = String::with_capacity(json.len());
    let (mut in_string, mut escaped) = (false, false);
    for c in json.chars() {
        if in_string {
            out.push(c);
            match (escaped, c) {
                (true, _) => escaped = false,
                (false, '\\') => escaped = true,
                (false, '"') => in_string = false,
                _ => {}
            }
        } else if c == '"' {
            in_string = true;
            out.push(c);
        } else if !c.is_ascii_whitespace() {
            out.push(c);
        }
    }
    out
}

#[cfg(test)]
mod tests {
    #[test]
    fn compact_keeps_strings_and_order() {
        let json = "{ \"b\" : [1, \"a \\\" b\"],\n\t\"a\": {} }";
        assert_eq!(super::compact(json), r#"{"b":[1,"a \" b"],"a":{}}"#);
    }
}
