//! The records an [`OAuthProxy`](super::OAuthProxy) keeps, in Python
//! `FastMCP` 4.2.8's collections and with its models' members, so that a
//! Rust proxy and a Python proxy can share a store.

use std::marker::PhantomData;

use fastmcp::store::{AnyStore, Store as _, StoreError, Ttl};
use serde::{Deserialize, Serialize, de::DeserializeOwned};
use serde_json::{Map, Value};

use super::consent::ConsentCsrfToken;
use crate::ClientInfo;

/// The collections, Python `FastMCP`'s names.
pub(crate) const UPSTREAM_TOKENS: &str = "mcp-upstream-tokens";
pub(crate) const CLIENTS: &str = "mcp-oauth-proxy-clients";
pub(crate) const TRANSACTIONS: &str = "mcp-oauth-transactions";
pub(crate) const CODES: &str = "mcp-authorization-codes";
pub(crate) const JTI_MAPPINGS: &str = "mcp-jti-mappings";
pub(crate) const REFRESH_TOKENS: &str = "mcp-refresh-tokens";
pub(crate) const ROTATED: &str = "mcp-rotated-refresh-tokens";
pub(crate) const ENDED_GRANTS: &str = "mcp-ended-grants";
pub(crate) const CONSENT_CSRF: &str = "mcp-consent-csrf-tokens";

/// An authorization request the proxy has sent on to the upstream identity
/// provider, kept until the provider calls back.  It is Python `FastMCP`'s
/// `OAuthTransaction`, member for member.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[non_exhaustive]
pub struct ProxyTransaction {
    /// The transaction's ID, which is the `state` the upstream provider
    /// returns to the callback.
    pub txn_id: String,
    /// The MCP client that asked.
    pub client_id: String,
    /// Where the client goes back to.
    pub client_redirect_uri: String,
    /// The `state` the client sent, or `""`.
    pub client_state: String,
    /// The client's PKCE challenge.
    pub code_challenge: Option<String>,
    /// Always `S256`.
    pub code_challenge_method: String,
    /// The scopes being authorized: the request's, or the proxy's required
    /// scopes when it named none.
    pub scopes: Vec<String>,
    /// When the transaction started, in seconds since the Unix epoch.
    pub created_at: f64,
    /// The RFC 8707 resource the request is for.
    #[serde(default)]
    pub resource: Option<String>,
    /// The PKCE verifier the proxy made for its own request upstream, or
    /// `None` when it does not forward PKCE.
    #[serde(default)]
    pub proxy_code_verifier: Option<String>,
    /// Belongs to the consent page.
    #[serde(default)]
    pub csrf_token: Option<String>,
    /// Belongs to the consent page.
    #[serde(default)]
    pub csrf_expires_at: Option<f64>,
    /// Belongs to the consent page.
    #[serde(default)]
    pub consent_token: Option<String>,
}

/// The tokens the upstream identity provider issued for one grant, which
/// every token the proxy issues for that grant points at.  The proxy never
/// sends them to a client.  It is Python `FastMCP`'s `UpstreamTokenSet`,
/// member for member.
#[derive(Clone, PartialEq, Serialize, Deserialize)]
#[non_exhaustive]
pub struct UpstreamTokenSet {
    /// The grant's ID.
    pub upstream_token_id: String,
    /// The upstream access token.
    pub access_token: String,
    /// The upstream refresh token, when the provider issued one.
    pub refresh_token: Option<String>,
    /// When the refresh token expires, in seconds since the Unix epoch.
    pub refresh_token_expires_at: Option<f64>,
    /// When the access token expires, in seconds since the Unix epoch.
    pub expires_at: f64,
    /// Usually `Bearer`.
    pub token_type: String,
    /// The granted scopes, separated by spaces.
    pub scope: String,
    /// The MCP client the grant belongs to.
    pub client_id: String,
    /// When the grant started, in seconds since the Unix epoch.
    pub created_at: f64,
    /// The provider's whole token response, merged with each refresh
    /// response.
    #[serde(default)]
    pub raw_token_data: Map<String, Value>,
    /// The claims extracted at the latest refresh, or `None` before any
    /// refresh.
    #[serde(default)]
    pub upstream_claims: Option<Map<String, Value>>,
}

