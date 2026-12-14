//! Token rules that differ by provider.

use crate::ConfigError;
use fastmcp::{
    auth::{DynAuthProvider, VerifyError},
    protocol::JsonObject,
};
use fastmcp_auth::{Algorithm, IntrospectionTokenVerifierBuilder, JwtVerifierBuilder};
use serde_json::Value;
use tokio::sync::watch;

#[derive(Debug)]
pub(super) enum Verifier {
    Jwt(JwtVerifierBuilder, JwtKind),
    Introspection(IntrospectionTokenVerifierBuilder, Option<String>),
    Custom(DynAuthProvider),
}

#[derive(Debug)]
pub(super) enum JwtKind {
    Keycloak,
    Authplane,
    Supabase,
    Fixed,
    Bound,
    Descope { project: String, agentic: String },
}

#[derive(Debug)]
pub(super) enum Check {
    None,
    Bearer,
    Exact(String),
    Descope { project: String, agentic: String },
}

impl Check {
    pub(super) fn verify(&self, claims: &JsonObject) -> Result<(), VerifyError> {
        match self {
            Self::Bearer if claims.contains_key("cnf") => {
                Err(VerifyError::invalid("Authplane requires a bearer token"))
            }
            Self::Exact(resource)
                if claims.get("aud").and_then(Value::as_str) != Some(resource) =>
            {
                Err(VerifyError::invalid("PropelAuth resource mismatch"))
            }
            Self::Descope { project, agentic } => {
                let issuer = claims
                    .get("iss")
                    .and_then(Value::as_str)
                    .unwrap_or_default();
                let child = |parent: &String| {
                    issuer
                        .strip_prefix(parent)
                        .and_then(|path| path.strip_prefix('/'))
                        .is_some_and(|name| {
                            !name.trim_matches('/').is_empty()
                                && !name.trim_matches('/').contains('/')
                        })
                };
                if issuer == project || child(project) || child(agentic) {
                    Ok(())
                } else {
                    Err(VerifyError::invalid("Descope issuer outside the project"))
                }
            }
            _ => Ok(()),
        }
    }
}

type Built = (DynAuthProvider, Option<watch::Sender<String>>, Check);

impl Verifier {
    pub(super) fn build(
        self,
        algorithm: Option<Algorithm>,
        audiences: Vec<String>,
        required: Option<&[String]>,
        client: Option<&reqwest::Client>,
    ) -> Result<Built, ConfigError> {
        if algorithm.is_some()
            && !matches!(self, Self::Jwt(_, JwtKind::Authplane | JwtKind::Supabase))
        {
            return Err(ConfigError::Invalid(
                "only Authplane and Supabase support algorithm overrides",
            ));
        }
        if !audiences.is_empty()
            && (!matches!(self, Self::Jwt(_, JwtKind::Authplane | JwtKind::Keycloak))
                || audiences.iter().any(String::is_empty))
        {
            return Err(ConfigError::Invalid(
                "only Authplane and Keycloak support nonempty audience overrides",
            ));
        }
        match self {
            Self::Custom(verifier) => Ok((verifier, None, Check::None)),
            Self::Introspection(mut verifier, resource) => {
                if let Some(client) = client {
                    verifier = verifier.http_client(client.clone());
                }
                let verifier = verifier
                    .required_scopes(required.unwrap_or_default())
                    .build()?;
                Ok((
                    DynAuthProvider::new(verifier),
                    None,
                    resource.map_or(Check::None, Check::Exact),
                ))
            }
            Self::Jwt(jwt, kind) => kind.build(jwt, algorithm, audiences, required, client),
        }
    }
}

