//! The consent page of an [`OAuthProxy`](super::OAuthProxy): Python
//! `FastMCP`'s `ConsentMixin`.  The proxy sends each authorization here
//! first; the page names the client and the redirect URI its code will go
//! to, and only the browser that approves can finish the flow at the
//! callback.

use std::{collections::HashMap, fmt::Write as _, sync::Arc, time::Duration};

use axum::{
    body::Body,
    http::{HeaderMap, HeaderValue, Method, Request, StatusCode, header},
    response::Response,
    routing::any,
};
use base64::{Engine as _, engine::general_purpose::STANDARD};
use fastmcp::{auth::AuthRoute, store::Ttl};
use hmac::{Hmac, KeyInit, Mac as _};
use serde::{Deserialize, Serialize};
use serde_json::Value;
use sha2::Sha256;
use subtle::ConstantTimeEq as _;

use super::{
    Consent, Core, TRANSACTION_EXPIRY,
    backend::ProxyBackend,
    callback::{Callback, redirect},
    records::ProxyTransaction,
    token_urlsafe,
    ui::{consent_error, consent_page, secure_page},
};
use crate::{
    AuthorizationServer,
    handlers::{form::Form, method_not_allowed, read_body},
    provider::sha256_hex,
};

/// The path of the consent page, under the base URL.
pub(crate) const CONSENT_PATH: &str = "/consent";

/// How long a rendered page can be submitted, and how long an approval
/// binds the browser to the callback: a transaction's lifetime.
const STATE_EXPIRY: Duration = TRANSACTION_EXPIRY;
/// The most consent-state cookies a browser carries, one per render, so
/// that many pending flows cannot grow the Cookie header without bound.
const MAX_STATES: usize = 10;
/// The most remembered approvals, and denials, which keeps the Cookie
/// header under reverse proxies' limits.
const MAX_REMEMBERED: usize = 25;
/// How long a remembered decision lasts.
const REMEMBERED_EXPIRY: Duration = Duration::from_hours(365 * 24);

/// The consent cookies' base names, Python `FastMCP`'s.  Over HTTPS each
/// takes the `__Host-` prefix, which a browser accepts only from this host
/// with `Secure` and `Path=/`, so a sibling subdomain cannot plant one.
const BINDING_COOKIE: &str = "MCP_CONSENT_BINDING";
const STATE_COOKIE: &str = "MCP_CONSENT_STATE";
const APPROVED_COOKIE: &str = "MCP_APPROVED_CLIENTS";
const DENIED_COOKIE: &str = "MCP_DENIED_CLIENTS";

const EXPIRED: &str = "Invalid or expired transaction";
const BAD_TOKEN: &str = "Invalid or expired consent token";

/// What the consent page shows about the MCP server.  Python `FastMCP`
/// takes the server's name, icon, and website from the `FastMCP` server; a
/// proxy does not see the server, so they are set here.
///
/// ```
/// use fastmcp_oauth::ConsentPage;
///
/// let page = ConsentPage::new()
///     .server_name("Notes")
///     .server_icon_url("https://notes.example.com/icon.png")
///     .server_website_url("https://notes.example.com");
/// # drop(page);
/// ```
#[derive(Clone, Debug, Default)]
#[must_use]
pub struct ConsentPage {
    pub(crate) server_name: Option<String>,
    pub(crate) server_icon_url: Option<String>,
    pub(crate) server_website_url: Option<String>,
    pub(crate) csp: Option<String>,
}

impl ConsentPage {
    /// The page with Python's defaults: the server named `FastMCP`, no
    /// logo, and Python's Content-Security-Policy.
    pub fn new() -> Self {
        Self::default()
    }

    /// The name of the MCP server on the page.
    pub fn server_name(mut self, name: impl Into<String>) -> Self {
        self.server_name = Some(name.into());
        self
    }

