//! The RFC 9728 protected resource metadata document and the route that
//! serves it as Python `FastMCP` does.

use axum::{
    body::Body,
    http::{HeaderMap, HeaderValue, Method, Request, StatusCode, header},
    response::{IntoResponse, Response},
    routing::any,
};
use fastmcp::auth::{AuthRoute, protected_resource_metadata_url};
use serde::Serialize;

use crate::{ConfigError, url::metadata_url};

/// The RFC 9728 document that tells a client which authorization servers
/// issue tokens for a protected resource.  [`route`](Self::route) serves it
/// as Python `FastMCP` does, and
/// [`RemoteAuthProvider`](crate::RemoteAuthProvider) serves one for its
/// server.
///
/// ```
/// use fastmcp_auth::ProtectedResourceMetadata;
///
/// let mut metadata = ProtectedResourceMetadata::new(
///     "https://api.example.com/mcp",
///     ["https://auth.example.com"],
/// );
/// metadata.scopes_supported = Some(vec!["notes:read".to_owned()]);
/// let route = metadata.route()?;
/// assert_eq!(route.path(), "/.well-known/oauth-protected-resource/mcp");
/// # Ok::<(), fastmcp_auth::ConfigError>(())
/// ```
#[derive(Clone, Debug, Default, PartialEq, Eq)]
#[non_exhaustive]
pub struct ProtectedResourceMetadata {
    /// The URL of the protected MCP endpoint.
    pub resource: String,
    /// The issuers whose tokens the resource accepts.  It needs at least
    /// one.
    pub authorization_servers: Vec<String>,
    /// The scopes the resource understands, when it lists them.  An empty
    /// list is written as `[]`.
    pub scopes_supported: Option<Vec<String>>,
    /// A name for the resource that people read.
    pub resource_name: Option<String>,
    /// The URL of the resource's documentation.
    pub resource_documentation: Option<String>,
}

/// The document with the names and in the order Python writes it, so the
/// two serve the same bytes.
#[derive(Serialize)]
struct Document<'a> {
    resource: String,
    authorization_servers: Vec<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    scopes_supported: Option<&'a [String]>,
    bearer_methods_supported: [&'static str; 1],
    #[serde(skip_serializing_if = "Option::is_none")]
    resource_name: Option<&'a str>,
    #[serde(skip_serializing_if = "Option::is_none")]
    resource_documentation: Option<String>,
}

fn normalized(what: &str, raw: &str) -> Result<String, ConfigError> {
    metadata_url(raw)
        .ok_or_else(|| ConfigError::new(format!("{what} {raw:?} is not an http or https URL")))
}

impl ProtectedResourceMetadata {
    /// The metadata of `resource`, whose tokens `authorization_servers`
    /// issue.
    pub fn new<S: Into<String>>(
        resource: impl Into<String>,
        authorization_servers: impl IntoIterator<Item = S>,
    ) -> Self {
        Self {
            resource: resource.into(),
            authorization_servers: authorization_servers.into_iter().map(Into::into).collect(),
            ..Self::default()
        }
    }

    /// The document as Python `FastMCP` serves it: compact JSON with the
    /// URLs normalized, and `header` as the only bearer method, since MCP
    /// accepts a token only in the `Authorization` header.
    ///
    /// # Errors
    ///
    /// [`ConfigError`] when a URL is not an http or https URL, or there is
    /// no authorization server.
    pub fn to_json(&self) -> Result<String, ConfigError> {
        if self.authorization_servers.is_empty() {
            return Err(ConfigError::new(
                "protected resource metadata needs at least one authorization server",
            ));
        }
        let servers = self.authorization_servers.iter();
        let document = Document {
            resource: normalized("the resource", &self.resource)?,
            authorization_servers: servers
                .map(|server| normalized("the authorization server", server))
                .collect::<Result<_, _>>()?,
            scopes_supported: self.scopes_supported.as_deref(),
            bearer_methods_supported: ["header"],
            resource_name: self.resource_name.as_deref(),
            resource_documentation: self
                .resource_documentation
                .as_deref()
                .map(|url| normalized("the resource documentation", url))
                .transpose()?,
        };
        // Strings and lists of strings always serialize.
        Ok(serde_json::to_string(&document).unwrap_or_default())
    }

