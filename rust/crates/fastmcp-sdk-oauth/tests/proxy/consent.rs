//! The consent page: the person approves or denies each client, and only
//! the browser that approved can finish the flow at the callback.

use std::collections::BTreeMap;

use axum::{body::Body, http::Request, http::StatusCode};
use fastmcp::store::AnyStore;
use fastmcp_oauth::{Consent, ConsentPage};
use rstest::rstest;

use crate::{
    failures::{Fault, FaultyStore},
    support::{Answer, BASE, Env, Proxy, REDIRECT, encode},
};

/// A browser's cookie jar.
#[derive(Clone, Debug, Default)]
pub(crate) struct Browser {
    cookies: BTreeMap<String, String>,
}

impl Browser {
    /// Keeps the cookies `answer` sets, and drops those it expires.
    pub(crate) fn absorb(&mut self, answer: &Answer) {
        for cookie in answer.headers.get_all("set-cookie") {
            let cookie = cookie.to_str().unwrap();
            let (pair, attributes) = cookie.split_once(';').unwrap();
            let (name, value) = pair.split_once('=').unwrap();
            if attributes.contains("Max-Age=-1") {
                self.cookies.remove(name);
            } else {
                self.cookies.insert(name.to_owned(), value.to_owned());
            }
        }
    }

    fn header(&self) -> String {
        let pairs: Vec<String> = self
            .cookies
            .iter()
            .map(|(n, v)| format!("{n}={v}"))
            .collect();
        pairs.join("; ")
    }

    /// The names of the cookies it holds that start with `prefix`.
    pub(crate) fn named(&self, prefix: &str) -> Vec<String> {
        let names = self.cookies.keys().filter(|n| n.starts_with(prefix));
        names.cloned().collect()
    }

    /// Sets a cookie, as an attacker's page or a stale tab might.
    pub(crate) fn set(&mut self, name: &str, value: &str) {
        self.cookies.insert(name.to_owned(), value.to_owned());
    }

    pub(crate) async fn get(&mut self, proxy: &Proxy<'_>, target: &str) -> Answer {
        self.get_from(proxy, target, None).await
    }

    /// GETs `target` with a `Sec-Fetch-Site` header, when one is given.
    pub(crate) async fn get_from(
        &mut self,
        proxy: &Proxy<'_>,
        target: &str,
        site: Option<&str>,
    ) -> Answer {
        let mut request = Request::get(target).header("cookie", self.header());
        if let Some(site) = site {
            request = request.header("sec-fetch-site", site);
        }
        let answer = proxy.send(request.body(Body::empty()).unwrap()).await;
        self.absorb(&answer);
        answer
    }

    pub(crate) async fn post(
        &mut self,
        proxy: &Proxy<'_>,
        target: &str,
        form: &[(&str, &str)],
    ) -> Answer {
        let request = Request::post(target)
            .header("content-type", "application/x-www-form-urlencoded")
            .header("cookie", self.header())
            .body(Body::from(encode(form)))
            .unwrap();
        let answer = proxy.send(request).await;
        self.absorb(&answer);
        answer
    }
}

/// A proxy that shows the consent page in `mode`, with no redirect
/// patterns, as Python runs by default.
pub(crate) fn consenting(env: &Env, mode: Consent) -> Proxy<'_> {
    env.serve(
        env.builder()
            .consent(mode)
            .insecure_allow_any_client_redirect_uri(false),
    )
}

/// The path and query of the consent page an authorization was sent to.
pub(crate) fn consent_target(answer: &Answer) -> String {
    let location = answer.header("location");
    assert!(
        location.starts_with(&format!("{BASE}/consent?txn_id=")),
        "{} {location} {}",
        answer.status,
        answer.body
    );
    location.trim_start_matches(BASE).to_owned()
}

/// The value of the hidden input `name` on a page.
pub(crate) fn hidden(page: &str, name: &str) -> String {
    let marker = format!("name=\"{name}\" value=\"");
    let start = page.find(&marker).unwrap() + marker.len();
    page[start..].split('"').next().unwrap().to_owned()
}

