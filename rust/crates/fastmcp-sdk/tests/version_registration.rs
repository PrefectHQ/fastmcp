//! Version selection at registration and through the protocol.
use fastmcp::{
    Context, FastMCP,
    auth::require_scopes,
    client::{Client, ClientExtension},
    prompt, prompts,
    protocol::JsonObject,
    providers::Namespace,
    resource, resources, tool, tools,
    tools::Tool,
};
use rstest::rstest;
use serde_json::{Value, json};

#[tool(name = "echo", version = "1.9")]
fn first() -> &'static str {
    "old"
}

#[prompt(name = "say", version = "1.9")]
fn prompt_one() -> &'static str {
    "old"
}

#[resource("cfg://text", version = "1.9")]
fn fixed_one() -> &'static str {
    "old"
}

#[resource("cfg://{id}", version = "1.9")]
fn template_one(id: String) -> String {
    ["old ".to_owned(), id].concat()
}

fn plain(name: &str) -> Tool {
    Tool::new(name, |_: Context, _: JsonObject| async { "plain" })
}

fn echo(version: &'static str) -> Tool {
    Tool::new(
        "echo",
        move |_: Context, _: JsonObject| async move { version },
    )
    .version(version)
}

fn versions() -> FastMCP {
    FastMCP::new("versions")
        .tools(tools![first])
        .tool(echo("1.10"))
        .tool(echo("2").auth(require_scopes(["admin"])))
        .prompts(prompts![prompt_one])
        .resources(resources![fixed_one, template_one])
}

struct Pin(Value);
impl ClientExtension for Pin {
    fn identifier(&self) -> &'static str {
        "example/version"
    }
    fn request_meta(&self, _: &str) -> JsonObject {
        JsonObject::from_iter([("fastmcp".to_owned(), json!({"version":self.0}))])
    }
}

#[tokio::test]
async fn lists_only_versions_the_caller_can_use() {
    let server = versions();
    let client = Client::connect(&server).await.unwrap();
    let tools = client.list_tools().await.unwrap();
    client.close().await.unwrap();
    assert_eq!(tools.len(), 1);
    assert_eq!(
        json!(tools[0].meta)["fastmcp"],
        json!({"tags":[],"version":"1.10", "versions":["1.10", "1.9"]})
    );
}

#[rstest]
#[case(json!("1.9.0"), "old")]
#[case(json!({"gte":"1","lt":"1.10"}), "old")]
#[case(json!(null), "1.10")]
#[tokio::test]
async fn transformed_calls_select_the_requested_version(
    #[case] request: Value,
    #[case] expected: &str,
) {
    let server = versions().add_transform(Namespace::new("v"));
    let client = Client::builder()
        .extension(Pin(request))
        .connect(&server)
        .await
        .unwrap();
    let result = client.call_tool_raw("v_echo", json!({})).await.unwrap();
    client.close().await.unwrap();
    assert_eq!(result.content[0].as_text().unwrap().text, expected);
}

#[tokio::test]
async fn removes_one_version() {
    let server = versions();
    assert!(server.handle().remove_tool_version("echo", "1.10"));
    let client = Client::connect(&server).await.unwrap();
    let result = client.call_tool_raw("echo", json!({})).await.unwrap();
    client.close().await.unwrap();
    assert_eq!(result.content[0].as_text().unwrap().text, "old");
}

#[rstest]
#[case(json!("2"))]
#[case(json!("4"))]
#[case(json!({"gte":"1"}))]
#[tokio::test]
async fn a_pin_cannot_fall_back_after_denial(#[case] request: Value) {
    let client = Client::builder()
        .extension(Pin(request))
        .connect(&versions())
        .await
        .unwrap();
    let result = client.call_tool_raw("echo", json!({})).await.unwrap_err();
    client.close().await.unwrap();
    assert_eq!(result.to_string(), "unknown tool: echo (-32602)");
}

