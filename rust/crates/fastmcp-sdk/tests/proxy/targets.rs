use super::connect;
use fastmcp::{
    Context, FastMCP, create_proxy, protocol::JsonObject, proxy::ProxyCommand, tools::Tool,
};
use serde_json::json;
use std::{process::Command, time::Duration};

#[tokio::test]
#[expect(clippy::print_stdout, reason = "the fixture serves MCP on stdout")]
async fn stdio_backend() {
    if std::env::var_os("FASTMCP_TEST_BACKEND").is_none() {
        return;
    }
    // End the test harness's status line before writing MCP messages.
    println!();
    let backend = FastMCP::new("stdio").tool(Tool::new(
        "environment",
        |_: Context, _: JsonObject| async {
            format!(
                "{}:{}:{}",
                std::process::id(),
                std::env::var("FASTMCP_TEST_BACKEND").unwrap(),
                std::env::var_os("CARGO_MANIFEST_DIR").is_some()
            )
        },
    ));
    backend.run_stdio().await.unwrap();
}

#[tokio::test]
async fn command_reuses_one_program_with_a_limited_environment() {
    let mut command = Command::new(std::env::current_exe().unwrap());
    command
        .args(["--exact", "targets::stdio_backend", "--nocapture"])
        .env("FASTMCP_TEST_BACKEND", "east")
        .current_dir(".");
    let proxy = create_proxy(command);
    let client = connect(&proxy).await;
    let first = client.call_tool("environment", json!({})).await.unwrap();
    let second = client.call_tool("environment", json!({})).await.unwrap();
    assert!(first.text().unwrap().ends_with(":east:false"));
    assert_eq!(first.text(), second.text());
    client.close().await.unwrap();
}

#[cfg(unix)]
#[tokio::test]
async fn discovery_does_not_wait_for_a_hung_program_and_startup_is_bounded() {
    let mut command = Command::new("sleep");
    command.arg("60");
    let proxy = create_proxy(ProxyCommand::new(command).start_timeout(Duration::from_millis(75)));
    let client = tokio::time::timeout(Duration::from_secs(2), connect(&proxy))
        .await
        .unwrap();
    let result = tokio::time::timeout(Duration::from_secs(2), client.list_tools())
        .await
        .unwrap();
    assert_eq!(result.unwrap(), []);
    client.close().await.unwrap();
}

#[cfg(feature = "http-client")]
#[tokio::test]
async fn url_validation_is_lazy() {
    let proxy = create_proxy("file:///not-http");
    let client = connect(&proxy).await;
    assert_eq!(client.list_tools().await.unwrap(), []);
    client.close().await.unwrap();
}

#[tokio::test(start_paused = true)]
async fn failed_program_starts_back_off_without_waiting() {
    use fastmcp::{providers::Provider, proxy::ProxyProvider};
    let mut command = Command::new("nonexistent-fastmcp-program");
    command.env_remove("HOME").env("TEST", "private");
    let target = ProxyCommand::new(command);
    assert!(!format!("{target:?}").contains("private"));
    let proxy = ProxyProvider::new(target);
    let ctx = super::catalogs::context("tools/list", "one");
    assert!(proxy.list_tools(&ctx).await.is_err());
    assert!(
        proxy
            .list_tools(&ctx)
            .await
            .unwrap_err()
            .to_string()
            .contains("retry in 100ms")
    );
    tokio::time::advance(Duration::from_millis(100)).await;
    assert!(proxy.list_tools(&ctx).await.is_err());
    assert!(
        proxy
            .list_tools(&ctx)
            .await
            .unwrap_err()
            .to_string()
            .contains("retry in 200ms")
    );
}

#[tokio::test]
async fn invalid_program_environment_names_are_refused() {
    use fastmcp::{providers::Provider, proxy::ProxyProvider};
    let mut command = Command::new("unused");
    command.env("A=B", "bad");
    let proxy = ProxyProvider::new(command);
    let ctx = super::catalogs::context("tools/list", "one");
    assert!(
        proxy
            .list_tools(&ctx)
            .await
            .unwrap_err()
            .to_string()
            .contains("environment key")
    );
}

#[cfg(unix)]
#[tokio::test]
async fn stopping_a_provider_cancels_a_pending_start() {
    use fastmcp::{providers::Provider, proxy::ProxyProvider};
    use tokio::time::timeout;
    let mut command = Command::new("sleep");
    command.arg("10");
    let proxy = ProxyProvider::new(command);
    let ctx = super::catalogs::context("tools/list", "one");
    let pending = proxy.list_tools(&ctx);
    tokio::pin!(pending);
    assert!(
        timeout(Duration::from_millis(50), &mut pending)
            .await
            .is_err()
    );
    let (listed, ()) = timeout(Duration::from_secs(1), async {
        tokio::join!(pending, proxy.stop())
    })
    .await
    .unwrap();
    assert!(listed.is_err());
}
