//! [`InMemoryOAuthProvider`]: Python `FastMCP`'s `InMemoryOAuthProvider`,
//! which issues codes and tokens without asking anyone, for tests and
//! development.

use std::{
    collections::{HashMap, HashSet},
    sync::{Mutex, MutexGuard, PoisonError},
    time::{SystemTime, UNIX_EPOCH},
};

use fastmcp::AccessToken;

use crate::{
    AuthorizationCode, AuthorizationParams, AuthorizeError, AuthorizeErrorCode, ClientInfo,
    ProviderError, RefreshToken, RevocableToken, TokenError, TokenErrorCode, TokenResponse,
    construct_redirect_uri,
    provider::{OAuthProvider, sha256_hex},
    random,
};

/// How long a code lasts.
const CODE_LIFETIME: f64 = 5.0 * 60.0;
/// How long an access token lasts, in seconds.
const ACCESS_TOKEN_LIFETIME: i64 = 60 * 60;

/// An [`OAuthProvider`] that keeps clients, codes, and tokens in memory and
/// authorizes every request at once, without a login: it sends the browser
/// straight back to the client with a code.  It is for tests and
/// development; anything a server stores is gone when it stops.
///
/// Codes last five minutes, access tokens an hour, and refresh tokens until
/// they are used: a refresh issues a new pair and revokes the old one.
///
/// It detects reuse, as RFC 9700 section 4.14.2 recommends: a code
/// presented after it was exchanged, or a refresh token presented after it
/// was rotated, by the client it was issued to, revokes every token that
/// came from the same code.  Python's provider does not.
#[derive(Debug, Default)]
pub struct InMemoryOAuthProvider {
    state: Mutex<State>,
    clock: Clock,
}

/// The time, in seconds since the epoch, which tests set to move a
/// provider past its codes' and tokens' lifetimes.
#[derive(Debug, Clone, Copy)]
struct Clock(fn() -> f64);

impl Default for Clock {
    fn default() -> Self {
        Self(|| {
            SystemTime::now()
                .duration_since(UNIX_EPOCH)
                .map_or(0.0, |d| d.as_secs_f64())
        })
    }
}

impl Clock {
    fn now(self) -> f64 {
        (self.0)()
    }

    #[expect(
        clippy::cast_possible_truncation,
        reason = "a time in seconds is far below 2^63"
    )]
    fn now_secs(self) -> i64 {
        self.now().floor() as i64
    }
}

#[derive(Debug, Default)]
struct State {
    clients: HashMap<String, ClientInfo>,
    codes: HashMap<String, AuthorizationCode>,
    access_tokens: HashMap<String, AccessToken>,
    refresh_tokens: HashMap<String, RefreshToken>,
    /// The grant of each live token, used code, and rotated refresh token.
    grant_of: HashMap<String, u64>,
    grants: HashMap<u64, Grant>,
    next_grant: u64,
}

/// What one exchanged code led to, through every refresh since.
#[derive(Debug)]
struct Grant {
    client_id: String,
    /// The access token and refresh token in use.
    live: Vec<String>,
    /// The code and the rotated refresh tokens, whose reuse revokes the
    /// grant.  A set, so that checking a token costs one lookup however
    /// many times the grant has been refreshed.
    spent: HashSet<String>,
}

impl State {
    /// Revokes the grant `token` belongs to: its live tokens, and the
    /// record of its spent ones.  Each record is removed as it is passed,
    /// so a replay after this one costs one lookup.
    fn revoke(&mut self, token: &str) {
        let grant = self.grant_of.get(token).and_then(|g| self.grants.remove(g));
        for token in grant.iter().flat_map(|g| g.live.iter().chain(&g.spent)) {
            self.access_tokens.remove(token);
            self.refresh_tokens.remove(token);
            self.grant_of.remove(token);
        }
    }

    /// Whether `token`, not live, is a used code or rotated refresh token
    /// of `client_id`'s, which is a replay.
    fn is_replay(&self, token: &str, client_id: &str) -> bool {
        let grant = self.grant_of.get(token).and_then(|g| self.grants.get(g));
        grant.is_some_and(|g| g.client_id == client_id && g.spent.contains(token))
    }

