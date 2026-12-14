//! The records an [`OAuthProvider`](super::OAuthProvider) keeps and the
//! handlers pass it: the MCP SDK's `OAuthClientInformationFull`,
//! `AuthorizationParams`, `AuthorizationCode`, `RefreshToken`,
//! `IdentityAssertionParams`, and `OAuthToken`.

use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::{cimd::CimdClient, redirect};

/// The grant types a client gets when its registration names none
/// (RFC 7591 section 2).
pub const DEFAULT_GRANT_TYPES: [&str; 2] = ["authorization_code", "refresh_token"];

/// The RFC 7523 JWT bearer grant, which SEP-990's identity assertion uses.
pub const JWT_BEARER_GRANT_TYPE: &str = "urn:ietf:params:oauth:grant-type:jwt-bearer";

fn default_grant_types() -> Vec<String> {
    DEFAULT_GRANT_TYPES.map(String::from).to_vec()
}

fn default_response_types() -> Vec<String> {
    vec!["code".to_owned()]
}

/// A registered client: its RFC 7591 metadata and the credentials the
/// server issued.  It is the MCP SDK's `OAuthClientInformationFull`, and it
/// serializes with the same member names, in the same order, leaving out
/// the members that are not set.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[non_exhaustive]
pub struct ClientInfo {
    /// The response types the client uses; `["code"]` unless it said.
    #[serde(default = "default_response_types")]
    pub response_types: Vec<String>,
    /// The scopes the client may request, separated by spaces.  A client
    /// without one may request no scope.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub scope: Option<String>,
    /// A name for the client that people read.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub client_name: Option<String>,
    /// The client's home page.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub client_uri: Option<String>,
    /// The client's logo.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub logo_uri: Option<String>,
    /// Ways to contact the people responsible for the client.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub contacts: Option<Vec<String>>,
    /// The client's terms of service.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub tos_uri: Option<String>,
    /// The client's privacy policy.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub policy_uri: Option<String>,
    /// Where the client publishes its JSON Web Key Set.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub jwks_uri: Option<String>,
    /// The client's JSON Web Key Set, given inline.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub jwks: Option<Value>,
    /// An identifier of the client software.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub software_id: Option<String>,
    /// The version of the client software.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub software_version: Option<String>,
    /// The URIs the server may send the client back to, as pydantic writes
    /// them.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub redirect_uris: Option<Vec<String>>,
    /// How the client authenticates at the token endpoint: `none`,
    /// `client_secret_post`, `client_secret_basic`, or `private_key_jwt`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub token_endpoint_auth_method: Option<String>,
    /// The grant types the client may use at the token endpoint.
    #[serde(default = "default_grant_types")]
    pub grant_types: Vec<String>,
    /// `web` or `native` (SEP-837).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub application_type: Option<String>,
    /// The client's ID.
    pub client_id: String,
    /// The secret the server issued, when the client authenticates with
    /// one.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub client_secret: Option<String>,
    /// When the client registered, in seconds since the Unix epoch.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub client_id_issued_at: Option<i64>,
    /// When the secret expires, in seconds since the Unix epoch; 0 means
    /// never.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub client_secret_expires_at: Option<i64>,
    /// The issuer the client registered with (SEP-2352).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub issuer: Option<String>,
    /// The client ID metadata document the client was resolved from, when
    /// its ID is that document's URL.  It is never serialized.
    #[serde(skip)]
    pub cimd: Option<CimdClient>,
    /// The SHA-256 hash of the client's secret in lowercase hex, which a
    /// provider may give in place of `client_secret` so that it need not
    /// keep the secret.  [`InMemoryOAuthProvider`](crate::InMemoryOAuthProvider)
    /// does.  It serializes as `fastmcp_client_secret_sha256`, a name no
    /// registration member has, so a provider that stores clients with
    /// serde keeps it; the registration response leaves it out.
    #[serde(
        default,
        rename = "fastmcp_client_secret_sha256",
        skip_serializing_if = "Option::is_none"
    )]
    pub client_secret_sha256: Option<String>,
    /// The OAuth proxy's redirect rule for a client it registered, in place
    /// of an exact match with a registered URI.
    #[serde(skip)]
    pub(crate) proxy_redirects: Option<ProxyRedirects>,
    /// Patterns that every redirect URI must also match, whatever the rest
    /// of the rule allows.  The OAuth proxy sets them on clients resolved
    /// from a client ID metadata document, so a manager built without
    /// patterns cannot let a document send a user's code anywhere.
    #[serde(skip)]
    pub(crate) required_patterns: Option<Vec<String>>,
}