    /// The logo the page shows, an `http` or `https` URL.  With none, the
    /// page shows no logo; Python shows `FastMCP`'s, from its website.
    pub fn server_icon_url(mut self, url: impl Into<String>) -> Self {
        self.server_icon_url = Some(url.into());
        self
    }

    /// A website, an `http` or `https` URL, that the server's name links
    /// to.
    pub fn server_website_url(mut self, url: impl Into<String>) -> Self {
        self.server_website_url = Some(url.into());
        self
    }

    /// Replaces the page's Content-Security-Policy, Python's
    /// `consent_csp_policy`.  An empty policy sends the page without one, as
    /// Python's `""` does; the page still refuses to be framed.
    pub fn csp(mut self, policy: impl Into<String>) -> Self {
        self.csp = Some(policy.into());
        self
    }
}

impl Consent {
    /// Whether the proxy asks the person before it sends them upstream.
    pub(crate) fn shows_page(self) -> bool {
        matches!(self, Self::Required | Self::Remember)
    }
}

/// One CSRF token issued for one render of the consent page, kept under
/// the token's SHA-256, so that two renders in flight at once cannot
/// overwrite each other's token, across replicas too.  Python `FastMCP`'s
/// `ConsentCSRFToken`.
#[derive(Debug, Serialize, Deserialize)]
pub(crate) struct ConsentCsrfToken {
    pub(crate) txn_id: String,
    pub(crate) expires_at: f64,
}

/// What a proxy's consent page needs to know, resolved from its options.
#[derive(Debug)]
pub(crate) struct ConsentSettings {
    pub(crate) mode: Consent,
    pub(crate) page: ConsentPage,
    /// The consent page's URL, under the base URL.
    pub(crate) url: String,
    /// Whether the proxy is served over HTTPS, so its cookies are `Secure`
    /// and take the `__Host-` prefix.
    pub(crate) https: bool,
    /// The key the cookies are signed with, Python's: the upstream client
    /// secret, or the signing key without one.
    pub(crate) cookie_key: Vec<u8>,
}

impl ConsentSettings {
    /// A consent cookie's name: `__Host-` over HTTPS, and `__` over plain
    /// HTTP, where a browser refuses `__Host-`.
    fn cookie_name(&self, base: &str) -> String {
        if self.https {
            format!("__Host-{base}")
        } else {
            format!("__{base}")
        }
    }

    /// The name of the cookie that binds `txn_id`'s approval to the
    /// browser, its own per transaction, so two approvals at once cannot
    /// overwrite each other's.
    pub(crate) fn binding_cookie(&self, txn_id: &str) -> String {
        self.cookie_name(&format!("{BINDING_COOKIE}_{}", &sha256_hex(txn_id)[..32]))
    }

    /// The name of the cookie that carries one CSRF token's state, named
    /// for the token's hash, since cookie names are logged more often than
    /// values.
    fn state_cookie(&self, csrf_token: &str) -> String {
        self.cookie_name(&format!("{STATE_COOKIE}_{}", &sha256_hex(csrf_token)[..32]))
    }

    /// `payload` signed with HMAC-SHA256, as `payload.base64(signature)`,
    /// Python `FastMCP`'s `_sign_cookie`.
    fn sign(&self, payload: &str) -> String {
        format!("{payload}.{}", STANDARD.encode(self.mac(payload)))
    }

