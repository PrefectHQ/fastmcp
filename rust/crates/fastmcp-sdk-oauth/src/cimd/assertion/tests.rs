use std::{
    future::{Future, ready},
    sync::Arc,
    time::{Duration, SystemTime, UNIX_EPOCH},
};

use fastmcp::store::{AnyStore, MemoryStore, Store, StoreError, Ttl};
use fastmcp_auth::testing::RsaKeyPair;
use rstest::rstest;
use serde_json::{Map, Value, json};

use super::{AssertionValidator, KeySets, check_claims};
use crate::cimd::{
    CimdDocument,
    clock::Clock,
    limits::{FetchSlots, Limits},
    testing::{FakeTransport, Logs, ManualClock, Reply},
};

const CLIENT: &str = "https://client.example.com/oauth/metadata.json";
const ENDPOINT: &str = "https://auth.example.com/token";
const JWKS: &str = "https://client.example.com/jwks.json";

fn now() -> f64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap()
        .as_secs_f64()
        .floor()
}

/// A validator whose key sets come from `transport`.
fn validator_on(transport: Arc<FakeTransport>, clock: Clock) -> AssertionValidator {
    let key_sets = KeySets::new(
        transport,
        clock.clone(),
        Duration::from_secs(30),
        Limits::default(),
        FetchSlots::default(),
    );
    AssertionValidator::new(clock, key_sets, 1000, AnyStore::new(MemoryStore::new()))
}

fn validator_with(clock: Clock, store: AnyStore, max_jtis: usize) -> AssertionValidator {
    let key_sets = KeySets::new(
        Arc::new(FakeTransport::default()),
        clock.clone(),
        Duration::from_secs(30),
        Limits::default(),
        FetchSlots::default(),
    );
    AssertionValidator::new(clock, key_sets, max_jtis, store)
}

fn validator() -> AssertionValidator {
    validator_with(Clock::system(), AnyStore::new(MemoryStore::new()), 1000)
}

/// A transport that serves `keys` at [`JWKS`].
fn serving_keys(keys: &Value) -> Arc<FakeTransport> {
    let transport = Arc::new(FakeTransport::default());
    transport.serve(JWKS, Reply::json(keys, &[]));
    transport
}

fn document(keys: &Value) -> CimdDocument {
    let mut document = json!({"client_id": CLIENT, "redirect_uris": ["http://localhost/cb"], "token_endpoint_auth_method": "private_key_jwt"});
    document
        .as_object_mut()
        .unwrap()
        .extend(keys.as_object().unwrap().clone());
    CimdDocument::from_json(document.to_string().as_bytes()).unwrap()
}

fn claims(jti: &str) -> Value {
    let now = now();
    json!({"iss": CLIENT, "sub": CLIENT, "aud": ENDPOINT, "iat": now, "exp": now + 60.0, "jti": jti})
}

/// A token with `header`, which is not signed.
fn unsigned(header: &Value) -> String {
    use base64::Engine as _;
    let encode =
        |value: &Value| base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(value.to_string());
    format!("{}.{}.c2ln", encode(header), encode(&json!({})))
}