impl ClientInfo {
    /// A client with `client_id` and the defaults of RFC 7591: the `code`
    /// response type, the authorization code and refresh token grants, and
    /// nothing else.
    pub fn new(client_id: impl Into<String>) -> Self {
        Self {
            response_types: default_response_types(),
            scope: None,
            client_name: None,
            client_uri: None,
            logo_uri: None,
            contacts: None,
            tos_uri: None,
            policy_uri: None,
            jwks_uri: None,
            jwks: None,
            software_id: None,
            software_version: None,
            redirect_uris: None,
            token_endpoint_auth_method: None,
            grant_types: default_grant_types(),
            application_type: None,
            client_id: client_id.into(),
            client_secret: None,
            client_id_issued_at: None,
            client_secret_expires_at: None,
            issuer: None,
            cimd: None,
            client_secret_sha256: None,
            proxy_redirects: None,
            required_patterns: None,
        }
    }

    /// The scopes of `requested`, a space-separated scope parameter, when
    /// the client registered every one, or `None` when there is no scope
    /// parameter.  It is the MCP SDK's `validate_scope`, which splits on
    /// single spaces, so two spaces in a row ask for an empty scope.
    ///
    /// # Errors
    ///
    /// The message of the SDK's `InvalidScopeError`, naming the first scope
    /// the client did not register.
    pub fn validate_scope(&self, requested: Option<&str>) -> Result<Option<Vec<String>>, String> {
        let Some(requested) = requested else {
            return Ok(None);
        };
        let allowed: Vec<&str> = self
            .scope
            .as_deref()
            .map_or_else(Vec::new, |s| s.split(' ').collect());
        let requested: Vec<String> = requested.split(' ').map(str::to_owned).collect();
        match requested
            .iter()
            .find(|scope| !allowed.contains(&scope.as_str()))
        {
            Some(scope) => Err(format!("Client was not registered with scope {scope}")),
            None => Ok(Some(requested)),
        }
    }

    /// The redirect URI an authorization request goes back to: `requested`,
    /// normalized as pydantic's `AnyUrl` normalizes it, when the client
    /// registered exactly that URI, or the client's only registered URI
    /// when the request names none.  It is the MCP SDK's
    /// `validate_redirect_uri`.  A client resolved from a client ID
    /// metadata document uses the document's patterns instead, as Python
    /// `FastMCP`'s OAuth proxy client does.
    ///
    /// # Errors
    ///
    /// The message of the SDK's `InvalidRedirectUriError`.
    pub fn validate_redirect_uri(&self, requested: Option<&str>) -> Result<String, String> {
        let uri = self.resolve_redirect_uri(requested)?;
        match &self.required_patterns {
            Some(patterns) if !redirect::validate_redirect_uri(Some(&uri), Some(patterns)) => Err(
                format!("Redirect URI '{uri}' does not match allowed patterns."),
            ),
            _ => Ok(uri),
        }
    }

    /// The redirect URI the client's own rule resolves.
    fn resolve_redirect_uri(&self, requested: Option<&str>) -> Result<String, String> {
        if let Some(cimd) = &self.cimd {
            return cimd.validate_redirect_uri(self.application_type.as_deref(), requested);
        }
        if let Some(rule) = &self.proxy_redirects {
            return rule.validate(self, requested);
        }
        self.registered_redirect_uri(requested)
    }

    /// The MCP SDK's rule: `requested` when the client registered exactly
    /// that URI, or the only registered URI for a request that names none.
    fn registered_redirect_uri(&self, requested: Option<&str>) -> Result<String, String> {
        let registered = self.redirect_uris.as_deref().unwrap_or_default();
        match requested {
            Some(uri) if registered.iter().any(|r| r == uri) => Ok(uri.to_owned()),
            Some(uri) => Err(format!("Redirect URI '{uri}' not registered for client")),
            None => match registered {
                [only] => Ok(only.clone()),
                _ => Err(
                    "redirect_uri must be specified unless the client has exactly one registered URI"
                        .to_owned(),
                ),
            },
        }
    }

