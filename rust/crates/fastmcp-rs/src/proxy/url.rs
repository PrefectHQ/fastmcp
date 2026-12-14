use super::{Inner, ProxyTarget, Result, Target, forward, lists::caller};
use crate::{Context, client::Client};
use rmcp::transport::streamable_http_client::StreamableHttpClientTransportConfig;
use std::{
    fmt,
    sync::{Arc, Mutex, Weak},
    time::Duration,
};

/// A Streamable HTTP backend, reached separately for every front request.
pub struct ProxyUrl {
    url: String,
    forward: bool,
    headers: Vec<(String, String)>,
}

impl fmt::Debug for ProxyUrl {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("ProxyUrl")
            .field("forward", &self.forward)
            .finish_non_exhaustive()
    }
}

type Opening = Arc<tokio::sync::OnceCell<Arc<Client>>>;

struct Connection {
    owner: Weak<Inner>,
    caller: [u8; 32],
    client: Opening,
}

// Providers are listed concurrently. Retain one opening per backend so
// one provider cannot evict another provider's connection mid-request.
fn opening(ctx: &Context, owner: &Arc<Inner>) -> Opening {
    let connections = ctx.local::<Mutex<Vec<Connection>>>();
    let owner = Arc::downgrade(owner);
    let key = caller(ctx);
    let mut slots = connections
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner);
    if let Some(saved) = slots
        .iter()
        .find(|c| c.owner.ptr_eq(&owner) && c.caller == key)
    {
        return saved.client.clone();
    }
    let client = Opening::default();
    slots.push(Connection {
        owner,
        caller: key,
        client: client.clone(),
    });
    client
}

impl ProxyUrl {
    /// Reach this URL with the caller's forwardable headers.
    pub fn new(url: impl Into<String>) -> Self {
        Self {
            url: url.into(),
            forward: true,
            headers: Vec::new(),
        }
    }

    /// Send a fixed header, overriding any forwarded value of the same name.
    /// Invalid or reserved headers fail the connection.
    #[must_use]
    pub fn header(mut self, name: impl Into<String>, value: impl Into<String>) -> Self {
        self.headers.push((name.into(), value.into()));
        self
    }

    /// Send only explicitly configured headers and transport headers.
    #[must_use]
    pub fn without_forwarded_headers(mut self) -> Self {
        self.forward = false;
        self
    }

    fn config(&self, ctx: &Context) -> StreamableHttpClientTransportConfig {
        #[cfg(not(feature = "http-server"))]
        let _ = (self, ctx);
        let mut config = StreamableHttpClientTransportConfig::default();
        config.max_sse_event_size = 1024 * 1024;
        config.max_json_response_size = 1024 * 1024;
        config.max_error_response_size = 1024 * 1024;
        #[cfg(feature = "http-server")]
        if self.forward {
            copy_headers(&mut config, ctx);
        }
        config
    }

    pub(super) async fn connect(&self, ctx: &Context, owner: &Arc<Inner>) -> Result<Arc<Client>> {
        self.connect_to(ctx, owner, self.url.as_str()).await
    }

    async fn connect_to(
        &self,
        ctx: &Context,
        owner: &Arc<Inner>,
        target: impl crate::client::ConnectTarget,
    ) -> Result<Arc<Client>> {
        opening(ctx, owner)
            .get_or_try_init(|| async move {
                let mut builder = Client::builder()
                    .init_timeout(Duration::from_secs(60))
                    .http_config(self.config(ctx));
                for (name, value) in &self.headers {
                    builder = builder.header(name, value);
                }
                builder
                    .connect(target)
                    .await
                    .map(Arc::new)
                    .map_err(|_| forward::failed())
            })
            .await
            .cloned()
    }
}

#[cfg(feature = "http-server")]
fn copy_headers(config: &mut StreamableHttpClientTransportConfig, ctx: &Context) {
    use http::header::{AUTHORIZATION, CONNECTION};
    let (Some(allowed), Some(all)) = (ctx.http_headers(), ctx.all_http_headers()) else {
        return;
    };
    for (name, value) in allowed {
        let key = name.as_str();
        if !key.starts_with("mcp-") && !matches!(key, "trailer" | "last-event-id") {
            config.custom_headers.insert(name.clone(), value.clone());
        }
    }
    if ctx.access_token().is_none()
        && let Some(value) = all.get(AUTHORIZATION)
    {
        config.custom_headers.insert(AUTHORIZATION, value.clone());
    }
    for value in all.get_all(CONNECTION) {
        for key in value.as_bytes().split(|c| *c == b',') {
            if let Ok(name) = http::HeaderName::from_bytes(key.trim_ascii()) {
                config.custom_headers.remove(&name);
            }
        }
    }
}

