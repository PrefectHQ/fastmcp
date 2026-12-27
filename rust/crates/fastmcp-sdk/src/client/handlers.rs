//! How the client answers the server: elicitation and sampling requests,
//! the roots it offers, and the notifications it receives.

#![expect(
    deprecated,
    reason = "2026-07-28 deprecates logging, sampling, and roots, which fastmcp still offers"
)]

use std::sync::Arc;

use futures::future::BoxFuture;
use rmcp::{
    ClientHandler, ErrorData, RoleClient,
    model::{
        ClientCapabilities, ClientConfig, CreateMessageRequestParams, CreateMessageResult,
        ElicitRequestParams, ElicitResult, ElicitationCapability, FormElicitationCapability,
        Implementation, LoggingMessageNotificationParam, ProgressNotificationParam,
        ResourceUpdatedNotificationParam, SamplingCapability, ServerCapabilities,
        ServerNotification, SubscriptionFilter, UrlElicitationCapability,
    },
    service::NotificationContext,
};

use super::{extension::ClientExtension, roots::Roots};
use crate::protocol::{ExtensionCapabilities, JsonObject, RootsCapabilities};

pub(super) type Elicit =
    Arc<dyn Fn(ElicitRequestParams) -> BoxFuture<'static, ElicitResult> + Send + Sync>;
pub(super) type Sample = Arc<
    dyn Fn(CreateMessageRequestParams) -> BoxFuture<'static, Result<CreateMessageResult, ErrorData>>
        + Send
        + Sync,
>;
pub(super) type Notify<P> = Arc<dyn Fn(P) + Send + Sync>;
pub(super) type Changed = Arc<dyn Fn() + Send + Sync>;

/// The sampling handler, and whether it supports tools in sampling
/// requests, which decides what capability the client declares.
#[derive(Clone)]
pub(super) struct Sampling {
    pub(super) handler: Sample,
    pub(super) tools: bool,
}

/// The client's callbacks, which rmcp calls when the server asks for input
/// or sends a notification.
#[derive(Clone, Default)]
pub(crate) struct Handlers {
    #[cfg(feature = "proxy")]
    pub(crate) relay: Arc<crate::proxy::Relay>,
    pub(super) elicitation: Option<Elicit>,
    pub(super) url_elicitation: Option<Elicit>,
    pub(super) sampling: Option<Sampling>,
    pub(super) roots: Roots,
    pub(super) progress: Option<Notify<ProgressNotificationParam>>,
    pub(super) log: Option<Notify<LoggingMessageNotificationParam>>,
    pub(super) tools_changed: Option<Changed>,
    pub(super) prompts_changed: Option<Changed>,
    pub(super) resources_changed: Option<Changed>,
    pub(super) resource_updated: Option<Notify<ResourceUpdatedNotificationParam>>,
    pub(super) extensions: Vec<Arc<dyn ClientExtension>>,
    pub(super) telemetry: crate::telemetry::Hooks,
}

impl Handlers {
    /// Whether the client asks the server for log messages.
    pub(crate) fn wants_logs(&self) -> bool {
        self.log.is_some()
    }

    /// Whether the client has a handler for resource updates.
    pub(crate) fn wants_resource_updates(&self) -> bool {
        self.resource_updated.is_some()
    }

    pub(crate) fn roots(&self) -> &Roots {
        &self.roots
    }

    pub(crate) fn extensions(&self) -> &[Arc<dyn ClientExtension>] {
        &self.extensions
    }

    /// The list-changed notifications the client has handlers for and the
    /// server says it sends, or `None` when there are none to ask for.
    pub(crate) fn list_changed_filter(
        &self,
        server: &ServerCapabilities,
    ) -> Option<SubscriptionFilter> {
        let sends = |flag: Option<bool>| flag == Some(true);
        let mut filter = SubscriptionFilter::new();
        let tools = server.tools.as_ref().and_then(|tools| tools.list_changed);
        let prompts = server.prompts.as_ref().and_then(|p| p.list_changed);
        let resources = server.resources.as_ref().and_then(|r| r.list_changed);
        filter.tools_list_changed = (self.tools_changed.is_some() && sends(tools)).then_some(true);
        filter.prompts_list_changed =
            (self.prompts_changed.is_some() && sends(prompts)).then_some(true);
        filter.resources_list_changed =
            (self.resources_changed.is_some() && sends(resources)).then_some(true);
        (filter != SubscriptionFilter::new()).then_some(filter)
    }

