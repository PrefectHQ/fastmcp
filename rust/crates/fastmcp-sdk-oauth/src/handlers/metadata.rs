//! The authorization server metadata endpoint (RFC 8414), the MCP SDK's
//! `MetadataHandler` behind its CORS policy.

use axum::{
    body::Body,
    http::{Request, StatusCode},
    routing::{MethodRouter, any},
};

use super::{cors, json, method_not_allowed};

/// The route that serves `document` to any origin, cached for an hour.
pub(crate) fn metadata(document: String) -> MethodRouter {
    any(move |request: Request<Body>| {
        let document = document.clone();
        async move {
            let (method, headers) = (request.method(), request.headers());
            if let Some(refused) = method_not_allowed(method, &["GET", "HEAD", "OPTIONS"]) {
                return refused;
            }
            if let Some(preflight) = cors::READ.preflight(method, headers) {
                return preflight;
            }
            let cache = [("cache-control", "public, max-age=3600")];
            cors::allow_origin(headers, json(StatusCode::OK, document, &cache))
        }
    })
}
