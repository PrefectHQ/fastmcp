//! The HTTP requests that Python `FastMCP`'s app answered, with providers
//! configured as `interop/jwt_vectors.py` configures them, sent to this
//! port's HTTP server.

use std::collections::HashMap;

use fastmcp::{
    FastMCP,
    auth::{AuthProvider, DynAuthProvider},
    transport::HttpConfig,
};
use fastmcp_auth::{RemoteAuthProvider, StaticToken, StaticTokenVerifier};
use serde::Deserialize;
use tokio::{net::TcpListener, sync::oneshot};

#[derive(Deserialize)]
struct Vectors {
    cases: Vec<Case>,
}

#[derive(Debug, Deserialize)]
struct Case {
    provider: String,
    request: String,
    method: String,
    target: String,
    headers: HashMap<String, String>,
    response: Answer,
}

#[derive(Debug, PartialEq, Deserialize)]
struct Answer {
    status: u16,
    headers: HashMap<String, String>,
    body: String,
}

fn vectors() -> Vectors {
    let path = concat!(
        env!("CARGO_MANIFEST_DIR"),
        "/tests/golden/bearer_vectors.json"
    );
    serde_json::from_str(&std::fs::read_to_string(path).unwrap()).unwrap()
}

/// The response headers the vectors keep.
const KEPT: [&str; 9] = [
    "allow",
    "cache-control",
    "content-type",
    "www-authenticate",
    "vary",
    "access-control-allow-origin",
    "access-control-allow-methods",
    "access-control-allow-headers",
    "access-control-max-age",
];

/// 2000-01-01, the expiry of the stale token.
const PAST: i64 = 946_684_800;

fn tokens() -> StaticTokenVerifier {
    StaticTokenVerifier::new([
        (
            "good",
            StaticToken::new("client-1", ["read", "write"]).subject("user-1"),
        ),
        (
            "narrow",
            StaticToken::new("client-1", Vec::<String>::new()).subject("user-1"),
        ),
        (
            "stale",
            StaticToken::new("client-1", ["read"]).expires_at(PAST),
        ),
    ])
}

/// The provider the vectors name, configured as Python's was.
fn provider(name: &str) -> DynAuthProvider {
    let remote = match name {
        "verifier" => return DynAuthProvider::new(tokens().required_scopes(["read"])),
        "verifier without scopes" => return DynAuthProvider::new(tokens()),
        "remote" => RemoteAuthProvider::builder(tokens().required_scopes(["read"]))
            .authorization_server("https://auth.example.com")
            .base_url("https://api.example.com")
            .resource_name("Notes API")
            .resource_documentation("https://docs.example.com/notes"),
        "remote with scope check" => RemoteAuthProvider::builder(tokens())
            .authorization_server("https://auth.example.com/tenant/")
            .base_url("https://API.example.com:443/v1/")
            .required_scopes(["read", "write"])
            .challenge_scopes(["api://notes/read", "api://notes/write"])
            .scopes_supported(["read", "write", "admin"]),
        "remote at the root" => RemoteAuthProvider::builder(tokens())
            .authorization_server("https://auth.example.com")
            .base_url("http://localhost:8000"),
        other => panic!("no provider {other}"),
    };
    DynAuthProvider::new(remote.build().unwrap())
}

/// A server for `provider` on a loopback port, without the Host and Origin
/// checks, as Python's app answered the vectors, and its address.
async fn serve(provider: impl AuthProvider) -> (String, oneshot::Sender<()>) {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("http://{}", listener.local_addr().unwrap());
    let (stop, stopped) = oneshot::channel::<()>();
    let config = HttpConfig::default().host_origin_protection(false);
    let server = FastMCP::new("golden").auth(provider);
    tokio::spawn(async move {
        let shutdown = async move { drop(stopped.await) };
        server.serve_http(listener, config, shutdown).await.unwrap();
    });
    (url, stop)
}

async fn send(client: &reqwest::Client, url: &str, case: &Case) -> Answer {
    let method = case.method.parse().unwrap();
    let mut request = client
        .request(method, format!("{url}{}", case.target))
        .body("{}");
    for (name, value) in &case.headers {
        request = request.header(name, value);
    }
    let response = request.send().await.unwrap();
    let headers = KEPT.iter().filter_map(|name| {
        let value = response.headers().get(*name)?.to_str().unwrap();
        Some(((*name).to_owned(), value.to_owned()))
    });
    let headers = headers.collect();
    let status = response.status().as_u16();
    let body = response.text().await.unwrap();
    Answer {
        status,
        headers,
        body,
    }
}

#[tokio::test]
async fn every_request_gets_pythons_response() {
    let client = reqwest::Client::new();
    let mut servers = HashMap::new();
    let mut wrong = Vec::new();
    for mut case in vectors().cases {
        if !servers.contains_key(&case.provider) {
            servers.insert(case.provider.clone(), serve(provider(&case.provider)).await);
        }
        let (url, _) = &servers[&case.provider];
        let answer = send(&client, url, &case).await;
        // HTTP sends no body with a response to HEAD; Python's app wrote
        // one, which the vectors caught below HTTP.
        if case.method == "HEAD" {
            case.response.body = String::new();
        }
        if answer != case.response {
            wrong.push(format!(
                "{} {}: got {answer:?}, expected {:?}",
                case.provider, case.request, case.response
            ));
        }
    }
    assert_eq!(wrong, Vec::<String>::new());
}
