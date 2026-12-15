//! A listener hears of changes to components it may see, and of updates
//! to resources it may read, and of nothing else.  Each test makes a
//! change the listener must not hear, then one it must, and checks that
//! the first thing it hears is the second: the stream delivers the changes of one
//! kind in order, list changes or resource updates, so a leak would
//! arrive first.

use rstest::rstest;
use schemars::JsonSchema;
use serde::Deserialize;
use tokio::sync::mpsc;

use crate::{
    Context, FastMCP, ServerHandle,
    auth::{AuthChecks, AuthMiddleware, checks::tests::Stdio, require_scopes, restrict_tag},
    client::{Client, ConnectTarget},
    middleware::RequestError,
    prompts::{Arguments, Message, Prompt},
    resources::{Params, Resource},
    tools::Tool,
    transforms::{ServedPrompt, ServedTool, Transform},
};

#[derive(Deserialize, JsonSchema)]
struct Empty {}

fn admin() -> AuthChecks {
    require_scopes(["admin"]).into()
}

fn tool(name: &str) -> Tool {
    Tool::new(name, |_: Context, _: Empty| async {})
}

fn resource(uri: &str) -> Resource {
    Resource::new(uri, |_: Context, _: Params| async { "text" }).unwrap()
}

fn prompt(name: &str) -> Prompt {
    Prompt::new(name, |_: Context, _: Arguments| async {
        vec![Message::user("hi")]
    })
}

/// A client of `target`, which holds no token, that reports each
/// notification it hears: the list's kind for a list change and
/// `updated <uri>` for a resource update.
async fn listening(target: impl ConnectTarget) -> (Client, mpsc::UnboundedReceiver<String>) {
    let (tx, rx) = mpsc::unbounded_channel();
    let tell = |kind: &'static str| {
        let tx = tx.clone();
        move || drop(tx.send(kind.to_owned()))
    };
    let updates = tx.clone();
    let client = Client::builder()
        .on_tool_list_changed(tell("tools"))
        .on_prompt_list_changed(tell("prompts"))
        .on_resource_list_changed(tell("resources"))
        .on_resource_updated(move |update| drop(updates.send(format!("updated {}", update.uri))))
        .connect(target)
        .await
        .unwrap();
    (client, rx)
}

/// A server that holds one component of each kind that only an admin may
/// see, and one of each that anyone may.
fn guarded() -> FastMCP {
    FastMCP::new("s")
        .tool(tool("secret").auth(admin()))
        .tool(tool("open"))
        .resource(resource("notes://secret").auth(admin()))
        .resource(resource("notes://{id}").auth(admin()))
        .resource(resource("files://open"))
        .prompt(prompt("secret").auth(admin()))
}

#[rstest]
#[case::add_tool(|h: &ServerHandle| h.add_tool(tool("t").auth(admin())).unwrap(), ServerHandle::notify_prompts_changed, "prompts")]
#[case::replace_hidden_tool(|h: &ServerHandle| h.add_tool(tool("secret").auth(admin())).unwrap(), ServerHandle::notify_prompts_changed, "prompts")]
#[case::remove_tool(|h: &ServerHandle| assert!(h.remove_tool("secret")), ServerHandle::notify_prompts_changed, "prompts")]
#[case::add_resource(|h: &ServerHandle| h.add_resource(resource("a://b").auth(admin())).unwrap(), ServerHandle::notify_tools_changed, "tools")]
#[case::add_template(|h: &ServerHandle| h.add_resource(resource("a://{b}").auth(admin())).unwrap(), ServerHandle::notify_tools_changed, "tools")]
#[case::remove_resource(|h: &ServerHandle| assert!(h.remove_resource("notes://secret")), ServerHandle::notify_tools_changed, "tools")]
#[case::remove_template(|h: &ServerHandle| assert!(h.remove_resource("notes://{id}")), ServerHandle::notify_tools_changed, "tools")]
#[case::add_prompt(|h: &ServerHandle| h.add_prompt(prompt("p").auth(admin())).unwrap(), ServerHandle::notify_tools_changed, "tools")]
#[case::remove_prompt(|h: &ServerHandle| assert!(h.remove_prompt("secret")), ServerHandle::notify_tools_changed, "tools")]
#[tokio::test]
async fn a_change_to_hidden_components_is_not_heard(
    #[case] hidden: fn(&ServerHandle),
    #[case] marker: fn(&ServerHandle),
    #[case] heard: &str,
) {
    let mcp = guarded();
    let (client, mut rx) = listening(&mcp).await;

    hidden(&mcp.handle());
    marker(&mcp.handle());

    assert_eq!(rx.recv().await.as_deref(), Some(heard));
    client.close().await.unwrap();
}

