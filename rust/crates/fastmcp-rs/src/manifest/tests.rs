use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::{Value, json};

use super::{Manifest, ManifestListing, mark_mounted};
use crate::{
    Context, FastMCP,
    client::Client,
    middleware::{Middleware, Next, RequestError},
    prompts::{Arguments, Prompt},
    protocol,
    resources::{Params, Resource},
    skills::Skill,
    tools::Tool,
};

#[derive(Deserialize, JsonSchema)]
struct Empty {}

fn tool(name: &str) -> Tool {
    Tool::new(name, |_: Context, _: Empty| async {})
}

async fn text(_: Context, _: Params) -> String {
    "text".to_owned()
}

fn resource(uri: &str) -> Resource {
    Resource::new(uri, text).unwrap()
}

async fn manifest_of(mcp: &FastMCP) -> Value {
    mcp.manifest().await.unwrap().to_value().unwrap()
}

#[tokio::test]
async fn an_empty_server_has_empty_lists_and_python_s_constants() {
    let manifest = manifest_of(&FastMCP::new("empty")).await;

    assert_eq!(
        manifest,
        json!({
            "server": {
                "name": "empty",
                "instructions": null,
                "version": null,
                "website_url": null,
                "icons": null,
                "generation": 2,
                "capabilities": {
                    "tools": { "listChanged": true },
                    "resources": { "subscribe": false, "listChanged": false },
                    "prompts": { "listChanged": false },
                    "logging": {},
                },
            },
            "environment": { "fastmcp": crate::version(), "mcp": super::RMCP_VERSION },
            "tools": [],
            "prompts": [],
            "resources": [],
            "templates": [],
        })
    );
}

#[tokio::test]
async fn the_server_s_instructions_and_own_version_are_shown() {
    let mcp = FastMCP::new("s")
        .instructions("Read first.")
        .version("2.0.1");

    let manifest = manifest_of(&mcp).await;

    assert_eq!(
        (
            &manifest["server"]["instructions"],
            &manifest["server"]["version"]
        ),
        (&json!("Read first."), &json!("2.0.1"))
    );
}

#[test]
fn the_reported_rmcp_version_is_the_one_in_cargo_lock() {
    let lock = include_str!("../../../../Cargo.lock");
    let entry = lock
        .split("[[package]]")
        .find(|package| package.lines().any(|line| line.trim() == "name = \"rmcp\""));

    let version = entry
        .and_then(|package| package.lines().find(|line| line.starts_with("version")))
        .map(|line| line.trim_start_matches("version = ").trim_matches('"'));

    assert_eq!(version, Some(super::RMCP_VERSION));
}

#[tokio::test]
async fn a_hint_set_to_false_shows_false_and_an_unset_hint_shows_null() {
    let mcp = FastMCP::new("s").tool(tool("t").read_only(false).idempotent(true));

    let manifest = manifest_of(&mcp).await;

    assert_eq!(
        manifest["tools"][0]["annotations"],
        json!({
            "title": null,
            "read_only_hint": false,
            "destructive_hint": null,
            "idempotent_hint": true,
            "open_world_hint": null,
        })
    );
}

#[tokio::test]
async fn a_tool_without_arguments_has_empty_properties() {
    let no_arguments = Tool::new("t", |_: Context, _: Empty| async {});
    let mut definition = no_arguments.definition().clone();
    let mut schema = definition.input_schema.as_ref().clone();
    schema.remove("properties");
    definition.input_schema = schema.into();

    let info = super::ToolInfo::of(&definition);

    assert_eq!(info.input_schema["properties"], json!({}));
}

#[tokio::test]
async fn a_schema_that_is_not_an_object_is_left_as_it_is() {
    let mut definition = tool("t").definition().clone();
    definition.input_schema = json!({ "type": "string" })
        .as_object()
        .cloned()
        .unwrap()
        .into();

    let info = super::ToolInfo::of(&definition);

    assert_eq!(info.input_schema, json!({ "type": "string" }));
}

