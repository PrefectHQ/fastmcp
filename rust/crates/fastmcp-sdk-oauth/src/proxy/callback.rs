//! The authorization flow through the upstream provider: the transaction
//! an authorization starts, the upstream authorization URL, and the
//! callback the provider redirects back to, Python `FastMCP`'s
//! `_handle_idp_callback`.

use std::sync::Arc;

use axum::{
    http::{HeaderMap, HeaderValue, StatusCode, Uri, header},
    response::{IntoResponse, Response},
    routing::get,
};
use base64::Engine as _;
use fastmcp::{auth::AuthRoute, store::Ttl};
use percent_encoding::{AsciiSet, NON_ALPHANUMERIC};
use sha2::{Digest as _, Sha256};

use super::{
    CODE_EXPIRY, Core, TRANSACTION_EXPIRY,
    backend::ProxyBackend,
    consent::{unbound, with_cookies},
    failed,
    hooks::{AuthorizeUrlBuilder, guard},
    records::{ClientCode, ProxyTransaction},
    token_urlsafe, unix_seconds,
};
use crate::{
    AuthorizationParams, AuthorizationServer, AuthorizeError, AuthorizeErrorCode, ClientInfo,
    ProviderError,
};

/// The longest client `state` an authorization request may carry, in
/// bytes.
pub(crate) const MAX_STATE: usize = 4096;

impl Core {
    /// Starts a transaction for a checked authorization request, and
    /// returns where to send the person: the consent page when the proxy
    /// shows one, and otherwise the upstream authorization URL.
    pub(super) async fn start_transaction(
        &self,
        client: &ClientInfo,
        params: AuthorizationParams,
    ) -> Result<String, ProviderError> {
        // A request without a scope is authorized for the proxy's required
        // scopes, decided once here for every later step.
        // The transaction keeps the client's state for 15 minutes for anyone
        // who asks, so its size is capped; RFC 6749 sets no limit.
        if params
            .state
            .as_ref()
            .is_some_and(|state| state.len() > MAX_STATE)
        {
            let description = format!("state is longer than {MAX_STATE} bytes");
            return Err(
                AuthorizeError::new(AuthorizeErrorCode::InvalidRequest, description).into(),
            );
        }
        let requested = params.scopes.filter(|scopes| !scopes.is_empty());
        let scopes = requested.unwrap_or_else(|| self.required_scopes.clone());
        let transaction = ProxyTransaction {
            txn_id: token_urlsafe::<32>(),
            client_id: client.client_id.clone(),
            client_redirect_uri: params.redirect_uri,
            client_state: params.state.unwrap_or_default(),
            code_challenge: Some(params.code_challenge),
            code_challenge_method: "S256".to_owned(),
            scopes,
            created_at: self.py_now(),
            resource: params.resource,
            proxy_code_verifier: self.settings.forward_pkce.then(token_urlsafe::<36>),
            csrf_token: None,
            csrf_expires_at: None,
            consent_token: None,
        };
        self.records
            .transactions
            .put(
                &transaction.txn_id,
                &transaction,
                Ttl::After(TRANSACTION_EXPIRY),
            )
            .await
            .map_err(failed)?;
        if self.consent.mode.shows_page() {
            let query = urlencode(&[("txn_id".to_owned(), transaction.txn_id.clone())]);
            return Ok(format!("{}?{query}", self.consent.url));
        }
        self.upstream_authorize_url(&transaction).map_err(failed)
    }

    /// The upstream authorization URL for `transaction`, which the
    /// `build_upstream_authorize_url` hook builds.
    pub(super) fn upstream_authorize_url(
        &self,
        transaction: &ProxyTransaction,
    ) -> Result<String, super::HookPanicked> {
        let builder = AuthorizeUrlBuilder { core: self };
        let build = || {
            self.hooks
                .build_upstream_authorize_url(transaction, &builder)
        };
        guard("build_upstream_authorize_url", build)
    }

    /// Python `FastMCP`'s `_build_upstream_authorize_url`: the parameters in
    /// Python's order, with the extra parameters last, replacing any of the
    /// same name in place.
    pub(super) fn default_authorize_url(&self, transaction: &ProxyTransaction) -> String {
        let settings = &self.settings;
        let mut params: Vec<(String, String)> = vec![
            ("response_type".into(), "code".into()),
            ("client_id".into(), self.upstream.client_id.clone()),
            ("redirect_uri".into(), self.callback_url.clone()),
            ("state".into(), transaction.txn_id.clone()),
        ];
        let scopes = if transaction.scopes.is_empty() {
            &self.required_scopes
        } else {
            &transaction.scopes
        };
        if !scopes.is_empty() {
            params.push(("scope".into(), scopes.join(" ")));
        }
        if let Some(verifier) = transaction
            .proxy_code_verifier
            .as_deref()
            .filter(|v| !v.is_empty())
        {
            params.push(("code_challenge".into(), s256(verifier)));
            params.push(("code_challenge_method".into(), "S256".into()));
        }
        if let Some(resource) = transaction.resource.as_deref().filter(|r| !r.is_empty())
            && settings.forward_resource
        {
            params.push(("resource".into(), resource.to_owned()));
        }
        for (name, value) in &settings.extra_authorize_params {
            super::set_param(&mut params, name.clone(), value.clone());
        }
        let endpoint = &settings.authorization_endpoint;
        let separator = if endpoint.contains('?') { '&' } else { '?' };
        format!("{endpoint}{separator}{}", urlencode(&params))
    }

