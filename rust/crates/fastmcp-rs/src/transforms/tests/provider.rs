use super::{echo, rename};
use crate::{
    Context, FastMCP,
    client::Client,
    middleware::RequestError,
    protocol::{self, CallToolRequestParams, CallToolResponse},
    providers::{Namespace, Provider},
    transforms::Transformed,
};
use serde_json::json;

/// A provider that serves one tool, `listed`.
struct Listed;

impl Provider for Listed {
    fn tool_task_config(
        &self,
        name: &str,
        _: &Context,
    ) -> impl Future<Output = Option<crate::tools::TaskConfig>> + Send {
        std::future::ready((name == "listed").then(crate::tools::TaskConfig::required))
    }

    fn list_tools(
        &self,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<protocol::Tool>, RequestError>> + Send {
        std::future::ready(Ok(vec![echo("listed").definition().clone()]))
    }

    fn call_tool(
        &self,
        params: CallToolRequestParams,
        _: Context,
    ) -> impl Future<Output = Result<Option<CallToolResponse>, RequestError>> + Send {
        let result = protocol::CallToolResult::success(vec![protocol::ContentBlock::text(
            format!("provided {}", params.name),
        )]);
        std::future::ready(Ok(
            (params.name == "listed").then_some(CallToolResponse::Complete(result))
        ))
    }
}

#[tokio::test]
async fn a_providers_own_transforms_apply_before_its_namespace() {
    let provider = Transformed::new(Listed).with(rename("listed", "shown"));
    let server = FastMCP::new("s").add_provider(provider, Some("p"));
    let client = Client::connect(&server).await.unwrap();

    let names: Vec<_> = (client.list_tools().await.unwrap().iter())
        .map(|tool| tool.name.to_string())
        .collect();
    let called = client.call_tool_raw("p_shown", json!({})).await.unwrap();
    let old = client
        .call_tool_raw("p_listed", json!({}))
        .await
        .unwrap_err();
    client.close().await.unwrap();

    assert_eq!(
        (
            names,
            called.content[0].as_text().unwrap().text.as_str(),
            old.to_string()
        ),
        (
            vec!["p_shown".to_owned()],
            "provided listed",
            "unknown tool: p_listed (-32602)".to_owned()
        )
    );
}

/// A provider of one of each kind of component: the tool `t`, the resource
/// `data://r`, the template `data://t/{id}`, and the prompt `p`.
struct Each;

fn contents(uri: &str) -> protocol::ReadResourceResponse {
    let text = protocol::ResourceContents::text(format!("read {uri}"), uri);
    protocol::ReadResourceResponse::Complete(protocol::ReadResourceResult::new(vec![text]))
}

impl Provider for Each {
    fn list_tools(
        &self,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<protocol::Tool>, RequestError>> + Send {
        std::future::ready(Ok(vec![echo("t").definition().clone()]))
    }

    fn list_resources(
        &self,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<protocol::Resource>, RequestError>> + Send {
        std::future::ready(Ok(vec![protocol::Resource::new("data://r", "r")]))
    }

    fn list_resource_templates(
        &self,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<protocol::ResourceTemplate>, RequestError>> + Send {
        let template = protocol::ResourceTemplate::new("data://t/{id}", "t");
        std::future::ready(Ok(vec![template]))
    }

    fn read_resource(
        &self,
        params: protocol::ReadResourceRequestParams,
        _: Context,
    ) -> impl Future<Output = Result<Option<protocol::ReadResourceResponse>, RequestError>> + Send
    {
        std::future::ready(Ok(Some(contents(&params.uri))))
    }

    fn list_prompts(
        &self,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<protocol::Prompt>, RequestError>> + Send {
        std::future::ready(Ok(vec![protocol::Prompt::new("p", None::<String>, None)]))
    }

    fn render_prompt(
        &self,
        params: protocol::GetPromptRequestParams,
        _: Context,
    ) -> impl Future<Output = Result<Option<protocol::GetPromptResponse>, RequestError>> + Send
    {
        let message = protocol::PromptMessage::new_text(
            protocol::Role::User,
            format!("prompt {}", params.name),
        );
        let result = protocol::GetPromptResult::new(vec![message]);
        std::future::ready(Ok(Some(protocol::GetPromptResponse::Complete(result))))
    }
}

#[tokio::test]
async fn a_providers_transforms_cover_every_kind_of_component() {
    let provider = Transformed::new(Each).with(Namespace::new("v"));
    let described = format!("{provider:?}");
    let server = FastMCP::new("s").add_provider(provider, None);
    let client = Client::connect(&server).await.unwrap();

    let tools = client.list_tools().await.unwrap();
    let resources = client.list_resources().await.unwrap();
    let templates = client.list_resource_templates().await.unwrap();
    let prompts = client.list_prompts().await.unwrap();
    let fixed = client.read_resource("data://v/r").await.unwrap();
    let variable = client.read_resource("data://v/t/7").await.unwrap();
    let outside = client.read_resource("data://t/7").await.unwrap_err();
    let prompt = client.get_prompt("v_p", json!({})).await.unwrap();
    let old_prompt = client.get_prompt("p", json!({})).await.unwrap_err();
    client.close().await.unwrap();

    let text = |result: &protocol::ReadResourceResult| match &result.contents[0] {
        protocol::ResourceContents::TextResourceContents { uri, text, .. } => {
            (uri.clone(), text.clone())
        }
        other => panic!("not text: {other:?}"),
    };
    assert_eq!(tools[0].name, "v_t");
    assert!(described.contains("Namespace"), "{described}");
    assert_eq!(
        (
            resources[0].uri.as_str(),
            templates[0].uri_template.as_str(),
            prompts[0].name.as_str(),
        ),
        ("data://v/r", "data://v/t/{id}", "v_p")
    );
    assert_eq!(
        (text(&fixed), text(&variable), outside.to_string()),
        (
            ("data://v/r".to_owned(), "read data://r".to_owned()),
            ("data://v/t/7".to_owned(), "read data://t/7".to_owned()),
            "unknown resource: data://t/7 (-32602)".to_owned()
        )
    );
    assert_eq!(
        (
            prompt.messages[0].content.as_text().unwrap().text.as_str(),
            old_prompt.to_string()
        ),
        ("prompt p", "unknown prompt: p (-32602)".to_owned())
    );
}

struct PrivateTool(crate::auth::AuthCheck);

impl super::Transform for PrivateTool {
    fn list_tools(
        &self,
        mut tools: Vec<super::ServedTool>,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<super::ServedTool>, RequestError>> + Send {
        tools.push(private_tool(self.0.clone()));
        std::future::ready(Ok(tools))
    }

    async fn get_tool(
        &self,
        name: &str,
        ctx: &Context,
        next: super::Next<'_, super::ToolKind>,
    ) -> Result<Option<super::ServedTool>, RequestError> {
        if name == "private" {
            return Ok(Some(private_tool(self.0.clone())));
        }
        next.get(name, ctx).await
    }
}

fn private_tool(check: crate::auth::AuthCheck) -> super::ServedTool {
    echo("private").auth(check).into()
}

#[tokio::test]
async fn a_tool_added_by_a_provider_transform_keeps_its_auth_checks() {
    let provider =
        Transformed::new(Listed).with(PrivateTool(crate::auth::require_scopes(["admin"])));
    let server = FastMCP::new("s").add_provider(provider, None);
    let client = Client::connect(&server).await.unwrap();
    let tools = client.list_tools().await.unwrap();
    let denied = client.call_tool_raw("private", json!({})).await;
    client.close().await.unwrap();

    assert_eq!(tools.len(), 1);
    assert_eq!(
        denied.unwrap_err().to_string(),
        "unknown tool: private (-32602)"
    );
}

#[tokio::test]
async fn a_provider_declines_a_request_outside_its_namespace() {
    let provider = Transformed::new(Each).with(Namespace::new("v"));
    let ctx = super::lookup::detached(&FastMCP::new("s"));
    let tools = Transformed::new(Listed).with(Namespace::new("v"));
    let tool = tools
        .call_tool(CallToolRequestParams::new("t"), ctx.clone())
        .await
        .unwrap();
    let prompt = provider
        .render_prompt(protocol::GetPromptRequestParams::new("p"), ctx.clone())
        .await
        .unwrap();
    let resource = provider
        .read_resource(protocol::ReadResourceRequestParams::new("data://r"), ctx)
        .await
        .unwrap();

    assert_eq!(
        (tool.is_none(), prompt.is_none(), resource.is_none()),
        (true, true, true)
    );
}

#[tokio::test]
async fn a_provider_tool_checks_the_tags_a_server_transform_adds() {
    use crate::transforms::{ToolTransform, ToolTransformConfig};

    let check = crate::auth::restrict_tag("secret", ["admin"]);
    let provider = Transformed::new(Listed).with(PrivateTool(check));
    let config = ToolTransformConfig::new().tags(["secret"]);
    let server = FastMCP::new("s")
        .add_provider(provider, None)
        .add_transform(ToolTransform::new([("private", config)]).unwrap());
    let client = Client::connect(&server).await.unwrap();
    let tools = client.list_tools().await.unwrap();
    let denied = client.call_tool_raw("private", json!({})).await;
    client.close().await.unwrap();

    assert_eq!(tools.len(), 1);
    assert_eq!(
        denied.unwrap_err().to_string(),
        "unknown tool: private (-32602)"
    );
}

#[tokio::test]
async fn task_lookup_follows_a_provider_transform_before_a_server_transform() {
    let provider = Transformed::new(Listed).with(rename("listed", "shown"));
    let server = FastMCP::new("s")
        .add_provider(provider, Some("p"))
        .add_transform(Namespace::new("outer"));
    let ctx = super::lookup::detached(&server);
    let found = server
        .handle()
        .find_tool("outer_p_shown", &ctx)
        .await
        .unwrap();
    assert_eq!(found.definition.name, "outer_p_shown");
    assert_eq!(found.task, crate::tools::TaskConfig::required());
}

#[tokio::test]
async fn a_synthetic_provider_tool_cannot_inherit_a_task_mode() {
    let provider =
        Transformed::new(Listed).with(PrivateTool(crate::auth::restrict_tag("none", ["admin"])));
    let server = FastMCP::new("s").add_provider(provider, None);
    let ctx = super::lookup::detached(&server);
    let found = server.handle().find_tool("private", &ctx).await.unwrap();
    assert_eq!(found.task, crate::tools::TaskConfig::forbidden());
}

#[tokio::test]
async fn a_transform_tool_cannot_inherit_a_local_tasks_mode() {
    let server = FastMCP::new("s")
        .tool(echo("private").task(true))
        .add_transform(PrivateTool(crate::auth::restrict_tag("none", ["admin"])));
    let ctx = super::lookup::detached(&server);

    let found = server.handle().find_tool("private", &ctx).await.unwrap();

    assert_eq!(found.task, crate::tools::TaskConfig::forbidden());
}

#[tokio::test]
async fn a_provider_transform_rechecks_the_task_mode_before_dispatch() {
    let provider =
        Transformed::new(Listed).with(PrivateTool(crate::auth::restrict_tag("none", ["admin"])));
    let mut ctx = super::lookup::detached(&FastMCP::new("s"));
    ctx.task_leg = true;
    let result = provider
        .call_tool(CallToolRequestParams::new("private"), ctx)
        .await;

    assert_eq!(
        result.err().unwrap().to_string(),
        "unknown tool: private (-32602)"
    );
}

fn local() -> FastMCP {
    use crate::{
        prompts::{Arguments, Prompt},
        resources::{Params, Resource},
    };

    FastMCP::new("local")
        .tool(echo("t"))
        .prompt(Prompt::new("p", |_: Context, _: Arguments| async { "ok" }))
        .resource(Resource::new("data://r", |_: Context, _: Params| async { "ok" }).unwrap())
}

#[rstest::rstest]
#[case::provider(FastMCP::new("provided").add_provider(Each, None))]
#[case::registered(local())]
#[tokio::test]
async fn disabled_during_lookup_prevents_dispatch(#[case] server: FastMCP) {
    use super::lookup::detached;
    use crate::{auth::Access, transforms::server as dispatch, visibility::Match};

    let handle = server.handle();
    let ctx = detached(&server);
    let access = Access::of(&ctx);
    let tool = handle.served_tool("t", &ctx).await.unwrap().unwrap();
    let prompt = dispatch::prompt(&ctx, "p", &access).await.unwrap().unwrap();
    let resource = dispatch::resource(&ctx, "data://r", &access)
        .await
        .unwrap()
        .unwrap();

    handle.disable(Match::all());

    let call = tool
        .call(CallToolRequestParams::new("t"), ctx.clone())
        .await;
    let render = prompt
        .call(protocol::GetPromptRequestParams::new("p"), ctx.clone())
        .await;
    let read = resource
        .read(protocol::ReadResourceRequestParams::new("data://r"), ctx)
        .await;
    assert_eq!(call.unwrap_err().to_string(), "unknown tool: t (-32602)");
    assert_eq!(
        render.unwrap_err().to_string(),
        "unknown prompt: p (-32602)"
    );
    assert_eq!(
        read.unwrap_err().to_string(),
        "unknown resource: data://r (-32002)"
    );
}

#[rstest::rstest]
#[case::provider(FastMCP::new("provided").add_provider(Each, None))]
#[case::registered(local())]
#[tokio::test]
async fn disabled_source_rejects_the_retained_alias(#[case] server: FastMCP) {
    use super::lookup::detached;
    use crate::{auth::Access, transforms::server as dispatch, visibility::Match};
    let server = server.add_transform(Namespace::new("ns"));
    let handle = server.handle();
    let ctx = detached(&server);
    let access = Access::of(&ctx);
    let tool = handle.served_tool("ns_t", &ctx).await.unwrap().unwrap();
    let prompt = dispatch::prompt(&ctx, "ns_p", &access)
        .await
        .unwrap()
        .unwrap();
    let resource = dispatch::resource(&ctx, "data://ns/r", &access)
        .await
        .unwrap()
        .unwrap();

    handle.disable(Match::default().keys(["tool:t@", "prompt:p@", "resource:data://r@"]));
    let render = prompt
        .call(protocol::GetPromptRequestParams::new("ns_p"), ctx.clone())
        .await;
    let read = resource
        .read(
            protocol::ReadResourceRequestParams::new("data://ns/r"),
            ctx.clone(),
        )
        .await;
    let call = tool.call(CallToolRequestParams::new("ns_t"), ctx).await;
    assert_eq!(call.unwrap_err().to_string(), "unknown tool: ns_t (-32602)");
    assert_eq!(
        render.unwrap_err().to_string(),
        "unknown prompt: ns_p (-32602)"
    );
    assert_eq!(
        read.unwrap_err().to_string(),
        "unknown resource: data://ns/r (-32002)"
    );
}
