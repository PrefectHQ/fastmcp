//! The lifetimes of the proxy's tokens, from the upstream token response
//! and the proxy's options, held to what a store accepts.

use std::time::Duration;

use fastmcp_oauth::OAuthProxyBuilder;
use rstest::rstest;
use serde_json::{Value, json};

use crate::support::{Env, claims_of};

fn same(builder: OAuthProxyBuilder) -> OAuthProxyBuilder {
    builder
}

fn access_two_hours(builder: OAuthProxyBuilder) -> OAuthProxyBuilder {
    builder.access_token_expiry(Duration::from_secs(7200))
}

fn fallback_ten_minutes(builder: OAuthProxyBuilder) -> OAuthProxyBuilder {
    builder.fallback_access_token_expiry(Duration::from_secs(600))
}

#[rstest]
#[case::given(Some(json!(1800)), true, same, 1800)]
#[case::given_as_text(Some(json!("1800")), true, same, 1800)]
#[case::missing_with_refresh(None, true, same, 3600)]
#[case::missing_without_refresh(None, false, same, 365 * 24 * 3600)]
#[case::fallback(None, true, fallback_ten_minutes, 600)]
#[case::huge(Some(json!(1e30)), true, same, 315_360_000)]
#[case::past_i64(Some(json!(u64::MAX)), true, same, 315_360_000)]
#[case::text_past_i64(Some(json!("99999999999999999999")), true, same, 315_360_000)]
#[case::own_expiry_with_refresh(Some(json!(1800)), true, access_two_hours, 7200)]
#[case::own_expiry_capped_without_refresh(Some(json!(1800)), false, access_two_hours, 1800)]
#[tokio::test]
async fn the_access_token_lives_as_long_as_the_upstream_and_options_allow(
    #[case] expires_in: Option<Value>,
    #[case] refresh: bool,
    #[case] configure: fn(OAuthProxyBuilder) -> OAuthProxyBuilder,
    #[case] expected: i64,
) {
    let env = Env::start().await;
    env.upstream.script(|s| {
        s.expires_in = expires_in;
        s.refresh = refresh;
    });
    let proxy = env.serve(configure(env.builder()));

    let (_, tokens) = proxy.login().await;
    let claims = claims_of(&tokens.text("access_token"));
    let lifetime = claims["exp"].as_i64().unwrap() - claims["iat"].as_i64().unwrap();

    assert_eq!(
        (tokens.json()["expires_in"].as_i64(), lifetime),
        (Some(expected), expected)
    );
}

#[rstest]
#[case::zero(json!(0))]
#[case::negative(json!(-5))]
#[case::negative_huge(json!(-1e300))]
#[tokio::test]
async fn an_upstream_token_with_a_lifetime_that_is_not_positive_is_refused(
    #[case] expires_in: Value,
) {
    let env = Env::start().await;
    env.upstream.script(|s| s.expires_in = Some(expires_in));
    let proxy = env.serve(env.builder());
    let client_id = proxy.register().await;
    let code = proxy.code(&client_id).await;

    let answer = proxy.exchange(&client_id, &code).await;

    assert_eq!(answer.text("error"), "invalid_grant");
}

#[rstest]
#[case::given(Some(json!(100)), same, 100)]
#[case::negative(Some(json!(-100)), same, 365 * 24 * 3600)]
#[case::zero(Some(json!(0)), same, 365 * 24 * 3600)]
#[case::huge(Some(json!(1e30)), same, 315_360_000)]
#[case::missing(None, same, 365 * 24 * 3600)]
#[case::fallback(None, |b: OAuthProxyBuilder| b.fallback_refresh_token_expiry(Duration::from_mins(15)), 900)]
#[tokio::test]
async fn the_refresh_token_lives_as_long_as_the_upstreams(
    #[case] refresh_expires_in: Option<Value>,
    #[case] configure: fn(OAuthProxyBuilder) -> OAuthProxyBuilder,
    #[case] expected: i64,
) {
    let env = Env::start().await;
    env.upstream
        .script(|s| s.refresh_expires_in = refresh_expires_in);
    let proxy = env.serve(configure(env.builder()));

    let (_, tokens) = proxy.login().await;
    let claims = claims_of(&tokens.text("refresh_token"));

    assert_eq!(
        claims["exp"].as_i64().unwrap() - claims["iat"].as_i64().unwrap(),
        expected
    );
}

#[rstest]
#[case::rotated_with_lifetime(true, Some(json!(100)), 100)]
#[case::rotated_keeps_the_old_expiry(true, None, 365 * 24 * 3600 - 10)]
#[case::not_rotated(false, None, 365 * 24 * 3600 - 10)]
#[tokio::test]
async fn a_refreshed_refresh_token_lives_as_long_as_the_upstreams(
    #[case] rotate: bool,
    #[case] refresh_expires_in: Option<Value>,
    #[case] expected: i64,
) {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (client_id, tokens) = proxy.login().await;
    env.clock.advance(Duration::from_secs(10));
    env.upstream.script(|s| {
        s.rotate = rotate;
        s.refresh_expires_in = refresh_expires_in;
    });

    let refreshed = proxy
        .refresh(&client_id, &tokens.text("refresh_token"))
        .await;
    let claims = claims_of(&refreshed.text("refresh_token"));

    assert_eq!(
        claims["exp"].as_i64().unwrap() - claims["iat"].as_i64().unwrap(),
        expected
    );
}
