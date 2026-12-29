//! The API calls that verify an opaque access token.

use super::Vendor;
use fastmcp::{
    AccessToken,
    auth::{AuthProvider, VerifyError},
    protocol::JsonObject,
};
use fastmcp_auth::TokenCache;
use reqwest::{
    Client, RequestBuilder, StatusCode,
    header::{ACCEPT, HeaderMap, USER_AGENT},
};
use serde_json::Value;

pub(super) struct Verifier {
    pub(super) vendor: Vendor,
    pub(super) client: Client,
    pub(super) primary: String,
    pub(super) secondary: String,
    pub(super) required: Vec<String>,
    pub(super) token_cache: Option<TokenCache>,
    pub(super) audiences: Vec<String>,
    pub(super) client_id: String,
    pub(super) secret: Option<String>,
}

impl AuthProvider for Verifier {
    async fn verify_token(&self, token: &str) -> Result<AccessToken, VerifyError> {
        if let Some(cached) = self.token_cache.as_ref().and_then(|cache| cache.get(token)) {
            return Ok(cached);
        }
        let verified = match self.vendor {
            Vendor::GitHub => self.github(token).await?,
            Vendor::Google => self.google(token).await?,
            Vendor::Discord => self.discord(token).await?,
            Vendor::HuggingFace => self.hugging_face(token).await?,
            Vendor::Clerk => self.clerk(token).await?,
            Vendor::WorkOs => self.workos(token).await?,
        };
        self.check(&verified.scopes)?;
        // A temporary failure at GitHub's scope endpoint can produce a
        // usable identity without a complete scope list. Retry next time.
        if let Some(cache) = &self.token_cache
            && (self.vendor != Vendor::GitHub || !verified.scopes.is_empty())
        {
            cache.remember(&verified);
        }
        Ok(verified)
    }
    fn required_scopes(&self) -> Vec<String> {
        self.required.clone()
    }
    fn source_descriptor(&self) -> JsonObject {
        JsonObject::from_iter([
            ("provider".into(), format!("{:?}", self.vendor).into()),
            ("endpoint".into(), self.primary.clone().into()),
        ])
    }
}

impl Verifier {
    pub(super) fn check(&self, scopes: &[String]) -> Result<(), VerifyError> {
        if self.required.iter().any(|s| !scopes.contains(s)) {
            return Err(VerifyError::invalid("Missing required OAuth scope"));
        }
        Ok(())
    }

    pub(super) fn get(&self, url: &str, token: &str) -> RequestBuilder {
        let request = self.client.get(url).bearer_auth(token);
        if self.vendor == Vendor::GitHub {
            request.header(ACCEPT, "application/vnd.github.v3+json")
        } else {
            request
        }
    }

    pub(super) async fn request(&self, req: RequestBuilder) -> Result<Reply, VerifyError> {
        let agent = match self.vendor {
            Vendor::GitHub => "FastMCP-GitHub-OAuth",
            Vendor::Google => "FastMCP-Google-OAuth",
            Vendor::Clerk => "FastMCP-Clerk-OAuth",
            Vendor::Discord => "FastMCP-Discord-OAuth",
            Vendor::WorkOs => "FastMCP-WorkOS-OAuth",
            Vendor::HuggingFace => "FastMCP-HuggingFace-OAuth",
        };
        let mut response = req
            .header(USER_AGENT, agent)
            .send()
            .await
            .map_err(transport)?;
        let mut body = Vec::new();
        while let Some(chunk) = response.chunk().await.map_err(transport)? {
            if body.len() + chunk.len() > 1 << 20 {
                return Err(VerifyError::unavailable("Oversized upstream response"));
            }
            body.extend_from_slice(&chunk);
        }
        Ok(Reply {
            status: response.status(),
            headers: response.headers().clone(),
            body,
        })
    }

    pub(super) async fn object(&self, req: RequestBuilder) -> Result<Value, VerifyError> {
        let response = self.request(req).await?;
        response.check(self.vendor)?;
        response.json()
    }

    pub(super) async fn optional_user(&self, token: &str) -> Value {
        self.object(self.get(&self.secondary, token))
            .await
            .ok()
            .filter(|v| v.as_object().is_some_and(|m| !m.is_empty()))
            .unwrap_or_default()
    }
}

fn transport(_: reqwest::Error) -> VerifyError {
    VerifyError::unavailable("Could not reach the upstream provider")
}

pub(super) struct Reply {
    pub(super) status: StatusCode,
    pub(super) headers: HeaderMap,
    pub(super) body: Vec<u8>,
}

impl Reply {
    pub(super) fn check(&self, vendor: Vendor) -> Result<(), VerifyError> {
        if self.status.is_server_error()
            || self.status == StatusCode::TOO_MANY_REQUESTS
            || (vendor == Vendor::GitHub && self.github_rate_limit())
        {
            return Err(VerifyError::unavailable("Upstream provider unavailable"));
        }
        if self.status != StatusCode::OK {
            return Err(VerifyError::invalid("Upstream provider refused the token"));
        }
        Ok(())
    }

    fn json(&self) -> Result<Value, VerifyError> {
        serde_json::from_slice::<JsonObject>(&self.body)
            .map(Value::Object)
            .map_err(|_| VerifyError::unavailable("Expected a JSON object from the provider"))
    }
}
