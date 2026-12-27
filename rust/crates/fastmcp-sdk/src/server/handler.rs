//! The `rmcp` [`ServerHandler`] that answers requests from a server.
//!
//! Each request method is one line that hands its request to
//! [`Handler::dispatch`](super::dispatch) as an operation from the domain
//! module that answers it.  A method rmcp would answer itself has no line
//! here until fastmcp answers it.

use std::borrow::Cow;

use rmcp::{
    ErrorData, RoleServer, ServerHandler,
    model::{
        CallToolRequestParams, CallToolResponse, CancelTaskParams, CancelledNotificationParam,
        CompleteRequestParams, CompleteResult, CustomNotification, CustomRequest, CustomResult,
        DiscoverResult, GetPromptRequestParams, GetPromptResponse, GetSkillRequestParams,
        GetSkillResult, GetTaskParams, GetTaskResult, ListPromptsResult,
        ListResourceTemplatesResult, ListResourcesResult, ListSkillsResult, ListToolsResult,
        PaginatedRequestParams, ProgressNotificationParam, ProtocolVersion,
        ReadResourceDirectoryRequestParams, ReadResourceDirectoryResult, ReadResourceRequestParams,
        ReadResourceResponse, ServerConfig, SubscriptionFilter, UpdateTaskParams,
    },
    service::{NotificationContext, RequestContext, SubscriptionContext},
};
use serde_json::Value;

use super::{Frozen, discover::Discover, dispatch::ExtensionRequest};
use crate::{
    completion::serve::Complete,
    prompts::serve::{GetPrompt, ListPrompts},
    protocol,
    resources::serve::{ListResourceTemplates, ListResources, ReadResource},
    tools::serve::{CallTool, ListTools},
};

/// The only protocol version fastmcp serves.  `initialize` and requests that
/// name another version get rmcp's unsupported-version error.
pub(crate) const SUPPORTED_VERSIONS: &[ProtocolVersion] = &[ProtocolVersion::V_2026_07_28];

/// Answers the requests of one connection.
#[derive(Clone, Debug)]
pub(crate) struct Handler {
    frozen: Frozen,
    /// The `subscriptions/listen` streams accepted by this handler.
    pending: crate::subscriptions::Pending,
    /// Held while this handler, or a request task that shares it, is
    /// alive, so that `serve_http` can wait for handlers to finish.
    #[cfg(feature = "http-server")]
    _in_flight: Option<tokio::sync::mpsc::Sender<()>>,
}

impl Handler {
    pub(crate) fn new(frozen: Frozen) -> Self {
        Self {
            frozen,
            pending: crate::subscriptions::Pending::default(),
            #[cfg(feature = "http-server")]
            _in_flight: None,
        }
    }

    /// This handler, holding `in_flight` until it is dropped.
    #[cfg(feature = "http-server")]
    pub(crate) fn holding(self, in_flight: Option<tokio::sync::mpsc::Sender<()>>) -> Self {
        Self {
            _in_flight: in_flight,
            ..self
        }
    }

    pub(crate) fn frozen(&self) -> &Frozen {
        &self.frozen
    }
}

impl ServerHandler for Handler {
    fn get_info(&self) -> ServerConfig {
        ServerConfig::clone(&self.frozen.server.info())
    }

