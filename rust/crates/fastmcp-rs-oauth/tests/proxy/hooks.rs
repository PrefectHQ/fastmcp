//! `ProxyHooks`: how a named provider customizes the proxy.

use std::{
    sync::{Arc, Mutex},
    time::Duration,
};

use axum::{http::StatusCode, routing::get};
use fastmcp::auth::AuthRoute;
use fastmcp_oauth::{
    AuthorizationParams, AuthorizeError, AuthorizeErrorCode, AuthorizeUrlBuilder, ClientInfo,
    HookError, JsonObject, ProviderError, ProxyAuthorizer, ProxyHooks, ProxyTransaction,
    UpstreamTokenSet,
};
use rstest::rstest;
use serde_json::json;

use crate::{
    support::{Env, Proxy},
    upstream::SUBJECT,
};

/// What [`Custom::extract_upstream_claims`] does.
#[derive(Clone, Copy, Debug, Default)]
enum Claims {
    #[default]
    Name,
    Fail,
    Panic,
}

/// Hooks that change each step, as a test sets them.
#[derive(Default)]
struct Custom {
    claims: Claims,
    refuse_authorize: bool,
    no_verification_token: bool,
    alternate: bool,
    /// What `set_mcp_path` was called with.
    mcp_path: Arc<Mutex<Option<McpPath>>>,
    /// What the hooks printed of the values they were given.
    printed: Arc<Mutex<Vec<String>>>,
}

/// An MCP endpoint's path and resource URL.
type McpPath = (String, Option<String>);

impl ProxyHooks for Custom {
    fn prepare_scopes_for_token_exchange(&self, scopes: &[String]) -> Vec<String> {
        scopes.to_vec()
    }

    fn prepare_scopes_for_upstream_refresh(&self, _scopes: &[String]) -> Vec<String> {
        vec!["offline".to_owned()]
    }

    fn translate_scopes_from_idp(&self, scopes: Vec<String>) -> Vec<String> {
        scopes
            .into_iter()
            .map(|s| s.trim_start_matches("api://app/").to_owned())
            .collect()
    }

    #[expect(clippy::panic, reason = "the test is of a hook that panics")]
    fn extract_upstream_claims(
        &self,
        tokens: &JsonObject,
    ) -> impl Future<Output = Result<Option<JsonObject>, HookError>> + Send {
        std::future::ready(match self.claims {
            Claims::Name => {
                let claims = json!({"name": "Ada", "from": tokens["access_token"]});
                Ok(claims.as_object().cloned())
            }
            Claims::Fail => Err("the userinfo endpoint is down".into()),
            Claims::Panic => panic!("a bug in the hook"),
        })
    }

    fn build_upstream_authorize_url(
        &self,
        transaction: &ProxyTransaction,
        builder: &AuthorizeUrlBuilder<'_>,
    ) -> String {
        self.printed.lock().unwrap().push(format!("{builder:?}"));
        format!("{}&prompt=consent", builder.build(transaction))
    }

    fn verification_token(&self, tokens: &UpstreamTokenSet) -> Option<String> {
        self.printed.lock().unwrap().push(format!("{tokens:?}"));
        (!self.no_verification_token).then(|| tokens.access_token.clone())
    }

    fn uses_alternate_verification(&self) -> bool {
        self.alternate
    }

    async fn authorize(
        &self,
        next: &ProxyAuthorizer,
        client: &ClientInfo,
        params: AuthorizationParams,
    ) -> Result<String, ProviderError> {
        self.printed.lock().unwrap().push(format!("{next:?}"));
        if self.refuse_authorize {
            let error = AuthorizeError::new(AuthorizeErrorCode::AccessDenied, "not today");
            return Err(error.into());
        }
        next.authorize(client, params).await
    }

    fn routes(&self, _mcp_path: &str, mut routes: Vec<AuthRoute>) -> Vec<AuthRoute> {
        routes.push(AuthRoute::new("/extra", get(|| async { "extra" })));
        routes
    }

    fn set_mcp_path(&self, mcp_path: &str, resource_url: Option<&str>) {
        *self.mcp_path.lock().unwrap() =
            Some((mcp_path.to_owned(), resource_url.map(str::to_owned)));
    }
}

