//! Replays `golden/http.json`, the requests a script sent to Python
//! `FastMCP`'s `InMemoryOAuthProvider` routes and the answers it got, against
//! an [`AuthorizationServer`] over an [`InMemoryOAuthProvider`].
//!
//! The routes are served directly, as the Starlette app of the script
//! served them, without the Host and Origin checks a `FastMCP` server adds.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::collections::{BTreeMap, HashMap};

use axum::{
    Router,
    body::Body,
    http::{Request, StatusCode},
};
use base64::Engine as _;
use fastmcp::auth::{AuthProvider as _, AuthRoute};
use fastmcp_oauth::{AuthorizationServer, ClientRegistrationOptions, InMemoryOAuthProvider};
use http_body_util::BodyExt as _;
use rstest::rstest;
use serde::Deserialize;
use tower::ServiceExt as _;

#[derive(Deserialize)]
struct Vectors {
    scenarios: Vec<Scenario>,
}

#[derive(Deserialize)]
struct Scenario {
    name: String,
    provider: ProviderConfig,
    steps: Vec<Step>,
}

#[derive(Deserialize)]
struct ProviderConfig {
    base_url: String,
    issuer_url: Option<String>,
    service_documentation_url: Option<String>,
    registration: Option<Registration>,
    #[serde(default)]
    revocation: bool,
    required_scopes: Vec<String>,
    mcp_path: String,
    #[serde(default)]
    enhanced_authorize: bool,
}

#[derive(Deserialize)]
struct Registration {
    valid_scopes: Vec<String>,
    default_scopes: Vec<String>,
}

#[derive(Deserialize)]
struct Step {
    name: String,
    method: String,
    target: String,
    headers: BTreeMap<String, String>,
    body: String,
    save: BTreeMap<String, String>,
    response: Answer,
}

#[derive(Clone, Debug, Deserialize, PartialEq, Eq)]
struct Answer {
    status: u16,
    headers: BTreeMap<String, String>,
    body: String,
}

const KEPT_HEADERS: [&str; 12] = [
    "content-type",
    "cache-control",
    "pragma",
    "location",
    "link",
    "access-control-allow-origin",
    "access-control-allow-methods",
    "access-control-allow-headers",
    "access-control-allow-credentials",
    "access-control-max-age",
    "allow",
    "www-authenticate",
];

fn server(config: &ProviderConfig) -> AuthorizationServer<InMemoryOAuthProvider> {
    let mut builder = AuthorizationServer::builder(InMemoryOAuthProvider::new(), &config.base_url)
        .revocation(config.revocation)
        .required_scopes(config.required_scopes.clone())
        .issuer_in_redirects(config.enhanced_authorize)
        .unknown_client_help(config.enhanced_authorize);
    if let Some(url) = &config.issuer_url {
        builder = builder.issuer_url(url);
    }
    if let Some(url) = &config.service_documentation_url {
        builder = builder.service_documentation_url(url);
    }
    if let Some(registration) = &config.registration {
        let options = ClientRegistrationOptions::new()
            .valid_scopes(registration.valid_scopes.clone())
            .default_scopes(registration.default_scopes.clone());
        builder = builder.client_registration(options);
    }
    builder.build().unwrap()
}

/// The routes at their exact paths, the first for a path winning, as the
/// script's Starlette app served them.
fn router(routes: Vec<AuthRoute>) -> Router {
    let mut app = Router::new();
    let mut paths = std::collections::HashSet::new();
    for route in routes {
        if paths.insert(route.path().to_owned()) {
            app = app.route(route.path(), route.handler().clone());
        }
    }
    app.fallback(|| async {
        (
            StatusCode::NOT_FOUND,
            [("content-type", "text/plain; charset=utf-8")],
            "Not Found",
        )
    })
}

fn fill(text: &str, saved: &HashMap<String, String>) -> String {
    let mut text = text.to_owned();
    for (name, value) in saved {
        text = text.replace(&format!("{{{{{name}}}}}"), value);
    }
    match text.strip_prefix("Basic-template ") {
        Some(credentials) => format!(
            "Basic {}",
            base64::engine::general_purpose::STANDARD.encode(credentials)
        ),
        None => text,
    }
}

fn unfill(text: &str, saved: &HashMap<String, String>) -> String {
    let mut names: Vec<(&String, &String)> = saved.iter().collect();
    names.sort_by_key(|(_, value)| std::cmp::Reverse(value.len()));
    let mut text = text.to_owned();
    for (name, value) in names {
        text = text.replace(value.as_str(), &format!("{{{{{name}}}}}"));
    }
    text
}

fn extract(selector: &str, answer: &Answer) -> String {
    let (kind, key) = selector.split_once(':').unwrap();
    if kind == "json" {
        let body: serde_json::Value = serde_json::from_str(&answer.body).unwrap();
        return match &body[key] {
            serde_json::Value::String(text) => text.clone(),
            other => other.to_string(),
        };
    }
    let location = url::Url::parse(&answer.headers["location"]).unwrap();
    let value = location.query_pairs().find(|(k, _)| k == key);
    value.map_or_else(String::new, |(_, v)| v.into_owned())
}

