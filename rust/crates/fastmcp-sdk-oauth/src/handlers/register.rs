//! The registration endpoint (RFC 7591): the MCP SDK's
//! `RegistrationHandler`, which validates the client's metadata as its
//! `OAuthClientMetadata` model does, issues a client ID and, unless the
//! client asks for none, a secret, and stores the client.

use std::{collections::BTreeSet, sync::Arc};

use axum::{
    body::Body,
    http::{Request, StatusCode},
    response::Response,
    routing::{MethodRouter, any},
};
use serde_json::{Map, Value};

use super::{
    cors, internal_error, json, method_not_allowed, read_body_up_to,
    validation::{Errors, REQUIRED, STRING, literal_message},
};
use crate::{
    ClientInfo, ClientRegistrationOptions, ProviderError, RegistrationError,
    provider::{JWT_BEARER_GRANT_TYPE, OAuthProvider},
    random, redirect,
    server::Shared,
};

const AUTH_METHODS: [&str; 4] = [
    "none",
    "client_secret_post",
    "client_secret_basic",
    "private_key_jwt",
];
const KNOWN_GRANT_TYPES: [&str; 3] = ["authorization_code", "refresh_token", JWT_BEARER_GRANT_TYPE];

/// The route of the registration endpoint.
pub(crate) fn register<P: OAuthProvider>(shared: Arc<Shared<P>>) -> MethodRouter {
    any(move |request: Request<Body>| {
        let shared = shared.clone();
        async move {
            if let Some(refused) = method_not_allowed(request.method(), &["OPTIONS", "POST"]) {
                return refused;
            }
            let headers = request.headers().clone();
            if let Some(preflight) = cors::POST.preflight(request.method(), &headers) {
                return preflight;
            }
            cors::allow_origin(&headers, handle(&shared, request).await)
        }
    })
}

/// The largest registration body this endpoint reads.  Client metadata
/// is a few hundred bytes, and registration needs no credentials, so the
/// 4 MiB the other endpoints read would let anyone store 4 MiB per
/// request.  Python reads up to 4 MiB.
const MAX_REGISTRATION_BODY: usize = 64 * 1024;

fn refuse(description: &str) -> Response {
    refuse_with("invalid_client_metadata", description)
}

fn refuse_with(error: &str, description: &str) -> Response {
    let body = super::error_body(error, Some(description));
    json(StatusCode::BAD_REQUEST, body, &[])
}

// The provider is the only part of registration that depends on `P`, so
// the rest is in functions that are compiled once.
async fn handle<P: OAuthProvider>(shared: &Shared<P>, request: Request<Body>) -> Response {
    // The route exists only when registration is enabled, so the options
    // are always there.
    let options = shared.config.registration.clone().unwrap_or_default();
    let body = match read_body_up_to(request, MAX_REGISTRATION_BODY).await {
        Ok((_, body)) => body,
        Err(response) => return response,
    };
    let client = match prepare(&body, &options, shared.config.public_registration) {
        Ok(client) => client,
        Err(response) => return response,
    };
    let registered = shared.provider.register_client(client.clone()).await;
    answer(registered, &client)
}

