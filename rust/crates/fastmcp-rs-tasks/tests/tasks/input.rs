//! Tasks that ask for input: `input_required` with the requests, and
//! `tasks/update` with the answers, one round or several.

use crate::harness;

use std::{sync::Arc, time::Duration};

use fastmcp::{
    Context, FastMCP,
    client::Client,
    elicitation::{Elicitation, InputRequired},
    protocol::{ElicitRequest, ElicitRequestParams, ElicitResult, InputRequest},
    tools::{Tool, ToolError},
};
use fastmcp_tasks::TasksExtension;
use harness::{connect_with, request_keys, result_text, settle, start, update};
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::{Value, json};
use tokio::sync::Notify;

#[derive(Deserialize, JsonSchema)]
struct Empty {}

#[derive(Deserialize, JsonSchema)]
struct Name {
    name: String,
}

/// A task tool that asks for a name, then for a color in a second round.
fn two_rounds() -> Tool {
    Tool::new("ask", |ctx: Context, _: Empty| async move {
        let Elicitation::Accept(Name { name }) = ctx.elicit::<Name>("name", "Who?")? else {
            return Ok::<_, ToolError>("declined".to_owned());
        };
        let color = ctx.elicit_value::<String>("color", "Color?")?;
        Ok(format!("{name} likes {color:?}"))
    })
    .task(true)
}

/// A form that asks for one string, `field`.
fn ask_for(field: &str) -> InputRequest {
    let schema = json!({ "type": "object", "properties": { field: { "type": "string" } } });
    InputRequest::Elicitation(ElicitRequest::new(
        ElicitRequestParams::FormElicitationParams {
            meta: None,
            message: format!("{field}?"),
            requested_schema: serde_json::from_value(schema).unwrap(),
        },
    ))
}

/// A task tool that asks two questions at once, as the conformance
/// suite's `multi_input` does.
fn both_at_once() -> Tool {
    Tool::new("both", |ctx: Context, _: Empty| async move {
        let first = ctx.input_response::<ElicitResult>("first");
        let second = ctx.input_response::<ElicitResult>("second");
        let (Some(first), Some(second)) = (first, second) else {
            let asked = [
                ("first".to_owned(), ask_for("first")),
                ("second".to_owned(), ask_for("second")),
            ];
            return Err(ToolError::input_required(InputRequired::new(asked)));
        };
        Ok::<_, ToolError>(format!("{:?} {:?}", first.content, second.content))
    })
    .task(true)
}

#[expect(clippy::panic, reason = "a direct elicitation fails this task test")]
async fn with_input(mcp: &FastMCP) -> Client {
    let builder =
        Client::builder().on_elicitation(|_| async { panic!("a task asks through tasks/get") });
    connect_with(builder, mcp).await
}

async fn client(tool: Tool) -> Client {
    let mcp = FastMCP::new("s")
        .tool(tool)
        .extension(TasksExtension::new().name(harness::docket_name()));
    with_input(&mcp).await
}

fn accept(content: &Value) -> Value {
    json!({ "action": "accept", "content": content })
}

#[tokio::test]
async fn a_task_asks_through_tasks_get_and_resumes_with_the_answers() {
    let client = client(two_rounds()).await;
    let id = start(&client, "ask", json!({})).await;

    let first = settle(&client, &id).await;
    let [name_key] = request_keys(&first).try_into().unwrap();
    update(
        &client,
        &id,
        json!({ name_key.clone(): accept(&json!({ "name": "Ada" })) }),
    )
    .await
    .unwrap();
    let second = settle(&client, &id).await;
    let [color_key] = request_keys(&second).try_into().unwrap();
    update(
        &client,
        &id,
        json!({ color_key.clone(): accept(&json!({ "value": "teal" })) }),
    )
    .await
    .unwrap();
    let done = settle(&client, &id).await;

    assert_eq!(
        (
            &first["status"],
            &first["inputRequests"][&name_key]["method"],
            name_key.starts_with(&format!("{id}:")),
            name_key != color_key,
            result_text(&done)
        ),
        (
            &json!("input_required"),
            &json!("elicitation/create"),
            true,
            true,
            "Ada likes Accept(\"teal\")"
        )
    );
}

