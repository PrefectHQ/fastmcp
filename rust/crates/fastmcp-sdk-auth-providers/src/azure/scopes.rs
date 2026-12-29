//! Entra accepts other resources at consent but only one at exchange.
use base64::{Engine as _, engine::general_purpose::URL_SAFE_NO_PAD};
use fastmcp_oauth::{AuthorizeUrlBuilder, HookError, JsonObject, ProxyHooks, ProxyTransaction};

#[derive(Clone, Debug)]
pub(super) struct Scopes {
    pub(super) identifier: String,
    pub(super) required: Vec<String>,
    pub(super) extra: Vec<String>,
}

pub(super) fn oidc(scope: &str) -> bool {
    matches!(scope, "openid" | "profile" | "email" | "offline_access")
}

impl Scopes {
    pub(super) fn prefix(&self, requested: &[String]) -> Vec<String> {
        requested
            .iter()
            .map(|s| {
                if oidc(s) || s.contains('/') {
                    s.clone()
                } else {
                    format!("{}/{s}", self.identifier)
                }
            })
            .collect()
    }

    fn requested<'a>(&'a self, requested: &'a [String]) -> &'a [String] {
        if requested.is_empty() {
            &self.required
        } else {
            requested
        }
    }

    fn token_scopes(&self, requested: &[String]) -> Vec<String> {
        let mut api = self.prefix(requested);
        api.extend(self.extra.iter().filter(|s| oidc(s)).cloned());
        let mut seen = std::collections::HashSet::new();
        api.retain(|s| seen.insert(s.clone()));
        api
    }
}

impl ProxyHooks for Scopes {
    fn build_upstream_authorize_url(
        &self,
        transaction: &ProxyTransaction,
        builder: &AuthorizeUrlBuilder<'_>,
    ) -> String {
        let mut upstream = transaction.clone();
        upstream.scopes = self.prefix(self.requested(&transaction.scopes));
        upstream.scopes.extend(self.extra.clone());
        upstream.resource = None;
        builder.build(&upstream)
    }

    fn prepare_scopes_for_token_exchange(&self, scopes: &[String]) -> Vec<String> {
        self.token_scopes(self.requested(scopes))
    }

    fn prepare_scopes_for_upstream_refresh(&self, scopes: &[String]) -> Vec<String> {
        let mut requested = self.requested(scopes).to_vec();
        requested.retain(|s| !self.extra.contains(s));
        self.token_scopes(&requested)
    }

    fn translate_scopes_from_idp(&self, scopes: Vec<String>) -> Vec<String> {
        let prefix = format!("{}/", self.identifier);
        scopes
            .into_iter()
            .map(|s| s.strip_prefix(&prefix).unwrap_or(&s).to_owned())
            .collect()
    }

    fn extract_upstream_claims(
        &self,
        tokens: &JsonObject,
    ) -> impl Future<Output = Result<Option<JsonObject>, HookError>> + Send {
        std::future::ready(Ok(tokens
            .get("access_token")
            .and_then(|token| token.as_str())
            .and_then(claims)))
    }
}

// Only copy identity fields from the upstream response. The proxy's
// verifier still checks the signed access token on every request.
fn claims(token: &str) -> Option<JsonObject> {
    let mut parts = token.split('.');
    let payload = parts.nth(1)?;
    parts.next()?;
    if parts.next().is_some() {
        return None;
    }
    let bytes = URL_SAFE_NO_PAD.decode(payload.trim_end_matches('=')).ok()?;
    let mut object: JsonObject = serde_json::from_slice(&bytes).ok()?;
    object.retain(|key, _| {
        matches!(
            key.as_str(),
            "sub"
                | "oid"
                | "tid"
                | "azp"
                | "name"
                | "given_name"
                | "family_name"
                | "preferred_username"
                | "upn"
                | "email"
                | "roles"
                | "groups"
        )
    });
    (!object.is_empty()).then_some(object)
}
#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn scopes() -> Scopes {
        Scopes {
            identifier: "api://app".into(),
            required: vec!["read".into()],
            extra: ["User.Read", "profile", "offline_access"]
                .map(String::from)
                .to_vec(),
        }
    }

    #[test]
    fn exchanges_only_request_one_resource() {
        let hooks = scopes();
        let expected = ["api://app/read", "profile", "offline_access"];
        assert_eq!(hooks.prepare_scopes_for_token_exchange(&[]), expected);
        assert_eq!(
            hooks.prepare_scopes_for_token_exchange(&["read".into(), "profile".into()]),
            expected
        );
        assert_eq!(
            hooks.prepare_scopes_for_upstream_refresh(&["User.Read".into(), "read".into()]),
            expected
        );
        assert_eq!(
            hooks.translate_scopes_from_idp(vec!["api://app/read".into(), "other".into()]),
            ["read", "other"]
        );
    }

    #[tokio::test]
    async fn only_identity_claims_are_copied() {
        let payload = URL_SAFE_NO_PAD
            .encode(br#"{"oid":"id","tid":"tenant","roles":["user"],"other":false}"#);
        let tokens =
            JsonObject::from_iter([("access_token".into(), json!(format!("hdr.{payload}.sig")))]);
        let claims = scopes().extract_upstream_claims(&tokens).await.unwrap();
        assert_eq!(
            json!(claims),
            json!({"oid":"id","tid":"tenant","roles":["user"]})
        );
    }

    #[test]
    fn opaque_or_unreadable_tokens_have_no_identity_claims() {
        assert_eq!(claims("opaque"), None);
        assert_eq!(claims("a.b.c.d"), None);
        assert_eq!(claims("a.!.c"), None);
        assert_eq!(claims("a.e30.c"), None);
    }
}
