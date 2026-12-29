//! [`CimdClientManager`], Python `FastMCP`'s `CIMDClientManager`.

use std::{sync::Arc, time::Duration};

use fastmcp::store::{AnyStore, MemoryStore};
use fastmcp_auth::ssrf;

use super::{
    CimdClient,
    assertion::{AssertionValidator, KeySets, MAX_JTIS_PER_CLIENT},
    clock::Clock,
    fetcher::{DocumentFetcher, Transport},
    is_cimd_client_id,
    limits::{AddressLimits, FETCHES_PER_ADDRESS, Limits},
};
use crate::{ClientInfo, JWT_BEARER_GRANT_TYPE};

/// The largest document body, in bytes, that a fetch reads.  It also
/// bounds an inline `jwks`.
const MAX_DOCUMENT_SIZE: usize = 5120;

/// The largest key set body, in bytes, that a fetch reads, as Python's
/// SSRF-safe JWKS fetch.
const MAX_KEY_SET_SIZE: usize = 64 << 10;

/// Resolves clients whose client ID is a client ID metadata document URL,
/// and checks their `private_key_jwt` assertions.  It is Python
/// `FastMCP`'s `CIMDClientManager`, with its `CIMDFetcher` and
/// `CIMDAssertionValidator`.
///
/// Documents are fetched through [`ssrf::Fetcher`] (https only, no private
/// or loopback address, no redirects, at most 5,120 bytes) and cached by
/// their responses' `Cache-Control`, `Expires`, `ETag`, and
/// `Last-Modified`, for at most an hour and for an hour when they set no
/// lifetime, 1,000 at most.  Concurrent requests for one document share
/// one fetch, which runs in a task of its own.  At most 128 run at once,
/// 32 of them kept for refreshes of cached documents, at most 4 against
/// one registrable domain (`example.com` for `a.example.com`), and at most
/// 32 against one address, all counted together with the key set fetches
/// below.  A
/// request past those limits, or for a document whose fetch failed in the
/// last 30 seconds, resolves no client, unless the document is cached: a
/// stale document is served when its refresh is refused or fails, for up
/// to an hour past its freshness unless its response said `no-cache`.
/// When the cache is full, a document that can no longer be served makes
/// room first, and otherwise the one used least recently.
///
/// The key set a document names in `jwks_uri` is fetched the same way, at
/// most 64 KiB, and cached by its URL alone for an hour, 100 at most.  A
/// key set fetch takes a place among the document fetches as a new URL
/// does.  A key set fetch runs only while a request waits
/// for it, so a request that hangs up stops it unless another request is
/// waiting on the same URL.
///
/// The `jti` of each accepted assertion is kept in a
/// [`Store`](fastmcp::store::Store), which replicas can share, and in this
/// process.  Each client may have 1,000 unexpired assertions; past that,
/// only that client is refused.
///
/// Clones share the caches and the remembered assertions.
///
/// ```
/// use fastmcp_oauth::cimd::CimdClientManager;
///
/// let manager = CimdClientManager::builder()
///     .valid_scopes(["notes:read", "notes:write"])
///     .allowed_redirect_uri_patterns(["http://localhost:*", "https://*.example.com/*"])
///     .build();
/// assert!(manager.is_cimd_client_id("https://app.example.com/oauth/client.json"));
/// ```
#[derive(Clone, Debug)]
pub struct CimdClientManager {
    inner: Arc<Inner>,
    valid_scopes: Option<Arc<[String]>>,
}

#[derive(Debug)]
struct Inner {
    enabled: bool,
    default_scope: String,
    patterns: Option<Vec<String>>,
    fetcher: DocumentFetcher,
    assertions: AssertionValidator,
}

