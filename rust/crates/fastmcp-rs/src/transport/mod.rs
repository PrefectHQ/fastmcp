//! Serving a server over stdio and HTTP.
//!
//! [`FastMCP::run`] serves the transport that the `FASTMCP_*` environment
//! variables select, and stdio when none is set.  [`FastMCP::run_stdio`] and
//! [`FastMCP::run_http`] choose one in code.  With the `http-server` feature,
//! [`FastMCP::http_service`] returns a [`HttpService`] to mount in an
//! existing axum or tower application.

#[cfg(feature = "http-server")]
mod http;
mod settings;

#[cfg(feature = "http-server")]
pub use http::{HttpService, LocalAddress};
pub use settings::{HttpConfig, Settings, SettingsError, Transport};

use crate::{Error, FastMCP};

impl FastMCP {
    /// Serves this server over standard input and output until the client
    /// closes standard input.
    ///
    /// # Errors
    ///
    /// Returns [`Error::MissingState`] when a component needs state that was
    /// never registered, and [`Error::Serve`] when the connection fails.
    pub async fn run_stdio(&self) -> Result<(), Error> {
        self.serve_io(tokio::io::stdin(), tokio::io::stdout()).await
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
