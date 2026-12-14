//! SEP-990 identity assertions: a client presents an ID-JAG from a
//! trusted identity provider and gets a short-lived access token for the
//! person it names.

use std::time::{Duration, SystemTime};

use axum::http::StatusCode;
use fastmcp_auth::{Algorithm, testing::FakeIdp, testing::RsaKeyPair};
use fastmcp_oauth::{IdentityAssertion, JWT_BEARER_GRANT_TYPE, OAuthProxyBuilder};
use rstest::rstest;
use serde_json::{Value, json};

use crate::{
    failures::{Fault, FaultyStore},
    support::{Answer, BASE, Env, Proxy, RESOURCE, claims_of},
};

const TYPE: &str = "oauth-id-jag+jwt";

/// The proxy's clock now, in whole seconds since the epoch.
fn now(env: &Env) -> i64 {
    let since = fastmcp::store::Clock::now(&env.clock).duration_since(SystemTime::UNIX_EPOCH);
    i64::try_from(since.unwrap().as_secs()).unwrap()
}

/// The claims of an assertion `idp` issues for `client_id` that the proxy
/// accepts.
fn claims(env: &Env, idp: &FakeIdp, client_id: &str) -> Value {
    let now = now(env);
    json!({
        "iss": idp.url(),
        "sub": "alice",
        "aud": BASE,
        "client_id": client_id,
        "resource": RESOURCE,
        "jti": format!("jti-{client_id}"),
        "iat": now,
        "exp": now + 60,
        "scope": "notes:read notes:write",
    })
}

/// An ID-JAG with `claims`, signed by `idp`.
fn assertion(idp: &FakeIdp, claims: &Value) -> String {
    idp.key().token_of_type(TYPE, claims)
}

/// The assertion configuration that trusts `idp` and its keys.
fn trusting(idp: &FakeIdp) -> IdentityAssertion {
    IdentityAssertion::new([idp.url()])
        .jwks_uri(idp.url(), idp.jwks_uri())
        .public_clients(true)
}

fn accepting<'a>(env: &'a Env, idp: &FakeIdp) -> Proxy<'a> {
    env.serve(env.builder().identity_assertion(trusting(idp)))
}

/// Presents `assertion` for `client_id`, with `extra` form fields.
async fn present(
    proxy: &Proxy<'_>,
    client_id: &str,
    assertion: &str,
    extra: &[(&str, &str)],
) -> Answer {
    let mut form = vec![
        ("grant_type", JWT_BEARER_GRANT_TYPE),
        ("client_id", client_id),
        ("assertion", assertion),
    ];
    form.extend_from_slice(extra);
    proxy.post("/token", &form).await
}

fn refused(answer: &Answer) -> (StatusCode, String, String) {
    (
        answer.status,
        answer.text("error"),
        answer.text("error_description"),
    )
}

fn invalid() -> (StatusCode, String, String) {
    (
        StatusCode::UNAUTHORIZED,
        "invalid_grant".to_owned(),
        "Invalid identity assertion".to_owned(),
    )
}

#[tokio::test]
async fn an_assertion_gets_a_short_lived_token_for_its_subject() {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    let proxy = accepting(&env, &idp);
    let client_id = proxy.register().await;

    let answer = present(
        &proxy,
        &client_id,
        &assertion(&idp, &claims(&env, &idp, &client_id)),
        &[],
    )
    .await;

    assert_eq!(answer.status, StatusCode::OK, "{}", answer.body);
    let token = answer.text("access_token");
    let issued = claims_of(&token);
    assert_eq!(
        (
            answer.json()["expires_in"].clone(),
            answer.json().get("refresh_token").cloned(),
            answer.text("scope"),
        ),
        (json!(300), None, "notes:read notes:write".to_owned())
    );
    assert_eq!(
        (
            &issued["sub"],
            &issued["fastmcp_grant"],
            &issued["assertion_iss"]
        ),
        (&json!("alice"), &json!("id_jag"), &json!(idp.url()))
    );
    assert_eq!(proxy.verify(&token).await, "alice");
}

/// A change to an assertion's claims, given the time now.
type Change = Box<dyn Fn(&mut Value, i64)>;

fn without(name: &'static str) -> impl Fn(&mut Value, i64) {
    move |claims, _| {
        claims.as_object_mut().unwrap().remove(name);
    }
}

fn set(name: &'static str, value: Value) -> impl Fn(&mut Value, i64) {
    move |claims, _| claims[name] = value.clone()
}

