//! Fixtures: an `OAuthProxy` at `http://localhost:8000` in front of the fake
//! upstream provider, sharing the test's clock and store, and the steps of
//! a flow through it.

use std::{
    collections::HashSet,
    time::{Duration, SystemTime},
};

use axum::{
    Router,
    body::Body,
    http::{HeaderMap, Request, StatusCode},
};
use base64::Engine as _;
use fastmcp::{
    auth::{AuthProvider as _, VerifyError},
    store::{AnyStore, ManualClock, MemoryStore},
};
use fastmcp_oauth::{Consent, OAuthProxy, OAuthProxyBuilder};
use http_body_util::BodyExt as _;
use serde_json::Value;
use sha2::{Digest as _, Sha256};
use tower::ServiceExt as _;

use crate::upstream::Upstream;

pub(crate) const BASE: &str = "http://localhost:8000";
pub(crate) const RESOURCE: &str = "http://localhost:8000/mcp";
pub(crate) const REDIRECT: &str = "http://localhost:3000/callback";
pub(crate) const VERIFIER: &str = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
/// The key the proxies sign with, so a test can forge their tokens.  It
/// is given as bytes, which are the key, since deriving one from a
/// passphrase takes seconds in a debug build.
pub(crate) const SIGNING_KEY: &str = "test-signing-key";

/// The PKCE S256 challenge of `verifier`.
pub(crate) fn challenge(verifier: &str) -> String {
    base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(Sha256::digest(verifier))
}

/// The fake provider, and the store and clock proxies in front of it
/// share.
pub(crate) struct Env {
    pub(crate) upstream: Upstream,
    pub(crate) store: AnyStore,
    pub(crate) clock: ManualClock,
}

impl Env {
    pub(crate) async fn start() -> Self {
        // Half a second past a whole second, so that a code, whose expiry
        // the proxy writes in whole seconds, expires by the proxy's clock
        // before the store drops it.
        let now = SystemTime::now()
            .duration_since(SystemTime::UNIX_EPOCH)
            .unwrap();
        let start = Duration::from_secs(now.as_secs()) + Duration::from_millis(500);
        let clock = ManualClock::new(SystemTime::UNIX_EPOCH + start);
        let store = AnyStore::new(MemoryStore::new().with_clock(clock.clone()));
        Self {
            upstream: Upstream::start(clock.clone()).await,
            store,
            clock,
        }
    }

    /// A builder for a proxy at `base` that registers clients with any
    /// redirect URI and shows no consent page.
    pub(crate) fn builder_at(&self, base: &str) -> OAuthProxyBuilder {
        let upstream = &self.upstream;
        OAuthProxy::builder(
            upstream.endpoint("/authorize"),
            upstream.endpoint("/token"),
            "upstream-client",
            upstream.verifier(),
            base,
        )
        .upstream_client_secret("upstream-secret")
        .upstream_revocation_endpoint(upstream.endpoint("/revoke"))
        .store(self.store.clone())
        .jwt_signing_key_bytes(SIGNING_KEY)
        .consent(Consent::Disabled)
        .insecure_allow_any_client_redirect_uri(true)
        .clock(self.clock.clone())
    }

    pub(crate) fn builder(&self) -> OAuthProxyBuilder {
        self.builder_at(BASE)
    }

    /// The proxy `builder` builds, with its routes for `/mcp`.
    pub(crate) fn serve(&self, builder: OAuthProxyBuilder) -> Proxy<'_> {
        let proxy = builder.build().unwrap();
        let router = router(&proxy);
        Proxy {
            env: self,
            oauth: proxy,
            router,
        }
    }
}

/// The routes of `proxy` at their exact paths, the first for a path
/// winning.
pub(crate) fn router(proxy: &OAuthProxy) -> Router {
    use fastmcp::auth::AuthProvider as _;
    let mut paths = HashSet::new();
    let mut app = Router::new();
    let routes = proxy
        .routes("/mcp")
        .into_iter()
        .chain(proxy.well_known_routes("/mcp"));
    for route in routes {
        if paths.insert(route.path().to_owned()) {
            app = app.route(route.path(), route.handler().clone());
        }
    }
    app
}

/// A proxy and its routes.
pub(crate) struct Proxy<'a> {
    pub(crate) env: &'a Env,
    pub(crate) oauth: OAuthProxy,
    pub(crate) router: Router,
}

/// An answer, as a client reads it.
#[derive(Debug)]
pub(crate) struct Answer {
    pub(crate) status: StatusCode,
    pub(crate) headers: HeaderMap,
    pub(crate) body: String,
}

impl Answer {
    pub(crate) fn header(&self, name: &str) -> &str {
        self.headers.get(name).map_or("", |v| v.to_str().unwrap())
    }

    pub(crate) fn json(&self) -> Value {
        serde_json::from_str(&self.body).unwrap_or(Value::Null)
    }

    /// A string member of the JSON body, or `""`.
    pub(crate) fn text(&self, name: &str) -> String {
        self.json()[name].as_str().unwrap_or_default().to_owned()
    }

    /// The value of `name` in the query of the `Location` header, or `""`.
    pub(crate) fn location_param(&self, name: &str) -> String {
        let location = url::Url::parse(self.header("location")).unwrap();
        let found = location.query_pairs().find(|(k, _)| k == name);
        found.map_or_default(|(_, v)| v.into_owned())
    }
}

/// `pairs` as a form or query.
pub(crate) fn encode(pairs: &[(&str, &str)]) -> String {
    let mut serializer = url::form_urlencoded::Serializer::new(String::new());
    serializer.extend_pairs(pairs);
    serializer.finish()
}