    fn supported_protocol_versions(&self) -> Cow<'static, [ProtocolVersion]> {
        Cow::Borrowed(SUPPORTED_VERSIONS)
    }

    /// The definition of `name`, which rmcp's HTTP transport reads to
    /// validate `Mcp-Param-*` headers against the tool's `x-mcp-header`
    /// annotations.  Without it rmcp skips that validation.
    fn get_tool(&self, name: &str) -> Option<protocol::Tool> {
        crate::auth::caller_tool(&self.frozen.server, name)
    }

    fn accepted_subscription_filter(
        &self,
        requested: &SubscriptionFilter,
    ) -> Option<SubscriptionFilter> {
        Some(self.pending.accept(&self.frozen.server, requested))
    }

    async fn listen(&self, context: SubscriptionContext) -> Result<(), ErrorData> {
        self.frozen.listen(&self.pending, context).await
    }

    async fn discover(
        &self,
        context: RequestContext<RoleServer>,
    ) -> Result<DiscoverResult, ErrorData> {
        self.dispatch(Discover, context).await
    }

    async fn complete(
        &self,
        request: CompleteRequestParams,
        context: RequestContext<RoleServer>,
    ) -> Result<CompleteResult, ErrorData> {
        self.dispatch(Complete(request), context).await
    }

    async fn on_cancelled(
        &self,
        notification: CancelledNotificationParam,
        _: NotificationContext<RoleServer>,
    ) {
        self.notify(
            "notifications/cancelled",
            serde_json::to_value(notification).ok(),
        )
        .await;
    }

    async fn on_progress(
        &self,
        notification: ProgressNotificationParam,
        _: NotificationContext<RoleServer>,
    ) {
        self.notify(
            "notifications/progress",
            serde_json::to_value(notification).ok(),
        )
        .await;
    }

    async fn on_initialized(&self, _: NotificationContext<RoleServer>) {
        self.notify("notifications/initialized", None).await;
    }

    async fn on_roots_list_changed(&self, _: NotificationContext<RoleServer>) {
        self.notify("notifications/roots/list_changed", None).await;
    }

    async fn on_custom_notification(
        &self,
        notification: CustomNotification,
        _: NotificationContext<RoleServer>,
    ) {
        self.notify(notification.method, notification.params).await;
    }

    async fn list_tools(
        &self,
        request: Option<PaginatedRequestParams>,
        context: RequestContext<RoleServer>,
    ) -> Result<ListToolsResult, ErrorData> {
        self.dispatch(ListTools(request), context).await
    }

    async fn call_tool(
        &self,
        request: CallToolRequestParams,
        context: RequestContext<RoleServer>,
    ) -> Result<CallToolResponse, ErrorData> {
        self.dispatch(CallTool(request), context).await
    }

    async fn list_resources(
        &self,
        request: Option<PaginatedRequestParams>,
        context: RequestContext<RoleServer>,
    ) -> Result<ListResourcesResult, ErrorData> {
        self.dispatch(ListResources(request), context).await
    }

    async fn list_resource_templates(
        &self,
        request: Option<PaginatedRequestParams>,
        context: RequestContext<RoleServer>,
    ) -> Result<ListResourceTemplatesResult, ErrorData> {
        self.dispatch(ListResourceTemplates(request), context).await
    }

    async fn read_resource(
        &self,
        request: ReadResourceRequestParams,
        context: RequestContext<RoleServer>,
    ) -> Result<ReadResourceResponse, ErrorData> {
        self.dispatch(ReadResource(request), context).await
    }

    async fn list_prompts(
        &self,
        request: Option<PaginatedRequestParams>,
        context: RequestContext<RoleServer>,
    ) -> Result<ListPromptsResult, ErrorData> {
        self.dispatch(ListPrompts(request), context).await
    }

    async fn get_prompt(
        &self,
        request: GetPromptRequestParams,
        context: RequestContext<RoleServer>,
    ) -> Result<GetPromptResponse, ErrorData> {
        self.dispatch(GetPrompt(request), context).await
    }

    async fn list_skills(
        &self,
        request: Option<PaginatedRequestParams>,
        context: RequestContext<RoleServer>,
    ) -> Result<ListSkillsResult, ErrorData> {
        self.extension_request("skills/list", request, context)
            .await
    }

    async fn get_skill(
        &self,
        request: GetSkillRequestParams,
        context: RequestContext<RoleServer>,
    ) -> Result<GetSkillResult, ErrorData> {
        self.extension_request("skills/get", request, context).await
    }

    async fn read_resource_directory(
        &self,
        request: ReadResourceDirectoryRequestParams,
        context: RequestContext<RoleServer>,
    ) -> Result<ReadResourceDirectoryResult, ErrorData> {
        self.extension_request("resources/directory/read", request, context)
            .await
    }

    async fn get_task(
        &self,
        request: GetTaskParams,
        context: RequestContext<RoleServer>,
    ) -> Result<GetTaskResult, ErrorData> {
        self.extension_request("tasks/get", request, context).await
    }

    async fn update_task(
        &self,
        request: UpdateTaskParams,
        context: RequestContext<RoleServer>,
    ) -> Result<(), ErrorData> {
        self.extension_request::<_, Value>("tasks/update", request, context)
            .await
            .map(drop)
    }

    async fn cancel_task(
        &self,
        request: CancelTaskParams,
        context: RequestContext<RoleServer>,
    ) -> Result<(), ErrorData> {
        self.extension_request::<_, Value>("tasks/cancel", request, context)
            .await
            .map(drop)
    }

    async fn on_custom_request(
        &self,
        request: CustomRequest,
        context: RequestContext<RoleServer>,
    ) -> Result<CustomResult, ErrorData> {
        self.dispatch(ExtensionRequest::from(request), context)
            .await
    }
}