    /// The payload of a signed cookie value whose signature verifies.
    fn verify<'a>(&self, value: &'a str) -> Option<&'a str> {
        let (payload, signature) = value.rsplit_once('.')?;
        let signature = STANDARD.decode(signature).ok()?;
        bool::from(signature.ct_eq(&self.mac(payload))).then_some(payload)
    }

    fn mac(&self, payload: &str) -> [u8; 32] {
        hmac_sha256(&self.cookie_key, payload.as_bytes())
    }

    /// A `Set-Cookie` header for a consent cookie: `HttpOnly`,
    /// `SameSite=Lax` so the browser sends it on the upstream provider's
    /// redirect back, `Path=/` as `__Host-` requires, and `Secure` over
    /// HTTPS.  A negative `max_age` expires the cookie.
    #[expect(
        clippy::expect_used,
        reason = "cookie names and values use header-safe alphabets"
    )]
    fn set_cookie(&self, name: &str, value: &str, max_age: i64) -> HeaderValue {
        let secure = if self.https { "; Secure" } else { "" };
        let cookie =
            format!("{name}={value}; Path=/; Max-Age={max_age}; HttpOnly; SameSite=Lax{secure}");
        // Names and values are base64, hex, and fixed text.
        HeaderValue::from_str(&cookie).expect("consent cookie is header-safe")
    }

    /// A `Set-Cookie` header that removes the consent cookie `name`.
    pub(crate) fn expire_cookie(&self, name: &str) -> HeaderValue {
        self.set_cookie(name, "", -1)
    }

    /// The consent-state cookies `headers` carry whose signatures verify,
    /// by name: the transaction and when the token was issued.
    fn states(&self, headers: &HeaderMap) -> HashMap<String, (String, f64)> {
        let prefix = self.cookie_name(&format!("{STATE_COOKIE}_"));
        cookies(headers)
            .into_iter()
            .filter(|(name, _)| name.starts_with(&prefix))
            .filter_map(|(name, value)| {
                let data = decode(self.verify(&value)?)?;
                let txn = data.get("txn")?.as_str()?.to_owned();
                let issued_at = data.get("iat")?.as_f64()?;
                Some((name, (txn, issued_at)))
            })
            .collect()
    }

    /// The signed list of strings in the cookie named for `base`, or none
    /// when it is missing or does not verify.
    fn list(&self, headers: &HeaderMap, base: &str) -> Vec<String> {
        let name = self.cookie_name(base);
        let value = cookies(headers).into_iter().find(|(n, _)| *n == name);
        let data = value.and_then(|(_, value)| decode(self.verify(&value)?));
        data.and_then(|data| serde_json::from_value(data).ok())
            .unwrap_or_default()
    }

    /// Whether `headers` carry the binding cookie for `transaction`, with
    /// its consent token.
    pub(crate) fn binds(&self, headers: &HeaderMap, transaction: &ProxyTransaction) -> bool {
        let Some(token) = transaction
            .consent_token
            .as_deref()
            .filter(|t| !t.is_empty())
        else {
            tracing::error!(txn_id = %transaction.txn_id, "Transaction missing consent_token");
            return false;
        };
        let name = self.binding_cookie(&transaction.txn_id);
        let found = cookies(headers).into_iter().find(|(n, _)| *n == name);
        let bound = found.is_some_and(|(_, value)| {
            self.verify(&value)
                .is_some_and(|payload| bool::from(payload.as_bytes().ct_eq(token.as_bytes())))
        });
        if !bound {
            let txn_id = &transaction.txn_id;
            tracing::warn!(%txn_id, "Consent binding cookie missing or invalid");
        }
        bound
    }
}

/// The answer to a callback from a browser that did not approve.
pub(crate) fn unbound() -> Response {
    consent_error(
        StatusCode::FORBIDDEN,
        "Authorization session mismatch. This can happen if you followed a link from another person or your session expired. Please try authenticating again.",
    )
}

/// HMAC-SHA256 of `message` with `key`.
#[expect(clippy::expect_used, reason = "HMAC accepts keys of any length")]
fn hmac_sha256(key: &[u8], message: &[u8]) -> [u8; 32] {
    // HMAC takes a key of any length.
    let mut mac =
        <Hmac<Sha256> as KeyInit>::new_from_slice(key).expect("HMAC accepts keys of any length");
    mac.update(message);
    mac.finalize().into_bytes().into()
}

