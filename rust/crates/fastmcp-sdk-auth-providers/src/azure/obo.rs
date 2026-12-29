//! Exchange the calling user's access token for a delegated API token.
use crate::ConfigError;
use fastmcp::Context;
use fastmcp_oauth::TokenErrorCode;
use serde_json::Value;
use sha2::{Digest, Sha256};
use std::{collections::VecDeque, time::Duration};
use tokio::{sync::Mutex, time::Instant};

/// A failed delegation. Never include upstream response bodies or assertions.
#[derive(Debug, thiserror::Error)]
pub enum AzureOboError {
    /// The request has no user token or the desired scopes are absent.
    #[error("delegation requires a user token and scopes")]
    MissingInput,
    /// The exchange did not complete.
    #[error("Entra token endpoint unavailable")]
    Unavailable,
    /// Entra returned a standard OAuth token error.
    #[error("Entra refused delegation ({0})")]
    OAuth(TokenErrorCode),
    /// Entra refused the request or returned an invalid token response.
    #[error("invalid Entra token response (HTTP {0})")]
    Refused(u16),
}

/// A reusable on-behalf-of client scoped to one Entra application.
/// Keeps up to 128 results until five minutes before their expiry.
pub struct AzureObo {
    url: String,
    client_id: String,
    secret: String,
    http: reqwest::Client,
    cache: Mutex<Cache>,
}

impl std::fmt::Debug for AzureObo {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("AzureObo")
            .field("client_id", &self.client_id)
            .finish_non_exhaustive()
    }
}

impl AzureObo {
    pub(super) fn new(url: String, client_id: &str, secret: &str) -> Result<Self, ConfigError> {
        let http = reqwest::Client::builder()
            .redirect(reqwest::redirect::Policy::none())
            .timeout(Duration::from_secs(30))
            .build()?;
        Ok(Self {
            url,
            client_id: client_id.into(),
            secret: secret.into(),
            http,
            cache: Mutex::default(),
        })
    }

    /// Request a token for the API scopes the user consented to. Pass
    /// the authenticated tool context and the downstream API's scopes.
    ///
    /// # Errors
    ///
    /// Returns an error for missing request identity or scopes, an
    /// unavailable endpoint, or a failed exchange.
    pub async fn token(&self, ctx: &Context, scopes: &[&str]) -> Result<String, AzureOboError> {
        let assertion = ctx.access_token().ok_or(AzureOboError::MissingInput)?.token;
        if assertion.is_empty()
            || scopes.is_empty()
            || scopes
                .iter()
                .any(|s| s.is_empty() || s.contains(char::is_whitespace))
        {
            return Err(AzureOboError::MissingInput);
        }
        let mut canonical = scopes.to_vec();
        canonical.sort_unstable();
        canonical.dedup();
        let key = Sha256::new()
            .chain_update(Sha256::digest(assertion.as_bytes()))
            .chain_update(canonical.join(" "))
            .finalize()
            .into();
        let now = Instant::now();
        if let Some(token) = self.cache.lock().await.get(&key, now) {
            return Ok(token);
        }
        let (token, ttl) = self.exchange(&assertion, &scopes.join(" ")).await?;
        if !ttl.is_zero() {
            self.cache.lock().await.put(key, &token, now + ttl);
        }
        Ok(token)
    }

    async fn exchange(
        &self,
        assertion: &str,
        scope: &str,
    ) -> Result<(String, Duration), AzureOboError> {
        let body = url::form_urlencoded::Serializer::new(String::new())
            .extend_pairs([
                ("grant_type", fastmcp_oauth::JWT_BEARER_GRANT_TYPE),
                ("requested_token_use", "on_behalf_of"),
                ("client_id", &self.client_id),
                ("client_secret", &self.secret),
                ("assertion", assertion),
                ("scope", scope),
            ])
            .finish();
        let mut response = self
            .http
            .post(&self.url)
            .header("accept", "application/json")
            .header("content-type", "application/x-www-form-urlencoded")
            .body(body)
            .send()
            .await
            .map_err(unavailable)?;
        let status = response.status().as_u16();
        let mut bytes = Vec::new();
        while let Some(chunk) = response.chunk().await.map_err(unavailable)? {
            if bytes.len() + chunk.len() > 1_048_576 {
                return Err(AzureOboError::Refused(status));
            }
            bytes.extend_from_slice(&chunk);
        }
        let result: Value =
            serde_json::from_slice(&bytes).map_err(|_| AzureOboError::Refused(status))?;
        if status != 200 || result.get("error").is_some() {
            // A response may echo submitted data. Only expose codes the
            // OAuth library recognizes, never the provider's description.
            let known = [
                TokenErrorCode::InvalidRequest,
                TokenErrorCode::InvalidClient,
                TokenErrorCode::InvalidGrant,
                TokenErrorCode::UnauthorizedClient,
                TokenErrorCode::UnsupportedGrantType,
                TokenErrorCode::InvalidScope,
                TokenErrorCode::InvalidTarget,
            ];
            let code = known.into_iter().find(|c| result["error"] == c.as_str());
            return Err(code.map_or(AzureOboError::Refused(status), AzureOboError::OAuth));
        }
        let token = result["access_token"]
            .as_str()
            .filter(|s| !s.is_empty())
            .ok_or(AzureOboError::Refused(status))?;
        Ok((token.into(), lifetime(&result["expires_in"])))
    }
}

