//! A handler calls the server's own components through the middleware.

use std::sync::{Arc, Mutex, PoisonError};

use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;
use tokio_util::sync::CancellationToken;

use crate::{
    Context, FastMCP, ProtocolError,
    client::Client,
    elicitation::Elicitation,
    middleware::{Middleware, Next, RequestError},
    prompts::{Arguments, Prompt},
    protocol::{ElicitResult, ElicitationAction, ReadResourceRequestParams, ReadResourceResponse},
    resources::{Params, Resource, ResourceError},
    tools::Tool,
};

#[derive(Deserialize, JsonSchema)]
struct Empty {}

#[derive(Deserialize, JsonSchema)]
struct Confirm {
    #[expect(dead_code, reason = "read by the schema only")]
    confirmed: bool,
}

/// Records the URI of every read that reaches it.
#[derive(Clone, Default)]
struct Reads(Arc<Mutex<Vec<String>>>);

impl Reads {
    fn uris(&self) -> Vec<String> {
        self.0
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .clone()
    }
}

impl Middleware for Reads {
    async fn on_read_resource(
        &self,
        params: ReadResourceRequestParams,
        ctx: Context,
        next: Next<ReadResourceRequestParams, ReadResourceResponse>,
    ) -> Result<ReadResourceResponse, RequestError> {
        let uri = params.uri.clone();
        self.0
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .push(uri);
        next.run(params, ctx).await
    }
}

