//! The token endpoint's side of an [`OAuthProxy`](super::OAuthProxy): codes
//! redeemed for the proxy's own tokens, and refresh tokens rotated, each
//! refresh going to the upstream provider.

use std::time::{Duration, SystemTime};

use fastmcp::store::Ttl;
use serde_json::Value;

use super::{
    ACCESS_TOKEN_EXPIRY, ACCESS_TOKEN_EXPIRY_NO_REFRESH, Core, MAX_UPSTREAM_LIFETIME,
    REFRESH_REUSE_GRACE, failed,
    hooks::{ClaimsError, JsonObject, extract_claims, guard},
    py_time,
    records::{
        EndedGrant, JtiMapping, RefreshTokenMetadata, RotatedRefreshToken, UpstreamTokenSet,
    },
    secs, token_urlsafe, unix_seconds,
};
use crate::{
    AuthorizationCode, ClientInfo, ProviderError, RefreshToken, TokenError, TokenErrorCode,
    TokenResponse,
    provider::sha256_hex,
    tokens::{Grant, JwtIssuer, REFRESH},
    upstream::{UpstreamError, int_field, parse_scopes, saturate},
};

/// The lifetimes, in seconds, of a grant's tokens.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) struct Lifetimes {
    /// The upstream access token's.
    pub(super) upstream_access: i64,
    /// The proxy's access token's.
    pub(super) access: i64,
    /// The refresh tokens', or 0 without an upstream refresh token.
    pub(super) refresh: i64,
}

impl Lifetimes {
    /// How long a grant's upstream tokens are kept: until its longest-lived
    /// token expires, and at least a second.
    pub(super) fn store_ttl(self) -> Ttl {
        seconds_ttl(self.refresh.max(self.upstream_access).max(self.access))
    }
}

/// A TTL of `n` seconds, and at least one.
pub(super) fn seconds_ttl(n: i64) -> Ttl {
    Ttl::After(Duration::from_secs(u64::try_from(n).unwrap_or(0).max(1)))
}

/// A lifetime from an upstream token response, in seconds, from 0 to
/// [`MAX_UPSTREAM_LIFETIME`].  A negative lifetime reads as 0, a token that
/// has already expired, so its expiry is not centuries away.
pub(super) fn lifetime_field(object: &JsonObject, name: &str) -> Option<i64> {
    int_field(object, name).map(|n| n.clamp(0, MAX_UPSTREAM_LIFETIME))
}

/// The seconds from `now` until `expires_at`, a stored expiry in Unix
/// seconds, from 1 to [`MAX_UPSTREAM_LIFETIME`].  A Python proxy can store
/// an expiry past any `i64`, since Python's `int()` has no limit.
pub(super) fn seconds_until(expires_at: f64, now: SystemTime) -> i64 {
    saturate(expires_at - py_time(now)).clamp(1, MAX_UPSTREAM_LIFETIME)
}

/// `seconds` after `now`, as Python's `time.time()` writes it.
fn py_after(now: SystemTime, seconds: i64) -> f64 {
    let later = now + Duration::from_secs(u64::try_from(seconds).unwrap_or(0));
    py_time(later)
}

fn invalid_grant(description: &str) -> ProviderError {
    TokenError::new(TokenErrorCode::InvalidGrant, description).into()
}

impl Core {
    /// The proxy's code when this proxy issued it to `client` and it has
    /// not expired.  An expired code is deleted.
    pub(super) async fn load_authorization_code(
        &self,
        client: &ClientInfo,
        code: &str,
    ) -> Result<Option<AuthorizationCode>, ProviderError> {
        let codes = &self.records.codes;
        let Some(record) = codes.get(code).await.map_err(failed)? else {
            return Ok(None);
        };
        if self.py_now() > record.expires_at {
            codes.delete(code).await.map_err(failed)?;
            return Ok(None);
        }
        let resource = self.jwt().map(|issuer| issuer.audience);
        let foreign = (!record.issuer.is_empty() && record.issuer != self.server_issuer())
            || (!record.resource.is_empty() && Some(&record.resource) != resource.as_ref());
        if record.client_id != client.client_id || foreign {
            return Ok(None);
        }
        let mut loaded = AuthorizationCode::new(
            code,
            record.client_id,
            &crate::AuthorizationParams::new(
                record.code_challenge.unwrap_or_default(),
                record.redirect_uri,
            ),
            record.scopes,
            record.expires_at,
        );
        // The token request must repeat the redirect URI, which the
        // authorization request always named or resolved.
        loaded.redirect_uri_provided_explicitly = true;
        Ok(Some(loaded))
    }

