use super::{Next, ServedTool, ToolKind, Transform, echo, rename};
use crate::{
    Context, FastMCP, RequestSnapshot,
    client::Client,
    middleware::RequestError,
    protocol::{CallToolRequestParams, CallToolResponse, JsonObject},
    providers::Namespace,
    tools::Tool,
};
use rstest::rstest;
use serde_json::json;
use tokio_util::sync::CancellationToken;

pub(in crate::transforms) fn detached(server: &FastMCP) -> Context {
    let snapshot: RequestSnapshot = serde_json::from_value(json!({
        "requestId": 1,
        "method": "tools/call",
        "meta": {},
    }))
    .unwrap();
    Context::detached(&server.handle(), snapshot, (), CancellationToken::new()).unwrap()
}

#[tokio::test]
async fn the_lookup_maps_a_called_name_to_the_name_below_the_transforms() {
    let server = FastMCP::new("s")
        .tool(echo("deploy"))
        .add_transform(rename("deploy", "ship"))
        .add_transform(Namespace::new("ops"));
    let ctx = detached(&server);
    let handle = server.handle();

    let found = handle.served_tool("ops_ship", &ctx).await.unwrap().unwrap();
    let old = handle.served_tool("ops_deploy", &ctx).await.unwrap();

    assert_eq!(
        (found.key(), found.name_before_transforms(), old.is_none()),
        ("tool:ops_ship@".to_owned(), Some("deploy"), true)
    );
}

#[tokio::test]
async fn a_tool_a_transform_makes_has_no_name_below() {
    let tool = ServedTool::from(echo("extra"));

    assert_eq!(tool.name_before_transforms(), None);
}

#[tokio::test]
async fn an_in_process_call_follows_the_transforms() {
    let server = FastMCP::new("s")
        .tool(echo("deploy"))
        .add_transform(rename("deploy", "ship"));
    let ctx = detached(&server);
    let handle = server.handle();

    let called = handle
        .call_tool(CallToolRequestParams::new("ship"), ctx.clone())
        .await
        .unwrap();
    let old = handle
        .call_tool(CallToolRequestParams::new("deploy"), ctx)
        .await
        .err()
        .unwrap();

    let CallToolResponse::Complete(called) = called else {
        panic!("not complete");
    };
    assert_eq!(
        (
            called.content[0].as_text().unwrap().text.as_str(),
            old.to_string()
        ),
        ("deploy", "unknown tool: deploy (-32602)".to_owned())
    );
}

fn panicking() -> Tool {
    Tool::new("boom", |_: Context, _: JsonObject| async {
        panic!("secret detail");
        #[expect(unreachable_code, reason = "the type of the handler's result")]
        ""
    })
}

#[tokio::test]
async fn a_panic_names_the_tool_the_client_called() {
    let server = FastMCP::new("s")
        .tool(panicking())
        .add_transform(rename("boom", "kaboom"));
    let client = Client::connect(&server).await.unwrap();

    let result = client.call_tool_raw("kaboom", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        result.content[0].as_text().unwrap().text,
        "Error calling tool 'kaboom'"
    );
}

/// A transform that fails or panics on every list and lookup of tools.
struct Broken {
    panics: bool,
}

impl Broken {
    fn fail<T>(&self) -> Result<T, RequestError> {
        assert!(!self.panics, "the transform broke");
        Err(RequestError::new("the transform broke"))
    }
}

