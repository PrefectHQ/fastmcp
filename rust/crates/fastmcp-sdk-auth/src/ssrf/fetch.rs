//! The fetch itself: validating the URL, pinning its addresses, and
//! reading the response within its limits.

use std::{
    error::Error as StdError,
    fmt,
    future::Future,
    io,
    net::{IpAddr, SocketAddr},
    pin::Pin,
    sync::Arc,
    time::Duration,
};

use http::{HeaderMap, header};
use reqwest::{
    Url,
    dns::{Addrs, Name, Resolve, Resolving},
    redirect::Policy,
};

use super::{Error, is_allowed};

/// The defaults of Python's `ssrf_safe_fetch`.
const DEFAULT_MAX_SIZE: usize = 5120;

/// The most header fields a response may have.
const MAX_HEADERS: usize = 100;
const DEFAULT_TIMEOUT: Duration = Duration::from_secs(10);
const DEFAULT_OVERALL_TIMEOUT: Duration = Duration::from_secs(30);

/// The setting that hands DNS and egress to an outbound proxy, as Python
/// `FastMCP`'s settings name it.
const TRUST_PROXY: &str = "FASTMCP_SSRF_TRUST_PROXY";

/// The variables a proxy-trust fetch reads its proxy from, in the order
/// Python's `_configured_proxy_url` reads them.
const PROXY_VARIABLES: [&str; 4] = ["HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"];

type Lookup = Arc<
    dyn Fn(String, u16) -> Pin<Box<dyn Future<Output = io::Result<Vec<IpAddr>>> + Send>>
        + Send
        + Sync,
>;
type Allow = Arc<dyn Fn(IpAddr) -> bool + Send + Sync>;
type Env = Arc<dyn Fn(&str) -> Option<String> + Send + Sync>;

/// What the tests replace so that a fetch reaches a local TLS server: the
/// DNS lookup, the address check, extra trusted roots, and the environment.
/// Each is `None` or empty outside the tests.
#[derive(Clone, Default)]
pub(crate) struct Hooks {
    pub(crate) lookup: Option<Lookup>,
    pub(crate) allow: Option<Allow>,
    pub(crate) roots: Vec<reqwest::Certificate>,
    pub(crate) env: Option<Env>,
}

impl fmt::Debug for Hooks {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Hooks").finish_non_exhaustive()
    }
}

fn allowed(allow: Option<&Allow>, ip: IpAddr) -> bool {
    allow.map_or_else(|| is_allowed(ip), |allow| allow(ip))
}

/// Fetches `https` URLs that come from outside the server, such as a JWKS
/// URI or a client metadata document URL, and refuses any whose host
/// resolves to an address [`is_allowed`] refuses.  It connects only to the
/// addresses it checked, follows no redirects, and uses no proxy unless
/// `FASTMCP_SSRF_TRUST_PROXY` hands DNS and egress to one; the
/// [module](super) describes the rules.
///
/// The defaults are those of Python's `ssrf_safe_fetch`: a 5,120-byte
/// body, 10 seconds for each connect and read, and 30 seconds for the
/// whole fetch.
#[derive(Clone, Debug)]
pub struct Fetcher {
    max_size: usize,
    timeout: Duration,
    overall_timeout: Duration,
    require_path: bool,
    gate: Option<Arc<dyn ConnectGate>>,
    pub(crate) hooks: Hooks,
}

/// Decides whether a fetch may connect, once its host has resolved and
/// every address passed [`is_allowed`], and before the connection opens.
/// It sees the addresses the fetch will dial, which a host name does not
/// tell: many names can point at one server.  A gate that caps the
/// fetches running against each address keeps slow servers from holding
/// every fetch a caller allows.
///
/// A fetch through a trusted proxy (`FASTMCP_SSRF_TRUST_PROXY`) resolves
/// nothing, so the gate does not see it.
pub trait ConnectGate: fmt::Debug + Send + Sync {
    /// Admits a fetch that will connect to one of `addrs`, with a value
    /// the fetch holds until it ends, as a slot to release on drop, or
    /// refuses it with a message that the fetch returns as
    /// [`Error::Limited`].
    ///
    /// # Errors
    ///
    /// The message to refuse the fetch with.
    fn admit(&self, addrs: &[IpAddr]) -> Result<Box<dyn Send>, String>;
}

impl Default for Fetcher {
    fn default() -> Self {
        Self {
            max_size: DEFAULT_MAX_SIZE,
            timeout: DEFAULT_TIMEOUT,
            overall_timeout: DEFAULT_OVERALL_TIMEOUT,
            require_path: false,
            gate: None,
            hooks: Hooks::default(),
        }
    }
}