    /// The route that serves the document at its RFC 9728 path,
    /// `/.well-known/oauth-protected-resource` followed by the resource's
    /// path, to any origin, with Python's caching and CORS headers.
    ///
    /// # Errors
    ///
    /// The errors of [`to_json`](Self::to_json).
    pub fn route(&self) -> Result<AuthRoute, ConfigError> {
        let body = self.to_json()?;
        let resource = normalized("the resource", &self.resource)?;
        let url = protected_resource_metadata_url(&resource).unwrap_or_default();
        let path = url.parse::<http::Uri>().map(|uri| uri.path().to_owned());
        let path = path.unwrap_or_default();
        let handler = any(move |request: Request<Body>| {
            let body = body.clone();
            async move { serve(request.method(), request.headers(), body) }
        });
        Ok(AuthRoute::public(path, handler))
    }
}

/// The CORS policy of the metadata route: Starlette's `CORSMiddleware`
/// with any origin, GET and OPTIONS, and the `MCP-Protocol-Version` header.
const PREFLIGHT_VARY: &str = "Origin, Access-Control-Request-Method, Access-Control-Request-Headers, Access-Control-Request-Private-Network";
const ALLOW_HEADERS: &str =
    "Accept, Accept-Language, Content-Language, Content-Type, mcp-protocol-version";

/// Answers a request for the document, so that a client in a web page on
/// any origin can discover the authorization server.
fn serve(method: &Method, headers: &HeaderMap, body: String) -> Response {
    if ![Method::GET, Method::HEAD, Method::OPTIONS].contains(method) {
        let mut response = plain_text(StatusCode::METHOD_NOT_ALLOWED, "Method Not Allowed");
        let allow = HeaderValue::from_static("GET, HEAD, OPTIONS");
        response.headers_mut().insert(header::ALLOW, allow);
        return response;
    }
    let origin = headers.contains_key(header::ORIGIN);
    let preflight = headers.contains_key(header::ACCESS_CONTROL_REQUEST_METHOD);
    if origin && preflight && method == Method::OPTIONS {
        return preflight_response(headers);
    }
    let mut response = (
        [
            (header::CACHE_CONTROL, "public, max-age=3600"),
            (header::CONTENT_TYPE, "application/json"),
            (header::VARY, "Origin"),
        ],
        body,
    )
        .into_response();
    if origin {
        let any_origin = HeaderValue::from_static("*");
        response
            .headers_mut()
            .insert(header::ACCESS_CONTROL_ALLOW_ORIGIN, any_origin);
    }
    response
}

/// Answers a CORS preflight as Starlette does: OK, or 400 naming what the
/// policy does not allow, with the policy's headers either way.
fn preflight_response(headers: &HeaderMap) -> Response {
    let failures = preflight_failures(headers);
    let mut response = if failures.is_empty() {
        plain_text(StatusCode::OK, "OK")
    } else {
        let text = format!("Disallowed CORS {}", failures.join(", "));
        plain_text(StatusCode::BAD_REQUEST, &text)
    };
    let policy = [
        (header::VARY, PREFLIGHT_VARY),
        (header::ACCESS_CONTROL_ALLOW_ORIGIN, "*"),
        (header::ACCESS_CONTROL_ALLOW_METHODS, "GET, OPTIONS"),
        (header::ACCESS_CONTROL_MAX_AGE, "600"),
        (header::ACCESS_CONTROL_ALLOW_HEADERS, ALLOW_HEADERS),
    ];
    for (name, value) in policy {
        response
            .headers_mut()
            .insert(name, HeaderValue::from_static(value));
    }
    response
}

/// What a preflight asks for that the policy does not allow, in Starlette's
/// order and words.  Starlette compares the method exactly and the header
/// names without case, after stripping spaces.
fn preflight_failures(headers: &HeaderMap) -> Vec<&'static str> {
    let text = |name| {
        headers
            .get(name)
            .map(|v: &HeaderValue| String::from_utf8_lossy(v.as_bytes()).into_owned())
    };
    let mut failures = Vec::new();
    let method = text(header::ACCESS_CONTROL_REQUEST_METHOD).unwrap_or_default();
    if method != "GET" && method != "OPTIONS" {
        failures.push("method");
    }
    if let Some(requested) = text(header::ACCESS_CONTROL_REQUEST_HEADERS) {
        let allowed = ALLOW_HEADERS.to_lowercase();
        let allowed: Vec<&str> = allowed.split(", ").collect();
        let lower = requested.to_lowercase();
        if lower.split(',').any(|name| !allowed.contains(&name.trim())) {
            failures.push("headers");
        }
    }
    if headers.contains_key("access-control-request-private-network") {
        failures.push("private-network");
    }
    failures
}

fn plain_text(status: StatusCode, text: &str) -> Response {
    let content_type = [(header::CONTENT_TYPE, "text/plain; charset=utf-8")];
    (status, content_type, text.to_owned()).into_response()
}
