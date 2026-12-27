//! Registered clients use the local proxy routes and a loopback provider.

#![expect(clippy::unwrap_used, reason = "fixture requests must succeed")]

use super::{
    AuthProvider, Body, Idp, MemoryStore, OAuthProfile, Request, Response, Router, StatusCode,
    rstest, to_bytes,
};
use fastmcp_oauth::{Consent, OAuthProxy};
use tower::ServiceExt;
use url::{Url, form_urlencoded::Serializer};

// RFC 7636, appendix B.
const CHALLENGE: &str = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM";
const VERIFIER: &str = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk";
const CALLBACK: &str = "http://localhost:3000/callback";

struct Login {
    proxy: OAuthProxy,
    routes: Router,
    client: String,
    location: Url,
}

fn form(params: &[(&str, &str)]) -> String {
    Serializer::new(String::new()).extend_pairs(params).finish()
}

async fn field(response: Response, name: &str) -> String {
    let body = to_bytes(response.into_body(), 65536).await.unwrap();
    let json: serde_json::Value = serde_json::from_slice(&body).unwrap();
    json[name].as_str().unwrap().to_owned()
}

fn location(response: &Response) -> Url {
    assert_eq!(response.status(), StatusCode::FOUND);
    Url::parse(response.headers()["location"].to_str().unwrap()).unwrap()
}

fn param(url: &Url, name: &str) -> String {
    url.query_pairs()
        .find(|(key, _)| key == name)
        .unwrap()
        .1
        .into_owned()
}

impl Login {
    async fn start(profile: OAuthProfile) -> Self {
        let proxy = profile
            .proxy("app", Some("fixture"), "https://mcp.example.com")
            .unwrap()
            .store(MemoryStore::new())
            .consent(Consent::Disabled)
            .allowed_client_redirect_uris([CALLBACK])
            .build()
            .unwrap();
        let mut routes = Router::new();
        for route in proxy.routes("/mcp") {
            routes = routes.route(route.path(), route.handler().clone());
        }
        let register = Request::post("/register")
            .header("content-type", "application/json")
            .body(Body::from(format!(r#"{{"redirect_uris":["{CALLBACK}"]}}"#)))
            .unwrap();
        let client = field(routes.clone().oneshot(register).await.unwrap(), "client_id").await;
        let query = form(&[
            ("response_type", "code"),
            ("client_id", &client),
            ("redirect_uri", CALLBACK),
            ("code_challenge_method", "S256"),
            ("code_challenge", CHALLENGE),
            ("state", "local"),
        ]);
        let authorize = Request::get(format!("/authorize?{query}"))
            .body(Body::empty())
            .unwrap();
        let location = location(&routes.clone().oneshot(authorize).await.unwrap());
        Self {
            proxy,
            routes,
            client,
            location,
        }
    }

    async fn complete(&self) -> String {
        let query = form(&[
            ("code", "local-code"),
            ("state", &param(&self.location, "state")),
        ]);
        let callback = Request::get(format!("/auth/callback?{query}"))
            .body(Body::empty())
            .unwrap();
        let code = param(
            &location(&self.routes.clone().oneshot(callback).await.unwrap()),
            "code",
        );
        let grant = form(&[
            ("grant_type", "authorization_code"),
            ("client_id", &self.client),
            ("redirect_uri", CALLBACK),
            ("code_verifier", VERIFIER),
            ("code", &code),
        ]);
        let exchange = Request::post("/token")
            .header("content-type", "application/x-www-form-urlencoded")
            .body(Body::from(grant))
            .unwrap();
        field(
            self.routes.clone().oneshot(exchange).await.unwrap(),
            "access_token",
        )
        .await
    }
}

#[tokio::test]
async fn google_requests_offline_access_and_consent() {
    let login = Login::start(OAuthProfile::google()).await;
    assert_eq!(param(&login.location, "access_type"), "offline");
    assert_eq!(param(&login.location, "prompt"), "consent");
}

#[rstest]
#[case(OAuthProfile::hugging_face())]
#[case(OAuthProfile::workos("example.com").unwrap())]
#[tokio::test]
async fn grant_scopes_take_precedence_over_userinfo(#[case] profile: OAuthProfile) {
    let idp = Idp::start(
        r#"{"sub":"sam","scope":"profile"}"#,
        r#"{"access_token":"local","token_type":"Bearer","expires_in":3600,"scope":"read"}"#,
    )
    .await;
    let profile = idp.local(profile.required_scopes(["read"]).endpoints(
        "https://example.com/authorize",
        &format!("{}/token", idp.url),
    ));
    let login = Login::start(profile).await;
    let token = login.complete().await;
    let verified = login.proxy.verify_token(&token).await.unwrap();
    assert_eq!(verified.scopes, ["read"]);
    assert_eq!(verified.subject.as_deref(), Some("sam"));
}
