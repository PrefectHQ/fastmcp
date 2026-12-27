//! The checks on their own, as Python's `tests/server/auth/test_authorization.py`
//! tests them.

use std::collections::BTreeSet;

use rstest::rstest;
use serde_json::{Value, json};

use super::{
    AuthCheck, AuthChecks, AuthContext, AuthorizationError, Component, InsufficientScopeError,
    Shortfall, require_roles, require_scopes, restrict_tag, run_auth_checks, run_with_shortfall,
    scope_requirements,
};
use crate::{
    AccessToken,
    protocol::{self, JsonObject},
    server::logs::Logs,
};

fn token(scopes: &[&str]) -> AccessToken {
    AccessToken::new("t", "c", scopes.iter().map(|s| (*s).to_owned()))
}

fn token_with_claims(claims: Value) -> AccessToken {
    let mut token = token(&[]);
    token.claims = serde_json::from_value(claims).unwrap();
    token
}

fn tool(tags: &[&str]) -> protocol::Tool {
    let mut tool = protocol::Tool::new("t", "", JsonObject::new());
    tool.meta = Some(protocol::MetaObject(
        serde_json::from_value(json!({ "fastmcp": { "tags": tags } })).unwrap(),
    ));
    tool
}

fn allowed(checks: impl Into<AuthChecks>, token: Option<&AccessToken>, tags: &[&str]) -> bool {
    let tool = tool(tags);
    let ctx = AuthContext::new(token, Component::Tool(&tool));
    run_auth_checks(&checks.into(), &ctx).unwrap()
}

#[rstest]
#[case::holds_it(&["read"], &["read"], true)]
#[case::holds_more(&["read"], &["read", "write"], true)]
#[case::lacks_one(&["read", "write"], &["read"], false)]
#[case::none_required(&[], &[], true)]
fn require_scopes_needs_every_scope(
    #[case] required: &[&str],
    #[case] held: &[&str],
    #[case] expected: bool,
) {
    let check = require_scopes(required.iter().copied());

    assert_eq!(allowed(check, Some(&token(held)), &[]), expected);
}

#[rstest]
#[case::require_scopes(require_scopes(["read"]))]
#[case::require_scopes_of_none(require_scopes(Vec::<String>::new()))]
#[case::require_roles(require_roles(["admin"], |claims| claims.get("roles")))]
#[case::restrict_tag_on_a_tagged_component(restrict_tag("admin", ["admin"]))]
fn a_request_without_a_token_is_denied(#[case] check: AuthCheck) {
    assert!(!allowed(check, None, &["admin"]));
}

#[rstest]
#[case::untagged_without_token(&[], None, true)]
#[case::tagged_with_scope(&["admin"], Some(&["admin"][..]), true)]
#[case::tagged_without_scope(&["admin"], Some(&["read"][..]), false)]
#[case::other_tag(&["public"], Some(&[][..]), true)]
fn restrict_tag_guards_only_tagged_components(
    #[case] tags: &[&str],
    #[case] held: Option<&[&str]>,
    #[case] expected: bool,
) {
    let token = held.map(token);

    assert_eq!(
        allowed(restrict_tag("admin", ["admin"]), token.as_ref(), tags),
        expected
    );
}

#[rstest]
#[case::array(json!({ "roles": ["admin", "editor"] }), true)]
#[case::string(json!({ "roles": "admin" }), true)]
#[case::string_is_not_its_characters(json!({ "roles": "a" }), false)]
#[case::other_roles(json!({ "roles": ["editor"] }), false)]
#[case::not_strings(json!({ "roles": [1, "admin"] }), true)]
#[case::missing_claim(json!({}), false)]
#[case::claim_of_another_type(json!({ "roles": 7 }), false)]
fn require_roles_reads_roles_from_the_claims(#[case] claims: Value, #[case] expected: bool) {
    let check = require_roles(["admin"], |claims| claims.get("roles"));

    assert_eq!(
        allowed(check, Some(&token_with_claims(claims)), &[]),
        expected
    );
}

#[test]
fn require_roles_reads_a_nested_claim() {
    let check = require_roles(["admin"], |claims| claims.get("realm_access")?.get("roles"));
    let token = token_with_claims(json!({ "realm_access": { "roles": ["admin"] } }));

    assert!(allowed(check, Some(&token), &[]));
}

#[test]
#[should_panic(expected = "require_roles needs at least one role")]
fn require_roles_refuses_no_roles() {
    let _ = require_roles(Vec::<String>::new(), |claims| claims.get("roles"));
}