    /// Redeems the upstream provider's code at its token endpoint, with the
    /// proxy's PKCE verifier.
    async fn exchange_upstream_code(
        &self,
        transaction: &ProxyTransaction,
        code: &str,
    ) -> Result<crate::upstream::JsonObject, crate::upstream::UpstreamError> {
        let mut params = vec![
            ("code".to_owned(), code.to_owned()),
            ("redirect_uri".to_owned(), self.callback_url.clone()),
        ];
        if let Some(verifier) = &transaction.proxy_code_verifier {
            params.push(("code_verifier".into(), verifier.clone()));
        }
        let scopes = guard("prepare_scopes_for_token_exchange", || {
            self.hooks
                .prepare_scopes_for_token_exchange(&transaction.scopes)
        })?;
        if !scopes.is_empty() {
            params.push(("scope".into(), scopes.join(" ")));
        }
        for (name, value) in &self.settings.extra_token_params {
            super::set_param(&mut params, name.clone(), value.clone());
        }
        self.upstream
            .fetch_token(&self.settings.token_endpoint, params)
            .await
    }
}

/// The characters Python's `urlencode` escapes: all but letters, digits,
/// and `_.-~`.
const QUERY: &AsciiSet = &NON_ALPHANUMERIC
    .remove(b'_')
    .remove(b'.')
    .remove(b'-')
    .remove(b'~');

/// `params` as Python's `urlencode` writes them, with a space as `+`.
fn urlencode(params: &[(String, String)]) -> String {
    let encode = |text: &str| {
        text.split(' ')
            .map(|part| percent_encoding::utf8_percent_encode(part, QUERY).to_string())
            .collect::<Vec<_>>()
            .join("+")
    };
    params
        .iter()
        .map(|(name, value)| format!("{}={}", encode(name), encode(value)))
        .collect::<Vec<_>>()
        .join("&")
}

/// The PKCE S256 challenge of `verifier`.
fn s256(verifier: &str) -> String {
    base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(Sha256::digest(verifier))
}

/// The callback route, at the proxy's redirect path.
pub(super) fn route(core: Arc<Core>, server: AuthorizationServer<ProxyBackend>) -> AuthRoute {
    let path = core.redirect_path.clone();
    let handler = get(move |headers: HeaderMap, uri: Uri| {
        let core = core.clone();
        let server = server.clone();
        async move {
            Callback {
                core: &core,
                server: &server,
            }
            .handle(&headers, &uri)
            .await
        }
    });
    AuthRoute::new(path, handler)
}

/// The message for a `state` that names no transaction.
const EXPIRED_TRANSACTION: &str =
    "Invalid or expired authorization transaction. Please try authenticating again.";

/// One request to the callback, or a denial on the consent page, which
/// ends a transaction the same way.
pub(super) struct Callback<'a> {
    pub(super) core: &'a Core,
    pub(super) server: &'a AuthorizationServer<ProxyBackend>,
}

