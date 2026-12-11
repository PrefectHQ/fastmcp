//! Lookups read one component's definition, with no middleware.

use rstest::rstest;
use serde_json::json;

use super::{HidesAll, Seen};
use crate::{
    Context, FastMCP, ServerHandle,
    client::Client,
    middleware::{Middleware, Next, RequestError},
    prompts::{Arguments, Prompt},
    protocol::{CallToolRequestParams, CallToolResponse, JsonObject, Tool},
    resources::{Params, Resource},
    tools,
};

async fn note(_: Context, _: Params) -> String {
    "a note".to_owned()
}

/// A server whose list middleware hides every tool.
fn components() -> FastMCP {
    FastMCP::new("s")
        .tool(tools::Tool::new("t", |_: Context, _: JsonObject| async {}).tags(["admin"]))
        .resource(Resource::new("file:///a", note).unwrap())
        .resource(Resource::new("file:///t/{id}", note).unwrap())
        .prompt(Prompt::new("p", |_: Context, _: Arguments| async { "hi" }))
        .middleware(HidesAll)
}

type Lookup = fn(&ServerHandle, &str) -> Option<String>;

fn tool(handle: &ServerHandle, name: &str) -> Option<String> {
    handle.get_tool(name).map(|tool| tool.name.to_string())
}

fn resource(handle: &ServerHandle, uri: &str) -> Option<String> {
    handle
        .get_resource(uri)
        .map(|resource| resource.uri.clone())
}

fn template(handle: &ServerHandle, uri: &str) -> Option<String> {
    let template = handle.get_resource_template(uri);
    template.map(|template| template.uri_template.clone())
}

fn prompt(handle: &ServerHandle, name: &str) -> Option<String> {
    handle.get_prompt(name).map(|prompt| prompt.name.clone())
}

#[rstest]
#[case::tool(tool, "t", Some("t"))]
#[case::no_tool(tool, "x", None)]
#[case::resource(resource, "file:///a", Some("file:///a"))]
#[case::template_uri_is_no_resource(resource, "file:///t/1", None)]
#[case::template(template, "file:///t/1", Some("file:///t/{id}"))]
#[case::fixed_uri_is_no_template(template, "file:///a", None)]
#[case::prompt(prompt, "p", Some("p"))]
#[case::no_prompt(prompt, "x", None)]
fn a_lookup_finds_a_component_by_its_key(
    #[case] lookup: Lookup,
    #[case] key: &str,
    #[case] found: Option<&str>,
) {
    let handle = components().handle();

    assert_eq!(lookup(&handle, key).as_deref(), found);
}

/// Records the tags of the tool each call names.
struct ReadsTags(Seen);

impl Middleware for ReadsTags {
    async fn on_call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        let tool: Option<Tool> = ctx.server().get_tool(&params.name);
        let meta = tool.and_then(|tool| tool.meta).map(|meta| json!(meta));
        self.0
            .push(meta.map_or_else(String::new, |meta| meta["fastmcp"]["tags"].to_string()));
        next.run(params, ctx).await
    }
}

#[tokio::test]
async fn middleware_reads_a_hidden_tool_through_a_lookup() {
    let seen = Seen::default();
    let mcp = components().middleware(ReadsTags(seen.clone()));
    let client = Client::connect(&mcp).await.unwrap();

    let listed = client.list_tools().await.unwrap();
    client.call_tool("t", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        (listed.len(), seen.take()),
        (0, vec![r#"["admin"]"#.to_owned()])
    );
}