    /// Whether the client is a public client, which has no secret.
    pub(crate) fn is_public(&self) -> bool {
        self.stored_secret().is_none()
    }

    /// The secret or its hash, whichever the provider gave, and nothing for
    /// a client without one.
    pub(crate) fn stored_secret(&self) -> Option<StoredSecret<'_>> {
        fn present(value: Option<&String>) -> Option<&str> {
            value.map(String::as_str).filter(|s| !s.is_empty())
        }
        present(self.client_secret.as_ref())
            .map(StoredSecret::Plain)
            .or_else(|| present(self.client_secret_sha256.as_ref()).map(StoredSecret::Sha256))
    }
}

/// The OAuth proxy's redirect rule for a client it registered: Python
/// `FastMCP`'s `ProxyDCRClient.validate_redirect_uri` for a client without
/// a client ID metadata document.  With patterns, a redirect URI must match
/// one; without, it must be one the client registered, on any port when it
/// is loopback, since a native client listens on whatever port is free.
/// Unsafe schemes, and URIs the client's `application_type` forbids, are
/// refused either way.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct ProxyRedirects {
    /// The proxy's `allowed_client_redirect_uris`.
    pub(crate) patterns: Option<Vec<String>>,
    /// Allows any redirect URI when there are no patterns, for the client
    /// the proxy makes up for its upstream client ID, which is public.  It
    /// is set only when the proxy runs with
    /// `insecure_allow_any_client_redirect_uri` or with a consent page.
    pub(crate) unregistered: bool,
}

impl ProxyRedirects {
    /// The rule, and then a refusal of a redirect URI with userinfo, such
    /// as `https://claude.ai@evil.example/cb`, which reads as one host and
    /// goes to another, whatever the patterns allow.
    fn validate(&self, client: &ClientInfo, requested: Option<&str>) -> Result<String, String> {
        let uri = self.resolve(client, requested)?;
        if redirect::has_userinfo(&uri) {
            return Err(format!("Redirect URI '{uri}' must not contain userinfo."));
        }
        Ok(uri)
    }

    fn resolve(&self, client: &ClientInfo, requested: Option<&str>) -> Result<String, String> {
        let patterns = self.patterns.as_deref();
        let application_type = client.application_type.as_deref();
        let Some(uri) = requested else {
            let resolved = client.registered_redirect_uri(None)?;
            if !redirect::validate_redirect_uri(Some(&resolved), patterns) {
                return Err(format!(
                    "Redirect URI '{resolved}' does not match allowed patterns."
                ));
            }
            check_application_type(&resolved, application_type)?;
            return Ok(resolved);
        };
        if !redirect::validate_redirect_uri(Some(uri), None) {
            return Err(format!("Redirect URI '{uri}' uses an unsafe scheme."));
        }
        check_application_type(uri, application_type)?;
        let registered = client.redirect_uris.as_deref().unwrap_or_default();
        let allowed = match patterns {
            Some(_) => redirect::validate_redirect_uri(Some(uri), patterns),
            None => self.unregistered || redirect::matches_registered_redirect_uri(uri, registered),
        };
        match (allowed, patterns) {
            (true, _) => Ok(uri.to_owned()),
            (false, Some(_)) => Err(format!(
                "Redirect URI '{uri}' does not match allowed patterns."
            )),
            (false, None) => Err(format!("Redirect URI '{uri}' not registered for client")),
        }
    }
}

/// Python `FastMCP`'s `ProxyDCRClient._enforce_application_type`.
fn check_application_type(uri: &str, application_type: Option<&str>) -> Result<(), String> {
    if redirect::is_allowed_for_application_type(uri, application_type) {
        return Ok(());
    }
    let application_type = application_type.unwrap_or("None");
    Err(format!(
        "Redirect URI '{uri}' is not allowed for application_type '{application_type}'."
    ))
}

/// What a provider keeps of a client's secret.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum StoredSecret<'a> {
    /// The secret itself.
    Plain(&'a str),
    /// The SHA-256 hash of the secret, in lowercase hex.
    Sha256(&'a str),
}

impl StoredSecret<'_> {
    /// Whether `presented` is the secret, compared in constant time.
    pub(crate) fn matches(self, presented: &str) -> bool {
        use subtle::ConstantTimeEq;
        let (stored, presented) = match self {
            Self::Plain(stored) => (stored, presented.to_owned()),
            Self::Sha256(stored) => (stored, sha256_hex(presented)),
        };
        stored.as_bytes().ct_eq(presented.as_bytes()).into()
    }
}