/// The cookies in `headers`, as name and value, with quotes around a value
/// taken off.
fn cookies(headers: &HeaderMap) -> Vec<(String, String)> {
    headers
        .get_all(header::COOKIE)
        .iter()
        .filter_map(|value| value.to_str().ok())
        .flat_map(|value| value.split(';'))
        .filter_map(|pair| {
            let (name, value) = pair.trim().split_once('=')?;
            let value = value.trim();
            let value = value
                .strip_prefix('"')
                .and_then(|v| v.strip_suffix('"'))
                .unwrap_or(value);
            Some((name.trim().to_owned(), value.to_owned()))
        })
        .collect()
}

/// The JSON in a cookie payload of standard base64.
fn decode(payload: &str) -> Option<Value> {
    serde_json::from_slice(&STANDARD.decode(payload).ok()?).ok()
}

/// `value` as standard base64 of its compact JSON, a cookie payload.
fn encode(value: &Value) -> String {
    STANDARD.encode(value.to_string())
}

/// The key of a remembered decision: the client, the redirect URI, and the
/// scopes the page showed, so a decision applies only to a later request
/// for the same three.  The parts are hashed, so the key is unambiguous and
/// its length does not grow with the scopes.  It is Python `FastMCP`'s
/// `_make_client_key`, except that the redirect URI is taken exactly as
/// the page showed it, where Python normalizes it and so lets one approval
/// cover variants such as another `;params` or fragment.  A key matches
/// Python's for a redirect URI already in Python's normal form.
pub(crate) fn consent_key(client_id: &str, redirect_uri: &str, scopes: &[String]) -> String {
    let mut unique: Vec<&String> = scopes.iter().collect();
    unique.sort();
    unique.dedup();
    let scopes: Vec<String> = unique.iter().map(|s| py_json_string(s)).collect();
    let material = format!(
        "[{},{},[{}]]",
        py_json_string(client_id),
        py_json_string(redirect_uri),
        scopes.join(",")
    );
    sha256_hex(&material)
}

/// `text` as Python's `json.dumps` writes a string, with every character
/// outside ASCII escaped.
fn py_json_string(text: &str) -> String {
    let mut out = String::with_capacity(text.len() + 2);
    out.push('"');
    for c in text.chars() {
        match c {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            '\u{8}' => out.push_str("\\b"),
            '\u{c}' => out.push_str("\\f"),
            ' '..='~' => out.push(c),
            c => {
                let mut units = [0u16; 2];
                for unit in c.encode_utf16(&mut units) {
                    let _ = write!(out, "\\u{unit:04x}");
                }
            }
        }
    }
    out.push('"');
    out
}

/// The consent route.
pub(super) fn route(core: Arc<Core>, server: AuthorizationServer<ProxyBackend>) -> AuthRoute {
    let handler = any(move |request: Request<Body>| {
        let (core, server) = (core.clone(), server.clone());
        async move {
            let page = ConsentHandler {
                core: &core,
                server: &server,
            };
            page.handle(request).await
        }
    });
    AuthRoute::new(CONSENT_PATH, handler)
}

/// One request to the consent page.
struct ConsentHandler<'a> {
    core: &'a Core,
    server: &'a AuthorizationServer<ProxyBackend>,
}