#[resource("cfg://text", version = "2")]
fn fixed_two() -> &'static str {
    "new"
}

#[resource("cfg://{id}", version = "2")]
fn template_two(id: String) -> String {
    ["new ".to_owned(), id].concat()
}

fn versions_with_new_resources_and_prompt() -> FastMCP {
    versions()
        .prompt(prompts::Prompt::new("say", |_, _| async { "new" }).version("2"))
        .resources(resources![fixed_two, template_two])
}

#[rstest]
#[case(json!(null), "new","new city")]
#[case(json!("1.9"), "old","old city")]
#[tokio::test]
async fn prompts_and_both_kinds_of_resources_select_by_version(
    #[case] pin: Value,
    #[case] expected: &str,
    #[case] place: &str,
) {
    let server = versions_with_new_resources_and_prompt();
    let client = Client::builder()
        .extension(Pin(pin))
        .connect(&server)
        .await
        .unwrap();
    let prompts = client.list_prompts().await.unwrap();
    let resources = client.list_resources().await.unwrap();
    let templates = client.list_resource_templates().await.unwrap();
    let prompt = client.get_prompt("say", json!({})).await.unwrap();
    let fixed = client.read_resource("cfg://text").await.unwrap();
    let template = client.read_resource("cfg://city").await.unwrap();
    client.close().await.unwrap();
    let meta = json!({"tags":[],"version":"2","versions":["2","1.9"]});
    assert_eq!(json!(prompts[0].meta)["fastmcp"], meta);
    assert_eq!(json!(resources[0].meta)["fastmcp"], meta);
    assert_eq!(json!(templates[0].meta)["fastmcp"], meta);
    assert_eq!(json!(prompt)["messages"][0]["content"]["text"], expected);
    assert_eq!(json!(fixed)["contents"][0]["text"], expected);
    assert_eq!(json!(template)["contents"][0]["text"], place);
}

#[tokio::test]
async fn filters_intersect_and_can_exclude_the_unversioned() {
    use fastmcp::versions::{VersionFilter, VersionSpec};
    let server = versions()
        .tool(plain("other"))
        .version_filter(VersionFilter::new(VersionSpec::default().lt("1.10")));
    let client = Client::connect(&server).await.unwrap();
    let before = client.list_tools().await.unwrap();
    server.handle().add_version_filter(
        VersionFilter::new(VersionSpec::default().gte("1.9")).exclude_unversioned(),
    );
    let after = client.list_tools().await.unwrap();
    client.close().await.unwrap();
    assert_eq!(before.len(), 2);
    assert_eq!(after.len(), 1);
    assert_eq!(json!(after[0].meta)["fastmcp"]["versions"], json!(["1.9"]));
}

#[rstest]
#[case("")]
#[case("bad@version")]
#[tokio::test]
async fn invalid_versions_fail_startup_and_live_registration(#[case] bad: &'static str) {
    let server = FastMCP::new("s").tool(echo(bad));
    assert!(Client::connect(&server).await.is_err());
    assert!(FastMCP::new("s").handle().add_tool(echo(bad)).is_err());
}

#[tokio::test]
async fn cannot_mix_versioned_and_unversioned_registrations() {
    let plain = plain("echo");
    let server = FastMCP::new("s").tool(plain.clone()).tool(echo("1"));
    assert!(Client::connect(&server).await.is_err());
    assert!(versions().handle().add_tool(plain).is_err());
}

#[test]
fn duplicate_policy_is_per_version() {
    let handle = FastMCP::new("s")
        .on_duplicate(fastmcp::providers::OnDuplicate::Error)
        .handle();
    handle.add_tool(echo("1")).unwrap();
    handle.add_tool(echo("2")).unwrap();
    assert!(handle.add_tool(echo("1")).is_err());
    assert!(!handle.remove_tool_version("echo", "1.0"));
    assert!(handle.remove_tool("echo"));
    assert!(handle.get_tool("echo").is_none());
}