#[tokio::test]
async fn an_assertion_signed_by_a_key_from_the_jwks_uri_is_accepted_once() {
    let key = RsaKeyPair::generate("k");
    let transport = serving_keys(&json!({"keys": [key.jwk()]}));
    let validator = validator_on(transport.clone(), Clock::system());
    let doc = document(&json!({"jwks_uri": JWKS}));
    let assertion = key.token(&claims("one"));
    let first = validator.validate(&assertion, CLIENT, ENDPOINT, &doc).await;
    let replayed = validator.validate(&assertion, CLIENT, ENDPOINT, &doc).await;
    validator
        .validate(&key.token(&claims("two")), CLIENT, ENDPOINT, &doc)
        .await
        .unwrap();
    let fetches = transport.requests().len();
    assert_eq!(
        (first, replayed, fetches),
        (
            Ok(()),
            Err("Assertion replay detected: jti one already used".to_owned()),
            1
        )
    );
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn concurrent_copies_of_one_assertion_are_accepted_once() {
    let key = RsaKeyPair::generate("k");
    let validator = Arc::new(validator());
    let doc = Arc::new(document(&json!({"jwks": {"keys": [key.jwk()]}})));
    let assertion = Arc::new(key.token(&claims("shared")));
    let tasks: Vec<_> = (0..8)
        .map(|_| {
            let (validator, doc, assertion) = (validator.clone(), doc.clone(), assertion.clone());
            tokio::spawn(async move {
                validator
                    .validate(&assertion, CLIENT, ENDPOINT, &doc)
                    .await
                    .is_ok()
            })
        })
        .collect();
    let mut accepted = 0;
    for task in tasks {
        accepted += usize::from(task.await.unwrap());
    }
    assert_eq!(accepted, 1);
}

#[tokio::test(flavor = "current_thread")]
async fn an_inline_key_without_the_named_kid_is_used_when_it_is_the_only_one() {
    let (logs, _guard) = Logs::capture();
    let key = RsaKeyPair::generate("signing");
    let mut jwk = key.jwk();
    jwk["kid"] = json!("published");
    let result = validator()
        .validate(
            &key.token(&claims("j")),
            CLIENT,
            ENDPOINT,
            &document(&json!({"jwks": {"keys": [jwk]}})),
        )
        .await;
    assert_eq!(
        (result, logs.messages()),
        (
            Ok(()),
            vec!["No matching kid in JWKS, using single available key".to_owned()]
        )
    );
}

#[rstest]
#[case::no_keys(json!({"jwks": {"keys": []}}), "JWKS document contains no keys")]
#[case::keys_not_a_list(json!({"jwks": {"keys": "text-from-the-document"}}), "JWKS document contains no keys")]
#[case::no_match(json!({"jwks": {"keys": [{"kid": "a"}, {"kid": "b"}]}}), "No matching key found for kid=signing in JWKS")]
#[case::unconvertible(json!({"jwks": {"keys": [{"kty": "text-from-the-document"}]}}), "Failed to convert JWK to PEM")]
#[case::not_an_object(json!({"jwks": {"keys": ["text-from-the-document"]}}), "Failed to convert JWK to PEM")]
#[case::wrong_key_type(json!({"jwks": {"keys": [{"kty": "EC", "crv": "P-256", "x": "f83OJ3D2xF1Bg8vub9tLe1gHMzV76e8Tus9uPHvRVEU", "y": "x_FEzRu9m36HLN_tue659LNpXW6pCyStikYjKIWI5a0"}]}}), "Invalid JWT assertion")]
#[case::empty_jwks(json!({"jwks": {}}), "CIMD document must have jwks_uri or jwks for private_key_jwt")]
#[case::no_keys_at_all(json!({}), "CIMD document must have jwks_uri or jwks for private_key_jwt")]
#[tokio::test]
async fn a_document_without_a_usable_key_refuses_in_fixed_words(
    #[case] keys: Value,
    #[case] expected: &str,
) {
    let key = RsaKeyPair::generate("signing");
    let result = validator()
        .validate(&key.token(&claims("j")), CLIENT, ENDPOINT, &document(&keys))
        .await;
    assert_eq!(result, Err(expected.to_owned()));
}

#[tokio::test(flavor = "current_thread")]
async fn an_assertion_signed_by_another_key_is_invalid_and_the_reason_is_only_logged() {
    let (logs, _guard) = Logs::capture();
    let published = RsaKeyPair::generate("k");
    let other = RsaKeyPair::generate("k");
    let doc = document(&json!({"jwks": {"keys": [published.jwk()]}}));
    let result = validator()
        .validate(&other.token(&claims("j")), CLIENT, ENDPOINT, &doc)
        .await;
    let logged = format!(
        "CIMD client assertion did not verify client_id={CLIENT:?} error=invalid token: the signature does not verify"
    );
    assert_eq!(
        (result, logs.messages()),
        (Err("Invalid JWT assertion".to_owned()), vec![logged])
    );
}

#[tokio::test(flavor = "current_thread", start_paused = true)]
async fn a_key_set_that_never_arrives_is_invalid_and_the_reason_is_only_logged() {
    let (logs, _guard) = Logs::capture();
    let key = RsaKeyPair::generate("k");
    let transport = Arc::new(FakeTransport::default());
    transport.serve(JWKS, Reply::Hang);
    let result = validator_on(transport, Clock::system())
        .validate(
            &key.token(&claims("j")),
            CLIENT,
            ENDPOINT,
            &document(&json!({"jwks_uri": JWKS})),
        )
        .await;
    let logged = format!(
        "CIMD client assertion has no key client_id={CLIENT:?} error=failed to fetch JWKS: no answer within 30s from {JWKS}"
    );
    assert_eq!(
        (result, logs.messages()),
        (Err("Invalid JWT assertion".to_owned()), vec![logged])
    );
}

/// The reviewer's churn: many documents that share one `jwks_uri`, each
/// with assertions in every algorithm, fetch the key set once.
#[tokio::test]
async fn documents_and_algorithms_that_share_a_jwks_uri_fetch_it_once() {
    let key = RsaKeyPair::generate("k");
    let transport = serving_keys(&json!({"keys": [key.jwk()]}));
    let validator = validator_on(transport.clone(), Clock::system());
    let doc = document(&json!({"jwks_uri": JWKS}));
    let mut refused = 0;
    for client in 0..13 {
        for alg in super::ASSERTION_ALGORITHMS {
            let assertion = unsigned(&json!({"alg": alg, "kid": "k"}));
            let client_id = format!("{CLIENT}{client}");
            let result = validator
                .validate(&assertion, &client_id, ENDPOINT, &doc)
                .await;
            refused += usize::from(result == Err("Invalid JWT assertion".to_owned()));
        }
    }
    assert_eq!((refused, transport.requests().len()), (104, 1));
}

#[rstest]
#[case::not_a_key(json!({"keys": [{"kty": "RSA", "kid": "k"}]}))]
#[case::no_key(json!({"keys": []}))]
#[tokio::test]
async fn a_key_set_without_a_usable_key_is_invalid(#[case] keys: Value) {
    let key = RsaKeyPair::generate("k");
    let result = validator_on(serving_keys(&keys), Clock::system())
        .validate(
            &key.token(&claims("j")),
            CLIENT,
            ENDPOINT,
            &document(&json!({"jwks_uri": JWKS})),
        )
        .await;
    assert_eq!(result, Err("Invalid JWT assertion".to_owned()));
}

#[rstest]
#[case::not_a_jwt("not-a-jwt".to_owned(), "Invalid JWT assertion")]
#[case::header_not_json("e30x.e30.c2ln".to_owned(), "Invalid JWT assertion")]
#[case::none(unsigned(&json!({"alg": "none"})), "Unsupported assertion algorithm: 'none'")]
#[case::hmac(unsigned(&json!({"alg": "HS256"})), "Unsupported assertion algorithm: 'HS256'")]
#[case::es512(unsigned(&json!({"alg": "ES512"})), "Unsupported assertion algorithm: 'ES512'")]
#[case::lower_case(unsigned(&json!({"alg": "rs256"})), "Unsupported assertion algorithm: 'rs256'")]
#[case::missing(unsigned(&json!({})), "Unsupported assertion algorithm: None")]
#[case::null(unsigned(&json!({"alg": null})), "Unsupported assertion algorithm: None")]
#[case::number(unsigned(&json!({"alg": 5})), "Unsupported assertion algorithm: 5")]
#[case::boolean(unsigned(&json!({"alg": true})), "Unsupported assertion algorithm: True")]
#[case::false_boolean(unsigned(&json!({"alg": false})), "Unsupported assertion algorithm: False")]
#[tokio::test]
async fn an_assertion_with_an_unusable_header_is_refused(
    #[case] assertion: String,
    #[case] expected: &str,
) {
    let result = validator()
        .validate(
            &assertion,
            CLIENT,
            ENDPOINT,
            &document(&json!({"jwks": {"keys": [{}]}})),
        )
        .await;
    assert_eq!(result, Err(expected.to_owned()));
}

const NOW: f64 = 1_700_000_000.0;

#[rstest]
#[case::valid(json!({"exp": NOW + 60.0, "iat": NOW, "sub": CLIENT, "jti": "j"}), Ok(("j", NOW + 60.0)))]
#[case::no_exp(json!({"sub": CLIENT, "jti": "j"}), Err("Assertion must include exp claim"))]
#[case::zero_exp(json!({"exp": 0, "sub": CLIENT, "jti": "j"}), Err("Assertion must include exp claim"))]
#[case::exp_not_a_number(json!({"exp": "soon", "sub": CLIENT, "jti": "j"}), Err("Assertion must include exp claim"))]
#[case::expired(json!({"exp": NOW - 31.0, "sub": CLIENT, "jti": "j"}), Err("Assertion has expired"))]
#[case::boolean_exp(json!({"exp": true, "sub": CLIENT, "jti": "j"}), Err("Assertion has expired"))]
#[case::within_skew(json!({"exp": NOW - 30.0, "sub": CLIENT, "jti": "j"}), Ok(("j", NOW - 30.0)))]
#[case::iat_ahead(json!({"exp": NOW + 60.0, "iat": NOW + 31.0, "sub": CLIENT, "jti": "j"}), Err("Assertion iat is in the future"))]
#[case::iat_not_a_number(json!({"exp": NOW + 60.0, "iat": "now", "sub": CLIENT, "jti": "j"}), Err("Assertion iat must be a number"))]
#[case::iat_an_object(json!({"exp": NOW + 60.0, "iat": {"a": 1}, "sub": CLIENT, "jti": "j"}), Err("Assertion iat must be a number"))]
#[case::too_long(json!({"exp": 1_700_000_600, "iat": 1_700_000_000, "sub": CLIENT, "jti": "j"}), Err("Assertion lifetime too long: 600s (max 300s)"))]
#[case::too_long_float(json!({"exp": NOW + 600.0, "iat": NOW - 0.5, "sub": CLIENT, "jti": "j"}), Err("Assertion lifetime too long: 600.5s (max 300s)"))]
#[case::no_iat_too_far(json!({"exp": NOW + 301.0, "sub": CLIENT, "jti": "j"}), Err("Assertion exp too far in future (max 300s)"))]
#[case::empty_iat_list(json!({"exp": NOW + 301.0, "iat": [], "sub": CLIENT, "jti": "j"}), Err("Assertion exp too far in future (max 300s)"))]
#[case::other_sub(json!({"exp": NOW + 60.0, "sub": "someone", "jti": "j"}), Err("Assertion sub claim must be https://client.example.com/oauth/metadata.json"))]
#[case::no_jti(json!({"exp": NOW + 60.0, "sub": CLIENT}), Err("Assertion must include jti claim"))]
#[case::empty_jti(json!({"exp": NOW + 60.0, "sub": CLIENT, "jti": ""}), Err("Assertion must include jti claim"))]
#[case::null_jti(json!({"exp": NOW + 60.0, "sub": CLIENT, "jti": null}), Err("Assertion must include jti claim"))]
#[case::numeric_jti(json!({"exp": NOW + 60.0, "sub": CLIENT, "jti": 5}), Err("Assertion jti claim must be a string"))]
#[case::list_jti(json!({"exp": NOW + 60.0, "sub": CLIENT, "jti": ["j"]}), Err("Assertion jti claim must be a string"))]
fn claims_follow_pythons_rules(#[case] claims: Value, #[case] expected: Result<(&str, f64), &str>) {
    let claims: Map<String, Value> = claims.as_object().unwrap().clone();
    assert_eq!(
        check_claims(&claims, CLIENT, NOW),
        expected.map_err(str::to_owned)
    );
}

#[tokio::test(flavor = "current_thread")]
async fn only_the_client_over_its_share_of_jtis_is_refused() {
    let (logs, _guard) = Logs::capture();
    let clock = ManualClock::at(NOW);
    let validator = validator_with(clock.clock(), AnyStore::new(MemoryStore::new()), 2);
    validator
        .remember_jti("a", "1", NOW + 10.0, NOW)
        .await
        .unwrap();
    validator
        .remember_jti("a", "2", NOW + 10.0, NOW)
        .await
        .unwrap();
    let over = validator.remember_jti("a", "3", NOW + 10.0, NOW).await;
    let other_client = validator.remember_jti("b", "1", NOW + 10.0, NOW).await;
    let after_expiry = validator
        .remember_jti("a", "3", NOW + 100.0, NOW + 41.0)
        .await;
    let logged =
        "a CIMD client has too many live assertions, possible attack client_id=\"a\" max=2";
    assert_eq!(
        (over, other_client, after_expiry, logs.messages()),
        (
            Err("Server overloaded, please retry".to_owned()),
            Ok(()),
            Ok(()),
            vec![logged.to_owned()]
        )
    );
}

#[tokio::test]
async fn a_jti_another_replica_recorded_is_refused() {
    let store = AnyStore::new(MemoryStore::new());
    let first = validator_with(Clock::system(), store.clone(), 1000);
    let second = validator_with(Clock::system(), store, 1000);
    first
        .remember_jti(CLIENT, "j", now() + 60.0, now())
        .await
        .unwrap();
    let replayed = second.remember_jti(CLIENT, "j", now() + 60.0, now()).await;
    assert_eq!(
        replayed,
        Err("Assertion replay detected: jti j already used".to_owned())
    );
}

#[tokio::test]
async fn the_same_jti_from_two_clients_is_two_assertions() {
    let validator = validator();
    validator
        .remember_jti("a", "j", now() + 60.0, now())
        .await
        .unwrap();
    assert_eq!(
        validator.remember_jti("b", "j", now() + 60.0, now()).await,
        Ok(())
    );
}

/// A store whose every operation fails.
#[derive(Debug)]
struct BrokenStore;

fn broken() -> StoreError {
    StoreError::Io(std::io::Error::other("the store is down"))
}

impl Store for BrokenStore {
    fn get(
        &self,
        _: &str,
        _: &str,
    ) -> impl Future<Output = Result<Option<Map<String, Value>>, StoreError>> + Send {
        ready(Err(broken()))
    }

    fn put(
        &self,
        _: &str,
        _: &str,
        _: Map<String, Value>,
        _: Ttl,
    ) -> impl Future<Output = Result<(), StoreError>> + Send {
        ready(Err(broken()))
    }

    fn delete(&self, _: &str, _: &str) -> impl Future<Output = Result<bool, StoreError>> + Send {
        ready(Err(broken()))
    }

    fn put_if_absent(
        &self,
        _: &str,
        _: &str,
        _: Map<String, Value>,
        _: Ttl,
    ) -> impl Future<Output = Result<bool, StoreError>> + Send {
        ready(Err(broken()))
    }

    fn put_if_present(
        &self,
        _: &str,
        _: &str,
        _: Map<String, Value>,
        _: Ttl,
    ) -> impl Future<Output = Result<bool, StoreError>> + Send {
        ready(Err(broken()))
    }
}

#[tokio::test(flavor = "current_thread")]
async fn a_failing_store_refuses_the_assertion_without_using_up_its_jti() {
    let (logs, _guard) = Logs::capture();
    assert!(
        BrokenStore
            .put_if_present("c", "k", Map::new(), Ttl::Never)
            .await
            .is_err()
    );
    let validator = validator_with(Clock::system(), AnyStore::new(BrokenStore), 1000);
    let result = validator
        .remember_jti(CLIENT, "j", now() + 60.0, now())
        .await;
    let logged = format!(
        "the store of CIMD assertion jtis failed client_id={CLIENT:?} error=the store is down"
    );
    assert_eq!(
        (result, validator.remembered(), logs.messages()),
        (
            Err("Server overloaded, please retry".to_owned()),
            0,
            vec![logged]
        )
    );
}

#[tokio::test]
async fn the_broken_store_cannot_read_write_or_delete_either() {
    let store = BrokenStore;
    assert!(store.get("c", "k").await.is_err());
    assert!(store.put("c", "k", Map::new(), Ttl::Never).await.is_err());
    assert!(store.delete("c", "k").await.is_err());
}

#[tokio::test]
async fn expired_jtis_are_dropped_once_a_minute() {
    let clock = ManualClock::at(NOW);
    let validator = validator_with(clock.clock(), AnyStore::new(MemoryStore::new()), 1000);
    validator
        .remember_jti("a", "1", NOW + 10.0, NOW)
        .await
        .unwrap();
    validator
        .remember_jti("a", "2", NOW + 100.0, NOW)
        .await
        .unwrap();
    clock.advance(50.0);
    validator.clean_up_now_and_then();
    let before_a_minute = validator.remembered();
    clock.advance(11.0);
    validator.clean_up_now_and_then();
    let after_a_minute = validator.remembered();
    clock.advance(200.0);
    validator.clean_up_now_and_then();
    assert_eq!(
        (before_a_minute, after_a_minute, validator.remembered()),
        (2, 1, 0)
    );
}
