use super::{echo, rename};
use crate::{
    Context, FastMCP,
    client::Client,
    middleware::RequestError,
    protocol::{self, CallToolRequestParams, CallToolResponse},
    providers::{Namespace, Provider},
    transforms::{Next, ServedTemplate, TemplateKind, Transform, Transformed},
    visibility::Match,
};
use serde_json::json;

struct Versions;

impl Provider for Versions {
    fn list_tools(
        &self,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<protocol::Tool>, RequestError>> + Send {
        std::future::ready(Ok(["2", "1"]
            .map(|v| echo("listed").version(v).definition().clone())
            .into()))
    }

    async fn call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
    ) -> Result<Option<CallToolResponse>, RequestError> {
        let tool = self.get_tool(&params.name, &ctx).await?.unwrap();
        let version = crate::auth::Component::Tool(&tool).version().unwrap();
        let result = protocol::CallToolResult::success(vec![protocol::ContentBlock::text(
            version.to_owned(),
        )]);
        Ok(Some(CallToolResponse::Complete(result)))
    }
}

fn renamed_versions() -> FastMCP {
    let version = |v: &'static str| {
        crate::tools::Tool::new(
            "listed",
            move |_: Context, _: protocol::JsonObject| async move { v },
        )
        .version(v)
    };
    FastMCP::new("s")
        .tool(version("2"))
        .tool(version("1"))
        .add_transform(rename("listed", "shown"))
}

#[rstest::rstest]
#[case::custom_provider(FastMCP::new("s").add_provider(Versions, None), "listed")]
#[case::renamed_registration(renamed_versions(), "shown")]
#[case::renamed_provider(FastMCP::new("s").add_provider(Transformed::new(Versions).with(rename("listed", "shown")), None), "shown")]
#[tokio::test]
async fn disabling_the_newest_public_version_leaves_the_older_one(
    #[case] server: FastMCP,
    #[case] name: &'static str,
) {
    let server = server.disable(Match::default().keys([format!("tool:{name}@2")]));
    let client = Client::connect(&server).await.unwrap();

    let tools = client.list_tools().await.unwrap();
    let call = client.call_tool(name, json!({})).await;
    client.close().await.unwrap();

    assert_eq!(tools.len(), 1);
    assert_eq!(json!(tools[0].meta)["fastmcp"]["versions"], json!(["1"]));
    assert_eq!(call.unwrap().text(), Some("1"));
}

fn version_meta(v: &str) -> protocol::MetaObject {
    protocol::MetaObject(crate::versions::metadata("version", json!(v)))
}

struct Catalog;