impl ConsentHandler<'_> {
    fn settings(&self) -> &ConsentSettings {
        &self.core.consent
    }

    /// GET shows the page, or in [`Consent::Remember`] mode answers from a
    /// remembered decision, and POST takes the person's decision.
    async fn handle(&self, request: Request<Body>) -> Response {
        if let Some(refused) = method_not_allowed(request.method(), &["GET", "HEAD", "POST"]) {
            return refused;
        }
        let headers = request.headers().clone();
        if request.method() != Method::POST {
            let query = request.uri().query().unwrap_or_default();
            let form = Form::urlencoded(query.as_bytes());
            return self.show(&headers, form.text("txn_id")).await;
        }
        let form = match read_body(request).await {
            Ok((body_headers, body)) => Form::body(&body_headers, &body),
            Err(refused) => Err(refused),
        };
        match form {
            Ok(form) => self.submit(&headers, &form).await,
            Err(refused) => consent_error(refused.status(), "Invalid consent form"),
        }
    }

    /// The transaction `txn_id` names, or the answer to the request.
    async fn transaction(&self, txn_id: Option<&str>) -> Result<ProxyTransaction, Response> {
        let Some(txn_id) = txn_id.filter(|id| !id.is_empty()) else {
            return Err(consent_error(StatusCode::BAD_REQUEST, EXPIRED));
        };
        match self.core.records.transactions.get(txn_id).await {
            Ok(Some(transaction)) => Ok(transaction),
            Ok(None) => Err(consent_error(StatusCode::BAD_REQUEST, EXPIRED)),
            Err(error) => Err(failed(&error)),
        }
    }

    /// Shows the page for the transaction with a new CSRF token.  In
    /// [`Consent::Remember`] mode, a decision this browser made before for
    /// the same client, redirect URI, and scopes answers at once, unless
    /// the request came from another site.
    async fn show(&self, headers: &HeaderMap, txn_id: Option<&str>) -> Response {
        let transaction = match self.transaction(txn_id).await {
            Ok(transaction) => transaction,
            Err(response) => return response,
        };
        if self.settings().mode == Consent::Remember
            && let Some(response) = self.answer_remembered(headers, &transaction).await
        {
            return response;
        }
        match self.render(headers, &transaction).await {
            Ok(response) | Err(response) => response,
        }
    }

    async fn render(
        &self,
        headers: &HeaderMap,
        transaction: &ProxyTransaction,
    ) -> Result<Response, Response> {
        let settings = self.settings();
        let csrf_token = token_urlsafe::<32>();
        let issued_at = self.core.py_now();
        let record = ConsentCsrfToken {
            txn_id: transaction.txn_id.clone(),
            expires_at: issued_at + STATE_EXPIRY.as_secs_f64(),
        };
        let key = sha256_hex(&csrf_token);
        let csrf = &self.core.records.consent_csrf;
        let put = csrf.put(&key, &record, Ttl::After(STATE_EXPIRY));
        put.await.map_err(|error| failed(&error))?;
        let client = self.server.client(&transaction.client_id).await;
        let client = client.map_err(|error| failed(&error))?;
        let page = consent_page(&settings.page, transaction, client.as_ref(), &csrf_token);
        let mut response = secure_page(StatusCode::OK, page);
        let name = settings.state_cookie(&csrf_token);
        let state = serde_json::json!({"txn": transaction.txn_id, "iat": issued_at});
        let cookie = settings.sign(&encode(&state));
        let set = response.headers_mut();
        set.append(
            header::SET_COOKIE,
            settings.set_cookie(&name, &cookie, max_age(STATE_EXPIRY)),
        );
        // The cookie just set always stays; the oldest of the others go to
        // make room, by the time each carries, so no state shared between
        // renders is needed.
        let mut others: Vec<(String, f64)> = settings
            .states(headers)
            .into_iter()
            .filter(|(other, _)| *other != name)
            .map(|(other, (_, issued_at))| (other, issued_at))
            .collect();
        others.sort_by(|a, b| a.1.total_cmp(&b.1));
        let surplus = (others.len() + 1).saturating_sub(MAX_STATES);
        for (other, _) in others.iter().take(surplus) {
            set.append(header::SET_COOKIE, settings.expire_cookie(other));
        }
        Ok(response)
    }

    /// Answers from a remembered decision, when there is one.  Only a
    /// navigation from the proxy's own site, a sibling subdomain included,
    /// or one the person started, such as a typed URL, counts: a request
    /// from another site is how an attacker would reuse a person's
    /// approval, so it gets the page.  A browser that sends no
    /// `Sec-Fetch-Site` gets the page too.
    async fn answer_remembered(
        &self,
        headers: &HeaderMap,
        transaction: &ProxyTransaction,
    ) -> Option<Response> {
        let site = headers.get("sec-fetch-site").and_then(|v| v.to_str().ok());
        if !matches!(site, Some("same-origin" | "same-site" | "none")) {
            let txn_id = &transaction.txn_id;
            tracing::info!(%txn_id, "Silent consent skipped: the request is not same-site");
            return None;
        }
        let key = consent_key(
            &transaction.client_id,
            &transaction.client_redirect_uri,
            &transaction.scopes,
        );
        let settings = self.settings();
        if settings.list(headers, APPROVED_COOKIE).contains(&key) {
            return Some(self.approve(transaction.clone(), Vec::new()).await);
        }
        if settings.list(headers, DENIED_COOKIE).contains(&key) {
            return Some(self.deny(transaction, Vec::new()).await);
        }
        None
    }

    /// Takes the person's decision from the form.  The form's CSRF token
    /// must be one a render of this transaction issued, and this browser
    /// must carry the cookie that render set with it, so another site
    /// cannot submit the form for the person with a token it got itself.
    async fn submit(&self, headers: &HeaderMap, form: &Form) -> Response {
        let transaction = match self.transaction(form.text("txn_id")).await {
            Ok(transaction) => transaction,
            Err(response) => return response,
        };
        let csrf_token = form.text("csrf_token").unwrap_or_default();
        if let Err(response) = self.check_csrf(&transaction, csrf_token).await {
            return response;
        }
        let settings = self.settings();
        let states = settings.states(headers);
        let state = states.get(&settings.state_cookie(csrf_token));
        let same = state.is_some_and(|(txn, _)| same_text(txn, &transaction.txn_id));
        if !same {
            let txn_id = &transaction.txn_id;
            tracing::warn!(%txn_id, "CSRF double-submit check failed (cross-site forgery?)");
            return consent_error(
                StatusCode::FORBIDDEN,
                "Authorization session mismatch. Please try authenticating again.",
            );
        }
        let action = form.text("action");
        if !matches!(action, Some("approve" | "deny")) {
            return consent_error(StatusCode::BAD_REQUEST, "Invalid action");
        }
        // Deleting the token is what spends it, so of several submissions
        // of one form only one acts.
        let key = sha256_hex(csrf_token);
        match self.core.records.consent_csrf.delete(&key).await {
            Ok(true) => {}
            Ok(false) => return consent_error(StatusCode::BAD_REQUEST, BAD_TOKEN),
            Err(error) => return failed(&error),
        }
        let mut cookies: Vec<HeaderValue> = states
            .iter()
            .filter(|(_, (txn, _))| same_text(txn, &transaction.txn_id))
            .map(|(name, _)| settings.expire_cookie(name))
            .collect();
        let key = consent_key(
            &transaction.client_id,
            &transaction.client_redirect_uri,
            &transaction.scopes,
        );
        if action == Some("approve") {
            cookies.extend(self.remember(headers, APPROVED_COOKIE, &key));
            self.approve(transaction, cookies).await
        } else {
            cookies.extend(self.remember(headers, DENIED_COOKIE, &key));
            self.deny(&transaction, cookies).await
        }
    }

    /// Checks that `token` was issued by a render of `transaction`'s page
    /// and has not expired.
    async fn check_csrf(
        &self,
        transaction: &ProxyTransaction,
        token: &str,
    ) -> Result<(), Response> {
        let record = if token.is_empty() {
            None
        } else {
            let key = sha256_hex(token);
            let read = self.core.records.consent_csrf.get(&key).await;
            read.map_err(|error| failed(&error))?
        };
        let valid = record.is_some_and(|record| {
            same_text(&record.txn_id, &transaction.txn_id)
                && self.core.py_now() <= record.expires_at
        });
        if valid {
            Ok(())
        } else {
            Err(consent_error(StatusCode::BAD_REQUEST, BAD_TOKEN))
        }
    }

    /// Records the approval on the transaction as a consent token, and
    /// sends the person on to the upstream provider with a cookie that
    /// carries the token.  The callback requires that cookie, so only the
    /// browser that approved can finish the flow: a person lured straight
    /// to the upstream provider with an attacker's transaction has none.
    async fn approve(
        &self,
        mut transaction: ProxyTransaction,
        mut cookies: Vec<HeaderValue>,
    ) -> Response {
        let token = token_urlsafe::<32>();
        transaction.consent_token = Some(token.clone());
        let put = self.core.records.transactions.put(
            &transaction.txn_id,
            &transaction,
            Ttl::After(TRANSACTION_EXPIRY),
        );
        if let Err(error) = put.await {
            return failed(&error);
        }
        let url = match self.core.upstream_authorize_url(&transaction) {
            Ok(url) => url,
            Err(error) => return failed(&error),
        };
        let settings = self.settings();
        let name = settings.binding_cookie(&transaction.txn_id);
        let binding = settings.sign(&token);
        cookies.push(settings.set_cookie(&name, &binding, max_age(STATE_EXPIRY)));
        with_cookies(redirect(&url), cookies)
    }

    /// Sends the person back to the client with `access_denied`, when the
    /// client may still use its redirect URI.  Like an upstream error, a
    /// denial ends the transaction; Python keeps it.
    async fn deny(&self, transaction: &ProxyTransaction, cookies: Vec<HeaderValue>) -> Response {
        let callback = Callback {
            core: self.core,
            server: self.server,
        };
        let response = callback
            .forward_upstream_error(transaction, "access_denied", None)
            .await;
        with_cookies(response, cookies)
    }

    /// The `Set-Cookie` header that adds `key` to the remembered decisions
    /// in the list cookie named for `base`, as the most recent, in
    /// [`Consent::Remember`] mode.  [`Consent::Required`] never reads them,
    /// so it sets none.
    fn remember(&self, headers: &HeaderMap, base: &str, key: &str) -> Option<HeaderValue> {
        let settings = self.settings();
        if settings.mode != Consent::Remember {
            return None;
        }
        let mut keys = settings.list(headers, base);
        keys.retain(|k| k != key);
        keys.push(key.to_owned());
        let keep = keys.len().saturating_sub(MAX_REMEMBERED);
        let payload = encode(&Value::from(keys.split_off(keep)));
        let name = settings.cookie_name(base);
        Some(settings.set_cookie(&name, &settings.sign(&payload), max_age(REMEMBERED_EXPIRY)))
    }
}