#[test]
fn a_check_that_panics_denies_and_is_logged() {
    let (logs, _guard) = Logs::capture();
    let check = AuthCheck::new(|_: &AuthContext<'_>| -> bool { panic!("broken") });

    let allowed = allowed(check, Some(&token(&[])), &[]);

    assert_eq!(
        (allowed, logs.messages()),
        (
            false,
            vec!["an auth check panicked, so it denies".to_owned()]
        )
    );
}

#[test]
fn a_check_denies_with_its_message() {
    let check = AuthCheck::new(|_: &AuthContext<'_>| {
        Err::<bool, _>(AuthorizationError::new("verify your email first"))
    });
    let tool = tool(&[]);
    let ctx = AuthContext::new(None, Component::Tool(&tool));

    let outcome = run_auth_checks(&check.into(), &ctx);

    assert_eq!(outcome.unwrap_err().to_string(), "verify your email first");
}

#[rstest]
#[case::none(vec![], true)]
#[case::all_allow(vec![AuthCheck::new(|_: &AuthContext<'_>| true), require_scopes(["read"])], true)]
#[case::one_denies(vec![require_scopes(["read"]), AuthCheck::new(|_: &AuthContext<'_>| false)], false)]
fn every_check_must_allow(#[case] checks: Vec<AuthCheck>, #[case] expected: bool) {
    assert_eq!(allowed(checks, Some(&token(&["read"])), &[]), expected);
}

#[test]
fn checks_come_from_an_array() {
    let checks = [require_scopes(["read"]), require_scopes(["write"])];

    assert!(!allowed(checks, Some(&token(&["read"])), &[]));
}

fn set(scopes: &[&str]) -> BTreeSet<String> {
    scopes.iter().map(|s| (*s).to_owned()).collect()
}