/// A rendered consent page: its transaction and CSRF token.
pub(crate) struct Rendered {
    pub(crate) txn_id: String,
    pub(crate) csrf: String,
}

/// Starts `client_id`'s authorization in `browser` and renders the page.
pub(crate) async fn render(proxy: &Proxy<'_>, browser: &mut Browser, client_id: &str) -> Rendered {
    let answer = proxy.authorize_with(client_id, &[]).await;
    let page = browser.get(proxy, &consent_target(&answer)).await;
    assert_eq!(page.status, StatusCode::OK, "{}", page.body);
    Rendered {
        txn_id: hidden(&page.body, "txn_id"),
        csrf: hidden(&page.body, "csrf_token"),
    }
}

/// Submits `action` for a rendered page.
pub(crate) async fn submit(
    proxy: &Proxy<'_>,
    browser: &mut Browser,
    rendered: &Rendered,
    action: &str,
) -> Answer {
    let form = [
        ("txn_id", rendered.txn_id.as_str()),
        ("csrf_token", rendered.csrf.as_str()),
        ("action", action),
    ];
    browser.post(proxy, "/consent", &form).await
}

/// Approves `client_id` in `browser`, and returns where the provider sends
/// the browser back to.
pub(crate) async fn approve(proxy: &Proxy<'_>, browser: &mut Browser, client_id: &str) -> String {
    let rendered = render(proxy, browser, client_id).await;
    let approved = submit(proxy, browser, &rendered, "approve").await;
    assert_eq!(approved.status, StatusCode::FOUND, "{}", approved.body);
    proxy.env.upstream.approve(approved.header("location"))
}

#[tokio::test]
async fn an_authorization_goes_to_the_consent_page_first() {
    let env = Env::start().await;
    let proxy = consenting(&env, Consent::Required);
    let client_id = proxy.register().await;

    let answer = proxy.authorize_with(&client_id, &[]).await;

    assert_eq!(answer.status, StatusCode::FOUND);
    consent_target(&answer);
}

#[tokio::test]
async fn the_approving_browser_finishes_the_flow() {
    let env = Env::start().await;
    let proxy = consenting(&env, Consent::Required);
    let client_id = proxy.register().await;
    let mut browser = Browser::default();

    let callback = approve(&proxy, &mut browser, &client_id).await;
    let answer = browser.get(&proxy, &callback).await;
    let tokens = proxy
        .exchange(&client_id, &answer.location_param("code"))
        .await;

    assert_eq!(answer.location_param("state"), "client-state");
    assert_eq!(tokens.status, StatusCode::OK, "{}", tokens.body);
    assert_eq!(browser.named("__MCP_CONSENT"), Vec::<String>::new());
}

/// The confused deputy: a callback from a browser that did not approve,
/// with a code or with an error, whether an attacker approved in their own
/// browser or nobody approved at all.
#[rstest]
#[case::code_attacker_approved(true, "code=upstream-code")]
#[case::error_attacker_approved(true, "error=access_denied")]
#[case::code_nobody_approved(false, "code=upstream-code")]
#[case::error_nobody_approved(false, "error=access_denied")]
#[tokio::test]
async fn the_callback_refuses_a_browser_that_did_not_approve(
    #[case] attacker_approved: bool,
    #[case] outcome: &str,
) {
    let env = Env::start().await;
    let proxy = consenting(&env, Consent::Required);
    let client_id = proxy.register().await;
    let mut attacker = Browser::default();
    let rendered = render(&proxy, &mut attacker, &client_id).await;
    if attacker_approved {
        submit(&proxy, &mut attacker, &rendered, "approve").await;
    }

    let mut victim = Browser::default();
    let target = format!("/auth/callback?{outcome}&state={}", rendered.txn_id);
    let answer = victim.get(&proxy, &target).await;

    assert_eq!(answer.status, StatusCode::FORBIDDEN);
    assert_eq!(answer.header("location"), "");
    assert_eq!(answer.header("x-frame-options"), "DENY");
}