#[rstest]
#[case::add_visible_tool(|h: &ServerHandle| h.add_tool(tool("t")).unwrap(), "tools")]
#[case::hide_a_visible_tool(|h: &ServerHandle| h.add_tool(tool("open").auth(admin())).unwrap(), "tools")]
#[case::show_a_hidden_tool(|h: &ServerHandle| h.add_tool(tool("secret")).unwrap(), "tools")]
#[case::remove_visible_tool(|h: &ServerHandle| assert!(h.remove_tool("open")), "tools")]
#[case::remove_visible_resource(|h: &ServerHandle| assert!(h.remove_resource("files://open")), "resources")]
#[tokio::test]
async fn a_change_to_a_visible_component_is_heard(
    #[case] change: fn(&ServerHandle),
    #[case] heard: &str,
) {
    let mcp = guarded();
    let (client, mut rx) = listening(&mcp).await;

    change(&mcp.handle());

    assert_eq!(rx.recv().await.as_deref(), Some(heard));
    client.close().await.unwrap();
}

#[tokio::test]
async fn auth_middleware_hides_changes_to_what_it_denies() {
    let mcp = FastMCP::new("s").middleware(AuthMiddleware::new(restrict_tag("admin", ["admin"])));
    let (client, mut rx) = listening(&mcp).await;

    mcp.handle()
        .add_tool(tool("purge").tags(["admin"]))
        .unwrap();
    mcp.handle().add_tool(tool("open")).unwrap();
    mcp.handle().notify_prompts_changed();

    assert_eq!(
        (rx.recv().await.as_deref(), rx.recv().await.as_deref()),
        (Some("tools"), Some("prompts"))
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn over_stdio_a_change_to_a_guarded_component_is_heard() {
    let mcp = guarded();
    let (client, mut rx) = listening(Stdio(mcp.clone())).await;

    mcp.handle().add_tool(tool("t").auth(admin())).unwrap();

    assert_eq!(rx.recv().await.as_deref(), Some("tools"));
    client.close().await.unwrap();
}

#[rstest]
#[case::hidden_resource("notes://secret")]
#[case::hidden_template("notes://1")]
#[tokio::test]
async fn an_update_to_a_resource_the_listener_may_not_read_is_not_heard(#[case] uri: &str) {
    let mcp = guarded();
    let (client, mut rx) = listening(&mcp).await;
    client.subscribe(uri).await.unwrap();
    client.subscribe("files://open").await.unwrap();

    mcp.handle().notify_resource_updated(uri);
    mcp.handle().notify_resource_updated("files://open");

    assert_eq!(rx.recv().await.as_deref(), Some("updated files://open"));
    client.close().await.unwrap();
}

#[rstest]
#[case::no_middleware(FastMCP::new("s"), "updated else://where")]
#[case::auth_middleware(
    FastMCP::new("s").middleware(AuthMiddleware::new(restrict_tag("admin", ["admin"]))),
    "updated marker://m"
)]
#[tokio::test]
async fn an_update_to_an_unregistered_uri_is_heard_unless_auth_middleware_refuses_its_read(
    #[case] mcp: FastMCP,
    #[case] heard: &str,
) {
    let mcp = mcp.resource(resource("marker://m"));
    let (client, mut rx) = listening(&mcp).await;
    client.subscribe("else://where").await.unwrap();
    client.subscribe("marker://m").await.unwrap();

    mcp.handle().notify_resource_updated("else://where");
    mcp.handle().notify_resource_updated("marker://m");

    assert_eq!(rx.recv().await.as_deref(), Some(heard));
    client.close().await.unwrap();
}

#[tokio::test]
async fn over_stdio_an_update_to_a_guarded_resource_is_heard() {
    let mcp = guarded();
    let (client, mut rx) = listening(Stdio(mcp.clone())).await;
    client.subscribe("notes://secret").await.unwrap();

    mcp.handle().notify_resource_updated("notes://secret");

    assert_eq!(rx.recv().await.as_deref(), Some("updated notes://secret"));
    client.close().await.unwrap();
}