fn custom(env: &Env, hooks: Custom) -> Proxy<'_> {
    env.serve(
        env.builder()
            .allowed_client_redirect_uris(["http://localhost:*"])
            .hooks(hooks)
            .access_token_expiry(Duration::from_secs(7200)),
    )
}

#[tokio::test]
async fn claims_from_the_hook_reach_the_verified_token() {
    let env = Env::start().await;
    let proxy = custom(&env, Custom::default());

    let (_, tokens) = proxy.login().await;
    let verified =
        fastmcp::auth::AuthProvider::verify_token(&proxy.oauth, &tokens.text("access_token")).await;

    assert_eq!(
        verified.unwrap().claims["upstream_claims"],
        json!({"name": "Ada", "from": "upstream-access-2"})
    );
}

#[tokio::test]
async fn claims_from_a_refresh_replace_the_tokens_own() {
    let env = Env::start().await;
    let proxy = custom(&env, Custom::default());
    let (_, tokens) = proxy.login().await;
    env.clock.advance(Duration::from_secs(3601));

    let verified =
        fastmcp::auth::AuthProvider::verify_token(&proxy.oauth, &tokens.text("access_token")).await;

    assert_eq!(
        verified.unwrap().claims["upstream_claims"]["from"],
        json!("upstream-access-3")
    );
}

#[rstest]
#[case::error(Claims::Fail)]
#[case::panic(Claims::Panic)]
#[tokio::test]
async fn a_claims_hook_that_fails_fails_the_exchange(#[case] claims: Claims) {
    let env = Env::start().await;
    let proxy = custom(
        &env,
        Custom {
            claims,
            ..Custom::default()
        },
    );
    let client_id = proxy.register().await;
    let code = proxy.code(&client_id).await;

    let answer = proxy.exchange(&client_id, &code).await;

    assert_eq!(answer.status, StatusCode::INTERNAL_SERVER_ERROR);
}

/// The hooks' claims fail only after the exchange, so a test can get
/// tokens first.
struct FailLater {
    fail: Arc<Mutex<Option<Claims>>>,
}

impl ProxyHooks for FailLater {
    #[expect(clippy::panic, reason = "the test is of a hook that panics")]
    fn extract_upstream_claims(
        &self,
        _tokens: &JsonObject,
    ) -> impl Future<Output = Result<Option<JsonObject>, HookError>> + Send {
        let fail = *self.fail.lock().unwrap();
        std::future::ready(match fail {
            None => Ok(None),
            Some(Claims::Panic) => panic!("a bug in the hook"),
            Some(_) => Err("down".into()),
        })
    }
}

#[rstest]
#[case::error(Claims::Fail)]
#[case::panic(Claims::Panic)]
#[tokio::test]
async fn a_claims_hook_that_fails_on_refresh_keeps_the_refreshed_upstream_tokens(
    #[case] claims: Claims,
) {
    let env = Env::start().await;
    let fail = Arc::new(Mutex::new(None));
    let builder = env
        .builder()
        .hooks(FailLater { fail: fail.clone() })
        .access_token_expiry(Duration::from_secs(7200));
    let proxy = env.serve(builder);
    let (client_id, tokens) = proxy.login().await;
    *fail.lock().unwrap() = Some(claims);
    env.clock.advance(Duration::from_secs(3601));

    let request = proxy.verify(&tokens.text("access_token")).await;
    let client = proxy
        .refresh(&client_id, &tokens.text("refresh_token"))
        .await;

    assert_eq!(
        (request, client.status),
        (SUBJECT.to_owned(), StatusCode::INTERNAL_SERVER_ERROR)
    );
}

