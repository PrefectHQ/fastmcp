//! The HS256 tokens an [`OAuthProxy`](crate::OAuthProxy) gives its
//! clients: Python `FastMCP`'s `JWTIssuer`, with the same claims and key,
//! so a Rust proxy and a Python proxy verify each other's tokens.
//!
//! They are reference tokens: each carries a `jti` that names the grant's
//! upstream tokens, which the proxy checks on every request.

use std::{sync::Arc, time::UNIX_EPOCH};

use base64::{Engine as _, engine::general_purpose::URL_SAFE_NO_PAD};
use fastmcp::store::Clock;
use jsonwebtoken::{Algorithm, DecodingKey, EncodingKey, crypto::aws_lc::DEFAULT_PROVIDER};
use serde_json::{Map, Value};

/// The `token_use` of an access token.  An access token carries none,
/// which reads as this.
pub(crate) const ACCESS: &str = "access";
/// The `token_use` of a refresh token.
pub(crate) const REFRESH: &str = "refresh";

/// The header of every token, in the order jsonwebtoken writes it.
const HEADER: &str = r#"{"typ":"JWT","alg":"HS256"}"#;

/// `claims` as an HS256 JWT signed with `key`.
///
/// The aws-lc-rs backend signs and verifies directly, as
/// fastmcp-sdk-auth's verifier does, so the tokens work whatever provider
/// the application installs as jsonwebtoken's process default.  With both
/// of jsonwebtoken's backends turned on there is no default, and
/// `jsonwebtoken::encode` panics.
pub(crate) fn sign(claims: &Map<String, Value>, key: &EncodingKey) -> String {
    let payload = Value::Object(claims.clone()).to_string();
    let input = format!(
        "{}.{}",
        URL_SAFE_NO_PAD.encode(HEADER),
        URL_SAFE_NO_PAD.encode(payload)
    );
    // HMAC over bytes with a key jsonwebtoken accepted cannot fail.
    let signature = (DEFAULT_PROVIDER.signer_factory)(&Algorithm::HS256, key)
        .ok()
        .and_then(|signer| signer.try_sign(input.as_bytes()).ok())
        .unwrap_or_default();
    format!("{input}.{}", URL_SAFE_NO_PAD.encode(signature))
}

/// The claims of `token` when it is an HS256 JWT that `key` signed.
fn verified_claims(token: &str, key: &DecodingKey) -> Option<Map<String, Value>> {
    let (input, signature) = token.rsplit_once('.')?;
    let (header, payload) = input.split_once('.')?;
    let header: Map<String, Value> =
        serde_json::from_slice(&URL_SAFE_NO_PAD.decode(header).ok()?).ok()?;
    if header.get("alg").and_then(Value::as_str) != Some("HS256") {
        return None;
    }
    let signature = URL_SAFE_NO_PAD.decode(signature).ok()?;
    let verifier = (DEFAULT_PROVIDER.verifier_factory)(&Algorithm::HS256, key).ok()?;
    verifier.verify(input.as_bytes(), &signature).ok()?;
    serde_json::from_slice(&URL_SAFE_NO_PAD.decode(payload).ok()?).ok()
}

/// What a token the proxy issues carries besides its own claims.
#[derive(Debug, Default)]
pub(crate) struct Grant<'a> {
    pub(crate) client_id: &'a str,
    pub(crate) scopes: &'a [String],
    pub(crate) jti: &'a str,
    pub(crate) expires_in: i64,
    pub(crate) upstream_claims: Option<&'a Map<String, Value>>,
}

/// Issues and checks the proxy's tokens for one issuer and audience.
#[derive(Clone)]
pub(crate) struct JwtIssuer {
    pub(crate) issuer: String,
    pub(crate) audience: String,
    encoding: EncodingKey,
    decoding: DecodingKey,
    clock: Arc<dyn Clock>,
}

// Written by hand so that the key never reaches a log.
impl std::fmt::Debug for JwtIssuer {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("JwtIssuer")
            .field("issuer", &self.issuer)
            .field("audience", &self.audience)
            .finish_non_exhaustive()
    }
}

impl JwtIssuer {
    /// An issuer that signs with the UTF-8 bytes of `key`, the base64url
    /// text of the derived signing key, as Python does, or `None` for an
    /// empty key.
    pub(crate) fn new(
        issuer: String,
        audience: String,
        key: &str,
        clock: Arc<dyn Clock>,
    ) -> Option<Self> {
        Some(Self {
            issuer,
            audience,
            encoding: EncodingKey::from_secret(key.as_bytes()).ok()?,
            decoding: DecodingKey::from_secret(key.as_bytes()).ok()?,
            clock,
        })
    }