#[tokio::test]
async fn tags_are_listed_in_order_and_left_out_of_meta() {
    let mcp = FastMCP::new("s")
        .tool(tool("t").tags(["b", "a"]).meta(json!({ "cost": 1 })))
        .resource(resource("data://r").tags(["x"]))
        .prompt(Prompt::new("p", |_: Context, _: Arguments| async { "hi" }).tags(["y"]));

    let manifest = manifest_of(&mcp).await;

    assert_eq!(
        (
            &manifest["tools"][0]["tags"],
            &manifest["tools"][0]["meta"],
            &manifest["resources"][0]["tags"],
            &manifest["resources"][0]["meta"],
            &manifest["prompts"][0]["tags"],
            &manifest["prompts"][0]["meta"],
        ),
        (
            &json!(["b", "a"]),
            &json!({ "cost": 1 }),
            &json!(["x"]),
            &Value::Null,
            &json!(["y"]),
            &Value::Null,
        )
    );
}

#[tokio::test]
async fn other_entries_of_the_fastmcp_meta_are_kept() {
    let mcp = FastMCP::new("s").tool(
        tool("t")
            .tags(["a"])
            .meta(json!({ "fastmcp": { "owner": "ops" } })),
    );

    let manifest = manifest_of(&mcp).await;

    assert_eq!(
        manifest["tools"][0]["meta"],
        json!({ "fastmcp": { "owner": "ops" } })
    );
}

#[tokio::test]
async fn tags_that_are_not_a_list_are_no_tags() {
    let mcp = FastMCP::new("s").tool(tool("t").meta(json!({ "fastmcp": { "tags": "a" } })));

    let manifest = manifest_of(&mcp).await;

    assert_eq!(manifest["tools"][0]["tags"], Value::Null);
}

#[tokio::test]
async fn a_meta_whose_fastmcp_entry_is_not_an_object_is_kept() {
    let mcp = FastMCP::new("s").tool(tool("t").meta(json!({ "fastmcp": 7 })));

    let manifest = manifest_of(&mcp).await;

    assert_eq!(manifest["tools"][0]["meta"], json!({ "fastmcp": 7 }));
}

#[tokio::test]
async fn resources_and_templates_carry_their_names_keys_and_parameters() {
    let mcp = FastMCP::new("s")
        .resource(resource("data://config").name("config"))
        .resource(resource("data://plain"))
        .resource(resource("data://{a}/{b*}").name("pair"));

    let manifest = manifest_of(&mcp).await;

    assert_eq!(
        (
            manifest["resources"]
                .as_array()
                .unwrap()
                .iter()
                .map(|r| (r["key"].as_str().unwrap(), r["name"].as_str().unwrap()))
                .collect::<Vec<_>>(),
            manifest["templates"][0]["key"].clone(),
            manifest["templates"][0]["name"].clone(),
            manifest["templates"][0]["parameters"].clone(),
        ),
        (
            vec![
                ("resource:data://config@", "config"),
                ("resource:data://plain@", "data://plain")
            ],
            json!("template:data://{a}/{b*}@"),
            json!("pair"),
            json!({
                "additionalProperties": false,
                "properties": { "a": { "type": "string" }, "b": { "type": "string" } },
                "required": ["a", "b"],
                "type": "object",
            }),
        )
    );
}

#[tokio::test]
async fn skills_are_listed_as_the_resources_that_serve_them() {
    let skill = Skill::from_files([
        (
            "SKILL.md",
            "---\nname: review\ndescription: Review code.\n---\nRead it.\n",
        ),
        ("ref/guide.md", "Use tests.\n"),
    ])
    .unwrap();

    let manifest = manifest_of(&FastMCP::new("s").skill(skill)).await;

    let uris: Vec<_> = (manifest["resources"].as_array().unwrap().iter())
        .map(|resource| resource["uri"].as_str().unwrap())
        .collect();
    assert_eq!(
        uris,
        [
            "skill://review/SKILL.md",
            "skill://review/ref/guide.md",
            "skill://review/_manifest"
        ]
    );
}