impl JwtKind {
    fn build(
        self,
        mut jwt: JwtVerifierBuilder,
        algorithm: Option<Algorithm>,
        audiences: Vec<String>,
        required: Option<&[String]>,
        client: Option<&reqwest::Client>,
    ) -> Result<Built, ConfigError> {
        if matches!(self, Self::Authplane | Self::Supabase) {
            let alg = algorithm.unwrap_or(Algorithm::ES256);
            if !matches!(alg, Algorithm::ES256 | Algorithm::RS256) {
                return Err(ConfigError::Invalid("expected ES256 or RS256"));
            }
            jwt = jwt.algorithm(alg);
        }
        if let Some(client) = client {
            jwt = jwt.http_client(client.clone());
        }
        if let Some(scopes) = required {
            jwt = jwt.required_scopes(scopes);
        } else if matches!(self, Self::Keycloak) {
            jwt = jwt.required_scopes(["openid"]);
        }
        let mut binding = None;
        if matches!(self, Self::Authplane | Self::Bound) && audiences.is_empty() {
            let (sender, receiver) = watch::channel(String::new());
            binding = Some(sender);
            jwt = jwt.resource_audience(receiver);
        }
        for audience in audiences {
            jwt = jwt.audience(audience);
        }
        let check = match self {
            Self::Authplane => Check::Bearer,
            Self::Descope { project, agentic } => Check::Descope { project, agentic },
            Self::Supabase => {
                tracing::warn!("Supabase shares the authenticated audience across servers");
                Check::None
            }
            _ => Check::None,
        };
        Ok((DynAuthProvider::new(jwt.build()?), binding, check))
    }
}

#[cfg(test)]
mod tests {
    use crate::{IntrospectionOverrides, RemoteProvider};
    use fastmcp::auth::AuthProvider;
    use rstest::rstest;
    use serde_json::json;

    const BASE: &str = "https://api.example.com";

    #[test]
    fn authplane_requires_bearer_and_rebinds_audience() {
        let provider = RemoteProvider::authplane("https://auth.example.com")
            .base_url(BASE)
            .build()
            .unwrap();
        let binding = provider.binding.as_ref().unwrap();
        assert_eq!(*binding.borrow(), "https://api.example.com/mcp");
        provider.routes("/notes");
        assert_eq!(*binding.borrow(), "https://api.example.com/notes");
        assert!(
            provider
                .check
                .verify(json!({"cnf":null}).as_object().unwrap())
                .is_err()
        );
        assert!(
            provider
                .check
                .verify(json!({}).as_object().unwrap())
                .is_ok()
        );
    }

    #[test]
    fn explicit_audience_is_never_rebound() {
        let provider = RemoteProvider::authplane("https://auth.example.com")
            .base_url(BASE)
            .audience("notes")
            .build()
            .unwrap();
        provider.routes("/notes");
        assert!(provider.binding.is_none());
    }

    #[test]
    fn propelauth_requires_exact_resource() {
        let options = IntrospectionOverrides {
            resource: Some(BASE.into()),
            ..Default::default()
        };
        let builder = RemoteProvider::propelauth_with(
            "https://auth.example.com",
            "client",
            "fixture",
            options,
        )
        .unwrap();
        assert!(!format!("{builder:?}").contains("fixture"));
        let provider = builder.base_url(BASE).build().unwrap();
        assert!(
            provider
                .check
                .verify(json!({"aud":BASE}).as_object().unwrap())
                .is_ok()
        );
        assert!(
            provider
                .check
                .verify(json!({"aud":[BASE]}).as_object().unwrap())
                .is_err()
        );
    }

    #[rstest]
    #[case("P123", true)]
    #[case("P123/tenant", true)]
    #[case("agentic/P123/M1", true)]
    #[case("agentic/P123", false)]
    #[case("agentic/P123/M1/extra", false)]
    #[case("P1234/tenant", false)]
    #[case("P123/", false)]
    fn descope_issuer(#[case] path: &str, #[case] accepted: bool) {
        let provider = RemoteProvider::descope("https://api.descope.com", "P123")
            .unwrap()
            .base_url(BASE)
            .build()
            .unwrap();
        let claims = json!({"iss":format!("https://api.descope.com/v1/apps/{path}")});
        assert_eq!(
            provider.check.verify(claims.as_object().unwrap()).is_ok(),
            accepted
        );
    }
}
