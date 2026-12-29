//! Connecting to a server over Streamable HTTP, and the settings that URL
//! targets take: a bearer token, custom headers, rmcp's transport
//! configuration, and, with `client-auth`, rmcp's OAuth client.

use std::collections::HashMap;

use http::{HeaderName, HeaderValue};
use rmcp::transport::{
    StreamableHttpClientTransport, streamable_http_client::StreamableHttpClientTransportConfig,
};

use super::{ClientBuilder, ClientError, ConnectOptions, ConnectTarget, Connection};

/// The headers the protocol and the transport own: `Accept`, `Content-Type`,
/// `Last-Event-Id`, and every name that starts with `Mcp-`.  A setting that
/// names one is refused, because the transport would otherwise send a
/// request the server cannot read as MCP.
fn is_protocol_header(name: &HeaderName) -> bool {
    let name = name.as_str();
    matches!(name, "accept" | "content-type" | "last-event-id") || name.starts_with("mcp-")
}

/// What the builder collects for a URL target.  A setting that is not valid
/// is remembered, and reported when the client connects.
#[derive(Default)]
pub(crate) struct HttpOptions {
    config: Option<StreamableHttpClientTransportConfig>,
    bearer_token: Option<String>,
    headers: HashMap<HeaderName, HeaderValue>,
    invalid: Option<String>,
    #[cfg(feature = "client-auth")]
    /// Boxed because the manager is large, and the options move through
    /// every connect future.
    oauth: Option<Box<rmcp::transport::auth::AuthorizationManager>>,
}

// Written by hand so that a token or a header value never reaches a log.
impl std::fmt::Debug for HttpOptions {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("HttpOptions")
            .field("config", &self.config.is_some())
            .field("bearer_token", &self.bearer_token.is_some())
            .field("headers", &self.headers.keys().collect::<Vec<_>>())
            .field("invalid", &self.invalid)
            .finish_non_exhaustive()
    }
}

impl HttpOptions {
    fn refuse(&mut self, message: String) {
        self.invalid.get_or_insert(message);
    }

    fn header(&mut self, name: &str, value: &str) {
        let Ok(name) = HeaderName::try_from(name) else {
            return self.refuse(format!("{name:?} is not a header name"));
        };
        if is_protocol_header(&name) {
            return self.refuse(format!("the protocol owns the {name} header"));
        }
        let Ok(value) = HeaderValue::try_from(value) else {
            return self.refuse(format!("the value of the {name} header is not valid"));
        };
        self.headers.insert(name, value);
    }

    /// The transport configuration for the endpoint at `uri`.  `oauth` says
    /// that an OAuth client will send the credential.
    fn config(
        self,
        uri: String,
        oauth: bool,
    ) -> Result<StreamableHttpClientTransportConfig, ClientError> {
        if let Some(message) = self.invalid {
            return Err(ClientError::Config(message));
        }
        let mut config = self.config.unwrap_or_default();
        config.uri = uri.into();
        config.custom_headers.extend(self.headers);
        if let Some(token) = self.bearer_token {
            config.auth_header = Some(token);
        }
        let credentials = [
            config.auth_header.is_some(),
            config
                .custom_headers
                .contains_key(&http::header::AUTHORIZATION),
            oauth,
        ];
        if credentials.into_iter().filter(|sent| *sent).count() > 1 {
            return Err(ClientError::Config(
                "send one credential: a bearer_token or auth_header, an Authorization header, or oauth"
                    .to_owned(),
            ));
        }
        Ok(config)
    }
}

impl ClientBuilder {
    /// Sends `Authorization: Bearer <token>` with every request to the
    /// server's URL.  The transport follows only same-origin redirects, so
    /// the token never goes to another origin.  For a token that expires or
    /// comes from a flow, use [`oauth`](Self::oauth).
    #[must_use]
    pub fn bearer_token(mut self, token: impl Into<String>) -> Self {
        self.http.bearer_token = Some(token.into());
        self
    }