/// The SHA-256 hash of `secret` in lowercase hex, the form a provider keeps
/// in [`ClientInfo::client_secret_sha256`].
pub(crate) fn sha256_hex(secret: &str) -> String {
    use sha2::{Digest, Sha256};
    crate::random::hex(&Sha256::digest(secret))
}

/// An authorization request that the authorization endpoint checked: the
/// client's redirect URI, scopes, and PKCE challenge.  It is the MCP SDK's
/// `AuthorizationParams`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[non_exhaustive]
pub struct AuthorizationParams {
    /// The client's `state`, which goes back to it unchanged.
    pub state: Option<String>,
    /// The scopes requested, each registered for the client, or `None`
    /// when the request had no scope parameter.
    pub scopes: Option<Vec<String>>,
    /// The PKCE S256 challenge.
    pub code_challenge: String,
    /// Where the client goes back to.
    pub redirect_uri: String,
    /// Whether the request named the redirect URI, which the token request
    /// must then name too.
    pub redirect_uri_provided_explicitly: bool,
    /// The RFC 8707 resource indicator, the MCP server the token is for.
    pub resource: Option<String>,
}

impl AuthorizationParams {
    /// Parameters for a request with `code_challenge` that goes back to
    /// `redirect_uri`, which it named, with no state, scopes, or resource.
    pub fn new(code_challenge: impl Into<String>, redirect_uri: impl Into<String>) -> Self {
        Self {
            state: None,
            scopes: None,
            code_challenge: code_challenge.into(),
            redirect_uri: redirect_uri.into(),
            redirect_uri_provided_explicitly: true,
            resource: None,
        }
    }
}

/// An authorization code a provider issued.  It is the MCP SDK's
/// `AuthorizationCode`.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[non_exhaustive]
pub struct AuthorizationCode {
    /// The code.  It must carry at least 128 bits of entropy (RFC 6749
    /// section 10.10).
    pub code: String,
    /// The scopes the code grants.
    pub scopes: Vec<String>,
    /// When the code expires, in seconds since the Unix epoch.
    pub expires_at: f64,
    /// The client the code was issued to.
    pub client_id: String,
    /// The PKCE S256 challenge of the authorization request.
    pub code_challenge: String,
    /// The redirect URI of the authorization request.
    pub redirect_uri: String,
    /// Whether the authorization request named the redirect URI.
    pub redirect_uri_provided_explicitly: bool,
    /// The RFC 8707 resource indicator of the authorization request.
    pub resource: Option<String>,
    /// The resource owner, which the access token carries on.
    pub subject: Option<String>,
}

impl AuthorizationCode {
    /// The code `code` for `client`, issued for `params`, granting
    /// `scopes`, until `expires_at`.
    pub fn new(
        code: impl Into<String>,
        client_id: impl Into<String>,
        params: &AuthorizationParams,
        scopes: Vec<String>,
        expires_at: f64,
    ) -> Self {
        Self {
            code: code.into(),
            scopes,
            expires_at,
            client_id: client_id.into(),
            code_challenge: params.code_challenge.clone(),
            redirect_uri: params.redirect_uri.clone(),
            redirect_uri_provided_explicitly: params.redirect_uri_provided_explicitly,
            resource: params.resource.clone(),
            subject: None,
        }
    }
}

/// A refresh token a provider issued.  It is the MCP SDK's `RefreshToken`.
#[derive(Clone, PartialEq, Eq, Serialize, Deserialize)]
#[non_exhaustive]
pub struct RefreshToken {
    /// The token.
    pub token: String,
    /// The client the token was issued to.
    pub client_id: String,
    /// The scopes the token may ask for.
    pub scopes: Vec<String>,
    /// When the token expires, in seconds since the Unix epoch, or never.
    pub expires_at: Option<i64>,
    /// The RFC 8707 resource indicator the tokens it refreshes carry.
    pub resource: Option<String>,
    /// The resource owner.
    pub subject: Option<String>,
}

impl RefreshToken {
    /// The token `token` for `client_id`, granting `scopes`, with no
    /// expiry, resource, or subject.
    pub fn new(
        token: impl Into<String>,
        client_id: impl Into<String>,
        scopes: Vec<String>,
    ) -> Self {
        Self {
            token: token.into(),
            client_id: client_id.into(),
            scopes,
            expires_at: None,
            resource: None,
            subject: None,
        }
    }
}

