//! The authorization endpoint (RFC 6749 section 4.1.1): the MCP SDK's
//! `AuthorizationHandler`, with the RFC 9207 `iss` and the unknown-client
//! answers of Python `FastMCP`'s enhanced handler when they are enabled.

use std::sync::Arc;

use axum::{
    body::Body,
    http::{HeaderMap, HeaderValue, Method, Request, StatusCode, header},
    response::{IntoResponse, Response},
    routing::{MethodRouter, any},
};

use super::{
    form::{Form, Value},
    internal_error, json, method_not_allowed, read_body, unknown_client,
    validation::{Errors, literal_message},
};
use crate::{
    AuthorizationParams, AuthorizeError, AuthorizeErrorCode, ClientInfo, ProviderError,
    provider::OAuthProvider, redirect, server::Shared,
};

/// The route of the authorization endpoint.
pub(crate) fn authorize<P: OAuthProvider>(shared: Arc<Shared<P>>) -> MethodRouter {
    any(move |request: Request<Body>| {
        let shared = shared.clone();
        async move {
            if let Some(refused) = method_not_allowed(request.method(), &["GET", "HEAD", "POST"]) {
                return refused;
            }
            handle(&shared, request).await
        }
    })
}

/// How an authorization request ends.
enum Outcome {
    /// Back to the client, or on to the provider's login page.
    Redirect(String),
    /// An error shown to the person, because there is no client to send
    /// it to.
    Error {
        error: AuthorizeErrorCode,
        description: Option<String>,
        state: Option<String>,
    },
    /// A response that is not an OAuth answer, such as a provider failure.
    Other(Response),
}

async fn handle<P: OAuthProvider>(shared: &Shared<P>, request: Request<Body>) -> Response {
    let headers = request.headers().clone();
    let is_get = request.method() == Method::GET;
    let query = request.uri().query().unwrap_or_default().to_owned();
    // Starlette reads the query of a GET and the body of anything else,
    // so a HEAD has no parameters.
    let form = if is_get {
        Ok(Form::urlencoded(query.as_bytes()))
    } else {
        match read_body(request).await {
            Ok((headers, body)) => Form::body(&headers, &body),
            Err(response) => return response,
        }
    };
    let outcome = match &form {
        Ok(form) => Attempt::new(shared, form).run().await,
        // The SDK's catch-all answers a body it cannot read.
        Err(_) => Outcome::Error {
            error: AuthorizeErrorCode::ServerError,
            description: Some("An unexpected error occurred".to_owned()),
            state: None,
        },
    };
    let config = &shared.config;
    match outcome {
        Outcome::Redirect(location) if config.issuer_in_redirects && answers_client(&location) => {
            let location = redirect::build_client_redirect(&location, &[], &config.issuer);
            redirect_to(&location.unwrap_or_default())
        }
        Outcome::Redirect(location) => redirect_to(&location),
        Outcome::Error {
            error,
            description,
            state,
        } => {
            let unknown = config.unknown_client_help
                && error == AuthorizeErrorCode::InvalidRequest
                && description
                    .as_deref()
                    .is_some_and(|d| d.to_lowercase().contains("not found"));
            let client_id = form.as_ref().ok().and_then(|f| f.text("client_id"));
            match client_id.filter(|id| unknown && !id.is_empty()) {
                Some(client_id) => {
                    let accept = text_header(&headers, header::ACCEPT);
                    unknown_client::response(
                        &config.endpoint_base,
                        client_id,
                        state.as_deref(),
                        &accept,
                    )
                }
                None => error_json(error, description.as_deref(), state.as_deref()),
            }
        }
        Outcome::Other(response) => response,
    }
}

fn text_header(headers: &HeaderMap, name: header::HeaderName) -> String {
    let value = headers.get(name).map_or(&[][..], HeaderValue::as_bytes);
    String::from_utf8_lossy(value).into_owned()
}

/// Whether a redirect carries an authorization response, a `code` or an
/// `error`, which RFC 9207 says must carry `iss` too.  Blank values do not
/// count, as Python's `parse_qs` drops them.
fn answers_client(location: &str) -> bool {
    let before_fragment = location.split('#').next().unwrap_or_default();
    let query = before_fragment
        .split_once('?')
        .map_or("", |(_, query)| query);
    url::form_urlencoded::parse(query.as_bytes())
        .any(|(key, value)| (key == "code" || key == "error") && !value.is_empty())
}

