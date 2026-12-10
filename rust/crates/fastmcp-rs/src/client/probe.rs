//! A server written against rmcp directly, for the client's unit tests.  A
//! fastmcp server does not yet serve what these tests need, such as
//! `subscriptions/listen`, and this one reports back what the client sent.

#![expect(
    deprecated,
    clippy::unused_async_trait_impl,
    reason = "the probe speaks the deprecated sampling and roots protocol, and implements rmcp's async trait without awaiting in every method"
)]

use rmcp::{
    ErrorData, RoleServer, ServerHandler, ServiceExt,
    model::{
        CallToolRequestParams, CallToolResponse, CallToolResult, CompleteRequestParams,
        CompleteResult, CompletionInfo, ContentBlock, CreateMessageRequest,
        CreateMessageRequestParams, CreateMessageResult, CreateTaskResult, ElicitRequest,
        ElicitRequestParams, ElicitResult, ElicitationAction, GetPromptRequestParams,
        GetPromptResponse, GetPromptResult, InputRequest, InputRequests, InputRequiredResult,
        ListRootsRequest, ProtocolVersion, ReadResourceRequestParams, ReadResourceResponse,
        ReadResourceResult, ResourceContents, ResourceUpdatedNotificationParam, Role,
        SamplingMessage, SamplingMessageContentBlock, ServerCapabilities, ServerConfig,
        SubscriptionFilter, Task, TaskStatus,
    },
    service::{RequestContext, SubscriptionContext},
};
use std::{
    sync::{
        Arc,
        atomic::{AtomicUsize, Ordering},
    },
    time::Duration,
};

use serde_json::{Value, json};
use tokio::{sync::Semaphore, task::JoinHandle};

use super::{Client, ClientBuilder, ClientError, ConnectOptions, Connection};
use crate::ProtocolError;

/// What the probe does when a client asks it to listen.
#[derive(Clone, Copy)]
pub(crate) enum Listen {
    /// Accept what the capabilities allow.
    Accept,
    /// Answer `subscriptions/listen` as a server that does not implement it.
    Unimplemented,
    /// Acknowledge an empty filter, dropping everything that was asked for.
    DropAll,
    /// Accept and end the first stream at once, and accept later ones.
    EndFirst,
    /// Accept and end the first stream at once, and refuse later ones.
    EndThenRefuse,
}

/// The probe server.  Its tools report what the client sent, or ask the
/// client for input.
///
/// - `capabilities`, `meta`: the client's capabilities and `_meta`, as JSON.
/// - `sample`: asks for a completion of the prompt "hi", and returns the
///   client's answer.
/// - `roots`: asks for the client's roots, and returns the answer.
/// - `announce`: sends every kind of change notification outside of any
///   stream.
/// - `ask_url`: asks the client to open a URL, by URL mode elicitation, and
///   returns the answer.
/// - `never`: does not answer.
/// - `stateful`: asks the client to call again with a `requestState`, and
///   returns the state it gets back.
/// - `endless`: asks for another call with a state each time.
/// - `task`: answers with a task, which the client does not poll.
/// - `empty`: asks for input without saying what.
/// - any other name: asks for a name by elicitation, and returns the answer.
#[derive(Clone)]
pub(crate) struct Probe {
    pub(crate) capabilities: ServerCapabilities,
    pub(crate) listen: Listen,
    /// Gains a permit each time a stream the client opened is cancelled.
    pub(crate) cancelled: Arc<Semaphore>,
    /// The streams the client has asked for.
    streams: Arc<AtomicUsize>,
}

impl Probe {
    /// A probe that serves tools, resources, and prompts, announces list
    /// changes and resource subscriptions, and accepts every stream.
    pub(crate) fn announcing_changes() -> Self {
        let capabilities = ServerCapabilities::builder()
            .enable_tools()
            .enable_tool_list_changed()
            .enable_prompts()
            .enable_prompts_list_changed()
            .enable_resources()
            .enable_resources_list_changed()
            .enable_resources_subscribe()
            .enable_completions()
            .build();
        Probe {
            capabilities,
            listen: Listen::Accept,
            cancelled: Arc::new(Semaphore::new(0)),
            streams: Arc::default(),
        }
    }

    /// A probe with tools only: no list changes, no subscriptions.
    pub(crate) fn tools_only() -> Self {
        Probe {
            capabilities: ServerCapabilities::builder().enable_tools().build(),
            listen: Listen::Accept,
            cancelled: Arc::new(Semaphore::new(0)),
            streams: Arc::default(),
        }
    }

    pub(crate) fn listening(self, listen: Listen) -> Self {
        Probe { listen, ..self }
    }
}

fn text(text: String) -> CallToolResponse {
    CallToolResult::success(vec![ContentBlock::text(text)]).into()
}