/// The client to register for the metadata in `body`, checked, with an
/// ID and a secret issued; or the answer that refuses it.  A `public`
/// registration makes every client public, whatever it asks for.
fn prepare(
    body: &[u8],
    options: &ClientRegistrationOptions,
    public: bool,
) -> Result<ClientInfo, Response> {
    let mut client = parse(body).map_err(|description| refuse(&description))?;
    if public {
        client.token_endpoint_auth_method = Some("none".to_owned());
    }
    let method = client
        .token_endpoint_auth_method
        .get_or_insert_with(|| "client_secret_post".to_owned());
    // This server checks only the secrets it issues; it holds no key to
    // verify a private_key_jwt assertion, so such a client could never get
    // a token.
    if method == "private_key_jwt" {
        return Err(refuse(
            "token_endpoint_auth_method 'private_key_jwt' is not supported",
        ));
    }
    let secret = (method != "none").then(random::token_hex::<32>);
    // RFC 7591 and SEP-837: a web client redirects to https on a host
    // that is not loopback, and a native one to a custom scheme, https, or
    // http on loopback; neither may use `javascript:`, `data:`, `file:`, or
    // `vbscript:`.  Python checks this only for the OAuth proxy's clients,
    // and registers any URI that parses.
    let application_type = client.application_type.as_deref();
    let redirect_uris = client.redirect_uris.iter().flatten();
    if let Some(refused) = redirect_uris
        .into_iter()
        .find(|uri| !redirect::is_allowed_for_application_type(uri, application_type))
    {
        return Err(refuse_with(
            "invalid_redirect_uri",
            &format!(
                "Redirect URI '{refused}' is not allowed for application_type '{}'.",
                application_type.unwrap_or("native")
            ),
        ));
    }
    // The server never reads a client's keys, since it refuses
    // private_key_jwt above, so it does not store them either: a key set
    // is the one member that can be large.  Python stores both.
    client.jwks = None;
    client.jwks_uri = None;
    if let (None, Some(defaults)) = (&client.scope, &options.default_scopes) {
        client.scope = Some(defaults.join(" "));
    } else if let (Some(scope), Some(valid)) = (&client.scope, &options.valid_scopes) {
        let invalid: BTreeSet<&str> = scope
            .split_whitespace()
            .filter(|s| !valid.iter().any(|v| v == s))
            .collect();
        if !invalid.is_empty() {
            let invalid: Vec<&str> = invalid.into_iter().collect();
            return Err(refuse(&format!(
                "Requested scopes are not valid: {}",
                invalid.join(", ")
            )));
        }
    }
    if !client.grant_types.iter().any(|g| g == "authorization_code") {
        return Err(refuse("grant_types must include 'authorization_code'"));
    }
    // The identity assertion grant is for confidential clients provisioned
    // out of band, so a client that registers itself cannot reach it.
    if client
        .grant_types
        .iter()
        .any(|g| g == JWT_BEARER_GRANT_TYPE)
    {
        return Err(refuse(&format!(
            "grant_types must not include '{JWT_BEARER_GRANT_TYPE}'; the identity-assertion grant requires a pre-registered client"
        )));
    }
    if !client.response_types.iter().any(|r| r == "code") {
        return Err(refuse(
            "response_types must include 'code' for authorization_code grant",
        ));
    }
    let issued_at = now();
    client.client_id = random::uuid4();
    client.client_id_issued_at = Some(issued_at);
    // RFC 7591 section 3.2.1: a secret comes with its expiry, 0 for never.
    if secret.is_some() {
        let expiry = options.client_secret_expiry.map_or(0, |e| {
            issued_at.saturating_add(i64::try_from(e.as_secs()).unwrap_or(i64::MAX))
        });
        client.client_secret_expires_at = Some(expiry);
    }
    client.client_secret = secret;
    drop_placeholders(&mut client);
    Ok(client)
}

/// The answer to a registration the provider `registered`.
fn answer(registered: Result<(), ProviderError>, client: &ClientInfo) -> Response {
    match registered {
        Ok(()) => json(StatusCode::CREATED, response_body(client), &[]),
        Err(ProviderError::Registration(RegistrationError {
            error,
            error_description,
            ..
        })) => {
            let body = super::error_body(error.as_str(), error_description.as_deref());
            json(StatusCode::BAD_REQUEST, body, &[])
        }
        Err(other) => internal_error(&other),
    }
}

/// The registration response for `client`: its metadata with its secret,
/// and without the hash of the secret, which is the provider's to keep.
fn response_body(client: &ClientInfo) -> String {
    let client = ClientInfo {
        client_secret_sha256: None,
        ..client.clone()
    };
    // A client record is strings, lists, integers, and JSON, which always
    // serialize.
    serde_json::to_string(&client).unwrap_or_default()
}

/// Reads empty strings as absent members, as the SDK's
/// `OAuthClientInformationFull` does when it rebuilds the registration.
fn drop_placeholders(client: &mut ClientInfo) {
    for field in [
        &mut client.scope,
        &mut client.client_name,
        &mut client.software_id,
        &mut client.software_version,
    ] {
        if field.as_deref() == Some("") {
            *field = None;
        }
    }
}