#[test]
fn handle_lookups_select_newest_before_and_after_removal() {
    let handle = versions().handle();
    assert_eq!(
        json!(handle.get_tool("echo").unwrap().meta)["fastmcp"]["version"],
        "2"
    );
    assert!(handle.remove_tool_version("echo", "2"));
    assert_eq!(
        json!(handle.get_tool("echo").unwrap().meta)["fastmcp"]["version"],
        "1.10"
    );
    assert!(handle.remove_prompt("say"));
    assert!(handle.remove_resource("cfg://text"));
    assert!(handle.remove_resource("cfg://{id}"));
}

#[test]
fn equivalent_versions_use_their_spelling_to_break_ties() {
    let handle = FastMCP::new("s").tool(echo("1.0")).tool(echo("1")).handle();
    assert_eq!(
        json!(handle.get_tool("echo").unwrap().meta)["fastmcp"]["versions"],
        json!(["1.0", "1"])
    );
}

#[tokio::test]
async fn middleware_filters_the_advertised_versions() {
    use fastmcp::auth::{AuthMiddleware, restrict_tag};
    let server = FastMCP::new("s")
        .tool(echo("1"))
        .tool(echo("2").tags(["secret"]))
        .middleware(AuthMiddleware::new(restrict_tag("secret", ["admin"])));
    let client = Client::connect(&server).await.unwrap();
    let tools = client.list_tools().await.unwrap();
    let result = client.call_tool_raw("echo", json!({})).await.unwrap();
    client.close().await.unwrap();
    assert_eq!(json!(tools[0].meta)["fastmcp"]["versions"], json!(["1"]));
    assert_eq!(result.content[0].as_text().unwrap().text, "1");
}

#[tokio::test]
async fn a_call_does_not_run_checks_for_unrelated_tools() {
    use std::sync::{
        Arc,
        atomic::{AtomicUsize, Ordering},
    };
    let count = Arc::new(AtomicUsize::new(0));
    let checked = count.clone();
    let other = plain("other")
        .version("1")
        .auth(fastmcp::auth::AuthCheck::new(
            move |_: &fastmcp::auth::AuthContext<'_>| {
                checked.fetch_add(1, Ordering::Relaxed);
                true
            },
        ));
    let server = versions().tool(other);
    let client = Client::connect(&server).await.unwrap();
    client.call_tool_raw("echo", json!({})).await.unwrap();
    assert_eq!(count.load(Ordering::Relaxed), 0);
    client.call_tool_raw("other", json!({})).await.unwrap();
    client.close().await.unwrap();
    assert!(count.load(Ordering::Relaxed) > 0);
}