    fn now(&self) -> i64 {
        let since = self.clock.now().duration_since(UNIX_EPOCH);
        since.map_or(0, |d| i64::try_from(d.as_secs()).unwrap_or(i64::MAX))
    }

    fn issue(&self, grant: &Grant<'_>, extra: &[(&str, &str)]) -> String {
        let now = self.now();
        let mut claims = Map::new();
        claims.insert("iss".into(), self.issuer.clone().into());
        claims.insert("aud".into(), self.audience.clone().into());
        claims.insert("client_id".into(), grant.client_id.into());
        claims.insert("scope".into(), grant.scopes.join(" ").into());
        claims.insert("exp".into(), now.saturating_add(grant.expires_in).into());
        claims.insert("iat".into(), now.into());
        claims.insert("jti".into(), grant.jti.into());
        for (name, value) in extra {
            claims.insert((*name).into(), (*value).into());
        }
        if let Some(upstream) = grant.upstream_claims.filter(|c| !c.is_empty()) {
            claims.insert("upstream_claims".into(), Value::Object(upstream.clone()));
        }
        sign(&claims, &self.encoding)
    }

    /// An access token for `grant`.
    pub(crate) fn access_token(&self, grant: &Grant<'_>) -> String {
        self.issue(grant, &[])
    }

    /// An access token for `grant` with `extra` claims, such as the
    /// subject of a token issued for an identity assertion.
    pub(crate) fn access_token_with(&self, grant: &Grant<'_>, extra: &[(&str, &str)]) -> String {
        self.issue(grant, extra)
    }

    /// A refresh token for `grant` that names its grant ID, which stays
    /// the same across rotations, so revocation can end the grant without
    /// reading the store.
    pub(crate) fn refresh_token(&self, grant: &Grant<'_>, grant_id: &str) -> String {
        self.issue(grant, &[("token_use", REFRESH), ("grant", grant_id)])
    }

    /// The claims of a token this issuer signed for `token_use`, which has
    /// not expired and names this issuer and audience, and a `jti`.
    ///
    /// Python's `JWTIssuer` accepts a token without `exp`; this one does
    /// not, so a token signed with the key by mistake cannot last forever.
    /// An `aud` list is refused, as in Python.
    pub(crate) fn verify(&self, token: &str, token_use: &str) -> Option<Map<String, Value>> {
        let claims = verified_claims(token, &self.decoding)?;
        let text = |name: &str| claims.get(name).and_then(Value::as_str);
        let used_for = match claims.get("token_use") {
            None => Some(ACCESS),
            Some(value) => value.as_str(),
        };
        #[expect(
            clippy::cast_precision_loss,
            reason = "a time in seconds is far below 2^52"
        )]
        let live = claims
            .get("exp")
            .and_then(Value::as_f64)
            .is_some_and(|exp| exp >= self.now() as f64);
        let valid = used_for == Some(token_use)
            && live
            && text("iss") == Some(self.issuer.as_str())
            && text("aud") == Some(self.audience.as_str())
            && text("jti").is_some_and(|jti| !jti.is_empty());
        valid.then_some(claims)
    }
}

#[cfg(test)]
mod tests {
    use std::{
        sync::Arc,
        time::{Duration, SystemTime},
    };

    use fastmcp::store::ManualClock;
    use jsonwebtoken::EncodingKey;
    use rstest::rstest;
    use serde_json::{Value, json};

    use super::{ACCESS, Grant, JwtIssuer, REFRESH, sign};

    const KEY: &str = "mDusPzt0pgHJnNoduqor68Llleimv_qHiRQVGK1SM5c=";

    fn issuer() -> (JwtIssuer, ManualClock) {
        let clock = ManualClock::new(SystemTime::now());
        let issuer = JwtIssuer::new(
            "http://localhost:8000/".into(),
            "http://localhost:8000/mcp".into(),
            KEY,
            Arc::new(clock.clone()),
        )
        .unwrap();
        (issuer, clock)
    }