async fn send(router: &Router, step: &Step, saved: &HashMap<String, String>) -> Answer {
    let mut request = Request::builder()
        .method(step.method.as_str())
        .uri(fill(&step.target, saved));
    for (name, value) in &step.headers {
        request = request.header(name, fill(value, saved));
    }
    let request = request.body(Body::from(fill(&step.body, saved))).unwrap();
    let response = router.clone().oneshot(request).await.unwrap();
    let status = response.status().as_u16();
    let mut headers = BTreeMap::new();
    for name in KEPT_HEADERS {
        let values: Vec<&str> = response
            .headers()
            .get_all(name)
            .iter()
            .map(|v| v.to_str().unwrap())
            .collect();
        if !values.is_empty() {
            headers.insert(name.to_owned(), values.join(", "));
        }
    }
    let body = response.into_body().collect().await.unwrap().to_bytes();
    let body = String::from_utf8(body.to_vec()).unwrap();
    Answer {
        status,
        headers,
        body,
    }
}

/// The parts of the unknown-client page a reader acts on, since the page
/// is not Python's byte for byte.
fn page_parts(body: &str) -> String {
    let mut parts = Vec::new();
    let mut rest = body;
    while let Some(start) = rest
        .find("Client Not Registered")
        .into_iter()
        .chain(rest.find("<code>"))
        .min()
    {
        let tail = &rest[start..];
        let end = if tail.starts_with("<code>") {
            tail.find("</code>")
                .map_or(tail.len(), |e| e + "</code>".len())
        } else {
            "Client Not Registered".len()
        };
        parts.push(&tail[..end]);
        rest = &tail[end..];
    }
    parts.join("\n")
}

const REVOKED: (u16, &str) = (
    401,
    r#"{"error":"invalid_grant","error_description":"refresh token does not exist"}"#,
);

/// The steps whose answers differ from Python's on purpose, by step name,
/// with the status and body this server answers instead; their headers
/// are not compared.  The Go port departs at the same steps.  The
/// documented differences are in `docs/authorization-server.md`.
const DELIBERATE: [(&str, (u16, &str)); 8] = [
    // Registration refuses a redirect URI that RFC 7591 and SEP-837 do not
    // allow for the client's application type, so the client the step
    // after the first one authorizes does not exist.
    (
        "register javascript redirect",
        (
            400,
            r#"{"error":"invalid_redirect_uri","error_description":"Redirect URI 'javascript:alert(1)' is not allowed for application_type 'native'."}"#,
        ),
    ),
    (
        "authorize javascript client",
        (
            400,
            r#"{"error":"invalid_request","error_description":"Client ID '{{js_id}}' not found","state":"st-1"}"#,
        ),
    ),
    (
        "register web client with a loopback redirect",
        (
            400,
            r#"{"error":"invalid_redirect_uri","error_description":"Redirect URI 'http://localhost:3000/callback' is not allowed for application_type 'web'."}"#,
        ),
    ),
    (
        "register http redirect on another host",
        (
            400,
            r#"{"error":"invalid_redirect_uri","error_description":"Redirect URI 'http://app.example.com/cb' is not allowed for application_type 'native'."}"#,
        ),
    ),
    // A code exchanged again, or a rotated refresh token presented again,
    // revokes the tokens that replaced it.
    ("refresh after code replay", REVOKED),
    ("refresh after reuse", REVOKED),
    // Revocation does not require a `client_secret` member.
    (
        "revoke without token",
        (
            400,
            r#"{"error":"invalid_request","error_description":"token: Field required"}"#,
        ),
    ),
    ("revoke public client without client_secret", (200, "")),
];

/// The steps whose answers differ from Python's, each with its reason.
fn mismatches(scenario: &Scenario) -> Vec<String> {
    let routes = || {
        let server = server(&scenario.provider);
        let mcp_path = &scenario.provider.mcp_path;
        let mut routes = server.routes(mcp_path);
        if !scenario.provider.enhanced_authorize {
            routes.extend(server.well_known_routes(mcp_path));
        }
        routes
    };
    let app = router(routes());
    let runtime = tokio::runtime::Builder::new_current_thread()
        .enable_all()
        .build()
        .unwrap();
    let mut saved = HashMap::new();
    let mut found = Vec::new();
    for step in &scenario.steps {
        let mut got = runtime.block_on(send(&app, step, &saved));
        if got.status == step.response.status {
            for (name, selector) in &step.save {
                saved.insert(name.clone(), extract(selector, &got));
            }
        }
        got.body = unfill(&got.body, &saved);
        for value in got.headers.values_mut() {
            *value = unfill(value, &saved);
        }
        let mut want = step.response.clone();
        // An HTTP server sends no body in answer to HEAD; the script's ASGI
        // client recorded the one Starlette's handler wrote.
        if step.method == "HEAD" {
            want.body = String::new();
        }
        if want
            .headers
            .get("content-type")
            .is_some_and(|t| t.starts_with("text/html"))
        {
            want.body = page_parts(&want.body);
            got.body = page_parts(&got.body);
        }
        let deliberate = DELIBERATE.iter().find(|(name, _)| *name == step.name);
        if let Some((_, (status, body))) = deliberate {
            want.status = *status;
            (*body).clone_into(&mut want.body);
            want.headers = got.headers.clone();
        }
        if got != want {
            found.push(format!("{}:\n  got  {got:?}\n  want {want:?}", step.name));
        }
    }
    found
}

#[rstest]
#[case::registration_and_revocation(0)]
#[case::issuer_with_a_path(1)]
#[case::unregistered_client_page(2)]
fn the_server_answers_as_python_does(#[case] index: usize) {
    let vectors: Vectors = serde_json::from_str(include_str!("golden/http.json")).unwrap();
    let scenario = &vectors.scenarios[index];
    let found = mismatches(scenario);
    assert!(found.is_empty(), "{}: {}", scenario.name, found.join("\n"));
}
