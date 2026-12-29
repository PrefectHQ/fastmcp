//! GitHub publishes the scope list in a response header on a second request.

use super::{
    Vendor,
    api::{Reply, Verifier},
    identity::{claims, id, identity},
};
use fastmcp::{AccessToken, auth::VerifyError};
use reqwest::StatusCode;
use serde_json::Value;

impl Reply {
    pub(super) fn github_rate_limit(&self) -> bool {
        self.status == StatusCode::FORBIDDEN
            && (self
                .headers
                .get("x-ratelimit-remaining")
                .is_some_and(|h| h == "0")
                || self.headers.contains_key("retry-after")
                || serde_json::from_slice::<Value>(&self.body).is_ok_and(|v| {
                    v["message"].as_str().is_some_and(|msg| {
                        msg.to_ascii_lowercase().contains("secondary rate limit")
                    })
                }))
    }
}

impl Verifier {
    pub(super) async fn github(&self, token: &str) -> Result<AccessToken, VerifyError> {
        let user = self.object(self.get(&self.primary, token)).await?;
        let Some(sub) = id(&user["id"]) else {
            return Err(VerifyError::unavailable("GitHub omitted the user ID"));
        };
        let scopes = self.github_scopes(token).await?;
        let mut fields = claims(&user, &["login", "name", "email", "avatar_url"]);
        fields.insert("github_user_data".into(), user);
        Ok(identity(token, sub, scopes, fields))
    }

    async fn github_scopes(&self, token: &str) -> Result<Vec<String>, VerifyError> {
        let result = self.request(self.get(&self.secondary, token)).await;
        if result
            .as_ref()
            .map_or(true, |response| response.status.is_server_error())
        {
            return if self.required.is_empty() {
                Ok(Vec::new())
            } else {
                Err(VerifyError::unavailable("GitHub scopes unavailable"))
            };
        }
        let response = result?;
        response.check(Vendor::GitHub)?;
        let scopes = response
            .headers
            .get("x-oauth-scopes")
            .and_then(|value| value.to_str().ok())
            .filter(|s| !s.trim().is_empty())
            .unwrap_or("user");
        Ok(scopes
            .split(',')
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(str::to_owned)
            .collect())
    }
}