fn roots_request() -> InputRequests {
    [(
        "roots".to_owned(),
        InputRequest::ListRoots(ListRootsRequest::default()),
    )]
    .into()
}

fn asking(name: &str, request: InputRequest) -> CallToolResponse {
    InputRequiredResult::from_input_requests([(name.to_owned(), request)].into()).into()
}

impl ServerHandler for Probe {
    fn get_info(&self) -> ServerConfig {
        ServerConfig::new(self.capabilities.clone())
    }

    fn supported_protocol_versions(&self) -> std::borrow::Cow<'static, [ProtocolVersion]> {
        std::borrow::Cow::Borrowed(&[ProtocolVersion::V_2026_07_28])
    }

    async fn call_tool(
        &self,
        request: CallToolRequestParams,
        context: RequestContext<RoleServer>,
    ) -> Result<CallToolResponse, ErrorData> {
        let responses = request.input_responses.as_ref();
        // The tool's answer once the client has responded to `name`, and
        // otherwise the request for it.
        let ask = |name: &str, request: fn() -> InputRequest| {
            let answer = responses.and_then(|responses| responses.get(name));
            answer.map_or_else(
                || asking(name, request()),
                |answer| text(json!(answer).to_string()),
            )
        };
        Ok(match request.name.as_ref() {
            "capabilities" => text(json!(context.client_capabilities()).to_string()),
            "meta" => text(json!(*context.meta).to_string()),
            "sample" => ask("model", sample_request),
            "roots" => ask("roots", || {
                InputRequest::ListRoots(ListRootsRequest::default())
            }),
            "stateful" => match request.request_state {
                None => InputRequiredResult::from_request_state("s1").into(),
                Some(state) => text(format!("done:{state}")),
            },
            "endless" => InputRequiredResult::from_request_state("again").into(),
            "task" => CallToolResponse::Task(CreateTaskResult::new(Task::new(
                "t1",
                TaskStatus::Working,
                "2026-01-01T00:00:00Z",
                "2026-01-01T00:00:00Z",
            ))),
            "empty" => InputRequiredResult::new(None, None).into(),
            "ask_url" => ask("url", || InputRequest::Elicitation(url_elicit())),
            "announce" => {
                announce(&context.peer).await;
                text("announced".to_owned())
            }
            _ => ask("name", || InputRequest::Elicitation(elicit())),
        })
    }

    async fn get_prompt(
        &self,
        request: GetPromptRequestParams,
        _: RequestContext<RoleServer>,
    ) -> Result<GetPromptResponse, ErrorData> {
        let answer = request
            .input_responses
            .as_ref()
            .and_then(|r| r.get("roots"));
        Ok(answer.map_or_else(
            || InputRequiredResult::from_input_requests(roots_request()).into(),
            |answer| {
                GetPromptResult::new(vec![])
                    .with_description(answer.to_string())
                    .into()
            },
        ))
    }

    async fn read_resource(
        &self,
        request: ReadResourceRequestParams,
        _: RequestContext<RoleServer>,
    ) -> Result<ReadResourceResponse, ErrorData> {
        let answer = request
            .input_responses
            .as_ref()
            .and_then(|r| r.get("roots"));
        Ok(answer.map_or_else(
            || InputRequiredResult::from_input_requests(roots_request()).into(),
            |answer| {
                let contents = ResourceContents::text(answer.to_string(), request.uri.clone());
                ReadResourceResult::new(vec![contents]).into()
            },
        ))
    }

    async fn complete(
        &self,
        request: CompleteRequestParams,
        _: RequestContext<RoleServer>,
    ) -> Result<CompleteResult, ErrorData> {
        let echoed = json!({
            "ref": request.r#ref,
            "argument": request.argument,
            "context": request.context,
        });
        let values = vec![echoed.to_string()];
        Ok(CompleteResult::new(CompletionInfo::new(values).unwrap()))
    }

    fn accepted_subscription_filter(
        &self,
        requested: &SubscriptionFilter,
    ) -> Option<SubscriptionFilter> {
        let earlier = self.streams.fetch_add(1, Ordering::SeqCst);
        match self.listen {
            Listen::Accept | Listen::EndFirst => Some(requested.supported_by(&self.capabilities)),
            Listen::EndThenRefuse => {
                (earlier == 0).then(|| requested.supported_by(&self.capabilities))
            }
            Listen::Unimplemented => None,
            Listen::DropAll => Some(SubscriptionFilter::new()),
        }
    }

    /// Sends one notification of each kind the stream accepted, then waits
    /// for the client to cancel it.
    async fn listen(&self, context: SubscriptionContext) -> Result<(), ErrorData> {
        let accepted = context.accepted().clone();
        let sink = context.sink();
        if accepted.tools_list_changed == Some(true) {
            sink.notify_tool_list_changed().await.unwrap();
        }
        if accepted.prompts_list_changed == Some(true) {
            sink.notify_prompt_list_changed().await.unwrap();
        }
        if accepted.resources_list_changed == Some(true) {
            sink.notify_resource_list_changed().await.unwrap();
        }
        for uri in accepted.resource_subscriptions.iter().flatten() {
            sink.notify_resource_updated(uri).await.unwrap();
        }
        let first = self.streams.load(Ordering::SeqCst) == 1;
        let ends = match self.listen {
            Listen::EndFirst | Listen::EndThenRefuse => first,
            _ => false,
        };
        if ends {
            return Ok(());
        }
        context.cancelled().await;
        self.cancelled.add_permits(1);
        Ok(())
    }
}