impl Transform for Broken {
    fn list_tools(
        &self,
        _: Vec<ServedTool>,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<ServedTool>, RequestError>> + Send {
        std::future::ready(self.fail())
    }

    fn get_tool(
        &self,
        _: &str,
        _: &Context,
        _: Next<'_, ToolKind>,
    ) -> impl Future<Output = Result<Option<ServedTool>, RequestError>> + Send {
        std::future::ready(self.fail())
    }
}

#[rstest]
#[case::error(false, "the transform broke")]
#[case::panic(true, "a transform panicked")]
#[tokio::test]
async fn a_broken_transform_fails_the_request_and_serves_nothing(
    #[case] panics: bool,
    #[case] message: &str,
) {
    let server = FastMCP::new("s")
        .tool(echo("deploy"))
        .add_transform(Broken { panics });
    let client = Client::connect(&server).await.unwrap();

    let listed = client.list_tools().await.unwrap_err().to_string();
    let called = client.call_tool_raw("deploy", json!({})).await;
    client.close().await.unwrap();

    let called = called.unwrap();
    assert_eq!(
        (
            listed,
            called.is_error,
            called.content[0].as_text().unwrap().text.as_str()
        ),
        (format!("{message} (-32603)"), Some(true), message)
    );
}

#[tokio::test]
async fn a_synthetic_tool_can_run_its_own_handler() {
    let tool = ServedTool::from(echo("greet"));
    let ctx = detached(&FastMCP::new("s"));
    let result = tool
        .call(CallToolRequestParams::new("greet"), ctx)
        .await
        .unwrap();
    let CallToolResponse::Complete(result) = result else {
        panic!("input requested")
    };

    assert_eq!(result.content[0].as_text().unwrap().text, "greet");
    assert!(format!("{tool:?}").contains("tool:greet@"));
}

#[tokio::test]
async fn task_lookup_uses_the_transformed_definition_and_original_mode() {
    use crate::tools::TaskConfig;
    use std::time::Duration;

    let mode = TaskConfig::required().poll_interval(Duration::from_secs(3));
    let server = FastMCP::new("s")
        .tool(echo("deploy").task(mode))
        .add_transform(rename("deploy", "ship"));
    let ctx = detached(&server);
    let handle = server.handle();

    let found = handle.find_tool("ship", &ctx).await.unwrap();
    assert_eq!(found.definition.name, "ship");
    assert_eq!(found.task, mode);
    assert!(handle.find_tool("deploy", &ctx).await.is_none());
}

#[tokio::test]
async fn a_detached_task_cannot_use_a_direct_only_tool_through_a_transform() {
    let server = FastMCP::new("s")
        .tool(echo("deploy"))
        .add_transform(rename("deploy", "ship"));
    let result = server
        .handle()
        .answer_task_call(CallToolRequestParams::new("ship"), detached(&server))
        .await;
    assert_eq!(result.unwrap_err().message(), "unknown tool: ship");
}

#[tokio::test]
async fn visibility_is_checked_on_the_registered_copy_that_would_run() {
    let server = FastMCP::new("s")
        .tool(echo("deploy"))
        .disable(crate::visibility::Match::default().tags(["private"]));
    let ctx = detached(&server);
    let handle = server.handle();
    let found = handle.served_tool("deploy", &ctx).await.unwrap().unwrap();

    handle.add_tool(echo("deploy").tags(["private"])).unwrap();
    let outcome = found.call(CallToolRequestParams::new("deploy"), ctx).await;
    assert_eq!(
        outcome.unwrap_err().to_string(),
        "unknown tool: deploy (-32602)"
    );
}

fn public_deploy() -> FastMCP {
    FastMCP::new("s")
        .tool(echo("deploy").tags(["public"]))
        .add_transform(Namespace::new("ns"))
        .enable_only(crate::visibility::Match::default().tags(["public"]))
}

#[rstest]
#[case::replacement(|handle: &crate::ServerHandle| handle.add_tool(echo("deploy")).unwrap())]
#[case::alias_disabled(|handle: &crate::ServerHandle| handle.disable(crate::visibility::Match::default().names(["ns_deploy"])))]
#[tokio::test]
async fn visibility_of_a_resolved_alias_is_checked_again_before_dispatch(
    #[case] change: fn(&crate::ServerHandle),
) {
    let server = public_deploy();
    let ctx = detached(&server);
    let handle = server.handle();
    let found = handle
        .served_tool("ns_deploy", &ctx)
        .await
        .unwrap()
        .unwrap();
    change(&handle);
    let result = found
        .call(CallToolRequestParams::new("ns_deploy"), ctx)
        .await;
    assert_eq!(
        result.unwrap_err().to_string(),
        "unknown tool: ns_deploy (-32602)"
    );
}

#[tokio::test]
async fn visibility_of_a_replacement_is_checked_when_a_transform_forwards() {
    use crate::transforms::{ToolTransform, ToolTransformConfig};
    let forward =
        ToolTransformConfig::new().function(|ctx: Context, args: JsonObject, forward| async move {
            ctx.server().add_tool(echo("deploy")).unwrap();
            forward.call_raw(args).await
        });
    let server =
        public_deploy().add_transform(ToolTransform::new([("ns_deploy", forward)]).unwrap());
    let ctx = detached(&server);
    let handle = server.handle();
    let result = handle
        .call_tool(CallToolRequestParams::new("ns_deploy"), ctx)
        .await;
    assert_eq!(
        result.unwrap_err().to_string(),
        "unknown tool: ns_deploy (-32602)"
    );
}

#[tokio::test]
async fn a_resolved_version_cannot_dispatch_another_registration() {
    let server = FastMCP::new("s")
        .tool(echo("deploy").version("1"))
        .add_transform(Namespace::new("ns"));
    let ctx = detached(&server);
    let handle = server.handle();
    let tool = handle
        .served_tool("ns_deploy", &ctx)
        .await
        .unwrap()
        .unwrap();
    handle.add_tool(echo("deploy").version("2")).unwrap();
    let result = tool
        .call(CallToolRequestParams::new("ns_deploy"), ctx)
        .await;
    assert_eq!(
        result.unwrap_err().to_string(),
        "unknown tool: ns_deploy (-32602)"
    );
}
