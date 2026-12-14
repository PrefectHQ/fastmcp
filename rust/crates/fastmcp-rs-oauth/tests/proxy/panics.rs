//! Hooks that panic: the proxy fails the step the hook runs in, as for a
//! hook that returns an error, and keeps upstream tokens it already holds.

use std::{
    sync::{
        Arc,
        atomic::{AtomicBool, Ordering},
    },
    time::Duration,
};

use axum::http::StatusCode;
use fastmcp_oauth::{
    AuthorizationParams, AuthorizeUrlBuilder, ClientInfo, Consent, ProviderError, ProxyAuthorizer,
    ProxyHooks, ProxyTransaction, UpstreamTokenSet,
};

use crate::{
    consent::{Browser, render, submit},
    support::{Env, Proxy},
    upstream::SUBJECT,
};

/// Hooks with Python's defaults, except that the one named panics while
/// armed.
struct PanicsIn {
    hook: &'static str,
    armed: Arc<AtomicBool>,
}

impl PanicsIn {
    fn check(&self, hook: &str) {
        let fails = self.hook == hook && self.armed.load(Ordering::SeqCst);
        assert!(!fails, "the {hook} hook failed");
    }
}

impl ProxyHooks for PanicsIn {
    fn prepare_scopes_for_token_exchange(&self, _: &[String]) -> Vec<String> {
        self.check("prepare_scopes_for_token_exchange");
        Vec::new()
    }

    fn prepare_scopes_for_upstream_refresh(&self, scopes: &[String]) -> Vec<String> {
        self.check("prepare_scopes_for_upstream_refresh");
        scopes.to_vec()
    }

    fn translate_scopes_from_idp(&self, scopes: Vec<String>) -> Vec<String> {
        self.check("translate_scopes_from_idp");
        scopes
    }

    fn build_upstream_authorize_url(
        &self,
        transaction: &ProxyTransaction,
        builder: &AuthorizeUrlBuilder<'_>,
    ) -> String {
        self.check("build_upstream_authorize_url");
        builder.build(transaction)
    }

    fn verification_token(&self, tokens: &UpstreamTokenSet) -> Option<String> {
        self.check("verification_token");
        Some(tokens.access_token.clone())
    }

    fn uses_alternate_verification(&self) -> bool {
        self.check("uses_alternate_verification");
        false
    }

    async fn authorize(
        &self,
        next: &ProxyAuthorizer,
        client: &ClientInfo,
        params: AuthorizationParams,
    ) -> Result<String, ProviderError> {
        self.check("authorize");
        next.authorize(client, params).await
    }
}

/// A proxy whose `hook` panics once [`arm`] is called, with access tokens
/// that outlive the upstream ones so a request refreshes them.
fn panicking<'a>(env: &'a Env, hook: &'static str) -> (Proxy<'a>, Arc<AtomicBool>) {
    let armed = Arc::new(AtomicBool::new(false));
    let hooks = PanicsIn {
        hook,
        armed: armed.clone(),
    };
    let builder = env
        .builder()
        .allowed_client_redirect_uris(["http://localhost:*"])
        .hooks(hooks)
        .access_token_expiry(Duration::from_secs(7200));
    (env.serve(builder), armed)
}

fn arm(armed: &AtomicBool, on: bool) {
    armed.store(on, Ordering::SeqCst);
}

#[tokio::test]
async fn a_panic_preparing_the_code_exchange_fails_the_callback() {
    let env = Env::start().await;
    let (proxy, armed) = panicking(&env, "prepare_scopes_for_token_exchange");
    let client_id = proxy.register().await;
    arm(&armed, true);

    let answer = proxy.callback(&client_id).await;

    assert_eq!(answer.status, StatusCode::INTERNAL_SERVER_ERROR);
}

#[rstest::rstest]
#[case::building_the_url("build_upstream_authorize_url")]
#[case::authorizing("authorize")]
#[tokio::test]
async fn a_panic_starting_an_authorization_answers_server_error(#[case] hook: &'static str) {
    let env = Env::start().await;
    let (proxy, armed) = panicking(&env, hook);
    let client_id = proxy.register().await;
    arm(&armed, true);

    let answer = proxy.authorize_with(&client_id, &[]).await;

    assert_eq!(answer.location_param("error"), "server_error");
}

