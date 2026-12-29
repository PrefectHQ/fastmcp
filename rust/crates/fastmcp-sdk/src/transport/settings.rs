//! Settings read from code and the environment.

use std::time::Duration;

/// The bind host when neither code nor the environment sets one.
const DEFAULT_HOST: &str = "127.0.0.1";

/// The bind port when neither code nor the environment sets one.
const DEFAULT_PORT: u16 = 8000;

/// The path the MCP endpoint is served at when neither code nor the
/// environment sets one.
const DEFAULT_PATH: &str = "/mcp";

/// The largest request body the MCP endpoint reads when nothing sets a
/// limit: 4 MiB, rmcp's own default.
const DEFAULT_MAX_REQUEST_BODY_BYTES: usize = 4 * 1024 * 1024;

/// How long a shutdown waits for requests in flight when nothing sets a
/// time.
const DEFAULT_SHUTDOWN_TIMEOUT: Duration = Duration::from_secs(30);

/// A setting that could not be read.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
#[error("{variable} is {value:?}, but {expected}")]
pub struct SettingsError {
    variable: &'static str,
    value: String,
    expected: &'static str,
}

impl SettingsError {
    /// The environment variable that holds the value.
    pub fn variable(&self) -> &str {
        self.variable
    }
}

/// The transport that [`FastMCP::run`](crate::FastMCP::run) serves.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
#[non_exhaustive]
pub enum Transport {
    /// JSON-RPC over standard input and output.
    #[default]
    Stdio,
    /// Stateless Streamable HTTP.
    Http,
}

/// How the Host and Origin checks run when the configuration names a mode.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum Protection {
    /// Check every request.
    On,
    /// Check what a loopback bind or the allowlists call for, as with no
    /// setting on a loopback bind.
    Auto,
    /// Check nothing.
    Off,
}

/// Where and how to serve Streamable HTTP.
///
/// The defaults are `127.0.0.1:8000` and the path `/mcp`.  Host and Origin
/// checks are on for a connection that arrives on a loopback address, even
/// when the server binds every interface, and for any connection when an
/// allowlist is given; [`host_origin_protection`](Self::host_origin_protection)
/// turns them on or off explicitly.  The checks follow the Python
/// `FastMCP`'s rules: the loopback names `localhost`, `127.0.0.1`, and `::1`
/// and the bind host are always allowed, the allowlists add to them, and a
/// browser request from the server's own origin passes unless only origins
/// are listed.  Where Python checks nothing, on a non-loopback connection
/// with no allowlist, this server requires a request's `Origin` to have the
/// same host and port as its `Host`, because the MCP spec says a server
/// MUST validate `Origin`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct HttpConfig {
    pub(crate) host: String,
    pub(crate) port: u16,
    pub(crate) path: String,
    pub(crate) allowed_hosts: Option<Vec<String>>,
    pub(crate) allowed_origins: Option<Vec<String>>,
    pub(crate) host_origin_protection: Option<Protection>,
    pub(crate) max_request_body_bytes: usize,
    pub(crate) shutdown_timeout: Duration,
}

impl Default for HttpConfig {
    fn default() -> Self {
        Self {
            host: DEFAULT_HOST.to_owned(),
            port: DEFAULT_PORT,
            path: DEFAULT_PATH.to_owned(),
            allowed_hosts: None,
            allowed_origins: None,
            host_origin_protection: None,
            max_request_body_bytes: DEFAULT_MAX_REQUEST_BODY_BYTES,
            shutdown_timeout: DEFAULT_SHUTDOWN_TIMEOUT,
        }
    }
}

impl HttpConfig {
    /// The host to bind, such as `127.0.0.1` or `0.0.0.0`.
    #[must_use]
    pub fn host(mut self, host: impl Into<String>) -> Self {
        self.host = host.into();
        self
    }

    /// The port to bind.  Port 0 asks the operating system for a free one.
    #[must_use]
    pub fn port(mut self, port: u16) -> Self {
        self.port = port;
        self
    }