// Written by hand so that the token never reaches a log.
impl std::fmt::Debug for RefreshToken {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("RefreshToken")
            .field("token", &"<redacted>")
            .field("client_id", &self.client_id)
            .field("scopes", &self.scopes)
            .field("expires_at", &self.expires_at)
            .field("resource", &self.resource)
            .field("subject", &self.subject)
            .finish()
    }
}

/// A token request with the SEP-990 identity assertion grant, an RFC 7523
/// JWT bearer request whose assertion is an ID-JAG.  It is the MCP SDK's
/// `IdentityAssertionParams`.
#[derive(Clone, PartialEq, Eq, Serialize, Deserialize)]
#[non_exhaustive]
pub struct IdentityAssertionParams {
    /// The ID-JAG, a JWT the enterprise identity provider signed.
    pub assertion: String,
    /// The scopes requested, or `None`.
    pub scopes: Option<Vec<String>>,
    /// The RFC 8707 resource indicator of the request, which the client
    /// controls.
    pub resource: Option<String>,
}

// Written by hand so that the assertion never reaches a log.
impl std::fmt::Debug for IdentityAssertionParams {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("IdentityAssertionParams")
            .field("assertion", &"<redacted>")
            .field("scopes", &self.scopes)
            .field("resource", &self.resource)
            .finish()
    }
}

/// A successful token response (RFC 6749 section 5.1).  It is the MCP
/// SDK's `OAuthToken`, and serializes as it does.
#[derive(Clone, PartialEq, Eq, Serialize, Deserialize)]
#[non_exhaustive]
pub struct TokenResponse {
    /// The access token.
    pub access_token: String,
    /// Always `Bearer`.
    pub token_type: String,
    /// How long the access token lasts, in seconds.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub expires_in: Option<i64>,
    /// The scopes granted, separated by spaces.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub scope: Option<String>,
    /// A refresh token.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub refresh_token: Option<String>,
}

impl TokenResponse {
    /// A response with `access_token` of type `Bearer` and nothing else.
    pub fn bearer(access_token: impl Into<String>) -> Self {
        Self {
            access_token: access_token.into(),
            token_type: "Bearer".to_owned(),
            expires_in: None,
            scope: None,
            refresh_token: None,
        }
    }
}

// Written by hand so that the tokens never reach a log.
impl std::fmt::Debug for TokenResponse {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("TokenResponse")
            .field("access_token", &"<redacted>")
            .field("token_type", &self.token_type)
            .field("expires_in", &self.expires_in)
            .field("scope", &self.scope)
            .field(
                "refresh_token",
                &self.refresh_token.as_ref().map(|_| "<redacted>"),
            )
            .finish()
    }
}

/// A token to revoke: an access token or a refresh token.
#[derive(Clone, Debug)]
#[non_exhaustive]
pub enum RevocableToken {
    /// An access token, as the provider loaded it.
    Access(fastmcp::AccessToken),
    /// A refresh token, as the provider loaded it.
    Refresh(RefreshToken),
}

impl RevocableToken {
    pub(crate) fn client_id(&self) -> &str {
        match self {
            Self::Access(token) => &token.client_id,
            Self::Refresh(token) => &token.client_id,
        }
    }
}