// Written by hand so that the tokens never reach a log.
impl std::fmt::Debug for UpstreamTokenSet {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("UpstreamTokenSet")
            .field("upstream_token_id", &self.upstream_token_id)
            .field("expires_at", &self.expires_at)
            .field("scope", &self.scope)
            .field("client_id", &self.client_id)
            .finish_non_exhaustive()
    }
}

/// A code the proxy issued to a client after the upstream provider called
/// back, with the upstream tokens it buys: Python `FastMCP`'s `ClientCode`.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub(crate) struct ClientCode {
    /// The resource and issuer of the proxy that issued the code, so that
    /// another proxy that shares the store refuses it.  Python's
    /// `ClientCode` has neither and ignores them, and a code without them,
    /// which a Python proxy wrote, is accepted, as Python accepts it.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub(crate) resource: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub(crate) issuer: String,
    pub(crate) code: String,
    pub(crate) client_id: String,
    pub(crate) redirect_uri: String,
    pub(crate) code_challenge: Option<String>,
    pub(crate) code_challenge_method: String,
    pub(crate) scopes: Vec<String>,
    pub(crate) idp_tokens: Map<String, Value>,
    pub(crate) expires_at: f64,
    pub(crate) created_at: f64,
}

/// Points an issued token's `jti` at its grant: Python's `JTIMapping`.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub(crate) struct JtiMapping {
    pub(crate) jti: String,
    pub(crate) upstream_token_id: String,
    pub(crate) created_at: f64,
}

/// What the proxy keeps about a refresh token it issued, under the
/// token's SHA-256 hash: Python's `RefreshTokenMetadata`.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub(crate) struct RefreshTokenMetadata {
    pub(crate) client_id: String,
    pub(crate) scopes: Vec<String>,
    #[serde(default)]
    pub(crate) expires_at: Option<i64>,
    pub(crate) created_at: f64,
}

/// A refresh token that was exchanged, kept under its hash so that
/// presenting it again ends its grant: Python's `RotatedRefreshToken`.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub(crate) struct RotatedRefreshToken {
    pub(crate) client_id: String,
    pub(crate) upstream_token_id: String,
    pub(crate) rotated_at: f64,
}

/// Marks a grant as ended, under its ID: Python's `EndedGrant`.  Deleting
/// the grant's upstream tokens is not enough, since a refresh already
/// waiting on the provider would write them back.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub(crate) struct EndedGrant {
    pub(crate) ended_at: f64,
}

/// A client registered with the proxy: Python's `ProxyDCRClient`, the
/// client's members and then the proxy's.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub(crate) struct ProxyClient {
    #[serde(flatten)]
    pub(crate) client: ClientInfo,
    #[serde(default)]
    pub(crate) allowed_redirect_uri_patterns: Option<Vec<String>>,
    #[serde(default)]
    pub(crate) cimd_document: Option<Value>,
    #[serde(default)]
    pub(crate) cimd_fetched_at: Option<f64>,
}

/// The values of one type in one collection, stored as Python's
/// `PydanticAdapter` stores a model: the JSON object of its members.
#[derive(Debug)]
pub(crate) struct Records<T> {
    store: AnyStore,
    collection: &'static str,
    value_type: PhantomData<fn() -> T>,
}

impl<T: Serialize + DeserializeOwned> Records<T> {
    pub(crate) fn new(store: AnyStore, collection: &'static str) -> Self {
        Self {
            store,
            collection,
            value_type: PhantomData,
        }
    }

    /// The value under `key`, or `None`.  A value that does not decode is
    /// an error, as Python's adapter raises for one when it is asked to.
    pub(crate) async fn get(&self, key: &str) -> Result<Option<T>, StoreError> {
        let Some(object) = self.store.get(self.collection, key).await? else {
            return Ok(None);
        };
        serde_json::from_value(Value::Object(object))
            .map(Some)
            .map_err(|error| StoreError::Unreadable {
                collection: self.collection.to_owned(),
                key: key.to_owned(),
                reason: error.to_string(),
            })
    }

    pub(crate) async fn put(&self, key: &str, value: &T, ttl: Ttl) -> Result<(), StoreError> {
        // Every record is a struct, which serializes as an object.
        let object = serde_json::to_value(value).ok();
        let object = object
            .and_then(|v| v.as_object().cloned())
            .unwrap_or_default();
        self.store.put(self.collection, key, object, ttl).await
    }

