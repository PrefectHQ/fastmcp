//! Named OAuth proxies and opaque token checks with local providers.
use fastmcp::{auth::AuthProvider, store::MemoryStore};
use fastmcp_auth_providers::OAuthProfile;
use rstest::rstest;

#[rstest]
#[case::github(OAuthProfile::github(), &["user"])]
#[case::google(OAuthProfile::google(), &["openid"])]
#[case::discord(OAuthProfile::discord(), &["identify"])]
#[case::hugging_face(OAuthProfile::hugging_face(), &["openid","profile"])]
#[case::clerk(OAuthProfile::clerk("https://clerk.clerk.com/").unwrap(), &["openid","email","profile"])]
#[case::workos(OAuthProfile::workos("your-app.authkit.app").unwrap(), &[])]
fn proxy_defaults(#[case] profile: OAuthProfile, #[case] scopes: &[&str]) {
    let proxy = profile
        .proxy("app", Some("fixture"), "https://mcp.example.com")
        .unwrap()
        .store(MemoryStore::new())
        .build()
        .unwrap();
    assert_eq!(proxy.required_scopes(), scopes);
}

mod domains;
mod failures;
mod grant;
mod providers;

use axum::{
    Router,
    body::{Body, to_bytes},
    http::{HeaderMap, Request, StatusCode},
    response::{IntoResponse, Response},
};
use fastmcp::auth::DynAuthProvider;
use serde_json::Value;
use std::sync::{Arc, Mutex};

struct Call {
    path: String,
    headers: HeaderMap,
    body: String,
}

struct Idp {
    url: String,
    calls: Arc<Mutex<Vec<Call>>>,
    task: tokio::task::JoinHandle<()>,
}

#[expect(clippy::unwrap_used, reason = "fixture setup must succeed")]
impl Idp {
    async fn start(primary: impl IntoResponse, secondary: impl IntoResponse) -> Self {
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let url = format!("http://{}", listener.local_addr().unwrap());
        let calls = Arc::new(Mutex::new(Vec::new()));
        let history = calls.clone();
        let first = Reply::from(primary.into_response()).await;
        let second = Reply::from(secondary.into_response()).await;
        let app = Router::new().fallback(move |req: Request<Body>| {
            let history = history.clone();
            let response = match req.uri().path() {
                "/first" => first.clone(),
                _ => second.clone(),
            };
            async move {
                let (parts, body) = req.into_parts();
                let body = String::from_utf8(to_bytes(body, 4096).await.unwrap().to_vec()).unwrap();
                history.lock().unwrap().push(Call {
                    path: parts.uri.to_string(),
                    headers: parts.headers,
                    body,
                });
                (response.0, response.1, response.2)
            }
        });
        let task = tokio::spawn(async move { axum::serve(listener, app).await.unwrap() });
        Self { url, calls, task }
    }

    fn local(&self, profile: OAuthProfile) -> OAuthProfile {
        profile.verification_endpoints(
            &format!("{}/first", self.url),
            &format!("{}/second", self.url),
        )
    }

    fn verifier(&self, profile: OAuthProfile) -> DynAuthProvider {
        self.local(profile)
            .token_verifier("app", Some("fixture"))
            .unwrap()
    }
}

#[derive(Clone)]
struct Reply(StatusCode, HeaderMap, Vec<u8>);

impl Reply {
    #[expect(clippy::unwrap_used, reason = "fixture responses are known")]
    async fn from(response: Response) -> Self {
        let (parts, body) = response.into_parts();
        Self(
            parts.status,
            parts.headers,
            to_bytes(body, 2 << 20).await.unwrap().to_vec(),
        )
    }
}

impl Drop for Idp {
    fn drop(&mut self) {
        self.task.abort();
    }
}

#[expect(clippy::unwrap_used, reason = "recorded documents must parse")]
fn recorded(text: &str) -> Value {
    serde_json::from_str(text).unwrap()
}