#[tokio::test]
async fn the_callback_forwards_an_error_to_the_approving_browser() {
    let env = Env::start().await;
    let proxy = consenting(&env, Consent::Required);
    let client_id = proxy.register().await;
    let mut browser = Browser::default();
    let callback = approve(&proxy, &mut browser, &client_id).await;
    let state = callback.split("state=").nth(1).unwrap().to_owned();

    let target = format!("/auth/callback?error=access_denied&state={state}");
    let answer = browser.get(&proxy, &target).await;

    assert_eq!(answer.location_param("error"), "access_denied");
    assert_eq!(browser.named("__MCP_CONSENT_BINDING"), Vec::<String>::new());
}

#[tokio::test]
async fn the_callback_refuses_a_tampered_binding_cookie() {
    let env = Env::start().await;
    let proxy = consenting(&env, Consent::Required);
    let client_id = proxy.register().await;
    let mut browser = Browser::default();
    let callback = approve(&proxy, &mut browser, &client_id).await;
    let name = browser.named("__MCP_CONSENT_BINDING").remove(0);
    browser.set(&name, "forged.c2lnbmF0dXJl");

    let answer = browser.get(&proxy, &callback).await;

    assert_eq!(answer.status, StatusCode::FORBIDDEN);
}

#[tokio::test]
async fn a_denial_sends_the_client_access_denied() {
    let env = Env::start().await;
    let proxy = consenting(&env, Consent::Required);
    let client_id = proxy.register().await;
    let mut browser = Browser::default();
    let rendered = render(&proxy, &mut browser, &client_id).await;

    let answer = submit(&proxy, &mut browser, &rendered, "deny").await;

    assert!(answer.header("location").starts_with(REDIRECT));
    assert_eq!(
        (
            answer.location_param("error"),
            answer.location_param("state")
        ),
        ("access_denied".to_owned(), "client-state".to_owned())
    );
}

/// How a forged or broken submission changes the form or the browser.
#[derive(Clone, Copy, Debug)]
enum Forgery {
    NoToken,
    UnknownToken,
    OtherTransactionsToken,
    NoStateCookie,
    BadAction,
    UnknownTransaction,
}

#[rstest]
#[case::no_token(Forgery::NoToken, StatusCode::BAD_REQUEST)]
#[case::unknown_token(Forgery::UnknownToken, StatusCode::BAD_REQUEST)]
#[case::other_transactions_token(Forgery::OtherTransactionsToken, StatusCode::BAD_REQUEST)]
#[case::no_state_cookie(Forgery::NoStateCookie, StatusCode::FORBIDDEN)]
#[case::bad_action(Forgery::BadAction, StatusCode::BAD_REQUEST)]
#[case::unknown_transaction(Forgery::UnknownTransaction, StatusCode::BAD_REQUEST)]
#[tokio::test]
async fn the_consent_page_refuses_forged_submissions(
    #[case] forgery: Forgery,
    #[case] status: StatusCode,
) {
    let env = Env::start().await;
    let proxy = consenting(&env, Consent::Required);
    let client_id = proxy.register().await;
    let mut browser = Browser::default();
    let rendered = render(&proxy, &mut browser, &client_id).await;
    let other = render(&proxy, &mut Browser::default(), &client_id).await;
    let (mut txn_id, mut csrf, mut action) =
        (rendered.txn_id.clone(), rendered.csrf.clone(), "approve");
    match forgery {
        Forgery::NoToken => csrf.clear(),
        Forgery::UnknownToken => csrf = "unknown".to_owned(),
        Forgery::OtherTransactionsToken => csrf = other.csrf,
        Forgery::NoStateCookie => browser = Browser::default(),
        Forgery::BadAction => action = "maybe",
        Forgery::UnknownTransaction => txn_id = "unknown".to_owned(),
    }

    let form = [
        ("txn_id", txn_id.as_str()),
        ("csrf_token", csrf.as_str()),
        ("action", action),
    ];
    let answer = browser.post(&proxy, "/consent", &form).await;

    assert_eq!(answer.status, status, "{}", answer.body);
    assert_eq!(answer.header("x-frame-options"), "DENY");
    assert_eq!(
        answer.header("content-security-policy"),
        "frame-ancestors 'none'"
    );
}

