//! The routes that the HTTP server serves beside the MCP endpoint: the
//! auth provider's and the ones added with [`FastMCP::route`], each behind
//! the Host and Origin checks.

use std::{
    collections::HashMap,
    convert::Infallible,
    sync::Arc,
    task::{Context as TaskContext, Poll},
};

use axum::{
    Router,
    body::Body,
    extract::{DefaultBodyLimit, Request},
    http::Method,
    response::{IntoResponse, Response},
    routing::MethodRouter,
};
use futures::{FutureExt, future::BoxFuture};

use super::{check, guard::Guard, refusal};
use crate::{
    Error, FastMCP,
    auth::AuthRoute,
    transport::{HttpConfig, card},
};

/// An HTTP route that a server serves at an exact path from its root,
/// such as `/health`, beside the MCP endpoint.  It is Python `FastMCP`'s
/// `custom_route`.
///
/// ```
/// use axum::routing::get;
/// use fastmcp::{FastMCP, transport::Route};
///
/// let mcp = FastMCP::new("bookings").route(Route::new("/health", get(|| async { "ok" })));
/// ```
#[derive(Clone, Debug)]
pub struct Route {
    path: String,
    handler: MethodRouter,
    public: bool,
}

impl Route {
    /// A route that serves `handler` at `path`.  The handler answers every
    /// method it accepts; axum answers 405 for the others unless the handler
    /// is made with `axum::routing::any`.
    ///
    /// The route needs no bearer token, even when the server has an auth
    /// provider: a health check stays reachable by a load balancer.  It
    /// gets the same Host and Origin checks as the MCP endpoint, so a
    /// browser page on another origin cannot send it requests.  Use
    /// [`public`](Self::public) for a route that such pages read.
    ///
    /// The path is matched exactly.  It must start with `/`, and a segment
    /// that starts with `:` or `*`, or a `{` or `}`, makes serving the
    /// route an error, because the HTTP router would read it as a pattern.
    /// A handler that needs the rest of the path reads it from its request.
    /// Paths are compared without a trailing slash, so `/mcp/` has the
    /// endpoint's path and `/health` and `/health/` are two routes with one.
    pub fn new(path: impl Into<String>, handler: MethodRouter) -> Self {
        Self {
            path: path.into(),
            handler,
            public: false,
        }
    }

    /// A route whose GET, HEAD, and OPTIONS requests browser pages on any
    /// origin may send, such as a status document.  Those requests get
    /// Python `FastMCP`'s Host and Origin checks alone, without the spec's
    /// check that an `Origin` names the `Host`, as for
    /// [`AuthRoute::public`](crate::auth::AuthRoute::public).  Every other
    /// method gets the endpoint's checks.
    pub fn public(path: impl Into<String>, handler: MethodRouter) -> Self {
        Self {
            public: true,
            ..Self::new(path, handler)
        }
    }

    /// The path the route is served at.
    pub fn path(&self) -> &str {
        &self.path
    }

    /// Whether the route is public, as [`public`](Self::public) describes.
    pub fn is_public(&self) -> bool {
        self.public
    }
}

impl From<&AuthRoute> for Route {
    fn from(route: &AuthRoute) -> Self {
        Self {
            path: route.path().to_owned(),
            handler: route.handler().clone(),
            public: route.is_public(),
        }
    }
}

/// The path as the router compares it: without a trailing slash, because
/// an application that nests the endpoint registers both forms of its path,
/// and a route at either form would conflict.
pub(crate) fn route_key(path: &str) -> &str {
    match path.trim_end_matches('/') {
        "" => "/",
        trimmed => trimmed,
    }
}

/// Why the router would not take `path` as an exact path.
pub(crate) fn path_problem(path: &str) -> Option<&'static str> {
    if !path.starts_with('/') {
        Some("the path does not start with /")
    } else if path.split('/').any(|s| s.starts_with([':', '*'])) {
        Some("a path segment starts with : or *, which the router reads as a capture")
    } else if path.contains(['{', '}']) {
        Some("the path has { or }, which the router reads as a capture")
    } else {
        None
    }
}

/// Every route a server serves beside the endpoint, by path.
#[derive(Clone)]
pub(super) struct Routes {
    auth: Arc<HashMap<String, GuardedRoute>>,
    custom: Arc<HashMap<String, GuardedRoute>>,
}