    /// Redeems the proxy's code: keeps the upstream tokens the code holds as
    /// a new grant, and issues the client the proxy's own tokens, which name
    /// the grant by their `jti`.  Only the first of several requests that
    /// present the same code redeems it.
    pub(super) async fn exchange_authorization_code(
        &self,
        client: &ClientInfo,
        code: AuthorizationCode,
    ) -> Result<TokenResponse, ProviderError> {
        let issuer = routed(self.jwt())?;
        let codes = &self.records.codes;
        // The code was loaded a moment ago, so only a concurrent exchange
        // finds it gone.
        let record = codes.get(&code.code).await.map_err(failed)?;
        let record = record.ok_or_else(|| invalid_grant("Authorization code not found"))?;
        let idp = record.idp_tokens;
        // A lifetime that is not positive means the upstream access token
        // is already unusable; refuse before using up the code.
        let expires_in = int_field(&idp, "expires_in");
        if expires_in.is_some_and(|n| n <= 0) {
            return Err(invalid_grant(
                "Upstream access token has a non-positive expires_in",
            ));
        }
        let granted = idp
            .get("scope")
            .and_then(parse_scopes)
            .unwrap_or(code.scopes);
        let translate = || self.hooks.translate_scopes_from_idp(granted);
        let granted = guard("translate_scopes_from_idp", translate).map_err(failed)?;
        if !codes.delete(&code.code).await.map_err(failed)? {
            return Err(invalid_grant("Authorization code already used"));
        }
        let upstream_refresh = idp
            .get("refresh_token")
            .and_then(Value::as_str)
            .filter(|t| !t.is_empty())
            .map(str::to_owned);
        let lifetimes = self.code_lifetimes(&idp, expires_in, upstream_refresh.is_some());
        let now = self.now();
        let set = UpstreamTokenSet {
            upstream_token_id: token_urlsafe::<32>(),
            access_token: text(&idp, "access_token").unwrap_or_default().to_owned(),
            refresh_token_expires_at: upstream_refresh
                .as_ref()
                .map(|_| py_after(now, lifetimes.refresh)),
            refresh_token: upstream_refresh,
            expires_at: py_after(now, lifetimes.upstream_access),
            token_type: text(&idp, "token_type").unwrap_or(BEARER).to_owned(),
            scope: granted.join(" "),
            client_id: client.client_id.clone(),
            created_at: py_time(now),
            raw_token_data: idp,
            upstream_claims: None,
        };
        let upstream = &self.records.upstream_tokens;
        let ttl = lifetimes.store_ttl();
        upstream
            .put(&set.upstream_token_id, &set, ttl)
            .await
            .map_err(failed)?;
        let claims = extract_claims(&*self.hooks, &set.raw_token_data)
            .await
            .map_err(failed)?;
        let with_refresh = set.refresh_token.is_some();
        let tokens = self
            .issue_tokens(
                &issuer,
                client,
                &granted,
                &set.upstream_token_id,
                lifetimes,
                claims.as_ref(),
                with_refresh,
            )
            .await?;
        self.renew_registration(&client.client_id).await?;
        Ok(tokens)
    }