#[rstest]
#[case::no_transaction("/consent")]
#[case::unknown_transaction("/consent?txn_id=unknown")]
#[tokio::test]
async fn the_consent_page_refuses_an_unknown_transaction(#[case] target: &str) {
    let env = Env::start().await;
    let proxy = consenting(&env, Consent::Required);

    let answer = proxy.get(target).await;

    assert_eq!(answer.status, StatusCode::BAD_REQUEST);
    assert!(answer.body.contains("Invalid or expired transaction"));
    assert_eq!(answer.header("x-frame-options"), "DENY");
}

#[tokio::test]
async fn the_consent_page_answers_only_get_head_and_post() {
    let env = Env::start().await;
    let proxy = consenting(&env, Consent::Required);

    let answer = proxy
        .send(Request::put("/consent").body(Body::empty()).unwrap())
        .await;

    assert_eq!(answer.status, StatusCode::METHOD_NOT_ALLOWED);
}

#[rstest]
#[case::not_a_form("multipart/form-data; boundary=x", "garbage", StatusCode::BAD_REQUEST)]
#[case::too_large("application/x-www-form-urlencoded", &"a".repeat(5 * 1024 * 1024), StatusCode::PAYLOAD_TOO_LARGE)]
#[tokio::test]
async fn the_consent_page_refuses_a_malformed_form(
    #[case] content_type: &str,
    #[case] body: &str,
    #[case] status: StatusCode,
) {
    let env = Env::start().await;
    let proxy = consenting(&env, Consent::Required);
    let request = Request::post("/consent")
        .header("content-type", content_type)
        .body(Body::from(body.to_owned()))
        .unwrap();

    let answer = proxy.send(request).await;

    assert_eq!(answer.status, status);
    assert_eq!(answer.header("x-frame-options"), "DENY");
}

#[tokio::test]
async fn every_render_of_a_consent_page_can_be_submitted() {
    let env = Env::start().await;
    let proxy = consenting(&env, Consent::Required);
    let client_id = proxy.register().await;
    let mut browser = Browser::default();
    let answer = proxy.authorize_with(&client_id, &[]).await;
    let target = consent_target(&answer);
    let first = browser.get(&proxy, &target).await;
    browser.get(&proxy, &target).await;
    let rendered = Rendered {
        txn_id: hidden(&first.body, "txn_id"),
        csrf: hidden(&first.body, "csrf_token"),
    };

    let answer = submit(&proxy, &mut browser, &rendered, "approve").await;

    assert_eq!(answer.status, StatusCode::FOUND, "{}", answer.body);
}

#[tokio::test]
async fn only_one_submission_of_a_consent_form_acts() {
    let env = Env::start().await;
    let proxy = consenting(&env, Consent::Required);
    let client_id = proxy.register().await;
    let mut browser = Browser::default();
    let rendered = render(&proxy, &mut browser, &client_id).await;
    let mut copy = browser.clone();

    let first = submit(&proxy, &mut browser, &rendered, "approve").await;
    let second = submit(&proxy, &mut copy, &rendered, "approve").await;

    assert_eq!(
        (first.status, second.status),
        (StatusCode::FOUND, StatusCode::BAD_REQUEST)
    );
}

#[tokio::test]
async fn finishing_one_consent_leaves_another_pending() {
    let env = Env::start().await;
    let proxy = consenting(&env, Consent::Required);
    let client_id = proxy.register().await;
    let mut browser = Browser::default();
    let one = render(&proxy, &mut browser, &client_id).await;
    let two = render(&proxy, &mut browser, &client_id).await;

    submit(&proxy, &mut browser, &one, "approve").await;
    let answer = submit(&proxy, &mut browser, &two, "approve").await;

    assert_eq!(answer.status, StatusCode::FOUND, "{}", answer.body);
}