/// The client's metadata, or pydantic's description of what is wrong
/// with it.
fn parse(body: &[u8]) -> Result<ClientInfo, String> {
    let value: Value = serde_json::from_slice(body).map_err(|e| format!(": Invalid JSON: {e}"))?;
    let Value::Object(members) = value else {
        return Err(": Input should be an object".to_owned());
    };
    let mut reader = Reader {
        members: &members,
        errors: Errors::default(),
    };
    let mut client = ClientInfo::new(String::new());
    // The members in the order of the model's fields, so the errors come
    // out in pydantic's order.
    if let Some(types) = reader.strings("response_types", false) {
        client.response_types = types;
    }
    client.scope = reader.string("scope");
    client.client_name = reader.string("client_name");
    client.client_uri = reader.web_url("client_uri");
    client.logo_uri = reader.web_url("logo_uri");
    client.contacts = reader.strings("contacts", true);
    client.tos_uri = reader.web_url("tos_uri");
    client.policy_uri = reader.web_url("policy_uri");
    client.jwks_uri = reader.web_url("jwks_uri");
    client.jwks = members.get("jwks").filter(|v| !v.is_null()).cloned();
    client.software_id = reader.string("software_id");
    client.software_version = reader.string("software_version");
    client.redirect_uris = reader.redirect_uris();
    client.token_endpoint_auth_method =
        reader.literal("token_endpoint_auth_method", &AUTH_METHODS, true);
    if let Some(types) = reader.grant_types() {
        client.grant_types = types;
    }
    client.application_type = Some(
        reader
            .literal("application_type", &["web", "native"], false)
            .unwrap_or_else(|| "native".to_owned()),
    );
    match reader.errors.describe() {
        Some(description) => Err(description),
        None => Ok(client),
    }
}

/// Reads the members of a registration one at a time, collecting errors.
struct Reader<'a> {
    members: &'a Map<String, Value>,
    errors: Errors,
}

impl Reader<'_> {
    fn present(&self, key: &str) -> Option<&Value> {
        self.members.get(key).filter(|v| !v.is_null())
    }

    fn string(&mut self, key: &str) -> Option<String> {
        if let Value::String(text) = self.present(key)? {
            return Some(text.clone());
        }
        self.errors.add(key, STRING);
        None
    }

    /// A list of strings.  `nullable` lists accept `null`; the others
    /// have a default that `null` does not replace.
    fn strings(&mut self, key: &str, nullable: bool) -> Option<Vec<String>> {
        let value = self.members.get(key)?;
        let Value::Array(items) = value else {
            if !(nullable && value.is_null()) {
                self.errors.add(key, "Input should be a valid array");
            }
            return None;
        };
        let mut strings = Vec::new();
        for (i, item) in items.iter().enumerate() {
            match item {
                Value::String(text) => strings.push(text.clone()),
                _ => self.errors.add(&format!("{key}.{i}"), STRING),
            }
        }
        Some(strings)
    }

    /// An optional `AnyHttpUrl`, where `""` means absent.
    fn web_url(&mut self, key: &str) -> Option<String> {
        let text = match self.present(key)? {
            Value::String(text) if text.is_empty() => return None,
            Value::String(text) => text.clone(),
            _ => {
                self.errors.add(key, "URL input should be a string or URL");
                return None;
            }
        };
        match redirect::normalize_url_preserving_empty_path(&text) {
            Ok(url) if url.starts_with("http://") || url.starts_with("https://") => Some(url),
            Ok(_) => {
                self.errors
                    .add(key, "URL scheme should be 'http' or 'https'");
                None
            }
            Err(message) => {
                self.errors.add(key, &message);
                None
            }
        }
    }

    fn redirect_uris(&mut self) -> Option<Vec<String>> {
        let Some(value) = self.members.get("redirect_uris") else {
            self.errors.add("redirect_uris", REQUIRED);
            return None;
        };
        let items = match value {
            Value::Null => return None,
            Value::Array(items) => items,
            _ => {
                self.errors
                    .add("redirect_uris", "Input should be a valid array");
                return None;
            }
        };
        let mut uris = Vec::new();
        for (i, item) in items.iter().enumerate() {
            let loc = format!("redirect_uris.{i}");
            match item {
                Value::String(text) => match redirect::normalize_url_preserving_empty_path(text) {
                    Ok(url) => uris.push(url),
                    Err(message) => self.errors.add(&loc, &message),
                },
                _ => self.errors.add(&loc, "URL input should be a string or URL"),
            }
        }
        if items.is_empty() {
            self.errors.add(
                "redirect_uris",
                "List should have at least 1 item after validation, not 0",
            );
        }
        Some(uris)
    }

    fn literal(&mut self, key: &str, allowed: &[&str], nullable: bool) -> Option<String> {
        let value = self.members.get(key)?;
        match value {
            Value::Null if nullable => None,
            Value::String(text) if allowed.contains(&text.as_str()) => Some(text.clone()),
            _ => {
                self.errors.add(key, &literal_message(allowed));
                None
            }
        }
    }

    /// The grant types, each a known one or any other string, with the
    /// errors pydantic gives for an item that matches neither.
    fn grant_types(&mut self) -> Option<Vec<String>> {
        let value = self.members.get("grant_types")?;
        let Value::Array(items) = value else {
            self.errors
                .add("grant_types", "Input should be a valid array");
            return None;
        };
        let mut types = Vec::new();
        let known: Vec<String> = KNOWN_GRANT_TYPES.iter().map(|t| format!("'{t}'")).collect();
        for (i, item) in items.iter().enumerate() {
            if let Value::String(text) = item {
                types.push(text.clone());
                continue;
            }
            let literal = format!("grant_types.{i}.literal[{}]", known.join(","));
            self.errors
                .add(&literal, &literal_message(&KNOWN_GRANT_TYPES));
            self.errors.add(&format!("grant_types.{i}.str"), STRING);
        }
        Some(types)
    }
}

