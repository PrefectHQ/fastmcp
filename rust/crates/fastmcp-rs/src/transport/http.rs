//! Serving a server over stateless Streamable HTTP.

use std::{
    convert::Infallible,
    fmt,
    future::{Future, pending},
    net::IpAddr,
    sync::Arc,
    task::{Context as TaskContext, Poll},
};

use axum::{
    Router,
    body::{Body, HttpBody},
    extract::Request,
    http::StatusCode,
    response::{IntoResponse, Response},
};
use bytes::Bytes;
use futures::future::BoxFuture;
use http_body_util::combinators::BoxBody;
use rmcp::transport::{
    StreamableHttpServerConfig, StreamableHttpService,
    streamable_http_server::session::never::NeverSessionManager,
};
use tokio::net::TcpListener;

use super::HttpConfig;
use crate::{Error, FastMCP, server::handler::Handler};

/// The `Host` values a loopback bind accepts when no allowlist is given.
const LOOPBACK_HOSTS: [&str; 3] = ["localhost", "127.0.0.1", "::1"];

/// The browser origins a loopback bind accepts when no allowlist is given.
const LOOPBACK_ORIGINS: [&str; 6] = [
    "http://localhost:*",
    "http://127.0.0.1:*",
    "http://[::1]:*",
    "https://localhost:*",
    "https://127.0.0.1:*",
    "https://[::1]:*",
];

/// Logged when Host and Origin checks are off because of where the server
/// binds, rather than because the configuration turned them off.
const UNPROTECTED_WARNING: &str = "Host and Origin checks are off because the server binds a non-loopback address and has no allowlist; set allowed hosts and origins to turn them on";

/// A server's MCP endpoint as a tower service, to mount in an axum or tower
/// application, for example with
/// `axum::Router::new().nest_service("/mcp", mcp.http_service()?)`.
///
/// Every request is self-contained: there are no sessions, and the service
/// speaks only MCP 2026-07-28.
#[derive(Clone)]
pub struct HttpService(StreamableHttpService<Handler, NeverSessionManager>);

impl fmt::Debug for HttpService {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("HttpService").finish_non_exhaustive()
    }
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

    fn poll_ready(&mut self, cx: &mut TaskContext<'_>) -> Poll<Result<(), Infallible>> {
        tower_service::Service::<http::Request<B>>::poll_ready(&mut self.0, cx)
    }

    fn call(&mut self, request: http::Request<B>) -> Self::Future {
        self.0.call(request)
    }
}

/// Which `Host` and `Origin` values the service accepts.  An empty list
/// accepts every value.
#[derive(Debug, PartialEq, Eq)]
struct Protection {
    hosts: Vec<String>,
    origins: Vec<String>,
}

/// The checks for a server whose bind address is or is not loopback.
///
/// An explicit setting wins.  Otherwise the checks are on for a loopback
/// bind or when an allowlist is given, which matches the Python `FastMCP`.
fn protection(config: &HttpConfig, loopback: bool) -> Protection {
    let listed = config.allowed_hosts.is_some() || config.allowed_origins.is_some();
    let enabled = config.host_origin_protection.unwrap_or(loopback || listed);
    if config.host_origin_protection.is_none() && !enabled {
        tracing::warn!("{UNPROTECTED_WARNING}");
    }
    let hosts = config.allowed_hosts.clone();
    let origins = config.allowed_origins.clone();
    if enabled {
        Protection {
            hosts: hosts.unwrap_or_else(|| owned(&LOOPBACK_HOSTS)),
            origins: origins.unwrap_or_else(|| owned(&LOOPBACK_ORIGINS)),
        }
    } else {
        Protection {
            hosts: Vec::new(),
            origins: Vec::new(),
        }
    }
}

fn owned(values: &[&str]) -> Vec<String> {
    values.iter().map(|value| (*value).to_owned()).collect()
}

/// Whether `host` names the loopback interface: `localhost` or a loopback
/// IP address, with or without brackets.
fn is_loopback_host(host: &str) -> bool {
    let host = host.trim_start_matches('[').trim_end_matches(']');
    host.eq_ignore_ascii_case("localhost") || host.parse().is_ok_and(|ip: IpAddr| ip.is_loopback())
}

