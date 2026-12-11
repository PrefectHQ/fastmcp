//! A fake upstream identity provider on a loopback port: a token endpoint
//! that redeems the codes a test approves and rotates refresh tokens, a
//! revocation endpoint, and a discovery document, with a verifier of the
//! access tokens it issues on the test's clock.

use std::{
    collections::{HashMap, HashSet},
    sync::{Arc, Mutex, PoisonError},
    time::{Duration, SystemTime},
};

use axum::{
    Router,
    body::Bytes,
    http::{HeaderMap, StatusCode, header},
    response::{IntoResponse, Response},
    routing::{get, post},
};
use base64::Engine as _;
use fastmcp::{
    AccessToken,
    auth::{AuthProvider, VerifyError},
    store::{AnyStore, Clock as _, ManualClock, Store as _, Ttl},
};
use serde_json::{Map, Value, json};
use sha2::{Digest as _, Sha256};
use tokio::{net::TcpListener, task::JoinHandle};

/// The subject of every upstream token.
pub(crate) const SUBJECT: &str = "user-1";

/// How the token endpoint answers, which a test changes.
#[derive(Clone, Debug)]
pub(crate) struct Script {
    /// The `expires_in` it sends, or none.
    pub(crate) expires_in: Option<Value>,
    /// Whether it issues refresh tokens.
    pub(crate) refresh: bool,
    /// Whether a refresh issues a new refresh token.
    pub(crate) rotate: bool,
    /// The `refresh_expires_in` it sends, or none.
    pub(crate) refresh_expires_in: Option<Value>,
    /// The `scope` it sends, or none.
    pub(crate) scope: Option<String>,
    /// An `id_token` it sends.
    pub(crate) id_token: Option<String>,
    /// The answer to a code exchange in place of tokens.
    pub(crate) code_answer: Option<(u16, String)>,
    /// The answer to a refresh in place of tokens.
    pub(crate) refresh_answer: Option<(u16, String)>,
    /// The discovery document, and its status.
    pub(crate) discovery: Option<(u16, String)>,
    /// What a refresh does to the proxy's store before it answers, as
    /// another request would at the same time.
    pub(crate) on_refresh: Option<(AnyStore, OnRefresh)>,
    /// Members that replace any of the same name in each token response.
    pub(crate) extra: Map<String, Value>,
}

/// A change a refresh makes to the proxy's store.
#[derive(Clone, Debug)]
pub(crate) enum OnRefresh {
    /// Deletes the record under a collection and key.
    Delete(&'static str, String),
    /// Ends the grant with this ID, as a revocation does.
    EndGrant(String),
}

impl Default for Script {
    fn default() -> Self {
        Self {
            expires_in: Some(json!(3600)),
            refresh: true,
            rotate: true,
            refresh_expires_in: None,
            scope: None,
            id_token: None,
            code_answer: None,
            refresh_answer: None,
            discovery: None,
            on_refresh: None,
            extra: Map::new(),
        }
    }
}

#[derive(Debug, Default)]
struct State {
    script: Script,
    /// The challenge of each code a test approved.
    codes: HashMap<String, Option<String>>,
    /// Each access token and when it expires.
    access: HashMap<String, SystemTime>,
    refresh: HashSet<String>,
    /// The form of each token request, with its `Authorization` header.
    token_requests: Vec<HashMap<String, String>>,
    revoked: Vec<String>,
    discovery_requests: usize,
    issued: usize,
    verifier_fails: bool,
    verifier_fails_for_live: bool,
}

/// The fake provider.  Dropping it stops its server.
#[derive(Debug)]
pub(crate) struct Upstream {
    pub(crate) url: String,
    /// A path segment of this provider's own, under which it serves its
    /// discovery document, so that a document a test fetches is never one
    /// the process cached for an earlier test on the same port.
    tenant: String,
    state: Arc<Mutex<State>>,
    clock: ManualClock,
    task: JoinHandle<()>,
}

impl Drop for Upstream {
    fn drop(&mut self) {
        self.task.abort();
    }
}

#[derive(Clone)]
struct Shared {
    state: Arc<Mutex<State>>,
    clock: ManualClock,
}

impl Shared {
    fn state(&self) -> std::sync::MutexGuard<'_, State> {
        self.state.lock().unwrap_or_else(PoisonError::into_inner)
    }
}

