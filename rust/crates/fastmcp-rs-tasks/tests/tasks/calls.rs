//! Which calls run as tasks: the tool's mode against whether the client
//! declared the tasks extension, and the calls that get their own error at
//! once with no task.

use crate::harness;

use fastmcp::{
    Context, FastMCP,
    auth::require_scopes,
    client::Client,
    protocol::CallToolResponse,
    tools::{TaskConfig, Tool, ToolError},
};
use fastmcp_tasks::TasksExtension;
use harness::{call, connect, result_text, settle, start};
use rstest::rstest;
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::{Value, json};

#[derive(Deserialize, JsonSchema)]
struct Who {
    name: String,
}

fn greet(name: &str, task: impl Into<TaskConfig>) -> Tool {
    Tool::new(name, |_: Context, who: Who| async move {
        format!("Hello, {}!", who.name)
    })
    .task(task)
}

fn server(tools: impl IntoIterator<Item = Tool>) -> FastMCP {
    FastMCP::new("s")
        .tools(tools)
        .extension(TasksExtension::new().name(harness::docket_name()))
}

/// Whether the call's response is a task, or the tool's text.
fn kind(response: &CallToolResponse) -> String {
    match response {
        CallToolResponse::Task(_) => "task".to_owned(),
        CallToolResponse::Complete(result) => result.content[0].as_text().unwrap().text.clone(),
        other => format!("{other:?}"),
    }
}

#[rstest]
#[case::optional_with_the_extension(TaskConfig::optional(), true, "task")]
#[case::required_with_the_extension(TaskConfig::required(), true, "task")]
#[case::optional_without_it_runs_at_once(TaskConfig::optional(), false, "Hello, Ada!")]
#[case::forbidden_runs_at_once(TaskConfig::forbidden(), true, "Hello, Ada!")]
#[tokio::test]
async fn the_mode_and_the_client_decide(
    #[case] mode: TaskConfig,
    #[case] declared: bool,
    #[case] expected: &str,
) {
    let mcp = server([greet("greet", mode)]);
    let client = if declared {
        connect(&mcp).await
    } else {
        Client::connect(&mcp).await.unwrap()
    };

    let response = call(&client, "greet", json!({ "name": "Ada" }))
        .await
        .unwrap();

    assert_eq!(kind(&response), expected);
}

#[tokio::test]
async fn a_required_tool_refuses_a_client_without_the_extension() {
    let client = Client::connect(&server([greet("greet", true).task(TaskConfig::required())]))
        .await
        .unwrap();

    let refused = call(&client, "greet", json!({ "name": "Ada" })).await;

    assert_eq!(
        refused.unwrap_err(),
        (
            -32021,
            "Tool 'greet' requires the tasks extension (io.modelcontextprotocol/tasks); the client did not declare it for this request.".to_owned()
        )
    );
}

#[tokio::test]
async fn a_task_completes_with_the_tool_s_result() {
    let client = connect(&server([greet("greet", true)])).await;

    let id = start(&client, "greet", json!({ "name": "Ada" })).await;
    let task = settle(&client, &id).await;

    assert_eq!(
        (&task["status"], result_text(&task)),
        (&json!("completed"), "Hello, Ada!")
    );
    assert_eq!(
        task["result"]["structuredContent"],
        json!({"result":"Hello, Ada!"})
    );
    assert_eq!(task["result"]["_meta"]["fastmcp"]["wrap_result"], true);
}

#[tokio::test]
async fn a_new_task_is_working_with_the_tool_s_poll_interval() {
    let tool = greet(
        "greet",
        TaskConfig::optional().poll_interval(std::time::Duration::from_millis(250)),
    );
    let client = connect(&server([tool])).await;

    let response = call(&client, "greet", json!({ "name": "Ada" }))
        .await
        .unwrap();

    let CallToolResponse::Task(created) = response else {
        panic!("no task: {response:?}");
    };
    assert_eq!(
        (
            created.task.status,
            created.task.poll_interval_ms,
            created.task.ttl_ms
        ),
        (
            fastmcp::protocol::TaskStatus::Working,
            Some(250),
            Some(900_000)
        )
    );
}

/// The error of calling `name` with `arguments`.
async fn error(client: &Client, name: &str, arguments: Value) -> Value {
    match call(client, name, arguments).await {
        Ok(CallToolResponse::Complete(result)) => {
            json!(["result", result.content[0].as_text().unwrap().text])
        }
        Ok(other) => json!(["other", format!("{other:?}")]),
        Err((code, message)) => json!([code, message]),
    }
}

