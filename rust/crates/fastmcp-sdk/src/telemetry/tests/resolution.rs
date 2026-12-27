//! The span identifies the component that answered after access checks.

use super::*;

#[tokio::test]
async fn a_read_names_the_resource_that_served_the_caller() {
    let (spans, _guard) = Spans::capture();
    let restricted = Resource::new("items://fixed", |_: Context, _: Params| async { "fixed" })
        .unwrap()
        .auth(crate::auth::require_scopes(["admin"]));
    let public =
        Resource::new("items://{id}", |_: Context, _: Params| async { "template" }).unwrap();
    let client = Client::connect(&server().resource(restricted).resource(public))
        .await
        .unwrap();

    let read = client.read_resource("items://fixed").await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        serde_json::to_value(read.contents).unwrap()[0]["text"],
        "template"
    );
    assert_eq!(
        spans.named("resources/read").get("fastmcp.component.key"),
        "template:items://{id}@"
    );
}

fn hidden_tool(client: &Client) -> BoxFuture<'_, ()> {
    async { drop(client.call_tool("restricted", json!({})).await.unwrap_err()) }.boxed()
}

fn hidden_prompt(client: &Client) -> BoxFuture<'_, ()> {
    async {
        drop(
            client
                .get_prompt("restricted", json!({}))
                .await
                .unwrap_err(),
        );
    }
    .boxed()
}

#[rstest]
#[case::tool(hidden_tool, "tools/call restricted")]
#[case::prompt(hidden_prompt, "prompts/get restricted")]
#[tokio::test]
async fn a_hidden_component_has_no_provider_on_the_span(
    #[case] request: Request,
    #[case] name: &str,
) {
    let (spans, _guard) = Spans::capture();
    let tool = Tool::new("restricted", |_: Context, _: JsonObject| async { "tool" });
    let prompt = Prompt::new("restricted", |_: Context, _: Arguments| async { "prompt" });
    let access = crate::auth::require_scopes(["admin"]);
    let mcp = FastMCP::new("s")
        .tool(tool.auth(access.clone()))
        .prompt(prompt.auth(access));
    let client = Client::connect(&mcp).await.unwrap();

    request(&client).await;
    client.close().await.unwrap();

    let span = spans.named(name);
    assert_eq!(
        (
            span.get("fastmcp.component.key"),
            span.get("fastmcp.provider.type")
        ),
        ("restricted", "")
    );
}

#[tokio::test]
async fn an_injected_tool_is_not_attributed_to_the_local_registry() {
    let (spans, _guard) = Spans::capture();
    let injected = Tool::new("magic", |_: Context, _: JsonObject| async { "injected" });
    let mcp = FastMCP::new("s").middleware(middleware::ToolInjectionMiddleware::new([injected]));
    let client = Client::connect(&mcp).await.unwrap();

    client.call_tool("magic", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        spans.named("tools/call magic").get("fastmcp.provider.type"),
        ""
    );
}

#[tokio::test]
async fn transformed_components_keep_their_local_registry_keys() {
    let (spans, _guard) = Spans::capture();
    let tool = Tool::new("send", |_: Context, _: JsonObject| async { "sent" });
    let prompt = Prompt::new("ask", |_: Context, _: Arguments| async { "question" });
    let resource = Resource::new("data://{id}", |_: Context, _: Params| async { "data" }).unwrap();
    let mcp = FastMCP::new("s")
        .tool(tool)
        .prompt(prompt)
        .resource(resource)
        .add_transform(crate::providers::Namespace::new("ns"));
    let client = Client::connect(&mcp).await.unwrap();

    client.call_tool("ns_send", json!({})).await.unwrap();
    client.get_prompt("ns_ask", json!({})).await.unwrap();
    client.read_resource("data://ns/1").await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        spans
            .named("tools/call ns_send")
            .get("fastmcp.component.key"),
        "tool:send@"
    );
    assert_eq!(
        spans
            .named("prompts/get ns_ask")
            .get("fastmcp.component.key"),
        "prompt:ask@"
    );
    assert_eq!(
        spans.named("resources/read").get("fastmcp.component.key"),
        "template:data://{id}@"
    );
}