impl Proxy<'_> {
    pub(crate) async fn send(&self, request: Request<Body>) -> Answer {
        let response = self.router.clone().oneshot(request).await.unwrap();
        let status = response.status();
        let headers = response.headers().clone();
        let body = response.into_body().collect().await.unwrap().to_bytes();
        Answer {
            status,
            headers,
            body: String::from_utf8_lossy(&body).into_owned(),
        }
    }

    pub(crate) async fn get(&self, target: &str) -> Answer {
        self.send(Request::get(target).body(Body::empty()).unwrap())
            .await
    }

    pub(crate) async fn post(&self, target: &str, form: &[(&str, &str)]) -> Answer {
        let request = Request::post(target)
            .header("content-type", "application/x-www-form-urlencoded")
            .body(Body::from(encode(form)))
            .unwrap();
        self.send(request).await
    }

    /// Registers a client with `metadata`.
    pub(crate) async fn register_with(&self, metadata: &str) -> Answer {
        let request = Request::post("/register")
            .header("content-type", "application/json")
            .body(Body::from(metadata.to_owned()))
            .unwrap();
        self.send(request).await
    }

    /// Registers a client that redirects to [`REDIRECT`], and returns its
    /// ID.
    pub(crate) async fn register(&self) -> String {
        let answer = self
            .register_with(&format!(r#"{{"redirect_uris": ["{REDIRECT}"]}}"#))
            .await;
        assert_eq!(answer.status, StatusCode::CREATED, "{}", answer.body);
        answer.text("client_id")
    }

    /// `client_id`'s authorization request for [`REDIRECT`], with `extra`.
    pub(crate) async fn authorize_with(&self, client_id: &str, extra: &[(&str, &str)]) -> Answer {
        let challenge = challenge(VERIFIER);
        let mut query = vec![
            ("response_type", "code"),
            ("client_id", client_id),
            ("redirect_uri", REDIRECT),
            ("code_challenge", challenge.as_str()),
            ("code_challenge_method", "S256"),
            ("state", "client-state"),
        ];
        query.extend_from_slice(extra);
        self.get(&format!("/authorize?{}", encode(&query))).await
    }

    /// Where the proxy sends the user for `client_id`'s authorization.
    pub(crate) async fn upstream_location(&self, client_id: &str) -> String {
        let answer = self.authorize_with(client_id, &[]).await;
        assert_eq!(answer.status, StatusCode::FOUND, "{}", answer.body);
        answer.header("location").to_owned()
    }

    /// The proxy's answer to the provider's callback for `client_id`'s
    /// authorization.
    pub(crate) async fn callback(&self, client_id: &str) -> Answer {
        let location = self.upstream_location(client_id).await;
        self.get(&self.env.upstream.approve(&location)).await
    }

    /// A code for `client_id`.
    pub(crate) async fn code(&self, client_id: &str) -> String {
        let answer = self.callback(client_id).await;
        assert_eq!(answer.status, StatusCode::FOUND, "{}", answer.body);
        answer.location_param("code")
    }

    /// Redeems `client_id`'s `code`.
    pub(crate) async fn exchange(&self, client_id: &str, code: &str) -> Answer {
        let form = [
            ("grant_type", "authorization_code"),
            ("client_id", client_id),
            ("code", code),
            ("redirect_uri", REDIRECT),
            ("code_verifier", VERIFIER),
        ];
        self.post("/token", &form).await
    }

    /// Redeems `client_id`'s refresh token.
    pub(crate) async fn refresh(&self, client_id: &str, token: &str) -> Answer {
        let form = [
            ("grant_type", "refresh_token"),
            ("client_id", client_id),
            ("refresh_token", token),
        ];
        self.post("/token", &form).await
    }

    /// Registers a client, and returns its ID and its tokens.
    pub(crate) async fn login(&self) -> (String, Answer) {
        let client_id = self.register().await;
        let code = self.code(&client_id).await;
        let tokens = self.exchange(&client_id, &code).await;
        assert_eq!(tokens.status, StatusCode::OK, "{}", tokens.body);
        (client_id, tokens)
    }

    /// What the proxy makes of a token on an MCP request: the upstream
    /// subject, `refused`, or `unavailable`.
    pub(crate) async fn verify(&self, token: &str) -> String {
        match self.oauth.verify_token(token).await {
            Ok(verified) => verified.subject.unwrap_or_default(),
            Err(VerifyError::Invalid(_)) => "refused".to_owned(),
            Err(_) => "unavailable".to_owned(),
        }
    }
}

/// The claims of a JWT, unchecked.
pub(crate) fn claims_of(token: &str) -> serde_json::Map<String, Value> {
    let payload = token.split('.').nth(1).unwrap();
    let bytes = base64::engine::general_purpose::URL_SAFE_NO_PAD
        .decode(payload)
        .unwrap();
    serde_json::from_slice(&bytes).unwrap()
}

/// A JWT with `claims`, signed with the proxies' key as they sign theirs.
/// It signs with the aws-lc-rs backend directly, since the workspace turns
/// on both of jsonwebtoken's backends, which leaves `jsonwebtoken::encode`
/// no default.
pub(crate) fn forge(claims: &Value) -> String {
    use jsonwebtoken::{Algorithm, crypto::aws_lc::DEFAULT_PROVIDER};
    let b64 = base64::engine::general_purpose::URL_SAFE_NO_PAD;
    let input = format!(
        "{}.{}",
        b64.encode(r#"{"typ":"JWT","alg":"HS256"}"#),
        b64.encode(claims.to_string())
    );
    let key = jsonwebtoken::EncodingKey::from_secret(SIGNING_KEY.as_bytes()).unwrap();
    let signer = (DEFAULT_PROVIDER.signer_factory)(&Algorithm::HS256, &key).unwrap();
    format!(
        "{input}.{}",
        b64.encode(signer.try_sign(input.as_bytes()).unwrap())
    )
}