#[cfg(test)]
mod tests {
    use std::time::Duration;

    use rmcp::model::CacheScope;
    use rstest::rstest;

    use rmcp::model::GetSkillRequestParams;

    use crate::{
        Context, FastMCP,
        apps::UI_EXTENSION_ID,
        client::Client,
        protocol,
        resources::{Params, Resource},
        server::{capabilities::SHADOWED_WARNING, logs::Logs},
        skills::Skill,
    };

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
        let review = Skill::new("review", "Review a change.", "Read the diff.\n").unwrap();
        Client::connect(&FastMCP::new("s").skill(review))
            .await
            .unwrap()
    }

    #[tokio::test]
    async fn a_ui_template_alone_advertises_the_apps_extension() {
        let page = Resource::new("ui://widget/{id}", |_: Context, _: Params| async {
            "<p>widget</p>".to_owned()
        })
        .unwrap();
        let client = Client::connect(&FastMCP::new("s").resource(page))
            .await
            .unwrap();

        let extensions = client.server_capabilities().extensions.clone();
        let read = client.read_resource("ui://widget/1").await;
        client.close().await.unwrap();

        assert!(read.is_ok());
        assert!(extensions.unwrap().contains_key(UI_EXTENSION_ID));
    }

    async fn note(_: Context, _: Params) -> String {
        "a note".to_owned()
    }

    fn skill_and_resources() -> FastMCP {
        let review = Skill::new("review", "Review a change.", "Read the diff.\n").unwrap();
        FastMCP::new("s")
            .skill(review)
            .resource(Resource::new("skill://notes/today", note).unwrap())
            .resource(Resource::new("skill://review/SKILL.md", note).unwrap())
    }

    #[tokio::test]
    async fn a_skill_uri_no_skill_serves_reads_the_resource() {
        let client = Client::connect(&skill_and_resources()).await.unwrap();

        let note = client.read_resource("skill://notes/today").await;
        let skill = client.read_resource("skill://review/SKILL.md").await;
        let listed = client.list_resources().await;
        client.close().await.unwrap();

        let text = |result: protocol::ReadResourceResult| {
            serde_json::to_value(&result.contents[0]).unwrap()["text"].to_string()
        };
        assert_eq!(text(note.unwrap()), r#""a note""#);
        assert!(text(skill.unwrap()).contains("Read the diff."));
        let uris: Vec<String> = listed.unwrap().into_iter().map(|r| r.uri.clone()).collect();
        assert_eq!(
            uris.iter()
                .filter(|uri| *uri == "skill://review/SKILL.md")
                .count(),
            1
        );
    }

    #[test]
    fn a_resource_at_a_skill_file_uri_warns() {
        let (logs, _guard) = Logs::capture();

        let frozen = skill_and_resources().freeze(false);

        assert!(frozen.is_ok());
        assert_eq!(logs.messages(), vec![SHADOWED_WARNING.to_owned()]);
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

        assert_eq!(page.skills.len(), 1);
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
