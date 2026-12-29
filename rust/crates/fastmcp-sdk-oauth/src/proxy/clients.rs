//! The clients of an [`OAuthProxy`](super::OAuthProxy): those that
//! registered, and the one the proxy makes up for its upstream client ID.

use fastmcp::store::Ttl;

use super::{Core, failed, records::ProxyClient};
use crate::{
    ClientInfo, JWT_BEARER_GRANT_TYPE, ProviderError, RegistrationError, RegistrationErrorCode,
    provider::ProxyRedirects, redirect,
};

/// The redirect URI of the client made up for the upstream client ID, which
/// names one when it authorizes.  It is pydantic's form of Python's
/// `http://localhost`.
const PLACEHOLDER_REDIRECT_URI: &str = "http://localhost/";

impl Core {
    /// A registered client, or a client made up for the upstream provider's
    /// own client ID, since some MCP clients skip registration and send
    /// that ID.  Client IDs that are document URLs never reach it: the
    /// authorization server resolves them through CIMD.
    pub(super) async fn get_client(
        &self,
        client_id: &str,
    ) -> Result<Option<ClientInfo>, ProviderError> {
        let patterns = &self.settings.allowed_client_redirect_uris;
        if let Some(record) = self.records.clients.get(client_id).await.map_err(failed)? {
            let mut client = record.client;
            client.proxy_redirects = Some(ProxyRedirects {
                patterns: patterns.clone().or(record.allowed_redirect_uri_patterns),
                unregistered: false,
            });
            self.add_assertion_grant(&mut client);
            return Ok(Some(client));
        }
        if client_id != self.upstream.client_id {
            return Ok(None);
        }
        let mut client = ClientInfo::new(client_id);
        client.redirect_uris = Some(vec![PLACEHOLDER_REDIRECT_URI.to_owned()]);
        client.scope = Some(self.default_scopes.join(" "));
        client.token_endpoint_auth_method = Some("none".to_owned());
        // Python allows the upstream client ID any redirect URI; the
        // consent page shows the user where the code goes.
        client.proxy_redirects = Some(ProxyRedirects {
            patterns: patterns.clone(),
            unregistered: self.consent.mode.shows_page()
                || self.settings.insecure_allow_any_client_redirect_uri,
        });
        self.add_assertion_grant(&mut client);
        Ok(Some(client))
    }

    /// Gives `client` the JWT bearer grant when the proxy accepts identity
    /// assertions: registration refuses that grant, so a client that
    /// registers cannot ask for it, and Python `FastMCP`'s proxy gives it to
    /// every client.
    fn add_assertion_grant(&self, client: &mut ClientInfo) {
        let has = client
            .grant_types
            .iter()
            .any(|g| g == JWT_BEARER_GRANT_TYPE);
        if self.assertions.is_some() && !has {
            client.grant_types.push(JWT_BEARER_GRANT_TYPE.to_owned());
        }
    }

    /// Stores a client the registration endpoint checked and made public:
    /// the proxy authenticates to the upstream provider itself, so it
    /// issues clients no secret.
    pub(super) async fn register_client(&self, client: ClientInfo) -> Result<(), ProviderError> {
        let application_type = client.application_type.as_deref().unwrap_or("native");
        let application_type = application_type.to_owned();
        let patterns = self.settings.allowed_client_redirect_uris.as_deref();
        let refuse = |description: String| {
            Err(
                RegistrationError::new(RegistrationErrorCode::InvalidRedirectUri, description)
                    .into(),
            )
        };
        for uri in client.redirect_uris.iter().flatten() {
            // The consent page shows the redirect URI, and userinfo makes
            // it read as another host; no real client needs one.
            if redirect::has_userinfo(uri) {
                return refuse(format!("Redirect URI '{uri}' must not contain userinfo."));
            }
            if !redirect::validate_redirect_uri(Some(uri), patterns) {
                return refuse(format!("Redirect URI '{uri}' is not allowed."));
            }
            // The registration endpoint has refused a redirect URI the
            // client's application type does not allow.
        }
        // The registration endpoint requires redirect URIs, as the MCP SDK
        // does, so the placeholder Python stores for a client without them
        // is only ever the upstream client ID's.
        let mut stored = ClientInfo::new(client.client_id.clone());
        stored.redirect_uris.clone_from(&client.redirect_uris);
        stored.grant_types.clone_from(&client.grant_types);
        stored.scope = client
            .scope
            .clone()
            .or_else(|| Some(self.default_scopes.join(" ")));
        stored.token_endpoint_auth_method = Some("none".to_owned());
        stored.application_type = Some(application_type);
        stored.client_name = client.client_name;
        let record = ProxyClient {
            client: stored,
            allowed_redirect_uri_patterns: self.settings.allowed_client_redirect_uris.clone(),
            cimd_document: None,
            cimd_fetched_at: None,
        };
        let ttl = self.registration_ttl();
        self.records
            .clients
            .put(&client.client_id, &record, ttl)
            .await
            .map_err(failed)
    }

    /// How long a registration is kept.
    fn registration_ttl(&self) -> Ttl {
        self.settings
            .client_registration_ttl
            .filter(|ttl| !ttl.is_zero())
            .map_or(Ttl::Never, Ttl::After)
    }

    /// Starts a stored registration's lifetime again after the client got
    /// tokens, so that clients in use keep their registration and abandoned
    /// ones expire.
    pub(super) async fn renew_registration(&self, client_id: &str) -> Result<(), ProviderError> {
        let ttl @ Ttl::After(_) = self.registration_ttl() else {
            return Ok(());
        };
        let clients = &self.records.clients;
        let Some(record) = clients.get(client_id).await.map_err(failed)? else {
            return Ok(());
        };
        clients.put(client_id, &record, ttl).await.map_err(failed)
    }
}