impl Routes {
    /// The routes of `server`'s provider and the ones added with
    /// [`FastMCP::route`], for an endpoint at `config`'s path.  Customs
    /// are checked for a path that another route or the endpoint has, which
    /// an application could not merge.
    pub(super) fn new(
        server: &FastMCP,
        config: &HttpConfig,
        guard: Option<Guard>,
    ) -> Result<Self, Error> {
        let guard = guard.map(Arc::new);
        let limit = config.max_request_body_bytes;
        let auth: HashMap<_, _> = server
            .provider_routes(&config.path)?
            .iter()
            .map(|route| (route.path().to_owned(), Route::from(route)))
            .map(|(path, route)| (path, GuardedRoute::new(route, guard.clone(), limit)))
            .collect();
        let mut reserved = vec![route_key(&config.path).to_owned()];
        reserved.extend(
            server
                .has_server_card()
                .then(|| route_key(&card::card_path(&config.path)).to_owned()),
        );
        let auth_keys: Vec<_> = auth.keys().map(|path| route_key(path)).collect();
        let routes = server.custom_routes_list();
        let mut seen = std::collections::HashSet::new();
        let mut custom = HashMap::new();
        for route in &routes {
            let refuse = |reason| Error::InvalidRoute {
                path: route.path.clone(),
                reason,
            };
            if let Some(reason) = path_problem(&route.path) {
                return Err(refuse(reason));
            }
            if reserved.iter().any(|path| path == route_key(&route.path)) {
                return Err(refuse("the MCP endpoint or its server card has this path"));
            }
            if auth_keys.contains(&route_key(&route.path)) {
                return Err(refuse("an auth route has this path"));
            }
            if !seen.insert(route_key(&route.path)) {
                return Err(refuse("two routes have this path"));
            }
            let guarded = GuardedRoute::new(route.clone(), guard.clone(), limit);
            custom.insert(route.path.clone(), guarded);
        }
        Ok(Self {
            auth: Arc::new(auth),
            custom: Arc::new(custom),
        })
    }

    /// The route at `path`, whichever kind.
    pub(super) fn get(&self, path: &str) -> Option<&GuardedRoute> {
        self.auth.get(path).or_else(|| self.custom.get(path))
    }

    /// A router of the auth provider's routes.
    pub(super) fn auth_router(&self) -> Router {
        router(&self.auth)
    }

    /// A router of the routes added with [`FastMCP::route`].
    pub(super) fn custom_router(&self) -> Router {
        router(&self.custom)
    }
}

fn router(routes: &HashMap<String, GuardedRoute>) -> Router {
    routes.iter().fold(Router::new(), |router, (path, route)| {
        router.route_service(path, route.clone())
    })
}

/// One route behind the Host and Origin checks.
#[derive(Clone)]
pub(super) struct GuardedRoute {
    handler: MethodRouter,
    public: bool,
    guard: Option<Arc<Guard>>,
}

impl GuardedRoute {
    /// `route` behind `guard`, with a body limit of `limit` bytes for the
    /// handlers that read the body through an extractor.
    fn new(route: Route, guard: Option<Arc<Guard>>, limit: usize) -> Self {
        Self {
            handler: route.handler.layer(DefaultBodyLimit::max(limit)),
            public: route.public,
            guard,
        }
    }

    pub(super) async fn handle(mut self, request: Request<Body>) -> Response {
        let guard = self.guard.as_deref();
        // Only reading public metadata skips the spec's Origin check, so a
        // route with side effects stays closed to pages on other origins.
        let reading = [Method::GET, Method::HEAD, Method::OPTIONS].contains(request.method());
        let rule = if reading && self.public {
            Guard::python_refusal
        } else {
            Guard::refusal
        };
        if let Some((status, reason)) = guard.and_then(|guard| check(guard, &request, rule)) {
            return refusal(status, reason).into_response();
        }
        // A method router is always ready, so it is called without waiting.
        let response = tower_service::Service::call(&mut self.handler, request).await;
        response.unwrap_or_else(|never| match never {})
    }
}

impl tower_service::Service<Request<Body>> for GuardedRoute {
    type Response = Response;
    type Error = Infallible;
    type Future = BoxFuture<'static, Result<Response, Infallible>>;

    fn poll_ready(&mut self, _: &mut TaskContext<'_>) -> Poll<Result<(), Infallible>> {
        Poll::Ready(Ok(()))
    }

    fn call(&mut self, request: Request<Body>) -> Self::Future {
        Box::pin(self.clone().handle(request).map(Ok))
    }
}