    /// A new grant's lifetimes from the upstream token response, as Python
    /// `FastMCP` works them out: `expires_in` when given, else the
    /// configured fallback, else an hour with a refresh token and a year
    /// without, since a provider without refresh, such as a GitHub OAuth
    /// App, issues long-lived tokens.
    pub(super) fn code_lifetimes(
        &self,
        idp: &JsonObject,
        expires_in: Option<i64>,
        has_refresh: bool,
    ) -> Lifetimes {
        let settings = &self.settings;
        let upstream_access = match (expires_in, settings.fallback_access_token_expiry) {
            (Some(n), _) => n.min(MAX_UPSTREAM_LIFETIME),
            (None, Some(fallback)) => fallback,
            (None, None) if has_refresh => ACCESS_TOKEN_EXPIRY,
            (None, None) => ACCESS_TOKEN_EXPIRY_NO_REFRESH,
        };
        // The proxy's access token may outlive the upstream one only when
        // the proxy can refresh it.
        let access = match settings.access_token_expiry {
            Some(n) if has_refresh => n,
            Some(n) => n.min(upstream_access),
            None => upstream_access,
        };
        let refresh = if has_refresh {
            lifetime_field(idp, "refresh_expires_in")
                .filter(|n| *n != 0)
                .unwrap_or_else(|| secs(settings.fallback_refresh_token_expiry))
        } else {
            0
        };
        Lifetimes {
            upstream_access,
            access,
            refresh,
        }
    }

    /// Issues the proxy's access token, and a refresh token when the grant
    /// can refresh, and records which grant each names.
    #[expect(clippy::too_many_arguments, reason = "each is a part of the grant")]
    async fn issue_tokens(
        &self,
        issuer: &JwtIssuer,
        client: &ClientInfo,
        scopes: &[String],
        grant_id: &str,
        lifetimes: Lifetimes,
        claims: Option<&JsonObject>,
        with_refresh: bool,
    ) -> Result<TokenResponse, ProviderError> {
        let now = self.now();
        let (access_jti, refresh_jti) = (token_urlsafe::<32>(), token_urlsafe::<32>());
        let grant = |jti, expires_in| Grant {
            client_id: &client.client_id,
            scopes,
            jti,
            expires_in,
            upstream_claims: claims,
        };
        let mapping = |jti: &str| JtiMapping {
            jti: jti.to_owned(),
            upstream_token_id: grant_id.to_owned(),
            created_at: py_time(now),
        };
        let jtis = &self.records.jtis;
        let access = issuer.access_token(&grant(&access_jti, lifetimes.access));
        jtis.put(
            &access_jti,
            &mapping(&access_jti),
            seconds_ttl(lifetimes.access),
        )
        .await
        .map_err(failed)?;
        let mut tokens = TokenResponse::bearer(access);
        tokens.expires_in = Some(lifetimes.access);
        tokens.scope = Some(scopes.join(" "));
        if !with_refresh {
            return Ok(tokens);
        }
        let refresh = issuer.refresh_token(&grant(&refresh_jti, lifetimes.refresh), grant_id);
        let ttl = seconds_ttl(lifetimes.refresh);
        jtis.put(&refresh_jti, &mapping(&refresh_jti), ttl)
            .await
            .map_err(failed)?;
        let metadata = RefreshTokenMetadata {
            client_id: client.client_id.clone(),
            scopes: scopes.to_vec(),
            expires_at: Some(unix_seconds(now).saturating_add(lifetimes.refresh)),
            created_at: py_time(now),
        };
        let refresh_tokens = &self.records.refresh_tokens;
        refresh_tokens
            .put(&sha256_hex(&refresh), &metadata, ttl)
            .await
            .map_err(failed)?;
        tokens.refresh_token = Some(refresh);
        Ok(tokens)
    }

    /// The refresh token when the proxy issued it to `client` and has not
    /// rotated or revoked it.  A rotated token presented again ends its
    /// grant.
    pub(super) async fn load_refresh_token(
        &self,
        client: &ClientInfo,
        token: &str,
    ) -> Result<Option<RefreshToken>, ProviderError> {
        let key = sha256_hex(token);
        let Some(metadata) = self
            .records
            .refresh_tokens
            .get(&key)
            .await
            .map_err(failed)?
        else {
            self.end_grant_on_reuse(client, &key).await?;
            return Ok(None);
        };
        if metadata.client_id != client.client_id {
            return Ok(None);
        }
        let mut loaded = RefreshToken::new(token, metadata.client_id, metadata.scopes);
        loaded.expires_at = metadata.expires_at;
        Ok(Some(loaded))
    }