#[rstest]
#[case::denied_skill_file("skill://secret/SKILL.md", "updated skill://public/SKILL.md")]
#[case::allowed_skill_file("skill://public/SKILL.md", "updated skill://public/SKILL.md")]
#[tokio::test]
async fn an_update_to_a_skill_file_is_heard_when_auth_middleware_allows_it(
    #[case] first: &str,
    #[case] heard: &str,
) {
    let outside_secret = crate::auth::AuthCheck::new(
        |ctx: &crate::auth::AuthContext<'_>| !matches!(ctx.component, crate::auth::Component::Resource(r) if r.uri.starts_with("skill://secret/")),
    );
    let mcp = FastMCP::new("s")
        .middleware(AuthMiddleware::new(outside_secret))
        .skill(crate::skills::Skill::new("public", "Public.", "Body").unwrap())
        .skill(crate::skills::Skill::new("secret", "Secret.", "Body").unwrap());
    let (client, mut rx) = listening(&mcp).await;
    client.subscribe(first).await.unwrap();
    client.subscribe("skill://public/SKILL.md").await.unwrap();

    mcp.handle().notify_resource_updated(first);
    mcp.handle()
        .notify_resource_updated("skill://public/SKILL.md");

    assert_eq!(rx.recv().await.as_deref(), Some(heard));
    client.close().await.unwrap();
}

#[tokio::test]
async fn adding_or_removing_a_hidden_version_does_not_announce_a_visible_one() {
    use crate::versions::{VersionFilter, VersionSpec};
    let mcp = FastMCP::new("s")
        .tool(tool("echo").version("1"))
        .version_filter(VersionFilter::new(VersionSpec::default().lt("3")));
    let (client, mut rx) = listening(&mcp).await;
    let h = mcp.handle();

    h.add_tool(tool("echo").version("2").auth(admin())).unwrap();
    h.add_tool(tool("echo").version("3")).unwrap();
    assert!(h.remove_tool_version("echo", "2"));
    assert!(h.remove_tool_version("echo", "3"));
    h.notify_prompts_changed();

    assert_eq!(rx.recv().await.as_deref(), Some("prompts"));
    client.close().await.unwrap();
}

#[tokio::test]
async fn visibility_changes_announce_only_lists_the_listener_saw_change() {
    use crate::visibility::Match;
    let child = guarded().prompt(prompt("visible"));
    let mcp = FastMCP::new("parent").mount(&child, Some("lib"));
    let (client, mut rx) = listening(&mcp).await;

    child.handle().disable(Match::default().names(["secret"]));
    child.handle().disable(Match::default().names(["visible"]));
    assert_eq!(rx.recv().await.as_deref(), Some("prompts"));

    child.handle().disable(Match::default().names(["visible"]));
    mcp.handle().disable(Match::default().names(["lib_open"]));
    assert_eq!(rx.recv().await.as_deref(), Some("tools"));

    child.handle().enable(Match::default().names(["visible"]));
    assert_eq!(rx.recv().await.as_deref(), Some("prompts"));
    client.close().await.unwrap();
}

#[tokio::test]
async fn changes_to_disabled_components_are_silent() {
    let mcp =
        guarded().disable(crate::visibility::Match::default().names(["quiet", "files://open"]));
    let (client, mut rx) = listening(&mcp).await;
    mcp.handle().add_tool(tool("quiet")).unwrap();
    assert!(mcp.handle().remove_tool("quiet"));
    mcp.handle().notify_prompts_changed();
    assert_eq!(rx.recv().await.as_deref(), Some("prompts"));

    client.subscribe("files://open").await.unwrap();
    client.subscribe("files://loud").await.unwrap();
    mcp.handle().notify_resource_updated("files://open");
    mcp.handle().notify_resource_updated("files://loud");
    assert_eq!(rx.recv().await.as_deref(), Some("updated files://loud"));
    client.close().await.unwrap();
}

#[tokio::test]
async fn resources_hidden_inside_a_mount_do_not_send_updates() {
    let child = FastMCP::new("child")
        .resource(resource("files://quiet"))
        .resource(resource("files://loud"))
        .disable(crate::visibility::Match::default().names(["files://quiet"]));
    let parent = FastMCP::new("parent").mount(&child, Some("lib"));
    let (client, mut rx) = listening(&parent).await;
    client.subscribe("files://lib/quiet").await.unwrap();
    client.subscribe("files://lib/loud").await.unwrap();
    parent.handle().notify_resource_updated("files://lib/quiet");
    parent.handle().notify_resource_updated("files://lib/loud");
    assert_eq!(rx.recv().await.as_deref(), Some("updated files://lib/loud"));
    client.close().await.unwrap();
}