impl Callback<'_> {
    /// Exchanges the provider's code for its tokens, keeps them under a code
    /// of the proxy's bound to the client's PKCE challenge, and sends the
    /// user back to the client with that code and the client's state.
    async fn handle(&self, headers: &HeaderMap, uri: &Uri) -> Response {
        let query = Query::parse(uri);
        let idp_code = query.get("code");
        let txn_id = query.get("state");
        let idp_error = query.get("error");
        if idp_code.is_none() && idp_error.is_none() {
            return error_page(
                StatusCode::BAD_REQUEST,
                "Missing authorization code or transaction ID from the identity provider.",
            );
        }
        let transaction = match txn_id {
            Some(txn_id) => match self.core.records.transactions.get(txn_id).await {
                Ok(transaction) => transaction,
                Err(error) => return failure(&error),
            },
            None => None,
        };
        // With a consent page, only the browser that approved may finish
        // the flow, with a code or with an error, so a link to the callback
        // cannot send someone else's browser to the client.
        let consent = &self.core.consent;
        let shows_page = consent.mode.shows_page();
        if let Some(transaction) = &transaction
            && shows_page
            && !consent.binds(headers, transaction)
        {
            return unbound();
        }
        let binding = transaction
            .as_ref()
            .filter(|_| shows_page)
            .map(|t| consent.expire_cookie(&consent.binding_cookie(&t.txn_id)));
        let transaction = match (idp_error, transaction) {
            (Some(error), Some(transaction)) => {
                let description = query.get("error_description");
                let forwarded = self.forward_upstream_error(&transaction, error, description);
                return with_cookies(forwarded.await, binding.into_iter().collect());
            }
            (Some(_), None) => {
                let description = query.get("error_description").unwrap_or("Unknown error");
                return error_page(
                    StatusCode::BAD_REQUEST,
                    &format!("Authentication failed: {description}"),
                );
            }
            (None, None) => return error_page(StatusCode::BAD_REQUEST, EXPIRED_TRANSACTION),
            (None, Some(transaction)) => transaction,
        };
        if let Err(response) = self.client_may_redirect(&transaction).await {
            return response;
        }
        let code = idp_code.unwrap_or_default();
        let idp_tokens = match self.core.exchange_upstream_code(&transaction, code).await {
            Ok(tokens) => tokens,
            Err(error) => {
                tracing::error!(%error, "IdP token exchange failed");
                return error_page(
                    StatusCode::INTERNAL_SERVER_ERROR,
                    "Token exchange with identity provider failed.",
                );
            }
        };
        match self.issue_code(&transaction, idp_tokens).await {
            Ok(None) => error_page(StatusCode::BAD_REQUEST, EXPIRED_TRANSACTION),
            Ok(Some(code)) => {
                let params = [
                    ("code", code.as_str()),
                    ("state", transaction.client_state.as_str()),
                ];
                let location = self
                    .server
                    .issuer_redirect(&transaction.client_redirect_uri, &params);
                with_cookies(redirect(&location), binding.into_iter().collect())
            }
            Err(error) => failure(&error),
        }
    }

    /// Ends the transaction and keeps the upstream tokens under a new code
    /// of the proxy's.  `None` when another callback ended the transaction
    /// first, so only one callback issues a code.
    async fn issue_code(
        &self,
        transaction: &ProxyTransaction,
        idp_tokens: crate::upstream::JsonObject,
    ) -> Result<Option<String>, fastmcp::store::StoreError> {
        let proxy = self.core;
        if !proxy
            .records
            .transactions
            .delete(&transaction.txn_id)
            .await?
        {
            return Ok(None);
        }
        let code = token_urlsafe::<32>();
        let now = proxy.now();
        #[expect(
            clippy::cast_precision_loss,
            reason = "a time in seconds is far below 2^52"
        )]
        let expires_at = (unix_seconds(now) + 300) as f64;
        let record = ClientCode {
            resource: self.server.resource().unwrap_or_default().to_owned(),
            issuer: proxy.server_issuer().to_owned(),
            code: code.clone(),
            client_id: transaction.client_id.clone(),
            redirect_uri: transaction.client_redirect_uri.clone(),
            code_challenge: transaction.code_challenge.clone(),
            code_challenge_method: transaction.code_challenge_method.clone(),
            scopes: transaction.scopes.clone(),
            idp_tokens,
            expires_at,
            created_at: super::py_time(now),
        };
        let records = &proxy.records;
        records
            .codes
            .put(&code, &record, Ttl::After(CODE_EXPIRY))
            .await?;
        Ok(Some(code))
    }

    /// Whether the transaction's client may still use its redirect URI, as
    /// the client's redirect rule decides now; otherwise the answer to the
    /// callback.  Python checks only the proxy's patterns here.
    async fn client_may_redirect(&self, transaction: &ProxyTransaction) -> Result<(), Response> {
        let client = match self.server.client(&transaction.client_id).await {
            Ok(client) => client,
            Err(error) => return Err(failure(&error)),
        };
        let allowed = client.is_some_and(|client| {
            client
                .validate_redirect_uri(Some(&transaction.client_redirect_uri))
                .is_ok()
        });
        if allowed {
            Ok(())
        } else {
            Err(invalid_redirect())
        }
    }

    /// Sends an error from the upstream provider on to the client's
    /// redirect URI, as RFC 6749 section 4.1.2.1 says, when the client may
    /// still use it.  The error ends the transaction, so its `state` cannot
    /// send a browser there again; Python keeps it.
    pub(super) async fn forward_upstream_error(
        &self,
        transaction: &ProxyTransaction,
        error: &str,
        description: Option<&str>,
    ) -> Response {
        match self
            .core
            .records
            .transactions
            .delete(&transaction.txn_id)
            .await
        {
            Ok(true) => {}
            Ok(false) => return error_page(StatusCode::BAD_REQUEST, EXPIRED_TRANSACTION),
            Err(error) => return failure(&error),
        }
        if let Err(response) = self.client_may_redirect(transaction).await {
            return response;
        }
        let mut params = vec![
            ("error", error),
            ("state", transaction.client_state.as_str()),
        ];
        params.extend(
            description
                .filter(|d| !d.is_empty())
                .map(|d| ("error_description", d)),
        );
        redirect(
            &self
                .server
                .issuer_redirect(&transaction.client_redirect_uri, &params),
        )
    }
}

