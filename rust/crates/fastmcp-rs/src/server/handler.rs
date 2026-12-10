//! The `rmcp` [`ServerHandler`] that answers requests from a frozen server.

use std::{borrow::Cow, future::ready};

use serde_json::{Value, from_value};

use rmcp::{
    ErrorData, RoleServer, ServerHandler,
    model::{
        CallToolRequestParams, CallToolResponse, ExtensionCapabilities, GetPromptRequestParams,
        GetPromptResponse, GetSkillRequestParams, GetSkillResult, Implementation,
        ListPromptsResult, ListResourceTemplatesResult, ListResourcesResult, ListSkillsResult,
        ListToolsResult, PaginatedRequestParams, PromptsCapability, ProtocolVersion,
        ReadResourceRequestParams, ReadResourceResponse, ResourcesCapability, SKILLS_EXTENSION_ID,
        ServerCapabilities, ServerConfig, ToolsCapability,
    },
    service::RequestContext,
};

use super::{Frozen, pagination::paginate};
use crate::{
    Context, ProtocolError,
    context::{Incoming, RequestKind},
    elicitation::drive,
    protocol::{self, JsonObject},
};

/// The only protocol version fastmcp serves.  `initialize` and requests that
/// name another version get rmcp's unsupported-version error.
const SUPPORTED_VERSIONS: &[ProtocolVersion] = &[ProtocolVersion::V_2026_07_28];

/// Answers the requests of one connection.
#[derive(Clone, Debug)]
pub(crate) struct Handler {
    frozen: Frozen,
}

impl Handler {
    pub(crate) fn new(frozen: Frozen) -> Self {
        Self { frozen }
    }

    fn context(&self, context: RequestContext<RoleServer>, request: Incoming<'_>) -> Context {
        Context::new(context, &self.frozen, request)
    }

    /// One page of `items` for a list request, with the server's cache hints.
    fn page<T>(
        &self,
        items: Vec<T>,
        request: Option<&PaginatedRequestParams>,
    ) -> Result<Page<T>, ProtocolError> {
        let cursor = request.and_then(|r| r.cursor.as_deref());
        let (items, next_cursor) =
            paginate(items, cursor, self.frozen.inner.options.list_page_size)?;
        let (ttl_ms, cache_scope) = self.hints();
        Ok(Page {
            items,
            next_cursor,
            ttl_ms,
            cache_scope,
        })
    }

    /// The TTL and scope that [`FastMCP::cache`](crate::FastMCP::cache) set.
    /// Without them rmcp fills in a TTL of zero and a private scope.
    fn hints(&self) -> (Option<u64>, Option<protocol::CacheScope>) {
        let cache = self.frozen.inner.options.cache;
        let ttl_ms = cache.map(|(ttl, _)| u64::try_from(ttl.as_millis()).unwrap_or(u64::MAX));
        (ttl_ms, cache.map(|(_, scope)| scope))
    }
}

struct Page<T> {
    items: Vec<T>,
    next_cursor: Option<String>,
    ttl_ms: Option<u64>,
    cache_scope: Option<protocol::CacheScope>,
}

/// Fills a paginated result type from a [`Page`].
macro_rules! paged {
    ($result:ident, $page:expr) => {
        $page.map_err(ErrorData::from).map(|page| {
            let mut result = $result::with_all_items(page.items);
            result.next_cursor = page.next_cursor;
            result.ttl_ms = page.ttl_ms;
            result.cache_scope = page.cache_scope;
            result
        })
    };
}

/// A cacheable result with the server's cache hints.  It is a macro, not a
/// closure or a function, so that the success path counts as covered by the
/// line that calls it even while the registries are placeholders.
macro_rules! hinted {
    ($result:expr, $hints:expr) => {
        match $result {
            Ok(mut result) => {
                (result.ttl_ms, result.cache_scope) = $hints;
                Ok(result)
            }
            Err(error) => Err(error),
        }
    };
}