/// Whether two strings are equal, compared in constant time.
fn same_text(a: &str, b: &str) -> bool {
    bool::from(a.as_bytes().ct_eq(b.as_bytes()))
}

/// `duration` in whole seconds, for a cookie's `Max-Age`.
fn max_age(duration: Duration) -> i64 {
    i64::try_from(duration.as_secs()).unwrap_or(i64::MAX)
}

/// `response` with each of `cookies` set.
pub(crate) fn with_cookies(mut response: Response, cookies: Vec<HeaderValue>) -> Response {
    let headers = response.headers_mut();
    for cookie in cookies {
        headers.append(header::SET_COOKIE, cookie);
    }
    response
}

/// The answer to a failure on the consent page, which is logged and not
/// shown.
fn failed(error: &dyn std::fmt::Display) -> Response {
    tracing::error!(%error, "Error in consent handler");
    consent_error(
        StatusCode::INTERNAL_SERVER_ERROR,
        "Internal server error. Please try again.",
    )
}

#[cfg(test)]
mod tests {
    use axum::http::{HeaderMap, HeaderValue, header};
    use rstest::rstest;

    use super::{Consent, ConsentPage, ConsentSettings, consent_key, py_json_string};

    fn settings() -> ConsentSettings {
        ConsentSettings {
            mode: Consent::Remember,
            page: ConsentPage::new(),
            url: "http://localhost:8000/consent".to_owned(),
            https: false,
            cookie_key: b"secret".to_vec(),
        }
    }