#[tokio::test]
async fn prompt_arguments_show_whether_they_are_required() {
    let prompt = Prompt::new("p", |_: Context, _: Arguments| async { "hi" })
        .argument::<String>("city", Some("The city."))
        .argument::<Option<String>>("days", None);

    let manifest = manifest_of(&FastMCP::new("s").prompt(prompt)).await;

    assert_eq!(
        manifest["prompts"][0]["arguments"],
        json!([
            { "name": "city", "title": null, "description": "The city.", "required": true },
            { "name": "days", "title": null, "description": null, "required": false },
        ])
    );
}

#[tokio::test]
async fn a_prompt_without_arguments_has_none() {
    let prompt = Prompt::new("p", |_: Context, _: Arguments| async { "hi" });

    let manifest = manifest_of(&FastMCP::new("s").prompt(prompt)).await;

    assert_eq!(manifest["prompts"][0]["arguments"], Value::Null);
}

/// Adds one of each component with every field a manifest shows, which the
/// builders cannot set yet.
struct Adds;

fn annotations(priority: f32) -> protocol::Annotations {
    serde_json::from_value(json!({
        "audience": ["user"],
        "priority": priority,
        "lastModified": "2026-01-02T03:04:05Z",
    }))
    .unwrap()
}

fn icons() -> Vec<protocol::Icon> {
    serde_json::from_value(
        json!([{ "src": "https://example.test/i.png", "mimeType": "image/png" }]),
    )
    .unwrap()
}

impl Middleware for Adds {
    async fn on_list_tools(
        &self,
        ctx: Context,
        next: Next<(), Vec<protocol::Tool>>,
    ) -> Result<Vec<protocol::Tool>, RequestError> {
        let mut tools = next.run((), ctx).await?;
        let mut added = tool("added").definition().clone();
        added.icons = Some(icons());
        added.output_schema = Some(
            json!({ "type": "object" })
                .as_object()
                .cloned()
                .unwrap()
                .into(),
        );
        tools.push(added);
        Ok(tools)
    }

    async fn on_list_resources(
        &self,
        ctx: Context,
        next: Next<(), Vec<protocol::Resource>>,
    ) -> Result<Vec<protocol::Resource>, RequestError> {
        let mut resources = next.run((), ctx).await?;
        let mut added = protocol::Resource::new("data://added", "added");
        added.annotations = Some(annotations(0.0));
        added.icons = Some(icons());
        resources.push(added);
        let mut icons_only = protocol::Resource::new("data://icons", "icons");
        icons_only.icons = Some(vec![]);
        resources.push(icons_only);
        Ok(resources)
    }

    async fn on_list_resource_templates(
        &self,
        ctx: Context,
        next: Next<(), Vec<protocol::ResourceTemplate>>,
    ) -> Result<Vec<protocol::ResourceTemplate>, RequestError> {
        let mut templates = next.run((), ctx).await?;
        let mut added = protocol::ResourceTemplate::new("data://added/{id}", "added");
        added.annotations = Some(annotations(0.1));
        added.icons = Some(icons());
        templates.push(added);
        Ok(templates)
    }

    async fn on_list_prompts(
        &self,
        ctx: Context,
        next: Next<(), Vec<protocol::Prompt>>,
    ) -> Result<Vec<protocol::Prompt>, RequestError> {
        let mut prompts = next.run((), ctx).await?;
        let mut added = protocol::Prompt::new("added", None::<String>, None);
        added.icons = Some(icons());
        prompts.push(added);
        Ok(prompts)
    }
}