    /// Sends a header with every request to the server's URL.  Like the
    /// bearer token, it goes only to the server's own origin.  The protocol
    /// owns `Accept`, `Content-Type`, `Last-Event-Id`, and every `Mcp-`
    /// header; naming one makes [`connect`](Self::connect) return
    /// [`ClientError::Config`], as does a name or value that is not a valid
    /// header.
    #[must_use]
    pub fn header(mut self, name: &str, value: &str) -> Self {
        self.http.header(name, value);
        self
    }

    /// Starts from rmcp's transport configuration, for its retry policy,
    /// size limits, and other settings.  The URL of the target replaces the
    /// configuration's `uri`, and [`bearer_token`](Self::bearer_token) and
    /// [`header`](Self::header) add to its `auth_header` and
    /// `custom_headers`.
    #[must_use]
    pub fn http_config(mut self, config: StreamableHttpClientTransportConfig) -> Self {
        self.http.config = Some(config);
        self
    }

    /// Authorizes with rmcp's OAuth client, which asks `manager` for a token
    /// on each request and refreshes it when the server rejects it.
    /// fastmcp-sdk runs no OAuth flow of its own: build and authorize the
    /// manager with [`oauth`](crate::client::oauth) as rmcp documents.  It
    /// cannot be combined with another credential, such as
    /// [`bearer_token`](Self::bearer_token).
    ///
    /// The client sends requests with an HTTP client that follows only
    /// same-origin redirects that keep the method, so the custom headers
    /// and the request never go to another origin.
    #[cfg(feature = "client-auth")]
    #[must_use]
    pub fn oauth(mut self, manager: rmcp::transport::auth::AuthorizationManager) -> Self {
        self.http.oauth = Some(Box::new(manager));
        self
    }
}

/// Connects to the MCP endpoint at an `http://` or `https://` URL.  Any
/// other string is [`ClientError::UnsupportedTarget`].
impl ConnectTarget for &str {
    async fn connect(self, options: ConnectOptions) -> Result<Connection, ClientError> {
        self.to_owned().connect(options).await
    }
}

/// Connects to the MCP endpoint at an `http://` or `https://` URL.  Any
/// other string is [`ClientError::UnsupportedTarget`].
impl ConnectTarget for String {
    async fn connect(self, mut options: ConnectOptions) -> Result<Connection, ClientError> {
        if !is_http_url(&self) {
            return Err(ClientError::UnsupportedTarget(self));
        }
        #[cfg(feature = "client-auth")]
        if let Some(manager) = options.http.oauth.take() {
            return connect_with_oauth(manager, self, options).await;
        }
        let config = std::mem::take(&mut options.http).config(self, false)?;
        let transport = StreamableHttpClientTransport::from_config(config);
        Connection::over(transport, options).await
    }
}

#[cfg(feature = "client-auth")]
async fn connect_with_oauth(
    manager: Box<rmcp::transport::auth::AuthorizationManager>,
    uri: String,
    mut options: ConnectOptions,
) -> Result<Connection, ClientError> {
    let config = std::mem::take(&mut options.http).config(uri, true)?;
    let client = rmcp::transport::auth::AuthClient::new(same_origin_client()?, *manager);
    let transport = StreamableHttpClientTransport::with_client(client, config);
    Connection::over(transport, options).await
}

/// An HTTP client that follows a redirect only to the same origin and only
/// when the status keeps the method and body.  Any other redirect is
/// returned to the caller as the response, so the request, with the custom
/// headers that rmcp adds, is never replayed to another origin.
#[cfg(feature = "client-auth")]
fn same_origin_client() -> Result<reqwest::Client, ClientError> {
    use reqwest::{StatusCode, redirect::Policy};

    let policy = Policy::custom(|attempt| {
        let keeps_body = matches!(
            attempt.status(),
            StatusCode::TEMPORARY_REDIRECT | StatusCode::PERMANENT_REDIRECT
        );
        let first = attempt.previous().first();
        let same_origin = first.is_some_and(|url| url.origin() == attempt.url().origin());
        if keeps_body && same_origin && attempt.previous().len() <= 10 {
            attempt.follow()
        } else {
            attempt.stop()
        }
    });
    let client = reqwest::Client::builder().redirect(policy).build();
    client.map_err(super::connect_error)
}

