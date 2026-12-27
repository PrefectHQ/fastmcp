//! Failures: a store, the upstream provider, or its verifier failing, and
//! answers from the provider that do not hold tokens.

use std::{
    collections::HashMap,
    sync::{Arc, Mutex},
    time::Duration,
};

use axum::http::StatusCode;
use fastmcp::store::{AnyStore, Store, StoreError, Ttl};
use fastmcp_oauth::UpstreamAuthMethod;
use rstest::rstest;
use serde_json::{Map, Value};

use crate::support::{Env, Proxy, RESOURCE};

/// What a [`FaultyStore`] does in place of an operation.
#[derive(Clone, Copy, Debug)]
pub(crate) enum Fault {
    /// Fails.
    Fail,
    /// Does nothing: a get finds nothing, a delete removes nothing, and a
    /// put writes nothing, as when another request got there first.
    Lose,
}

/// A store that, for an operation on a collection a test names, lets a
/// number of calls through and then does what the fault says.
#[derive(Clone, Debug)]
pub(crate) struct FaultyStore {
    inner: AnyStore,
    faults: Arc<Mutex<HashMap<Operation, (usize, Fault)>>>,
}

/// An operation and the collection it is on.
type Operation = (&'static str, String);

impl FaultyStore {
    pub(crate) fn new(inner: AnyStore) -> Self {
        Self {
            inner,
            faults: Arc::default(),
        }
    }

    /// Makes `operation` on `collection` do `fault` after `after` calls.
    pub(crate) fn fault(
        &self,
        operation: &'static str,
        collection: &str,
        after: usize,
        fault: Fault,
    ) {
        let mut faults = self.faults.lock().unwrap();
        faults.insert((operation, collection.to_owned()), (after, fault));
    }

    fn fail(&self, operation: &'static str, collection: &str) {
        self.fault(operation, collection, 0, Fault::Fail);
    }

    /// The fault for this call, if any.
    fn check(&self, operation: &'static str, collection: &str) -> Result<Option<()>, StoreError> {
        let mut faults = self.faults.lock().unwrap();
        let Some((after, fault)) = faults.get_mut(&(operation, collection.to_owned())) else {
            return Ok(None);
        };
        if *after > 0 {
            *after -= 1;
            return Ok(None);
        }
        match fault {
            Fault::Fail => Err(StoreError::Backend("the store is down".into())),
            Fault::Lose => Ok(Some(())),
        }
    }
}

impl Store for FaultyStore {
    async fn get(
        &self,
        collection: &str,
        key: &str,
    ) -> Result<Option<Map<String, Value>>, StoreError> {
        if self.check("get", collection)?.is_some() {
            return Ok(None);
        }
        self.inner.get(collection, key).await
    }

    async fn put(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> Result<(), StoreError> {
        if self.check("put", collection)?.is_some() {
            return Ok(());
        }
        self.inner.put(collection, key, value, ttl).await
    }

    async fn delete(&self, collection: &str, key: &str) -> Result<bool, StoreError> {
        if self.check("delete", collection)?.is_some() {
            return Ok(false);
        }
        self.inner.delete(collection, key).await
    }

    async fn put_if_absent(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> Result<bool, StoreError> {
        if self.check("put_if_absent", collection)?.is_some() {
            return Ok(false);
        }
        self.inner.put_if_absent(collection, key, value, ttl).await
    }

    async fn put_if_present(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> Result<bool, StoreError> {
        self.inner.put_if_present(collection, key, value, ttl).await
    }
}

/// What a faulty store's `put_if_absent` reports for each fault.
#[rstest]
#[case::none(None, Some(true))]
#[case::lose(Some(Fault::Lose), Some(false))]
#[case::fail(Some(Fault::Fail), None)]
#[tokio::test]
async fn a_faulty_store_claims_a_key_as_the_fault_says(
    #[case] fault: Option<Fault>,
    #[case] want: Option<bool>,
) {
    let store = FaultyStore::new(AnyStore::new(fastmcp::store::MemoryStore::new()));
    if let Some(fault) = fault {
        store.fault("put_if_absent", "c", 0, fault);
    }
    assert!(
        !store
            .put_if_present("c", "k", Map::new(), Ttl::Never)
            .await
            .unwrap()
    );
    let got = store.put_if_absent("c", "k", Map::new(), Ttl::Never).await;
    assert_eq!(got.ok(), want);
}

/// A proxy over a store that fails as the test says.
fn failing(env: &Env) -> (Proxy<'_>, FaultyStore) {
    let store = FaultyStore::new(env.store.clone());
    let proxy = env.serve(
        env.builder()
            .store(store.clone())
            .access_token_expiry(Duration::from_secs(7200)),
    );
    (proxy, store)
}

#[tokio::test]
async fn a_verifier_that_cannot_tell_makes_the_token_unavailable() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (_, tokens) = proxy.login().await;
    env.upstream.fail_verifier();

    assert_eq!(
        proxy.verify(&tokens.text("access_token")).await,
        "unavailable"
    );
}

#[rstest]
#[case::mapping("mcp-jti-mappings")]
#[case::grant("mcp-upstream-tokens")]
#[case::ended("mcp-ended-grants")]
#[tokio::test]
async fn a_store_that_fails_makes_the_token_unavailable(#[case] collection: &str) {
    let env = Env::start().await;
    let (proxy, store) = failing(&env);
    let (_, tokens) = proxy.login().await;
    store.fail("get", collection);

    assert_eq!(
        proxy.verify(&tokens.text("access_token")).await,
        "unavailable"
    );
}

#[rstest]
#[case::reading_the_transaction("get", "mcp-oauth-transactions")]
#[case::reading_the_client("get", "mcp-oauth-proxy-clients")]
#[case::storing_the_code("put", "mcp-authorization-codes")]
#[tokio::test]
async fn a_store_that_fails_in_the_callback_shows_a_fixed_message(
    #[case] operation: &'static str,
    #[case] collection: &str,
) {
    let env = Env::start().await;
    let (proxy, store) = failing(&env);
    let client_id = proxy.register().await;
    let location = proxy.upstream_location(&client_id).await;
    store.fail(operation, collection);

    let answer = proxy.get(&env.upstream.approve(&location)).await;

    assert_eq!(
        (
            answer.status,
            answer
                .body
                .contains("Internal server error during OAuth callback")
        ),
        (StatusCode::INTERNAL_SERVER_ERROR, true)
    );
}

#[rstest]
#[case::ending_the_transaction("delete", "mcp-oauth-transactions")]
#[case::reading_the_client("get", "mcp-oauth-proxy-clients")]
#[tokio::test]
async fn a_store_that_fails_on_an_upstream_error_shows_a_fixed_message(
    #[case] operation: &'static str,
    #[case] collection: &str,
) {
    let env = Env::start().await;
    let (proxy, store) = failing(&env);
    let client_id = proxy.register().await;
    let location = url::Url::parse(&proxy.upstream_location(&client_id).await).unwrap();
    let state = location
        .query_pairs()
        .find(|(k, _)| k == "state")
        .unwrap()
        .1
        .into_owned();
    store.fail(operation, collection);

    let answer = proxy
        .get(&format!("/auth/callback?error=denied&state={state}"))
        .await;

    assert_eq!(answer.status, StatusCode::INTERNAL_SERVER_ERROR);
}

#[rstest]
#[case::refresh_record("get", "mcp-rotated-refresh-tokens")]
#[case::grant("get", "mcp-upstream-tokens")]
#[tokio::test]
async fn a_store_that_fails_while_refreshing_fails_the_request(
    #[case] operation: &'static str,
    #[case] collection: &str,
) {
    let env = Env::start().await;
    let (proxy, store) = failing(&env);
    let (client_id, tokens) = proxy.login().await;
    let old = tokens.text("refresh_token");
    proxy.refresh(&client_id, &old).await;
    env.clock.advance(Duration::from_secs(61));
    store.fail(operation, collection);

    let answer = proxy.refresh(&client_id, &old).await;

    assert_eq!(answer.status, StatusCode::INTERNAL_SERVER_ERROR);
}

#[tokio::test]
async fn a_store_that_fails_while_a_request_refreshes_refuses_the_token() {
    let env = Env::start().await;
    let (proxy, store) = failing(&env);
    let (_, tokens) = proxy.login().await;
    env.clock.advance(Duration::from_secs(3601));
    store.fail("put", "mcp-upstream-tokens");

    assert_eq!(proxy.verify(&tokens.text("access_token")).await, "refused");
}

#[tokio::test]
async fn a_store_that_fails_to_register_fails_the_registration() {
    let env = Env::start().await;
    let (proxy, store) = failing(&env);
    store.fail("put", "mcp-oauth-proxy-clients");

    let answer = proxy
        .register_with(r#"{"redirect_uris": ["http://localhost:3000/cb"]}"#)
        .await;

    assert_eq!(answer.status, StatusCode::INTERNAL_SERVER_ERROR);
}

#[rstest]
#[case::server_error(500, "{}")]
#[case::not_json(200, "nope")]
#[case::not_an_object(200, "[1]")]
#[case::oauth_error(400, r#"{"error": "invalid_grant"}"#)]
#[case::client_error_without_oauth_error(400, "{}")]
#[case::oauth_error_not_text(400, r#"{"error": 5}"#)]
#[case::no_access_token(200, r#"{"token_type": "Bearer"}"#)]
#[tokio::test]
async fn an_upstream_answer_without_tokens_fails_the_callback(
    #[case] status: u16,
    #[case] body: &str,
) {
    let env = Env::start().await;
    env.upstream
        .script(|s| s.code_answer = Some((status, body.to_owned())));
    let proxy = env.serve(env.builder());
    let client_id = proxy.register().await;

    let answer = proxy.callback(&client_id).await;

    assert_eq!(answer.status, StatusCode::INTERNAL_SERVER_ERROR);
}

#[tokio::test]
async fn an_upstream_answer_over_a_mebibyte_fails_the_callback() {
    let env = Env::start().await;
    let body = format!(r#"{{"access_token": "{}"}}"#, "a".repeat(1 << 20));
    env.upstream.script(|s| s.code_answer = Some((200, body)));
    let proxy = env.serve(env.builder());
    let client_id = proxy.register().await;

    let answer = proxy.callback(&client_id).await;

    assert_eq!(answer.status, StatusCode::INTERNAL_SERVER_ERROR);
}

#[tokio::test]
async fn an_unreachable_upstream_fails_the_callback() {
    let env = Env::start().await;
    let builder = fastmcp_oauth::OAuthProxy::builder(
        env.upstream.endpoint("/authorize"),
        "http://127.0.0.1:1/token",
        "upstream-client",
        env.upstream.verifier(),
        crate::support::BASE,
    )
    .upstream_client_secret("s")
    .store(env.store.clone())
    .consent(fastmcp_oauth::Consent::Disabled)
    .insecure_allow_any_client_redirect_uri(true);
    let proxy = env.serve(builder);
    let client_id = proxy.register().await;

    let answer = proxy.callback(&client_id).await;

    assert_eq!(answer.status, StatusCode::INTERNAL_SERVER_ERROR);
}

#[rstest]
#[case::basic(Some("upstream-secret"), None, true, false, false)]
#[case::post(
    Some("upstream-secret"),
    Some(UpstreamAuthMethod::ClientSecretPost),
    false,
    true,
    true
)]
#[case::public(None, None, false, false, true)]
#[tokio::test]
async fn the_proxy_authenticates_upstream_with_its_method(
    #[case] secret: Option<&str>,
    #[case] method: Option<UpstreamAuthMethod>,
    #[case] basic: bool,
    #[case] secret_in_form: bool,
    #[case] client_id_in_form: bool,
) {
    let env = Env::start().await;
    let upstream = &env.upstream;
    let mut builder = fastmcp_oauth::OAuthProxy::builder(
        upstream.endpoint("/authorize"),
        upstream.endpoint("/token"),
        "upstream-client",
        upstream.verifier(),
        crate::support::BASE,
    )
    .upstream_revocation_endpoint(upstream.endpoint("/revoke"))
    .jwt_signing_key_bytes(crate::support::SIGNING_KEY)
    .store(env.store.clone())
    .consent(fastmcp_oauth::Consent::Disabled)
    .insecure_allow_any_client_redirect_uri(true);
    if let Some(secret) = secret {
        builder = builder.upstream_client_secret(secret);
    }
    if let Some(method) = method {
        builder = builder.upstream_auth_method(method);
    }
    let proxy = env.serve(builder);

    let (client_id, tokens) = proxy.login().await;
    let access = tokens.text("access_token");
    proxy
        .post(
            "/revoke",
            &[
                ("token", access.as_str()),
                ("client_id", client_id.as_str()),
            ],
        )
        .await;
    let request = &env.upstream.token_requests("authorization_code")[0];

    assert_eq!(
        (
            request.contains_key("authorization"),
            request.contains_key("client_secret"),
            request.contains_key("client_id"),
            env.upstream.revoked().len(),
        ),
        (basic, secret_in_form, client_id_in_form, 1)
    );
}

#[tokio::test]
async fn a_failed_upstream_revocation_still_revokes_the_proxy_token() {
    let env = Env::start().await;
    let builder = env
        .builder()
        .upstream_revocation_endpoint("http://127.0.0.1:1/revoke");
    let proxy = env.serve(builder);
    let (client_id, tokens) = proxy.login().await;
    let access = tokens.text("access_token");

    let answer = proxy
        .post(
            "/revoke",
            &[
                ("token", access.as_str()),
                ("client_id", client_id.as_str()),
            ],
        )
        .await;

    assert_eq!(
        (answer.status, proxy.verify(&access).await),
        (StatusCode::OK, "refused".to_owned())
    );
}

#[tokio::test]
async fn the_resource_is_the_mcp_endpoint() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());

    assert_eq!(
        fastmcp::auth::AuthProvider::resource_url(&proxy.oauth, "/mcp").as_deref(),
        Some(RESOURCE)
    );
}

#[tokio::test]
async fn an_upstream_error_whose_transaction_another_request_ended_is_refused() {
    let env = Env::start().await;
    let (proxy, store) = failing(&env);
    let client_id = proxy.register().await;
    let location = url::Url::parse(&proxy.upstream_location(&client_id).await).unwrap();
    let state = location
        .query_pairs()
        .find(|(k, _)| k == "state")
        .unwrap()
        .1
        .into_owned();
    store.fault("delete", "mcp-oauth-transactions", 0, Fault::Lose);

    let answer = proxy
        .get(&format!("/auth/callback?error=denied&state={state}"))
        .await;

    assert_eq!(
        (answer.status, answer.header("location")),
        (StatusCode::BAD_REQUEST, "")
    );
}

#[tokio::test]
async fn a_callback_whose_transaction_another_callback_ended_issues_no_code() {
    let env = Env::start().await;
    let (proxy, store) = failing(&env);
    let client_id = proxy.register().await;
    store.fault("delete", "mcp-oauth-transactions", 0, Fault::Lose);

    let answer = proxy.callback(&client_id).await;

    assert_eq!(
        (answer.status, answer.header("location")),
        (StatusCode::BAD_REQUEST, "")
    );
}

#[tokio::test]
async fn a_code_another_request_redeemed_first_is_refused() {
    let env = Env::start().await;
    let (proxy, store) = failing(&env);
    let client_id = proxy.register().await;
    let code = proxy.code(&client_id).await;
    store.fault("delete", "mcp-authorization-codes", 0, Fault::Lose);

    let answer = proxy.exchange(&client_id, &code).await;

    assert_eq!(
        answer.text("error_description"),
        "Authorization code already used"
    );
}

#[tokio::test]
async fn a_code_another_request_redeemed_while_this_one_checked_it_is_refused() {
    let env = Env::start().await;
    let (proxy, store) = failing(&env);
    let client_id = proxy.register().await;
    let code = proxy.code(&client_id).await;
    store.fault("get", "mcp-authorization-codes", 1, Fault::Lose);

    let answer = proxy.exchange(&client_id, &code).await;

    assert_eq!(
        answer.text("error_description"),
        "Authorization code not found"
    );
}

#[tokio::test]
async fn a_refresh_token_whose_mapping_is_gone_is_refused() {
    let env = Env::start().await;
    let (proxy, store) = failing(&env);
    let (client_id, tokens) = proxy.login().await;
    store.fault("get", "mcp-jti-mappings", 0, Fault::Lose);

    let answer = proxy
        .refresh(&client_id, &tokens.text("refresh_token"))
        .await;

    assert_eq!(
        answer.text("error_description"),
        "Refresh token mapping not found"
    );
}

#[tokio::test]
async fn a_request_whose_grant_is_gone_under_the_lock_refreshes_the_grant_it_read() {
    let env = Env::start().await;
    let (proxy, store) = failing(&env);
    let (_, tokens) = proxy.login().await;
    env.clock.advance(Duration::from_secs(3601));
    store.fault("get", "mcp-upstream-tokens", 1, Fault::Lose);

    assert_eq!(
        proxy.verify(&tokens.text("access_token")).await,
        crate::upstream::SUBJECT
    );
}

#[tokio::test]
async fn a_refresh_token_another_request_rotated_first_is_refused() {
    let env = Env::start().await;
    let (proxy, store) = failing(&env);
    let (client_id, tokens) = proxy.login().await;
    store.fault("delete", "mcp-refresh-tokens", 0, Fault::Lose);

    let answer = proxy
        .refresh(&client_id, &tokens.text("refresh_token"))
        .await;

    assert_eq!(
        answer.text("error_description"),
        "Refresh token already used"
    );
}

#[tokio::test]
async fn a_store_that_fails_after_a_request_reads_the_grant_refuses_the_token() {
    let env = Env::start().await;
    let (proxy, store) = failing(&env);
    let (_, tokens) = proxy.login().await;
    env.clock.advance(Duration::from_secs(3601));
    store.fault("get", "mcp-upstream-tokens", 1, Fault::Fail);

    assert_eq!(proxy.verify(&tokens.text("access_token")).await, "refused");
}

#[tokio::test]
async fn a_verifier_that_fails_on_the_refreshed_token_makes_it_unavailable() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder().access_token_expiry(Duration::from_secs(7200)));
    let (_, tokens) = proxy.login().await;
    env.clock.advance(Duration::from_secs(3601));
    env.upstream.fail_verifier_for_live_tokens();

    assert_eq!(
        proxy.verify(&tokens.text("access_token")).await,
        "unavailable"
    );
}

#[tokio::test]
async fn a_client_id_and_secret_that_are_not_latin_1_fail_the_callback() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder().upstream_client_secret("secret-\u{2713}"));
    let client_id = proxy.register().await;

    let answer = proxy.callback(&client_id).await;

    assert_eq!(answer.status, StatusCode::INTERNAL_SERVER_ERROR);
}
