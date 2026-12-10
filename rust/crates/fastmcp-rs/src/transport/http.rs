//! Serving a server over stateless Streamable HTTP.

mod guard;

use std::{
    convert::Infallible,
    fmt,
    future::Future,
    net::IpAddr,
    sync::Arc,
    task::{Context as TaskContext, Poll},
};

use axum::{
    Router,
    body::{Body, HttpBody},
    extract::{ConnectInfo, Request, connect_info::Connected},
    http::StatusCode,
    response::{IntoResponse, Response},
    serve::IncomingStream,
};
use bytes::Bytes;
use futures::future::BoxFuture;
use http_body_util::{BodyExt, Full, combinators::BoxBody};
use rmcp::transport::{
    StreamableHttpServerConfig, StreamableHttpService,
    streamable_http_server::session::never::NeverSessionManager,
};
use tokio::{net::TcpListener, sync::mpsc};
use tokio_util::sync::CancellationToken;

use self::guard::{Guard, Mode, is_loopback};
use super::{HttpConfig, settings::Protection};
use crate::{Error, FastMCP, server::handler::Handler};

/// Logged when the server binds a non-loopback address with no settings,
/// so that it checks only that an `Origin` names the request's own `Host`.
const UNLISTED_WARNING: &str = "Host is not checked on any connection, and an Origin must match the request's Host, because the server binds a non-loopback address and has no allowlist; set allowed hosts or origins, or turn protection on or to auto, to check Host by the address each connection arrives on";

/// A server's MCP endpoint as a tower service, to mount in an axum or tower
/// application, for example with
/// `axum::Router::new().nest_service("/mcp", mcp.http_service()?)`.
///
/// Every request is self-contained: there are no sessions, and the service
/// speaks only MCP 2026-07-28.
#[derive(Clone)]
pub struct HttpService {
    inner: StreamableHttpService<Handler, NeverSessionManager>,
    guard: Option<Arc<Guard>>,
}

impl fmt::Debug for HttpService {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("HttpService").finish_non_exhaustive()
    }
}

impl HttpService {
    /// Answers `request`, after the Host and Origin checks.
    async fn handle<B>(
        &self,
        request: http::Request<B>,
    ) -> http::Response<BoxBody<Bytes, Infallible>>
    where
        B: HttpBody + Send + 'static,
        B::Error: fmt::Display,
    {
        let scheme = request.uri().scheme_str().unwrap_or("http");
        let local = request.extensions().get::<ConnectInfo<LocalAddress>>();
        let local = local.and_then(|info| info.0.0);
        let host = request_host(&request);
        let guard = self.guard.as_deref();
        match guard.and_then(|guard| guard.refusal(host, request.headers(), scheme, local)) {
            Some((status, reason)) => refusal(status, reason),
            None => self.inner.handle(request).await,
        }
    }
}

/// The host the request is for: its `Host` header, or the authority of its
/// URI when it has none, as an HTTP/2 request does.
fn request_host<B>(request: &http::Request<B>) -> &str {
    let header = request.headers().get(http::header::HOST);
    let header = header.and_then(|value| value.to_str().ok());
    let authority = request.uri().authority().map(http::uri::Authority::as_str);
    header.or(authority).unwrap_or_default()
}

fn refusal(status: StatusCode, reason: &'static str) -> http::Response<BoxBody<Bytes, Infallible>> {
    let mut response =
        http::Response::new(Full::new(Bytes::from_static(reason.as_bytes())).boxed());
    *response.status_mut() = status;
    response
}

impl<B> tower_service::Service<http::Request<B>> for HttpService
where
    B: HttpBody + Send + 'static,
    B::Data: Send + 'static,
    B::Error: fmt::Display,
{
    type Response = http::Response<BoxBody<Bytes, Infallible>>;
    type Error = Infallible;
    type Future = BoxFuture<'static, Result<Self::Response, Infallible>>;

    fn poll_ready(&mut self, _: &mut TaskContext<'_>) -> Poll<Result<(), Infallible>> {
        Poll::Ready(Ok(()))
    }

    fn call(&mut self, request: http::Request<B>) -> Self::Future {
        let service = self.clone();
        Box::pin(async move { Ok(service.handle(request).await) })
    }
}