fn at(name: &'static str, offset: i64) -> impl Fn(&mut Value, i64) {
    move |claims, now| claims[name] = json!(now + offset)
}

#[rstest]
#[case::untrusted_issuer(Box::new(set("iss", json!("https://other.example"))))]
#[case::other_audience(Box::new(set("aud", json!("https://other.example"))))]
#[case::no_subject(Box::new(without("sub")))]
#[case::empty_subject(Box::new(set("sub", json!(""))))]
#[case::no_client(Box::new(without("client_id")))]
#[case::other_client(Box::new(set("client_id", json!("someone-else"))))]
#[case::no_resource(Box::new(without("resource")))]
#[case::other_resource(Box::new(set("resource", json!("https://other.example/mcp"))))]
#[case::no_jti(Box::new(without("jti")))]
#[case::number_jti(Box::new(set("jti", json!(7))))]
#[case::no_exp(Box::new(without("exp")))]
#[case::text_iat(Box::new(set("iat", json!("now"))))]
#[case::issued_ahead(Box::new(at("iat", 40)))]
#[case::lasts_too_long(Box::new(at("iat", -250)))]
#[case::no_iat_and_far_off(Box::new(|claims: &mut Value, now: i64| {
    claims.as_object_mut().unwrap().remove("iat");
    claims["exp"] = json!(now + 301);
}))]
#[case::missing_a_required_scope(Box::new(set("scope", json!("notes:write"))))]
#[case::scopes_not_text(Box::new(|claims: &mut Value, _| {
    claims.as_object_mut().unwrap().remove("scope");
    claims["scp"] = json!(["notes:read", 1]);
}))]
#[tokio::test]
async fn an_assertion_with_unacceptable_claims_is_refused(#[case] change: Change) {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    let config = trusting(&idp).required_scopes(["notes:read"]);
    let proxy = env.serve(env.builder().identity_assertion(config));
    let client_id = proxy.register().await;
    let mut claims = claims(&env, &idp, &client_id);
    change(&mut claims, now(&env));

    let answer = present(&proxy, &client_id, &assertion(&idp, &claims), &[]).await;

    assert_eq!(refused(&answer), invalid(), "{}", answer.body);
}

#[rstest]
#[case::not_a_jwt("not-a-jwt")]
#[case::four_parts("a.b.c.d")]
#[case::header_not_json("bm90LWpzb24.e30.c2ln")]
#[case::payload_not_json("eyJ0eXAiOiJvYXV0aC1pZC1qYWcrand0In0.bm90LWpzb24.c2ln")]
#[tokio::test]
async fn a_malformed_assertion_is_refused(#[case] assertion: &str) {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    let proxy = accepting(&env, &idp);
    let client_id = proxy.register().await;

    let answer = present(&proxy, &client_id, assertion, &[]).await;

    assert_eq!(refused(&answer), invalid());
}

#[rstest]
#[case::plain_jwt_type(false)]
#[case::signed_by_another_key(true)]
#[tokio::test]
async fn an_assertion_that_is_not_an_id_jag_from_the_issuer_is_refused(#[case] forged: bool) {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    let proxy = accepting(&env, &idp);
    let client_id = proxy.register().await;
    let claims = claims(&env, &idp, &client_id);
    let token = if forged {
        RsaKeyPair::generate(idp.key().id()).token_of_type(TYPE, &claims)
    } else {
        idp.key().token(&claims)
    };

    let answer = present(&proxy, &client_id, &token, &[]).await;

    assert_eq!(refused(&answer), invalid());
}

#[tokio::test]
async fn an_assertion_is_accepted_once() {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    let proxy = accepting(&env, &idp);
    let client_id = proxy.register().await;
    let token = assertion(&idp, &claims(&env, &idp, &client_id));

    let first = present(&proxy, &client_id, &token, &[]).await;
    let second = present(&proxy, &client_id, &token, &[]).await;

    assert_eq!(first.status, StatusCode::OK);
    assert_eq!(refused(&second), invalid());
}

#[tokio::test]
async fn an_assertion_presented_at_once_on_two_replicas_is_accepted_once() {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    let one = accepting(&env, &idp);
    let two = accepting(&env, &idp);
    let client_id = one.register().await;
    let token = assertion(&idp, &claims(&env, &idp, &client_id));

    let (a, b) = tokio::join!(
        present(&one, &client_id, &token, &[]),
        present(&two, &client_id, &token, &[]),
    );

    let mut statuses = [a.status, b.status];
    statuses.sort();
    assert_eq!(statuses, [StatusCode::OK, StatusCode::UNAUTHORIZED]);
}