#[tokio::test]
async fn middleware_adds_components_that_the_manifest_lists_with_every_field() {
    let manifest = manifest_of(&FastMCP::new("s").middleware(Adds)).await;

    let icon = json!([{ "src": "https://example.test/i.png", "mimeType": "image/png" }]);
    assert_eq!(
        (
            &manifest["tools"][0]["icons"],
            &manifest["tools"][0]["output_schema"],
            &manifest["resources"][0]["annotations"],
            &manifest["resources"][0]["icons"],
            &manifest["resources"][1]["icons"],
            &manifest["templates"][0]["annotations"]["priority"],
            &manifest["templates"][0]["icons"],
            &manifest["prompts"][0]["icons"],
        ),
        (
            &icon,
            &json!({ "type": "object" }),
            &json!({
                "audience": ["user"],
                "priority": 0.0,
                "last_modified": "2026-01-02T03:04:05Z",
            }),
            &icon,
            &Value::Null,
            &json!(0.1),
            &icon,
            &icon,
        )
    );
}

/// Hides every tool named `hidden`, as an auth check does for a caller
/// without a token.
struct HidesHidden;

impl Middleware for HidesHidden {
    async fn on_list_tools(
        &self,
        ctx: Context,
        next: Next<(), Vec<protocol::Tool>>,
    ) -> Result<Vec<protocol::Tool>, RequestError> {
        let mut tools = next.run((), ctx).await?;
        tools.retain(|tool| tool.name != "hidden");
        Ok(tools)
    }
}

#[tokio::test]
async fn middleware_that_hides_a_tool_hides_it_from_the_manifest() {
    let mcp = FastMCP::new("s")
        .tools([tool("shown"), tool("hidden")])
        .middleware(HidesHidden);

    let manifest = manifest_of(&mcp).await;

    assert_eq!(manifest["tools"][0]["name"], "shown");
    assert_eq!(manifest["tools"].as_array().unwrap().len(), 1);
}

#[test]
fn a_mounted_provider_without_fastmcp_metadata_gets_empty_tags() {
    let mut meta = protocol::MetaObject::default();
    meta.0.insert(super::meta::MOUNTED_KEY.into(), json!(true));
    meta.0.insert("vendor".into(), json!("blue"));

    let public = super::meta::public(Some(&meta));

    assert_eq!(
        json!(public),
        json!({"vendor": "blue", "fastmcp": {"tags": []}})
    );
}

/// Marks every tool as mounted, as a mounted server's listing does.
struct Mounts;

impl Middleware for Mounts {
    async fn on_list_tools(
        &self,
        ctx: Context,
        next: Next<(), Vec<protocol::Tool>>,
    ) -> Result<Vec<protocol::Tool>, RequestError> {
        let mut tools = next.run((), ctx.clone()).await?;
        for tool in &mut tools {
            mark_mounted(&ctx, &mut tool.meta);
        }
        Ok(tools)
    }
}

#[tokio::test]
async fn a_mounted_component_shows_fastmcp_tags_in_its_meta() {
    let mcp = FastMCP::new("s")
        .tools([tool("plain"), tool("tagged").tags(["sky"])])
        .middleware(Mounts);

    let manifest = manifest_of(&mcp).await;

    assert_eq!(
        (&manifest["tools"][0]["meta"], &manifest["tools"][1]["meta"]),
        (
            &json!({ "fastmcp": { "tags": [] } }),
            &json!({ "fastmcp": { "tags": ["sky"] } })
        )
    );
}

#[tokio::test]
async fn a_mounted_server_s_components_show_fastmcp_tags_in_every_list() {
    let child = FastMCP::new("child")
        .tool(tool("t").tags(["sky"]))
        .resource(resource("data://r"))
        .resource(resource("data://t/{id}"))
        .prompt(Prompt::new("p", |_: Context, _: Arguments| async { "hi" }));
    let mcp = FastMCP::new("s").mount(&child, Some("kid"));

    let manifest = manifest_of(&mcp).await;

    let empty = json!({ "fastmcp": { "tags": [] } });
    assert_eq!(
        (
            &manifest["tools"][0]["meta"],
            &manifest["resources"][0]["meta"],
            &manifest["templates"][0]["meta"],
            &manifest["prompts"][0]["meta"],
        ),
        (
            &json!({ "fastmcp": { "tags": ["sky"] } }),
            &empty,
            &empty,
            &empty
        )
    );
}

