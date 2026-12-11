//! What the generic hooks see, and what happens when a hook passes on a
//! message or a reply of another request.

use std::sync::{Arc, Mutex, PoisonError};

use futures::future::BoxFuture;
use rmcp::model::{CreateTaskResult, Task, TaskStatus};
use serde_json::{Value, json};

use super::{
    Seen, echo,
    hooks::{Request, full, send},
    server,
};
use crate::{
    Context, FastMCP,
    client::Client,
    extension::{ServerExtension, ToolCallNext},
    middleware::{Message, MessageNext, Middleware, Next, Reply, RequestError, next::Continue},
    protocol::{CallToolRequestParams, CallToolResponse},
};

/// Records what `on_request` sees of each request.
struct Reads(Arc<Mutex<Vec<Value>>>);

impl Middleware for Reads {
    async fn on_request(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        let ctx = message.context().map(Context::method);
        let seen = json!({
            "method": message.method(),
            "notification": message.is_notification(),
            "context": ctx,
            "params": message.params(),
        });
        self.0
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .push(seen);
        next.run(message).await
    }
}

#[tokio::test]
async fn a_generic_hook_reads_the_request() {
    let seen = Arc::new(Mutex::new(Vec::new()));
    let client = Client::connect(&full(Reads(Arc::clone(&seen))))
        .await
        .unwrap();

    client.call_tool("echo", json!({ "n": 1 })).await.unwrap();
    client.list_tools().await.unwrap();
    send(&client, Request::Custom).await;
    client.close().await.unwrap();

    let seen = seen.lock().unwrap().clone();
    assert_eq!(
        seen[1..],
        [
            json!({
                "method": "tools/call",
                "notification": false,
                "context": "tools/call",
                "params": { "name": "echo", "arguments": { "n": 1 } }
            }),
            json!({
                "method": "tools/list",
                "notification": false,
                "context": "tools/list",
                "params": null
            }),
            json!({
                "method": "x/echo",
                "notification": false,
                "context": "x/echo",
                "params": { "k": 1 }
            })
        ]
    );
}

/// Passes on the first message it saw, the discovery request's, in place
/// of every later one.
#[derive(Default)]
struct PassesKept(Mutex<Option<Message>>);

impl Middleware for PassesKept {
    async fn on_message(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        let kept = self.0.lock().unwrap().get_or_insert(message).clone();
        next.run(kept).await
    }
}

#[tokio::test]
async fn a_message_of_another_request_fails_the_request() {
    let client = Client::connect(&server(PassesKept::default()))
        .await
        .unwrap();

    let error = client.call_tool("echo", json!({})).await.unwrap_err();
    client.close().await.unwrap();

    assert!(
        error
            .to_string()
            .contains("a message or a reply of another kind of request"),
        "{error}"
    );
}

/// Keeps the discovery request's reply, and returns it for the next
/// request.
#[derive(Default)]
struct ReturnsKept(Mutex<Option<Reply>>);

impl Middleware for ReturnsKept {
    async fn on_message(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        let kept = self.0.lock().unwrap().take();
        if let Some(reply) = kept {
            return Ok(reply);
        }
        let reply = next.run(message.clone()).await?;
        *self.0.lock().unwrap() = Some(reply);
        next.run(message).await
    }
}

#[tokio::test]
async fn a_reply_of_another_request_fails_the_request() {
    let client = Client::connect(&server(ReturnsKept::default()))
        .await
        .unwrap();

    let error = client.call_tool("echo", json!({})).await.unwrap_err();
    client.close().await.unwrap();

    assert!(
        error
            .to_string()
            .contains("a message or a reply of another kind of request"),
        "{error}"
    );
}

/// Answers every call with a task, as the tasks extension does.
struct Tasks;

impl ServerExtension for Tasks {
    fn identifier(&self) -> &'static str {
        "test.example/tasks"
    }

    fn intercept_tool_call(
        &self,
        _: CallToolRequestParams,
        _: Context,
        _: ToolCallNext,
    ) -> impl Future<Output = Result<CallToolResponse, RequestError>> + Send {
        let task = Task::new("1", TaskStatus::Working, "now", "now");
        std::future::ready(Ok(CreateTaskResult::new(task).into()))
    }
}

/// Records the kind of each call's response.
struct Kinds(Seen);

impl Middleware for Kinds {
    async fn on_call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        let response = next.run(params, ctx).await?;
        let kind = matches!(response, CallToolResponse::Task(_));
        self.0.push(format!("task {kind}"));
        Ok(response)
    }
}

#[tokio::test]
async fn a_task_result_passes_through_the_call_hook() {
    let seen = Seen::default();
    let mcp = FastMCP::new("s")
        .tool(echo())
        .extension(Tasks)
        .middleware(Kinds(seen.clone()));
    let client = Client::connect(&mcp).await.unwrap();

    let _ = client.call_tool_raw("echo", json!({})).await;
    client.close().await.unwrap();

    assert_eq!(seen.take(), ["task true"]);
}

/// The end of a chain, which answers every message with an empty reply.
struct Ends;

impl Continue for Ends {
    fn run(&self, _: Message) -> BoxFuture<'static, Result<Reply, RequestError>> {
        Box::pin(std::future::ready(Ok(Reply(Box::new(())))))
    }
}

#[test]
fn the_chain_types_show_in_debug() {
    let mcp = server(super::Defaults);
    let message = Message::new("m", None, Box::new(Some(json!({ "k": 1 }))));
    let next: Next<(), ()> = Next::new(|(), _| Box::pin(std::future::ready(Ok(()))));
    let message_next = MessageNext(Arc::new(Ends));

    let shown = [
        format!("{mcp:?}"),
        format!("{message:?}"),
        format!("{:?}", next.clone()),
        format!("{message_next:?}"),
        format!("{:?}", Reply(Box::new(()))),
    ];

    assert!(shown[0].contains("middleware: [\"fastmcp::middleware::tests::Defaults\"]"));
    assert_eq!(
        shown[1..],
        [
            r#"Message { method: "m", params: Some(Object {"k": Number(1)}), .. }"#,
            "Next { .. }",
            "MessageNext { .. }",
            "Reply { .. }"
        ]
    );
}