impl Upstream {
    pub(crate) async fn start(clock: ManualClock) -> Self {
        static TENANTS: std::sync::atomic::AtomicUsize = std::sync::atomic::AtomicUsize::new(0);
        let listener = TcpListener::bind(("127.0.0.1", 0)).await.unwrap();
        let url = format!("http://127.0.0.1:{}", listener.local_addr().unwrap().port());
        let state = Arc::new(Mutex::new(State::default()));
        let shared = Shared {
            state: state.clone(),
            clock: clock.clone(),
        };
        let app = Router::new()
            .route("/token", post(token))
            .route("/revoke", post(revoke))
            .route("/{tenant}/.well-known/openid-configuration", get(discovery))
            .with_state(shared);
        let task = tokio::spawn(async move { axum::serve(listener, app).await.unwrap() });
        let n = TENANTS.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
        let tenant = format!("tenant-{}-{n}", std::process::id());
        Self {
            url,
            tenant,
            state,
            clock,
            task,
        }
    }

    fn state(&self) -> std::sync::MutexGuard<'_, State> {
        self.state.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// Changes how the token endpoint answers.
    pub(crate) fn script(&self, change: impl FnOnce(&mut Script)) {
        change(&mut self.state().script);
    }

    /// The URL of an endpoint.
    pub(crate) fn endpoint(&self, path: &str) -> String {
        format!("{}{path}", self.url)
    }

    /// Approves the authorization the proxy sent the user to at
    /// `location`, and returns the callback the provider sends them back
    /// with.
    pub(crate) fn approve(&self, location: &str) -> String {
        let location = url::Url::parse(location).unwrap();
        let param = |name: &str| {
            let found = location.query_pairs().find(|(k, _)| k == name);
            found.map(|(_, v)| v.into_owned())
        };
        let mut state = self.state();
        state.issued += 1;
        let code = format!("upstream-code-{}", state.issued);
        state.codes.insert(code.clone(), param("code_challenge"));
        let query = url::form_urlencoded::Serializer::new(String::new())
            .append_pair("code", &code)
            .append_pair("state", &param("state").unwrap())
            .finish();
        format!("/auth/callback?{query}")
    }

    /// The token requests it got for `grant_type`.
    pub(crate) fn token_requests(&self, grant_type: &str) -> Vec<HashMap<String, String>> {
        let state = self.state();
        let requests = state.token_requests.iter();
        requests
            .filter(|form| form["grant_type"] == grant_type)
            .cloned()
            .collect()
    }

    /// The tokens it was asked to revoke.
    pub(crate) fn revoked(&self) -> Vec<String> {
        self.state().revoked.clone()
    }

    /// The issuer its discovery document names when it follows the rules.
    pub(crate) fn issuer(&self) -> String {
        format!("{}/{}", self.url, self.tenant)
    }

    /// The URL of its discovery document.
    pub(crate) fn config_url(&self) -> String {
        format!("{}/.well-known/openid-configuration", self.issuer())
    }

    pub(crate) fn discovery_requests(&self) -> usize {
        self.state().discovery_requests
    }

    /// Makes the verifier fail to tell whether a token is valid.
    pub(crate) fn fail_verifier(&self) {
        self.state().verifier_fails = true;
    }

    /// Makes the verifier fail to tell whether a token that has not
    /// expired is valid, and still refuse one that has.
    pub(crate) fn fail_verifier_for_live_tokens(&self) {
        self.state().verifier_fails_for_live = true;
    }

    /// A verifier of the access tokens it issued, which refuses one that
    /// has expired by the test's clock.
    pub(crate) fn verifier(&self) -> UpstreamVerifier {
        UpstreamVerifier {
            state: self.state.clone(),
            clock: self.clock.clone(),
        }
    }
}