/// The `redirect_uri` that an authorization request with `params` and
/// `values` goes back to.  It is the MCP SDK's `construct_redirect_uri`,
/// re-exported here because a provider's `authorize` builds its answer
/// with it.
pub fn construct_redirect_uri(base: &str, params: &[(&str, Option<&str>)]) -> String {
    redirect::construct_redirect_uri(base, params)
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::{ClientInfo, ProxyRedirects};
    use crate::cimd::{CimdClient, CimdDocument};

    fn registered(uris: &[&str]) -> ClientInfo {
        let mut client = ClientInfo::new("c");
        client.redirect_uris = Some(uris.iter().map(|u| (*u).to_owned()).collect());
        client
    }

    /// A client from a document that lists `http://localhost/cb`.
    fn from_document() -> ClientInfo {
        let url = "https://client.example.com/c.json";
        let document =
            format!(r#"{{"client_id": "{url}", "redirect_uris": ["http://localhost/cb"]}}"#);
        let document = CimdDocument::from_json(document.as_bytes()).unwrap();
        let mut client = ClientInfo::new(url);
        client.cimd = Some(CimdClient::new(document, None));
        client
    }

    /// A client the OAuth proxy registered, under its loopback patterns.
    fn proxy_client() -> ClientInfo {
        let mut client = registered(&["http://localhost:3000/cb"]);
        client.proxy_redirects = Some(ProxyRedirects {
            patterns: Some(vec!["http://localhost:*".to_owned()]),
            unregistered: false,
        });
        client
    }

    #[rstest]
    #[case::registered(registered(&["http://a/cb"]), Some("http://a/cb"), Ok("http://a/cb"))]
    #[case::not_registered(registered(&["http://a/cb"]), Some("http://b/cb"), Err("Redirect URI 'http://b/cb' not registered for client"))]
    #[case::the_only_one(registered(&["http://a/cb"]), None, Ok("http://a/cb"))]
    #[case::one_of_two(registered(&["http://a/cb", "http://b/cb"]), None, Err("redirect_uri must be specified unless the client has exactly one registered URI"))]
    #[case::none_registered(
        ClientInfo::new("c"),
        None,
        Err("redirect_uri must be specified unless the client has exactly one registered URI")
    )]
    #[case::from_a_document(
        from_document(),
        Some("http://localhost/cb"),
        Ok("http://localhost/cb")
    )]
    #[case::proxy_pattern(
        proxy_client(),
        Some("http://localhost:3000/x"),
        Ok("http://localhost:3000/x")
    )]
    #[case::proxy_outside_the_patterns(
        proxy_client(),
        Some("https://evil.example/cb"),
        Err("Redirect URI 'https://evil.example/cb' does not match allowed patterns.")
    )]
    fn a_redirect_uri_is_one_the_client_registered(
        #[case] client: ClientInfo,
        #[case] requested: Option<&str>,
        #[case] expected: Result<&str, &str>,
    ) {
        let expected = expected.map(str::to_owned).map_err(str::to_owned);
        assert_eq!(client.validate_redirect_uri(requested), expected);
    }
    /// A client a provider returned with `secret` and `hash` of its secret.
    fn keeping(secret: Option<&str>, hash: Option<&str>) -> ClientInfo {
        let mut client = ClientInfo::new("c");
        client.client_secret = secret.map(str::to_owned);
        client.client_secret_sha256 = hash.map(str::to_owned);
        client
    }

    /// The SHA-256 hash of `s3cret` in lowercase hex.
    const S3CRET_SHA256: &str = "1ec1c26b50d5d3c58d9583181af8076655fe00756bf7285940ba3670f99fcba0";

    #[rstest]
    #[case::the_secret(keeping(Some("s3cret"), None), "s3cret", true)]
    #[case::another_secret(keeping(Some("s3cret"), None), "wrong", false)]
    #[case::the_hashed_secret(keeping(None, Some(S3CRET_SHA256)), "s3cret", true)]
    #[case::the_hash_itself(keeping(None, Some(S3CRET_SHA256)), S3CRET_SHA256, false)]
    #[case::the_secret_over_an_empty_hash(keeping(Some("s3cret"), Some("")), "s3cret", true)]
    #[case::the_hash_under_an_empty_secret(keeping(Some(""), Some(S3CRET_SHA256)), "s3cret", true)]
    fn a_stored_secret_matches_only_its_secret(
        #[case] client: ClientInfo,
        #[case] presented: &str,
        #[case] matches: bool,
    ) {
        assert_eq!(client.stored_secret().unwrap().matches(presented), matches);
    }

    /// A provider that keeps clients with serde keeps the hash too, under a
    /// name no registration member has.
    #[test]
    fn a_serialized_client_keeps_the_hash_of_its_secret() {
        let client = keeping(None, Some(S3CRET_SHA256));

        let json = serde_json::to_value(&client).unwrap();
        let back: ClientInfo = serde_json::from_value(json.clone()).unwrap();

        assert_eq!(
            (json["fastmcp_client_secret_sha256"].as_str(), back),
            (Some(S3CRET_SHA256), client)
        );
    }

    #[rstest]
    #[case::neither(keeping(None, None))]
    #[case::both_empty(keeping(Some(""), Some("")))]
    fn a_client_without_a_secret_or_its_hash_is_public(#[case] client: ClientInfo) {
        assert!(client.is_public());
    }
}