    /// The path the MCP endpoint is served at.  Every other path is 404.
    #[must_use]
    pub fn path(mut self, path: impl Into<String>) -> Self {
        self.path = path.into();
        self
    }

    /// The hosts the `Host` header may name besides the loopback names and
    /// the bind host.  A port in the header or the pattern is ignored, and
    /// `*` matches any run of characters, so `*.example.com` allows every
    /// subdomain and `*` allows any host.  Giving a list, even an empty
    /// one, turns the Host and Origin checks on.
    #[must_use]
    pub fn allowed_hosts<S: Into<String>>(mut self, hosts: impl IntoIterator<Item = S>) -> Self {
        self.allowed_hosts = Some(hosts.into_iter().map(Into::into).collect());
        self
    }

    /// The browser origins that may call the server besides its own
    /// origin, such as `https://app.example.com` or `http://localhost:*`.
    /// A missing port means the scheme's default, and `*` matches any run
    /// of characters.  Giving a list, even an empty one, turns the Origin
    /// check on.
    #[must_use]
    pub fn allowed_origins<S: Into<String>>(
        mut self,
        origins: impl IntoIterator<Item = S>,
    ) -> Self {
        self.allowed_origins = Some(origins.into_iter().map(Into::into).collect());
        self
    }

    /// The most bytes of request body that the server reads, 4 MiB by
    /// default.  The MCP endpoint answers a larger body with 413 Payload Too
    /// Large, without reading the rest.  Custom routes get the same limit
    /// for handlers that read the body with an axum extractor such as
    /// `Bytes` or `Json`, and the extractor rejects a larger body.
    #[must_use]
    pub fn max_request_body_bytes(mut self, bytes: usize) -> Self {
        self.max_request_body_bytes = bytes;
        self
    }

    /// How long [`serve_http`](crate::FastMCP::serve_http) waits, after its
    /// shutdown future resolves, for requests in flight to finish, 30
    /// seconds by default.  When the time runs out it logs a warning, cuts the
    /// open connections, which drops the handlers still running, stops the
    /// server's extensions, and returns `Ok(())` with those requests
    /// unanswered.
    #[must_use]
    pub fn shutdown_timeout(mut self, timeout: Duration) -> Self {
        self.shutdown_timeout = timeout;
        self
    }

    /// Turns the Host and Origin checks on or off, whatever the bind address
    /// and allowlists are.
    #[must_use]
    pub fn host_origin_protection(mut self, enabled: bool) -> Self {
        self.host_origin_protection = Some(if enabled {
            Protection::On
        } else {
            Protection::Off
        });
        self
    }
}

/// How to serve a server, read from `FASTMCP_*` environment variables.
///
/// | Variable | Meaning | Default |
/// | --- | --- | --- |
/// | `FASTMCP_TRANSPORT` | `stdio`, `http`, or `streamable-http` | `stdio` |
/// | `FASTMCP_HOST` | bind host | `127.0.0.1` |
/// | `FASTMCP_PORT` | bind port | `8000` |
/// | `FASTMCP_STREAMABLE_HTTP_PATH` | endpoint path | `/mcp` |
/// | `FASTMCP_HTTP_ALLOWED_HOSTS` | JSON array of hosts to allow besides the loopback names and the bind host | none |
/// | `FASTMCP_HTTP_ALLOWED_ORIGINS` | JSON array of browser origins to allow besides the server's own | none |
/// | `FASTMCP_HTTP_HOST_ORIGIN_PROTECTION` | `true`, `false`, or `auto` | `auto`: the checks that the connection and the lists call for |
///
/// An empty variable counts as unset.  `FASTMCP_MASK_ERROR_DETAILS` is not
/// here, because a server reads it when it is made, and refuses to serve
/// when it cannot read it; see
/// [`FastMCP::mask_error_details`](crate::FastMCP::mask_error_details).
#[derive(Clone, Debug, Default, PartialEq, Eq)]
#[non_exhaustive]
pub struct Settings {
    /// The transport to serve.
    pub transport: Transport,
    /// Where and how to serve HTTP, when the transport is HTTP.
    pub http: HttpConfig,
}