/// A request's query, as Starlette's `query_params` reads it: the last
/// value of a name wins, and an empty value counts as none.
struct Query(Vec<(String, String)>);

impl Query {
    fn parse(uri: &Uri) -> Self {
        let query = uri.query().unwrap_or_default();
        Self(
            url::form_urlencoded::parse(query.as_bytes())
                .into_owned()
                .collect(),
        )
    }

    fn get(&self, name: &str) -> Option<&str> {
        let value = self.0.iter().rev().find(|(n, _)| n == name);
        value.map(|(_, v)| v.as_str()).filter(|v| !v.is_empty())
    }
}

/// The answer to a failure in the callback, which is logged and not shown.
fn failure(error: &dyn std::fmt::Display) -> Response {
    tracing::error!(%error, "Error in IdP callback handler");
    error_page(
        StatusCode::INTERNAL_SERVER_ERROR,
        "Internal server error during OAuth callback processing. Please try again.",
    )
}

/// A 302 to `location`.
pub(super) fn redirect(location: &str) -> Response {
    found(location).unwrap_or_else(|page| page)
}

/// A 302 to `location`, or the error page for a location a header cannot
/// hold.  The client redirect is built percent-encoded, so it always can.
fn found(location: &str) -> Result<Response, Response> {
    let location = HeaderValue::from_str(location).map_err(|_| invalid_redirect())?;
    let headers = [
        (header::LOCATION, location),
        (header::CACHE_CONTROL, HeaderValue::from_static("no-store")),
    ];
    Ok((StatusCode::FOUND, headers).into_response())
}

/// The answer when the client may not be sent to its redirect URI.
fn invalid_redirect() -> Response {
    error_page(StatusCode::BAD_REQUEST, "Invalid redirect URI")
}

/// An HTML page that shows an error to the person in the browser.  The
/// message, which may hold text from the request, is escaped.
pub(crate) fn error_page(status: StatusCode, message: &str) -> Response {
    let message = escape(message);
    let body = format!(
        "<!DOCTYPE html>\n<html lang=\"en\">\n<head>\n<meta charset=\"UTF-8\">\n<meta name=\"viewport\" content=\"width=device-width, initial-scale=1.0\">\n<title>OAuth Error</title>\n</head>\n<body>\n<h1>OAuth Error</h1>\n<p>{message}</p>\n</body>\n</html>\n"
    );
    let headers = [
        (header::CONTENT_TYPE, "text/html; charset=utf-8"),
        (header::CACHE_CONTROL, "no-store"),
        (header::X_FRAME_OPTIONS, "DENY"),
    ];
    (status, headers, body).into_response()
}

/// `text` with the characters HTML gives meaning to escaped.
pub(super) fn escape(text: &str) -> String {
    text.chars()
        .fold(String::with_capacity(text.len()), |mut out, c| {
            match c {
                '&' => out.push_str("&amp;"),
                '<' => out.push_str("&lt;"),
                '>' => out.push_str("&gt;"),
                '"' => out.push_str("&#34;"),
                '\'' => out.push_str("&#39;"),
                c => out.push(c),
            }
            out
        })
}

#[cfg(test)]
mod tests {
    use axum::http::StatusCode;
    use rstest::rstest;

    use super::{escape, found, urlencode};

    #[test]
    fn a_location_that_is_not_a_header_value_is_refused() {
        let refused = found("http://localhost/\n").unwrap_err();
        assert_eq!(refused.status(), StatusCode::BAD_REQUEST);
    }

    #[test]
    fn urlencode_escapes_as_python_does() {
        let params = [("a b".to_owned(), "http://x/~y*z".to_owned())];
        assert_eq!(urlencode(&params), "a+b=http%3A%2F%2Fx%2F~y%2Az");
    }

    #[rstest]
    #[case(
        "<script>alert('x' & \"y\")</script>",
        "&lt;script&gt;alert(&#39;x&#39; &amp; &#34;y&#34;)&lt;/script&gt;"
    )]
    fn an_error_message_is_escaped(#[case] text: &str, #[case] expected: &str) {
        assert_eq!(escape(text), expected);
    }
}