#[tokio::test]
async fn nested_calls_do_not_inherit_the_outer_version_pin() {
    use fastmcp::resources::Resource;
    let report = Tool::new("report", |ctx: Context, _: JsonObject| async move {
        let body = ctx.read_resource("cfg://text").await.unwrap();
        json!(body)["contents"][0]["text"]
            .as_str()
            .unwrap()
            .to_owned()
    })
    .version("1.9");
    let server = versions().tool(report).resource(
        Resource::new("cfg://text", |_, _| async { "new" })
            .unwrap()
            .version("2"),
    );
    let client = Client::builder()
        .extension(Pin(json!("1.9")))
        .connect(&server)
        .await
        .unwrap();
    let result = client.call_tool_raw("report", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(result.content[0].as_text().unwrap().text, "new");
}

#[test]
fn replacing_one_version_leaves_others() {
    let server = FastMCP::new("s")
        .on_duplicate(fastmcp::providers::OnDuplicate::Replace)
        .tool(echo("1"))
        .tool(echo("2"))
        .tool(echo("2").tags(["latest"]));
    let handle = server.handle();
    let listed = handle.get_tool("echo").unwrap();
    assert_eq!(
        json!(listed.meta)["fastmcp"],
        json!({"version":"2","versions":["2","1"],"tags":["latest"]})
    );
    assert!(handle.remove_tool_version("echo", "2"));
    assert_eq!(
        json!(handle.get_tool("echo").unwrap().meta)["fastmcp"]["version"],
        "1"
    );
}

#[test]
fn versioned_removals_leave_other_resource_and_prompt_versions_available() {
    let handle = versions_with_new_resources_and_prompt().handle();
    assert!(handle.remove_resource_version("cfg://text", "2"));
    assert!(handle.remove_resource_version("cfg://{id}", "2"));
    assert!(handle.remove_prompt_version("say", "2"));
    assert_eq!(
        json!(handle.get_resource("cfg://text").unwrap().meta)["fastmcp"]["versions"],
        json!(["1.9"])
    );
    assert_eq!(
        json!(handle.get_resource_template("cfg://city").unwrap().meta)["fastmcp"]["versions"],
        json!(["1.9"])
    );
    assert_eq!(
        json!(handle.get_prompt("say").unwrap().meta)["fastmcp"]["versions"],
        json!(["1.9"])
    );
}

fn after_first() -> fastmcp::visibility::Match {
    fastmcp::visibility::Match::default()
        .version(fastmcp::versions::VersionSpec::default().gte("1.10"))
}

#[tokio::test]
async fn visibility_selects_before_listing_and_lookup_for_every_kind() {
    let server = versions_with_new_resources_and_prompt()
        .tool(plain("plain"))
        .disable(after_first());
    let client = Client::connect(&server).await.unwrap();
    let tools = client.list_tools().await.unwrap();
    let meta = json!({"tags":[],"version":"1.9","versions":["1.9"]});
    assert_eq!(tools.len(), 2);
    assert_eq!(json!(tools[0].meta)["fastmcp"], meta);
    assert_eq!(tools[1].name, "plain");
    let handle = server.handle();
    assert_eq!(
        json!(handle.get_tool("echo").unwrap().meta)["fastmcp"],
        meta
    );
    assert_eq!(
        json!(handle.get_prompt("say").unwrap().meta)["fastmcp"],
        meta
    );
    assert_eq!(
        json!(handle.get_resource("cfg://text").unwrap().meta)["fastmcp"],
        meta
    );
    assert_eq!(
        json!(handle.get_resource_template("cfg://city").unwrap().meta)["fastmcp"],
        meta
    );
    let called = client.call_tool_raw("echo", json!({})).await.unwrap();
    assert_eq!(called.content[0].as_text().unwrap().text, "old");
    let prompt = client.get_prompt("say", json!({})).await.unwrap();
    let fixed = client.read_resource("cfg://text").await.unwrap();
    let template = client.read_resource("cfg://city").await.unwrap();
    assert_eq!(json!(prompt)["messages"][0]["content"]["text"], "old");
    assert_eq!(json!(fixed)["contents"][0]["text"], "old");
    assert_eq!(json!(template)["contents"][0]["text"], "old city");
    client.close().await.unwrap();
}

#[rstest]
#[case::raw(after_first().names(["echo"]))]
#[case::alias(after_first().names(["ns_echo"]))]
#[case::exact_key(fastmcp::visibility::Match::default().keys(["tool:ns_echo@1.10"]))]
#[tokio::test]
async fn visibility_selects_an_older_version_for_the_alias(
    #[case] rule: fastmcp::visibility::Match,
) {
    let server = versions().add_transform(Namespace::new("ns")).disable(rule);
    let client = Client::connect(&server).await.unwrap();
    let listed = client.list_tools().await.unwrap();
    assert_eq!(listed.len(), 1);
    assert_eq!(json!(listed[0].meta)["fastmcp"]["versions"], json!(["1.9"]));
    let called = client.call_tool_raw("ns_echo", json!({})).await.unwrap();
    assert_eq!(called.content[0].as_text().unwrap().text, "old");
    client.close().await.unwrap();
}

#[tokio::test]
async fn visibility_does_not_expose_an_older_disabled_version_or_honor_its_pin() {
    let server = versions().disable(
        fastmcp::visibility::Match::default()
            .version(fastmcp::versions::VersionSpec::exact("1.9.0")),
    );
    let client = Client::builder()
        .extension(Pin(json!("1.9")))
        .connect(&server)
        .await
        .unwrap();
    let listed = client.list_tools().await.unwrap();
    assert_eq!(
        json!(listed[0].meta)["fastmcp"]["versions"],
        json!(["1.10"])
    );
    let result = client.call_tool_raw("echo", json!({})).await.unwrap_err();
    client.close().await.unwrap();
    assert_eq!(result.to_string(), "unknown tool: echo (-32602)");
}

#[tokio::test]
async fn version_visibility_checks_the_alias_after_both_renames() {
    use fastmcp::transforms::{ToolTransform, ToolTransformConfig};
    let rename = ToolTransform::new([("echo", ToolTransformConfig::new().name("say"))]).unwrap();
    let server = versions()
        .add_transform(rename)
        .add_transform(Namespace::new("ns"))
        .enable_only(
            fastmcp::visibility::Match::default()
                .names(["ns_say"])
                .version(fastmcp::versions::VersionSpec::exact("1.9")),
        );
    let client = Client::connect(&server).await.unwrap();
    let listed = client.list_tools().await.unwrap();
    assert_eq!(json!(listed[0].meta)["fastmcp"]["versions"], json!(["1.9"]));
    let called = client.call_tool_raw("ns_say", json!({})).await.unwrap();
    assert_eq!(called.content[0].as_text().unwrap().text, "old");
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_version_hidden_by_visibility_blocks_a_mounted_twin() {
    let child = FastMCP::new("child").tool(plain("echo"));
    let server = FastMCP::new("s")
        .tool(echo("2"))
        .mount(&child, None)
        .disable(after_first());
    let client = Client::connect(&server).await.unwrap();
    assert_eq!(client.list_tools().await.unwrap().len(), 0);
    assert!(client.call_tool_raw("echo", json!({})).await.is_err());
    client.close().await.unwrap();
}

struct Identity;
impl fastmcp::transforms::Transform for Identity {}

#[tokio::test]
async fn a_version_rule_survives_unrelated_transforms() {
    use fastmcp::transforms::{ToolTransform, ToolTransformConfig};
    let rename = ToolTransform::new([("other", ToolTransformConfig::new().name("new"))]).unwrap();
    let server = versions()
        .add_transform(Identity)
        .add_transform(rename)
        .disable(after_first());
    let client = Client::connect(&server).await.unwrap();
    let tools = client.list_tools().await.unwrap();
    assert_eq!(json!(tools[0].meta)["fastmcp"]["versions"], json!(["1.9"]));
    let called = client.call_tool("echo", json!({})).await.unwrap();
    assert_eq!(called.text(), Some("old"));
    client.close().await.unwrap();
}

#[tokio::test]
async fn the_parent_version_rule_hides_a_mounted_version_from_metadata() {
    let child = FastMCP::new("child").tool(echo("1")).tool(echo("2"));
    let server = FastMCP::new("s")
        .mount(&child, Some("lib"))
        .disable(fastmcp::visibility::Match::default().keys(["tool:lib_echo@1"]));
    let client = Client::connect(&server).await.unwrap();
    let tools = client.list_tools().await.unwrap();
    assert_eq!(json!(tools[0].meta)["fastmcp"]["versions"], json!(["2"]));
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_parent_selects_an_older_version_through_nested_mounts_and_renames() {
    let child = FastMCP::new("child").tool(echo("1")).tool(echo("2"));
    let middle =
        FastMCP::new("middle").mount_with_tool_names(&child, Some("lib"), [("echo", "read")]);
    let server = FastMCP::new("s")
        .mount(&middle, Some("m"))
        .add_transform(Namespace::new("ns"))
        .disable(fastmcp::visibility::Match::default().keys(["tool:ns_m_lib_read@2"]));
    let client = Client::connect(&server).await.unwrap();
    let tools = client.list_tools().await.unwrap();
    assert_eq!(json!(tools[0].meta)["fastmcp"]["versions"], json!(["1"]));
    let result = client
        .call_tool_raw("ns_m_lib_read", json!({}))
        .await
        .unwrap();
    assert_eq!(result.content[0].as_text().unwrap().text, "1");
    client.close().await.unwrap();
}

fn guarded_mount(hidden: &'static str, public: &'static str) -> FastMCP {
    use fastmcp::auth::{AuthMiddleware, restrict_tag};
    let child = FastMCP::new("child")
        .tool(echo(hidden).tags(["secret"]))
        .tool(echo(public));
    FastMCP::new("parent")
        .mount(&child, Some("lib"))
        .middleware(AuthMiddleware::new(restrict_tag("secret", ["admin"])))
}

#[rstest]
#[case::older_secret("1", "2")]
#[case::newer_secret("2", "1")]
#[tokio::test]
async fn mounted_versions_obey_parent_middleware(
    #[case] hidden: &'static str,
    #[case] public: &'static str,
) {
    let server = guarded_mount(hidden, public);
    let client = Client::connect(&server).await.unwrap();
    let tools = client.list_tools().await.unwrap();
    assert_eq!(tools.len(), 1);
    assert_eq!(json!(tools[0].meta)["fastmcp"]["versions"], json!([public]));
    let result = client.call_tool_raw("lib_echo", json!({})).await.unwrap();
    assert_eq!(result.content[0].as_text().unwrap().text, public);
    client.close().await.unwrap();
}

#[rstest]
#[case(json!("2"))]
#[case(json!({"gte":"1"}))]
#[tokio::test]
async fn mounted_version_pins_do_not_fall_back_after_parent_denial(#[case] requested: Value) {
    let server = guarded_mount("2", "1");
    let client = Client::builder()
        .extension(Pin(requested))
        .connect(&server)
        .await
        .unwrap();
    let result = client.call_tool_raw("lib_echo", json!({})).await.unwrap();
    assert_eq!(result.is_error, Some(true));
    assert_eq!(
        result.content[0].as_text().unwrap().text,
        "Authorization failed for tool 'lib_echo': not found or not authorized"
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn mounted_versions_obey_parent_middleware_before_and_after_renaming() {
    use fastmcp::{
        auth::{AuthMiddleware, restrict_tag},
        transforms::{ToolTransform, ToolTransformConfig},
    };
    let child = FastMCP::new("child")
        .tool(echo("1"))
        .tool(echo("2").tags(["secret"]))
        .add_transform(Namespace::new("v"));
    let rename = ToolTransform::new([(
        "lib_v_echo",
        ToolTransformConfig::new().name("answer").tags(["public"]),
    )])
    .unwrap();
    let parent = FastMCP::new("parent")
        .mount(&child, Some("lib"))
        .add_transform(rename)
        .middleware(AuthMiddleware::new(restrict_tag("secret", ["admin"])));
    let outer = FastMCP::new("outer")
        .mount(&parent, Some("ns"))
        .disable(fastmcp::visibility::Match::default().names(["other"]));
    let client = Client::connect(&outer).await.unwrap();
    let tools = client.list_tools().await.unwrap();
    assert_eq!(json!(tools[0].meta)["fastmcp"]["versions"], json!(["1"]));
    let called = client.call_tool_raw("ns_answer", json!({})).await.unwrap();
    assert_eq!(called.content[0].as_text().unwrap().text, "1");
    client.close().await.unwrap();
}