#[rstest]
#[case::hidden(FastMCP::disable, "prompts")]
#[case::allowed(FastMCP::enable_only, "tools")]
#[tokio::test]
async fn visibility_of_a_renamed_registration_decides_add_and_remove_notices(
    #[case] apply: fn(FastMCP, crate::visibility::Match) -> FastMCP,
    #[case] expected: &str,
) {
    use crate::transforms::{ToolTransform, ToolTransformConfig};
    let rename = ToolTransform::new([("foo", ToolTransformConfig::new().name("bar"))]).unwrap();
    let mcp = FastMCP::new("s").add_transform(rename);
    let selector = crate::visibility::Match::default().names(["bar"]);
    let mcp = apply(mcp, selector);
    let (client, mut rx) = listening(&mcp).await;
    mcp.handle().add_tool(tool("foo")).unwrap();
    assert!(mcp.handle().remove_tool("foo"));
    mcp.handle().notify_prompts_changed();
    mcp.handle().notify_prompts_changed();
    assert_eq!(rx.recv().await.as_deref(), Some(expected));
    assert_eq!(rx.recv().await.as_deref(), Some(expected));
    client.close().await.unwrap();
}

#[tokio::test]
async fn visibility_of_an_injected_tool_uses_the_rules_for_each_list() {
    let mcp =
        FastMCP::new("s").middleware(crate::middleware::ToolInjectionMiddleware::new([tool(
            "extra",
        )]));
    let (client, mut rx) = listening(&mcp).await;
    mcp.handle()
        .disable(crate::visibility::Match::default().names(["extra"]));
    mcp.handle().notify_prompts_changed();
    assert_eq!(rx.recv().await.as_deref(), Some("tools"));
    client.close().await.unwrap();
}

#[rstest]
#[case::prompt(|h: &ServerHandle| h.add_prompt(prompt("p")).unwrap(), "ns_p", "prompts")]
#[case::resource(|h: &ServerHandle| h.add_resource(resource("data://r")).unwrap(), "data://ns/r", "resources")]
#[case::template(|h: &ServerHandle| h.add_resource(resource("data://{id}")).unwrap(), "data://ns/{id}", "resources")]
#[tokio::test]
async fn visibility_of_namespaced_additions_is_evaluated_after_transforms(
    #[case] register: fn(&ServerHandle),
    #[case] served: &str,
    #[case] notice: &str,
) {
    let mcp = FastMCP::new("s")
        .add_transform(crate::providers::Namespace::new("ns"))
        .enable_only(crate::visibility::Match::default().names([served]));
    let (client, mut rx) = listening(&mcp).await;
    register(&mcp.handle());
    mcp.handle().notify_tools_changed();
    assert_eq!(rx.recv().await.as_deref(), Some(notice));
    client.close().await.unwrap();
}

#[rstest]
#[case::hidden(FastMCP::disable, "prompts")]
#[case::allowed(FastMCP::enable_only, "tools")]
#[tokio::test]
async fn visibility_of_a_mounted_registration_uses_the_parent_transform(
    #[case] apply: fn(FastMCP, crate::visibility::Match) -> FastMCP,
    #[case] expected: &str,
) {
    let child = FastMCP::new("child");
    let mcp = FastMCP::new("s")
        .mount(&child, Some("lib"))
        .add_transform(crate::providers::Namespace::new("ns"));
    let mcp = apply(
        mcp,
        crate::visibility::Match::default().names(["ns_lib_foo"]),
    );
    let (client, mut rx) = listening(&mcp).await;
    child.handle().add_tool(tool("foo")).unwrap();
    mcp.handle().notify_prompts_changed();
    assert_eq!(rx.recv().await.as_deref(), Some(expected));
    client.close().await.unwrap();
}