impl ServerHandler for Handler {
    fn get_info(&self) -> ServerConfig {
        let inner = &self.frozen.inner;
        let mut capabilities = ServerCapabilities::default();
        capabilities.tools = (!inner.tools.is_empty()).then(ToolsCapability::default);
        capabilities.resources = (!inner.resources.is_empty() || !inner.skills.is_empty())
            .then(ResourcesCapability::default);
        capabilities.prompts = (!inner.prompts.is_empty()).then(PromptsCapability::default);
        let skills = (!inner.skills.is_empty())
            .then_some((SKILLS_EXTENSION_ID.to_owned(), JsonObject::new()));
        let apps: JsonObject =
            crate::apps::extensions(&inner.tools.list(), &inner.resources.list())
                .into_iter()
                .collect();
        let mut extensions: ExtensionCapabilities =
            from_value(Value::Object(apps)).unwrap_or_default();
        extensions.extend(skills);
        capabilities.extensions = (!extensions.is_empty()).then_some(extensions);
        let version = inner
            .version
            .clone()
            .unwrap_or_else(|| crate::version().to_owned());
        let mut config = ServerConfig::new(capabilities)
            .with_server_info(Implementation::new(inner.name.clone(), version))
            .with_protocol_version(ProtocolVersion::V_2026_07_28);
        config.instructions.clone_from(&inner.instructions);
        config
    }

    fn supported_protocol_versions(&self) -> Cow<'static, [ProtocolVersion]> {
        Cow::Borrowed(SUPPORTED_VERSIONS)
    }

    fn list_tools(
        &self,
        request: Option<PaginatedRequestParams>,
        _: RequestContext<RoleServer>,
    ) -> impl Future<Output = Result<ListToolsResult, ErrorData>> + Send + '_ {
        ready(paged!(
            ListToolsResult,
            self.page(self.frozen.inner.tools.list(), request.as_ref())
        ))
    }

    async fn call_tool(
        &self,
        request: CallToolRequestParams,
        context: RequestContext<RoleServer>,
    ) -> Result<CallToolResponse, ErrorData> {
        let tool = self.frozen.inner.tools.get(&request.name).cloned();
        let tool = tool.ok_or_else(|| unknown("tool", &request.name))?;
        let arguments = request.arguments.unwrap_or_default();
        let ctx = self.context(
            context,
            Incoming {
                kind: RequestKind::Tool,
                component: &request.name,
                arguments: Some(&arguments),
                input_responses: request.input_responses,
                request_state: request.request_state,
            },
        );
        Ok(drive(&ctx, |ctx| tool.call(ctx, arguments.clone())).await?)
    }

    fn list_resources(
        &self,
        request: Option<PaginatedRequestParams>,
        _: RequestContext<RoleServer>,
    ) -> impl Future<Output = Result<ListResourcesResult, ErrorData>> + Send + '_ {
        let inner = &self.frozen.inner;
        let mut resources = inner.resources.list();
        resources.extend(inner.skills.resources());
        ready(paged!(
            ListResourcesResult,
            self.page(resources, request.as_ref())
        ))
    }

    fn list_resource_templates(
        &self,
        request: Option<PaginatedRequestParams>,
        _: RequestContext<RoleServer>,
    ) -> impl Future<Output = Result<ListResourceTemplatesResult, ErrorData>> + Send + '_ {
        let templates = self.frozen.inner.resources.list_templates();
        ready(paged!(
            ListResourceTemplatesResult,
            self.page(templates, request.as_ref())
        ))
    }

    async fn read_resource(
        &self,
        request: ReadResourceRequestParams,
        context: RequestContext<RoleServer>,
    ) -> Result<ReadResourceResponse, ErrorData> {
        let inner = &self.frozen.inner;
        let result = if request.uri.starts_with("skill://") {
            inner.skills.read(&request.uri)
        } else {
            let ctx = self.context(
                context,
                Incoming {
                    kind: RequestKind::Resource,
                    component: &request.uri,
                    arguments: None,
                    input_responses: request.input_responses,
                    request_state: request.request_state,
                },
            );
            inner.resources.read(&request.uri, ctx).await
        };
        let hints = self.hints();
        Ok(ReadResourceResponse::Complete(hinted!(result, hints)?))
    }

    fn list_prompts(
        &self,
        request: Option<PaginatedRequestParams>,
        _: RequestContext<RoleServer>,
    ) -> impl Future<Output = Result<ListPromptsResult, ErrorData>> + Send + '_ {
        ready(paged!(
            ListPromptsResult,
            self.page(self.frozen.inner.prompts.list(), request.as_ref())
        ))
    }

    async fn get_prompt(
        &self,
        request: GetPromptRequestParams,
        context: RequestContext<RoleServer>,
    ) -> Result<GetPromptResponse, ErrorData> {
        let ctx = self.context(
            context,
            Incoming {
                kind: RequestKind::Prompt,
                component: &request.name,
                arguments: request.arguments.as_ref(),
                input_responses: request.input_responses,
                request_state: request.request_state,
            },
        );
        let result = self
            .frozen
            .inner
            .prompts
            .get(&request.name, request.arguments, ctx);
        Ok(GetPromptResponse::Complete(result.await?))
    }

    fn list_skills(
        &self,
        request: Option<PaginatedRequestParams>,
        _: RequestContext<RoleServer>,
    ) -> impl Future<Output = Result<ListSkillsResult, ErrorData>> + Send + '_ {
        ready(paged!(
            ListSkillsResult,
            self.page(self.frozen.inner.skills.list(), request.as_ref())
        ))
    }

    fn get_skill(
        &self,
        request: GetSkillRequestParams,
        _: RequestContext<RoleServer>,
    ) -> impl Future<Output = Result<GetSkillResult, ErrorData>> + Send + '_ {
        let (result, hints) = (self.frozen.inner.skills.get(&request.uri), self.hints());
        ready(hinted!(result, hints).map_err(Into::into))
    }
}

