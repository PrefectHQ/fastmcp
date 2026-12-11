//! [`CimdDocument`], the document model, with the validation rules of
//! Python `FastMCP`'s pydantic `CIMDDocument`.

use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};

use super::python::{is_python_space, urlparse};
use crate::redirect::normalize_url;

/// A client ID metadata document: the OAuth client metadata a client
/// publishes at an https URL, which is then its client ID.  It is Python
/// `FastMCP`'s `CIMDDocument`, and it serializes as that model's
/// `model_dump_json` writes it, with every member and `null` for one that is
/// not set.
///
/// [`from_json`](Self::from_json) and deserialization apply the model's
/// rules, so a value of this type always passed them:
///
/// - `client_id` and the other URL members are http or https URLs,
///   normalized as pydantic's `AnyHttpUrl` normalizes them;
/// - `redirect_uris` has at least one entry, each with a scheme, and an
///   http or https one with a host.  They are kept as written, since they
///   may be patterns such as `http://localhost:*/callback`;
/// - `token_endpoint_auth_method` is `none` or `private_key_jwt`: the
///   document is public, so it cannot hold a shared secret;
/// - members the model does not know are ignored.
///
/// ```
/// use fastmcp_oauth::cimd::CimdDocument;
///
/// let document = CimdDocument::from_json(br#"{
///     "client_id": "https://app.example.com/oauth/client.json",
///     "client_name": "Example",
///     "redirect_uris": ["http://localhost:*/callback"]
/// }"#)?;
/// assert_eq!(document.token_endpoint_auth_method, "none");
/// assert_eq!(document.grant_types, ["authorization_code"]);
/// # Ok::<(), fastmcp_oauth::cimd::InvalidDocument>(())
/// ```
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(try_from = "Value")]
#[non_exhaustive]
pub struct CimdDocument {
    /// The URL the document must be fetched from.
    pub client_id: String,
    /// A name for the client that people read.
    pub client_name: Option<String>,
    /// The client's home page.
    pub client_uri: Option<String>,
    /// The client's logo.
    pub logo_uri: Option<String>,
    /// The redirect URIs the client may use, as written; an entry may be a
    /// pattern with `*` wildcards.
    pub redirect_uris: Vec<String>,
    /// `none` or `private_key_jwt`.
    pub token_endpoint_auth_method: String,
    /// The grant types the client uses; `["authorization_code"]` unless the
    /// document says.
    pub grant_types: Vec<String>,
    /// The response types the client uses; `["code"]` unless the document
    /// says.
    pub response_types: Vec<String>,
    /// The scopes the client may request, separated by spaces.
    pub scope: Option<String>,
    /// Ways to contact the people responsible for the client.
    pub contacts: Option<Vec<String>>,
    /// The client's terms of service.
    pub tos_uri: Option<String>,
    /// The client's privacy policy.
    pub policy_uri: Option<String>,
    /// Where the client publishes the keys of its `private_key_jwt`
    /// assertions.
    pub jwks_uri: Option<String>,
    /// The keys of the client's `private_key_jwt` assertions, given inline.
    pub jwks: Option<Map<String, Value>>,
    /// An identifier of the client software.
    pub software_id: Option<String>,
    /// The version of the client software.
    pub software_version: Option<String>,
}

/// Why a client ID metadata document was refused: it is not JSON, not an
/// object, or breaks one of [`CimdDocument`]'s rules.  The message names
/// the member and the rule, and may quote the document, so it belongs in a
/// log, not in a response.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
#[error("{0}")]
pub struct InvalidDocument(String);

impl InvalidDocument {
    fn new(message: impl Into<String>) -> Self {
        Self(message.into())
    }
}

/// The members as JSON types them, before the model's own rules.
#[derive(Deserialize)]
struct Members {
    client_id: String,
    client_name: Option<String>,
    client_uri: Option<String>,
    logo_uri: Option<String>,
    redirect_uris: Vec<String>,
    #[serde(default = "default_auth_method")]
    token_endpoint_auth_method: String,
    #[serde(default = "default_grant_types")]
    grant_types: Vec<String>,
    #[serde(default = "default_response_types")]
    response_types: Vec<String>,
    scope: Option<String>,
    contacts: Option<Vec<String>>,
    tos_uri: Option<String>,
    policy_uri: Option<String>,
    jwks_uri: Option<String>,
    jwks: Option<Map<String, Value>>,
    software_id: Option<String>,
    software_version: Option<String>,
}

fn default_auth_method() -> String {
    "none".to_owned()
}

fn default_grant_types() -> Vec<String> {
    vec!["authorization_code".to_owned()]
}