    /// Starts a grant for `client_id` from `code`.
    fn start_grant(&mut self, client_id: &str, code: &str) -> u64 {
        let grant = self.next_grant;
        self.next_grant += 1;
        self.grants.insert(
            grant,
            Grant {
                client_id: client_id.to_owned(),
                live: Vec::new(),
                spent: HashSet::from([code.to_owned()]),
            },
        );
        self.grant_of.insert(code.to_owned(), grant);
        grant
    }

    /// Retires the live tokens of `grant`, keeping `refresh` as spent.
    fn rotate(&mut self, grant: u64, refresh: &str) {
        let live = self.grants.get_mut(&grant).map(|record| {
            record.spent.insert(refresh.to_owned());
            std::mem::take(&mut record.live)
        });
        for token in live.into_iter().flatten() {
            self.access_tokens.remove(&token);
            self.refresh_tokens.remove(&token);
            if token != refresh {
                self.grant_of.remove(&token);
            }
        }
    }

    /// Issues an access token and a refresh token in `grant` for
    /// `client_id` that grant `scopes`.
    fn issue(
        &mut self,
        grant: u64,
        client_id: &str,
        scopes: &[String],
        resource: Option<String>,
        now: i64,
    ) -> TokenResponse {
        let access = format!("test_access_token_{}", random::token_hex::<32>());
        let refresh = format!("test_refresh_token_{}", random::token_hex::<32>());
        let mut access_token = AccessToken::new(access.clone(), client_id, scopes.to_vec());
        access_token.expires_at = Some(now.saturating_add(ACCESS_TOKEN_LIFETIME));
        access_token.resource.clone_from(&resource);
        let mut refresh_token = RefreshToken::new(refresh.clone(), client_id, scopes.to_vec());
        refresh_token.resource = resource;
        self.access_tokens.insert(access.clone(), access_token);
        self.refresh_tokens.insert(refresh.clone(), refresh_token);
        for token in [&access, &refresh] {
            self.grant_of.insert(token.clone(), grant);
        }
        let live = vec![access.clone(), refresh.clone()];
        self.grants
            .entry(grant)
            .and_modify(|record| record.live = live);
        let mut response = TokenResponse::bearer(access);
        response.expires_in = Some(ACCESS_TOKEN_LIFETIME);
        response.scope = Some(scopes.join(" "));
        response.refresh_token = Some(refresh);
        response
    }
}

impl InMemoryOAuthProvider {
    /// A provider with no clients.
    pub fn new() -> Self {
        Self::default()
    }

    /// The state.  Every lock is held only for map operations, never
    /// across an await, and no operation leaves the maps half-changed, so a
    /// panic elsewhere that poisons the lock leaves the state usable.
    fn state(&self) -> MutexGuard<'_, State> {
        self.state.lock().unwrap_or_else(PoisonError::into_inner)
    }
}

#[expect(
    clippy::unused_async_trait_impl,
    reason = "the trait's methods are async for providers that wait on a store; this one does not"
)]
impl OAuthProvider for InMemoryOAuthProvider {
    async fn get_client(&self, client_id: &str) -> Result<Option<ClientInfo>, ProviderError> {
        Ok(self.state().clients.get(client_id).cloned())
    }

    async fn register_client(&self, mut client: ClientInfo) -> Result<(), ProviderError> {
        // Keep the hash of the secret, as Go's store backend does, so that
        // a copy of the provider's state does not give away the secrets.
        if let Some(secret) = client.client_secret.take().filter(|s| !s.is_empty()) {
            client.client_secret_sha256 = Some(sha256_hex(&secret));
        }
        self.state()
            .clients
            .insert(client.client_id.clone(), client);
        Ok(())
    }

    /// A code for the request, sent straight back to the client.  The code
    /// grants the requested scopes the client registered for.
    async fn authorize(
        &self,
        client: &ClientInfo,
        params: AuthorizationParams,
    ) -> Result<String, ProviderError> {
        let mut state = self.state();
        // A client resolved from a client ID metadata document is never
        // stored here; the server fetched and checked its document.
        if client.cimd.is_none() && !state.clients.contains_key(&client.client_id) {
            let description = format!("Client '{}' not registered.", client.client_id);
            return Err(
                AuthorizeError::new(AuthorizeErrorCode::UnauthorizedClient, description).into(),
            );
        }
        let mut scopes = params.scopes.clone().unwrap_or_default();
        if let Some(allowed) = client.scope.as_deref().filter(|s| !s.is_empty()) {
            let allowed: Vec<&str> = allowed.split_whitespace().collect();
            scopes.retain(|s| allowed.contains(&s.as_str()));
        }
        let value = format!("test_auth_code_{}", random::token_hex::<16>());
        let code = AuthorizationCode::new(
            &value,
            &client.client_id,
            &params,
            scopes,
            self.clock.now() + CODE_LIFETIME,
        );
        state.codes.insert(value.clone(), code);
        let query = [
            ("code", Some(value.as_str())),
            ("state", params.state.as_deref()),
        ];
        Ok(construct_redirect_uri(&params.redirect_uri, &query))
    }

