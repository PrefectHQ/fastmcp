//! Runs the MCP conformance suite's `authorization` scenarios against an
//! [`AuthorizationServer`] over an [`InMemoryOAuthProvider`], served by a
//! `FastMCP` server.  The suite prints an authorization URL for a person to
//! open; this test opens it the way a browser does and follows the
//! redirect back to the suite's callback server, which the in-memory
//! provider answers at once.  The suite sends the server's MCP endpoint as
//! the RFC 8707 resource, the only one the server issues codes for.
//!
//! The test is ignored because it needs Node and network access; `just
//! conformance-authorization` runs it.  This version of the suite has no
//! `dpop` scenario to select.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::{process::Stdio, time::Duration};

use fastmcp::{FastMCP, transport::HttpConfig};
use fastmcp_oauth::{AuthorizationServer, ClientInfo, InMemoryOAuthProvider, OAuthProvider as _};
use tokio::{
    io::{AsyncBufReadExt as _, BufReader},
    net::TcpListener,
    process::Command,
    sync::oneshot,
};

/// The version of the suite, as the justfile pins it for `just conformance`.
const SUITE: &str = "@modelcontextprotocol/conformance@0.2.0-alpha.12";

/// A port the suite's callback server can listen on: one the kernel just
/// gave out and that nothing holds.
async fn free_port() -> u16 {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    listener.local_addr().unwrap().port()
}

/// The server with a public client registered for the suite's callback,
/// and the server's issuer.
async fn serve(callback_port: u16) -> (String, oneshot::Sender<()>) {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let base = format!("http://{}", listener.local_addr().unwrap());
    let provider = InMemoryOAuthProvider::new();
    let mut client = ClientInfo::new("conformance-client");
    client.redirect_uris = Some(vec![format!("http://127.0.0.1:{callback_port}/callback")]);
    client.token_endpoint_auth_method = Some("none".to_owned());
    provider.register_client(client).await.unwrap();
    let server = AuthorizationServer::builder(provider, &base)
        .build()
        .unwrap();
    let issuer = server.issuer().to_owned();
    let (stop, stopped) = oneshot::channel::<()>();
    let mcp = FastMCP::new("conformance").auth(server);
    tokio::spawn(async move {
        let shutdown = async move { drop(stopped.await) };
        mcp.serve_http(listener, HttpConfig::default(), shutdown)
            .await
            .unwrap();
    });
    (issuer, stop)
}

/// Opens the authorization URL, as a browser would, and follows the
/// redirect to the suite's callback.
async fn open(url: &str) {
    let client = reqwest::Client::builder()
        .redirect(reqwest::redirect::Policy::none())
        .build()
        .unwrap();
    let answer = client.get(url).send().await.unwrap();
    let location = answer.headers()["location"].to_str().unwrap().to_owned();
    client.get(location).send().await.unwrap();
}

/// The summary lines the suite prints, `✓ <scenario>: ...` or `✗ ...`.
async fn run_suite(issuer: &str, callback_port: u16) -> Vec<String> {
    let mut suite = Command::new("npx")
        .args(["--yes", SUITE, "authorization", "--url", issuer])
        .args(["--resource", &format!("{issuer}mcp")])
        .args(["--client-id", "conformance-client", "--port"])
        .arg(callback_port.to_string())
        .stdout(Stdio::piped())
        .stderr(Stdio::inherit())
        .kill_on_drop(true)
        .spawn()
        .unwrap();
    let mut lines = BufReader::new(suite.stdout.take().unwrap()).lines();
    let authorize = format!("{issuer}authorize?");
    let mut summary = Vec::new();
    while let Some(line) = lines.next_line().await.unwrap() {
        // The suite's own log, shown when the test fails.
        #[expect(clippy::print_stderr, reason = "the suite's log is the test's output")]
        {
            eprintln!("{line}");
        }
        if line.starts_with(&authorize) {
            open(&line).await;
        }
        if line.starts_with('✓') || line.starts_with('✗') {
            summary.push(line);
        }
    }
    suite.wait().await.unwrap();
    summary
}

#[tokio::test(flavor = "multi_thread")]
#[ignore = "needs Node and network access; run with `just conformance-authorization`"]
async fn the_authorization_scenarios_pass() {
    let callback_port = free_port().await;
    let (issuer, _stop) = serve(callback_port).await;

    // The first run downloads the suite.
    let summary = run_suite(&issuer, callback_port);
    let summary = tokio::time::timeout(Duration::from_secs(600), summary)
        .await
        .unwrap();

    assert_eq!(
        summary,
        [
            "✓ authorization-server-metadata-endpoint: 1 passed, 0 failed",
            "✓ authorization-code-grant: 1 passed, 0 failed",
        ]
    );
}