    fn grant() -> Grant<'static> {
        Grant {
            client_id: "c",
            scopes: &[],
            jti: "j",
            expires_in: 60,
            upstream_claims: None,
        }
    }

    /// A token with `claims` merged over a valid access token's.
    fn signed(claims: &Value) -> String {
        let mut all = json!({
            "iss": "http://localhost:8000/", "aud": "http://localhost:8000/mcp",
            "client_id": "c", "scope": "", "jti": "j",
            "exp": SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap().as_secs() + 60,
        });
        for (name, value) in claims.as_object().unwrap() {
            if value.is_null() {
                all.as_object_mut().unwrap().remove(name);
            } else {
                all[name] = value.clone();
            }
        }
        let key = EncodingKey::from_secret(KEY.as_bytes()).unwrap();
        sign(all.as_object().unwrap(), &key)
    }

    #[rstest]
    #[case::valid(json!({}), true)]
    #[case::no_exp(json!({"exp": null}), false)]
    #[case::exp_as_text(json!({"exp": "9999999999"}), false)]
    #[case::other_issuer(json!({"iss": "http://other/"}), false)]
    #[case::other_audience(json!({"aud": "http://other/mcp"}), false)]
    #[case::audience_list(json!({"aud": ["http://localhost:8000/mcp"]}), false)]
    #[case::no_jti(json!({"jti": null}), false)]
    #[case::empty_jti(json!({"jti": ""}), false)]
    #[case::refresh_use(json!({"token_use": "refresh"}), false)]
    #[case::use_not_text(json!({"token_use": 1}), false)]
    fn an_access_token_must_carry_the_claims_python_writes(
        #[case] claims: Value,
        #[case] valid: bool,
    ) {
        let (issuer, _) = issuer();
        assert_eq!(issuer.verify(&signed(&claims), ACCESS).is_some(), valid);
    }

    #[test]
    fn a_token_of_another_key_or_algorithm_is_refused() {
        let (issuer, _) = issuer();
        let other = EncodingKey::from_secret(b"another key").unwrap();
        let other = sign(json!({"jti": "j"}).as_object().unwrap(), &other);
        let unsigned = "eyJhbGciOiJub25lIn0.eyJqdGkiOiJqIn0.";
        assert_eq!(
            (
                issuer.verify(&other, ACCESS),
                issuer.verify(unsigned, ACCESS)
            ),
            (None, None)
        );
    }

    #[rstest]
    #[case::one_part("eyJhbGciOiJIUzI1NiJ9")]
    #[case::two_parts("eyJhbGciOiJIUzI1NiJ9.e30")]
    #[case::header_not_base64("!!.e30.c2ln")]
    #[case::header_not_json("bm90IGpzb24.e30.c2ln")]
    #[case::signature_not_base64("eyJhbGciOiJIUzI1NiJ9.e30.!!")]
    #[case::wrong_signature("eyJhbGciOiJIUzI1NiJ9.e30.c2ln")]
    fn a_malformed_token_is_refused(#[case] token: &str) {
        let (issuer, _) = issuer();
        assert_eq!(issuer.verify(token, ACCESS), None);
    }

    #[test]
    fn a_token_expires_after_its_lifetime() {
        let (issuer, clock) = issuer();
        let token = issuer.access_token(&grant());

        clock.advance(Duration::from_secs(61));

        assert!(issuer.verify(&token, ACCESS).is_none());
    }

    #[test]
    fn a_refresh_token_names_its_use_and_grant() {
        let (issuer, _) = issuer();
        let claims = json!({"sub": "alice"});
        let grant = Grant {
            upstream_claims: claims.as_object(),
            ..grant()
        };
        let token = issuer.refresh_token(&grant, "g");

        let claims = issuer.verify(&token, REFRESH).unwrap();

        assert_eq!(
            (
                &claims["token_use"],
                &claims["grant"],
                &claims["upstream_claims"],
                issuer.verify(&token, ACCESS)
            ),
            (
                &json!("refresh"),
                &json!("g"),
                &json!({"sub": "alice"}),
                None
            )
        );
    }

    #[test]
    fn empty_upstream_claims_are_left_out() {
        let (issuer, _) = issuer();
        let empty = serde_json::Map::new();
        let grant = Grant {
            upstream_claims: Some(&empty),
            ..grant()
        };
        let claims = issuer.verify(&issuer.access_token(&grant), ACCESS).unwrap();
        assert!(!claims.contains_key("upstream_claims"));
    }

    #[test]
    fn the_debug_form_leaves_out_the_key() {
        let (issuer, _) = issuer();
        assert!(!format!("{issuer:?}").contains(KEY));
    }

    #[test]
    fn a_clock_before_the_epoch_reads_as_zero() {
        let clock = ManualClock::new(SystemTime::UNIX_EPOCH - Duration::from_secs(5));
        let issuer = JwtIssuer::new("i".into(), "a".into(), KEY, Arc::new(clock)).unwrap();
        assert_eq!(issuer.now(), 0);
    }

    #[test]
    fn an_empty_key_makes_no_issuer() {
        let clock = ManualClock::new(SystemTime::now());
        assert!(JwtIssuer::new("i".into(), "a".into(), "", Arc::new(clock)).is_none());
    }
}
