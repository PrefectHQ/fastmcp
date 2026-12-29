//! Serving a server over stdio and HTTP.
//!
//! [`FastMCP::run`] serves the transport that the `FASTMCP_*` environment
//! variables select, and stdio when none is set.  [`FastMCP::run_stdio`] and
//! [`FastMCP::run_http`] choose one in code.  With the `http-server` feature,
//! [`FastMCP::http_service`] returns a [`HttpService`] to mount in an
//! existing axum or tower application.  [`FastMCP::route`] adds routes
//! beside the endpoint, and [`FastMCP::server_card`] publishes a Server Card
//! at `<endpoint>/server-card`.

#[cfg(feature = "http-server")]
pub mod card;
#[cfg(feature = "http-server")]
mod http;
#[cfg(feature = "http-server")]
mod options;
mod settings;

#[cfg(feature = "http-server")]
pub use http::{HttpService, LocalAddress, Route};
#[cfg(feature = "http-server")]
pub(crate) use http::{path_problem as route_path_problem, route_key};
#[cfg(feature = "http-server")]
pub(crate) use options::HttpOptions;
pub(crate) use settings::mask_error_details_setting;
pub use settings::{HttpConfig, Settings, SettingsError, Transport};

use crate::{Error, FastMCP};

impl FastMCP {
    /// Serves this server over standard input and output until the client
    /// closes standard input.  Every [auth check](crate::auth) passes, as
    /// in Python: the spec gives stdio no bearer token, and the process at
    /// the other end is local.
    ///
    /// # Errors
    ///
    /// Returns [`Error::MissingState`] when a component needs state that was
    /// never registered, and [`Error::Serve`] when the connection fails.
    pub async fn run_stdio(&self) -> Result<(), Error> {
        let stdio = Some(crate::context::TransportKind::Stdio);
        self.serve_as(stdio, tokio::io::stdin(), tokio::io::stdout())
            .await
    }

    /// Serves this server over the transport that the `FASTMCP_*`
    /// environment variables select, as [`Settings`] describes.  Over stdio
    /// it returns when the client closes standard input; over HTTP it
    /// serves until the process receives Ctrl-C or SIGTERM, as
    /// [`run_http`](Self::run_http) does.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Settings`] when a variable cannot be read, and the
    /// errors of [`run_stdio`](Self::run_stdio) and
    /// [`run_http`](Self::run_http).
    #[cfg(feature = "http-server")]
    pub async fn run(&self) -> Result<(), Error> {
        let settings = Settings::from_env()?;
        match settings.transport {
            Transport::Stdio => self.run_stdio().await,
            Transport::Http => self.run_http(settings.http).await,
        }
    }
}