fn redirect_to(location: &str) -> Response {
    match HeaderValue::from_str(location) {
        Ok(location) => (
            StatusCode::FOUND,
            [
                (header::LOCATION, location),
                (header::CACHE_CONTROL, HeaderValue::from_static("no-store")),
            ],
        )
            .into_response(),
        Err(error) => internal_error(&error),
    }
}

fn error_json(
    error: AuthorizeErrorCode,
    description: Option<&str>,
    state: Option<&str>,
) -> Response {
    let body = super::error_body_with_state(error.as_str(), description, state);
    json(
        StatusCode::BAD_REQUEST,
        body,
        &[("cache-control", "no-store")],
    )
}

/// The redirect URI an error answer may use for `client`: the one the
/// form names, normalized, when the client registered it, or the client's
/// only URI when the form names none.
fn requested_redirect(form: &Form, client: &ClientInfo) -> Option<String> {
    let raw = if form.contains("redirect_uri") {
        form.text("redirect_uri")
            .map(redirect::normalize_url)
            .and_then(Result::ok)
            .map(Some)
    } else {
        Some(None)
    };
    raw.and_then(|raw| client.validate_redirect_uri(raw.as_deref()).ok())
}

/// A validated authorization request, the SDK's `AuthorizationRequest`.
struct AuthorizationRequest {
    client_id: String,
    redirect_uri: Option<String>,
    code_challenge: String,
    state: Option<String>,
    scope: Option<String>,
    resource: Option<String>,
}

/// One request through the SDK's handler, with what it has learned so far,
/// which its error answers use.
struct Attempt<'a, P> {
    shared: &'a Shared<P>,
    form: &'a Form,
    client: Option<ClientInfo>,
    redirect_uri: Option<String>,
    /// Whether the client checked the requested redirect URI already, so
    /// an error answer reuses the verdict: matching a URI against a
    /// document's patterns is the costly part of a request.
    redirect_checked: bool,
    state: Option<String>,
}

impl<'a, P: OAuthProvider> Attempt<'a, P> {
    fn new(shared: &'a Shared<P>, form: &'a Form) -> Self {
        Self {
            shared,
            form,
            client: None,
            redirect_uri: None,
            redirect_checked: false,
            state: form.text("state").map(str::to_owned),
        }
    }

    async fn run(mut self) -> Outcome {
        let request = match self.parse() {
            Ok(request) => request,
            Err((error, description)) => return self.error(error, Some(description), true).await,
        };
        self.state.clone_from(&request.state);
        let client = match self.shared.client(&request.client_id).await {
            Ok(Some(client)) => self.client.insert(client).clone(),
            Ok(None) => {
                let description = format!("Client ID '{}' not found", request.client_id);
                return self
                    .error(AuthorizeErrorCode::InvalidRequest, Some(description), false)
                    .await;
            }
            Err(failure) => return Outcome::Other(internal_error(&failure)),
        };
        self.redirect_checked = true;
        let redirect_uri = match client.validate_redirect_uri(request.redirect_uri.as_deref()) {
            Ok(uri) => self.redirect_uri.insert(uri).clone(),
            Err(message) => {
                return self
                    .error(AuthorizeErrorCode::InvalidRequest, Some(message), true)
                    .await;
            }
        };
        let scopes = match client.validate_scope(request.scope.as_deref()) {
            Ok(scopes) => scopes,
            Err(message) => {
                return self
                    .error(AuthorizeErrorCode::InvalidScope, Some(message), true)
                    .await;
            }
        };
        // RFC 8707: the code, and the tokens it buys, are for this
        // server's MCP endpoint, which a request that names no resource
        // gets too.  Python passes on whatever the request names.
        let Some(resource) = self.shared.config.resource_for(request.resource.as_deref()) else {
            let description = "The requested resource is not this server's MCP endpoint";
            return self
                .error(
                    AuthorizeErrorCode::InvalidTarget,
                    Some(description.to_owned()),
                    true,
                )
                .await;
        };
        let params = AuthorizationParams {
            state: self.state.clone(),
            scopes,
            code_challenge: request.code_challenge,
            redirect_uri,
            redirect_uri_provided_explicitly: request.redirect_uri.is_some(),
            resource: Some(resource),
        };
        match self.shared.provider.authorize(&client, params).await {
            Ok(location) => Outcome::Redirect(location),
            Err(ProviderError::Authorize(AuthorizeError {
                error,
                error_description,
                ..
            })) => self.error(error, error_description, true).await,
            Err(failure) => {
                tracing::error!(error = %failure, "the OAuth provider failed to authorize");
                let description = Some("An unexpected error occurred".to_owned());
                self.error(AuthorizeErrorCode::ServerError, description, true)
                    .await
            }
        }
    }