    /// Ends the grant of a rotated refresh token presented again by the
    /// client it was issued to, more than the grace period after it was
    /// rotated: the newer tokens may be in someone else's hands (OAuth 2.1
    /// section 4.3.1).  Within the grace period the presentation is taken
    /// as a duplicate, such as two concurrent refreshes, and only refused.
    ///
    /// Once the grant has ended, the record of the rotation is deleted, so
    /// presenting the same token again costs one lookup.
    async fn end_grant_on_reuse(
        &self,
        client: &ClientInfo,
        key: &str,
    ) -> Result<(), ProviderError> {
        let rotated = self.records.rotated.get(key).await.map_err(failed)?;
        let Some(rotated) = rotated.filter(|r| r.client_id == client.client_id) else {
            return Ok(());
        };
        if self.py_now() - rotated.rotated_at <= REFRESH_REUSE_GRACE {
            return Ok(());
        }
        let grant_id = &rotated.upstream_token_id;
        let set = self
            .records
            .upstream_tokens
            .get(grant_id)
            .await
            .map_err(failed)?;
        if let Some(refresh) = set.and_then(|set| set.refresh_token) {
            self.revoke_upstream(&refresh).await;
        }
        self.end_grant(grant_id).await?;
        tracing::warn!(client_id = %client.client_id, "Rotated refresh token reused; ended its grant");
        self.records.rotated.delete(key).await.map_err(failed)?;
        Ok(())
    }

    /// Ends a grant, so every token of the proxy's that names it stops
    /// working.  The marker is written before the upstream tokens are
    /// deleted, and a refresh checks it after it writes them, so a refresh
    /// that races this cannot bring the grant back.
    pub(super) async fn end_grant(&self, grant_id: &str) -> Result<(), ProviderError> {
        let marker = EndedGrant {
            ended_at: self.py_now(),
        };
        let ttl = Ttl::After(
            self.settings
                .fallback_refresh_token_expiry
                .max(Duration::from_secs(1)),
        );
        self.records
            .ended
            .put(grant_id, &marker, ttl)
            .await
            .map_err(failed)?;
        self.records
            .upstream_tokens
            .delete(grant_id)
            .await
            .map_err(failed)?;
        Ok(())
    }

    /// Stores a grant's refreshed upstream tokens unless the grant has
    /// ended, and reports whether it is still alive.  When the grant ended
    /// while the refresh was in flight, the tokens are deleted again.
    pub(super) async fn store_refreshed(
        &self,
        set: &UpstreamTokenSet,
        ttl: Ttl,
    ) -> Result<bool, ProviderError> {
        let records = &self.records;
        let id = &set.upstream_token_id;
        records
            .upstream_tokens
            .put(id, set, ttl)
            .await
            .map_err(failed)?;
        if records.ended.get(id).await.map_err(failed)?.is_none() {
            return Ok(true);
        }
        records.upstream_tokens.delete(id).await.map_err(failed)?;
        Ok(false)
    }

    /// Stores refreshed upstream tokens, then runs the hooks on them and
    /// stores what they return: the provider may have rotated its refresh
    /// token, and a hook that fails or panics must not lose it.  Returns
    /// the translated scopes and the claims, or `None` when the grant has
    /// ended.  Failed claims are stored as none.
    pub(super) async fn store_then_hook(
        &self,
        set: &mut UpstreamTokenSet,
        granted: Vec<String>,
        ttl: Ttl,
    ) -> Result<Option<(Vec<String>, Result<Option<JsonObject>, ClaimsError>)>, ProviderError> {
        if !self.store_refreshed(set, ttl).await? {
            return Ok(None);
        }
        let translate = || self.hooks.translate_scopes_from_idp(granted);
        let translated = guard("translate_scopes_from_idp", translate).map_err(failed)?;
        set.scope = translated.join(" ");
        let claims = extract_claims(&*self.hooks, &set.raw_token_data).await;
        let stored = claims.as_ref().ok().cloned().flatten();
        set.upstream_claims = Some(stored.unwrap_or_default());
        let alive = self.store_refreshed(set, ttl).await?;
        Ok(alive.then_some((translated, claims)))
    }