impl Settings {
    /// Reads the settings from the process environment.
    ///
    /// # Errors
    ///
    /// Returns a [`SettingsError`] naming the first variable whose value
    /// cannot be read.
    pub fn from_env() -> Result<Self, SettingsError> {
        Self::from_lookup(|name| std::env::var(name).ok())
    }

    /// Reads the settings from `lookup`, which returns a variable's value
    /// by name.  [`Settings::from_env`] passes the process environment.
    ///
    /// # Errors
    ///
    /// Returns a [`SettingsError`] naming the first variable whose value
    /// cannot be read.
    pub fn from_lookup(lookup: impl Fn(&str) -> Option<String>) -> Result<Self, SettingsError> {
        let var = |name: &str| lookup(name).filter(|value| !value.is_empty());
        let mut http = HttpConfig::default();
        let transport = transport(var("FASTMCP_TRANSPORT").as_deref())?;
        if let Some(host) = var("FASTMCP_HOST") {
            http.host = host;
        }
        if let Some(value) = var("FASTMCP_PORT") {
            http.port = port(value)?;
        }
        if let Some(value) = var("FASTMCP_STREAMABLE_HTTP_PATH") {
            http.path = path(value)?;
        }
        http.allowed_hosts = list(
            "FASTMCP_HTTP_ALLOWED_HOSTS",
            var("FASTMCP_HTTP_ALLOWED_HOSTS"),
        )?;
        let origins = var("FASTMCP_HTTP_ALLOWED_ORIGINS");
        http.allowed_origins = list("FASTMCP_HTTP_ALLOWED_ORIGINS", origins)?;
        let protection = var("FASTMCP_HTTP_HOST_ORIGIN_PROTECTION");
        http.host_origin_protection = protection.map(protection_mode).transpose()?;
        Ok(Self { transport, http })
    }
}

/// Whether `FASTMCP_MASK_ERROR_DETAILS` turns error masking on.  It reads a
/// boolean the way Python's settings do: `1`, `true`, `t`, `yes`, `y`, and
/// `on` are true, `0`, `false`, `f`, `no`, `n`, and `off` are false, in any
/// case, and an empty variable counts as unset.
///
/// # Errors
///
/// Returns a [`SettingsError`] when the value is none of those.
pub(crate) fn mask_error_details_setting(
    lookup: impl Fn(&str) -> Option<String>,
) -> Result<bool, SettingsError> {
    let Some(value) = lookup("FASTMCP_MASK_ERROR_DETAILS").filter(|v| !v.is_empty()) else {
        return Ok(false);
    };
    match value.to_ascii_lowercase().as_str() {
        "1" | "true" | "t" | "yes" | "y" | "on" => Ok(true),
        "0" | "false" | "f" | "no" | "n" | "off" => Ok(false),
        _ => Err(SettingsError {
            variable: "FASTMCP_MASK_ERROR_DETAILS",
            value,
            expected: "it must be true or false",
        }),
    }
}

fn transport(value: Option<&str>) -> Result<Transport, SettingsError> {
    match value {
        None | Some("stdio") => Ok(Transport::Stdio),
        Some("http" | "streamable-http") => Ok(Transport::Http),
        Some(other) => Err(SettingsError {
            variable: "FASTMCP_TRANSPORT",
            value: other.to_owned(),
            expected: "it must be stdio, http, or streamable-http",
        }),
    }
}

fn port(value: String) -> Result<u16, SettingsError> {
    value.parse().map_err(|_| SettingsError {
        variable: "FASTMCP_PORT",
        value,
        expected: "it must be a port number from 0 to 65535",
    })
}

fn path(value: String) -> Result<String, SettingsError> {
    if value.starts_with('/') {
        Ok(value)
    } else {
        Err(SettingsError {
            variable: "FASTMCP_STREAMABLE_HTTP_PATH",
            value,
            expected: "it must start with /",
        })
    }
}