    fn with_cookie(cookie: &str) -> HeaderMap {
        let mut headers = HeaderMap::new();
        headers.insert(header::COOKIE, HeaderValue::from_str(cookie).unwrap());
        headers
    }

    /// The keys Python's `_make_client_key` makes for the same request, for
    /// redirect URIs it leaves as they are.
    #[rstest]
    #[case::scopes_sorted_once(
        "client-1",
        "http://localhost:3000/callback",
        &["write", "read", "read"],
        "1fd7fc173fda71d678c6142ed1b89dca10aa0ea61fd231b4d47d2b9f9a26fbdb"
    )]
    #[case::escaped_text(
        "clïent \"q\"\n😀",
        "http://localhost:3000/cb?x=1",
        &[],
        "e7491cd61706f23c4ca491482ca5b9cdffb19a7260c3f93721db780f6ab3ab86"
    )]
    fn a_consent_key_matches_pythons(
        #[case] client_id: &str,
        #[case] redirect_uri: &str,
        #[case] scopes: &[&str],
        #[case] key: &str,
    ) {
        let scopes: Vec<String> = scopes.iter().map(|s| (*s).to_owned()).collect();
        assert_eq!(consent_key(client_id, redirect_uri, &scopes), key);
    }

    #[test]
    fn a_string_is_written_as_pythons_json_dumps_writes_it() {
        assert_eq!(
            py_json_string("a\"\\\n\r\t\u{8}\u{c}\u{1}é😀~"),
            r#""a\"\\\n\r\t\b\f\u0001\u00e9\ud83d\ude00~""#
        );
    }

    /// A list cookie Python signed with the key `secret`.
    const PYTHON_LIST: &str = "WyJrMSIsImsyIl0=.wAAMjQMpKmETjnNjl424gX+qY/pDQg0u47So9UfxXPM=";

    #[test]
    fn a_list_cookie_is_signed_as_python_signs_it() {
        let settings = settings();
        assert_eq!(settings.sign("WyJrMSIsImsyIl0="), PYTHON_LIST);
    }

    #[rstest]
    #[case::pythons(PYTHON_LIST, &["k1", "k2"])]
    #[case::quoted(&format!("\"{PYTHON_LIST}\""), &["k1", "k2"])]
    #[case::unsigned("WyJrMSIsImsyIl0=", &[])]
    #[case::bad_signature_base64("WyJrMSIsImsyIl0=.!!!", &[])]
    #[case::forged("WyJrMSIsImsyIl0=.c2lnbmF0dXJl", &[])]
    #[case::not_base64(&settings().sign("!!!"), &[])]
    #[case::not_a_list(&settings().sign("eyJhIjoxfQ=="), &[])]
    fn a_list_cookie_is_read_only_when_it_verifies(#[case] value: &str, #[case] keys: &[&str]) {
        let headers = with_cookie(&format!("other=1; __MCP_APPROVED_CLIENTS={value}; bare"));
        assert_eq!(settings().list(&headers, "MCP_APPROVED_CLIENTS"), keys);
    }

    #[rstest]
    #[case::valid(r#"{"txn":"t","iat":1.5}"#, Some(("t", 1.5)))]
    #[case::no_txn(r#"{"iat":1.5}"#, None)]
    #[case::txn_not_text(r#"{"txn":1,"iat":1.5}"#, None)]
    #[case::no_iat(r#"{"txn":"t"}"#, None)]
    fn a_state_cookie_names_its_transaction_and_when_it_was_issued(
        #[case] json: &str,
        #[case] state: Option<(&str, f64)>,
    ) {
        use base64::{Engine as _, engine::general_purpose::STANDARD};
        let settings = settings();
        let value = settings.sign(&STANDARD.encode(json));
        let headers = with_cookie(&format!("__MCP_CONSENT_STATE_abc={value}"));

        let states = settings.states(&headers);

        let found = states.get("__MCP_CONSENT_STATE_abc");
        assert_eq!(found.map(|(txn, iat)| (txn.as_str(), *iat)), state);
    }
}
