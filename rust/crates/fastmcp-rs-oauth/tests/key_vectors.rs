//! Replays `golden/keys.json`: the keys Python `FastMCP` derives from each
//! kind of key source.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use fastmcp_oauth::keys::{KeySource, ServerKeys};
use rstest::rstest;
use serde::Deserialize;

#[derive(Deserialize)]
struct Vectors {
    cases: Vec<Case>,
}

#[derive(Deserialize)]
struct Case {
    upstream_client_secret: Option<String>,
    jwt_signing_key: Option<String>,
    jwt_signing_key_bytes: Option<String>,
    signing_key: String,
    storage_key: String,
    storage_dir: String,
}

fn case(index: usize) -> Case {
    let vectors: Vectors = serde_json::from_str(include_str!("golden/keys.json")).unwrap();
    vectors.cases.into_iter().nth(index).unwrap()
}

fn derive(case: &Case) -> ServerKeys {
    let source = match (
        &case.upstream_client_secret,
        &case.jwt_signing_key,
        &case.jwt_signing_key_bytes,
    ) {
        (Some(secret), _, _) => KeySource::UpstreamClientSecret(secret),
        (_, Some(passphrase), _) => KeySource::Passphrase(passphrase),
        (_, _, Some(bytes)) => KeySource::Bytes(bytes.as_bytes()),
        _ => unreachable!("every case has a source"),
    };
    ServerKeys::derive(source).unwrap()
}

#[rstest]
#[case::secret(0)]
#[case::one_character_secret(1)]
#[case::non_ascii_secret(2)]
#[case::passphrase(3)]
#[case::short_passphrase(4)]
#[case::bytes(5)]
fn keys_match_python(#[case] index: usize) {
    let case = case(index);
    let keys = derive(&case);
    let got = (keys.signing_key(), keys.storage_key(), keys.storage_dir());
    let want = (
        case.signing_key.as_str(),
        case.storage_key.as_str(),
        case.storage_dir.as_str(),
    );
    assert_eq!(got, want);
}

#[rstest]
#[case::empty_secret(KeySource::UpstreamClientSecret(""), "the key source is empty")]
#[case::empty_passphrase(KeySource::Passphrase(""), "the key source is empty")]
#[case::empty_bytes(KeySource::Bytes(b""), "the key source is empty")]
#[case::bytes_not_utf8(KeySource::Bytes(&[0xff, 0xfe]), "jwt_signing_key bytes must be UTF-8")]
fn unusable_sources_are_refused(#[case] source: KeySource<'_>, #[case] message: &str) {
    assert_eq!(ServerKeys::derive(source).unwrap_err().to_string(), message);
}

#[rstest]
#[case::secret(
    KeySource::UpstreamClientSecret("hunter2"),
    "UpstreamClientSecret(\"<redacted>\")"
)]
#[case::passphrase(KeySource::Passphrase("hunter2"), "Passphrase(\"<redacted>\")")]
#[case::bytes(KeySource::Bytes(b"hunter2"), "Bytes(\"<redacted>\")")]
fn a_key_source_prints_only_its_kind(#[case] source: KeySource<'_>, #[case] printed: &str) {
    assert_eq!(format!("{source:?}"), printed);
}

#[test]
fn debug_output_hides_the_keys() {
    let keys =
        ServerKeys::derive(KeySource::UpstreamClientSecret("upstream-client-secret")).unwrap();
    let text = format!("{keys:?} {:?}", KeySource::Passphrase("hunter2"));
    assert_eq!(
        text,
        "ServerKeys { signing_key: \"<redacted>\", storage_key: \"<redacted>\", storage_dir: \"a98b077275f7\" } Passphrase(\"<redacted>\")"
    );
}