/// Configures a [`CimdClientManager`]; [`CimdClientManager::builder`]
/// makes one.  The defaults are Python's.
#[derive(Debug)]
#[must_use]
pub struct CimdClientManagerBuilder {
    enabled: bool,
    default_scope: String,
    valid_scopes: Option<Vec<String>>,
    patterns: Option<Vec<String>>,
    cache_size: usize,
    default_cache_ttl: Duration,
    timeout: Duration,
    overall_timeout: Duration,
    store: Option<AnyStore>,
    transport: Option<Arc<dyn Transport>>,
    clock: Clock,
    max_jtis: usize,
    limits: Limits,
}

impl Default for CimdClientManagerBuilder {
    fn default() -> Self {
        Self {
            enabled: true,
            default_scope: String::new(),
            valid_scopes: None,
            patterns: None,
            cache_size: 1000,
            default_cache_ttl: Duration::from_secs(3600),
            timeout: Duration::from_secs(10),
            overall_timeout: Duration::from_secs(30),
            store: None,
            transport: None,
            clock: Clock::system(),
            max_jtis: MAX_JTIS_PER_CLIENT,
            limits: Limits::default(),
        }
    }
}

impl CimdClientManagerBuilder {
    /// Whether the manager resolves documents at all; `true` by default.
    /// A disabled manager resolves no client.
    pub fn enabled(mut self, enabled: bool) -> Self {
        self.enabled = enabled;
        self
    }

    /// The scope of a client whose document names none; empty by default.
    pub fn default_scope(mut self, scope: impl Into<String>) -> Self {
        self.default_scope = scope.into();
        self
    }

    /// The scopes the server allows.  A scope a document names is narrowed
    /// to these, since the client wrote the document.  Without them, the
    /// document's scope stands.
    pub fn valid_scopes<S: Into<String>>(mut self, scopes: impl IntoIterator<Item = S>) -> Self {
        self.valid_scopes = Some(scopes.into_iter().map(Into::into).collect());
        self
    }

    /// The server's redirect URI patterns, which a redirect URI must match
    /// as well as one of the document's `redirect_uris`.  Without them,
    /// only the document decides; an empty list allows none.
    pub fn allowed_redirect_uri_patterns<S: Into<String>>(
        mut self,
        patterns: impl IntoIterator<Item = S>,
    ) -> Self {
        self.patterns = Some(patterns.into_iter().map(Into::into).collect());
        self
    }

    /// The most documents kept in the cache; 1,000 by default.
    pub fn cache_size(mut self, documents: usize) -> Self {
        self.cache_size = documents;
        self
    }

    /// How long a document whose response sets no lifetime stays fresh;
    /// an hour by default.
    pub fn default_cache_ttl(mut self, ttl: Duration) -> Self {
        self.default_cache_ttl = ttl;
        self
    }

    /// How long each connect, TLS handshake, and read of a document fetch
    /// may take; 10 seconds by default.
    pub fn timeout(mut self, timeout: Duration) -> Self {
        self.timeout = timeout;
        self
    }

    /// How long a whole document fetch, or the key set fetch of an
    /// assertion check, may take; 30 seconds by default.
    pub fn overall_timeout(mut self, timeout: Duration) -> Self {
        self.overall_timeout = timeout;
        self
    }

    /// How long past its freshness a cached document is still served when
    /// its refresh is refused or fails; an hour by default.  Python serves
    /// no stale document.
    pub fn max_staleness(mut self, staleness: Duration) -> Self {
        self.limits.max_staleness = staleness;
        self
    }

    /// The store that keeps the `jti`s of accepted assertions, which
    /// replicas share to refuse an assertion replayed to another replica.
    /// A [`MemoryStore`] by default, which only this process sees.
    pub fn store(mut self, store: AnyStore) -> Self {
        self.store = Some(store);
        self
    }

    #[cfg(test)]
    pub(super) fn transport(mut self, transport: Arc<dyn Transport>) -> Self {
        self.transport = Some(transport);
        self
    }

    #[cfg(test)]
    pub(super) fn clock(mut self, clock: Clock) -> Self {
        self.clock = clock;
        self
    }