/// The address a connection arrived on, which the Host and Origin checks
/// read to tell a loopback connection to a server bound to every interface
/// from the others.
///
/// [`FastMCP::serve_http`] supplies it.  An application that mounts
/// [`HttpService`] itself supplies it by serving its router with
/// `into_make_service_with_connect_info::<LocalAddress>()`; without it the
/// service decides from the host in its [`HttpConfig`].
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct LocalAddress(pub Option<IpAddr>);

impl Connected<IncomingStream<'_, TcpListener>> for LocalAddress {
    fn connect_info(stream: IncomingStream<'_, TcpListener>) -> Self {
        Self(stream.io().local_addr().ok().map(|address| address.ip()))
    }
}

/// The Host and Origin checks for a server bound to `bind`, or `None` when
/// they are off.
///
/// An explicit setting wins.  Otherwise a loopback bind or an allowlist
/// gives the checks of Python `FastMCP`'s `auto` mode, which follow the
/// connection.  A non-loopback bind with neither checks only that an
/// `Origin` names the request's own `Host`.  That last rule is the spec's
/// `Origin` requirement; Python `FastMCP` installs no guard there.
fn guard(config: &HttpConfig, bind: &str) -> Option<Guard> {
    let listed = config.allowed_hosts.is_some() || config.allowed_origins.is_some();
    let mode = match config.host_origin_protection {
        Some(Protection::On) => Mode::Strict,
        Some(Protection::Off) => return None,
        Some(Protection::Auto) => Mode::Auto,
        None if listed || is_loopback(bind) => Mode::Auto,
        None => {
            tracing::warn!("{UNLISTED_WARNING}");
            Mode::OriginOnly
        }
    };
    Some(Guard {
        mode,
        hosts: config.allowed_hosts.clone(),
        origins: config.allowed_origins.clone(),
        bind: bind.to_owned(),
    })
}

impl FastMCP {
    /// This server's MCP endpoint as a tower service, with Host and Origin
    /// checks off, for mounting behind a proxy or in an application that
    /// does its own checks.
    ///
    /// The service does not run the server's lifespan: an application that
    /// registers extensions calls [`start`](Self::start) before it serves
    /// and stops the [`Running`](crate::Running) after.  When it has not
    /// started the lifespan by the first request, the service logs a
    /// warning, once, because the extensions' `start` never ran.
    ///
    /// # Errors
    ///
    /// Returns [`Error::MissingState`] when a component needs state that was
    /// never registered, and [`Error::RequestStateKey`] when the
    /// request-state key cannot be used.
    pub fn http_service(&self) -> Result<HttpService, Error> {
        self.service(None, None, CancellationToken::new())
    }

    /// This server's MCP endpoint as a tower service, with the Host and
    /// Origin checks that `config` gives for a server bound to its host.
    /// The service answers at any path; `config`'s port and path are not
    /// used.
    ///
    /// The checks that depend on loopback follow the address each connection
    /// arrives on when the application serves its router with
    /// `into_make_service_with_connect_info::<LocalAddress>()`, and
    /// otherwise follow `config`'s host.  See [`LocalAddress`].
    ///
    /// # Errors
    ///
    /// The errors of [`http_service`](Self::http_service).
    pub fn http_service_with(&self, config: &HttpConfig) -> Result<HttpService, Error> {
        self.service(guard(config, &config.host), None, CancellationToken::new())
    }

    /// The endpoint as a service.  Each handler it makes holds a clone of
    /// `in_flight`, so its receiver sees the channel close only once every
    /// request has finished and the service is gone, and its handlers see
    /// `shutdown` as cancellation.
    fn service(
        &self,
        guard: Option<Guard>,
        in_flight: Option<mpsc::Sender<()>>,
        shutdown: CancellationToken,
    ) -> Result<HttpService, Error> {
        let mut frozen = self.freeze(true)?;
        frozen.shutdown = shutdown;
        // rmcp's own checks are off: an empty list there allows every
        // value, and the guard applies the Python rules instead.
        let config = StreamableHttpServerConfig::default()
            .with_legacy_session_mode(false)
            .with_stateless_protocol_metadata_required(true)
            .disable_allowed_hosts()
            .disable_allowed_origins();
        let inner = StreamableHttpService::new(
            move || Ok(frozen.handler().holding(in_flight.clone())),
            Arc::new(NeverSessionManager::default()),
            config,
        );
        Ok(HttpService {
            inner,
            guard: guard.map(Arc::new),
        })
    }

