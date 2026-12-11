//! The token endpoint (RFC 6749 section 3.2): the MCP SDK's `TokenHandler`
//! with Python `FastMCP`'s changes, which answer a failed client
//! authentication with `invalid_client` and an invalid grant with 401, as
//! the MCP spec requires for an invalid or expired token.

use std::sync::Arc;

use axum::{
    body::Body,
    http::{Request, StatusCode},
    response::Response,
    routing::{MethodRouter, any},
};
use base64::Engine as _;
use sha2::{Digest as _, Sha256};
use subtle::ConstantTimeEq as _;

use super::{
    NO_STORE, cors,
    form::{Form, Value},
    internal_error, json, method_not_allowed, read_body,
    validation::{Errors, python_list},
};
use crate::{
    ClientInfo, IdentityAssertionParams, ProviderError, TokenError, TokenErrorCode, TokenResponse,
    client_auth::{AuthFailure, authenticate},
    provider::{JWT_BEARER_GRANT_TYPE, OAuthProvider},
    server::Shared,
};

const GRANT_TYPES: [&str; 3] = ["authorization_code", "refresh_token", JWT_BEARER_GRANT_TYPE];

/// The route of the token endpoint.
pub(crate) fn token<P: OAuthProvider>(shared: Arc<Shared<P>>) -> MethodRouter {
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

fn error(status: StatusCode, code: TokenErrorCode, description: Option<&str>) -> Response {
    json(
        status,
        super::error_body(code.as_str(), description),
        &NO_STORE,
    )
}

/// The response to an error: 401 for `invalid_client` and
/// `invalid_grant`, 400 for the rest.
fn refuse(code: TokenErrorCode, description: impl AsRef<str>) -> Response {
    let status = match code {
        TokenErrorCode::InvalidClient | TokenErrorCode::InvalidGrant => StatusCode::UNAUTHORIZED,
        _ => StatusCode::BAD_REQUEST,
    };
    error(status, code, Some(description.as_ref()))
}

/// The response to what the provider returned.
fn answer(result: Result<TokenResponse, ProviderError>) -> Response {
    match result {
        Ok(tokens) => {
            // A token response is strings and integers, which always
            // serialize.
            let body = serde_json::to_string(&tokens).unwrap_or_default();
            json(StatusCode::OK, body, &NO_STORE)
        }
        Err(ProviderError::Token(TokenError {
            error: code,
            error_description,
            ..
        })) => {
            let status = match code {
                TokenErrorCode::InvalidGrant => StatusCode::UNAUTHORIZED,
                _ => StatusCode::BAD_REQUEST,
            };
            error(status, code, error_description.as_deref())
        }
        Err(other) => internal_error(&other),
    }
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
            return refuse(TokenErrorCode::InvalidClient, message);
        }
        Err(AuthFailure::Failed(failure)) => return internal_error(&failure),
    };
    let request = match TokenRequest::parse(&form) {
        Ok(request) => request,
        Err(description) => return refuse(TokenErrorCode::InvalidRequest, description),
    };
    let grant_type = request.grant_type();
    if !client.grant_types.iter().any(|g| g == grant_type) {
        let supported = python_list(&client.grant_types);
        let message = format!("Unsupported grant type (supported grant types are {supported})");
        return refuse(TokenErrorCode::UnsupportedGrantType, message);
    }
    match request {
        TokenRequest::Code(request) => code_grant(shared, &client, request).await,
        TokenRequest::Refresh(request) => refresh_grant(shared, &client, request).await,
        TokenRequest::Assertion(params) => assertion_grant(shared, &client, params).await,
    }
}

/// A token request, as the SDK's `TokenRequest` union validates it.
enum TokenRequest {
    Code(CodeRequest),
    Refresh(RefreshRequest),
    Assertion(IdentityAssertionParams),
}

struct CodeRequest {
    client_id: String,
    code: String,
    redirect_uri: Option<String>,
    code_verifier: String,
}

struct RefreshRequest {
    client_id: String,
    refresh_token: String,
    scope: Option<String>,
}

impl TokenRequest {
    fn grant_type(&self) -> &'static str {
        match self {
            Self::Code(_) => "authorization_code",
            Self::Refresh(_) => "refresh_token",
            Self::Assertion(_) => JWT_BEARER_GRANT_TYPE,
        }
    }

    /// The request, or pydantic's description of what is wrong with it.
    fn parse(form: &Form) -> Result<Self, String> {
        let tag = match form.get("grant_type") {
            Some(Value::Text(tag)) => tag.clone(),
            _ => return Err(": Unable to extract tag using discriminator 'grant_type'".to_owned()),
        };
        if !GRANT_TYPES.contains(&tag.as_str()) {
            let expected: Vec<String> = GRANT_TYPES.iter().map(|t| format!("'{t}'")).collect();
            return Err(format!(
                ": Input tag '{tag}' found using 'grant_type' does not match any of the expected tags: {}",
                expected.join(", ")
            ));
        }
        let mut errors = Errors::tagged(&tag);
        // The fields in the order of each model, so the errors come out in
        // pydantic's order.
        let request = match tag.as_str() {
            "authorization_code" => {
                let code = errors.required(form, "code");
                let redirect_uri = errors.url(form, "redirect_uri");
                let client_id = errors.required(form, "client_id");
                errors.optional(form, "client_secret");
                let code_verifier = errors.required(form, "code_verifier");
                errors.optional(form, "resource");
                (|| {
                    Some(Self::Code(CodeRequest {
                        client_id: client_id?,
                        code: code?,
                        redirect_uri,
                        code_verifier: code_verifier?,
                    }))
                })()
            }
            "refresh_token" => {
                let refresh_token = errors.required(form, "refresh_token");
                let scope = errors.optional(form, "scope");
                let client_id = errors.required(form, "client_id");
                errors.optional(form, "client_secret");
                errors.optional(form, "resource");
                (|| {
                    Some(Self::Refresh(RefreshRequest {
                        client_id: client_id?,
                        refresh_token: refresh_token?,
                        scope,
                    }))
                })()
            }
            _ => {
                let assertion = errors.required(form, "assertion");
                let scope = errors.optional(form, "scope");
                errors.required(form, "client_id");
                errors.optional(form, "client_secret");
                let resource = errors.optional(form, "resource");
                assertion.map(|assertion| {
                    Self::Assertion(IdentityAssertionParams {
                        assertion,
                        scopes: split_scope(scope.as_deref()),
                        resource,
                    })
                })
            }
        };
        match (errors.describe(), request) {
            (None, Some(request)) => Ok(request),
            (description, _) => Err(description.unwrap_or_default()),
        }
    }
}

