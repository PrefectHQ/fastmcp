//! The endpoints of the authorization server, ported from the MCP SDK's
//! `mcp.server.auth.handlers` and the routes `create_auth_routes` builds
//! for them, with the HTTP behavior of the Starlette app they run in.

mod authorize;
mod cors;
pub(crate) mod form;
mod metadata;
mod register;
mod revoke;
mod token;
mod unknown_client;
mod validation;

use axum::{
    body::Body,
    extract::FromRequest as _,
    http::{HeaderMap, HeaderValue, Method, Request, StatusCode, header},
    response::{IntoResponse, Response},
};

pub(crate) use self::{
    authorize::authorize, metadata::metadata, register::register, revoke::revoke, token::token,
};

/// The largest request body an endpoint reads, the MCP SDK's
/// `DEFAULT_MAX_REQUEST_BODY_SIZE`.  A form or a registration is a few
/// kilobytes; the limit keeps a client from making the server hold an
/// unbounded body in memory.
pub(crate) const MAX_BODY: usize = 4 * 1024 * 1024;

/// Answers with Starlette's 405 when `method` is not one of `allowed`,
/// which a route lists sorted, as Starlette writes its `Allow` header.
pub(crate) fn method_not_allowed(method: &Method, allowed: &[&str]) -> Option<Response> {
    if allowed.contains(&method.as_str()) {
        return None;
    }
    let mut response = plain_text(StatusCode::METHOD_NOT_ALLOWED, "Method Not Allowed");
    let allow = HeaderValue::from_str(&allowed.join(", ")).ok();
    response
        .headers_mut()
        .extend(allow.map(|allow| (header::ALLOW, allow)));
    Some(response)
}

/// Reads a request body of at most [`MAX_BODY`] bytes, and at most the
/// server's limit, or answers 413 as the SDK's `RequestBodyLimitMiddleware`
/// does.
pub(crate) async fn read_body(request: Request<Body>) -> Result<(HeaderMap, Vec<u8>), Response> {
    read_body_up_to(request, MAX_BODY).await
}

/// The request's headers and body, or 413 when the body is longer than
/// `limit` bytes or than the limit of an axum `DefaultBodyLimit` layer,
/// which the `FastMCP` server sets to its `max_request_body_bytes`.
pub(crate) async fn read_body_up_to(
    request: Request<Body>,
    limit: usize,
) -> Result<(HeaderMap, Vec<u8>), Response> {
    let (parts, body) = request.into_parts();
    let declared = parts
        .headers
        .get(header::CONTENT_LENGTH)
        .and_then(|v| v.to_str().ok())
        .and_then(|v| v.trim().parse::<u64>().ok());
    let too_large = || plain_text(StatusCode::PAYLOAD_TOO_LARGE, "Request body too large");
    if declared.is_some_and(|size| size > limit as u64) {
        return Err(too_large());
    }
    let headers = parts.headers.clone();
    // The `Bytes` extractor reads the layer's limit from the request, and
    // the body it reads stops at this endpoint's own.
    let body = Body::new(http_body_util::Limited::new(body, limit));
    let request = Request::from_parts(parts, body);
    match axum::body::Bytes::from_request(request, &()).await {
        Ok(bytes) => Ok((headers, bytes.to_vec())),
        Err(_) => Err(too_large()),
    }
}

pub(crate) fn plain_text(status: StatusCode, text: &str) -> Response {
    let content_type = [(header::CONTENT_TYPE, "text/plain; charset=utf-8")];
    (status, content_type, text.to_owned()).into_response()
}

/// A JSON response with `headers`, as the SDK's `PydanticJSONResponse`
/// writes one.
pub(crate) fn json(status: StatusCode, body: String, headers: &[(&str, &str)]) -> Response {
    let mut response = (status, [(header::CONTENT_TYPE, "application/json")], body).into_response();
    let headers = headers.iter().filter_map(|(name, value)| {
        let name = header::HeaderName::from_bytes(name.as_bytes()).ok()?;
        Some((name, HeaderValue::from_str(value).ok()?))
    });
    response.headers_mut().extend(headers);
    response
}

/// The headers RFC 6749 section 5.1 requires on a token response.
pub(crate) const NO_STORE: [(&str, &str); 2] =
    [("cache-control", "no-store"), ("pragma", "no-cache")];

/// An OAuth error body, with the members in the order the SDK's models
/// write them, leaving out the ones that are not set.
#[derive(serde::Serialize)]
struct ErrorBody<'a> {
    error: &'a str,
    #[serde(skip_serializing_if = "Option::is_none")]
    error_description: Option<&'a str>,
    #[serde(skip_serializing_if = "Option::is_none")]
    state: Option<&'a str>,
}

/// `{"error": ..., "error_description": ..., "state": ...}`.
pub(crate) fn error_body_with_state(
    error: &str,
    error_description: Option<&str>,
    state: Option<&str>,
) -> String {
    let body = ErrorBody {
        error,
        error_description,
        state,
    };
    // Strings always serialize.
    serde_json::to_string(&body).unwrap_or_default()
}

/// `{"error": ..., "error_description": ...}`.
pub(crate) fn error_body(error: &str, error_description: Option<&str>) -> String {
    error_body_with_state(error, error_description, None)
}

/// The 500 that Starlette sends for an exception, without its text: a
/// provider's failure can name its store or its upstream, which the client
/// must not see.  The error is logged instead.
pub(crate) fn internal_error(error: &dyn std::fmt::Display) -> Response {
    tracing::error!(%error, "the OAuth provider failed");
    plain_text(StatusCode::INTERNAL_SERVER_ERROR, "Internal Server Error")
}