#[rstest]
#[case::google(OAuthProfile::google(),include_str!("../fixtures/google.json"))]
#[case::clerk(OAuthProfile::clerk("http://clerk.clerk.com").unwrap(), include_str!("../fixtures/clerk.json"))]
#[case::workos(OAuthProfile::workos("https://your-app.authkit.app/").unwrap(),include_str!("../fixtures/authkit.json"))]
#[case::hf(OAuthProfile::hugging_face(),include_str!("../fixtures/huggingface.json"))]
fn endpoints_match_recorded_discovery(#[case] profile: OAuthProfile, #[case] raw: &str) {
    let metadata = recorded(raw);
    assert_eq!(
        profile.authorization_endpoint(),
        metadata["authorization_endpoint"]
    );
    assert_eq!(profile.token_endpoint(), metadata["token_endpoint"]);
}

#[test]
fn discord_uses_the_browser_authorization_url() {
    let profile = OAuthProfile::discord();
    assert_eq!(
        profile.authorization_endpoint(),
        "https://discord.com/oauth2/authorize"
    );
    assert_eq!(
        profile.token_endpoint(),
        recorded(include_str!("../fixtures/discord.json"))["token_endpoint"]
    );
}

#[test]
fn github_uses_login_oauth() {
    let profile = OAuthProfile::github();
    assert_eq!(
        profile.authorization_endpoint(),
        "https://github.com/login/oauth/authorize"
    );
    assert_eq!(
        profile.token_endpoint(),
        "https://github.com/login/oauth/access_token"
    );
}

#[test]
fn invalid_options_are_rejected() {
    assert!(OAuthProfile::clerk("https://").is_err());
    assert!(OAuthProfile::workos("").is_err());
    assert!(OAuthProfile::discord().token_verifier("", None).is_err());
    assert!(
        OAuthProfile::github()
            .proxy("", None, "https://example.com")
            .is_err()
    );
}

#[test]
fn a_proxy_can_use_a_custom_verifier_and_oauth_endpoints_without_a_secret() {
    use fastmcp_auth::{StaticToken, StaticTokenVerifier};
    let custom = StaticTokenVerifier::new([("fixture", StaticToken::new("app", ["notes"]))])
        .required_scopes(["notes"]);
    let profile = OAuthProfile::github()
        .endpoints("https://example.com/authorize", "https://example.com/token")
        .verifier(custom);
    assert_eq!(
        profile.authorization_endpoint(),
        "https://example.com/authorize"
    );
    assert_eq!(profile.token_endpoint(), "https://example.com/token");
    let proxy = profile
        .proxy("app", None, "https://example.com")
        .unwrap()
        .store(MemoryStore::new())
        .jwt_signing_key_bytes(vec![8; 32])
        .build()
        .unwrap();
    assert_eq!(proxy.required_scopes(), ["notes"]);
}

#[tokio::test]
async fn unbound_clerk_verification_uses_the_subject_as_client() {
    let idp = Idp::start(r#"{"active":true,"sub":"sam"}"#, "{}").await;
    let verifier = idp
        .local(OAuthProfile::clerk("example.com").unwrap())
        .token_verifier("", None)
        .unwrap();
    assert_eq!(
        verifier.verify_token("fixture").await.unwrap().client_id,
        "sam"
    );
    assert_eq!(idp.calls.lock().unwrap()[0].body, "token=fixture");
}

#[tokio::test]
async fn cache_can_be_disabled_and_the_verifier_identifies_its_source() {
    use std::time::Duration;
    let idp = Idp::start(r#"{"id":42}"#, "[]").await;
    let verifier = idp.verifier(
        OAuthProfile::github()
            .cache(Duration::from_secs(60), 1)
            .cache(Duration::ZERO, 1),
    );
    assert_eq!(verifier.source_descriptor()["provider"], "GitHub");
    assert_eq!(
        verifier.source_descriptor()["endpoint"],
        format!("{}/first", idp.url)
    );
    assert!(verifier.verify_token("fixture").await.is_ok());
    assert!(verifier.verify_token("fixture").await.is_ok());
    assert_eq!(idp.calls.lock().unwrap().len(), 4);
}