/// The scopes of a `scope` parameter, split on single spaces as the SDK
/// splits them, or `None` for an absent or empty one.
fn split_scope(scope: Option<&str>) -> Option<Vec<String>> {
    let scope = scope.filter(|s| !s.is_empty())?;
    Some(scope.split(' ').map(str::to_owned).collect())
}

/// The PKCE S256 challenge of `verifier` (RFC 7636 section 4.2).
fn s256(verifier: &str) -> String {
    let digest = Sha256::digest(verifier.as_bytes());
    base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(digest)
}

async fn code_grant<P: OAuthProvider>(
    shared: &Shared<P>,
    client: &ClientInfo,
    request: CodeRequest,
) -> Response {
    let code = match shared
        .provider
        .load_authorization_code(client, &request.code)
        .await
    {
        Ok(code) => code,
        Err(failure) => return internal_error(&failure),
    };
    // A code of another client is answered as if it did not exist.
    let Some(code) = code.filter(|code| code.client_id == request.client_id) else {
        return refuse(
            TokenErrorCode::InvalidGrant,
            "authorization code does not exist",
        );
    };
    if code.expires_at < now() {
        return refuse(
            TokenErrorCode::InvalidGrant,
            "authorization code has expired",
        );
    }
    // RFC 6749 section 10.6: a code goes only to the redirect URI it was
    // issued for, named again when the authorization request named it.
    let issued_for = code
        .redirect_uri_provided_explicitly
        .then_some(code.redirect_uri.as_str());
    if request.redirect_uri.as_deref() != issued_for {
        let message = "redirect_uri did not match the one used when creating auth code";
        return refuse(TokenErrorCode::InvalidRequest, message);
    }
    let challenge = s256(&request.code_verifier);
    if !bool::from(challenge.as_bytes().ct_eq(code.code_challenge.as_bytes())) {
        return refuse(TokenErrorCode::InvalidGrant, "incorrect code_verifier");
    }
    answer(
        shared
            .provider
            .exchange_authorization_code(client, code)
            .await,
    )
}

async fn refresh_grant<P: OAuthProvider>(
    shared: &Shared<P>,
    client: &ClientInfo,
    request: RefreshRequest,
) -> Response {
    let token = match shared
        .provider
        .load_refresh_token(client, &request.refresh_token)
        .await
    {
        Ok(token) => token,
        Err(failure) => return internal_error(&failure),
    };
    let Some(token) = token.filter(|token| token.client_id == request.client_id) else {
        return refuse(TokenErrorCode::InvalidGrant, "refresh token does not exist");
    };
    if token.expires_at.is_some_and(|at| at != 0 && passed(at)) {
        return refuse(TokenErrorCode::InvalidGrant, "refresh token has expired");
    }
    let scopes = split_scope(request.scope.as_deref()).unwrap_or_else(|| token.scopes.clone());
    if let Some(scope) = scopes.iter().find(|s| !token.scopes.contains(s)) {
        let message = format!("cannot request scope `{scope}` not provided by refresh token");
        return refuse(TokenErrorCode::InvalidScope, message);
    }
    answer(
        shared
            .provider
            .exchange_refresh_token(client, token, scopes)
            .await,
    )
}

async fn assertion_grant<P: OAuthProvider>(
    shared: &Shared<P>,
    client: &ClientInfo,
    params: IdentityAssertionParams,
) -> Response {
    if !shared.config.identity_assertion {
        let message = "The JWT bearer grant is not supported by this authorization server";
        return refuse(TokenErrorCode::UnsupportedGrantType, message);
    }
    // Without client authentication the ID-JAG is the only credential, so
    // only a confidential client may present one unless the server opts in
    // (draft-ietf-oauth-identity-assertion-authz-grant section 9.1).
    if client.is_public() && !shared.config.identity_assertion_public_clients {
        let message = "The JWT bearer grant requires a confidential client";
        return refuse(TokenErrorCode::UnauthorizedClient, message);
    }
    let mut params = params;
    let Some(resource) = shared.config.resource_for(params.resource.as_deref()) else {
        let message = "The requested resource is not this server's MCP endpoint";
        return refuse(TokenErrorCode::InvalidTarget, message);
    };
    params.resource = Some(resource);
    answer(
        shared
            .provider
            .exchange_identity_assertion(client, params)
            .await,
    )
}

fn now() -> f64 {
    let since = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH);
    since.map_or(0.0, |d| d.as_secs_f64())
}

/// Whether the time `at`, in seconds since the epoch, has passed.
#[expect(
    clippy::cast_precision_loss,
    reason = "a time in seconds is far below 2^52"
)]
fn passed(at: i64) -> bool {
    (at as f64) < now()
}