fn now() -> i64 {
    let since = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH);
    since.map_or(0, |d| i64::try_from(d.as_secs()).unwrap_or(i64::MAX))
}

#[cfg(test)]
mod tests {
    use axum::{body::Body, http::Request};
    use fastmcp::auth::AuthProvider as _;
    use http_body_util::BodyExt as _;
    use serde_json::{Value, json};
    use tower::ServiceExt as _;

    use super::response_body;
    use crate::{
        AuthorizationServer, ClientInfo, ClientRegistrationOptions, InMemoryOAuthProvider,
    };

    #[tokio::test]
    async fn public_registration_issues_no_secret_whatever_the_client_asks() {
        let server =
            AuthorizationServer::builder(InMemoryOAuthProvider::new(), "http://localhost:8000")
                .client_registration(ClientRegistrationOptions::new())
                .public_registration()
                .build()
                .unwrap();
        let route = server
            .routes("/mcp")
            .into_iter()
            .find(|r| r.path() == "/register");
        let metadata = json!({
            "redirect_uris": ["http://localhost:3000/callback"],
            "token_endpoint_auth_method": "client_secret_post",
        });
        let request = Request::post("/register")
            .header("content-type", "application/json")
            .body(Body::from(metadata.to_string()))
            .unwrap();

        let response = route
            .unwrap()
            .handler()
            .clone()
            .oneshot(request)
            .await
            .unwrap();

        let body = response.into_body().collect().await.unwrap().to_bytes();
        let body: Value = serde_json::from_slice(&body).unwrap();
        assert_eq!(
            (
                body["token_endpoint_auth_method"].as_str(),
                body.get("client_secret")
            ),
            (Some("none"), None),
            "{body}"
        );
    }

    /// The hash of a secret is the provider's to keep; the registration
    /// response gives the client its secret and nothing derived from it.
    #[test]
    fn the_registration_response_leaves_out_the_hash_of_the_secret() {
        let mut client = ClientInfo::new("c");
        client.client_secret = Some("s3cret".to_owned());
        client.client_secret_sha256 = Some("ab".repeat(32));

        let body: Value = serde_json::from_str(&response_body(&client)).unwrap();

        assert_eq!(
            (
                body["client_secret"].as_str(),
                body.get("fastmcp_client_secret_sha256")
            ),
            (Some("s3cret"), None)
        );
    }
}