fn default_response_types() -> Vec<String> {
    vec!["code".to_owned()]
}

impl CimdDocument {
    /// Reads a document from the body of the response that served it, as
    /// Python's `json.loads` and `CIMDDocument.model_validate` read it.  A
    /// UTF-8 byte order mark is skipped, as `json.loads` skips it.
    ///
    /// # Errors
    ///
    /// [`InvalidDocument`] when the body is not a JSON object or breaks a
    /// rule of the model.
    pub fn from_json(body: &[u8]) -> Result<Self, InvalidDocument> {
        let body = body.strip_prefix(b"\xef\xbb\xbf").unwrap_or(body);
        match serde_json::from_slice::<Value>(body) {
            Ok(value) => Self::try_from(value),
            Err(error) => Err(InvalidDocument::new(format!(
                "CIMD document is not valid JSON: {error}"
            ))),
        }
    }
}

impl TryFrom<Value> for CimdDocument {
    type Error = InvalidDocument;

    /// Applies the model's rules to a JSON value.  An array is refused even
    /// when its items would fill the members in order, as pydantic refuses
    /// it.
    fn try_from(value: Value) -> Result<Self, InvalidDocument> {
        if !value.is_object() {
            return Err(InvalidDocument::new(
                "Invalid CIMD document: Input should be an object",
            ));
        }
        let members: Members = match serde_json::from_value(value) {
            Ok(members) => members,
            Err(error) => {
                return Err(InvalidDocument::new(format!(
                    "Invalid CIMD document: {error}"
                )));
            }
        };
        check_redirect_uris(&members.redirect_uris)?;
        if !matches!(
            members.token_endpoint_auth_method.as_str(),
            "none" | "private_key_jwt"
        ) {
            return Err(InvalidDocument::new(
                "Invalid CIMD document: token_endpoint_auth_method: Input should be 'none' or 'private_key_jwt'",
            ));
        }
        Ok(Self {
            client_id: http_url("client_id", &members.client_id)?,
            client_name: members.client_name,
            client_uri: optional_http_url("client_uri", members.client_uri)?,
            logo_uri: optional_http_url("logo_uri", members.logo_uri)?,
            redirect_uris: members.redirect_uris,
            token_endpoint_auth_method: members.token_endpoint_auth_method,
            grant_types: members.grant_types,
            response_types: members.response_types,
            scope: members.scope,
            contacts: members.contacts,
            tos_uri: optional_http_url("tos_uri", members.tos_uri)?,
            policy_uri: optional_http_url("policy_uri", members.policy_uri)?,
            jwks_uri: optional_http_url("jwks_uri", members.jwks_uri)?,
            jwks: members.jwks,
            software_id: members.software_id,
            software_version: members.software_version,
        })
    }
}

/// A member that is pydantic's `AnyHttpUrl`: `raw` normalized as `AnyUrl`
/// normalizes it, with an http or https scheme.
fn http_url(name: &str, raw: &str) -> Result<String, InvalidDocument> {
    let normalized = normalize_url(raw)
        .map_err(|error| InvalidDocument::new(format!("Invalid CIMD document: {name}: {error}")))?;
    if normalized.starts_with("http://") || normalized.starts_with("https://") {
        return Ok(normalized);
    }
    Err(InvalidDocument::new(format!(
        "Invalid CIMD document: {name}: URL scheme should be 'http' or 'https'"
    )))
}

fn optional_http_url(name: &str, raw: Option<String>) -> Result<Option<String>, InvalidDocument> {
    raw.map(|raw| http_url(name, &raw)).transpose()
}