    async fn load_authorization_code(
        &self,
        client: &ClientInfo,
        code: &str,
    ) -> Result<Option<AuthorizationCode>, ProviderError> {
        let mut state = self.state();
        let Some(found) = state.codes.get(code) else {
            if state.is_replay(code, &client.client_id) {
                state.revoke(code);
            }
            return Ok(None);
        };
        if found.client_id != client.client_id {
            return Ok(None);
        }
        if found.expires_at < self.clock.now() {
            state.codes.remove(code);
            return Ok(None);
        }
        Ok(Some(found.clone()))
    }

    /// Tokens for the code, which is removed under the same lock that
    /// checks it is there, so two concurrent exchanges of one code cannot
    /// both get tokens.
    async fn exchange_authorization_code(
        &self,
        client: &ClientInfo,
        code: AuthorizationCode,
    ) -> Result<TokenResponse, ProviderError> {
        let mut state = self.state();
        if state.codes.remove(&code.code).is_none() {
            let description = "Authorization code not found or already used.";
            return Err(TokenError::new(TokenErrorCode::InvalidGrant, description).into());
        }
        let now = self.clock.now_secs();
        let grant = state.start_grant(&client.client_id, &code.code);
        Ok(state.issue(grant, &client.client_id, &code.scopes, code.resource, now))
    }

    async fn load_refresh_token(
        &self,
        client: &ClientInfo,
        token: &str,
    ) -> Result<Option<RefreshToken>, ProviderError> {
        let mut state = self.state();
        let Some(found) = state.refresh_tokens.get(token).cloned() else {
            if state.is_replay(token, &client.client_id) {
                state.revoke(token);
            }
            return Ok(None);
        };
        if found.client_id != client.client_id {
            return Ok(None);
        }
        if found
            .expires_at
            .is_some_and(|at| at < self.clock.now_secs())
        {
            state.revoke(token);
            return Ok(None);
        }
        Ok(Some(found))
    }

    /// A new pair of tokens with `scopes`.  The old pair is revoked under
    /// the same lock that checks it is there, so a refresh token works
    /// once.
    async fn exchange_refresh_token(
        &self,
        client: &ClientInfo,
        token: RefreshToken,
        scopes: Vec<String>,
    ) -> Result<TokenResponse, ProviderError> {
        if scopes.iter().any(|s| !token.scopes.contains(s)) {
            let description = "Requested scopes exceed those authorized by the refresh token.";
            return Err(TokenError::new(TokenErrorCode::InvalidScope, description).into());
        }
        let mut state = self.state();
        let grant = state.grant_of.get(&token.token).copied();
        let (true, Some(grant)) = (state.refresh_tokens.contains_key(&token.token), grant) else {
            return Err(TokenError::new(
                TokenErrorCode::InvalidGrant,
                "refresh token does not exist",
            )
            .into());
        };
        state.rotate(grant, &token.token);
        let now = self.clock.now_secs();
        Ok(state.issue(grant, &client.client_id, &scopes, token.resource, now))
    }

    async fn load_access_token(&self, token: &str) -> Result<Option<AccessToken>, ProviderError> {
        let mut state = self.state();
        let Some(found) = state.access_tokens.get(token).cloned() else {
            return Ok(None);
        };
        if found
            .expires_at
            .is_some_and(|at| at < self.clock.now_secs())
        {
            // Only the access token goes: the client refreshes with the
            // refresh token next.  Python's revokes both, which logs out
            // every client that presents an expired token first.
            state.access_tokens.remove(token);
            state.grant_of.remove(token);
            return Ok(None);
        }
        Ok(Some(found))
    }

