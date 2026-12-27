//! Userinfo and introspection for Clerk, `WorkOS` and Hugging Face.

use super::{
    api::Verifier,
    identity::{claims, id, identity, seconds, text},
};
use fastmcp::{AccessToken, auth::VerifyError};
use serde_json::Value;

impl Verifier {
    pub(super) async fn clerk(&self, token: &str) -> Result<AccessToken, VerifyError> {
        let mut request = self
            .client
            .post(&self.primary)
            .header("content-type", "application/x-www-form-urlencoded");
        let body = {
            let mut form = url::form_urlencoded::Serializer::new(String::new());
            form.append_pair("token", token);
            if !self.client_id.is_empty() {
                if let Some(secret) = &self.secret {
                    request = request.basic_auth(&self.client_id, Some(secret));
                } else {
                    form.append_pair("client_id", &self.client_id);
                }
            }
            form.finish()
        };
        let info = self.object(request.body(body)).await?;
        if info["active"] != true {
            return Err(VerifyError::invalid("Inactive Clerk token"));
        }
        let scopes = match &info["scope"] {
            Value::Null => vec![],
            Value::String(scope) => scope.split_whitespace().map(str::to_owned).collect(),
            _ => return Err(VerifyError::invalid("Invalid Clerk scopes")),
        };
        let audience = if info["aud"].is_null() || info["aud"] == "" {
            &info["client_id"]
        } else {
            &info["aud"]
        };
        if (!audience.is_null() && !audience.is_string())
            || (!self.client_id.is_empty() && audience != &self.client_id)
        {
            return Err(VerifyError::invalid("Clerk client mismatch"));
        }
        self.check(&scopes)?;
        let user = self.optional_user(token).await;
        let Some(sub) = id(&info["sub"]).or_else(|| id(&user["sub"])) else {
            return Err(VerifyError::invalid("Clerk token has no subject"));
        };
        let mut fields = claims(
            &user,
            &[
                "email",
                "email_verified",
                "name",
                "picture",
                "given_name",
                "family_name",
                "preferred_username",
                "iss",
            ],
        );
        fields.insert("aud".into(), audience.clone());
        fields.insert("clerk_user_data".into(), user);
        let mut verified = identity(token, sub, scopes, fields);
        if let Some(client) = text(audience) {
            client.clone_into(&mut verified.client_id);
        }
        verified.expires_at = seconds(&info["exp"]);
        Ok(verified)
    }

    pub(super) async fn workos(&self, token: &str) -> Result<AccessToken, VerifyError> {
        let user = self.object(self.get(&self.primary, token)).await?;
        let mut verified = AccessToken::new(
            token,
            id(&user["sub"]).unwrap_or_else(|| "unknown".into()),
            scope_list(&user),
        );
        verified.subject = id(&user["sub"]);
        verified.claims = claims(
            &user,
            &[
                "sub",
                "email",
                "email_verified",
                "name",
                "given_name",
                "family_name",
            ],
        );
        Ok(verified)
    }

    pub(super) async fn hugging_face(&self, token: &str) -> Result<AccessToken, VerifyError> {
        let user = self.object(self.get(&self.primary, token)).await?;
        let Some(subject) = id(&user["sub"]) else {
            return Err(VerifyError::invalid("Hugging Face omitted the subject"));
        };
        let mut scopes = hf_scopes(&user);
        let mut whoami = Value::Null;
        if scopes.is_empty() || self.check(&scopes).is_err() {
            whoami = match self.object(self.get(&self.secondary, token)).await {
                Ok(details) => details,
                Err(VerifyError::Invalid(_)) => Value::Null,
                Err(error) => return Err(error),
            };
            for scope in hf_scopes(&whoami) {
                if !scopes.contains(&scope) {
                    scopes.push(scope);
                }
            }
        }
        if scopes.is_empty() {
            scopes = self.vendor.defaults();
        }
        let mut fields = claims(
            &user,
            &[
                "name",
                "email",
                "email_verified",
                "profile",
                "picture",
                "organizations",
            ],
        );
        let name = ["preferred_username", "nickname", "name"]
            .into_iter()
            .find_map(|name| text(&user[name]));
        fields.insert("preferred_username".into(), name.into());
        fields.insert("huggingface_userinfo".into(), user);
        fields.insert("huggingface_whoami".into(), whoami);
        Ok(identity(token, subject, scopes, fields))
    }
}

fn scope_list(user: &Value) -> Vec<String> {
    let mut scopes = parse_scopes(&user["scope"], false);
    if scopes.is_empty() {
        scopes = parse_scopes(&user["scopes"], false);
    }
    scopes
}

fn hf_scopes(user: &Value) -> Vec<String> {
    let scopes = scope_list(user);
    if !scopes.is_empty() {
        return scopes;
    }
    let access = &user["auth"]["accessToken"];
    let nested = parse_scopes(&access["scopes"], true);
    if nested.is_empty() {
        parse_scopes(&access["scope"], true)
    } else {
        nested
    }
}

fn parse_scopes(value: &Value, named: bool) -> Vec<String> {
    match value {
        Value::Array(items) => items
            .iter()
            .filter_map(|item| match item {
                Value::Object(_) if named => item["name"].as_str(),
                _ => item.as_str(),
            })
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(str::to_owned)
            .collect(),
        Value::String(raw) => {
            if raw.trim_start().starts_with('[')
                && let Ok(Value::Array(list)) = serde_json::from_str(raw)
            {
                return parse_scopes(&Value::Array(list), named);
            }
            raw.split(|c: char| c == ',' || c.is_whitespace())
                .filter(|s| !s.is_empty())
                .map(str::to_owned)
                .collect()
        }
        _ => Vec::new(),
    }
}