fn is_http_url(target: &str) -> bool {
    let target = target.to_ascii_lowercase();
    target.starts_with("http://") || target.starts_with("https://")
}

#[cfg(test)]
mod tests {
    use std::sync::{
        Arc,
        atomic::{AtomicUsize, Ordering},
    };

    use axum::{Router, response::Redirect, routing::any};
    use rmcp::transport::streamable_http_client::StreamableHttpClientTransportConfig;
    use rstest::rstest;
    use schemars::JsonSchema;
    use serde::Deserialize;
    use serde_json::json;
    use tokio::{
        io::{AsyncReadExt, AsyncWriteExt},
        net::TcpListener,
        sync::oneshot,
        task::JoinHandle,
    };

    use crate::{
        Context, Error, FastMCP,
        client::{Client, ClientBuilder, ClientError},
        tools::Tool,
        transport::HttpConfig,
    };

    #[derive(Deserialize, JsonSchema)]
    struct Empty {}

    /// A server with one tool, which returns the HTTP headers of its request.
    fn echoing_headers() -> FastMCP {
        let headers = Tool::new("headers", |ctx: Context, _: Empty| async move {
            let headers = ctx.snapshot().http_headers.unwrap_or_default();
            json!(headers).to_string()
        });
        FastMCP::new("echo").tool(headers)
    }

    /// A server running on a free port, which stops when the test ends it.
    struct Served {
        url: String,
        stop: oneshot::Sender<()>,
        task: JoinHandle<Result<(), Error>>,
    }

    async fn serve(server: FastMCP) -> Served {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let url = format!("http://{}/mcp", listener.local_addr().unwrap());
        let (stop, stopped) = oneshot::channel::<()>();
        let task = tokio::spawn(async move {
            let shutdown = async move { drop(stopped.await) };
            server
                .serve_http(listener, HttpConfig::default(), shutdown)
                .await
        });
        Served { url, stop, task }
    }

    impl Served {
        async fn stop(self) {
            self.stop.send(()).unwrap();
            self.task.await.unwrap().unwrap();
        }
    }

    /// The header the server saw under `name`, from a call to `headers`.
    async fn header_seen(client: &Client, name: &str) -> Option<String> {
        let result = client.call_tool("headers", json!({})).await.unwrap();
        let headers: Vec<(String, String)> = serde_json::from_str(result.text().unwrap()).unwrap();
        headers
            .into_iter()
            .find(|(seen, _)| seen == name)
            .map(|(_, value)| value)
    }

    #[cfg(feature = "proxy")]
    #[tokio::test]
    async fn proxy_url_uses_the_current_requests_headers_and_fixed_overrides() {
        let backend = serve(echoing_headers()).await;
        let target = crate::proxy::ProxyUrl::new(&backend.url).header("X-Team", "east");
        let gateway = serve(crate::create_proxy(target)).await;
        let alice = Client::builder()
            .header("X-Team", "west")
            .header("X-Tenant", "alice")
            .connect(&*gateway.url)
            .await
            .unwrap();
        let bob = Client::builder()
            .header("X-Tenant", "bob")
            .connect(&*gateway.url)
            .await
            .unwrap();
        assert_eq!(header_seen(&alice, "x-team").await.as_deref(), Some("east"));
        assert_eq!(header_seen(&bob, "x-tenant").await.as_deref(), Some("bob"));
        assert_eq!(
            header_seen(&alice, "x-tenant").await.as_deref(),
            Some("alice")
        );
        alice.close().await.unwrap();
        bob.close().await.unwrap();
        gateway.stop().await;
        backend.stop().await;
    }