fn unavailable(_: reqwest::Error) -> AzureOboError {
    AzureOboError::Unavailable
}

fn lifetime(value: &Value) -> Duration {
    let seconds = value
        .as_f64()
        .or_else(|| value.as_str()?.parse().ok())
        .filter(|n| n.is_finite())
        .unwrap_or_default();
    Duration::try_from_secs_f64(seconds.min(86400.0))
        .unwrap_or_default()
        .saturating_sub(Duration::from_mins(5))
}

type Key = [u8; 32];
#[derive(Default)]
struct Cache(VecDeque<(Key, String, Instant)>);

impl Cache {
    fn get(&mut self, key: &Key, now: Instant) -> Option<String> {
        let index = self.0.iter().position(|(k, _, _)| k == key)?;
        let entry = self.0.remove(index)?;
        if now >= entry.2 {
            return None;
        }
        let token = entry.1.clone();
        self.0.push_back(entry);
        Some(token)
    }
    fn put(&mut self, key: Key, token: &str, until: Instant) {
        self.0.retain(|(k, _, _)| *k != key);
        if self.0.len() == 128 {
            self.0.pop_front();
        }
        self.0.push_back((key, token.into(), until));
    }
}
#[cfg(test)]
mod tests {
    use super::*;
    use axum::{Router, routing::post};
    use fastmcp::{AccessToken, CancellationToken, FastMCP, RequestSnapshot};
    use serde_json::json;
    use std::sync::Arc;
    use std::sync::atomic::{AtomicUsize, Ordering};

    #[test]
    fn lifetime_is_bounded_and_has_a_refresh_margin() {
        assert_eq!(lifetime(&json!(0)), Duration::ZERO);
        assert_eq!(lifetime(&json!(-1)), Duration::ZERO);
        assert_eq!(lifetime(&json!("invalid")), Duration::ZERO);
        assert_eq!(lifetime(&json!("NaN")), Duration::ZERO);
        assert_eq!(lifetime(&Value::Null), Duration::ZERO);
        assert_eq!(lifetime(&json!("301")), Duration::from_secs(1));
        assert_eq!(lifetime(&json!(999_999)), Duration::from_mins(1435));
    }

    #[test]
    fn cache_expires_and_evicts_the_least_recently_used_entry() {
        let mut cache = Cache::default();
        let now = Instant::now();
        for n in 0..128 {
            cache.put([n; 32], "first", now + Duration::from_secs(5));
        }
        assert!(cache.get(&[0; 32], now).is_some());
        cache.put([128; 32], "next", now + Duration::from_secs(5));
        assert!(cache.get(&[1; 32], now).is_none());
        assert!(cache.get(&[0; 32], now + Duration::from_secs(5)).is_none());
        cache.put([128; 32], "new", now + Duration::from_secs(10));
        assert_eq!(cache.get(&[128; 32], now).as_deref(), Some("new"));
    }

    fn request(assertion: Option<&str>) -> Context {
        let token = assertion.map(|s| AccessToken::new(s, "app", []));
        let snapshot: RequestSnapshot = serde_json::from_value(json!({
            "requestId":42,"method":"tools/call","meta":{},"accessToken":token
        }))
        .unwrap();
        Context::detached(
            &FastMCP::new("fixture").handle(),
            snapshot,
            (),
            CancellationToken::new(),
        )
        .unwrap()
    }

    async fn delegate(app: Router) -> (AzureObo, tokio::task::JoinHandle<()>) {
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let endpoint = format!("http://{}/token", listener.local_addr().unwrap());
        let server = tokio::spawn(async move { axum::serve(listener, app).await.unwrap() });
        let client = AzureObo::new(endpoint, "app", "fixture").unwrap();
        (client, server)
    }