    pub(crate) async fn delete(&self, key: &str) -> Result<bool, StoreError> {
        self.store.delete(self.collection, key).await
    }
}

/// Every collection of one proxy.
#[derive(Debug)]
pub(crate) struct Collections {
    pub(crate) clients: Records<ProxyClient>,
    pub(crate) transactions: Records<ProxyTransaction>,
    pub(crate) codes: Records<ClientCode>,
    pub(crate) upstream_tokens: Records<UpstreamTokenSet>,
    pub(crate) jtis: Records<JtiMapping>,
    pub(crate) refresh_tokens: Records<RefreshTokenMetadata>,
    pub(crate) rotated: Records<RotatedRefreshToken>,
    pub(crate) ended: Records<EndedGrant>,
    pub(crate) consent_csrf: Records<ConsentCsrfToken>,
    /// The store itself, for the records that are not Python models.
    pub(crate) store: AnyStore,
}

impl Collections {
    pub(crate) fn new(store: &AnyStore) -> Self {
        Self {
            clients: Records::new(store.clone(), CLIENTS),
            transactions: Records::new(store.clone(), TRANSACTIONS),
            codes: Records::new(store.clone(), CODES),
            upstream_tokens: Records::new(store.clone(), UPSTREAM_TOKENS),
            jtis: Records::new(store.clone(), JTI_MAPPINGS),
            refresh_tokens: Records::new(store.clone(), REFRESH_TOKENS),
            rotated: Records::new(store.clone(), ROTATED),
            ended: Records::new(store.clone(), ENDED_GRANTS),
            consent_csrf: Records::new(store.clone(), CONSENT_CSRF),
            store: store.clone(),
        }
    }
}

#[cfg(test)]
mod tests {
    use fastmcp::store::{AnyStore, MemoryStore, Store as _, Ttl};
    use serde_json::{Map, json};

    use super::{EndedGrant, ProxyClient, Records};
    use crate::ClientInfo;

    /// A client record as Python `FastMCP` 4.2.8 writes it, with every
    /// member pydantic dumps.
    const PYTHON_CLIENT: &str = r#"{
        "redirect_uris": ["http://localhost:3000/callback"],
        "token_endpoint_auth_method": "none",
        "grant_types": ["authorization_code", "refresh_token"],
        "response_types": ["code"], "scope": "read", "client_name": null,
        "client_uri": null, "logo_uri": null, "contacts": null, "tos_uri": null,
        "policy_uri": null, "jwks_uri": null, "jwks": null, "software_id": null,
        "software_version": null, "application_type": "native",
        "client_id": "c", "client_secret": null, "client_id_issued_at": null,
        "client_secret_expires_at": null, "issuer": null,
        "allowed_redirect_uri_patterns": ["http://localhost:*"],
        "cimd_document": null, "cimd_fetched_at": null
    }"#;

    #[test]
    fn a_python_client_record_reads_and_writes_back_its_members() {
        let read: ProxyClient = serde_json::from_str(PYTHON_CLIENT).unwrap();
        let written = serde_json::to_value(&read).unwrap();

        assert_eq!(
            (
                read.client.client_id.as_str(),
                read.allowed_redirect_uri_patterns.as_deref(),
                &written["allowed_redirect_uri_patterns"],
                &written["redirect_uris"],
            ),
            (
                "c",
                Some(&["http://localhost:*".to_owned()][..]),
                &json!(["http://localhost:*"]),
                &json!(["http://localhost:3000/callback"]),
            )
        );
    }

    #[tokio::test]
    async fn a_record_that_does_not_decode_is_an_error() {
        let store = AnyStore::new(MemoryStore::new());
        let mut object = Map::new();
        object.insert("ended_at".into(), json!("yesterday"));
        store.put("c", "k", object, Ttl::Never).await.unwrap();

        let error = Records::<EndedGrant>::new(store, "c")
            .get("k")
            .await
            .unwrap_err();

        assert!(error.to_string().contains("cannot be read"), "{error}");
    }

    #[test]
    fn a_client_without_patterns_writes_null_as_python_does() {
        let client = ProxyClient {
            client: ClientInfo::new("c"),
            allowed_redirect_uri_patterns: None,
            cimd_document: None,
            cimd_fetched_at: None,
        };
        let written = serde_json::to_value(&client).unwrap();
        assert_eq!(written["allowed_redirect_uri_patterns"], json!(null));
    }
}