/// A server with one of each component, plus a tool `probe` that runs
/// `body` and returns the text it produces.
fn server<Fut>(body: impl Fn(Context) -> Fut + Send + Sync + 'static) -> FastMCP
where
    Fut: Future<Output = String> + Send + 'static,
{
    let probe = Tool::new("probe", move |ctx: Context, _: Empty| body(ctx));
    let note = |_: Context, _: Params| async { "a note".to_owned() };
    FastMCP::new("s")
        .tool(probe)
        .resource(Resource::new("file:///a", note).unwrap())
        .resource(Resource::new("file:///t/{id}", note).unwrap())
        .prompt(Prompt::new("p", |_: Context, _: Arguments| async { "hi" }))
}

async fn probe(mcp: &FastMCP) -> String {
    let client = Client::builder()
        .on_elicitation(|_| async { ElicitResult::new(ElicitationAction::Accept) })
        .connect(mcp)
        .await
        .unwrap();
    let result = client.call_tool("probe", json!({})).await.unwrap();
    client.close().await.unwrap();
    result.text().unwrap().to_owned()
}

#[tokio::test]
async fn a_handler_lists_every_kind_of_component() {
    let mcp = server(|ctx| async move {
        let tools = ctx.list_tools().await.unwrap();
        let resources = ctx.list_resources().await.unwrap();
        let templates = ctx.list_resource_templates().await.unwrap();
        let prompts = ctx.list_prompts().await.unwrap();
        format!(
            "{} {} {} {}",
            tools[0].name, resources[0].uri, templates[0].uri_template, prompts[0].name
        )
    });

    assert_eq!(probe(&mcp).await, "probe file:///a file:///t/{id} p");
}

#[tokio::test]
async fn a_list_is_not_paged() {
    let mcp = server(|ctx| async move { ctx.list_tools().await.unwrap().len().to_string() })
        .list_page_size(1)
        .tool(Tool::new("other", |_: Context, _: Empty| async {}));

    assert_eq!(probe(&mcp).await, "2");
}

#[tokio::test]
async fn a_handler_reads_a_resource_and_renders_a_prompt() {
    let mcp = server(|ctx| async move {
        let read = ctx.read_resource("file:///t/7").await.unwrap();
        let prompt = ctx.get_prompt("p", None).await.unwrap();
        format!("{} {}", read.contents.len(), prompt.messages.len())
    });

    assert_eq!(probe(&mcp).await, "1 1");
}

#[tokio::test]
async fn an_in_process_read_runs_through_the_middleware() {
    let reads = Reads::default();
    let mcp = server(|ctx| async move {
        ctx.read_resource("file:///a").await.unwrap();
        String::new()
    })
    .middleware(reads.clone());

    probe(&mcp).await;

    assert_eq!(reads.uris(), ["file:///a"]);
}

#[tokio::test]
async fn an_unknown_component_is_the_error_a_client_would_get() {
    let mcp = server(|ctx| async move {
        let resource = ctx.read_resource("file:///missing").await.unwrap_err();
        let prompt = ctx.get_prompt("missing", None).await.unwrap_err();
        let code = |error: RequestError| error.as_protocol().map(ProtocolError::code);
        format!("{:?} {:?}", code(resource), code(prompt))
    });

    assert_eq!(probe(&mcp).await, "Some(-32002) Some(-32602)");
}

#[tokio::test]
async fn a_resource_that_reads_itself_fails_instead_of_overflowing_the_stack() {
    let looping = Resource::new("file:///loop", |ctx: Context, _: Params| async move {
        let inner = ctx.read_resource("file:///loop").await?;
        Ok::<_, ResourceError>(format!("{}", inner.contents.len()))
    })
    .unwrap();
    let mcp = server(|ctx| async move {
        let error = ctx.read_resource("file:///loop").await.unwrap_err();
        error.to_string()
    })
    .resource(looping);

    let message = probe(&mcp).await;

    assert!(message.contains("nest too deeply"), "{message}");
}

#[tokio::test]
async fn a_resource_that_asks_for_input_cannot_be_read_in_process() {
    let asks = Resource::new("file:///asks", |ctx: Context, _: Params| async move {
        let answer = ctx.elicit::<Confirm>("confirm", "Sure?")?;
        Ok::<_, ResourceError>(matches!(answer, Elicitation::Accept(_)).to_string())
    })
    .unwrap();
    let mcp = server(|ctx| async move {
        let error = ctx.read_resource("file:///asks").await.unwrap_err();
        error.to_string()
    })
    .resource(asks);

    let message = probe(&mcp).await;

    assert!(message.contains("asks the client for input"), "{message}");
}

#[tokio::test]
async fn a_prompt_that_asks_for_input_cannot_be_rendered_in_process() {
    let asks = Prompt::new("asks", |ctx: Context, _: Arguments| async move {
        ctx.elicit::<Confirm>("confirm", "Sure?")?;
        Ok::<_, crate::prompts::PromptError>("x")
    });
    let mcp = server(|ctx| async move {
        let error = ctx.get_prompt("asks", None).await.unwrap_err();
        error.to_string()
    })
    .prompt(asks);

    let message = probe(&mcp).await;

    assert!(message.contains("asks the client for input"), "{message}");
}

pub(super) fn detached(mcp: &FastMCP) -> Context {
    let snapshot = super::snapshot();
    Context::detached(&mcp.handle(), snapshot, (), CancellationToken::new()).unwrap()
}

#[tokio::test]
async fn a_detached_context_reads_from_a_server_that_never_started() {
    let mcp = server(|_| async { String::new() });

    let read = detached(&mcp).read_resource("file:///a").await;

    assert!(read.is_ok());
}

#[tokio::test]
async fn a_detached_context_cannot_read_once_the_server_has_stopped_until_it_restarts() {
    let mcp = server(|_| async { String::new() });
    let ctx = detached(&mcp);
    let running = mcp.start().await.unwrap();
    let while_running = ctx.read_resource("file:///a").await.is_ok();
    running.stop().await;

    let stopped = ctx.read_resource("file:///a").await.unwrap_err();
    let again = mcp.start().await.unwrap();
    let restarted = ctx.read_resource("file:///a").await.is_ok();
    again.stop().await;

    assert_eq!(
        (while_running, stopped.to_string(), restarted),
        (true, "the server has shut down".to_owned(), true)
    );
}

#[tokio::test]
async fn a_live_handler_cannot_call_in_process_once_the_server_has_stopped() {
    let (tx, mut rx) = tokio::sync::mpsc::unbounded_channel();
    let mcp = server(move |ctx| {
        let tx = tx.clone();
        async move {
            tx.send(ctx).unwrap();
            String::new()
        }
    });
    probe(&mcp).await;
    let escaped = rx.recv().await.unwrap();

    let read = escaped.read_resource("file:///a").await.unwrap_err();

    assert_eq!(read.to_string(), "the server has shut down");
}

/// A resource whose handler fails with an error the client should not see.
fn leaky() -> Resource {
    Resource::new("file:///leaky", |_: Context, _: Params| async {
        Err::<String, _>(std::io::Error::other("db password is hunter2"))?;
        Ok::<_, ResourceError>(String::new())
    })
    .unwrap()
}

#[rstest::rstest]
#[case::masking(true, "Error reading resource 'file:///leaky'")]
#[case::not_masking(false, "db password is hunter2")]
#[tokio::test]
async fn an_unexpected_error_is_masked_as_the_server_masks(
    #[case] mask: bool,
    #[case] expected: &str,
) {
    let mcp = server(|ctx| async move {
        let error = ctx.read_resource("file:///leaky").await.unwrap_err();
        error.to_string()
    })
    .mask_error_details(mask)
    .resource(leaky());

    let message = probe(&mcp).await;

    assert!(message.contains(expected), "{message}");
    assert_eq!(message.contains("hunter2"), !mask, "{message}");
}

#[tokio::test]
async fn a_masked_prompt_error_hides_the_cause() {
    let leaky = Prompt::new("leaky", |_: Context, _: Arguments| async {
        Err::<String, _>(std::io::Error::other("db password is hunter2"))?;
        Ok::<_, crate::prompts::PromptError>(String::new())
    });
    let mcp = server(|ctx| async move {
        let error = ctx.get_prompt("leaky", None).await.unwrap_err();
        error.to_string()
    })
    .mask_error_details(true)
    .prompt(leaky);

    let message = probe(&mcp).await;

    assert_eq!(message, "Error rendering prompt 'leaky'");
}

#[derive(Clone)]
struct Marker(&'static str);

/// Stores a `Marker` and a `Leaked` of its own around every resource read.
struct Marks;

impl Middleware for Marks {
    async fn on_read_resource(
        &self,
        params: ReadResourceRequestParams,
        ctx: Context,
        next: Next<ReadResourceRequestParams, ReadResourceResponse>,
    ) -> Result<ReadResourceResponse, RequestError> {
        ctx.insert(Marker("read"));
        ctx.insert(Leaked);
        next.run(params, ctx).await
    }
}

#[derive(Clone)]
struct Leaked;

#[tokio::test]
async fn a_nested_call_reads_the_callers_values_and_does_not_overwrite_them() {
    let mcp = server(|ctx| async move {
        ctx.insert(Marker("tool"));
        ctx.read_resource("file:///a").await.unwrap();
        let after = ctx.get::<Marker>().unwrap().0;
        let leaked = ctx.get::<Leaked>().is_some();
        format!("{after} {leaked}")
    })
    .middleware(Marks);

    assert_eq!(probe(&mcp).await, "tool false");
}

#[tokio::test]
async fn a_nested_call_sees_what_the_caller_stored() {
    let seen = Arc::new(Mutex::new(String::new()));
    let record = Arc::clone(&seen);
    let note = move |ctx: Context, _: Params| {
        let record = Arc::clone(&record);
        async move {
            let marker = ctx.get::<Marker>().map_or("none", |marker| marker.0);
            record
                .lock()
                .unwrap_or_else(PoisonError::into_inner)
                .push_str(marker);
            "a note".to_owned()
        }
    };
    let mcp = server(|ctx| async move {
        ctx.insert(Marker("tool"));
        ctx.read_resource("file:///seen").await.unwrap();
        String::new()
    })
    .resource(Resource::new("file:///seen", note).unwrap());

    probe(&mcp).await;

    assert_eq!(*seen.lock().unwrap(), "tool");
}

/// Fails every list with an error whose text should stay hidden.
struct FailsLists;

fn leak() -> RequestError {
    std::io::Error::other("db password is hunter2").into()
}

impl Middleware for FailsLists {
    fn on_list_tools(
        &self,
        _: Context,
        _: Next<(), Vec<crate::protocol::Tool>>,
    ) -> impl Future<Output = Result<Vec<crate::protocol::Tool>, RequestError>> + Send {
        std::future::ready(Err(leak()))
    }

    fn on_list_resources(
        &self,
        _: Context,
        _: Next<(), Vec<crate::protocol::Resource>>,
    ) -> impl Future<Output = Result<Vec<crate::protocol::Resource>, RequestError>> + Send {
        std::future::ready(Err(leak()))
    }

    fn on_list_resource_templates(
        &self,
        _: Context,
        _: Next<(), Vec<crate::protocol::ResourceTemplate>>,
    ) -> impl Future<Output = Result<Vec<crate::protocol::ResourceTemplate>, RequestError>> + Send
    {
        std::future::ready(Err(leak()))
    }

    fn on_list_prompts(
        &self,
        _: Context,
        _: Next<(), Vec<crate::protocol::Prompt>>,
    ) -> impl Future<Output = Result<Vec<crate::protocol::Prompt>, RequestError>> + Send {
        std::future::ready(Err(leak()))
    }
}

#[tokio::test]
async fn a_masked_list_error_hides_the_cause() {
    let mcp = server(|ctx| async move {
        let errors = [
            ctx.list_tools().await.err(),
            ctx.list_resources().await.err(),
            ctx.list_resource_templates().await.err(),
            ctx.list_prompts().await.err(),
        ];
        errors.map(|error| error.unwrap().to_string()).join(", ")
    })
    .mask_error_details(true)
    .middleware(FailsLists);

    assert_eq!(
        probe(&mcp).await,
        "Error listing tools, Error listing resources, Error listing resource templates, Error listing prompts"
    );
}