/// Waits until a stream has been cancelled, which the client does when it
/// drops the stream.
pub(crate) async fn cancellation(cancelled: &Semaphore) {
    let wait = cancelled.acquire();
    let permit = tokio::time::timeout(Duration::from_secs(30), wait).await;
    permit.unwrap().unwrap().forget();
}

/// Sends a notification of each kind to the client, as a server does that
/// has no stream to put them on.
async fn announce(peer: &rmcp::Peer<RoleServer>) {
    peer.notify_tool_list_changed().await.unwrap();
    peer.notify_prompt_list_changed().await.unwrap();
    peer.notify_resource_list_changed().await.unwrap();
    let update = ResourceUpdatedNotificationParam::new("file:///unrouted");
    peer.notify_resource_updated(update).await.unwrap();
}

fn sample_request() -> InputRequest {
    let content = SamplingMessageContentBlock::text("hi");
    let params =
        CreateMessageRequestParams::new(vec![SamplingMessage::new(Role::User, content)], 10);
    InputRequest::CreateMessage(CreateMessageRequest::new(params))
}

fn url_elicit() -> ElicitRequest {
    ElicitRequest::new(ElicitRequestParams::UrlElicitationParams {
        meta: None,
        message: "Sign in".to_owned(),
        url: "https://example.com/connect".to_owned(),
        elicitation_id: "connect-1".to_owned(),
    })
}

fn elicit() -> ElicitRequest {
    let schema = json!({ "type": "object", "properties": { "name": { "type": "string" } } });
    ElicitRequest::new(ElicitRequestParams::FormElicitationParams {
        meta: None,
        message: "name?".to_owned(),
        requested_schema: serde_json::from_value(schema).unwrap(),
    })
}

/// A client built by `builder`, connected to `probe` in memory, and the
/// task that serves the probe, which ends once the client closes.
pub(crate) async fn connect(
    probe: Probe,
    builder: ClientBuilder,
) -> (Result<Client, ClientError>, JoinHandle<()>) {
    let (server_io, client_io) = tokio::io::duplex(4096);
    let server = tokio::spawn(async move {
        if let Ok(service) = probe.serve(server_io).await {
            let _ = service.waiting().await;
        }
    });
    let options = ConnectOptions {
        handlers: builder.handlers,
        ..ConnectOptions::default()
    };
    let opening = async {
        let connection = Connection::over(client_io, options).await?;
        connection.start_listening().await
    };
    let client = opening.await.map(|connection| Client { connection });
    (client, server)
}

/// The text of a tool result, decoded as JSON.
pub(crate) fn json_of(result: &crate::client::ToolCallResult) -> Value {
    serde_json::from_str(result.text().unwrap()).unwrap()
}

/// An extension that declares `acme/audit` and tags requests with the name
/// of whoever is acting.
pub(crate) struct Audit(pub(crate) &'static str);

impl super::ClientExtension for Audit {
    fn identifier(&self) -> &'static str {
        "acme/audit"
    }

    fn settings(&self) -> rmcp::model::JsonObject {
        json!({ "level": "full" })
            .as_object()
            .cloned()
            .unwrap_or_default()
    }

    fn request_meta(&self, method: &str) -> rmcp::model::JsonObject {
        let meta = json!({ "acme/actor": self.0, "acme/method": method });
        meta.as_object().cloned().unwrap_or_default()
    }
}

/// An elicitation handler that accepts.
pub(crate) fn accepting(
    _: ElicitRequestParams,
) -> impl Future<Output = ElicitResult> + Send + 'static {
    std::future::ready(ElicitResult::new(ElicitationAction::Accept))
}

/// A sampling handler that answers with a fixed completion.
pub(crate) async fn model_answer(
    _: CreateMessageRequestParams,
) -> Result<CreateMessageResult, ProtocolError> {
    let content = SamplingMessageContentBlock::text("a completion");
    let message = SamplingMessage::new(Role::Assistant, content);
    Ok(CreateMessageResult::new(message, "stub-model".to_owned()))
}