    /// Refreshes the grant's upstream tokens and rotates the client's: it
    /// issues a new access token and refresh token, and the one presented
    /// stops working.  The refresh token is used up only once the upstream
    /// refresh has succeeded, so a failure leaves it for a retry; of several
    /// requests that present it, only one rotates it.
    pub(super) async fn exchange_refresh_token(
        &self,
        client: &ClientInfo,
        token: RefreshToken,
        scopes: Vec<String>,
    ) -> Result<TokenResponse, ProviderError> {
        let issuer = routed(self.jwt())?;
        // The token's record was found by its hash, so it is one the proxy
        // issued, and its mapping lives as long as the record.
        let claims = issuer.verify(&token.token, REFRESH);
        let claims = claims.ok_or_else(|| invalid_grant("Invalid refresh token"))?;
        let refresh_jti = claims
            .get("jti")
            .and_then(Value::as_str)
            .unwrap_or_default();
        let mapping = self.records.jtis.get(refresh_jti).await.map_err(failed)?;
        let mapping = mapping.ok_or_else(|| invalid_grant("Refresh token mapping not found"))?;
        // The grant's lock keeps this process's refreshes of a grant, the
        // client's and the transparent ones, from presenting one upstream
        // refresh token twice: a provider that rotates refresh tokens
        // refuses the second, and one with reuse detection ends the grant.
        // Python locks only the transparent refresh.
        let _guard = self.locks.lock(&mapping.upstream_token_id).await;
        // Another request may have rotated this refresh token while this
        // one waited.
        let key = sha256_hex(&token.token);
        if self
            .records
            .refresh_tokens
            .get(&key)
            .await
            .map_err(failed)?
            .is_none()
        {
            return Err(invalid_grant("Refresh token already used"));
        }
        let upstream = &self.records.upstream_tokens;
        let Some(mut set) = upstream
            .get(&mapping.upstream_token_id)
            .await
            .map_err(failed)?
        else {
            return Err(invalid_grant("Upstream token not found"));
        };
        let Some(upstream_refresh) = set.refresh_token.clone().filter(|t| !t.is_empty()) else {
            return Err(invalid_grant("Refresh not supported for this token"));
        };
        let prepare = || self.hooks.prepare_scopes_for_upstream_refresh(&scopes);
        let prepared = guard("prepare_scopes_for_upstream_refresh", prepare).map_err(failed)?;
        let response = match self.refresh_upstream(&upstream_refresh, &prepared).await {
            Ok(response) => response,
            Err(UpstreamError::OAuth { error }) if error == "invalid_grant" => {
                return Err(invalid_grant("Upstream refresh token was rejected"));
            }
            Err(error) => return Err(failed(error)),
        };
        if int_field(&response, "expires_in").is_some_and(|n| n <= 0) {
            return Err(invalid_grant(
                "Upstream access token has a non-positive expires_in",
            ));
        }
        let (granted, lifetimes) = self.apply_refresh(&mut set, response, scopes);
        let hooked = self.store_then_hook(&mut set, granted, lifetimes.store_ttl());
        let Some((refreshed, claims)) = hooked.await? else {
            return Err(invalid_grant("Grant was revoked"));
        };
        let claims = claims.map_err(failed)?;
        if !self
            .records
            .refresh_tokens
            .delete(&key)
            .await
            .map_err(failed)?
        {
            return Err(invalid_grant("Refresh token already used"));
        }
        let tokens = self
            .issue_tokens(
                &issuer,
                client,
                &refreshed,
                &set.upstream_token_id,
                lifetimes,
                claims.as_ref(),
                true,
            )
            .await?;
        self.records
            .jtis
            .delete(refresh_jti)
            .await
            .map_err(failed)?;
        let rotated = RotatedRefreshToken {
            client_id: client.client_id.clone(),
            upstream_token_id: set.upstream_token_id.clone(),
            rotated_at: self.py_now(),
        };
        let ttl = seconds_ttl(lifetimes.refresh);
        self.records
            .rotated
            .put(&key, &rotated, ttl)
            .await
            .map_err(failed)?;
        self.renew_registration(&client.client_id).await?;
        Ok(tokens)
    }