    /// Calls the handler for a notification from a `subscriptions/listen`
    /// stream.  The stream carries only the four kinds the client asked
    /// for; the handler of any other kind does not exist.
    pub(crate) fn deliver(&self, notification: ServerNotification) {
        match notification {
            ServerNotification::ToolListChangedNotification(_) => fire(self.tools_changed.as_ref()),
            ServerNotification::PromptListChangedNotification(_) => {
                fire(self.prompts_changed.as_ref());
            }
            ServerNotification::ResourceListChangedNotification(_) => {
                fire(self.resources_changed.as_ref());
            }
            ServerNotification::ResourceUpdatedNotification(update) => {
                self.resource_updated(update.params);
            }
            other => drop(other),
        }
    }

    fn resource_updated(&self, params: ResourceUpdatedNotificationParam) {
        if let Some(updated) = &self.resource_updated {
            updated(params);
        }
    }
}

fn fire(handler: Option<&Changed>) {
    if let Some(handler) = handler {
        handler();
    }
}

impl std::fmt::Debug for Handlers {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Handlers")
            .field("elicitation", &self.elicitation.is_some())
            .field("url_elicitation", &self.url_elicitation.is_some())
            .field("sampling", &self.sampling.is_some())
            .field("roots", &self.roots)
            .field("progress", &self.progress.is_some())
            .field("log", &self.log.is_some())
            .field("tools_changed", &self.tools_changed.is_some())
            .field("prompts_changed", &self.prompts_changed.is_some())
            .field("resources_changed", &self.resources_changed.is_some())
            .field("resource_updated", &self.resource_updated.is_some())
            .field("extensions", &self.extensions.len())
            .field("telemetry", &self.telemetry)
            .finish_non_exhaustive()
    }
}

impl ClientHandler for Handlers {
    fn get_info(&self) -> ClientConfig {
        let mut capabilities = ClientCapabilities::builder().build();
        // A client that names neither mode would be read as form-only, so
        // each mode is named when its handler is set.
        if self.elicitation.is_some() || self.url_elicitation.is_some() {
            let mut declared = ElicitationCapability::new();
            declared.form = self
                .elicitation
                .as_ref()
                .map(|_| FormElicitationCapability::new());
            declared.url = self
                .url_elicitation
                .as_ref()
                .map(|_| UrlElicitationCapability::new());
            capabilities.elicitation = Some(declared);
        }
        if let Some(sampling) = &self.sampling {
            let mut declared = SamplingCapability::default();
            declared.tools = sampling.tools.then(JsonObject::new);
            capabilities.sampling = Some(declared);
        }
        if self.roots.declared() {
            capabilities.roots = Some(RootsCapabilities::default());
        }
        for extension in &self.extensions {
            capabilities
                .extensions
                .get_or_insert_with(ExtensionCapabilities::new)
                .insert(extension.identifier().to_owned(), extension.settings());
        }
        ClientConfig::new(
            capabilities,
            Implementation::new("fastmcp-sdk", crate::version()),
        )
    }

    fn on_progress(
        &self,
        params: ProgressNotificationParam,
        _: NotificationContext<RoleClient>,
    ) -> impl Future<Output = ()> + Send + '_ {
        #[cfg(feature = "proxy")]
        self.relay.progress(&params);
        if let Some(progress) = &self.progress {
            progress(params);
        }
        std::future::ready(())
    }

    fn on_logging_message(
        &self,
        params: LoggingMessageNotificationParam,
        _: NotificationContext<RoleClient>,
    ) -> impl Future<Output = ()> + Send + '_ {
        #[cfg(feature = "proxy")]
        self.relay.log(&params);
        if let Some(log) = &self.log {
            log(params);
        }
        std::future::ready(())
    }

    fn on_tool_list_changed(
        &self,
        _: NotificationContext<RoleClient>,
    ) -> impl Future<Output = ()> + Send + '_ {
        fire(self.tools_changed.as_ref());
        std::future::ready(())
    }

    fn on_prompt_list_changed(
        &self,
        _: NotificationContext<RoleClient>,
    ) -> impl Future<Output = ()> + Send + '_ {
        fire(self.prompts_changed.as_ref());
        std::future::ready(())
    }

    fn on_resource_list_changed(
        &self,
        _: NotificationContext<RoleClient>,
    ) -> impl Future<Output = ()> + Send + '_ {
        fire(self.resources_changed.as_ref());
        std::future::ready(())
    }

    fn on_resource_updated(
        &self,
        params: ResourceUpdatedNotificationParam,
        _: NotificationContext<RoleClient>,
    ) -> impl Future<Output = ()> + Send + '_ {
        self.resource_updated(params);
        std::future::ready(())
    }
}

