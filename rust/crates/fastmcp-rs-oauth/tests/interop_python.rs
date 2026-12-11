//! Python `FastMCP` and the MCP SDK still answer the golden vectors the way
//! the committed files say, so the tests that replay them check against
//! the current Python behavior.  The Python side is
//! `interop/oauth_vectors.py check`, run with `uv run --script`, which
//! installs the `fastmcp` version pinned in the script.  The test is
//! ignored because it needs uv and network access; `just interop` runs it.
//!
//! The OAuth proxy tests run a Rust proxy and Python's, from
//! `interop/proxy_python.py`, over one file tree store: a client registered
//! with Python gets its tokens from Rust, Python verifies them, and Python
//! refreshes a grant that Rust started.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::{process::Stdio, time::Duration};

use axum::http::StatusCode;
use tokio::process::Command;

const ROOT: &str = concat!(env!("CARGO_MANIFEST_DIR"), "/../..");

#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn python_still_answers_the_golden_vectors_the_same_way() {
    let script = format!("{ROOT}/interop/oauth_vectors.py");
    let golden = format!("{ROOT}/crates/fastmcp-rs-oauth/tests/golden");
    let mut command = Command::new("uv");
    command
        .args(["run", "--quiet", "--script", &script, "check", &golden])
        .stderr(Stdio::inherit())
        .kill_on_drop(true);

    // The first run downloads Python's fastmcp.
    let status = tokio::time::timeout(Duration::from_secs(300), command.status()).await;

    assert!(
        matches!(status, Ok(Ok(status)) if status.success()),
        "{status:?}"
    );
}

// The proxy interop tests share the fixtures of the proxy's own tests.
#[expect(dead_code, reason = "the interop tests use only some of the fixtures")]
#[path = "proxy/support.rs"]
mod support;
#[expect(dead_code, reason = "the interop tests use only some of the fixtures")]
#[path = "proxy/upstream.rs"]
mod upstream;

/// A Rust proxy and `interop/proxy_python.py` sharing a file tree store in
/// a directory of the test's own.
struct SharedProxies {
    env: support::Env,
    directory: std::path::PathBuf,
}

impl SharedProxies {
    async fn start(name: &str) -> Self {
        let directory =
            std::env::temp_dir().join(format!("proxy-interop-{}-{name}", std::process::id()));
        std::fs::create_dir_all(&directory).unwrap();
        Self {
            env: support::Env::start().await,
            directory,
        }
    }

    /// The Rust proxy, configured as the script's.
    fn rust(&self) -> support::Proxy<'_> {
        let store = fastmcp_store_file::FileStore::new(&self.directory).unwrap();
        let builder = self
            .env
            .builder()
            .store(store)
            .jwt_signing_key("test-signing-key");
        self.env.serve(builder)
    }

    /// Runs `command` on the Python proxy with `args`, and returns what it
    /// printed.
    async fn python(&self, command: &str, args: serde_json::Value) -> serde_json::Value {
        let upstream = &self.env.upstream;
        let mut spec = serde_json::json!({
            "command": command,
            "directory": self.directory,
            "authorize_url": upstream.endpoint("/authorize"),
            "token_url": upstream.endpoint("/token"),
            "revocation_url": upstream.endpoint("/revoke"),
        });
        spec.as_object_mut()
            .unwrap()
            .extend(args.as_object().unwrap().clone());
        let script = format!("{ROOT}/interop/proxy_python.py");
        let mut child = Command::new("uv")
            .args(["run", "--quiet", "--script", &script])
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::inherit())
            .kill_on_drop(true)
            .spawn()
            .unwrap();
        let mut stdin = child.stdin.take().unwrap();
        tokio::io::AsyncWriteExt::write_all(&mut stdin, spec.to_string().as_bytes())
            .await
            .unwrap();
        drop(stdin);
        // The first run downloads Python's fastmcp.
        let output = tokio::time::timeout(Duration::from_secs(300), child.wait_with_output()).await;
        let output = output.unwrap().unwrap();
        assert!(
            output.status.success(),
            "Python {command}: {}",
            output.status
        );
        serde_json::from_slice(&output.stdout).unwrap()
    }
}

impl Drop for SharedProxies {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.directory);
    }
}

#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn python_verifies_the_token_rust_issued_to_a_client_python_registered() {
    let shared = SharedProxies::start("verify").await;
    let rust = shared.rust();
    let registered = shared.python("register", serde_json::json!({})).await;
    let client_id = registered["client_id"].as_str().unwrap();

    let code = rust.code(client_id).await;
    let tokens = rust.exchange(client_id, &code).await;
    let verified = shared
        .python(
            "verify",
            serde_json::json!({"token": tokens.text("access_token")}),
        )
        .await;

    assert_eq!(
        (
            verified["token"]
                .as_str()
                .map(|t| t.starts_with("upstream-access-")),
            verified["client_id"].as_str()
        ),
        (Some(true), Some("upstream-client")),
        "{verified}"
    );
}

#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn python_refreshes_a_grant_rust_started() {
    let shared = SharedProxies::start("refresh").await;
    let rust = shared.rust();
    let (client_id, tokens) = rust.login().await;

    let refreshed = shared
        .python(
            "refresh",
            serde_json::json!({"client_id": client_id, "token": tokens.text("refresh_token")}),
        )
        .await;
    let access = refreshed["access_token"].as_str().unwrap();
    let again = rust
        .refresh(&client_id, refreshed["refresh_token"].as_str().unwrap())
        .await;

    assert_eq!(
        (rust.verify(access).await, again.status),
        (upstream::SUBJECT.to_owned(), StatusCode::OK),
        "{}",
        again.body
    );
}