#[tokio::test]
async fn a_partial_update_leaves_the_rest_outstanding() {
    let client = client(both_at_once()).await;
    let id = start(&client, "both", json!({})).await;
    let asked = settle(&client, &id).await;
    let key_for = |question: &str| {
        let keys = request_keys(&asked);
        let message = format!("{question}?");
        keys.into_iter()
            .find(|key| asked["inputRequests"][key]["params"]["message"] == message)
            .unwrap()
    };
    let (first, second) = (key_for("first"), key_for("second"));

    update(
        &client,
        &id,
        json!({ first: accept(&json!({ "first": "x" })) }),
    )
    .await
    .unwrap();
    let partial = settle(&client, &id).await;
    update(
        &client,
        &id,
        json!({ second.clone(): accept(&json!({ "second": "y" })) }),
    )
    .await
    .unwrap();
    let done = settle(&client, &id).await;

    assert_eq!(
        (request_keys(&partial), result_text(&done)),
        (
            vec![second],
            r#"Some(Object {"first": String("x")}) Some(Object {"second": String("y")})"#
        )
    );
}

#[tokio::test]
async fn answers_to_keys_the_task_is_not_waiting_on_are_ignored() {
    let client = client(two_rounds()).await;
    let id = start(&client, "ask", json!({})).await;
    let asked = settle(&client, &id).await;

    update(
        &client,
        &id,
        json!({ "made-up": accept(&json!({ "name": "Eve" })) }),
    )
    .await
    .unwrap();
    let after = settle(&client, &id).await;

    assert_eq!(request_keys(&after), request_keys(&asked));
}

#[tokio::test]
async fn an_update_to_a_task_that_is_not_waiting_does_nothing() {
    let tool = Tool::new("quick", |_: Context, _: Empty| async { "quick" }).task(true);
    let client = client(tool).await;
    let id = start(&client, "quick", json!({})).await;
    settle(&client, &id).await;

    update(&client, &id, json!({ "k": accept(&json!({})) }))
        .await
        .unwrap();
    let after = settle(&client, &id).await;

    assert_eq!(result_text(&after), "quick");
}

#[tokio::test]
async fn a_cancelled_task_waiting_for_input_is_cancelled() {
    let client = client(two_rounds()).await;
    let id = start(&client, "ask", json!({})).await;
    let asked = settle(&client, &id).await;
    let [key] = request_keys(&asked).try_into().unwrap();

    harness::cancel(&client, &id).await.unwrap();
    update(
        &client,
        &id,
        json!({ key: accept(&json!({ "name": "Ada" })) }),
    )
    .await
    .unwrap();
    let after = harness::get(&client, &id).await.unwrap();

    assert_eq!(
        (&after["status"], after.get("inputRequests")),
        (&json!("cancelled"), None)
    );
}

#[tokio::test]
async fn a_removed_tool_no_longer_exposes_its_questions() {
    let mcp = FastMCP::new("s")
        .tool(two_rounds())
        .extension(TasksExtension::new().name(harness::docket_name()));
    let client = with_input(&mcp).await;
    let id = start(&client, "ask", json!({})).await;
    assert_eq!(settle(&client, &id).await["status"], "input_required");

    mcp.handle().remove_tool("ask");

    assert_eq!(
        harness::get(&client, &id).await.unwrap_err(),
        (-32603, "Component not found for task: tool:ask".to_owned())
    );
}