/// The token endpoint.
async fn token(
    axum::extract::State(shared): axum::extract::State<Shared>,
    headers: HeaderMap,
    body: Bytes,
) -> Response {
    let mut form = parse(&body);
    let on_refresh = shared.state().script.on_refresh.clone();
    match on_refresh.filter(|_| form["grant_type"] == "refresh_token") {
        Some((store, OnRefresh::Delete(collection, key))) => {
            store.delete(collection, &key).await.unwrap();
        }
        Some((store, OnRefresh::EndGrant(grant))) => {
            let marker = json!({"ended_at": 0.0}).as_object().unwrap().clone();
            store
                .put("mcp-ended-grants", &grant, marker, Ttl::Never)
                .await
                .unwrap();
        }
        None => {}
    }
    if let Some(authorization) = headers.get("authorization") {
        let value = authorization.to_str().unwrap().to_owned();
        form.insert("authorization".into(), value);
    }
    let mut state = shared.state();
    state.token_requests.push(form.clone());
    let script = state.script.clone();
    let grant_type = form.get("grant_type").map_or("", String::as_str);
    let answer = if grant_type == "authorization_code" {
        script.code_answer.clone()
    } else {
        script.refresh_answer.clone()
    };
    if let Some((status, body)) = answer {
        return (StatusCode::from_u16(status).unwrap(), body).into_response();
    }
    let granted = match grant_type {
        "authorization_code" => redeem(&mut state, &form),
        _ => refresh(&mut state, &form),
    };
    if !granted {
        return json_response(StatusCode::BAD_REQUEST, &json!({"error": "invalid_grant"}));
    }
    state.issued += 1;
    let access = format!("upstream-access-{}", state.issued);
    let lifetime = script
        .expires_in
        .as_ref()
        .and_then(Value::as_i64)
        .unwrap_or(3600);
    let expires = shared.clock.now() + Duration::from_secs(lifetime.max(0).unsigned_abs());
    state.access.insert(access.clone(), expires);
    let mut body = Map::new();
    body.insert("access_token".into(), json!(access));
    body.insert("token_type".into(), json!("Bearer"));
    // A provider that does not rotate refresh tokens, such as Google,
    // sends none with a refresh.
    let refresh = match form.get("refresh_token") {
        Some(_) if !script.rotate => None,
        _ if script.refresh => {
            let token = format!("upstream-refresh-{}", state.issued);
            state.refresh.insert(token.clone());
            Some(token)
        }
        _ => None,
    };
    let members = [
        ("expires_in", script.expires_in),
        ("refresh_token", refresh.map(Value::String)),
        ("refresh_expires_in", script.refresh_expires_in),
        ("scope", script.scope.map(Value::String)),
        ("id_token", script.id_token.map(Value::String)),
    ];
    for (name, value) in members {
        if let Some(value) = value {
            body.insert(name.into(), value);
        }
    }
    body.extend(script.extra);
    json_response(StatusCode::OK, &Value::Object(body))
}

/// A form body.
fn parse(body: &[u8]) -> HashMap<String, String> {
    url::form_urlencoded::parse(body).into_owned().collect()
}

fn json_response(status: StatusCode, body: &Value) -> Response {
    let headers = [(header::CONTENT_TYPE, "application/json")];
    (status, headers, body.to_string()).into_response()
}

/// Uses up a code the test approved, when the verifier matches its
/// challenge.
fn redeem(state: &mut State, form: &HashMap<String, String>) -> bool {
    let Some(challenge) = state.codes.remove(&form["code"]) else {
        return false;
    };
    let verifier = form
        .get("code_verifier")
        .map(|v| base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(Sha256::digest(v)));
    challenge == verifier
}

/// Uses up a refresh token it issued, unless it does not rotate them.
fn refresh(state: &mut State, form: &HashMap<String, String>) -> bool {
    let token = &form["refresh_token"];
    if state.script.rotate {
        state.refresh.remove(token)
    } else {
        state.refresh.contains(token)
    }
}

async fn revoke(
    axum::extract::State(shared): axum::extract::State<Shared>,
    body: Bytes,
) -> StatusCode {
    shared.state().revoked.push(parse(&body)["token"].clone());
    StatusCode::OK
}

async fn discovery(axum::extract::State(shared): axum::extract::State<Shared>) -> Response {
    let mut state = shared.state();
    state.discovery_requests += 1;
    let (status, body) = state
        .script
        .discovery
        .clone()
        .unwrap_or((404, String::new()));
    (StatusCode::from_u16(status).unwrap(), body).into_response()
}

/// Verifies the access tokens the fake provider issued.
#[derive(Debug, Clone)]
pub(crate) struct UpstreamVerifier {
    state: Arc<Mutex<State>>,
    clock: ManualClock,
}

impl AuthProvider for UpstreamVerifier {
    #[expect(
        clippy::unused_async_trait_impl,
        reason = "the verifier answers from memory"
    )]
    async fn verify_token(&self, token: &str) -> Result<AccessToken, VerifyError> {
        let state = self.state.lock().unwrap_or_else(PoisonError::into_inner);
        if state.verifier_fails {
            return Err(VerifyError::unavailable("the provider is down"));
        }
        let expires = state.access.get(token).copied();
        let live = expires.filter(|at| *at > self.clock.now());
        let Some(expires) = live else {
            return Err(VerifyError::invalid("unknown or expired"));
        };
        if state.verifier_fails_for_live {
            return Err(VerifyError::unavailable("the provider is down"));
        }
        let mut verified = AccessToken::new(token, "upstream-client", ["read".to_owned()]);
        verified.subject = Some(SUBJECT.to_owned());
        let seconds = expires
            .duration_since(SystemTime::UNIX_EPOCH)
            .unwrap()
            .as_secs();
        verified.expires_at = Some(i64::try_from(seconds).unwrap());
        Ok(verified)
    }
}