#[tokio::test]
async fn an_assertion_another_client_presents_is_not_spent() {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    let proxy = accepting(&env, &idp);
    let (client_id, thief) = (proxy.register().await, proxy.register().await);
    let token = assertion(&idp, &claims(&env, &idp, &client_id));

    let stolen = present(&proxy, &thief, &token, &[]).await;
    let answer = present(&proxy, &client_id, &token, &[]).await;

    assert_eq!(refused(&stolen), invalid());
    assert_eq!(answer.status, StatusCode::OK, "{}", answer.body);
}

#[rstest]
#[case::the_issuer(None, BASE.to_owned())]
#[case::the_issuer_with_a_slash(None, format!("{BASE}/"))]
#[case::a_configured_audience(Some("https://notes.example"), "https://notes.example".to_owned())]
#[tokio::test]
async fn an_assertion_names_the_audience_the_proxy_expects(
    #[case] configured: Option<&str>,
    #[case] audience: String,
) {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    let mut config = trusting(&idp);
    if let Some(configured) = configured {
        config = config.audience(configured);
    }
    let proxy = env.serve(env.builder().identity_assertion(config));
    let client_id = proxy.register().await;
    let mut claims = claims(&env, &idp, &client_id);
    claims["aud"] = json!(audience);

    let answer = present(&proxy, &client_id, &assertion(&idp, &claims), &[]).await;

    assert_eq!(answer.status, StatusCode::OK, "{}", answer.body);
}

#[rstest]
#[case::the_assertions(json!({"scope": "a b"}), None, &[], "a b")]
#[case::scp_list(json!({"scp": ["a", "b"]}), None, &[], "a b")]
#[case::scp_text(json!({"scp": "a b"}), None, &[], "a b")]
#[case::none(json!({}), None, &[], "")]
#[case::within_the_valid_scopes(json!({"scope": "a b"}), Some(&["a"][..]), &[], "a")]
#[case::narrowed_by_the_request(json!({"scope": "a b c"}), None, &[("scope", "b")], "a b")]
#[tokio::test]
async fn a_token_carries_the_scopes_the_assertion_grants(
    #[case] scopes: Value,
    #[case] valid: Option<&[&str]>,
    #[case] request: &[(&str, &str)],
    #[case] granted: &str,
) {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    let mut builder = env.builder();
    if let Some(valid) = valid {
        builder = builder.valid_scopes(valid.iter().copied());
    }
    let config =
        trusting(&idp).required_scopes(granted.split_whitespace().take(1).map(str::to_owned));
    let proxy = env.serve(builder.identity_assertion(config));
    let scope = valid.map_or_else(|| "a b c".to_owned(), |valid| valid.join(" "));
    let metadata = json!({"redirect_uris": ["http://localhost:3000/callback"], "scope": scope});
    let client_id = proxy
        .register_with(&metadata.to_string())
        .await
        .text("client_id");
    let mut claims = claims(&env, &idp, &client_id);
    claims.as_object_mut().unwrap().remove("scope");
    claims
        .as_object_mut()
        .unwrap()
        .extend(scopes.as_object().unwrap().clone());

    let answer = present(&proxy, &client_id, &assertion(&idp, &claims), request).await;

    assert_eq!(answer.text("scope"), granted, "{}", answer.body);
    assert_eq!(answer.status, StatusCode::OK);
}

#[tokio::test]
async fn an_assertion_expires_by_the_proxies_clock() {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    let proxy = accepting(&env, &idp);
    let client_id = proxy.register().await;
    let token = assertion(&idp, &claims(&env, &idp, &client_id));
    env.clock.advance(Duration::from_secs(61));

    let answer = present(&proxy, &client_id, &token, &[]).await;

    assert_eq!(refused(&answer), invalid());
}

#[tokio::test]
async fn only_confidential_clients_present_assertions_by_default() {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    let config = trusting(&idp).public_clients(false);
    let proxy = env.serve(env.builder().identity_assertion(config));
    let client_id = proxy.register().await;

    let answer = present(
        &proxy,
        &client_id,
        &assertion(&idp, &claims(&env, &idp, &client_id)),
        &[],
    )
    .await;

    assert_eq!(answer.text("error"), "unauthorized_client");
}

#[tokio::test]
async fn a_proxy_without_identity_assertion_refuses_the_grant() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let client_id = proxy.register().await;

    let answer = present(&proxy, &client_id, "x", &[]).await;

    assert_eq!(answer.text("error"), "unsupported_grant_type");
}