    #[tokio::test]
    async fn delegation_is_scoped_to_the_request_identity_and_permissions() {
        let calls = Arc::new(AtomicUsize::new(0));
        let count = calls.clone();
        let app = Router::new().route(
            "/token",
            post(move |body: String| async move {
                let fields: std::collections::HashMap<_, _> =
                    url::form_urlencoded::parse(body.as_bytes()).collect();
                assert_eq!(fields["grant_type"], fastmcp_oauth::JWT_BEARER_GRANT_TYPE);
                assert_eq!(fields["requested_token_use"], "on_behalf_of");
                assert_eq!(fields["client_id"], "app");
                assert_eq!(fields["client_secret"], "fixture");
                let n = count.fetch_add(1, Ordering::Relaxed);
                json!({"access_token":format!("{}-{n}",fields["assertion"]),"expires_in":3600})
                    .to_string()
            }),
        );
        let (client, server) = delegate(app).await;
        assert!(!format!("{client:?}").contains("fixture"));
        assert!(client.token(&request(None), &["scope"]).await.is_err());
        let alice = request(Some("alice"));
        assert!(client.token(&alice, &[]).await.is_err());
        assert_eq!(
            client.token(&alice, &["read", "write"]).await.unwrap(),
            "alice-0"
        );
        assert_eq!(
            client
                .token(&alice, &["write", "read", "write"])
                .await
                .unwrap(),
            "alice-0"
        );
        assert_eq!(client.token(&alice, &["read"]).await.unwrap(), "alice-1");
        assert_eq!(
            client
                .token(&request(Some("bob")), &["read"])
                .await
                .unwrap(),
            "bob-2"
        );
        assert_eq!(calls.load(Ordering::Relaxed), 3);
        server.abort();
    }

    #[rstest::rstest]
    #[case(400,"fixture".into())]
    #[case(200,"not JSON".into())]
    #[case(200,"{}".into())]
    #[case(200,"x".repeat(1_048_577))]
    #[tokio::test]
    async fn unusable_responses_do_not_reach_the_caller(#[case] status: u16, #[case] body: String) {
        let app = Router::new().route(
            "/token",
            post(move || async move { (axum::http::StatusCode::from_u16(status).unwrap(), body) }),
        );
        let (client, server) = delegate(app).await;
        let error = client
            .token(&request(Some("alice")), &["read"])
            .await
            .unwrap_err();
        server.abort();
        assert!(matches!(error, AzureOboError::Refused(code) if code == status));
        assert!(!error.to_string().contains("fixture"));
    }

    #[tokio::test]
    async fn an_unavailable_endpoint_fails_the_exchange() {
        let client = AzureObo::new("invalid".into(), "app", "fixture").unwrap();
        let result = client.token(&request(Some("alice")), &["read"]).await;
        assert!(matches!(result, Err(AzureOboError::Unavailable)));
    }

    #[tokio::test]
    async fn short_lived_delegation_is_never_reused() {
        let calls = Arc::new(AtomicUsize::new(0));
        let count = calls.clone();
        let app = Router::new().route(
            "/token",
            post(move || async move {
                let n = count.fetch_add(1, Ordering::Relaxed);
                json!({"access_token":format!("local-{n}"),"expires_in":300}).to_string()
            }),
        );
        let (client, server) = delegate(app).await;
        let ctx = request(Some("alice"));
        assert_eq!(client.token(&ctx, &["read"]).await.unwrap(), "local-0");
        assert_eq!(client.token(&ctx, &["read"]).await.unwrap(), "local-1");
        server.abort();
    }

    #[rstest::rstest]
    #[case("invalid_grant", "invalid_grant")]
    #[case("invalid_client", "invalid_client")]
    #[case("untrusted", "HTTP 400")]
    #[tokio::test]
    async fn reports_only_known_oauth_codes(#[case] code: &'static str, #[case] expected: &str) {
        let app = Router::new().route(
            "/token",
            post(move || async move {
                (
                    axum::http::StatusCode::BAD_REQUEST,
                    json!({"error":code,"error_description":"private details"}).to_string(),
                )
            }),
        );
        let (client, server) = delegate(app).await;
        let error = client
            .token(&request(Some("alice")), &["read"])
            .await
            .unwrap_err();
        server.abort();
        let message = error.to_string();
        assert!(message.contains(expected), "{message}");
        assert!(!message.contains("untrusted"));
        assert!(!message.contains("private details"));
    }
}