    #[tokio::test]
    async fn a_bearer_token_and_headers_go_with_every_request() {
        let served = serve(echoing_headers()).await;
        let client = Client::builder()
            .bearer_token("s3cret")
            .header("X-Team", "core")
            .connect(served.url.as_str())
            .await
            .unwrap();

        let seen = (
            header_seen(&client, "authorization").await,
            header_seen(&client, "x-team").await,
        );

        assert_eq!(
            seen,
            (Some("Bearer s3cret".to_owned()), Some("core".to_owned()))
        );
        client.close().await.unwrap();
        served.stop().await;
    }

    #[tokio::test]
    async fn the_transport_configuration_is_the_base_of_the_settings() {
        let served = serve(echoing_headers()).await;
        let mut config = StreamableHttpClientTransportConfig::with_uri("http://unused.invalid/mcp");
        config
            .custom_headers
            .insert("x-from-config".parse().unwrap(), "yes".parse().unwrap());
        let client = Client::builder()
            .http_config(config)
            .header("X-Added", "also")
            .connect(served.url.as_str())
            .await
            .unwrap();

        let seen = (
            header_seen(&client, "x-from-config").await,
            header_seen(&client, "x-added").await,
        );

        assert_eq!(seen, (Some("yes".to_owned()), Some("also".to_owned())));
        client.close().await.unwrap();
        served.stop().await;
    }

    fn auth_header_config() -> StreamableHttpClientTransportConfig {
        let mut config = StreamableHttpClientTransportConfig::default();
        config.auth_header = Some("from-config".to_owned());
        config
    }

    /// Connecting to a port that nothing listens on, which gets as far as the
    /// settings and no further.
    const NOWHERE: &str = "http://127.0.0.1:1/mcp";