    /// Binds `config`'s host and port and serves this server over
    /// Streamable HTTP until the process receives Ctrl-C (SIGINT) or, on
    /// Unix, SIGTERM, which is how a container runtime stops a container.
    /// It then shuts down as [`serve_http`](Self::serve_http) does.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when the address cannot be bound or the signal
    /// handlers cannot be installed, and the errors of
    /// [`serve_http`](Self::serve_http).
    pub async fn run_http(&self, config: HttpConfig) -> Result<(), Error> {
        let listener = TcpListener::bind((config.host.clone(), config.port)).await?;
        self.serve_http(listener, config, stop_signal()?).await
    }

    /// Serves this server over Streamable HTTP on a bound listener until
    /// `shutdown` resolves, then returns once every request in flight has
    /// its response.  The server's lifespan runs around it, as
    /// [`FastMCP::start`] describes.
    ///
    /// At shutdown the server stops accepting connections, and the handlers
    /// of requests in flight see
    /// [`Context::cancelled`](crate::Context::cancelled).  Each handler's
    /// result still goes to its client, whether the handler stops early or
    /// runs to its end, and this waits for every one.
    ///
    /// It logs `listening on http://<address><path>` when it starts.  The
    /// endpoint is `config`'s path, and every other path is 404.  The Host
    /// and Origin checks follow the address each connection arrives on, as
    /// [`HttpConfig`] describes; `config`'s host and port are not used.
    ///
    /// # Errors
    ///
    /// The errors of [`http_service`](Self::http_service) and
    /// [`start`](Self::start), and [`Error::Io`] when the listener fails.
    pub async fn serve_http(
        &self,
        listener: TcpListener,
        config: HttpConfig,
        shutdown: impl Future<Output = ()> + Send + 'static,
    ) -> Result<(), Error> {
        let address = listener.local_addr()?;
        let (in_flight, mut finished) = mpsc::channel::<()>(1);
        let guard = guard(&config, &address.ip().to_string());
        // The handlers' token, not rmcp's: cancelling rmcp's token ends each
        // response before its handler returns, and the client gets a 500
        // with no result.
        let token = CancellationToken::new();
        let service = self.service(guard, Some(in_flight), token.clone())?;
        let running = self.start().await?;
        let path: Arc<str> = config.path.into();
        tracing::info!("listening on http://{address}{path}");
        let app = Router::new().fallback(move |request| endpoint(service.clone(), path, request));
        let stopped = async move {
            shutdown.await;
            token.cancel();
        };
        let app = app.into_make_service_with_connect_info::<LocalAddress>();
        let served = axum::serve(listener, app)
            .with_graceful_shutdown(stopped)
            .await;
        // The router, and with it the service's clone of the sender, is gone
        // now, so this returns once the last handler has dropped its clone.
        finished.recv().await;
        running.stop().await;
        Ok(served?)
    }
}

/// A future that resolves when the process receives Ctrl-C or SIGTERM.
/// The handlers are installed before it returns, so no signal sent after
/// that is missed.
#[cfg(unix)]
fn stop_signal() -> std::io::Result<impl Future<Output = ()> + Send + 'static> {
    use tokio::signal::unix::{SignalKind, signal};
    let (mut interrupt, mut terminate) = (
        signal(SignalKind::interrupt())?,
        signal(SignalKind::terminate())?,
    );
    Ok(async move {
        tokio::select! { _ = interrupt.recv() => {}, _ = terminate.recv() => {} }
    })
}

/// A future that resolves when the process receives Ctrl-C.
#[cfg(not(unix))]
fn stop_signal() -> std::io::Result<impl Future<Output = ()> + Send + 'static> {
    Ok(async {
        drop(tokio::signal::ctrl_c().await);
    })
}

/// Serves `request` when its path is exactly `path`.  The comparison is
/// exact so that any configured path works, which axum's route syntax does
/// not promise.
async fn endpoint(service: HttpService, path: Arc<str>, request: Request<Body>) -> Response {
    if request.uri().path() == &*path {
        service.handle(request).await.into_response()
    } else {
        StatusCode::NOT_FOUND.into_response()
    }
}

#[cfg(test)]
mod tests;