#[tokio::test]
async fn the_grant_is_advertised() {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    let proxy = accepting(&env, &idp);

    let metadata = proxy.get("/.well-known/oauth-authorization-server").await;

    let advertised = metadata.json()["grant_types_supported"].clone();
    assert!(
        advertised
            .as_array()
            .unwrap()
            .contains(&json!(JWT_BEARER_GRANT_TYPE))
    );
}

/// A discovery document for the fake upstream that names `idp`'s keys.
fn discovery(env: &Env, idp: &FakeIdp) -> String {
    let upstream = &env.upstream;
    let document = json!({
        "issuer": upstream.issuer(),
        "authorization_endpoint": upstream.endpoint("/authorize"),
        "token_endpoint": upstream.endpoint("/token"),
        "jwks_uri": idp.jwks_uri(),
        "response_types_supported": ["code"],
        "subject_types_supported": ["public"],
        "id_token_signing_alg_values_supported": ["RS256"],
    });
    document.to_string()
}

#[tokio::test]
async fn an_issuers_keys_are_discovered_and_a_failure_waits_thirty_seconds() {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    let issuer = env.upstream.issuer();
    let config = IdentityAssertion::new([issuer.clone()])
        .public_clients(true)
        .http_client(reqwest::Client::new());
    let proxy = env.serve(env.builder().identity_assertion(config));
    let client_id = proxy.register().await;
    let token = |jti: &str| {
        let mut claims = claims(&env, &idp, &client_id);
        claims["iss"] = json!(issuer);
        claims["jti"] = json!(jti);
        assertion(&idp, &claims)
    };
    env.upstream
        .script(|s| s.discovery = Some((500, String::new())));
    let failed = present(&proxy, &client_id, &token("one"), &[]).await;
    env.upstream
        .script(|s| s.discovery = Some((200, discovery(&env, &idp))));

    let backing_off = present(&proxy, &client_id, &token("two"), &[]).await;
    env.clock.advance(Duration::from_secs(30));
    let discovered = present(&proxy, &client_id, &token("three"), &[]).await;
    let cached = present(&proxy, &client_id, &token("four"), &[]).await;

    assert_eq!(
        (refused(&failed), refused(&backing_off)),
        (invalid(), invalid())
    );
    assert_eq!(
        (discovered.status, cached.status),
        (StatusCode::OK, StatusCode::OK),
        "{}",
        discovered.body
    );
    assert_eq!(env.upstream.discovery_requests(), 2);
}

#[tokio::test]
async fn an_issuer_can_sign_with_its_own_algorithm() {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    let config = trusting(&idp)
        .algorithm(Algorithm::ES256)
        .issuer_algorithm(idp.url(), Algorithm::RS256)
        .access_token_expiry(Duration::from_secs(60));
    let proxy = env.serve(env.builder().identity_assertion(config));
    let client_id = proxy.register().await;

    let answer = present(
        &proxy,
        &client_id,
        &assertion(&idp, &claims(&env, &idp, &client_id)),
        &[],
    )
    .await;

    assert_eq!(answer.json()["expires_in"], json!(60), "{}", answer.body);
}

#[tokio::test]
async fn a_revoked_token_is_refused() {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    let proxy = accepting(&env, &idp);
    let client_id = proxy.register().await;
    let answer = present(
        &proxy,
        &client_id,
        &assertion(&idp, &claims(&env, &idp, &client_id)),
        &[],
    )
    .await;
    let token = answer.text("access_token");

    let revoked = proxy
        .post(
            "/revoke",
            &[("token", token.as_str()), ("client_id", client_id.as_str())],
        )
        .await;

    assert_eq!(revoked.status, StatusCode::OK, "{}", revoked.body);
    assert_eq!(proxy.verify(&token).await, "refused");
    assert_eq!(env.upstream.revoked(), Vec::<String>::new());
}

#[tokio::test]
async fn a_proxy_that_stopped_accepting_assertions_refuses_their_tokens() {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    let accepting = accepting(&env, &idp);
    let client_id = accepting.register().await;
    let answer = present(
        &accepting,
        &client_id,
        &assertion(&idp, &claims(&env, &idp, &client_id)),
        &[],
    )
    .await;

    let plain = env.serve(env.builder());

    assert_eq!(plain.verify(&answer.text("access_token")).await, "refused");
}