impl From<ProxyUrl> for ProxyTarget {
    fn from(url: ProxyUrl) -> Self {
        Self(Target::Url(url))
    }
}
impl From<&str> for ProxyTarget {
    fn from(url: &str) -> Self {
        ProxyUrl::new(url).into()
    }
}
impl From<String> for ProxyTarget {
    fn from(url: String) -> Self {
        ProxyUrl::new(url).into()
    }
}

#[cfg(all(test, feature = "http-server"))]
mod tests {
    #![expect(clippy::unwrap_used, reason = "the fixture must be valid")]
    use super::{ProxyUrl, caller};
    use crate::{
        Context, FastMCP,
        providers::Provider,
        proxy::{ProxyProvider, ProxyTarget},
        resources::{Params, Resource},
    };
    use serde_json::json;
    use std::sync::Arc;
    use tokio_util::sync::CancellationToken;

    fn context(verified: bool, tenant: &str) -> Context {
        let token =
            verified.then(|| json!({"token":"t","client_id":"tenant","scopes":[],"claims":{}}));
        let request=serde_json::from_value(json!({
            "requestId":7,"method":"tools/call","meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"},
            "httpHeaders":[["x-tenant",tenant],["authorization","Bearer private"],["cookie","private"],["connection","keep-alive, X-local, bad:name"],["x-local","hop"],["Mcp-Version","hop"],["Last-Event-ID","hop"],["trailer","hop"]],
            "accessToken":token,
        })).unwrap();
        Context::detached(
            &FastMCP::new("gateway").handle(),
            request,
            (),
            CancellationToken::new(),
        )
        .unwrap()
    }

    #[test]
    fn verified_tokens_and_hop_headers_stay_on_the_front() {
        let target = ProxyUrl::new("https://private");
        assert_eq!(
            target
                .config(&crate::proxy::tests::context())
                .custom_headers
                .len(),
            0
        );
        let config = target.config(&context(true, "one"));
        assert_eq!(config.custom_headers.len(), 1);
        assert_eq!(
            config.custom_headers[&http::HeaderName::from_static("x-tenant")],
            "one"
        );
        assert_eq!(
            (
                config.max_json_response_size,
                config.max_sse_event_size,
                config.max_error_response_size
            ),
            (1 << 20, 1 << 20, 1 << 20)
        );
        assert_ne!(caller(&context(true, "one")), caller(&context(true, "two")));
        assert_ne!(
            caller(&context(true, "one")),
            caller(&context(false, "one"))
        );
    }

    #[test]
    fn unverified_authorization_can_be_forwarded_or_disabled() {
        let target = ProxyUrl::new("https://private");
        let ctx = context(false, "one");
        let headers = target.config(&ctx).custom_headers;
        assert_eq!(headers[&http::header::AUTHORIZATION], "Bearer private");
        assert!(
            target
                .without_forwarded_headers()
                .config(&ctx)
                .custom_headers
                .is_empty()
        );
    }

    #[tokio::test]
    async fn a_connection_is_reused_only_inside_one_request_to_one_backend() {
        let target = ProxyUrl::new("https://private").header("X-Key", "private");
        assert!(!format!("{target:?}").contains("private"));
        let backend = FastMCP::new("backend")
            .resource(Resource::new("demo://one", |_: Context, _: Params| async { "ok" }).unwrap());
        let first = ProxyProvider::new(ProxyTarget::from(String::from("https://first")));
        let second = ProxyProvider::new("https://second");
        let ctx = context(false, "one");
        let saved = target
            .connect_to(&ctx, &first.inner, &backend)
            .await
            .unwrap();
        let reused = target
            .connect_to(&ctx, &first.inner, &backend)
            .await
            .unwrap();
        let fresh = target
            .connect_to(&context(false, "one"), &first.inner, &backend)
            .await
            .unwrap();
        let separate = target
            .connect_to(&ctx, &second.inner, &backend)
            .await
            .unwrap();
        let returned = target
            .connect_to(&ctx, &first.inner, &backend)
            .await
            .unwrap();
        assert!(Arc::ptr_eq(&saved, &returned));
        saved.read_resource("demo://one").await.unwrap();
        assert_eq!(first.list_resources(&ctx).await.unwrap().len(), 1);
        assert_eq!(first.list_resources(&ctx).await.unwrap().len(), 1);
        assert!(Arc::ptr_eq(&saved, &reused));
        assert!(!Arc::ptr_eq(&saved, &fresh));
        assert!(!Arc::ptr_eq(&saved, &separate));
    }
}