/// A response that [`Fetcher::fetch_response`] accepted.
#[derive(Clone, Debug, PartialEq, Eq)]
#[non_exhaustive]
pub struct Response {
    /// One of the statuses the fetch was asked to accept.
    pub status: u16,
    /// The response headers.
    pub headers: HeaderMap,
    /// The whole body, at most the fetcher's size cap.
    pub body: Vec<u8>,
}

/// A URL that passed the checks, with where its connection may go.
struct Target {
    url: Url,
    route: Route,
}

enum Route {
    /// Connect only to these checked addresses.
    Pinned(Vec<IpAddr>),
    /// Send the request through this trusted proxy.
    Proxy(Url),
}

impl Fetcher {
    /// A fetcher with Python's defaults.
    pub fn new() -> Self {
        Self::default()
    }

    /// The largest body, in bytes, that a fetch returns.
    #[must_use]
    pub fn max_size(mut self, bytes: usize) -> Self {
        self.max_size = bytes;
        self
    }

    /// How long each connect, TLS handshake, and read may take.
    #[must_use]
    pub fn timeout(mut self, timeout: Duration) -> Self {
        self.timeout = timeout;
        self
    }

    /// How long the whole fetch may take, DNS included.
    #[must_use]
    pub fn overall_timeout(mut self, timeout: Duration) -> Self {
        self.overall_timeout = timeout;
        self
    }

    /// Refuses a URL whose path is empty or `/`, as a client ID metadata
    /// document URL must have a path.
    #[must_use]
    pub fn require_path(mut self, require: bool) -> Self {
        self.require_path = require;
        self
    }

    /// Asks `gate` before each fetch connects; the [`ConnectGate`] says
    /// when.
    #[must_use]
    pub fn connect_gate(mut self, gate: Arc<dyn ConnectGate>) -> Self {
        self.gate = Some(gate);
        self
    }

    /// Sends a GET to `url` and returns the body of a 200 response.
    ///
    /// # Errors
    ///
    /// [`Error::Unsafe`] when the URL or its addresses are refused, and
    /// [`Error::Fetch`] when the fetch fails or answers with another
    /// status.
    pub async fn fetch(&self, url: &str) -> Result<Vec<u8>, Error> {
        let response = self.fetch_response(url, &HeaderMap::new(), &[]).await?;
        Ok(response.body)
    }

    /// Sends a GET to `url` with `headers` and returns the response when
    /// its status is one of `statuses`, or 200 when `statuses` is empty.  A
    /// `Host` header in `headers` is dropped: the request goes to the URL's
    /// host.
    ///
    /// # Errors
    ///
    /// The errors of [`fetch`](Self::fetch).
    pub async fn fetch_response(
        &self,
        url: &str,
        headers: &HeaderMap,
        statuses: &[u16],
    ) -> Result<Response, Error> {
        let statuses = if statuses.is_empty() {
            &[200]
        } else {
            statuses
        };
        let fetch = self.run(url, headers, statuses);
        match tokio::time::timeout(self.overall_timeout, fetch).await {
            Ok(result) => result,
            Err(_) => Err(Error::Fetch(format!("Overall timeout exceeded: {url}"))),
        }
    }

    async fn run(
        &self,
        raw: &str,
        headers: &HeaderMap,
        statuses: &[u16],
    ) -> Result<Response, Error> {
        let target = self.target(raw).await?;
        // Held until the fetch returns, body read included.
        let _admitted = self.admit(&target.route)?;
        let client = self.client(target.route).map_err(failed(raw))?;
        let mut request = client.get(target.url);
        for (name, value) in headers.iter().filter(|(name, _)| *name != header::HOST) {
            request = request.header(name, value);
        }
        let mut response = request.send().await.map_err(failed(raw))?;
        let status = response.status().as_u16();
        if !statuses.contains(&status) {
            return Err(Error::Fetch(format!("HTTP {status} fetching {raw}")));
        }
        let length = response.headers().get(header::CONTENT_LENGTH);
        let length = length.and_then(|value| value.to_str().ok()?.parse::<u64>().ok());
        let cap = u64::try_from(self.max_size).unwrap_or(u64::MAX);
        if let Some(length) = length.filter(|length| *length > cap) {
            let max = self.max_size;
            return Err(Error::Fetch(format!(
                "Response too large: {length} bytes (max {max})"
            )));
        }
        let mut body = Vec::new();
        while let Some(chunk) = response.chunk().await.map_err(failed(raw))? {
            if body.len() + chunk.len() > self.max_size {
                let max = self.max_size;
                return Err(Error::Fetch(format!(
                    "Response too large: exceeded {max} bytes"
                )));
            }
            body.extend_from_slice(&chunk);
        }
        Ok(Response {
            status,
            headers: response.headers().clone(),
            body,
        })
    }