    #[cfg(test)]
    pub(super) fn max_jtis(mut self, max_jtis: usize) -> Self {
        self.max_jtis = max_jtis;
        self
    }

    #[cfg(test)]
    pub(super) fn max_fetches(mut self, max_fetches: usize) -> Self {
        self.limits.max_fetches = max_fetches;
        self
    }

    /// The manager.
    pub fn build(self) -> CimdClientManager {
        // Documents and key sets share one count of fetches per address, and
        // the fetcher's slots count them in all and per domain.
        let (documents, keys) = self.transport.map_or_else(
            || {
                let fetcher = ssrf::Fetcher::new()
                    .timeout(self.timeout)
                    .overall_timeout(self.overall_timeout)
                    .connect_gate(Arc::new(AddressLimits::new(FETCHES_PER_ADDRESS)));
                let documents = fetcher
                    .clone()
                    .max_size(MAX_DOCUMENT_SIZE)
                    .require_path(true);
                let keys = fetcher.max_size(MAX_KEY_SET_SIZE);
                let pair: (Arc<dyn Transport>, Arc<dyn Transport>) =
                    (Arc::new(documents), Arc::new(keys));
                pair
            },
            |transport| (transport.clone(), transport),
        );
        let fetcher = DocumentFetcher::new(
            documents,
            self.clock.clone(),
            self.cache_size,
            self.default_cache_ttl,
            self.overall_timeout,
            self.limits,
        );
        let key_sets = KeySets::new(
            keys,
            self.clock.clone(),
            self.overall_timeout,
            self.limits,
            fetcher.slots(),
        );
        let store = self
            .store
            .unwrap_or_else(|| AnyStore::new(MemoryStore::new()));
        let assertions = AssertionValidator::new(self.clock, key_sets, self.max_jtis, store);
        let inner = Inner {
            enabled: self.enabled,
            default_scope: self.default_scope,
            patterns: self.patterns,
            fetcher,
            assertions,
        };
        CimdClientManager {
            inner: Arc::new(inner),
            valid_scopes: self.valid_scopes.map(Into::into),
        }
    }
}

impl Default for CimdClientManager {
    fn default() -> Self {
        Self::builder().build()
    }
}

impl CimdClientManager {
    /// A manager with Python's defaults.
    pub fn new() -> Self {
        Self::default()
    }

    /// A builder for a manager.
    pub fn builder() -> CimdClientManagerBuilder {
        CimdClientManagerBuilder::default()
    }

    /// The scopes the server allows, which a document's scope is narrowed
    /// to, or `None` when the manager has none.
    pub fn valid_scopes(&self) -> Option<&[String]> {
        self.valid_scopes.as_deref()
    }

    /// The manager with `scopes` as its valid scopes when it was built
    /// without any, and unchanged otherwise.  The authorization server
    /// passes the valid scopes of its registration options here, so a
    /// document cannot claim a scope that registration would refuse.
    #[must_use]
    pub fn with_valid_scopes_if_unset<S: Into<String>>(
        mut self,
        scopes: impl IntoIterator<Item = S>,
    ) -> Self {
        if self.valid_scopes.is_none() {
            self.valid_scopes = Some(scopes.into_iter().map(Into::into).collect());
        }
        self
    }

    /// Whether the manager resolves documents at all: a disabled one
    /// resolves none, and the server then neither resolves nor advertises
    /// document clients.
    pub fn is_enabled(&self) -> bool {
        self.inner.enabled
    }

    /// Whether the manager is enabled and `client_id` is a document URL,
    /// as [`is_cimd_client_id`] decides.  Python's
    /// `CIMDClientManager.is_cimd_client_id`.
    pub fn is_cimd_client_id(&self, client_id: &str) -> bool {
        self.inner.enabled && is_cimd_client_id(client_id)
    }

