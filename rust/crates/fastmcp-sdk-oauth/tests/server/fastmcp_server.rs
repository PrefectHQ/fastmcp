//! The authorization server as a `FastMCP` server's auth provider, over
//! real HTTP: the tokens it issues open `/mcp`, and the core Host and
//! Origin guard covers its endpoints except the public metadata.

use std::time::Duration;

use fastmcp::{FastMCP, transport::HttpConfig};
use reqwest::{Client, StatusCode, redirect::Policy};
use rstest::rstest;
use tokio::{net::TcpListener, sync::oneshot};

use crate::support::{
    Behavior, Fixture, VERIFIER, authorize_query, builder_at, exchange, public_client, register,
};

/// A `FastMCP` server bound to `ip` with the authorization server and the
/// public client `c`, its loopback URL, and the sender that stops it.  A
/// server bound to `0.0.0.0` is reached at `127.0.0.1` too, since an
/// unspecified address is not one a client can connect to everywhere,
/// Windows among them.
async fn serve_on(ip: &str) -> (String, oneshot::Sender<()>) {
    serve_with(ip, HttpConfig::default()).await
}

/// [`serve_on`], with `config`.
async fn serve_with(ip: &str, config: HttpConfig) -> (String, oneshot::Sender<()>) {
    let listener = TcpListener::bind((ip, 0)).await.unwrap();
    let url = format!("http://127.0.0.1:{}", listener.local_addr().unwrap().port());
    let server = builder_at(Fixture::new(Behavior::Normal), &url)
        .build()
        .unwrap();
    register(&server, vec![public_client("c")]).await;
    let (stop, stopped) = oneshot::channel::<()>();
    let mcp = FastMCP::new("oauth").auth(server);
    tokio::spawn(async move {
        let shutdown = async move { drop(stopped.await) };
        mcp.serve_http(listener, config, shutdown).await.unwrap();
    });
    (url, stop)
}

/// A server on a loopback port.
async fn serve() -> (String, oneshot::Sender<()>) {
    serve_on("127.0.0.1").await
}

/// A client that follows no redirect.  Its timeout fails a request that
/// gets no answer, such as one a host firewall drops on a bind to every
/// interface, instead of waiting until the test runner kills the test.
fn client() -> Client {
    Client::builder()
        .redirect(Policy::none())
        .timeout(Duration::from_secs(30))
        .build()
        .unwrap()
}

/// The access and refresh tokens `c` gets through the code flow.
async fn tokens(client: &Client, url: &str) -> serde_json::Value {
    let authorize = client
        .get(format!("{url}{}", authorize_query("c", "")))
        .send()
        .await
        .unwrap();
    let location = authorize.headers()["location"].to_str().unwrap();
    let location = url::Url::parse(location).unwrap();
    let (_, code) = location.query_pairs().find(|(k, _)| k == "code").unwrap();
    let response = client
        .post(format!("{url}/token"))
        .header("content-type", "application/x-www-form-urlencoded")
        .body(exchange("c", &code, VERIFIER))
        .send()
        .await
        .unwrap();
    response.json().await.unwrap()
}

/// The status of an MCP `initialize` with `token`.
async fn initialize(client: &Client, url: &str, token: &str) -> StatusCode {
    let body = serde_json::json!({
        "jsonrpc": "2.0",
        "id": 1,
        "method": "initialize",
        "params": {
            "protocolVersion": "2025-06-18",
            "capabilities": {},
            "clientInfo": {"name": "test", "version": "1"},
        },
    });
    let response = client
        .post(format!("{url}/mcp"))
        .bearer_auth(token)
        .header("accept", "application/json, text/event-stream")
        .json(&body)
        .send()
        .await
        .unwrap();
    response.status()
}

#[tokio::test]
async fn an_issued_token_opens_the_mcp_endpoint_until_it_is_revoked() {
    let (url, _stop) = serve().await;
    let client = client();
    let issued = tokens(&client, &url).await;
    let access = issued["access_token"].as_str().unwrap();
    let before = initialize(&client, &url, access).await;
    let revoked = client
        .post(format!("{url}/revoke"))
        .header("content-type", "application/x-www-form-urlencoded")
        .body(format!("client_id=c&client_secret=&token={access}"))
        .send()
        .await
        .unwrap();
    let after = initialize(&client, &url, access).await;
    assert_eq!(before, StatusCode::OK);
    assert_eq!(revoked.status(), StatusCode::OK);
    assert_eq!(after, StatusCode::UNAUTHORIZED);
}

/// The status of a request from the origin `https://app.example`.
async fn from_another_origin(url: &str, method: reqwest::Method, path: &str) -> StatusCode {
    let response = client()
        .request(method, format!("{url}{path}"))
        .header("origin", "https://app.example")
        .header("content-type", "application/x-www-form-urlencoded")
        .body("grant_type=refresh_token&client_id=c&refresh_token=x")
        .send()
        .await
        .unwrap();
    response.status()
}

const METADATA: &str = "/.well-known/oauth-authorization-server";

/// On a loopback bind the guard checks every `Origin` against the
/// server's own, as Python's does.  On a bind to every interface without
/// an allowlist, Python checks no `Origin`, and the core guard adds the
/// spec's rule that an `Origin` names the `Host` for every route but the
/// public metadata, so a browser on another origin can discover the
/// server but not call its token endpoint.
#[rstest]
#[case::loopback_metadata("127.0.0.1", "GET", METADATA, StatusCode::FORBIDDEN)]
#[case::loopback_token("127.0.0.1", "POST", "/token", StatusCode::FORBIDDEN)]
#[case::any_interface_metadata("0.0.0.0", "GET", METADATA, StatusCode::OK)]
#[case::any_interface_token("0.0.0.0", "POST", "/token", StatusCode::FORBIDDEN)]
#[case::any_interface_revoke("0.0.0.0", "POST", "/revoke", StatusCode::FORBIDDEN)]
#[case::any_interface_authorize("0.0.0.0", "GET", "/authorize", StatusCode::FORBIDDEN)]
#[tokio::test]
async fn the_guard_refuses_other_origins_except_for_public_metadata(
    #[case] ip: &str,
    #[case] method: reqwest::Method,
    #[case] path: &str,
    #[case] status: StatusCode,
) {
    let (url, _stop) = serve_on(ip).await;
    assert_eq!(from_another_origin(&url, method, path).await, status);
}

/// The server's body limit covers the authorization server's endpoints
/// too, when it is lower than their own.
#[rstest]
#[case::token("/token")]
#[case::revoke("/revoke")]
#[case::register("/register")]
#[tokio::test]
async fn the_servers_body_limit_covers_the_auth_routes(#[case] path: &str) {
    let config = HttpConfig::default().max_request_body_bytes(1024);
    let (url, _stop) = serve_with("127.0.0.1", config).await;

    let response = client()
        .post(format!("{url}{path}"))
        .header("content-type", "application/x-www-form-urlencoded")
        .body(format!(
            "grant_type=refresh_token&padding={}",
            "a".repeat(2048)
        ))
        .send()
        .await
        .unwrap();

    assert_eq!(response.status(), StatusCode::PAYLOAD_TOO_LARGE);
}
