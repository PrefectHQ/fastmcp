use super::{ProxyProvider, Result, forward};
use crate::{Context, client::Client, protocol as p};
use sha2::{Digest, Sha256};
use std::sync::Mutex;
use tokio::time::Instant;

pub(super) trait List: Clone + Send + Sync + serde::Serialize {
    #[cfg(feature = "http-client")]
    fn requires_schema(&self) -> bool {
        false
    }
    fn request(params: p::PaginatedRequestParams) -> p::ClientRequest;
    fn unpack(response: p::ServerResult) -> Result<(Vec<Self>, Option<String>)>;
}

macro_rules! list {
    ($item:ident,$request:ident,$result:ident,$field:ident $(, $method:item)?) => {
        impl List for p::$item {
            $($method)?
            fn request(params: p::PaginatedRequestParams) -> p::ClientRequest {
                p::ClientRequest::$request(p::$request::with_param(params))
            }
            fn unpack(response: p::ServerResult) -> Result<(Vec<Self>, Option<String>)> {
                let p::ServerResult::$result(page) = response else {
                    return Err(forward::failed());
                };
                Ok((page.$field, page.next_cursor))
            }
        }
    };
}
list!(
    Tool,
    ListToolsRequest,
    ListToolsResult,
    tools,
    #[cfg(feature = "http-client")]
    fn requires_schema(&self) -> bool {
        self.input_schema
            .get("properties")
            .and_then(serde_json::Value::as_object)
            .is_some_and(|properties| properties.values().any(|p| p.get("x-mcp-header").is_some()))
    }
);
list!(
    Resource,
    ListResourcesRequest,
    ListResourcesResult,
    resources
);
list!(
    ResourceTemplate,
    ListResourceTemplatesRequest,
    ListResourceTemplatesResult,
    resource_templates
);
list!(Prompt, ListPromptsRequest, ListPromptsResult, prompts);
list!(Skill, ListSkillsRequest, ListSkillsResult, skills);

pub(super) fn caller(ctx: &Context) -> [u8; 32] {
    let mut hash = Sha256::new();
    hash.update(
        serde_json::json!([ctx.transport(), ctx.access_token(), forward::metadata(ctx)])
            .to_string(),
    );
    #[cfg(feature = "http-server")]
    if let Some(headers) = ctx.all_http_headers() {
        for (name, value) in headers {
            hash.update(name.as_str());
            hash.update([0]);
            hash.update(value.as_bytes());
            hash.update([0]);
        }
    }
    hash.finalize().into()
}

#[derive(Debug)]
struct Entry<T> {
    key: Option<[u8; 32]>,
    at: Instant,
    items: Vec<T>,
}

// Only the last caller's list is retained, so arbitrary credentials and
// request metadata cannot cause unbounded growth.
#[derive(Debug)]
pub(super) struct Cache<T>(Mutex<(u64, Option<Entry<T>>)>);

impl<T> Default for Cache<T> {
    fn default() -> Self {
        Self(Mutex::new((0, None)))
    }
}

impl<T: List> Cache<T> {
    pub(super) async fn list(&self, provider: &ProxyProvider, ctx: &Context) -> Result<Vec<T>> {
        let key = caller(ctx);
        let at = Instant::now();
        // rmcp learns Mcp-Param-* headers from tools/list on the same
        // connection as tools/call. A new HTTP connection needs the schema.
        #[cfg(feature = "http-client")]
        let reusable = |items: &[T]| {
            !matches!(provider.inner.target.0, super::Target::Url(_))
                || !items.iter().any(T::requires_schema)
        };
        #[cfg(not(feature = "http-client"))]
        let reusable = |_: &[T]| true;
        let revision = {
            let guard = self
                .0
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            if !ctx.method().ends_with("/list")
                && let Some(entry) = &guard.1
                && entry.key == Some(key)
                && entry.at.elapsed() < provider.ttl
                && reusable(&entry.items)
            {
                return Ok(entry.items.clone());
            }
            guard.0
        };
        let client = provider.client(ctx).await?;
        let items = Self::load(&client, Some(ctx)).await?;
        let mut guard = self
            .0
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if guard.0 == revision && guard.1.as_ref().is_none_or(|entry| entry.at <= at) {
            guard.1 = Some(Entry {
                key: Some(key),
                at,
                items: items.clone(),
            });
        }
        Ok(items)
    }

    pub(super) fn invalidate(&self) -> Option<Vec<T>> {
        let mut guard = self
            .0
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        guard.0 = guard.0.wrapping_add(1);
        guard.1.take().map(|entry| entry.items)
    }

    // A refresh triggered by a backend change supplies a baseline for
    // future changes. No request can use it for a lookup.
    pub(super) fn baseline(&self, items: &[T]) {
        let mut guard = self
            .0
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        guard.1.get_or_insert_with(|| Entry {
            key: None,
            at: Instant::now(),
            items: items.to_vec(),
        });
    }

    pub(super) async fn load(client: &Client, ctx: Option<&Context>) -> Result<Vec<T>> {
        // A background refresh has no front context to receive its logs.
        // Count it alongside live requests so an untagged log cannot be
        // mistaken for one belonging to the only foreground listener.
        let _background = ctx
            .is_none()
            .then(|| client.connection().handlers.relay.listen());
        tokio::time::timeout(super::LIST_TIMEOUT, Self::pages(client, ctx, 250, 10_000))
            .await
            .map_err(|_| forward::failed())?
    }

    pub(super) async fn pages(
        client: &Client,
        ctx: Option<&Context>,
        max_pages: usize,
        max_items: usize,
    ) -> Result<Vec<T>> {
        let mut cursor = None;
        let mut items = Vec::new();
        let mut bytes = 0;
        for _ in 0..max_pages {
            let request = T::request(p::PaginatedRequestParams::default().with_cursor(cursor));
            let response = match ctx {
                Some(ctx) => forward::send(client, ctx, request).await?,
                None => client
                    .connection()
                    .request(client.peer().send_request(request))
                    .await
                    .map_err(|_| forward::failed())?,
            };
            let (page, next) = T::unpack(response)?;
            bytes += serde_json::json!(page).to_string().len();
            items.extend(page);
            if bytes > 16 * 1024 * 1024 || items.len() > max_items {
                return Err(forward::failed());
            }
            if next.is_none() {
                return Ok(items);
            }
            cursor = next;
        }
        Err(forward::failed())
    }
}