#[tokio::test]
async fn a_client_listing_never_sees_the_mounted_mark() {
    let mcp = FastMCP::new("s").tool(tool("t")).middleware(Mounts);
    let client = Client::connect(&mcp).await.unwrap();

    let tools = client.list_tools().await.unwrap();
    client.close().await.unwrap();

    assert_eq!(json!(tools[0].meta), json!({"fastmcp": {"tags": []}}));
}

/// Fails every list.
struct Fails;

impl Middleware for Fails {
    fn on_list_tools(
        &self,
        _: Context,
        _: Next<(), Vec<protocol::Tool>>,
    ) -> impl Future<Output = Result<Vec<protocol::Tool>, RequestError>> + Send {
        std::future::ready(Err(RequestError::new("the backend is down")))
    }
}

#[tokio::test]
async fn a_list_that_fails_fails_the_manifest_with_its_reason() {
    let error = FastMCP::new("s").middleware(Fails).manifest().await;

    assert_eq!(
        error.unwrap_err().to_string(),
        "manifest: listing tools: the backend is down (-32603)"
    );
}

#[tokio::test]
async fn a_request_state_key_that_cannot_be_used_fails_the_manifest() {
    let error = FastMCP::new("s")
        .request_state_key("short")
        .manifest()
        .await;

    assert!(
        error
            .unwrap_err()
            .to_string()
            .starts_with("manifest: listing tools: "),
    );
}

#[tokio::test]
async fn describing_a_server_does_not_make_it_serve() {
    let mcp = FastMCP::new("s");

    mcp.manifest().await.unwrap();

    assert!(!mcp.handle().serving());
}

#[tokio::test]
async fn the_json_is_indented_by_two_spaces_and_reads_back() {
    let mcp = FastMCP::new("s").tool(tool("t"));
    let manifest = mcp.manifest().await.unwrap();

    let json = manifest.to_json().unwrap();

    assert_eq!(
        (
            json.starts_with("{\n  \"server\": {\n    \"name\": \"s\""),
            serde_json::from_str::<Manifest>(&json).unwrap(),
        ),
        (true, manifest)
    );
}

#[test]
fn the_marker_is_a_value_that_a_listing_context_holds() {
    assert_eq!(format!("{ManifestListing:?}"), "ManifestListing");
}

fn mounted(uri: &str) -> FastMCP {
    FastMCP::new("child").resource(resource(uri))
}

fn review() -> Skill {
    Skill::new("review", "Review code.", "Read it.").unwrap()
}

#[rstest::rstest]
#[case::skills_first(
    FastMCP::new("s").skill(review()).mount(&mounted("data://a"), None),
    ["skill://review/SKILL.md", "skill://review/_manifest", "data://a"]
)]
#[case::mount_first(
    FastMCP::new("s").mount(&mounted("data://a"), None).skill(review()),
    ["data://a", "skill://review/SKILL.md", "skill://review/_manifest"]
)]
#[tokio::test]
async fn resources_list_in_the_order_skills_and_mounts_were_added<const N: usize>(
    #[case] mcp: FastMCP,
    #[case] expected: [&str; N],
) {
    let manifest = manifest_of(&mcp).await;

    let uris: Vec<_> = (manifest["resources"].as_array().unwrap().iter())
        .map(|resource| resource["uri"].as_str().unwrap())
        .collect();
    assert_eq!(uris, expected);
}

#[tokio::test]
async fn a_skill_added_between_two_mounts_lists_between_them() {
    let mcp = FastMCP::new("s")
        .mount(&mounted("data://a"), None)
        .skill(review())
        .mount(&mounted("data://b"), None);

    let manifest = manifest_of(&mcp).await;

    let uris: Vec<_> = (manifest["resources"].as_array().unwrap().iter())
        .map(|resource| resource["uri"].as_str().unwrap())
        .collect();
    assert_eq!(
        uris,
        [
            "data://a",
            "skill://review/SKILL.md",
            "skill://review/_manifest",
            "data://b"
        ]
    );
}