#[tokio::test]
async fn a_hidden_task_tool_answers_as_an_unknown_tool_does() {
    let hidden = greet("secret", TaskConfig::required()).auth(require_scopes(["admin"]));
    let client = connect(&server([hidden])).await;

    let (secret, unknown) = (
        error(&client, "secret", json!({ "name": "Ada" })).await,
        error(&client, "nothing", json!({ "name": "Ada" })).await,
    );

    assert_eq!(
        secret,
        unknown
            .to_string()
            .replace("nothing", "secret")
            .parse::<Value>()
            .unwrap()
    );
}

#[tokio::test]
async fn arguments_that_do_not_fit_make_no_task() {
    let mcp = server([greet("greet", TaskConfig::required())]);
    let (tasks, plain) = (
        connect(&mcp).await,
        connect(&server([greet("greet", false)])).await,
    );

    let (with_tasks, without) = (
        error(&tasks, "greet", json!({ "nom": "Ada" })).await,
        error(&plain, "greet", json!({ "nom": "Ada" })).await,
    );

    assert_eq!(with_tasks, without);
}

#[tokio::test]
async fn a_tool_error_completes_the_task_with_an_error_result() {
    let failing = Tool::new("fail", |_: Context, _: Who| async {
        Err::<String, _>(ToolError::new("This job intentionally fails for testing"))
    })
    .task(true);
    let client = connect(&server([failing])).await;

    let id = start(&client, "fail", json!({ "name": "Ada" })).await;
    let task = settle(&client, &id).await;

    assert_eq!(
        (
            &task["status"],
            &task["result"]["isError"],
            result_text(&task)
        ),
        (
            &json!("completed"),
            &json!(true),
            "This job intentionally fails for testing"
        )
    );
}

#[tokio::test]
async fn a_protocol_error_fails_the_task_with_the_error() {
    let failing = Tool::new("fail", |_: Context, _: Who| async {
        Err::<String, _>(fastmcp::ProtocolError::internal(
            "Protocol-level failure for testing",
        ))
    })
    .task(true);
    let client = connect(&server([failing])).await;

    let id = start(&client, "fail", json!({ "name": "Ada" })).await;
    let task = settle(&client, &id).await;

    assert_eq!(
        (&task["status"], &task["error"], &task["statusMessage"]),
        (
            &json!("failed"),
            &json!({ "code": -32603, "message": "Protocol-level failure for testing" }),
            &json!("Protocol-level failure for testing")
        )
    );
}

#[tokio::test]
async fn a_panicking_tool_completes_the_task_as_a_direct_call_does() {
    let panicking = Tool::new("panic", |_: Context, _: Who| async {
        panic!("secret detail");
        #[expect(unreachable_code, reason = "the handler's type needs a result")]
        "never"
    })
    .task(true);
    let client = connect(&server([panicking])).await;

    let id = start(&client, "panic", json!({ "name": "Ada" })).await;
    let task = settle(&client, &id).await;

    let direct = Client::connect(&server([]).tool(Tool::new(
        "panic",
        |_: Context, _: Who| async {
            panic!("secret detail");
            #[expect(unreachable_code, reason = "the handler's type needs a result")]
            "never"
        },
    )))
    .await
    .unwrap();
    let direct = call(&direct, "panic", json!({ "name": "Ada" }))
        .await
        .unwrap();
    let CallToolResponse::Complete(direct) = direct else {
        panic!("the direct call made a task");
    };
    let direct = serde_json::to_value(direct).unwrap();
    assert_eq!(
        (
            &task["status"],
            &task["result"]["content"],
            &task["result"]["isError"]
        ),
        (&json!("completed"), &direct["content"], &json!(true))
    );
}

#[tokio::test]
async fn a_server_with_task_tools_and_no_extension_does_not_serve() {
    let mcp = FastMCP::new("s").tool(greet("greet", true));

    let refused = Client::connect(&mcp).await;

    assert!(refused.unwrap_err().to_string().contains(
        "it runs as a background task, which needs the io.modelcontextprotocol/tasks extension"
    ));
}