    /// Refreshes at the upstream token endpoint, sending `scopes`, which the
    /// hook prepared.
    pub(super) async fn refresh_upstream(
        &self,
        refresh_token: &str,
        scopes: &[String],
    ) -> Result<JsonObject, UpstreamError> {
        let mut params = Vec::new();
        if !scopes.is_empty() {
            params.push(("scope".to_owned(), scopes.join(" ")));
        }
        for (name, value) in &self.settings.extra_token_params {
            super::set_param(&mut params, name.clone(), value.clone());
        }
        self.upstream
            .refresh_token(&self.settings.token_endpoint, refresh_token, params)
            .await
    }

    /// Puts an upstream refresh response into `set`, as Python `FastMCP`
    /// does, and returns the scopes granted, before the hook translates
    /// them, and the grant's new lifetimes.
    /// A rotated upstream refresh token replaces the old one; its lifetime
    /// is `refresh_expires_in`, or the one it had, or the fallback.
    pub(super) fn apply_refresh(
        &self,
        set: &mut UpstreamTokenSet,
        response: JsonObject,
        scopes: Vec<String>,
    ) -> (Vec<String>, Lifetimes) {
        let settings = &self.settings;
        let now = self.now();
        let fallback_refresh = secs(settings.fallback_refresh_token_expiry);
        let upstream_access = lifetime_field(&response, "expires_in")
            .or(settings.fallback_access_token_expiry)
            .unwrap_or(ACCESS_TOKEN_EXPIRY);
        let access = settings.access_token_expiry.unwrap_or(upstream_access);
        text(&response, "access_token")
            .unwrap_or_default()
            .clone_into(&mut set.access_token);
        set.expires_at = py_after(now, upstream_access);
        let refreshed = response
            .get("scope")
            .and_then(parse_scopes)
            .unwrap_or(scopes);
        set.scope = refreshed.join(" ");
        let mut refresh = None;
        if let Some(rotated) = text(&response, "refresh_token").filter(|t| !t.is_empty()) {
            set.refresh_token = Some(rotated.to_owned());
            let given = lifetime_field(&response, "refresh_expires_in").filter(|n| *n != 0);
            if given.is_some() || set.refresh_token_expires_at.is_none() {
                let n = given.unwrap_or(fallback_refresh);
                set.refresh_token_expires_at = Some(py_after(now, n));
                refresh = Some(n);
            }
        }
        set.raw_token_data.extend(response);
        let refresh = refresh.unwrap_or_else(|| {
            set.refresh_token_expires_at
                .map_or(fallback_refresh, |at| seconds_until(at, now))
        });
        let lifetimes = Lifetimes {
            upstream_access,
            access,
            refresh,
        };
        (refreshed, lifetimes)
    }
}

/// A string member of a token response.
fn text<'a>(object: &'a JsonObject, name: &str) -> Option<&'a str> {
    object.get(name).and_then(Value::as_str)
}

/// The token type of an upstream response that names none.
const BEARER: &str = "Bearer";

/// The proxy's token issuer, which exists once its routes are built.
pub(super) fn routed(issuer: Option<JwtIssuer>) -> Result<JwtIssuer, ProviderError> {
    issuer.ok_or_else(|| ProviderError::failed(NO_ROUTES))
}

/// The failure of a token operation before the routes are built, when the
/// proxy does not yet know which resource its tokens are for.
const NO_ROUTES: &str = "the proxy's routes have not been built, so it has no token issuer";

#[cfg(test)]
mod tests {
    use super::routed;

    #[test]
    fn a_proxy_whose_routes_are_not_built_issues_no_tokens() {
        assert!(routed(None).is_err());
    }
}