    /// The connect gate's admission of a fetch that will dial `route`.
    fn admit(&self, route: &Route) -> Result<Option<Box<dyn Send>>, Error> {
        match (&self.gate, route) {
            (Some(gate), Route::Pinned(addrs)) => {
                gate.admit(addrs).map(Some).map_err(Error::Limited)
            }
            _ => Ok(None),
        }
    }

    /// Checks `raw` in the order Python's `validate_url` does, so a URL with
    /// two faults reports the same one in both, and finds where its
    /// connection may go.
    async fn target(&self, raw: &str) -> Result<Target, Error> {
        let unsafe_url = |message: String| Error::Unsafe(message);
        let mut url =
            Url::parse(raw).map_err(|error| unsafe_url(format!("Invalid URL: {error}")))?;
        if url.port() == Some(0) {
            return Err(unsafe_url("Invalid URL: port 0 is not valid".to_owned()));
        }
        if url.scheme() != "https" {
            return Err(unsafe_url(format!(
                "URL must use HTTPS, got: {}",
                url.scheme()
            )));
        }
        // The URL parser reads `https:///path` as the host `path`, where
        // Python sees no host at all, so the raw text decides.
        let Some(host) = url.host_str().filter(|_| names_authority(raw)) else {
            return Err(unsafe_url("URL must have a host".to_owned()));
        };
        let host = host.to_owned();
        if self.require_path && url.path() == "/" {
            return Err(unsafe_url("URL must have a non-root path".to_owned()));
        }
        // An IP literal reaches the client unresolved, so it is checked as
        // the address it names.  The parser writes IPv6 in brackets.
        let literal = host.trim_start_matches('[').trim_end_matches(']');
        let literal = literal.parse::<IpAddr>().ok();
        let port = url.port_or_known_default().unwrap_or(443);
        // Python requests the URL without its user info, so a password in
        // the URL never becomes an Authorization header.
        let _ = url.set_username("");
        let _ = url.set_password(None);
        url.set_fragment(None);
        if self.trust_proxy()? {
            let proxy = self.proxy(&host)?;
            return Ok(Target {
                url,
                route: Route::Proxy(proxy),
            });
        }
        let addrs = match literal {
            Some(ip) => vec![ip],
            None => self.lookup(&host, port).await?,
        };
        let allow = self.hooks.allow.as_ref();
        let blocked: Vec<String> = addrs
            .iter()
            .filter(|ip| !allowed(allow, **ip))
            .map(|ip| format!("'{ip}'"))
            .collect();
        if !blocked.is_empty() {
            return Err(unsafe_url(format!(
                "URL resolves to blocked IP address(es): [{}]. Private, loopback, link-local, and reserved IPs are not allowed.",
                blocked.join(", ")
            )));
        }
        Ok(Target {
            url,
            route: Route::Pinned(addrs),
        })
    }

    /// Resolves `host` and returns its addresses in resolver order, with
    /// IPv4-mapped answers written as IPv4, as Python's `getaddrinfo`
    /// writes them, and without duplicates.
    async fn lookup(&self, host: &str, port: u16) -> Result<Vec<IpAddr>, Error> {
        let found = match &self.hooks.lookup {
            Some(lookup) => lookup(host.to_owned(), port).await,
            None => system_lookup(host, port).await,
        };
        let found = found
            .map_err(|error| Error::Unsafe(format!("DNS resolution failed for {host}: {error}")))?;
        let mut addrs: Vec<IpAddr> = Vec::new();
        for ip in found.into_iter().map(|ip| ip.to_canonical()) {
            if !addrs.contains(&ip) {
                addrs.push(ip);
            }
        }
        if addrs.is_empty() {
            return Err(Error::Unsafe(format!(
                "DNS resolution returned no addresses for {host}"
            )));
        }
        Ok(addrs)
    }

    fn env(&self, name: &str) -> Option<String> {
        let value = match &self.hooks.env {
            Some(env) => env(name),
            None => std::env::var(name).ok(),
        };
        value.filter(|value| !value.is_empty())
    }

    /// Reads `FASTMCP_SSRF_TRUST_PROXY` with the spellings pydantic accepts
    /// for a bool.  Python refuses to start on any other value; a fetch
    /// refuses instead, since guessing either way could send a request the
    /// operator did not intend.
    fn trust_proxy(&self) -> Result<bool, Error> {
        let value = self.env(TRUST_PROXY).unwrap_or_default();
        match value.to_ascii_lowercase().as_str() {
            "" | "0" | "off" | "f" | "false" | "n" | "no" => Ok(false),
            "1" | "on" | "t" | "true" | "y" | "yes" => Ok(true),
            _ => Err(Error::Unsafe(format!(
                "Invalid {TRUST_PROXY} value {value:?}: use true or false"
            ))),
        }
    }

