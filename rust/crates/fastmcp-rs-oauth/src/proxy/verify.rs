//! Verifying the proxy's tokens on MCP requests: Python `FastMCP`'s
//! `load_access_token`, which swaps a token the proxy issued for its
//! grant's upstream access token, refreshes that when it has expired, and
//! verifies it with the upstream verifier.

use fastmcp::{
    AccessToken,
    auth::{AuthProvider as _, VerifyError},
};
use serde_json::Value;

use super::{
    Core, failed, hooks::guard, identity_assertion::ID_JAG_GRANT, records::UpstreamTokenSet,
};
use crate::{ProviderError, TokenError, TokenErrorCode, tokens::ACCESS};

/// Python's warning for a grant without the ID token the proxy verifies.
const NO_ID_TOKEN: &str =
    "verify_id_token is enabled but no id_token found in upstream token response";

/// What verifying a grant's upstream token found.
type Verified = Result<Option<AccessToken>, ProviderError>;

impl Core {
    /// The upstream token a token the proxy issued stands for, verified,
    /// with the proxy's upstream claims; `None` for a token that is not
    /// valid, and an error when the proxy cannot tell, such as when the
    /// store or the verifier fails.
    ///
    /// An upstream access token that has expired, or will within the
    /// threshold, is refreshed first, under the grant's lock, so that
    /// concurrent requests in this process refresh it once.  A refresh that
    /// fails because another replica rotated the upstream refresh token
    /// first reads the grant again.
    pub(super) async fn load_access_token(&self, token: &str) -> Verified {
        let Some(issuer) = self.jwt() else {
            return Ok(None);
        };
        let Some(claims) = issuer.verify(token, ACCESS) else {
            return Ok(None);
        };
        if claims.get("fastmcp_grant").and_then(Value::as_str) == Some(ID_JAG_GRANT) {
            return self.identity_token(token, claims, &issuer.audience).await;
        }
        let jti = claims
            .get("jti")
            .and_then(Value::as_str)
            .unwrap_or_default();
        let Some(mut set) = self.grant_of(jti).await? else {
            return Ok(None);
        };
        let mut verified = self.verify_upstream(&set).await?;
        if self.needs_refresh(&set)
            && (verified.is_none() || !self.settings.token_expiry_threshold.is_zero())
        {
            (set, verified) = self.refresh_for_request(set).await?;
        }
        let Some(mut verified) = verified else {
            return Ok(None);
        };
        // A hook that panics takes the alternate path, which checks the
        // upstream scopes again rather than skipping a check.
        let alternate = guard("uses_alternate_verification", || {
            self.hooks.uses_alternate_verification()
        });
        if self.settings.verify_id_token || alternate.unwrap_or(true) {
            match self.with_upstream_access_token(verified, &set) {
                Some(token) => verified = token,
                None => return Ok(None),
            }
        }
        // Claims from the latest refresh are newer than the ones the token
        // carries from when it was issued.
        let upstream_claims = set
            .upstream_claims
            .map(Value::Object)
            .or_else(|| claims.get("upstream_claims").cloned())
            .filter(|c| c.as_object().is_some_and(|c| !c.is_empty()));
        if let Some(upstream_claims) = upstream_claims {
            verified
                .claims
                .insert("upstream_claims".into(), upstream_claims);
        }
        Ok(Some(verified))
    }

    /// The live grant a `jti` names.
    pub(super) async fn grant_of(
        &self,
        jti: &str,
    ) -> Result<Option<UpstreamTokenSet>, ProviderError> {
        let records = &self.records;
        let Some(mapping) = records.jtis.get(jti).await.map_err(failed)? else {
            return Ok(None);
        };
        let id = &mapping.upstream_token_id;
        let Some(set) = records.upstream_tokens.get(id).await.map_err(failed)? else {
            return Ok(None);
        };
        // A refresh that raced the grant's end can leave its tokens behind,
        // so the marker decides.
        let ended = records.ended.get(id).await.map_err(failed)?;
        Ok(ended.is_none().then_some(set))
    }

    /// The grant's upstream token, verified, or `None` when it is not valid
    /// or there is none to verify.
    async fn verify_upstream(&self, set: &UpstreamTokenSet) -> Verified {
        let Some(token) = self.verification_token(set).filter(|t| !t.is_empty()) else {
            return Ok(None);
        };
        match self.verifier.verify_token(&token).await {
            Ok(verified) => Ok(Some(verified)),
            Err(VerifyError::Invalid(_)) => Ok(None),
            Err(error) => Err(failed(error)),
        }
    }

    /// The upstream token the verifier checks: the ID token for a proxy that
    /// verifies ID tokens, and otherwise the one the hooks name.  A grant
    /// without an ID token is refused, and the warning says why.
    fn verification_token(&self, set: &UpstreamTokenSet) -> Option<String> {
        if !self.settings.verify_id_token {
            // A hook that panics names no token, so the grant is refused.
            let token = guard("verification_token", || self.hooks.verification_token(set));
            return token.unwrap_or_default();
        }
        let token = set.raw_token_data.get("id_token").and_then(Value::as_str);
        if token.is_none_or(str::is_empty) {
            tracing::warn!("{NO_ID_TOKEN}");
        }
        token.map(str::to_owned)
    }

    /// Whether the grant can refresh and its upstream access token expires
    /// within the threshold.
    fn needs_refresh(&self, set: &UpstreamTokenSet) -> bool {
        set.refresh_token.as_deref().is_some_and(|t| !t.is_empty()) && self.expires_soon(set)
    }