#[rstest]
#[case::raw(FastMCP::new("s"), "echo")]
#[case::renamed(FastMCP::new("s").add_transform(crate::providers::Namespace::new("ns")), "ns_echo")]
#[tokio::test]
async fn visibility_suppresses_hidden_versions_and_reports_changed_version_lists(
    #[case] server: FastMCP,
    #[case] name: &str,
) {
    let rule = crate::visibility::Match::default()
        .names([name])
        .version(crate::versions::VersionSpec::exact("2"));
    let server = server.tool(tool("echo").version("3")).disable(rule.clone());
    let (client, mut rx) = listening(&server).await;
    let h = server.handle();
    h.add_tool(tool("echo").version("2")).unwrap();
    assert!(h.remove_tool_version("echo", "2"));
    h.add_tool(tool("echo").version("2")).unwrap();
    h.notify_prompts_changed();
    assert_eq!(rx.recv().await.as_deref(), Some("prompts"));
    h.enable(rule);
    h.notify_prompts_changed();
    assert_eq!(rx.recv().await.as_deref(), Some("tools"));
    client.close().await.unwrap();
}

fn versions_before_two() -> FastMCP {
    use crate::versions::{VersionFilter, VersionSpec};
    FastMCP::new("filtered").version_filter(VersionFilter::new(VersionSpec::default().lt("2")))
}

#[rstest]
#[case::child_filters(versions_before_two(), FastMCP::new("parent"), "prompts")]
#[case::parent_filters(FastMCP::new("child"), versions_before_two(), "tools")]
#[tokio::test]
async fn version_filters_on_registration_notices_belong_to_the_origin(
    #[case] child: FastMCP,
    #[case] parent: FastMCP,
    #[case] first: &str,
) {
    let parent = parent.mount(&child, Some("lib"));
    let (client, mut rx) = listening(&parent).await;
    child.handle().add_tool(tool("echo").version("2")).unwrap();
    parent.handle().notify_prompts_changed();
    assert_eq!(rx.recv().await.as_deref(), Some(first));
    client.close().await.unwrap();
}