    /// The proxy a proxy-trust fetch goes through.  It never consults
    /// `NO_PROXY`: a host left out of the proxy would be fetched direct
    /// with the address check already skipped.
    fn proxy(&self, host: &str) -> Result<Url, Error> {
        let Some((name, value)) = PROXY_VARIABLES
            .iter()
            .find_map(|name| Some((*name, self.env(name)?)))
        else {
            return Err(Error::Unsafe(format!(
                "{TRUST_PROXY} is enabled but no HTTPS_PROXY/ALL_PROXY is configured, so the request to {host} would go direct with SSRF protection disabled. Set HTTPS_PROXY (or ALL_PROXY) to the trusted proxy, or unset {TRUST_PROXY} to restore DNS/IP validation."
            )));
        };
        // The value can hold the proxy's credentials, so the message names
        // the variable and leaves the value out.  reqwest is built without
        // SOCKS support, so only http and https proxies can be used.
        let proxy = Url::parse(&value).ok();
        proxy
            .filter(|proxy| matches!(proxy.scheme(), "http" | "https") && proxy.has_host())
            .ok_or_else(|| {
                Error::Unsafe(format!(
                    "Invalid proxy URL in {name}: it must be an http or https URL"
                ))
            })
    }

    /// A client for one fetch.  It keeps no connections, speaks HTTP/1.1
    /// only, as httpx does by default, and reads no proxy settings from the
    /// environment.
    fn client(&self, route: Route) -> Result<reqwest::Client, reqwest::Error> {
        let builder = reqwest::Client::builder()
            .no_proxy()
            .redirect(Policy::none())
            .https_only(true)
            .http1_only()
            // Bounds the response head as max_size bounds the body: at most
            // this many header fields, and hyper refuses a head larger than
            // its 400 KiB read buffer.
            .http1_max_headers(MAX_HEADERS)
            .pool_max_idle_per_host(0)
            .connect_timeout(self.timeout)
            .read_timeout(self.timeout)
            .tls_certs_merge(self.hooks.roots.clone());
        let builder = match route {
            Route::Pinned(addrs) => builder.dns_resolver(Pinned {
                addrs,
                allow: self.hooks.allow.clone(),
            }),
            Route::Proxy(proxy) => builder.proxy(reqwest::Proxy::all(proxy)?),
        };
        builder.build()
    }
}

async fn system_lookup(host: &str, port: u16) -> io::Result<Vec<IpAddr>> {
    let found = tokio::net::lookup_host((host, port)).await?;
    Ok(found.map(|addr| addr.ip()).collect())
}

/// Whether `raw` names an authority after its scheme, as Python's
/// `urlparse` requires for a netloc: `https://host`, not `https:host` or
/// `https:///path`.
fn names_authority(raw: &str) -> bool {
    let rest = raw.split_once(':').map_or("", |(_, rest)| rest);
    rest.strip_prefix("//")
        .is_some_and(|rest| !rest.is_empty() && !rest.starts_with(['/', '?', '#']))
}

/// The resolver a pinned fetch connects through.  The client asks it for
/// the URL's host, and it answers with the addresses that were already
/// resolved and checked, checking each again, so no second DNS answer is
/// ever used.
struct Pinned {
    addrs: Vec<IpAddr>,
    allow: Option<Allow>,
}

impl Resolve for Pinned {
    fn resolve(&self, _: Name) -> Resolving {
        let refused = self
            .addrs
            .iter()
            .find(|ip| !allowed(self.allow.as_ref(), **ip));
        let result: Result<Addrs, Box<dyn StdError + Send + Sync>> = if let Some(ip) = refused {
            Err(Box::new(Refused(format!(
                "Dialed address is not allowed: {ip}"
            ))))
        } else {
            let addrs = self.addrs.clone().into_iter();
            Ok(Box::new(addrs.map(|ip| SocketAddr::new(ip, 0))))
        };
        Box::pin(std::future::ready(result))
    }
}

/// The error [`Pinned`] fails a connection with, which [`failed`] finds in
/// the client's error and reports as [`Error::Unsafe`].
#[derive(Debug, thiserror::Error)]
#[error("{0}")]
struct Refused(String);

/// Maps a client error for the fetch of `raw` to the error Python reports.
fn failed(raw: &str) -> impl FnOnce(reqwest::Error) -> Error + '_ {
    move |error| {
        let mut causes = Vec::new();
        let mut source: Option<&(dyn StdError + 'static)> = Some(&error);
        while let Some(cause) = source {
            if let Some(refused) = cause.downcast_ref::<Refused>() {
                return Error::Unsafe(refused.0.clone());
            }
            causes.push(cause.to_string());
            source = cause.source();
        }
        if error.is_timeout() {
            return Error::Fetch(format!("Timeout fetching {raw}"));
        }
        Error::Fetch(format!("Error fetching {raw}: {}", causes.join(": ")))
    }
}

#[cfg(test)]
mod tests;