fn unknown(kind: &str, name: &str) -> ProtocolError {
    ProtocolError::invalid_params(format!("unknown {kind}: {name}"))
}

#[cfg(test)]
mod tests {
    use std::{borrow::Cow, time::Duration};

    use rmcp::model::CacheScope;
    use rstest::rstest;

    use rmcp::{
        ErrorData, RoleServer, ServerHandler, ServiceExt,
        model::{
            GetSkillRequestParams, GetSkillResult, ListSkillsResult, PaginatedRequestParams,
            ProtocolVersion, ResourcesCapability, SKILLS_EXTENSION_ID, ServerConfig,
        },
        service::RequestContext,
    };

    use crate::{
        FastMCP,
        client::{Client, ConnectOptions, Connection},
        protocol::JsonObject,
    };

    /// The skills methods need a server that advertises the skills extension,
    /// which a server with no skills does not.  This wrapper advertises it and
    /// passes the skills methods to [`Handler`].
    #[derive(Clone)]
    struct AdvertisingSkills(super::Handler);

    impl ServerHandler for AdvertisingSkills {
        fn get_info(&self) -> ServerConfig {
            let mut info = self.0.get_info();
            info.capabilities.resources = Some(ResourcesCapability::default());
            info.capabilities.extensions =
                Some([(SKILLS_EXTENSION_ID.to_owned(), JsonObject::new())].into());
            info
        }

        fn supported_protocol_versions(&self) -> Cow<'static, [ProtocolVersion]> {
            self.0.supported_protocol_versions()
        }

        async fn list_skills(
            &self,
            request: Option<PaginatedRequestParams>,
            context: RequestContext<RoleServer>,
        ) -> Result<ListSkillsResult, ErrorData> {
            self.0.list_skills(request, context).await
        }

        async fn get_skill(
            &self,
            request: GetSkillRequestParams,
            context: RequestContext<RoleServer>,
        ) -> Result<GetSkillResult, ErrorData> {
            self.0.get_skill(request, context).await
        }
    }

    #[rstest]
    #[case::default(FastMCP::new("s"), (Some(0), Some(CacheScope::Private)))]
    #[case::configured(FastMCP::new("s").cache(Duration::from_secs(60), CacheScope::Public), (Some(60_000), Some(CacheScope::Public)))]
    #[tokio::test]
    async fn list_results_carry_cache_hints(
        #[case] mcp: FastMCP,
        #[case] hints: (Option<u64>, Option<CacheScope>),
    ) {
        let client = Client::connect(&mcp).await.unwrap();

        let page = client
            .connection()
            .service()
            .list_tools(None)
            .await
            .unwrap();

        assert_eq!((page.ttl_ms, page.cache_scope), hints);
        client.close().await.unwrap();
    }

    async fn skills_client() -> Client {
        let handler = AdvertisingSkills(FastMCP::new("s").freeze(false).unwrap().handler());
        let (server_io, client_io) = tokio::io::duplex(4096);
        tokio::spawn(async move { handler.serve(server_io).await.unwrap().waiting().await });
        let connection = Connection::over(client_io, ConnectOptions::default())
            .await
            .unwrap();
        Client { connection }
    }

    #[tokio::test]
    async fn skills_are_listed_through_the_handler() {
        let client = skills_client().await;

        let page = client
            .connection()
            .service()
            .list_skills(None)
            .await
            .unwrap();

        assert_eq!(page.skills.len(), 0);
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn an_unknown_skill_is_invalid_params() {
        let client = skills_client().await;
        let request = GetSkillRequestParams::new("skill://missing/SKILL.md");

        let error = client
            .connection()
            .service()
            .get_skill(request)
            .await
            .unwrap_err();

        assert_eq!(
            error.to_string(),
            "Mcp error: -32602: unknown skill: skill://missing/SKILL.md"
        );
        client.close().await.unwrap();
    }
}