    #[rstest]
    #[case::accept(Client::builder().header("Accept", "text/plain"), "the protocol owns the accept header")]
    #[case::content_type(Client::builder().header("content-type", "text/plain"), "the protocol owns the content-type header")]
    #[case::method(Client::builder().header("Mcp-Method", "x"), "the protocol owns the mcp-method header")]
    #[case::protocol_version(Client::builder().header("MCP-Protocol-Version", "1"), "the protocol owns the mcp-protocol-version header")]
    #[case::last_event_id(Client::builder().header("Last-Event-ID", "1"), "the protocol owns the last-event-id header")]
    #[case::a_bad_name(Client::builder().header("not a name", "x"), "\"not a name\" is not a header name")]
    #[case::a_bad_value(Client::builder().header("X-A", "a\nb"), "the value of the x-a header is not valid")]
    #[case::an_authorization_header_and_an_auth_header(
        Client::builder().http_config(auth_header_config()).header("Authorization", "Basic x"),
        "send one credential: a bearer_token or auth_header, an Authorization header, or oauth"
    )]
    #[case::two_authorizations(
        Client::builder().bearer_token("t").header("Authorization", "Basic x"),
        "send one credential: a bearer_token or auth_header, an Authorization header, or oauth"
    )]
    #[tokio::test]
    async fn settings_that_cannot_work_fail_at_connect(
        #[case] builder: ClientBuilder,
        #[case] message: &str,
    ) {
        let error = builder.connect(NOWHERE).await.unwrap_err();

        assert_eq!(
            error.to_string(),
            format!("invalid client settings: {message}")
        );
    }

    #[tokio::test]
    async fn a_string_that_is_not_an_http_url_is_not_a_target() {
        let error = Client::connect("ftp://example.com/mcp").await.unwrap_err();

        assert_eq!(
            error.to_string(),
            "cannot connect to ftp://example.com/mcp: not an http(s) URL"
        );
    }

    #[tokio::test]
    async fn the_first_invalid_setting_is_the_one_reported() {
        let builder = Client::builder()
            .header("Accept", "x")
            .header("bad name", "x");

        let error = builder.connect(NOWHERE).await.unwrap_err();

        assert!(
            matches!(&error, ClientError::Config(m) if m.contains("accept")),
            "{error:?}"
        );
    }

    /// A server on a free port whose `/mcp` answers every request with
    /// `respond`, and the number of requests it has had.
    async fn counting<R>(
        respond: impl Fn() -> R + Clone + Send + Sync + 'static,
    ) -> (u16, Arc<AtomicUsize>)
    where
        R: axum::response::IntoResponse + Send + 'static,
    {
        let hits = Arc::new(AtomicUsize::new(0));
        let counted = Arc::clone(&hits);
        let handler = move || {
            counted.fetch_add(1, Ordering::SeqCst);
            std::future::ready(respond())
        };
        let app = Router::new().route("/mcp", any(handler));
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        tokio::spawn(async move { axum::serve(listener, app).await });
        (port, hits)
    }

    /// Sends one request straight to the server on `port`, to show that
    /// its counter counts.
    async fn ping(port: u16) {
        let mut stream = tokio::net::TcpStream::connect(("127.0.0.1", port))
            .await
            .unwrap();
        let request = "GET /mcp HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n";
        stream.write_all(request.as_bytes()).await.unwrap();
        stream.read_to_end(&mut Vec::new()).await.unwrap();
    }

    /// Connects to a server that redirects to another origin, which is a
    /// server on a free port that counts what reaches it.  Returns whether
    /// connecting failed and how many requests reached the other origin.
    async fn redirected_to_another_origin<F, Fut>(builder_for: F) -> (bool, usize)
    where
        F: FnOnce(String) -> Fut,
        Fut: Future<Output = ClientBuilder>,
    {
        let (target_port, target_hits) = counting(|| "").await;
        // localhost is another origin than 127.0.0.1, though it is the same
        // machine.
        let elsewhere = format!("http://localhost:{target_port}/mcp");
        let (redirector_port, _) = counting(move || Redirect::temporary(&elsewhere)).await;
        let url = format!("http://127.0.0.1:{redirector_port}/mcp");

        let client = builder_for(url.clone()).await.connect(url).await;

        // Another request shows that the counter counts.
        let reached = target_hits.load(Ordering::SeqCst);
        ping(target_port).await;
        assert_eq!(target_hits.load(Ordering::SeqCst), reached + 1);
        (client.is_err(), reached)
    }

    #[tokio::test]
    async fn credentials_do_not_follow_a_redirect_to_another_origin() {
        let outcome = redirected_to_another_origin(|_| async {
            Client::builder()
                .bearer_token("s3cret")
                .header("X-Team", "core")
        })
        .await;

        assert_eq!(outcome, (true, 0));
    }

    #[cfg(feature = "client-auth")]
    #[tokio::test]
    async fn oauth_and_headers_do_not_follow_a_redirect_to_another_origin() {
        let outcome = redirected_to_another_origin(|url| async move {
            let manager = crate::client::oauth::holding_a_token("from-oauth", &url).await;
            Client::builder().oauth(manager).header("X-Team", "core")
        })
        .await;

        assert_eq!(outcome, (true, 0));
    }

    #[cfg(feature = "client-auth")]
    #[tokio::test]
    async fn oauth_follows_a_redirect_within_the_origin() {
        let hits = Arc::new(AtomicUsize::new(0));
        let counted = Arc::clone(&hits);
        let app = Router::new()
            .route("/mcp", any(|| async { Redirect::temporary("/elsewhere") }))
            .route(
                "/elsewhere",
                any(move || {
                    counted.fetch_add(1, Ordering::SeqCst);
                    std::future::ready("")
                }),
            );
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let url = format!("http://{}/mcp", listener.local_addr().unwrap());
        tokio::spawn(async move { axum::serve(listener, app).await });
        let manager = crate::client::oauth::holding_a_token("from-oauth", &url).await;

        drop(Client::builder().oauth(manager).connect(url).await);

        assert_eq!(hits.load(Ordering::SeqCst), 1);
    }

    #[test]
    fn debug_output_leaves_out_the_token_and_the_header_values() {
        let builder = Client::builder()
            .bearer_token("s3cret")
            .header("X-Team", "core-secret");

        let shown = format!("{builder:?}");

        assert_eq!(
            (
                shown.contains("s3cret"),
                shown.contains("core-secret"),
                shown.contains("x-team")
            ),
            (false, false, true)
        );
    }
}