#[rstest]
#[case::no_issuers(IdentityAssertion::new(Vec::<String>::new()), "at least one trusted issuer")]
#[case::blank_issuer(IdentityAssertion::new([" "]), "must not be blank")]
#[case::zero_expiry(IdentityAssertion::new(["https://idp.example"]).access_token_expiry(Duration::ZERO), "must be positive")]
#[case::symmetric(IdentityAssertion::new(["https://idp.example"]).algorithm(Algorithm::HS256), "must be asymmetric")]
#[case::symmetric_for_one(IdentityAssertion::new(["https://idp.example"]).issuer_algorithm("https://idp.example", Algorithm::HS512), "must be asymmetric")]
#[tokio::test]
async fn the_proxy_refuses_an_assertion_configuration_it_cannot_use(
    #[case] config: IdentityAssertion,
    #[case] message: &str,
) {
    let env = Env::start().await;

    let error = env
        .builder()
        .identity_assertion(config)
        .build()
        .unwrap_err();

    assert!(error.to_string().contains(message), "{error}");
}

/// A proxy that accepts `idp`'s assertions, on a store that can fail.
fn faulty<'a>(env: &'a Env, idp: &FakeIdp) -> (Proxy<'a>, FaultyStore) {
    let store = FaultyStore::new(env.store.clone());
    let builder: OAuthProxyBuilder = env
        .builder()
        .store(fastmcp::store::AnyStore::new(store.clone()))
        .identity_assertion(trusting(idp));
    (env.serve(builder), store)
}

#[rstest]
#[case::recording_the_jti("put_if_absent", "mcp-id-jag-jtis")]
#[tokio::test]
async fn a_store_that_fails_during_the_exchange_fails_it(
    #[case] operation: &'static str,
    #[case] collection: &str,
) {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    let (proxy, store) = faulty(&env, &idp);
    let client_id = proxy.register().await;
    store.fault(operation, collection, 0, Fault::Fail);

    let answer = present(
        &proxy,
        &client_id,
        &assertion(&idp, &claims(&env, &idp, &client_id)),
        &[],
    )
    .await;

    assert_eq!(
        answer.status,
        StatusCode::INTERNAL_SERVER_ERROR,
        "{}",
        answer.body
    );
}

#[rstest]
#[case::checking_revocation("get", "unavailable")]
#[tokio::test]
async fn a_store_that_fails_while_checking_a_token_makes_it_unavailable(
    #[case] operation: &'static str,
    #[case] outcome: &str,
) {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    let (proxy, store) = faulty(&env, &idp);
    let client_id = proxy.register().await;
    let answer = present(
        &proxy,
        &client_id,
        &assertion(&idp, &claims(&env, &idp, &client_id)),
        &[],
    )
    .await;
    store.fault(operation, "mcp-revoked-id-jag-tokens", 0, Fault::Fail);

    assert_eq!(proxy.verify(&answer.text("access_token")).await, outcome);
}

#[tokio::test]
async fn a_store_that_fails_while_revoking_fails_the_revocation() {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    let (proxy, store) = faulty(&env, &idp);
    let client_id = proxy.register().await;
    let answer = present(
        &proxy,
        &client_id,
        &assertion(&idp, &claims(&env, &idp, &client_id)),
        &[],
    )
    .await;
    store.fault("put", "mcp-revoked-id-jag-tokens", 0, Fault::Fail);
    let token = answer.text("access_token");

    let revoked = proxy
        .post(
            "/revoke",
            &[("token", token.as_str()), ("client_id", client_id.as_str())],
        )
        .await;

    assert_eq!(
        revoked.status,
        StatusCode::INTERNAL_SERVER_ERROR,
        "{}",
        revoked.body
    );
}

#[tokio::test]
async fn an_issuer_whose_document_names_no_keys_is_refused() {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    let issuer = env.upstream.issuer();
    let mut document: Value = serde_json::from_str(&discovery(&env, &idp)).unwrap();
    document.as_object_mut().unwrap().remove("jwks_uri");
    env.upstream
        .script(|s| s.discovery = Some((200, document.to_string())));
    let config = IdentityAssertion::new([issuer.clone()]).public_clients(true);
    let proxy = env.serve(env.builder().identity_assertion(config));
    let client_id = proxy.register().await;
    let mut claims = claims(&env, &idp, &client_id);
    claims["iss"] = json!(issuer);

    let answer = present(&proxy, &client_id, &assertion(&idp, &claims), &[]).await;

    assert_eq!(refused(&answer), invalid());
}