fn list(
    variable: &'static str,
    value: Option<String>,
) -> Result<Option<Vec<String>>, SettingsError> {
    let Some(value) = value else { return Ok(None) };
    match serde_json::from_str(&value) {
        Ok(list) => Ok(Some(list)),
        Err(_) => Err(SettingsError {
            variable,
            value,
            expected: "it must be a JSON array of strings",
        }),
    }
}

fn protection_mode(value: String) -> Result<Protection, SettingsError> {
    match value.to_ascii_lowercase().as_str() {
        "true" => Ok(Protection::On),
        "auto" => Ok(Protection::Auto),
        "false" => Ok(Protection::Off),
        _ => Err(SettingsError {
            variable: "FASTMCP_HTTP_HOST_ORIGIN_PROTECTION",
            value,
            expected: "it must be true, false, or auto",
        }),
    }
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::{HttpConfig, Protection, Settings, Transport, mask_error_details_setting};

    fn settings(vars: &[(&str, &str)]) -> Result<Settings, String> {
        Settings::from_lookup(|name| {
            let found = vars.iter().find(|(key, _)| *key == name);
            found.map(|(_, value)| (*value).to_owned())
        })
        .map_err(|error| format!("{}: {error}", error.variable()))
    }

    fn http(config: HttpConfig) -> Settings {
        Settings {
            transport: Transport::Http,
            http: config,
        }
    }

    fn stdio(config: HttpConfig) -> Settings {
        Settings {
            transport: Transport::Stdio,
            http: config,
        }
    }

    #[rstest]
    #[case::nothing_set(&[], stdio(HttpConfig::default()))]
    #[case::empty_counts_as_unset(&[("FASTMCP_TRANSPORT", ""), ("FASTMCP_PORT", "")], stdio(HttpConfig::default()))]
    #[case::stdio(&[("FASTMCP_TRANSPORT", "stdio")], stdio(HttpConfig::default()))]
    #[case::http(&[("FASTMCP_TRANSPORT", "http")], http(HttpConfig::default()))]
    #[case::streamable_http(&[("FASTMCP_TRANSPORT", "streamable-http")], http(HttpConfig::default()))]
    #[case::host(&[("FASTMCP_HOST", "0.0.0.0")], stdio(HttpConfig::default().host("0.0.0.0")))]
    #[case::port(&[("FASTMCP_PORT", "0")], stdio(HttpConfig::default().port(0)))]
    #[case::path(&[("FASTMCP_STREAMABLE_HTTP_PATH", "/api/mcp")], stdio(HttpConfig::default().path("/api/mcp")))]
    #[case::allowed_hosts(
        &[("FASTMCP_HTTP_ALLOWED_HOSTS", r#"["example.com", "example.com:8080"]"#)],
        stdio(HttpConfig::default().allowed_hosts(["example.com", "example.com:8080"])),
    )]
    #[case::allowed_origins(
        &[("FASTMCP_HTTP_ALLOWED_ORIGINS", r#"["https://app.example.com:443"]"#)],
        stdio(HttpConfig::default().allowed_origins(["https://app.example.com:443"])),
    )]
    #[case::protection_on(
        &[("FASTMCP_HTTP_HOST_ORIGIN_PROTECTION", "true")],
        stdio(HttpConfig::default().host_origin_protection(true)),
    )]
    #[case::protection_off(
        &[("FASTMCP_HTTP_HOST_ORIGIN_PROTECTION", "FALSE")],
        stdio(HttpConfig::default().host_origin_protection(false)),
    )]
    #[case::protection_auto(
        &[("FASTMCP_HTTP_HOST_ORIGIN_PROTECTION", "auto")],
        stdio(HttpConfig { host_origin_protection: Some(Protection::Auto), ..HttpConfig::default() }),
    )]
    #[case::empty_list(
        &[("FASTMCP_HTTP_ALLOWED_HOSTS", "[]")],
        stdio(HttpConfig::default().allowed_hosts(Vec::<String>::new())),
    )]
    fn variables_set_the_settings(#[case] vars: &[(&str, &str)], #[case] expected: Settings) {
        assert_eq!(settings(vars), Ok(expected));
    }

    #[rstest]
    #[case::transport(
        ("FASTMCP_TRANSPORT", "sse"),
        r#"FASTMCP_TRANSPORT: FASTMCP_TRANSPORT is "sse", but it must be stdio, http, or streamable-http"#,
    )]
    #[case::port_not_a_number(
        ("FASTMCP_PORT", "http"),
        r#"FASTMCP_PORT: FASTMCP_PORT is "http", but it must be a port number from 0 to 65535"#,
    )]
    #[case::port_too_large(
        ("FASTMCP_PORT", "65536"),
        r#"FASTMCP_PORT: FASTMCP_PORT is "65536", but it must be a port number from 0 to 65535"#,
    )]
    #[case::path(
        ("FASTMCP_STREAMABLE_HTTP_PATH", "mcp"),
        r#"FASTMCP_STREAMABLE_HTTP_PATH: FASTMCP_STREAMABLE_HTTP_PATH is "mcp", but it must start with /"#,
    )]
    #[case::allowed_hosts_malformed(
        ("FASTMCP_HTTP_ALLOWED_HOSTS", "example.com"),
        r#"FASTMCP_HTTP_ALLOWED_HOSTS: FASTMCP_HTTP_ALLOWED_HOSTS is "example.com", but it must be a JSON array of strings"#,
    )]
    #[case::allowed_origins_not_strings(
        ("FASTMCP_HTTP_ALLOWED_ORIGINS", "[1]"),
        r#"FASTMCP_HTTP_ALLOWED_ORIGINS: FASTMCP_HTTP_ALLOWED_ORIGINS is "[1]", but it must be a JSON array of strings"#,
    )]
    #[case::protection(
        ("FASTMCP_HTTP_HOST_ORIGIN_PROTECTION", "strict"),
        r#"FASTMCP_HTTP_HOST_ORIGIN_PROTECTION: FASTMCP_HTTP_HOST_ORIGIN_PROTECTION is "strict", but it must be true, false, or auto"#,
    )]
    fn malformed_variables_are_errors(#[case] var: (&str, &str), #[case] expected: &str) {
        assert_eq!(settings(&[var]), Err(expected.to_owned()));
    }

    fn masked(value: Option<&str>) -> Result<bool, String> {
        mask_error_details_setting(|name| {
            assert_eq!(name, "FASTMCP_MASK_ERROR_DETAILS");
            value.map(str::to_owned)
        })
        .map_err(|error| error.to_string())
    }

    #[rstest]
    #[case::unset(None, false)]
    #[case::empty(Some(""), false)]
    #[case::true_word(Some("true"), true)]
    #[case::shouting(Some("TRUE"), true)]
    #[case::one(Some("1"), true)]
    #[case::yes(Some("yes"), true)]
    #[case::on(Some("on"), true)]
    #[case::t(Some("t"), true)]
    #[case::y(Some("y"), true)]
    #[case::false_word(Some("false"), false)]
    #[case::zero(Some("0"), false)]
    #[case::no(Some("no"), false)]
    #[case::off(Some("off"), false)]
    #[case::f(Some("f"), false)]
    #[case::n(Some("n"), false)]
    fn the_mask_variable_reads_a_boolean_as_python_does(
        #[case] value: Option<&str>,
        #[case] expected: bool,
    ) {
        assert_eq!(masked(value), Ok(expected));
    }

    #[test]
    fn a_mask_value_that_is_not_a_boolean_is_an_error() {
        assert_eq!(
            masked(Some("maybe")),
            Err(
                r#"FASTMCP_MASK_ERROR_DETAILS is "maybe", but it must be true or false"#.to_owned()
            )
        );
    }
}