#[tokio::test]
async fn task_submission_validates_the_arguments_the_transform_advertises() {
    use fastmcp::transforms::{ArgTransform, ToolTransform, ToolTransformConfig};

    let config = ToolTransformConfig::new()
        .name("hello")
        .argument("name", ArgTransform::new().name("who"));
    let mcp = server([greet("greet", true)])
        .add_transform(ToolTransform::new([("greet", config)]).unwrap());
    let client = connect(&mcp).await;

    let id = start(&client, "hello", json!({"who": "Ada"})).await;
    let task = settle(&client, &id).await;

    assert_eq!(result_text(&task), "Hello, Ada!");
    assert_eq!(
        task["result"]["structuredContent"],
        json!({"result": "Hello, Ada!"})
    );
}

#[tokio::test]
async fn a_rename_does_not_inherit_the_task_mode_of_a_shadowed_tool() {
    use fastmcp::transforms::{ToolTransform, ToolTransformConfig};

    let config = ToolTransformConfig::new().name("hello");
    let mcp = server([
        greet("hello", TaskConfig::required()),
        greet("greet", false),
    ])
    .add_transform(ToolTransform::new([("greet", config)]).unwrap());
    let client = connect(&mcp).await;

    let response = call(&client, "hello", json!({"name": "Ada"}))
        .await
        .unwrap();

    assert_eq!(kind(&response), "Hello, Ada!");
}

#[tokio::test]
async fn a_task_respects_a_non_object_output_override() {
    use fastmcp::transforms::{ToolTransform, ToolTransformConfig};

    let schema = serde_json::from_value(json!({"type": "string"})).unwrap();
    let config = ToolTransformConfig::new().output_schema(schema);
    let mcp = server([greet("greet", true)])
        .add_transform(ToolTransform::new([("greet", config)]).unwrap());
    let client = connect(&mcp).await;

    let id = start(&client, "greet", json!({"name": "Ada"})).await;
    let task = settle(&client, &id).await;

    assert_eq!(result_text(&task), "Hello, Ada!");
    assert_eq!(task["result"]["structuredContent"], Value::Null);
    assert_eq!(task["result"]["_meta"]["fastmcp"]["wrap_result"], true);
}

#[tokio::test]
async fn a_required_task_cannot_run_inline_with_an_invalid_transformed_argument() {
    use fastmcp::transforms::{ArgTransform, ToolTransform, ToolTransformConfig};

    let schema = serde_json::from_value(json!({"type":"integer"})).unwrap();
    let config = ToolTransformConfig::new().argument("name", ArgTransform::new().schema(schema));
    let mcp = server([greet("greet", TaskConfig::required())])
        .add_transform(ToolTransform::new([("greet", config)]).unwrap());
    let client = connect(&mcp).await;
    let result = error(&client, "greet", json!({"name":"Ada"})).await;

    assert_eq!(
        result,
        json!([
            "result",
            "invalid arguments: \"name\" must be an integer, not a string"
        ])
    );
}

#[tokio::test]
async fn polling_rechecks_the_original_version_after_a_newer_one_arrives() {
    let mcp = server([greet("greet", true).version("1")])
        .add_transform(fastmcp::providers::Namespace::new("ns"));
    let client = connect(&mcp).await;
    let id = start(&client, "ns_greet", json!({"name":"Ada"})).await;
    let completed = settle(&client, &id).await;
    assert_eq!(completed["status"], "completed");

    mcp.handle()
        .add_tool(greet("greet", true).version("2"))
        .unwrap();
    mcp.handle().remove_tool_version("greet", "1");

    assert_eq!(
        harness::get(&client, &id).await.unwrap_err().1,
        "Component not found for task: tool:ns_greet"
    );
}

#[tokio::test]
async fn a_pin_selects_the_required_task_even_when_the_default_is_direct() {
    let mcp = server([
        greet("greet", TaskConfig::required()).version("1"),
        greet("greet", false).version("2"),
    ])
    .add_transform(fastmcp::providers::Namespace::new("ns"));
    let client = connect(&mcp).await;
    let mut params = fastmcp::protocol::CallToolRequestParams::new("ns_greet")
        .with_arguments(serde_json::from_value(json!({"name":"Ada"})).unwrap());
    params.meta = Some(serde_json::from_value(json!({"fastmcp":{"version":"1"}})).unwrap());
    let result = client.peer().call_tool_once(params).await.unwrap();
    let CallToolResponse::Task(task) = result else {
        panic!("expected a task: {result:?}")
    };
    let completed = settle(&client, &task.task.task_id).await;

    assert_eq!(result_text(&completed), "Hello, Ada!");
}
