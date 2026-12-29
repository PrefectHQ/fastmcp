//! The revocation endpoint (RFC 7009): the MCP SDK's `RevocationHandler`.

use std::sync::Arc;

use axum::{
    body::Body,
    http::{HeaderValue, Request, StatusCode},
    response::{IntoResponse, Response},
    routing::{MethodRouter, any},
};

use super::{
    NO_STORE, cors, form::Form, internal_error, json, method_not_allowed, read_body,
    validation::Errors,
};
use crate::{
    RevocableToken,
    client_auth::{AuthFailure, authenticate},
    provider::OAuthProvider,
    server::Shared,
};

/// The route of the revocation endpoint.
pub(crate) fn revoke<P: OAuthProvider>(shared: Arc<Shared<P>>) -> MethodRouter {
    any(move |request: Request<Body>| {
        let shared = shared.clone();
        async move {
            if let Some(refused) = method_not_allowed(request.method(), &["OPTIONS", "POST"]) {
                return refused;
            }
            let headers = request.headers().clone();
            if let Some(preflight) = cors::POST.preflight(request.method(), &headers) {
                return preflight;
            }
            cors::allow_origin(&headers, handle(&shared, request).await)
        }
    })
}

async fn handle<P: OAuthProvider>(shared: &Shared<P>, request: Request<Body>) -> Response {
    let (headers, body) = match read_body(request).await {
        Ok(read) => read,
        Err(response) => return response,
    };
    let mut form = match Form::body(&headers, &body) {
        Ok(form) => form,
        Err(response) => return response,
    };
    let client = match authenticate(shared, &mut form, &headers).await {
        Ok(client) => client,
        Err(AuthFailure::Refused(message)) => {
            let body = super::error_body("unauthorized_client", Some(&message));
            return json(StatusCode::UNAUTHORIZED, body, &[]);
        }
        Err(AuthFailure::Failed(failure)) => return internal_error(&failure),
    };
    // The SDK's `RevocationRequest`, except that `client_secret` may be
    // left out here.  The SDK requires the member even from a client with
    // no secret or one that sends it in a `Basic` header, so a client that
    // follows RFC 7009 cannot revoke its token.  `authenticate` has already
    // required the secret by the client's registered method: in the form
    // for `client_secret_post`, in the header for `client_secret_basic`.
    let mut errors = Errors::default();
    let token = errors.required(&form, "token");
    let hint = errors.literal(&form, "token_type_hint", &["access_token", "refresh_token"]);
    errors.required(&form, "client_id");
    errors.optional(&form, "client_secret");
    let (None, Some(token)) = (errors.describe(), token) else {
        let description = errors.describe().unwrap_or_default();
        let body = super::error_body("invalid_request", Some(&description));
        return json(StatusCode::BAD_REQUEST, body, &[]);
    };
    let provider = &shared.provider;
    let found = if hint.as_deref() == Some("refresh_token") {
        match provider.load_refresh_token(&client, &token).await {
            Ok(Some(found)) => Ok(Some(RevocableToken::Refresh(found))),
            Ok(None) => provider
                .load_access_token(&token)
                .await
                .map(|t| t.map(RevocableToken::Access)),
            Err(failure) => Err(failure),
        }
    } else {
        match provider.load_access_token(&token).await {
            Ok(Some(found)) => Ok(Some(RevocableToken::Access(found))),
            Ok(None) => provider
                .load_refresh_token(&client, &token)
                .await
                .map(|t| t.map(RevocableToken::Refresh)),
            Err(failure) => Err(failure),
        }
    };
    let found = match found {
        Ok(found) => found,
        Err(failure) => return internal_error(&failure),
    };
    // RFC 7009 section 2.2: a token that is unknown or another client's
    // gets the same answer as one that was revoked, so the endpoint does
    // not tell a client which tokens exist.
    let found = found.filter(|t| t.client_id() == client.client_id);
    if let Some(Err(failure)) = match found {
        Some(found) => Some(provider.revoke_token(found).await),
        None => None,
    } {
        return internal_error(&failure);
    }
    let mut response = StatusCode::OK.into_response();
    for (name, value) in NO_STORE {
        response
            .headers_mut()
            .insert(name, HeaderValue::from_static(value));
    }
    response
}
