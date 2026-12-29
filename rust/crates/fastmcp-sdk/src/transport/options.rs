//! The HTTP settings a server carries: its custom routes and its card.

use super::{Route, card::ServerCardConfig};
use crate::FastMCP;

/// What [`FastMCP::route`] and [`FastMCP::server_card`] set.
#[derive(Clone, Debug, Default)]
pub(crate) struct HttpOptions {
    routes: Vec<Route>,
    card: Option<ServerCardConfig>,
}

impl FastMCP {
    /// Adds an HTTP route beside the MCP endpoint, as Python `FastMCP`'s
    /// `custom_route` does, for a health check, a status page, or a webhook
    /// receiver.  Only the HTTP transport serves it.  It needs no bearer
    /// token, and gets the Host and Origin checks; see [`Route`].
    ///
    /// [`run_http`](Self::run_http) and [`serve_http`](Self::serve_http)
    /// serve the routes at their paths from the root.  An application that
    /// mounts [`http_service_with`](Self::http_service_with) merges
    /// [`custom_routes`](Self::custom_routes) instead.  Serving fails with
    /// [`Error::InvalidRoute`](crate::Error::InvalidRoute) when a route's
    /// path is not usable or is another route's or the endpoint's.
    #[must_use]
    pub fn route(self, route: Route) -> Self {
        self.handle().update(crate::server::Changed::NONE, |c| {
            c.options.http.routes.push(route);
        });
        self
    }

    /// Publishes a Server Card at `<endpoint>/server-card`, so that a client
    /// can read the server's identity and endpoint before it connects.  See
    /// [`ServerCardConfig`] for what the card holds and the [`card`](crate::transport::card) module
    /// for its format.
    ///
    /// Reading the card needs no bearer token, even when the server has an
    /// auth provider, and its response allows any origin to read it.  It
    /// gets the same Host and Origin checks as a [`Route::public`] route.
    #[must_use]
    pub fn server_card(self, config: ServerCardConfig) -> Self {
        self.handle().update(crate::server::Changed::NONE, |c| {
            c.options.http.card = Some(config);
        });
        self
    }

    /// The routes that [`route`](Self::route) added.
    pub(super) fn custom_routes_list(&self) -> Vec<Route> {
        self.handle().read().options.http.routes.clone()
    }

    /// The configuration that [`server_card`](Self::server_card) set.
    pub(super) fn card_config(&self) -> Option<ServerCardConfig> {
        self.handle().read().options.http.card.clone()
    }

    /// Whether [`server_card`](Self::server_card) was called.
    pub(super) fn has_server_card(&self) -> bool {
        self.handle().read().options.http.card.is_some()
    }
}