    async fn revoke_token(&self, token: RevocableToken) -> Result<(), ProviderError> {
        let token = match &token {
            RevocableToken::Access(token) => &token.token,
            RevocableToken::Refresh(token) => &token.token,
        };
        self.state().revoke(token);
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::*;

    fn start() -> f64 {
        1_000_000.0
    }

    /// An hour and a second after [`start`]: past every code and access
    /// token issued then.
    fn later() -> f64 {
        start() + 3601.0
    }

    fn client() -> ClientInfo {
        let mut client = ClientInfo::new("c");
        client.scope = Some("read write".to_owned());
        client
    }

    fn params(scopes: &[&str]) -> AuthorizationParams {
        let mut params = AuthorizationParams::new("challenge", "http://localhost/cb");
        params.scopes = Some(scopes.iter().map(|s| (*s).to_owned()).collect());
        params.state = Some("s".to_owned());
        params
    }

    /// A provider at [`start`] with [`client`] registered.
    async fn provider() -> InMemoryOAuthProvider {
        let provider = InMemoryOAuthProvider {
            clock: Clock(start),
            ..InMemoryOAuthProvider::new()
        };
        provider.register_client(client()).await.unwrap();
        provider
    }

    /// The `Debug` output of the token refusal with `code` and
    /// `description`, which an error is compared with.
    fn token_refusal(code: TokenErrorCode, description: &str) -> String {
        let error = TokenError::new(code, description);
        format!("{:?}", ProviderError::from(error))
    }

    /// The code in a redirect from `authorize`.
    fn code_of(location: &str) -> String {
        let url = url::Url::parse(location).unwrap();
        let (_, code) = url.query_pairs().find(|(k, _)| k == "code").unwrap();
        code.into_owned()
    }

    /// The code [`tokens`] exchanged, and what it got.
    async fn code_and_tokens(provider: &InMemoryOAuthProvider) -> (String, TokenResponse) {
        let location = provider
            .authorize(&client(), params(&["read"]))
            .await
            .unwrap();
        let value = code_of(&location);
        let code = provider
            .load_authorization_code(&client(), &value)
            .await
            .unwrap()
            .unwrap();
        let issued = provider.exchange_authorization_code(&client(), code).await;
        (value, issued.unwrap())
    }

    /// Rotates `refresh` and returns the new pair.
    async fn rotate(provider: &InMemoryOAuthProvider, refresh: &str) -> TokenResponse {
        let token = provider.load_refresh_token(&client(), refresh).await;
        let token = token.unwrap().unwrap();
        let scopes = token.scopes.clone();
        provider
            .exchange_refresh_token(&client(), token, scopes)
            .await
            .unwrap()
    }

    #[rstest]
    #[case::by_its_client("c", true)]
    #[case::by_another_client("other", false)]
    #[tokio::test]
    async fn a_replayed_code_revokes_the_tokens_it_bought(
        #[case] presenter: &str,
        #[case] revoked: bool,
    ) {
        let provider = provider().await;
        let (code, issued) = code_and_tokens(&provider).await;

        let replay = provider
            .load_authorization_code(&ClientInfo::new(presenter), &code)
            .await;

        let access = provider.load_access_token(&issued.access_token).await;
        assert_eq!(
            (replay.unwrap().is_none(), access.unwrap().is_none()),
            (true, revoked)
        );
    }

    #[tokio::test]
    async fn a_replayed_refresh_token_revokes_the_newest_tokens() {
        let provider = provider().await;
        let (_, first) = code_and_tokens(&provider).await;
        let first_refresh = first.refresh_token.unwrap();
        let second = rotate(&provider, &first_refresh).await;
        let third = rotate(&provider, &second.refresh_token.unwrap()).await;

        let replay = provider.load_refresh_token(&client(), &first_refresh).await;

        let access = provider.load_access_token(&third.access_token).await;
        let refresh = third.refresh_token.unwrap();
        let refresh = provider.load_refresh_token(&client(), &refresh).await;
        assert!(replay.unwrap().is_none());
        assert!(access.unwrap().is_none());
        assert!(refresh.unwrap().is_none());
    }

    #[tokio::test]
    async fn a_replay_removes_every_record_of_the_grant() {
        let provider = provider().await;
        let (code, first) = code_and_tokens(&provider).await;
        let first_refresh = first.refresh_token.unwrap();
        let second = rotate(&provider, &first_refresh).await;
        rotate(&provider, &second.refresh_token.unwrap()).await;

        provider
            .load_refresh_token(&client(), &first_refresh)
            .await
            .unwrap();

        // A second replay finds nothing to walk.
        let state = provider.state();
        assert!(state.grants.is_empty());
        assert!(!state.grant_of.contains_key(&code));
        assert!(state.grant_of.is_empty());
    }

    async fn tokens(provider: &InMemoryOAuthProvider) -> TokenResponse {
        let location = provider
            .authorize(&client(), params(&["read"]))
            .await
            .unwrap();
        let code = provider
            .load_authorization_code(&client(), &code_of(&location))
            .await
            .unwrap()
            .unwrap();
        provider
            .exchange_authorization_code(&client(), code)
            .await
            .unwrap()
    }

    #[tokio::test]
    async fn authorize_refuses_an_unregistered_client() {
        let provider = provider().await;
        let error = provider
            .authorize(&ClientInfo::new("stranger"), params(&[]))
            .await
            .unwrap_err();
        let expected = AuthorizeError::new(
            AuthorizeErrorCode::UnauthorizedClient,
            "Client 'stranger' not registered.",
        );
        assert_eq!(
            format!("{error:?}"),
            format!("{:?}", ProviderError::from(expected))
        );
    }

    #[tokio::test]
    async fn a_code_grants_only_the_scopes_the_client_registered() {
        let provider = provider().await;
        let location = provider
            .authorize(&client(), params(&["read", "admin"]))
            .await
            .unwrap();
        let code = provider
            .load_authorization_code(&client(), &code_of(&location))
            .await
            .unwrap()
            .unwrap();
        assert_eq!(code.scopes, ["read"]);
        assert_eq!(code.expires_at, start() + 300.0);
    }

    #[tokio::test]
    async fn a_client_without_a_registered_scope_gets_the_scopes_it_asks_for() {
        let provider = provider().await;
        let mut unscoped = ClientInfo::new("u");
        unscoped.scope = Some(String::new());
        provider.register_client(unscoped.clone()).await.unwrap();
        let location = provider
            .authorize(&unscoped, params(&["read", "admin"]))
            .await
            .unwrap();
        let code = provider
            .load_authorization_code(&unscoped, &code_of(&location))
            .await
            .unwrap()
            .unwrap();
        assert_eq!(code.scopes, ["read", "admin"]);
    }

    #[tokio::test]
    async fn a_code_is_not_loaded_for_another_client() {
        let provider = provider().await;
        let location = provider.authorize(&client(), params(&[])).await.unwrap();
        let other = ClientInfo::new("other");
        let code = provider
            .load_authorization_code(&other, &code_of(&location))
            .await
            .unwrap();
        assert!(code.is_none());
    }

    #[tokio::test]
    async fn an_expired_code_is_forgotten() {
        let mut provider = provider().await;
        let location = provider.authorize(&client(), params(&[])).await.unwrap();
        provider.clock = Clock(later);
        let code = code_of(&location);
        let loaded = provider.load_authorization_code(&client(), &code).await;
        assert!(loaded.unwrap().is_none());
        assert!(provider.state().codes.is_empty());
    }

    #[tokio::test]
    async fn a_code_is_exchanged_once() {
        let provider = provider().await;
        let location = provider.authorize(&client(), params(&[])).await.unwrap();
        let code = provider
            .load_authorization_code(&client(), &code_of(&location))
            .await
            .unwrap()
            .unwrap();
        let first = provider
            .exchange_authorization_code(&client(), code.clone())
            .await;
        let second = provider.exchange_authorization_code(&client(), code).await;
        assert!(first.is_ok());
        let expected = token_refusal(
            TokenErrorCode::InvalidGrant,
            "Authorization code not found or already used.",
        );
        assert_eq!(format!("{:?}", second.unwrap_err()), expected);
    }

    #[tokio::test]
    async fn an_access_token_lasts_an_hour() {
        let provider = provider().await;
        let issued = tokens(&provider).await;
        assert_eq!(issued.expires_in, Some(3600));
        let token = provider
            .load_access_token(&issued.access_token)
            .await
            .unwrap()
            .unwrap();
        assert_eq!(token.expires_at, Some(1_003_600));
    }

    #[tokio::test]
    async fn an_expired_access_token_leaves_its_refresh_token() {
        let mut provider = provider().await;
        let issued = tokens(&provider).await;
        provider.clock = Clock(later);
        let access = provider.load_access_token(&issued.access_token).await;
        let refresh = issued.refresh_token.unwrap();
        let refresh = provider.load_refresh_token(&client(), &refresh).await;
        assert!(access.unwrap().is_none());
        assert!(refresh.unwrap().is_some());
    }

    #[tokio::test]
    async fn an_expired_refresh_token_is_revoked_with_its_access_token() {
        let provider = provider().await;
        let issued = tokens(&provider).await;
        let refresh = issued.refresh_token.unwrap();
        provider
            .state()
            .refresh_tokens
            .get_mut(&refresh)
            .unwrap()
            .expires_at = Some(1);
        let loaded = provider.load_refresh_token(&client(), &refresh).await;
        let access = provider.load_access_token(&issued.access_token).await;
        assert!(loaded.unwrap().is_none());
        assert!(access.unwrap().is_none());
    }

    #[tokio::test]
    async fn a_refresh_token_is_not_loaded_for_another_client() {
        let provider = provider().await;
        let refresh = tokens(&provider).await.refresh_token.unwrap();
        let loaded = provider
            .load_refresh_token(&ClientInfo::new("other"), &refresh)
            .await;
        assert!(loaded.unwrap().is_none());
    }

    #[rstest]
    #[case::access(|access, _| RevocableToken::Access(access))]
    #[case::refresh(|_, refresh| RevocableToken::Refresh(refresh))]
    #[tokio::test]
    async fn revoking_one_token_revokes_its_pair(
        #[case] pick: fn(AccessToken, RefreshToken) -> RevocableToken,
    ) {
        let provider = provider().await;
        let issued = tokens(&provider).await;
        let refresh_value = issued.refresh_token.clone().unwrap();
        let access_token = provider
            .load_access_token(&issued.access_token)
            .await
            .unwrap()
            .unwrap();
        let refresh_token = provider
            .load_refresh_token(&client(), &refresh_value)
            .await
            .unwrap()
            .unwrap();
        provider
            .revoke_token(pick(access_token, refresh_token))
            .await
            .unwrap();
        let state = provider.state();
        assert!(state.access_tokens.is_empty());
        assert!(state.refresh_tokens.is_empty());
        assert!(state.grant_of.is_empty());
    }

    #[tokio::test]
    async fn a_refresh_rotates_the_pair() {
        let provider = provider().await;
        let issued = tokens(&provider).await;
        let refresh = issued.refresh_token.unwrap();
        let token = provider
            .load_refresh_token(&client(), &refresh)
            .await
            .unwrap()
            .unwrap();
        let rotated = provider
            .exchange_refresh_token(&client(), token.clone(), vec!["read".to_owned()])
            .await
            .unwrap();
        let again = provider
            .exchange_refresh_token(&client(), token, vec![])
            .await;
        assert_ne!(rotated.access_token, issued.access_token);
        let old = provider.load_access_token(&issued.access_token).await;
        assert!(old.unwrap().is_none());
        let expected = token_refusal(TokenErrorCode::InvalidGrant, "refresh token does not exist");
        assert_eq!(format!("{:?}", again.unwrap_err()), expected);
    }

    #[tokio::test]
    async fn a_refresh_cannot_widen_the_scopes() {
        let provider = provider().await;
        let refresh = tokens(&provider).await.refresh_token.unwrap();
        let token = provider
            .load_refresh_token(&client(), &refresh)
            .await
            .unwrap()
            .unwrap();
        let error = provider
            .exchange_refresh_token(&client(), token, vec!["write".to_owned()])
            .await
            .unwrap_err();
        let expected = token_refusal(
            TokenErrorCode::InvalidScope,
            "Requested scopes exceed those authorized by the refresh token.",
        );
        assert_eq!(format!("{error:?}"), expected);
    }

    #[tokio::test]
    async fn an_unknown_access_token_is_none() {
        let provider = provider().await;
        let loaded = provider.load_access_token("nope").await.unwrap();
        assert!(loaded.is_none());
    }

    #[tokio::test]
    async fn an_unknown_code_or_refresh_token_is_none() {
        let provider = provider().await;
        let code = provider.load_authorization_code(&client(), "nope").await;
        let refresh = provider.load_refresh_token(&client(), "nope").await;
        assert_eq!((code.unwrap(), refresh.unwrap()), (None, None));
    }
}