#[tokio::test]
async fn a_caller_who_lost_access_cannot_resume_the_task() {
    use fastmcp::auth::{AuthCheck, AuthContext};
    use std::sync::atomic::{AtomicBool, Ordering};

    let allowed = Arc::new(AtomicBool::new(true));
    let permission = Arc::clone(&allowed);
    let check = AuthCheck::new(move |_: &AuthContext<'_>| permission.load(Ordering::SeqCst));
    let client = client(two_rounds().auth(check)).await;
    let id = start(&client, "ask", json!({})).await;
    let [key] = request_keys(&settle(&client, &id).await)
        .try_into()
        .unwrap();

    allowed.store(false, Ordering::SeqCst);
    let refused = update(
        &client,
        &id,
        json!({key.clone(): accept(&json!({"name": "Ada"}))}),
    )
    .await;
    allowed.store(true, Ordering::SeqCst);

    assert_eq!(
        refused.unwrap_err(),
        (-32603, "Component not found for task: tool:ask".to_owned())
    );
    assert_eq!(request_keys(&settle(&client, &id).await), vec![key]);
}

fn replica(name: &str, key: u8) -> FastMCP {
    FastMCP::new("reports")
        .tool(two_rounds())
        .request_state_key([key; 32])
        .extension(TasksExtension::new().url("memory://").name(name))
}

#[rstest::rstest]
#[case::shared_key(1, "input_required")]
#[case::different_key(2, "failed")]
#[tokio::test]
async fn a_replica_needs_the_signing_key_to_resume_a_task(#[case] key: u8, #[case] status: &str) {
    let name = harness::docket_name();
    let first = replica(&name, 1);
    let running = first.start().await.unwrap();
    let client = with_input(&first).await;
    let id = start(&client, "ask", json!({})).await;
    let [question] = request_keys(&settle(&client, &id).await)
        .try_into()
        .unwrap();
    client.close().await.unwrap();
    running.stop().await;

    let next = with_input(&replica(&name, key)).await;
    update(
        &next,
        &id,
        json!({question: accept(&json!({"name": "Ada"}))}),
    )
    .await
    .unwrap();
    let result = settle(&next, &id).await;

    assert_eq!(result["status"], status);
}

struct BlockedQuestion {
    client: Client,
    docket: docket::Docket,
    id: String,
    key: String,
    release: Arc<Notify>,
}

impl BlockedQuestion {
    async fn answer(&self) {
        update(
            &self.client,
            &self.id,
            json!({ self.key.clone(): accept(&json!({ "name": "Ada" })) }),
        )
        .await
        .unwrap();
    }

    async fn expire_record_in(&self, millis: i64) {
        use redis::AsyncCommands;
        let key = format!("{}:fastmcp:task:anon:{}", self.docket.name(), self.id);
        let mut redis = self.docket.redis().await.unwrap();
        let changed: bool = redis.pexpire(key, millis).await.unwrap();
        assert!(changed);
    }

    /// Keep the record alive without relying on the scheduler to poll
    /// within one TTL, then poll after the signed state expires.
    async fn wait_past_deadline(&self) {
        self.expire_record_in(60_000).await;
        tokio::time::sleep(Duration::from_millis(1_100)).await;
        harness::get(&self.client, &self.id).await.unwrap();
    }

    async fn resume(&self) -> Value {
        self.release.notify_one();
        settle(&self.client, &self.id).await
    }
}

/// The only worker is busy while the task waits for an answer.
async fn blocked_question(ttl: Duration) -> BlockedQuestion {
    let release = Arc::new(Notify::new());
    let wait = release.clone();
    let running = Arc::new(Notify::new());
    let started = running.clone();
    let blocker = Tool::new("block", move |_: Context, _: Empty| {
        started.notify_one();
        let wait = wait.clone();
        async move {
            tokio::time::timeout(Duration::from_secs(10), wait.notified())
                .await
                .unwrap();
            "done"
        }
    })
    .task(true);
    let docket = docket::Docket::builder(harness::docket_name(), "memory://")
        .connect()
        .await
        .unwrap();
    let mcp = FastMCP::new("s")
        .tool(two_rounds())
        .tool(blocker)
        .extension(
            TasksExtension::new()
                .name(docket.name())
                .execution_ttl(ttl)
                .max_tasks_per_caller(2)
                .concurrency(1),
        );
    let client = with_input(&mcp).await;
    let id = start(&client, "ask", json!({})).await;
    let [key] = request_keys(&settle(&client, &id).await)
        .try_into()
        .unwrap();
    start(&client, "block", json!({})).await;
    tokio::time::timeout(Duration::from_secs(5), running.notified())
        .await
        .unwrap();

    BlockedQuestion {
        client,
        docket,
        id,
        key,
        release,
    }
}

#[tokio::test]
async fn a_queued_second_leg_holds_its_slot_after_the_record_expires() {
    let question = blocked_question(Duration::from_mins(15)).await;
    question.answer().await;
    question.expire_record_in(0).await;
    let refused = harness::call(&question.client, "ask", json!({})).await;
    question.release.notify_one();

    assert_eq!(refused.unwrap_err().0, -32000);
}

#[tokio::test]
async fn an_answer_recorded_before_the_deadline_survives_the_queue() {
    let question = blocked_question(Duration::from_secs(1)).await;
    question.answer().await;

    question.wait_past_deadline().await;

    assert_eq!(question.resume().await["status"], "input_required");
}

#[tokio::test]
async fn polling_does_not_extend_the_answer_deadline() {
    let question = blocked_question(Duration::from_secs(1)).await;
    question.wait_past_deadline().await;

    question.answer().await;

    assert_eq!(question.resume().await["status"], "failed");
}