    fn expires_soon(&self, set: &UpstreamTokenSet) -> bool {
        let threshold = self.now() + self.settings.token_expiry_threshold;
        set.expires_at <= super::py_time(threshold)
    }

    /// Refreshes the grant's upstream tokens for a request, under the
    /// grant's lock, unless another request did while this one waited, and
    /// verifies the result.  When the refresh fails the grant is read
    /// again, since another replica may have refreshed it, and the grant as
    /// read then decides: one that is gone was revoked or ended, even if its
    /// old token still verifies, and one that cannot be read is refused
    /// too, with 401 rather than 500.
    async fn refresh_for_request(
        &self,
        set: UpstreamTokenSet,
    ) -> Result<(UpstreamTokenSet, Option<AccessToken>), ProviderError> {
        let _guard = self.locks.lock(&set.upstream_token_id).await;
        let failure = match self.refresh_locked(&set).await {
            Ok(refreshed) => return Ok(refreshed),
            Err(Refresh::Verify(error)) => return Err(error),
            Err(Refresh::Failed(failure)) => failure,
        };
        tracing::debug!(error = %failure, "Transparent upstream refresh failed");
        let reloaded = self
            .records
            .upstream_tokens
            .get(&set.upstream_token_id)
            .await;
        let Ok(Some(reloaded)) = reloaded else {
            return Ok((set, None));
        };
        match self.verify_upstream(&reloaded).await? {
            Some(verified) => Ok((reloaded, Some(verified))),
            None => Ok((set, None)),
        }
    }

    /// Reads the grant again, since another request may have refreshed it
    /// while this one waited for the lock, and refreshes it when it still
    /// expires soon.
    async fn refresh_locked(
        &self,
        set: &UpstreamTokenSet,
    ) -> Result<(UpstreamTokenSet, Option<AccessToken>), Refresh> {
        let current = self
            .records
            .upstream_tokens
            .get(&set.upstream_token_id)
            .await;
        let current = match current {
            Ok(current) => current.unwrap_or_else(|| set.clone()),
            Err(error) => return Err(Refresh::Failed(failed(error))),
        };
        let verified_now = self
            .verify_upstream(&current)
            .await
            .map_err(Refresh::Verify)?;
        if !self.expires_soon(&current) {
            return Ok((current, verified_now));
        }
        let refreshed = self
            .transparent_refresh(current)
            .await
            .map_err(Refresh::Failed)?;
        let verified = self
            .verify_upstream(&refreshed)
            .await
            .map_err(Refresh::Verify)?;
        Ok((refreshed, verified))
    }

    /// Refreshes the grant's upstream tokens and stores them, without
    /// rotating the client's tokens: Python `FastMCP`'s
    /// `_try_transparent_refresh`.  Claims that cannot be extracted are
    /// dropped, so the refreshed tokens are still kept.
    async fn transparent_refresh(
        &self,
        mut set: UpstreamTokenSet,
    ) -> Result<UpstreamTokenSet, ProviderError> {
        let scopes: Vec<String> = set.scope.split_whitespace().map(str::to_owned).collect();
        let refresh_token = set.refresh_token.clone().unwrap_or_default();
        let prepare = || self.hooks.prepare_scopes_for_upstream_refresh(&scopes);
        let prepared = guard("prepare_scopes_for_upstream_refresh", prepare).map_err(failed)?;
        let response = self
            .refresh_upstream(&refresh_token, &prepared)
            .await
            .map_err(failed)?;
        // A lifetime that is not positive would leave the upstream token
        // expired and never refreshed again.
        if crate::upstream::int_field(&response, "expires_in").is_some_and(|n| n <= 0) {
            let description = "Upstream access token has a non-positive expires_in";
            return Err(TokenError::new(TokenErrorCode::InvalidGrant, description).into());
        }
        let (granted, lifetimes) = self.apply_refresh(&mut set, response, scopes);
        let hooked = self.store_then_hook(&mut set, granted, lifetimes.store_ttl());
        let Some((_, claims)) = hooked.await? else {
            return Err(TokenError::new(TokenErrorCode::InvalidGrant, "Grant was revoked").into());
        };
        // A request still verifies when the claims could not be extracted.
        if let Err(error) = claims {
            tracing::debug!(%error, "Upstream claim extraction failed after refresh");
        }
        Ok(set)
    }

    /// The verified token with the upstream access token's value, scopes,
    /// and expiry, for a verifier that checked another token, such as the
    /// ID token.  `None` when the upstream scopes lack one of the proxy's
    /// required scopes and the verifier, which has no required scopes of
    /// its own, could not check them.
    fn with_upstream_access_token(
        &self,
        mut verified: AccessToken,
        set: &UpstreamTokenSet,
    ) -> Option<AccessToken> {
        verified.token.clone_from(&set.access_token);
        let scopes: Vec<String> = set.scope.split_whitespace().map(str::to_owned).collect();
        if !scopes.is_empty() {
            verified.scopes = scopes;
        }
        verified.expires_at = Some(crate::upstream::saturate(set.expires_at));
        let unchecked = self.verifier.required_scopes().is_empty();
        let missing = self
            .required_scopes
            .iter()
            .any(|s| !verified.scopes.contains(s));
        (!(unchecked && missing)).then_some(verified)
    }
}

/// Why a transparent refresh did not give a verified token.
enum Refresh {
    /// The verifier could not tell whether a token is valid, which ends the
    /// request rather than counting as a failed refresh.
    Verify(ProviderError),
    /// The refresh failed.
    Failed(ProviderError),
}