#[tokio::test]
async fn a_browser_carries_at_most_ten_consent_states() {
    let env = Env::start().await;
    let proxy = consenting(&env, Consent::Required);
    let client_id = proxy.register().await;
    let mut browser = Browser::default();
    let answer = proxy.authorize_with(&client_id, &[]).await;
    let target = consent_target(&answer);
    let mut renders = Vec::new();
    for _ in 0..12 {
        renders.push(browser.get(&proxy, &target).await);
        env.clock.advance(std::time::Duration::from_secs(1));
    }
    let newest = Rendered {
        txn_id: hidden(&renders[11].body, "txn_id"),
        csrf: hidden(&renders[11].body, "csrf_token"),
    };

    assert_eq!(browser.named("__MCP_CONSENT_STATE_").len(), 10);
    let answer = submit(&proxy, &mut browser, &newest, "approve").await;
    assert_eq!(answer.status, StatusCode::FOUND);
}

#[tokio::test]
async fn the_consent_page_shows_what_the_person_approves() {
    let env = Env::start().await;
    let proxy = consenting(&env, Consent::Required);
    let metadata = format!(
        r#"{{"redirect_uris": ["{REDIRECT}"], "client_name": "Claude \"><script>alert(1)</script>", "scope": "read write"}}"#
    );
    let client_id = proxy.register_with(&metadata).await.text("client_id");
    let answer = proxy
        .authorize_with(&client_id, &[("scope", "read write")])
        .await;

    let page = proxy.get(&consent_target(&answer)).await;

    let body = &page.body;
    assert!(body.contains("Claude &#34;&gt;&lt;script&gt;alert(1)&lt;/script&gt;"));
    assert!(!body.contains("<script>"));
    assert!(body.contains("<div class=\"host\">localhost:3000</div>"));
    assert!(body.contains(REDIRECT));
    // The proxy keeps a client's name and not its website, as Python does.
    assert!(body.contains("Website:</div><div class=\"detail-value\">N/A"));
    assert!(body.contains("read, write"));
    assert!(body.contains("<strong>FastMCP</strong>"));
    assert!(body.contains("default-src &#39;none&#39;"));
    assert_eq!(page.header("cache-control"), "no-store");
}

#[rstest]
#[case::named(
    ConsentPage::new().server_name("Notes").server_icon_url("https://notes.example/i.png").server_website_url("https://notes.example"),
    &["<a href=\"https://notes.example\"", ">Notes</a>", "<img src=\"https://notes.example/i.png\"", "default-src &#39;none&#39;"],
    &[]
)]
#[case::unsafe_urls(
    ConsentPage::new().server_icon_url("javascript:alert(1)").server_website_url("data:text/html,x"),
    &["<strong>FastMCP</strong>"],
    &["javascript:", "data:text"]
)]
#[case::own_policy(ConsentPage::new().csp("default-src 'self'"), &["content=\"default-src &#39;self&#39;\""], &["default-src &#39;none&#39;"])]
#[case::no_policy(ConsentPage::new().csp(""), &[], &["http-equiv"])]
#[tokio::test]
async fn the_consent_page_can_be_configured(
    #[case] page: ConsentPage,
    #[case] present: &[&str],
    #[case] absent: &[&str],
) {
    let env = Env::start().await;
    let builder = env.builder().consent(Consent::Required).consent_page(page);
    let proxy = env.serve(builder);
    let client_id = proxy.register().await;
    let answer = proxy.authorize_with(&client_id, &[]).await;

    let body = proxy.get(&consent_target(&answer)).await.body;

    assert!(present.iter().all(|text| body.contains(text)), "{body}");
    assert!(!absent.iter().any(|text| body.contains(text)), "{body}");
}

