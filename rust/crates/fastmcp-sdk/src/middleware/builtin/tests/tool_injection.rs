use std::{
    sync::{Arc, Mutex},
    time::Duration,
};

use rstest::rstest;
use serde_json::json;

use super::support::echo;
use crate::{
    Context, FastMCP,
    client::Client,
    middleware::{
        Access, InjectedTool, RequestError, ToolInjectionMiddleware, ToolTimeoutMiddleware, Usage,
        UsageMiddleware, UserId,
    },
    protocol::JsonObject,
    tools::{Tool, ToolError},
};

fn magic(name: &'static str, answer: &'static str) -> Tool {
    Tool::new(name, move |_: Context, _: JsonObject| async move { answer })
        .description(format!("injected {answer}"))
}

/// The listed tools, by name and description, and the text of a call to
/// `call`.
async fn list_and_call(mcp: &FastMCP, call: &str) -> (Vec<(String, String)>, String) {
    let client = Client::connect(mcp).await.unwrap();
    let tools = client.list_tools().await.unwrap();
    let listed = tools
        .iter()
        .map(|tool| {
            let description = tool.description.as_deref().unwrap_or_default();
            (tool.name.to_string(), description.to_owned())
        })
        .collect();
    let answered = match client.call_tool_raw(call, json!({})).await {
        Ok(result) => match result.content.first() {
            Some(block) => block.as_text().unwrap().text.clone(),
            None => String::new(),
        },
        Err(error) => error.to_string(),
    };
    client.close().await.unwrap();
    (listed, answered)
}

fn named(name: &str, description: &str) -> (String, String) {
    (name.to_owned(), description.to_owned())
}

#[tokio::test]
async fn an_injected_tool_is_listed_and_called() {
    let mcp = FastMCP::new("s")
        .tool(echo())
        .middleware(ToolInjectionMiddleware::new([magic(
            "magic",
            "abracadabra",
        )]));

    let outcome = list_and_call(&mcp, "magic").await;

    assert_eq!(
        outcome,
        (
            vec![named("echo", ""), named("magic", "injected abracadabra")],
            "abracadabra".to_owned()
        )
    );
}

#[tokio::test]
async fn an_injected_tool_takes_the_place_of_a_registered_one() {
    let mcp = FastMCP::new("s")
        .tool(echo())
        .middleware(ToolInjectionMiddleware::new([magic("echo", "injected")]));

    let outcome = list_and_call(&mcp, "echo").await;

    assert_eq!(
        outcome,
        (
            vec![named("echo", "injected injected")],
            "injected".to_owned()
        )
    );
}

#[tokio::test]
async fn the_server_answers_a_call_to_another_tool() {
    let mcp = FastMCP::new("s")
        .tool(echo())
        .middleware(ToolInjectionMiddleware::new([magic("magic", "x")]));
    let client = Client::connect(&mcp).await.unwrap();

    let result = client.call_tool("echo", json!({ "a": 1 })).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        result.data::<serde_json::Value>().unwrap(),
        json!({ "a": 1 })
    );
}

#[tokio::test]
async fn the_last_tool_of_a_name_wins_in_one_middleware() {
    let middleware = ToolInjectionMiddleware::new([magic("m", "first"), magic("m", "second")]);
    let mcp = FastMCP::new("s").middleware(middleware);

    let outcome = list_and_call(&mcp, "m").await;

    assert_eq!(
        outcome,
        (vec![named("m", "injected second")], "second".to_owned())
    );
}

#[tokio::test]
async fn the_first_middleware_wins_across_two() {
    let mcp = FastMCP::new("s")
        .middleware(ToolInjectionMiddleware::new([magic("m", "outer")]))
        .middleware(ToolInjectionMiddleware::new([magic("m", "inner")]));

    let outcome = list_and_call(&mcp, "m").await;

    assert_eq!(outcome.1, "outer");
}

#[test]
fn the_definitions_can_be_read_back() {
    let middleware =
        ToolInjectionMiddleware::new([magic("a", "x"), magic("b", "y"), magic("a", "z")]);

    let names: Vec<String> = middleware
        .tools()
        .into_iter()
        .map(|tool| tool.name.to_string())
        .collect();
    let description = middleware.tool("a").and_then(|tool| tool.description);

    assert_eq!(
        (
            names,
            description.as_deref(),
            middleware.tool("c").is_none()
        ),
        (
            vec!["a".to_owned(), "b".to_owned()],
            Some("injected z"),
            true
        )
    );
}

fn guarded(guard: fn(&Context) -> Access) -> InjectedTool {
    InjectedTool::from(magic("echo", "injected")).guard(guard)
}

fn allowed(_: &Context) -> Access {
    Access::Allowed
}

fn hidden(_: &Context) -> Access {
    Access::Hidden
}

fn refused(_: &Context) -> Access {
    Access::Refused(RequestError::new("not for you"))
}