#[cfg(test)]
mod tests {
    use std::sync::{
        Arc,
        atomic::{AtomicUsize, Ordering},
    };

    use rmcp::ClientHandler;
    use rmcp::model::{
        ProgressNotification, ProgressNotificationParam, PromptListChangedNotification,
        ResourceListChangedNotification, ResourceUpdatedNotification, ServerCapabilities,
        ServerNotification, ToolListChangedNotification,
    };
    use rstest::rstest;
    use serde_json::{Value, json};

    use super::{Handlers, ResourceUpdatedNotificationParam};
    use crate::client::{
        Client, ClientBuilder,
        probe::{self, Audit, Probe, accepting, model_answer},
    };

    fn declared(builder: &ClientBuilder) -> Value {
        json!(builder.handlers.get_info().capabilities)
    }

    #[rstest]
    #[case::nothing(Client::builder(), json!({}))]
    #[case::elicitation(
        Client::builder().on_elicitation(accepting),
        json!({ "elicitation": { "form": {} } })
    )]
    #[case::url_elicitation(
        Client::builder().on_url_elicitation(accepting),
        json!({ "elicitation": { "url": {} } })
    )]
    #[case::both_elicitation_modes(
        Client::builder().on_elicitation(accepting).on_url_elicitation(accepting),
        json!({ "elicitation": { "form": {}, "url": {} } })
    )]
    #[case::sampling(Client::builder().on_sampling(model_answer), json!({ "sampling": {} }))]
    #[case::sampling_with_tools(
        Client::builder().on_sampling_with_tools(model_answer),
        json!({ "sampling": { "tools": {} } })
    )]
    #[case::the_last_sampling_handler_decides(
        Client::builder().on_sampling_with_tools(model_answer).on_sampling(model_answer),
        json!({ "sampling": {} })
    )]
    #[case::roots_without_list_changed(Client::builder().roots([]), json!({ "roots": {} }))]
    #[case::an_extension(
        Client::builder().extension(Audit("ada")),
        json!({ "extensions": { "acme/audit": { "level": "full" } } })
    )]
    fn the_client_declares_what_it_can_answer(
        #[case] builder: ClientBuilder,
        #[case] expected: Value,
    ) {
        assert_eq!(declared(&builder), expected);
    }

    #[tokio::test]
    async fn the_capabilities_reach_the_server_as_declared() {
        let builder = Client::builder()
            .on_sampling_with_tools(model_answer)
            .roots([])
            .extension(Audit("ada"));
        let client = probe::connect(Probe::tools_only(), builder)
            .await
            .0
            .unwrap();

        let seen = client.call_tool("capabilities", json!({})).await.unwrap();

        assert_eq!(
            probe::json_of(&seen),
            json!({
                "roots": {},
                "sampling": { "tools": {} },
                "extensions": { "acme/audit": { "level": "full" } }
            })
        );
        client.close().await.unwrap();
    }

    fn capabilities(tools: bool, prompts: bool, resources: bool) -> ServerCapabilities {
        let mut builder = ServerCapabilities::builder()
            .enable_tools()
            .enable_prompts()
            .enable_resources();
        if tools {
            builder = builder.enable_tool_list_changed();
        }
        if prompts {
            builder = builder.enable_prompts_list_changed();
        }
        if resources {
            builder = builder.enable_resources_list_changed();
        }
        builder.build()
    }

    fn counting(counter: &Arc<AtomicUsize>) -> impl Fn() + Send + Sync + 'static {
        let counter = Arc::clone(counter);
        move || {
            counter.fetch_add(1, Ordering::SeqCst);
        }
    }

    fn handling_every_change(counter: &Arc<AtomicUsize>) -> Handlers {
        Client::builder()
            .on_tool_list_changed(counting(counter))
            .on_prompt_list_changed(counting(counter))
            .on_resource_list_changed(counting(counter))
            .handlers
    }

    #[rstest]
    #[case::all_three(true, true, true, json!({
        "toolsListChanged": true, "promptsListChanged": true, "resourcesListChanged": true
    }))]
    #[case::only_what_the_server_sends(false, true, false, json!({ "promptsListChanged": true }))]
    #[case::nothing_the_server_sends(false, false, false, Value::Null)]
    fn the_client_asks_for_the_changes_it_handles_and_the_server_sends(
        #[case] tools: bool,
        #[case] prompts: bool,
        #[case] resources: bool,
        #[case] expected: Value,
    ) {
        let handlers = handling_every_change(&Arc::default());

        let filter = handlers.list_changed_filter(&capabilities(tools, prompts, resources));

        assert_eq!(json!(filter), expected);
    }

    #[test]
    fn the_client_asks_for_no_change_it_has_no_handler_for() {
        let filter = Handlers::default().list_changed_filter(&capabilities(true, true, true));

        assert_eq!(filter, None);
    }

    fn progress() -> ServerNotification {
        let params = ProgressNotificationParam::new(
            rmcp::model::ProgressToken(rmcp::model::NumberOrString::Number(1)),
            1.0,
        );
        ServerNotification::ProgressNotification(ProgressNotification::new(params))
    }

    #[rstest]
    #[case::tools(
        ServerNotification::ToolListChangedNotification(ToolListChangedNotification::default()),
        1
    )]
    #[case::prompts(
        ServerNotification::PromptListChangedNotification(PromptListChangedNotification::default()),
        1
    )]
    #[case::resources(
        ServerNotification::ResourceListChangedNotification(
            ResourceListChangedNotification::default()
        ),
        1
    )]
    #[case::another_kind(progress(), 0)]
    fn a_notification_from_a_stream_calls_its_handler(
        #[case] notification: ServerNotification,
        #[case] calls: usize,
    ) {
        let counter = Arc::default();
        let handlers = handling_every_change(&counter);

        handlers.deliver(notification);

        assert_eq!(counter.load(Ordering::SeqCst), calls);
    }

    #[rstest]
    #[case::tools(ServerNotification::ToolListChangedNotification(
        ToolListChangedNotification::default()
    ))]
    #[case::prompts(ServerNotification::PromptListChangedNotification(
        PromptListChangedNotification::default()
    ))]
    #[case::resources(ServerNotification::ResourceListChangedNotification(
        ResourceListChangedNotification::default()
    ))]
    #[case::an_update(ServerNotification::ResourceUpdatedNotification(
        ResourceUpdatedNotification::new(ResourceUpdatedNotificationParam::new("file:///a"))
    ))]
    fn a_notification_with_no_handler_is_dropped(#[case] notification: ServerNotification) {
        Handlers::default().deliver(notification);
    }

    #[tokio::test]
    async fn notifications_outside_a_stream_reach_the_handlers() {
        let (tx, mut heard) = tokio::sync::mpsc::unbounded_channel();
        let tell = |kind: &'static str| {
            let tx = tx.clone();
            move || drop(tx.send(kind.to_owned()))
        };
        let updates = tx.clone();
        let builder = Client::builder()
            .on_tool_list_changed(tell("tools"))
            .on_prompt_list_changed(tell("prompts"))
            .on_resource_list_changed(tell("resources"))
            .on_resource_updated(move |update| drop(updates.send(update.uri)));
        let client = probe::connect(Probe::tools_only(), builder)
            .await
            .0
            .unwrap();

        client.call_tool("announce", json!({})).await.unwrap();

        let mut all = Vec::new();
        while all.len() < 4 {
            all.push(heard.recv().await.unwrap());
        }
        all.sort();
        assert_eq!(all, ["file:///unrouted", "prompts", "resources", "tools"]);
        client.close().await.unwrap();
    }

    #[test]
    fn a_resource_update_from_a_stream_reaches_its_handler() {
        let (updates, mut received) = tokio::sync::mpsc::unbounded_channel();
        let handlers = Client::builder()
            .on_resource_updated(move |update| drop(updates.send(update.uri)))
            .handlers;
        let update = ResourceUpdatedNotificationParam::new("file:///a");

        handlers.deliver(ServerNotification::ResourceUpdatedNotification(
            ResourceUpdatedNotification::new(update),
        ));

        assert_eq!(received.try_recv().unwrap(), "file:///a");
    }
}