#[tokio::test]
async fn consent_cookies_take_the_host_prefix_over_https() {
    let env = Env::start().await;
    let builder = env
        .builder_at("https://mcp.example.com")
        .consent(Consent::Required);
    let proxy = env.serve(builder);
    let client_id = proxy.register().await;
    let answer = proxy.authorize_with(&client_id, &[]).await;
    let target = answer
        .header("location")
        .trim_start_matches("https://mcp.example.com")
        .to_owned();

    let page = proxy.get(&target).await;

    let cookie = page.header("set-cookie");
    assert!(cookie.starts_with("__Host-MCP_CONSENT_STATE_"), "{cookie}");
    assert!(
        cookie.ends_with("; Path=/; Max-Age=900; HttpOnly; SameSite=Lax; Secure"),
        "{cookie}"
    );
}

#[tokio::test]
async fn the_upstream_client_id_may_use_any_redirect_uri_the_person_sees() {
    let env = Env::start().await;
    let proxy = consenting(&env, Consent::Required);
    let challenge = crate::support::challenge(crate::support::VERIFIER);
    let query = [
        ("response_type", "code"),
        ("client_id", "upstream-client"),
        ("redirect_uri", "https://app.example/cb"),
        ("code_challenge", challenge.as_str()),
        ("code_challenge_method", "S256"),
    ];

    let answer = proxy.get(&format!("/authorize?{}", encode(&query))).await;
    let page = proxy.get(&consent_target(&answer)).await;

    assert!(page.body.contains("<div class=\"host\">app.example</div>"));
}

/// Builds a proxy that remembers decisions.
fn remembering(env: &Env) -> Proxy<'_> {
    consenting(env, Consent::Remember)
}

#[rstest]
#[case::same_origin(Some("same-origin"), StatusCode::FOUND)]
#[case::same_site(Some("same-site"), StatusCode::FOUND)]
#[case::typed(Some("none"), StatusCode::FOUND)]
#[case::cross_site(Some("cross-site"), StatusCode::OK)]
#[case::unsaid(None, StatusCode::OK)]
#[tokio::test]
async fn a_remembered_approval_skips_the_page_for_the_proxies_own_site(
    #[case] site: Option<&str>,
    #[case] status: StatusCode,
) {
    let env = Env::start().await;
    let proxy = remembering(&env);
    let client_id = proxy.register().await;
    let mut browser = Browser::default();
    approve(&proxy, &mut browser, &client_id).await;
    let answer = proxy.authorize_with(&client_id, &[]).await;

    let again = browser
        .get_from(&proxy, &consent_target(&answer), site)
        .await;

    assert_eq!(again.status, status);
}

#[tokio::test]
async fn a_remembered_denial_answers_at_once() {
    let env = Env::start().await;
    let proxy = remembering(&env);
    let client_id = proxy.register().await;
    let mut browser = Browser::default();
    let rendered = render(&proxy, &mut browser, &client_id).await;
    submit(&proxy, &mut browser, &rendered, "deny").await;
    let answer = proxy.authorize_with(&client_id, &[]).await;

    let again = browser
        .get_from(&proxy, &consent_target(&answer), Some("same-origin"))
        .await;

    assert_eq!(again.location_param("error"), "access_denied");
}