#[rstest]
#[case::both_visible(&["other"], "tools")]
#[case::only_first_visible(&["right_echo"], "tools")]
#[case::only_second_visible(&["left_echo"], "tools")]
#[case::neither_visible(&["left_echo", "right_echo"], "prompts")]
#[tokio::test]
async fn a_listener_hears_one_change_if_either_mount_path_is_visible(
    #[case] hidden: &[&str],
    #[case] first: &str,
) {
    use crate::visibility::Match;
    let leaf = FastMCP::new("leaf");
    let left = FastMCP::new("left").mount(&leaf, Some("left"));
    let middle = FastMCP::new("middle").mount(&leaf, None);
    let right = FastMCP::new("right").mount(&middle, Some("right"));
    let parent = FastMCP::new("parent")
        .mount(&left, None)
        .mount(&right, None);
    let root = FastMCP::new("root")
        .mount(&parent, None)
        .disable(Match::default().names(hidden.iter().copied()));
    let (client, mut rx) = listening(&root).await;

    leaf.handle().add_tool(tool("echo")).unwrap();
    root.handle().notify_prompts_changed();
    root.handle().notify_prompts_changed();

    assert_eq!(rx.recv().await.as_deref(), Some(first));
    assert_eq!(rx.recv().await.as_deref(), Some("prompts"));
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_diamond_change_hidden_on_both_intermediate_servers_is_silent() {
    use crate::visibility::Match;
    let leaf = FastMCP::new("leaf");
    let left = FastMCP::new("left")
        .mount(&leaf, Some("left"))
        .disable(Match::default().names(["left_echo"]));
    let right = FastMCP::new("right")
        .mount(&leaf, Some("right"))
        .disable(Match::default().names(["right_echo"]));
    let root = FastMCP::new("root").mount(&left, None).mount(&right, None);
    let (client, mut rx) = listening(&root).await;

    leaf.handle().add_tool(tool("echo")).unwrap();
    root.handle().notify_prompts_changed();

    assert_eq!(client.list_tools().await.unwrap(), []);
    assert_eq!(rx.recv().await.as_deref(), Some("prompts"));
    client.close().await.unwrap();
}

struct LivePrompts(mpsc::UnboundedSender<()>);

impl crate::providers::Provider for LivePrompts {
    fn list_prompts(
        &self,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<crate::protocol::Prompt>, RequestError>> {
        self.0.send(()).unwrap();
        std::future::ready(Ok(Vec::new()))
    }
}

#[tokio::test]
async fn a_mounted_tool_change_leaves_live_prompt_sources_alone() {
    let (tx, rx) = mpsc::unbounded_channel();
    let leaf = FastMCP::new("leaf");
    let root = FastMCP::new("root")
        .mount(&leaf, None)
        .add_provider(LivePrompts(tx), None);
    let (client, mut changes) = listening(&root).await;

    leaf.handle().add_tool(tool("echo")).unwrap();
    root.handle().notify_prompts_changed();

    assert_eq!(changes.recv().await.as_deref(), Some("tools"));
    assert_eq!(rx.len(), 0);
    client.close().await.unwrap();
}

/// A transform can consult other lists while deciding which tools to
/// expose. A registration replay must leave those lists intact.
struct ToolDependencies(mpsc::UnboundedSender<[usize; 3]>);

impl Transform for ToolDependencies {
    async fn list_tools(
        &self,
        tools: Vec<ServedTool>,
        ctx: &Context,
    ) -> Result<Vec<ServedTool>, RequestError> {
        let counts = [
            ctx.list_prompts().await?.len(),
            ctx.list_resources().await?.len(),
            ctx.list_resource_templates().await?.len(),
        ];
        self.0.send(counts).unwrap();
        Ok(tools)
    }
}

#[tokio::test]
async fn replaying_a_tool_preserves_the_other_lists_its_transform_reads() {
    let (tx, mut counts) = mpsc::unbounded_channel();
    let server = FastMCP::new("notes")
        .prompt(prompt("summary"))
        .resource(resource("notes://index"))
        .resource(resource("notes://{id}"))
        .add_transform(ToolDependencies(tx));
    let (client, mut changes) = listening(&server).await;

    server.handle().add_tool(tool("read")).unwrap();
    server.handle().notify_prompts_changed();

    assert_eq!(changes.recv().await.as_deref(), Some("tools"));
    assert_eq!(counts.try_recv().unwrap(), [1, 1, 1]);
    assert_eq!(counts.try_recv().unwrap(), [1, 1, 1]);
    client.close().await.unwrap();
}

struct PromptDependencies(mpsc::UnboundedSender<usize>);

impl Transform for PromptDependencies {
    async fn list_prompts(
        &self,
        prompts: Vec<ServedPrompt>,
        ctx: &Context,
    ) -> Result<Vec<ServedPrompt>, RequestError> {
        self.0.send(ctx.list_tools().await?.len()).unwrap();
        Ok(prompts)
    }
}

#[tokio::test]
async fn replaying_a_prompt_preserves_the_tools_its_transform_reads() {
    let (tx, mut counts) = mpsc::unbounded_channel();
    let server = FastMCP::new("notes")
        .tool(tool("read"))
        .add_transform(PromptDependencies(tx));
    let (client, mut changes) = listening(&server).await;

    server.handle().add_prompt(prompt("summary")).unwrap();
    server.handle().notify_tools_changed();

    assert_eq!(changes.recv().await.as_deref(), Some("prompts"));
    assert_eq!(counts.try_recv().unwrap(), 1);
    assert_eq!(counts.try_recv().unwrap(), 1);
    client.close().await.unwrap();
}

#[tokio::test]
async fn skill_source_updates_reach_subscribers_through_middleware() {
    use crate::skills::{Skill, SkillCatalogProvider};

    let source = SkillCatalogProvider::new(|_| async {
        let skill = Skill::new("runbook", "Ops checks.", "Check status.")?;
        Ok(std::collections::BTreeMap::from([(
            "ops/runbook".to_owned(),
            skill,
        )]))
    });
    let mcp = FastMCP::new("ops")
        .skill_source(source)
        .resource(resource("marker://m"))
        .middleware(crate::middleware::TimingMiddleware::default())
        .middleware(AuthMiddleware::new(restrict_tag("admin", ["admin"])));
    let (client, mut rx) = listening(&mcp).await;
    let uri = "skill://ops/runbook/SKILL.md";
    client.read_resource(uri).await.unwrap();
    client.subscribe(uri).await.unwrap();
    client.subscribe("marker://m").await.unwrap();

    mcp.handle().notify_resource_updated(uri);
    mcp.handle().notify_resource_updated("marker://m");

    let heard = tokio::time::timeout(std::time::Duration::from_secs(5), rx.recv())
        .await
        .unwrap();
    assert_eq!(
        heard.as_deref(),
        Some("updated skill://ops/runbook/SKILL.md")
    );
    client.close().await.unwrap();
}