/// Python `FastMCP`'s `validate_redirect_uris`: at least one entry, none
/// blank, each with a scheme, and an http or https one with a host, all as
/// `urlparse` splits them.
fn check_redirect_uris(uris: &[String]) -> Result<(), InvalidDocument> {
    let refuse = |message: String| {
        Err(InvalidDocument::new(format!(
            "Invalid CIMD document: redirect_uris: {message}"
        )))
    };
    if uris.is_empty() {
        return refuse("CIMD documents must include at least one redirect_uri".to_owned());
    }
    for uri in uris {
        if uri.trim_matches(is_python_space).is_empty() {
            return refuse("CIMD redirect_uris must be non-empty strings".to_owned());
        }
        let Ok(parts) = urlparse(uri) else {
            return refuse(format!("Invalid URL: {uri:?}"));
        };
        if parts.scheme.is_empty() {
            return refuse(format!(
                "CIMD redirect_uri must have a scheme (e.g. http:// or https://): {uri:?}"
            ));
        }
        if matches!(parts.scheme.as_str(), "http" | "https") && parts.netloc.is_empty() {
            return refuse(format!("CIMD redirect_uri must have a host: {uri:?}"));
        }
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde_json::{Value, json};

    use super::CimdDocument;

    const URL: &str = "https://client.example.com/oauth/metadata.json";

    fn with(member: &str, value: Value) -> Value {
        let mut document = json!({"client_id": URL, "redirect_uris": ["http://localhost/cb"]});
        document[member] = value;
        document
    }

    fn parse(document: &Value) -> Result<CimdDocument, String> {
        CimdDocument::from_json(document.to_string().as_bytes()).map_err(|e| e.to_string())
    }

    #[rstest]
    #[case::not_an_object(json!([URL, null, null, null, ["http://localhost/cb"]]), "Invalid CIMD document: Input should be an object")]
    #[case::member_type(with("client_name", json!(5)), "Invalid CIMD document: invalid type: integer `5`, expected a string")]
    #[case::empty_redirect_uris(with("redirect_uris", json!([])), "Invalid CIMD document: redirect_uris: CIMD documents must include at least one redirect_uri")]
    #[case::separator_only(with("redirect_uris", json!(["\u{1c}"])), "Invalid CIMD document: redirect_uris: CIMD redirect_uris must be non-empty strings")]
    #[case::unsplittable(with("redirect_uris", json!(["http://[::1/cb"])), "Invalid CIMD document: redirect_uris: Invalid URL: \"http://[::1/cb\"")]
    #[case::no_scheme(with("redirect_uris", json!(["/cb"])), "Invalid CIMD document: redirect_uris: CIMD redirect_uri must have a scheme (e.g. http:// or https://): \"/cb\"")]
    #[case::no_host(with("redirect_uris", json!(["https:///cb"])), "Invalid CIMD document: redirect_uris: CIMD redirect_uri must have a host: \"https:///cb\"")]
    #[case::secret_method(with("token_endpoint_auth_method", json!("client_secret_basic")), "Invalid CIMD document: token_endpoint_auth_method: Input should be 'none' or 'private_key_jwt'")]
    #[case::ftp_url(with("tos_uri", json!("ftp://client.example.com/tos")), "Invalid CIMD document: tos_uri: URL scheme should be 'http' or 'https'")]
    #[case::unparsable_url(with("policy_uri", json!("not a url")), "Invalid CIMD document: policy_uri: Input should be a valid URL, relative URL without a base")]
    fn a_document_that_breaks_a_rule_is_refused(#[case] document: Value, #[case] expected: &str) {
        let error = parse(&document).unwrap_err();
        assert!(error.starts_with(expected), "{error}");
    }

    #[test]
    fn a_body_that_is_not_json_is_refused() {
        let error = CimdDocument::from_json(b"{").unwrap_err();
        assert!(
            error
                .to_string()
                .starts_with("CIMD document is not valid JSON: "),
            "{error}"
        );
    }

    #[test]
    fn a_byte_order_mark_is_skipped() {
        let body = [
            b"\xef\xbb\xbf".as_slice(),
            with("scope", json!("read")).to_string().as_bytes(),
        ]
        .concat();
        assert_eq!(
            CimdDocument::from_json(&body).unwrap().scope.as_deref(),
            Some("read")
        );
    }

    #[test]
    fn urls_are_normalized_and_redirect_uris_kept_as_written() {
        let mut document = with(
            "redirect_uris",
            json!(["HTTP://LOCALHOST:*/cb", "com.example.app:/cb"]),
        );
        document["client_id"] = json!("HTTPS://Client.Example.com/oauth/metadata.json");
        document["jwks_uri"] = json!("https://client.example.com/jwks.json");
        let parsed = parse(&document).unwrap();
        assert_eq!(
            (
                parsed.client_id.as_str(),
                parsed.jwks_uri.as_deref(),
                parsed.redirect_uris
            ),
            (
                URL,
                Some("https://client.example.com/jwks.json"),
                vec![
                    "HTTP://LOCALHOST:*/cb".to_owned(),
                    "com.example.app:/cb".to_owned()
                ]
            )
        );
    }

    #[test]
    fn a_document_deserializes_through_the_same_rules() {
        let refused = serde_json::from_value::<CimdDocument>(with("redirect_uris", json!([])));
        let accepted = serde_json::from_value::<CimdDocument>(with("scope", json!("read")));
        assert_eq!(
            (refused.is_err(), accepted.unwrap().scope.as_deref()),
            (true, Some("read"))
        );
    }
}