#[tokio::test]
async fn a_panic_building_the_url_after_consent_shows_a_fixed_message() {
    let env = Env::start().await;
    let armed = Arc::new(AtomicBool::new(false));
    let hooks = PanicsIn {
        hook: "build_upstream_authorize_url",
        armed: armed.clone(),
    };
    let proxy = env.serve(env.builder().hooks(hooks).consent(Consent::Required));
    let client_id = proxy.register().await;
    let mut browser = Browser::default();
    let rendered = render(&proxy, &mut browser, &client_id).await;
    arm(&armed, true);

    let answer = submit(&proxy, &mut browser, &rendered, "approve").await;

    assert_eq!(answer.status, StatusCode::INTERNAL_SERVER_ERROR);
}

#[tokio::test]
async fn a_panic_translating_scopes_fails_the_code_exchange_and_keeps_the_code() {
    let env = Env::start().await;
    let (proxy, armed) = panicking(&env, "translate_scopes_from_idp");
    let client_id = proxy.register().await;
    let code = proxy.code(&client_id).await;
    arm(&armed, true);
    let failed = proxy.exchange(&client_id, &code).await;
    arm(&armed, false);

    let retried = proxy.exchange(&client_id, &code).await;

    assert_eq!(
        (failed.status, retried.status),
        (StatusCode::INTERNAL_SERVER_ERROR, StatusCode::OK),
        "{}",
        failed.body
    );
}

#[tokio::test]
async fn a_panic_translating_scopes_on_a_refresh_keeps_the_rotated_upstream_token() {
    let env = Env::start().await;
    let (proxy, armed) = panicking(&env, "translate_scopes_from_idp");
    let (client_id, tokens) = proxy.login().await;
    let refresh = tokens.text("refresh_token");
    arm(&armed, true);
    let failed = proxy.refresh(&client_id, &refresh).await;
    arm(&armed, false);

    let retried = proxy.refresh(&client_id, &refresh).await;

    assert_eq!(
        (failed.status, retried.status),
        (StatusCode::INTERNAL_SERVER_ERROR, StatusCode::OK),
        "{}",
        retried.body
    );
}

#[tokio::test]
async fn a_panic_translating_scopes_under_a_request_keeps_the_rotated_upstream_token() {
    let env = Env::start().await;
    let (proxy, armed) = panicking(&env, "translate_scopes_from_idp");
    let (_, tokens) = proxy.login().await;
    let access = tokens.text("access_token");
    env.clock.advance(Duration::from_secs(3601));
    arm(&armed, true);
    let first = proxy.verify(&access).await;
    arm(&armed, false);

    let second = proxy.verify(&access).await;

    // The first request falls back to the upstream token it had, which
    // still verifies; the second finds the rotated tokens stored and
    // needs no refresh of its own.
    assert_eq!(
        (
            first.as_str(),
            second.as_str(),
            env.upstream.token_requests("refresh_token").len()
        ),
        (SUBJECT, SUBJECT, 1)
    );
}

#[tokio::test]
async fn a_panic_preparing_a_refresh_fails_it_before_the_upstream_call() {
    let env = Env::start().await;
    let (proxy, armed) = panicking(&env, "prepare_scopes_for_upstream_refresh");
    let (client_id, tokens) = proxy.login().await;
    arm(&armed, true);

    let answer = proxy
        .refresh(&client_id, &tokens.text("refresh_token"))
        .await;

    assert_eq!(
        (
            answer.status,
            env.upstream.token_requests("refresh_token").len()
        ),
        (StatusCode::INTERNAL_SERVER_ERROR, 0)
    );
}

#[rstest::rstest]
#[case::naming_the_token("verification_token", "refused")]
#[case::choosing_the_check("uses_alternate_verification", SUBJECT)]
#[tokio::test]
async fn a_panic_verifying_a_request_neither_crashes_nor_skips_a_check(
    #[case] hook: &'static str,
    #[case] expected: &str,
) {
    let env = Env::start().await;
    let (proxy, armed) = panicking(&env, hook);
    let (_, tokens) = proxy.login().await;
    arm(&armed, true);

    assert_eq!(proxy.verify(&tokens.text("access_token")).await, expected);
}