fn opaque(allows: bool) -> AuthCheck {
    AuthCheck::new(move |_: &AuthContext<'_>| allows)
}

#[rstest]
#[case::allowed(vec![require_scopes(["read"])], Some(&["read"][..]), Shortfall::Allowed)]
#[case::one_scope_check(vec![require_scopes(["read", "write"])], Some(&["read"][..]), Shortfall::Scopes(set(&["write"])))]
#[case::union_of_scope_checks(vec![require_scopes(["a"]), restrict_tag("admin", ["b"])], Some(&[][..]), Shortfall::Scopes(set(&["a", "b"])))]
#[case::opaque_denial_dominates(vec![require_scopes(["a"]), opaque(false)], Some(&[][..]), Shortfall::Denied)]
#[case::opaque_denial_first(vec![opaque(false), require_scopes(["a"])], Some(&[][..]), Shortfall::Denied)]
#[case::opaque_allows(vec![opaque(true), require_scopes(["a"])], Some(&[][..]), Shortfall::Scopes(set(&["a"])))]
#[case::no_token_is_no_shortfall(vec![require_scopes(["a"])], None, Shortfall::Denied)]
fn a_shortfall_names_scopes_only_when_nothing_else_denied(
    #[case] checks: Vec<AuthCheck>,
    #[case] held: Option<&[&str]>,
    #[case] expected: Shortfall,
) {
    let token = held.map(token);
    let tool = tool(&["admin"]);
    let ctx = AuthContext::new(token.as_ref(), Component::Tool(&tool));

    assert_eq!(run_with_shortfall(&checks.into(), &ctx).unwrap(), expected);
}

#[test]
fn a_shortfall_passes_a_denial_message_on() {
    let check = AuthCheck::new(|_: &AuthContext<'_>| Err(AuthorizationError::new("no")));
    let tool = tool(&[]);
    let ctx = AuthContext::new(None, Component::Tool(&tool));

    let outcome = run_with_shortfall(&check.into(), &ctx);

    assert_eq!(outcome.unwrap_err(), AuthorizationError::new("no"));
}

#[rstest]
#[case::scopes(vec![require_scopes(["a", "b"]), restrict_tag("other", ["c"])], Some(set(&["b"])))]
#[case::opaque(vec![require_scopes(["a"]), opaque(true)], None)]
fn scope_requirements_reads_without_running(
    #[case] checks: Vec<AuthCheck>,
    #[case] expected: Option<BTreeSet<String>>,
) {
    let token = token(&["a"]);
    let tool = tool(&[]);
    let ctx = AuthContext::new(Some(&token), Component::Tool(&tool));

    assert_eq!(scope_requirements(&checks.into(), &ctx), expected);
}

#[rstest]
#[case::named(vec!["a".to_owned(), "b".to_owned()], "Insufficient scope. Required: a, b")]
#[case::none(vec![], "Insufficient scope. Required: (unknown)")]
fn insufficient_scope_names_the_scopes(#[case] scopes: Vec<String>, #[case] message: &str) {
    let error = InsufficientScopeError::new(scopes.clone());

    assert_eq!(
        (error.to_string(), error.required_scopes()),
        (message.to_owned(), &scopes[..])
    );
}

#[test]
fn insufficient_scope_takes_a_message() {
    let error = InsufficientScopeError::new(vec!["a".to_owned()]).with_message("denied");

    assert_eq!(error.to_string(), "denied");
}

#[test]
fn every_kind_of_component_has_tags() {
    let meta = protocol::MetaObject(
        serde_json::from_value(json!({ "fastmcp": { "tags": ["x", 1] } })).unwrap(),
    );
    let mut resource = protocol::Resource::new("u://r", "r");
    resource.meta = Some(meta.clone());
    let mut template = protocol::ResourceTemplate::new("u://{id}", "t");
    template.meta = Some(meta.clone());
    let mut prompt = protocol::Prompt::new("p", None::<String>, None);
    prompt.meta = Some(meta);
    let tool = tool(&["x"]);

    let tags: Vec<Vec<&str>> = [
        Component::Tool(&tool),
        Component::Resource(&resource),
        Component::ResourceTemplate(&template),
        Component::Prompt(&prompt),
    ]
    .iter()
    .map(Component::tags)
    .collect();

    assert_eq!(tags, vec![vec!["x"]; 4]);
}

#[test]
fn a_component_without_meta_has_no_tags() {
    let tool = protocol::Tool::new("t", "", JsonObject::new());

    assert_eq!(Component::Tool(&tool).tags(), Vec::<&str>::new());
}

#[test]
fn checks_print_what_they_require() {
    let checks = [
        require_scopes(["a"]),
        restrict_tag("admin", ["b"]),
        opaque(true),
    ];

    assert_eq!(
        format!("{checks:?}"),
        r#"[RequireScopes({"a"}), RestrictTag("admin", {"b"}), AuthCheck(..)]"#
    );
}

/// Connects to a server that serves stdio as `run_stdio` serves it.
pub(super) struct Stdio(pub(super) crate::FastMCP);

impl crate::client::ConnectTarget for Stdio {
    async fn connect(
        self,
        options: crate::client::ConnectOptions,
    ) -> Result<crate::client::Connection, crate::client::ClientError> {
        let (server_io, client_io) = tokio::io::duplex(64 * 1024);
        let (read, write) = tokio::io::split(server_io);
        tokio::spawn(async move {
            self.0
                .serve_as(Some(crate::TransportKind::Stdio), read, write)
                .await
        });
        crate::client::Connection::over(client_io, options).await
    }
}

/// Connects to a server that serves a byte stream with `serve_io`, as an
/// application serving a socket would.
struct Stream(crate::FastMCP);

impl crate::client::ConnectTarget for Stream {
    async fn connect(
        self,
        options: crate::client::ConnectOptions,
    ) -> Result<crate::client::Connection, crate::client::ClientError> {
        let (server_io, client_io) = tokio::io::duplex(64 * 1024);
        let (read, write) = tokio::io::split(server_io);
        tokio::spawn(async move { self.0.serve_io(read, write).await });
        crate::client::Connection::over(client_io, options).await
    }
}

#[tokio::test]
async fn over_serve_io_a_check_that_needs_a_token_denies() {
    #[derive(serde::Deserialize, schemars::JsonSchema)]
    struct Empty {}
    let purge = crate::tools::Tool::new("purge", |_: crate::Context, _: Empty| async { "ran" });
    let mcp = crate::FastMCP::new("s").tool(purge.auth(require_scopes(["admin"])));
    let client = crate::client::Client::connect(Stream(mcp)).await.unwrap();

    let tools = client.list_tools().await.unwrap();
    let called = client.call_tool_raw("purge", json!({})).await;

    assert_eq!((tools.len(), called.is_err()), (0, true));
    client.close().await.unwrap();
}

#[tokio::test]
async fn over_stdio_every_check_passes() {
    #[derive(serde::Deserialize, schemars::JsonSchema)]
    struct Empty {}
    let admin = || require_scopes(["admin"]);
    let purge = crate::tools::Tool::new("purge", |_: crate::Context, _: Empty| async { "ran" });
    let audit =
        crate::resources::Resource::new("notes://audit", |_: crate::Context, _| async { "audit" });
    let confess = crate::prompts::Prompt::new("confess", |_: crate::Context, _| async { "hi" });
    let mcp = crate::FastMCP::new("s")
        .middleware(super::AuthMiddleware::new(require_scopes(["read"])))
        .tool(purge.auth(admin()))
        .resource(audit.unwrap().auth(admin()))
        .prompt(confess.auth(admin()));
    let client = crate::client::Client::connect(Stdio(mcp)).await.unwrap();

    let listed = client.list_tools().await.unwrap();
    let called = client.call_tool_raw("purge", json!({})).await.unwrap();
    let read = client.read_resource("notes://audit").await;
    let got = client.get_prompt("confess", json!({})).await;

    assert_eq!(
        (listed.len(), called.is_error, read.is_ok(), got.is_ok()),
        (1, Some(false), true, true)
    );
}