    /// The scopes of `scope`, a space-separated list, that are among the
    /// valid scopes, or `None` when none are.  Without valid scopes it
    /// returns `scope` unchanged.  Python's `restrict_scope`.
    pub fn restrict_scope(&self, scope: Option<&str>) -> Option<String> {
        let Some(valid) = &self.valid_scopes else {
            return scope.map(str::to_owned);
        };
        let kept: Vec<&str> = scope?
            .split(' ')
            .filter(|s| !s.is_empty() && valid.iter().any(|v| v == s))
            .collect();
        (!kept.is_empty()).then(|| kept.join(" "))
    }

    /// The client whose ID is the document URL `client_id`, built from the
    /// document: no secret and no registered redirect URIs, the document's
    /// name, grant types without the JWT bearer grant, and authentication
    /// method, its scope narrowed by
    /// [`restrict_scope`](Self::restrict_scope) or the default scope when
    /// it names none, and the document in [`ClientInfo::cimd`].  `None`,
    /// logged, when the manager is disabled, `client_id` is not a document
    /// URL, or the document cannot be fetched or is not valid.  Python's
    /// `CIMDClientManager.get_client`.
    pub async fn get_client(&self, client_id: &str) -> Option<ClientInfo> {
        if !self.is_cimd_client_id(client_id) {
            return None;
        }
        let doc = match self.inner.fetcher.fetch(client_id).await {
            Ok(doc) => doc,
            Err(error) => {
                tracing::warn!(client_id, %error, "CIMD fetch failed");
                return None;
            }
        };
        let scope = match doc.scope.as_deref().filter(|scope| !scope.is_empty()) {
            Some(scope) => self.restrict_scope(Some(scope)),
            None => Some(self.inner.default_scope.clone()),
        };
        let mut client = ClientInfo::new(client_id);
        client.client_name.clone_from(&doc.client_name);
        // Registration refuses the JWT bearer grant, which needs a client
        // an administrator registered; a document anyone can publish must
        // not get it either.  Python copies every grant type.
        client.grant_types = doc
            .grant_types
            .iter()
            .filter(|grant| *grant != JWT_BEARER_GRANT_TYPE)
            .cloned()
            .collect();
        client.scope = scope;
        client.token_endpoint_auth_method = Some(doc.token_endpoint_auth_method.clone());
        client.cimd = Some(CimdClient::new((*doc).clone(), self.inner.patterns.clone()));
        Some(client)
    }

    /// Checks the RFC 7523 `private_key_jwt` assertion of `client`, a
    /// client this manager resolved, presented at `token_endpoint`.  The
    /// assertion must be signed with RS256, RS384, RS512, PS256, PS384,
    /// PS512, ES256, or ES384 by a key of the document's `jwks_uri`
    /// (fetched through [`ssrf::Fetcher`]) or inline `jwks`; name the
    /// client in `iss` and `sub` and the endpoint in `aud`; expire no more
    /// than 300 seconds after its `iat`, or after now without one; and
    /// carry a `jti` this manager has not accepted before.  Python's
    /// `CIMDClientManager.validate_private_key_jwt`.
    ///
    /// # Errors
    ///
    /// Why the assertion was refused, for the client: the words are fixed
    /// or come from the assertion itself, never from the document or a key
    /// set.
    pub async fn validate_private_key_jwt(
        &self,
        assertion: &str,
        client: &ClientInfo,
        token_endpoint: &str,
    ) -> Result<(), String> {
        let Some(cimd) = &client.cimd else {
            return Err("Client must have CIMD document for private_key_jwt".to_owned());
        };
        if cimd.document.token_endpoint_auth_method != "private_key_jwt" {
            return Err("CIMD document must specify private_key_jwt auth method".to_owned());
        }
        self.inner
            .assertions
            .validate(assertion, &client.client_id, token_endpoint, &cimd.document)
            .await
    }
}

#[cfg(test)]
mod tests;