#[tokio::test]
async fn the_hooks_shape_the_upstream_requests() {
    let env = Env::start().await;
    env.upstream
        .script(|s| s.scope = Some("api://app/read api://app/write".into()));
    let builder = env
        .builder()
        .hooks(Custom::default())
        .required_scopes(["read"]);
    let proxy = env.serve(builder);
    let client_id = proxy.register().await;

    let location = proxy.upstream_location(&client_id).await;
    let code = proxy.code(&client_id).await;
    let tokens = proxy.exchange(&client_id, &code).await;
    proxy
        .refresh(&client_id, &tokens.text("refresh_token"))
        .await;
    let exchange = &env.upstream.token_requests("authorization_code")[0];
    let refresh = &env.upstream.token_requests("refresh_token")[0];

    assert_eq!(
        (
            location.ends_with("&prompt=consent"),
            exchange["scope"].as_str(),
            refresh["scope"].as_str(),
            tokens.text("scope"),
        ),
        (true, "read", "offline", "read write".to_owned())
    );
}

#[tokio::test]
async fn an_authorize_hook_can_refuse() {
    let env = Env::start().await;
    let proxy = custom(
        &env,
        Custom {
            refuse_authorize: true,
            ..Custom::default()
        },
    );
    let client_id = proxy.register().await;

    let answer = proxy.authorize_with(&client_id, &[]).await;

    assert_eq!(answer.location_param("error"), "access_denied");
}

#[tokio::test]
async fn the_hooks_add_routes_and_learn_the_mcp_path() {
    let env = Env::start().await;
    let hooks = Custom::default();
    let seen = hooks.mcp_path.clone();
    let proxy = custom(&env, hooks);

    let answer = proxy.get("/extra").await;

    assert_eq!(
        (answer.body.as_str(), seen.lock().unwrap().clone()),
        (
            "extra",
            Some(("/mcp".to_owned(), Some(crate::support::RESOURCE.to_owned())))
        )
    );
}

#[tokio::test]
async fn a_grant_without_a_verification_token_is_refused() {
    let env = Env::start().await;
    let proxy = custom(
        &env,
        Custom {
            no_verification_token: true,
            ..Custom::default()
        },
    );

    let (_, tokens) = proxy.login().await;

    assert_eq!(proxy.verify(&tokens.text("access_token")).await, "refused");
}

#[rstest]
#[case::scopes_from_upstream(Some("read"), vec![], "read", SUBJECT)]
#[case::no_upstream_scope(None, vec![], "read", SUBJECT)]
#[case::missing_a_required_scope(Some("other"), vec!["read"], "", "refused")]
#[tokio::test]
async fn alternate_verification_takes_the_access_tokens_value_and_scopes(
    #[case] upstream_scope: Option<&str>,
    #[case] required: Vec<&str>,
    #[case] scopes: &str,
    #[case] expected: &str,
) {
    let env = Env::start().await;
    env.upstream
        .script(|s| s.scope = upstream_scope.map(str::to_owned));
    let builder = env
        .builder()
        .hooks(Custom {
            alternate: true,
            ..Custom::default()
        })
        .required_scopes(required);
    let proxy = env.serve(builder);
    let (_, tokens) = proxy.login().await;

    let verified =
        fastmcp::auth::AuthProvider::verify_token(&proxy.oauth, &tokens.text("access_token")).await;
    let subject = proxy.verify(&tokens.text("access_token")).await;

    assert_eq!(
        (
            subject.as_str(),
            verified.map_or_default(|v| (v.token, v.scopes.join(" "))),
        ),
        (
            expected,
            if expected == "refused" {
                (String::new(), String::new())
            } else {
                ("upstream-access-2".to_owned(), scopes.to_owned())
            }
        )
    );
}

#[tokio::test]
async fn what_the_hooks_are_given_prints_without_secrets() {
    let env = Env::start().await;
    let hooks = Custom::default();
    let printed = hooks.printed.clone();
    let proxy = custom(&env, hooks);

    let (_, tokens) = proxy.login().await;
    proxy.verify(&tokens.text("access_token")).await;
    let printed = printed.lock().unwrap().join("\n");

    assert_eq!(
        (
            printed.contains("AuthorizeUrlBuilder"),
            printed.contains("ProxyAuthorizer"),
            printed.contains("UpstreamTokenSet"),
            printed.contains("upstream-access"),
            printed.contains("upstream-refresh"),
        ),
        (true, true, true, false, false)
    );
}