impl FastMCP {
    /// This server's MCP endpoint as a tower service, with Host and Origin
    /// checks off, for mounting behind a proxy or in an application that
    /// does its own checks.
    ///
    /// # Errors
    ///
    /// Returns [`Error::MissingState`] when a component needs state that was
    /// never registered, and [`Error::RequestStateKey`] when the
    /// request-state key cannot be used.
    pub fn http_service(&self) -> Result<HttpService, Error> {
        self.service(&Protection {
            hosts: Vec::new(),
            origins: Vec::new(),
        })
    }

    /// This server's MCP endpoint as a tower service, with the Host and
    /// Origin checks that `config` gives for a server bound to its host.
    /// The service answers at any path; `config`'s port and path are not
    /// used.
    ///
    /// # Errors
    ///
    /// The errors of [`http_service`](Self::http_service).
    pub fn http_service_with(&self, config: &HttpConfig) -> Result<HttpService, Error> {
        self.service(&protection(config, is_loopback_host(&config.host)))
    }

    fn service(&self, protection: &Protection) -> Result<HttpService, Error> {
        let frozen = self.freeze(true)?;
        let config = StreamableHttpServerConfig::default()
            .with_legacy_session_mode(false)
            .with_stateless_protocol_metadata_required(true)
            .with_allowed_hosts(protection.hosts.clone())
            .with_allowed_origins(protection.origins.clone());
        Ok(HttpService(StreamableHttpService::new(
            move || Ok(frozen.handler()),
            Arc::new(NeverSessionManager::default()),
            config,
        )))
    }

    /// Binds `config`'s host and port and serves this server over
    /// Streamable HTTP until the future is dropped.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when the address cannot be bound, and the
    /// errors of [`serve_http`](Self::serve_http).
    pub async fn run_http(&self, config: HttpConfig) -> Result<(), Error> {
        let address = (config.host.clone(), config.port);
        // Binding inside the call starts the call on a line that a failed
        // bind reaches, so the bind-failure test covers every line here.
        self.serve_http(TcpListener::bind(address).await?, config, pending())
            .await
    }

    /// Serves this server over Streamable HTTP on a bound listener until
    /// `shutdown` resolves, then returns once the open connections close.
    ///
    /// It logs `listening on http://<address><path>` when it starts.  The
    /// endpoint is `config`'s path, and every other path is 404.  The Host
    /// and Origin checks follow the listener's address, as
    /// [`HttpConfig`] describes; `config`'s host and port are not used.
    ///
    /// # Errors
    ///
    /// The errors of [`http_service`](Self::http_service), and
    /// [`Error::Io`] when the listener fails.
    pub async fn serve_http(
        &self,
        listener: TcpListener,
        config: HttpConfig,
        shutdown: impl Future<Output = ()> + Send + 'static,
    ) -> Result<(), Error> {
        let address = listener.local_addr()?;
        let service = self.service(&protection(&config, address.ip().is_loopback()))?;
        // Cancelling rmcp's token ends the response streams of requests in
        // flight, which graceful shutdown would otherwise wait on forever.
        let token = service.0.config.cancellation_token.clone();
        let path: Arc<str> = config.path.into();
        tracing::info!("listening on http://{address}{path}");
        let app = Router::new().fallback(move |request| endpoint(service.clone(), path, request));
        let stopped = async move {
            shutdown.await;
            token.cancel();
        };
        axum::serve(listener, app)
            .with_graceful_shutdown(stopped)
            .await?;
        Ok(())
    }
}

/// Serves `request` when its path is exactly `path`.  The comparison is
/// exact so that any configured path works, which axum's route syntax does
/// not promise.
async fn endpoint(service: HttpService, path: Arc<str>, request: Request<Body>) -> Response {
    if request.uri().path() == &*path {
        service.0.handle(request).await.into_response()
    } else {
        StatusCode::NOT_FOUND.into_response()
    }
}

#[cfg(test)]
mod tests;