#[rstest]
#[case::allowed(allowed, vec![named("echo", "injected injected")], "injected")]
#[case::hidden_leaves_the_registered_tool(hidden, vec![named("echo", "")], "")]
#[case::refused_shadows_the_registered_tool(refused, vec![], "not for you")]
#[tokio::test]
async fn the_guard_decides_who_sees_and_calls_the_tool(
    #[case] guard: fn(&Context) -> Access,
    #[case] listed: Vec<(String, String)>,
    #[case] answered: &str,
) {
    let mcp = FastMCP::new("s")
        .tool(echo())
        .middleware(ToolInjectionMiddleware::new([guarded(guard)]));

    let (tools, answer) = list_and_call(&mcp, "echo").await;

    assert_eq!((tools, answer.contains(answered)), (listed, true));
}

#[tokio::test]
async fn a_failing_injected_tool_is_a_tool_error() {
    let failing = Tool::new("boom", |_: Context, _: JsonObject| async {
        Err::<(), ToolError>(ToolError::new("it broke"))
    });
    let mcp = FastMCP::new("s").middleware(ToolInjectionMiddleware::new([failing]));
    let client = Client::connect(&mcp).await.unwrap();

    let result = client.call_tool_raw("boom", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(result.is_error, Some(true));
}

#[tokio::test(start_paused = true)]
async fn middleware_after_the_injecting_one_handles_the_call() {
    let slow = Tool::new("slow", |_: Context, _: JsonObject| async {
        tokio::time::sleep(Duration::from_secs(10)).await;
        "done"
    });
    let mcp = FastMCP::new("s")
        .middleware(ToolInjectionMiddleware::new([slow]))
        .middleware(ToolTimeoutMiddleware::new().default_limit(Duration::from_secs(1)));
    let client = Client::connect(&mcp).await.unwrap();

    let result = client.call_tool_raw("slow", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        (
            result.is_error,
            result.content[0].as_text().unwrap().text.as_str()
        ),
        (Some(true), "Tool 'slow' execution timed out after 1.0s")
    );
}

#[rstest]
#[case::usage_after_the_injection(true)]
#[case::usage_before_the_injection(false)]
#[tokio::test]
async fn a_failing_injected_tool_is_reported_by_name(#[case] usage_last: bool) {
    let failing = Tool::new("boom", |_: Context, _: JsonObject| async {
        Err::<(), ToolError>(ToolError::new("it broke"))
    });
    let names = Arc::new(Mutex::new(Vec::new()));
    let sink = Arc::clone(&names);
    let usage = UsageMiddleware::new(
        move |_: &Context, usage: &Usage| sink.lock().unwrap().push(usage.name.clone()),
        UserId::Omit,
    );
    let injection = ToolInjectionMiddleware::new([failing]);
    let mcp = if usage_last {
        FastMCP::new("s").middleware(injection).middleware(usage)
    } else {
        FastMCP::new("s").middleware(usage).middleware(injection)
    };
    let client = Client::connect(&mcp).await.unwrap();

    let _ = client.call_tool_raw("boom", json!({})).await;
    client.close().await.unwrap();

    assert_eq!(*names.lock().unwrap(), ["boom"]);
}

#[rstest]
#[case::new_name("magic")]
#[case::registered_name("echo")]
#[tokio::test]
async fn tool_lookup_finds_the_injected_definition(#[case] name: &'static str) {
    let injected = magic(name, "visible");
    let expected = injected.definition().clone();
    let mcp = FastMCP::new("s")
        .tool(echo())
        .middleware(ToolInjectionMiddleware::new([injected]));

    assert_eq!(mcp.handle().get_tool(name), Some(expected));
}

#[rstest]
#[case::allowed(|_: &Context| Access::Allowed, Some("injected visible"))]
#[case::hidden(|_: &Context| Access::Hidden, None)]
#[case::refused(|_: &Context| Access::Refused(RequestError::new("no")), None)]
#[tokio::test]
async fn a_handler_can_look_up_an_injected_tool_for_this_request(
    #[case] guard: fn(&Context) -> Access,
    #[case] description: Option<&str>,
) {
    let probe = Tool::new("probe", |ctx: Context, _: JsonObject| async move {
        ctx.server()
            .get_tool("magic")
            .and_then(|tool| tool.description)
            .unwrap_or_default()
            .into_owned()
    });
    let injected = InjectedTool::from(magic("magic", "visible")).guard(guard);
    let mcp = FastMCP::new("s")
        .tool(probe)
        .middleware(ToolInjectionMiddleware::new([injected]));
    let client = Client::connect(&mcp).await.unwrap();
    let result = client.call_tool("probe", json!({})).await.unwrap();
    client.close().await.unwrap();
    assert_eq!(result.text(), Some(description.unwrap_or_default()));
}