impl Provider for Catalog {
    fn list_prompts(
        &self,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<protocol::Prompt>, RequestError>> + Send {
        std::future::ready(Ok(["2", "1"]
            .map(|v| {
                let mut prompt = protocol::Prompt::new("ask", None::<String>, None);
                prompt.meta = Some(version_meta(v));
                prompt
            })
            .into()))
    }
    fn list_resources(
        &self,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<protocol::Resource>, RequestError>> + Send {
        std::future::ready(Ok(["2", "1"]
            .map(|v| {
                let mut resource = protocol::Resource::new("data://report", "report");
                resource.meta = Some(version_meta(v));
                resource
            })
            .into()))
    }
    fn list_resource_templates(
        &self,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<protocol::ResourceTemplate>, RequestError>> + Send {
        std::future::ready(Ok(["2", "1"]
            .map(|v| {
                let mut template = protocol::ResourceTemplate::new("data://items/{id}", "item");
                template.meta = Some(version_meta(v));
                template
            })
            .into()))
    }
}

#[tokio::test]
async fn provider_lists_and_default_lookups_choose_the_same_visible_version() {
    let server = FastMCP::new("s")
        .add_provider(Catalog, None)
        .disable(Match::default().version(crate::versions::VersionSpec::exact("2")));
    let ctx = super::lookup::detached(&server);
    let client = Client::connect(&server).await.unwrap();
    let prompts = client.list_prompts().await.unwrap();
    let resources = client.list_resources().await.unwrap();
    let templates = client.list_resource_templates().await.unwrap();
    client.close().await.unwrap();

    let prompt = Catalog.get_prompt("ask", &ctx).await.unwrap().unwrap();
    let resource = Catalog
        .get_resource("data://report", &ctx)
        .await
        .unwrap()
        .unwrap();
    let template = Catalog
        .get_resource_template("data://items/1", &ctx)
        .await
        .unwrap()
        .unwrap();

    assert_eq!(prompts, std::slice::from_ref(&prompt));
    assert_eq!(resources, std::slice::from_ref(&resource));
    assert_eq!(templates, std::slice::from_ref(&template));
    let expected = json!({"fastmcp":{"version":"1","versions":["1"]}});
    assert_eq!(json!(prompt.meta), expected);
    assert_eq!(json!(resource.meta), expected);
    assert_eq!(json!(template.meta), expected);
}

#[tokio::test]
async fn a_custom_rename_selects_the_visible_prompt_and_resource_handlers() {
    use crate::{
        prompts::{Arguments, Prompt},
        resources::{Params, Resource},
    };
    let prompt = |v: &'static str| {
        Prompt::new("ask", move |_: Context, _: Arguments| async move { v }).version(v)
    };
    let resource = |v: &'static str| {
        Resource::new(
            "data://report",
            move |_: Context, _: Params| async move { v },
        )
        .unwrap()
        .version(v)
    };
    let server = FastMCP::new("s")
        .prompt(prompt("1"))
        .prompt(prompt("2"))
        .resource(resource("1"))
        .resource(resource("2"))
        .add_transform(rename("ask", "query"))
        .add_transform(rename("data://report", "data://shown"))
        .disable(Match::default().keys(["prompt:query@2", "resource:data://shown@2"]));
    let client = Client::connect(&server).await.unwrap();
    let prompts = client.list_prompts().await.unwrap();
    let resources = client.list_resources().await.unwrap();
    let prompt = client.get_prompt("query", json!({})).await;
    let read = client.read_resource("data://shown").await;
    client.close().await.unwrap();

    assert_eq!(prompts.len(), 1, "{prompt:?}");
    assert_eq!(resources.len(), 1, "{read:?}");
    assert_eq!(
        json!(prompt.unwrap())["messages"][0]["content"]["text"],
        "1"
    );
    assert_eq!(json!(read.unwrap())["contents"][0]["text"], "1");
}

#[tokio::test]
async fn a_provider_keeps_all_visible_versions_in_newest_first_order() {
    let server = FastMCP::new("s").add_provider(Versions, None);
    let client = Client::connect(&server).await.unwrap();
    let tools = client.list_tools().await.unwrap();
    client.close().await.unwrap();
    assert_eq!(
        json!(tools[0].meta)["fastmcp"]["versions"],
        json!(["2", "1"])
    );
}

struct Duplicate;

impl Provider for Duplicate {
    fn list_tools(
        &self,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<protocol::Tool>, RequestError>> + Send {
        let tool = echo("same").definition().clone();
        std::future::ready(Ok(vec![tool.clone(), tool]))
    }
}

#[tokio::test]
async fn a_provider_listing_an_unversioned_tool_twice_contributes_one_definition() {
    let server = FastMCP::new("s").add_provider(Duplicate, None);
    let client = Client::connect(&server).await.unwrap();
    let tools = client.list_tools().await.unwrap();
    client.close().await.unwrap();
    assert_eq!(tools.len(), 1);
}

struct MoveTemplates(Namespace);

impl Transform for MoveTemplates {
    async fn list_resource_templates(
        &self,
        items: Vec<ServedTemplate>,
        ctx: &Context,
    ) -> Result<Vec<ServedTemplate>, RequestError> {
        self.0.list_resource_templates(items, ctx).await
    }

    async fn get_resource_template(
        &self,
        uri: &str,
        ctx: &Context,
        next: Next<'_, TemplateKind>,
    ) -> Result<Option<ServedTemplate>, RequestError> {
        self.0.get_resource_template(uri, ctx, next).await
    }
}

#[tokio::test]
async fn a_custom_template_rename_reads_the_version_it_lists() {
    use crate::resources::{Params, Resource};
    let template = |v: &'static str| {
        Resource::new(
            "data://items/{id}",
            move |_: Context, _: Params| async move { v },
        )
        .unwrap()
        .version(v)
    };
    let server = FastMCP::new("s")
        .resource(template("1"))
        .resource(template("2"))
        .add_transform(MoveTemplates(Namespace::new("shown")))
        .disable(Match::default().keys(["template:data://shown/items/{id}@2"]));
    let client = Client::connect(&server).await.unwrap();
    let templates = client.list_resource_templates().await.unwrap();
    let read = client.read_resource("data://shown/items/1").await;
    client.close().await.unwrap();

    assert_eq!(templates.len(), 1);
    assert_eq!(json!(templates[0].meta)["fastmcp"]["version"], "1");
    assert_eq!(json!(read.unwrap())["contents"][0]["text"], "1");
}

#[tokio::test]
async fn a_version_rule_leaves_an_unversioned_template_rename_available() {
    use crate::resources::{Params, Resource};
    let template =
        Resource::new("data://items/{id}", |_: Context, _: Params| async { "ok" }).unwrap();
    let server = FastMCP::new("s")
        .resource(template)
        .add_transform(MoveTemplates(Namespace::new("shown")))
        .disable(Match::default().keys(["template:data://shown/items/{id}@2"]));
    let client = Client::connect(&server).await.unwrap();
    let read = client.read_resource("data://shown/items/1").await.unwrap();
    client.close().await.unwrap();

    assert_eq!(json!(read)["contents"][0]["text"], "ok");
}
