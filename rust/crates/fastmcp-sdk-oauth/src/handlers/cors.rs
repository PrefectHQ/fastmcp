//! The CORS policy of the metadata, token, registration, and revocation
//! routes: Starlette's `CORSMiddleware` with any origin, the route's
//! methods, and the `MCP-Protocol-Version` header, as the MCP SDK's
//! `create_auth_routes` sets it.  A browser client on another origin needs
//! it to read the metadata; [`AuthRoute`](fastmcp::auth::AuthRoute) decides
//! separately which origins may reach a route at all.

use axum::{
    http::{HeaderMap, HeaderValue, Method, StatusCode, header},
    response::Response,
};

use super::plain_text;

const ALLOW_HEADERS: &str =
    "Accept, Accept-Language, Content-Language, Content-Type, mcp-protocol-version";
const PREFLIGHT_VARY: &str = "Origin, Access-Control-Request-Method, Access-Control-Request-Headers, Access-Control-Request-Private-Network";

/// The methods a route allows across origins, sorted as Starlette writes
/// them in `Access-Control-Allow-Methods`.
#[derive(Clone, Copy, Debug)]
pub(crate) struct Cors(pub(crate) &'static [&'static str]);

/// Metadata: read it with GET.
pub(crate) const READ: Cors = Cors(&["GET", "OPTIONS"]);
/// The token, registration, and revocation endpoints: POST to them.
pub(crate) const POST: Cors = Cors(&["OPTIONS", "POST"]);

impl Cors {
    /// The answer to a CORS preflight, which Starlette gives without
    /// calling the endpoint, or `None` when the request is not one.
    pub(crate) fn preflight(self, method: &Method, headers: &HeaderMap) -> Option<Response> {
        let preflight = method == Method::OPTIONS
            && headers.contains_key(header::ORIGIN)
            && headers.contains_key(header::ACCESS_CONTROL_REQUEST_METHOD);
        if !preflight {
            return None;
        }
        let failures = self.failures(headers);
        let mut response = if failures.is_empty() {
            plain_text(StatusCode::OK, "OK")
        } else {
            let text = format!("Disallowed CORS {}", failures.join(", "));
            plain_text(StatusCode::BAD_REQUEST, &text)
        };
        let methods = self.0.join(", ");
        let policy = [
            (header::VARY, PREFLIGHT_VARY.to_owned()),
            (header::ACCESS_CONTROL_ALLOW_ORIGIN, "*".to_owned()),
            (header::ACCESS_CONTROL_ALLOW_METHODS, methods),
            (header::ACCESS_CONTROL_MAX_AGE, "600".to_owned()),
            (
                header::ACCESS_CONTROL_ALLOW_HEADERS,
                ALLOW_HEADERS.to_owned(),
            ),
        ];
        let policy = policy
            .into_iter()
            .filter_map(|(name, value)| Some((name, HeaderValue::from_str(&value).ok()?)));
        response.headers_mut().extend(policy);
        Some(response)
    }

    /// What a preflight asks for that the policy does not allow, in
    /// Starlette's order and words.  Starlette compares the method exactly
    /// and the header names without case, after stripping spaces.
    fn failures(self, headers: &HeaderMap) -> Vec<&'static str> {
        let text = |name| {
            headers
                .get(name)
                .map(|v: &HeaderValue| String::from_utf8_lossy(v.as_bytes()).into_owned())
        };
        let mut failures = Vec::new();
        let method = text(header::ACCESS_CONTROL_REQUEST_METHOD).unwrap_or_default();
        if !self.0.contains(&method.as_str()) {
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
}

/// Lets any origin read `response`, when the request came with an
/// `Origin`, as Starlette's simple responses do.
pub(crate) fn allow_origin(headers: &HeaderMap, mut response: Response) -> Response {
    if headers.contains_key(header::ORIGIN) {
        response.headers_mut().insert(
            header::ACCESS_CONTROL_ALLOW_ORIGIN,
            HeaderValue::from_static("*"),
        );
    }
    response
}