#[tokio::test]
async fn a_remembered_approval_asks_again_for_other_scopes() {
    let env = Env::start().await;
    let proxy = remembering(&env);
    let metadata = format!(r#"{{"redirect_uris": ["{REDIRECT}"], "scope": "read write"}}"#);
    let client_id = proxy.register_with(&metadata).await.text("client_id");
    let mut browser = Browser::default();
    approve(&proxy, &mut browser, &client_id).await;
    let answer = proxy
        .authorize_with(&client_id, &[("scope", "write")])
        .await;

    let again = browser
        .get_from(&proxy, &consent_target(&answer), Some("same-origin"))
        .await;

    assert_eq!(again.status, StatusCode::OK);
}

#[tokio::test]
async fn consent_required_remembers_nothing() {
    let env = Env::start().await;
    let proxy = consenting(&env, Consent::Required);
    let client_id = proxy.register().await;
    let mut browser = Browser::default();

    approve(&proxy, &mut browser, &client_id).await;

    assert_eq!(browser.named("__MCP_APPROVED"), Vec::<String>::new());
}

#[tokio::test]
async fn consent_required_ignores_a_remembered_approval() {
    let env = Env::start().await;
    let remember = remembering(&env);
    let client_id = remember.register().await;
    let mut browser = Browser::default();
    approve(&remember, &mut browser, &client_id).await;
    let required = consenting(&env, Consent::Required);
    let answer = required.authorize_with(&client_id, &[]).await;

    let again = browser
        .get_from(&required, &consent_target(&answer), Some("same-origin"))
        .await;

    assert_eq!(again.status, StatusCode::OK);
}

#[tokio::test]
async fn remembered_decisions_keep_the_latest_twenty_five() {
    let env = Env::start().await;
    let proxy = remembering(&env);
    let mut browser = Browser::default();
    for _ in 0..26 {
        let client_id = proxy.register().await;
        approve(&proxy, &mut browser, &client_id).await;
    }

    let cookie = browser.cookies["__MCP_APPROVED_CLIENTS"].clone();
    let payload = cookie.rsplit_once('.').unwrap().0;
    let keys: Vec<String> = serde_json::from_slice(
        &base64::Engine::decode(&base64::engine::general_purpose::STANDARD, payload).unwrap(),
    )
    .unwrap();
    assert_eq!(keys.len(), 25);
}

#[rstest]
#[case::reading_the_transaction(false, "get", "mcp-oauth-transactions")]
#[case::recording_the_csrf_token(false, "put", "mcp-consent-csrf-tokens")]
#[case::reading_the_client(false, "get", "mcp-oauth-proxy-clients")]
#[case::reading_the_csrf_token(true, "get", "mcp-consent-csrf-tokens")]
#[case::spending_the_csrf_token(true, "delete", "mcp-consent-csrf-tokens")]
#[case::recording_the_approval(true, "put", "mcp-oauth-transactions")]
#[tokio::test]
async fn a_store_that_fails_on_the_consent_page_shows_a_fixed_message(
    #[case] submitting: bool,
    #[case] operation: &'static str,
    #[case] collection: &str,
) {
    let env = Env::start().await;
    let store = FaultyStore::new(env.store.clone());
    let builder = env.builder().store(AnyStore::new(store.clone()));
    let proxy = env.serve(builder.consent(Consent::Required));
    let client_id = proxy.register().await;
    let mut browser = Browser::default();

    let answer = if submitting {
        let rendered = render(&proxy, &mut browser, &client_id).await;
        store.fault(operation, collection, 0, Fault::Fail);
        submit(&proxy, &mut browser, &rendered, "approve").await
    } else {
        let started = proxy.authorize_with(&client_id, &[]).await;
        store.fault(operation, collection, 0, Fault::Fail);
        browser.get(&proxy, &consent_target(&started)).await
    };

    assert_eq!(answer.status, StatusCode::INTERNAL_SERVER_ERROR);
    assert!(
        answer
            .body
            .contains("Internal server error. Please try again.")
    );
    assert!(!answer.body.contains("the store is down"));
}

#[tokio::test]
async fn a_submission_whose_token_another_request_spent_first_is_refused() {
    let env = Env::start().await;
    let store = FaultyStore::new(env.store.clone());
    let builder = env.builder().store(AnyStore::new(store.clone()));
    let proxy = env.serve(builder.consent(Consent::Required));
    let client_id = proxy.register().await;
    let mut browser = Browser::default();
    let rendered = render(&proxy, &mut browser, &client_id).await;
    store.fault("delete", "mcp-consent-csrf-tokens", 0, Fault::Lose);

    let answer = submit(&proxy, &mut browser, &rendered, "approve").await;

    assert_eq!(answer.status, StatusCode::BAD_REQUEST, "{}", answer.body);
}
