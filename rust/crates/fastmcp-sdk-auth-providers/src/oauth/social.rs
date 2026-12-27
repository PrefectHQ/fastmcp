//! Google and Discord name the OAuth application in the token response.
use super::{
    api::Verifier,
    identity::{claims, id, identity, seconds, text},
};
use fastmcp::{AccessToken, auth::VerifyError};
use serde_json::{Value, json};
use time::{OffsetDateTime, format_description::well_known::Rfc3339};

impl Verifier {
    pub(super) async fn google(&self, token: &str) -> Result<AccessToken, VerifyError> {
        let now = OffsetDateTime::now_utc().unix_timestamp();
        let info = self.object(self.get(&self.primary, token)).await?;
        let Some(audience) = text(&info["aud"]) else {
            return Err(VerifyError::invalid("Google token has no audience"));
        };
        if !self.audiences.is_empty() && !self.audiences.iter().any(|id| id == audience) {
            return Err(VerifyError::invalid("Google client mismatch"));
        }
        let Some(subject) = text(&info["sub"]) else {
            return Err(VerifyError::invalid("Google token has no subject"));
        };
        let scopes = info["scope"]
            .as_str()
            .unwrap_or_default()
            .split_whitespace()
            .map(str::to_owned)
            .collect::<Vec<_>>();
        self.check(&scopes)?;
        let user = self.optional_user(token).await;
        let mut fields = claims(
            &user,
            &["name", "picture", "given_name", "family_name", "locale"],
        );
        fields.insert("aud".into(), audience.into());
        fields.insert("email".into(), fallback(&info["email"], &user["email"]));
        fields.insert(
            "email_verified".into(),
            fallback(&info["email_verified"], &user["verified_email"]),
        );
        fields.insert("google_user_data".into(), user);
        let mut verified = identity(token, subject.to_owned(), scopes, fields);
        verified.expires_at = seconds(&info["expires_in"]).and_then(|secs| now.checked_add(secs));
        Ok(verified)
    }

    pub(super) async fn discord(&self, token: &str) -> Result<AccessToken, VerifyError> {
        let mut info = self.object(self.get(&self.primary, token)).await?;
        if id(&info["application"]["id"]).as_deref() != Some(self.client_id.as_str()) {
            return Err(VerifyError::invalid("Discord application mismatch"));
        }
        let expires = discord_expiry(&info["expires"])?;
        let scopes = match info.get_mut("scopes") {
            None | Some(Value::Null) => Vec::new(),
            Some(value) => serde_json::from_value(value.clone())
                .map_err(|_| VerifyError::unavailable("Invalid Discord scope list"))?,
        };
        let user = match &info["user"] {
            Value::Null => json!({}),
            Value::Object(_) => info["user"].clone(),
            _ => return Err(VerifyError::unavailable("Invalid Discord user")),
        };
        let mut verified = AccessToken::new(token, &self.client_id, scopes);
        verified.subject = id(&user["id"]);
        verified.expires_at = expires;
        verified.claims = claims(
            &user,
            &[
                "username",
                "discriminator",
                "avatar",
                "email",
                "verified",
                "locale",
            ],
        );
        verified.claims.insert("sub".into(), user["id"].clone());
        verified.claims.insert("discord_user".into(), user);
        verified.claims.insert("discord_token_info".into(), info);
        Ok(verified)
    }
}

fn fallback(primary: &Value, alternate: &Value) -> Value {
    if primary.is_null() || primary == false || primary == "" {
        alternate.clone()
    } else {
        primary.clone()
    }
}

fn discord_expiry(value: &Value) -> Result<Option<i64>, VerifyError> {
    if value.is_null() || value == "" {
        return Ok(None);
    }
    let parsed = OffsetDateTime::parse(value.as_str().unwrap_or_default(), &Rfc3339)
        .map_err(|_| VerifyError::invalid("Invalid Discord expiry"))?
        .unix_timestamp();
    if parsed <= OffsetDateTime::now_utc().unix_timestamp() {
        return Err(VerifyError::invalid("Expired Discord token"));
    }
    Ok(Some(parsed))
}
