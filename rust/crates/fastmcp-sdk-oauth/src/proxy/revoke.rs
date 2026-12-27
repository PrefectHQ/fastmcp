//! Revocation at an [`OAuthProxy`](super::OAuthProxy): its own tokens are
//! retired, their grants ended, and the upstream provider asked to revoke
//! its tokens.  Python `FastMCP`'s `RevocationProvider` and `revoke_token`.

use fastmcp::AccessToken;
use serde_json::{Map, Value};

use super::{Core, failed, identity_assertion::ID_JAG_GRANT};
use crate::{
    ClientInfo, ProviderError, RefreshToken,
    provider::sha256_hex,
    tokens::{ACCESS, REFRESH},
    upstream::parse_scopes,
};

impl Core {
    /// The claims of a token the proxy issued for `token_use`, when it
    /// names a client.
    fn own_token_claims(&self, token: &str, token_use: &str) -> Option<Map<String, Value>> {
        let claims = self.jwt()?.verify(token, token_use)?;
        let named = claims
            .get("client_id")
            .and_then(Value::as_str)
            .is_some_and(|id| !id.is_empty());
        named.then_some(claims)
    }

    /// An access token the proxy issued, owned by the client it was issued
    /// to, which the upstream verifier's answer does not name.
    pub(super) fn signed_access_token(&self, token: &str) -> Option<AccessToken> {
        let claims = self.own_token_claims(token, ACCESS)?;
        let client_id = claims
            .get("client_id")
            .and_then(Value::as_str)
            .unwrap_or_default();
        let mut access = AccessToken::new(token, client_id, Vec::<String>::new());
        access.claims = claims;
        Some(access)
    }

    /// A refresh token the proxy signed for `client`, whatever a concurrent
    /// rotation or an interrupted revocation has done to its records, so
    /// its grant still ends.
    pub(super) fn signed_refresh_token(
        &self,
        client: &ClientInfo,
        token: &str,
    ) -> Option<RefreshToken> {
        let claims = self.own_token_claims(token, REFRESH)?;
        if claims.get("client_id").and_then(Value::as_str) != Some(client.client_id.as_str()) {
            return None;
        }
        let scopes = claims
            .get("scope")
            .and_then(parse_scopes)
            .unwrap_or_default();
        let mut loaded = RefreshToken::new(token, client.client_id.clone(), scopes);
        loaded.expires_at = claims.get("exp").and_then(Value::as_i64);
        Some(loaded)
    }

    /// Revokes the upstream access token, when it still verifies, and
    /// retires the proxy's token.  A grant's tokens all point at one
    /// upstream record, which a refresh rewrites, so revoking only upstream
    /// would let this token verify again against the next upstream token.
    pub(super) async fn revoke_access_token(
        &self,
        token: &AccessToken,
    ) -> Result<(), ProviderError> {
        if token.claims.get("fastmcp_grant").and_then(Value::as_str) == Some(ID_JAG_GRANT) {
            return self.revoke_identity_token(&token.claims).await;
        }
        // When the upstream verifier cannot tell, the token is retired all
        // the same.
        let upstream = self.load_access_token(&token.token).await.ok().flatten();
        let jti = token
            .claims
            .get("jti")
            .and_then(Value::as_str)
            .unwrap_or_default();
        self.records.jtis.delete(jti).await.map_err(failed)?;
        if let Some(upstream) = upstream {
            self.revoke_upstream(&upstream.token).await;
        }
        Ok(())
    }

    /// Ends the refresh token's grant, so the access tokens issued with it
    /// stop working too (RFC 7009 section 2.1), after asking the upstream
    /// provider to revoke its refresh token.  The grant is ended before the
    /// token's record is deleted, so a revocation interrupted by a store
    /// failure can be finished by a retry.
    pub(super) async fn revoke_refresh_token(
        &self,
        token: &RefreshToken,
    ) -> Result<(), ProviderError> {
        self.revoke_refresh_grant(&token.token).await?;
        let key = sha256_hex(&token.token);
        self.records
            .refresh_tokens
            .delete(&key)
            .await
            .map_err(failed)?;
        Ok(())
    }

    /// Ends the grant a refresh token names in its signed `grant` claim,
    /// or, for a token without one, the grant its `jti` maps to.
    async fn revoke_refresh_grant(&self, token: &str) -> Result<(), ProviderError> {
        // The revocation server loaded the token by its signature.
        let claims = self.own_token_claims(token, REFRESH).unwrap_or_default();
        let jti = claims
            .get("jti")
            .and_then(Value::as_str)
            .unwrap_or_default();
        let named = claims
            .get("grant")
            .and_then(Value::as_str)
            .filter(|g| !g.is_empty());
        let grant_id = match named {
            Some(grant_id) => grant_id.to_owned(),
            None => match self.records.jtis.get(jti).await.map_err(failed)? {
                Some(mapping) => mapping.upstream_token_id,
                None => return Ok(()),
            },
        };
        let set = self
            .records
            .upstream_tokens
            .get(&grant_id)
            .await
            .map_err(failed)?;
        if let Some(refresh) = set.and_then(|set| set.refresh_token) {
            self.revoke_upstream(&refresh).await;
        }
        self.end_grant(&grant_id).await?;
        self.records.jtis.delete(jti).await.map_err(failed)?;
        Ok(())
    }

    /// Asks the upstream provider to revoke a token, when it has a
    /// revocation endpoint.  It is best effort: a failure is logged.
    pub(super) async fn revoke_upstream(&self, token: &str) {
        let Some(url) = &self.settings.revocation_endpoint else {
            return;
        };
        if let Err(error) = self.upstream.revoke(url, token).await {
            tracing::warn!(%error, "Failed to revoke token with upstream server");
        }
    }
}