    /// The request, or the error code and pydantic's description of what
    /// is wrong with it: `unsupported_response_type` for a response type
    /// other than `code`, and `invalid_request` for anything else.
    fn parse(&self) -> Result<AuthorizationRequest, (AuthorizeErrorCode, String)> {
        let form = self.form;
        let mut errors = Errors::default();
        let client_id = errors.required(form, "client_id");
        let redirect_uri = errors.url(form, "redirect_uri");
        let wrong_response_type = match form.get("response_type") {
            None => {
                errors.add("response_type", super::validation::REQUIRED);
                false
            }
            Some(Value::Text(text)) if text == "code" => false,
            Some(_) => {
                errors.add("response_type", &literal_message(&["code"]));
                true
            }
        };
        let code_challenge = errors.required(form, "code_challenge");
        errors.literal(form, "code_challenge_method", &["S256"]);
        let state = errors.optional(form, "state");
        let scope = errors.optional(form, "scope");
        let resource = errors.optional(form, "resource");
        let request = (|| {
            Some(AuthorizationRequest {
                client_id: client_id?,
                redirect_uri,
                code_challenge: code_challenge?,
                state,
                scope,
                resource,
            })
        })();
        match (errors.describe(), request) {
            (None, Some(request)) => Ok(request),
            (description, _) => {
                let error = if wrong_response_type {
                    AuthorizeErrorCode::UnsupportedResponseType
                } else {
                    AuthorizeErrorCode::InvalidRequest
                };
                Err((error, description.unwrap_or_default()))
            }
        }
    }

    /// The SDK's `error_response`: a redirect back to the client when the
    /// request names a known client and a redirect URI it registered, and
    /// otherwise an error for the person.  It makes a last attempt to find
    /// the client and the redirect URI from the raw parameters, since the
    /// error may come before either was validated.
    async fn error(
        &mut self,
        error: AuthorizeErrorCode,
        description: Option<String>,
        load_client: bool,
    ) -> Outcome {
        let outcome = self.try_error(error, description, load_client).await;
        outcome.unwrap_or_else(|failed| failed)
    }

    /// [`error`](Self::error), or the 500 when the provider fails to look
    /// the client up.
    async fn try_error(
        &mut self,
        error: AuthorizeErrorCode,
        description: Option<String>,
        load_client: bool,
    ) -> Result<Outcome, Outcome> {
        let form = self.form;
        let client_id = form.text("client_id").filter(|id| !id.is_empty());
        if let (None, true, Some(client_id)) = (&self.client, load_client, client_id) {
            let loaded = self.shared.client(client_id).await;
            self.client = loaded.map_err(|failure| Outcome::Other(internal_error(&failure)))?;
        }
        if let (None, Some(client), false) =
            (&self.redirect_uri, &self.client, self.redirect_checked)
        {
            self.redirect_uri = requested_redirect(form, client);
        }
        if self.state.is_none() {
            self.state = form.text("state").map(str::to_owned);
        }
        let redirects = !self.shared.config.unchecked_redirects;
        Ok(match (&self.redirect_uri, &self.client) {
            (Some(uri), Some(_)) if redirects => {
                let params = [
                    ("error", Some(error.as_str())),
                    ("error_description", description.as_deref()),
                    ("state", self.state.as_deref()),
                ];
                Outcome::Redirect(redirect::construct_redirect_uri(uri, &params))
            }
            _ => Outcome::Error {
                error,
                description,
                state: self.state.clone(),
            },
        })
    }
}
