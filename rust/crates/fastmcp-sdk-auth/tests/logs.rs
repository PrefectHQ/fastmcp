//! What the providers log.  A verifier without an audience accepts tokens
//! for any service, against the MCP spec's MUST, so building one warns.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::{
    io,
    sync::{Arc, Mutex},
};

use fastmcp::auth::AuthProvider;
use fastmcp_auth::{
    Algorithm, IntrospectionTokenVerifier, IntrospectionTokenVerifierBuilder, JwtVerifier,
    JwtVerifierBuilder, MultiAuth, StaticToken, StaticTokenVerifier,
};
use rstest::rstest;

/// What a subscriber at debug level wrote while `run` ran.
async fn logged(run: impl Future<Output = ()>) -> String {
    let written = Arc::new(Mutex::new(Vec::new()));
    let writer = Written(written.clone());
    let subscriber = tracing_subscriber::fmt()
        .with_ansi(false)
        .with_max_level(tracing::Level::DEBUG)
        .with_writer(move || writer.clone())
        .finish();
    let guard = tracing::subscriber::set_default(subscriber);
    run.await;
    drop(guard);
    String::from_utf8(written.lock().unwrap().clone()).unwrap()
}

#[derive(Clone)]
struct Written(Arc<Mutex<Vec<u8>>>);

impl io::Write for Written {
    fn write(&mut self, bytes: &[u8]) -> io::Result<usize> {
        self.0.lock().unwrap().extend_from_slice(bytes);
        Ok(bytes.len())
    }

    fn flush(&mut self) -> io::Result<()> {
        Ok(())
    }
}

fn jwt(audience: Option<&str>) {
    let builder = JwtVerifier::builder()
        .public_key("secret")
        .algorithm(Algorithm::HS256);
    let builder = audience
        .into_iter()
        .fold(builder, JwtVerifierBuilder::audience);
    builder.build().unwrap();
}

fn introspection(audience: Option<&str>) {
    let builder =
        IntrospectionTokenVerifier::builder("https://idp.example.com/introspect", "api", "s");
    let builder = audience
        .into_iter()
        .fold(builder, IntrospectionTokenVerifierBuilder::audience);
    builder.build().unwrap();
}

#[rstest]
#[case::jwt_without(jwt, None, true)]
#[case::jwt_with(jwt, Some("https://api.example.com/mcp"), false)]
#[case::introspection_without(introspection, None, true)]
#[case::introspection_with(introspection, Some("https://api.example.com/mcp"), false)]
#[tokio::test]
async fn building_without_an_audience_warns(
    #[case] build: fn(Option<&str>),
    #[case] audience: Option<&str>,
    #[case] warns: bool,
) {
    let output = logged(async { build(audience) }).await;

    let warned = output.contains("WARN") && output.contains("MUST refuse tokens not issued for it");
    assert_eq!(warned, warns, "{output}");
}

#[tokio::test]
async fn multi_auth_logs_each_source_that_refuses_a_token() {
    let tokens = StaticTokenVerifier::new([("b", StaticToken::new("client-1", ["read"]))]);
    let multi = MultiAuth::builder()
        .named_verifier("first", tokens)
        .build()
        .unwrap();

    let output = logged(async { drop(multi.verify_token("nope").await) }).await;

    assert!(
        output.contains(
            "a source refused the token source=\"first\" reason=\"the token is not known\""
        ),
        "{output}"
    );
}
