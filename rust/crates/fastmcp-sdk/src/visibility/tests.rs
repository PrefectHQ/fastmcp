use super::{ComponentKind, Match};
use crate::{
    Context, FastMCP,
    auth::Component,
    client::Client,
    protocol::{self, JsonObject},
    server::logs::Logs,
    tools::Tool,
};
use rstest::rstest;

#[rstest]
#[case::tool(ComponentKind::Tool, "fetch", None, "tool:fetch@")]
#[case::prompt(ComponentKind::Prompt, "hello", Some("1"), "prompt:hello@1")]
#[case::resource(ComponentKind::Resource, "file://a@b", None, "resource:file://a@b@")]
#[case::template(
    ComponentKind::Template,
    "file://{name}",
    Some("2"),
    "template:file://{name}@2"
)]
fn component_keys_keep_the_at_sign(
    #[case] kind: ComponentKind,
    #[case] name: &str,
    #[case] version: Option<&str>,
    #[case] key: &str,
) {
    assert_eq!(kind.key(name, version), key);
}

fn echo() -> Tool {
    Tool::new("echo", |_: Context, _: JsonObject| async { "echo" }).tags(["local", "public"])
}

#[rstest]
#[case::default(Match::default(), false)]
#[case::all(Match::all().names(["other"]), true)]
#[case::empty(Match::default().tags(Vec::<String>::new()), false)]
#[case::any(Match::default().tags(["other","local"]), true)]
#[case::all_criteria(Match::default().tags(["local"]).names(["other", "echo"]).keys(["tool:echo@"]).components([ComponentKind::Tool]), true)]
#[case::tags_narrow(Match::default().names(["echo"]).tags(["other"]), false)]
#[case::kind_narrows(Match::default().tags(["local"]).components([ComponentKind::Resource]), false)]
fn criteria_narrow_each_other(#[case] selector: Match, #[case] matches: bool) {
    assert_eq!(
        selector.matches(Component::Tool(echo().definition())),
        matches
    );
}

#[test]
fn malformed_keys_warn_and_select_nothing() {
    let (logs, _guard) = Logs::capture();
    let selector = Match::default().keys(["tool:echo"]);
    assert!(!selector.matches(Component::Tool(echo().definition())));
    assert_eq!(
        logs.messages(),
        ["a key without the '@' version delimiter matches nothing"]
    );
}

#[test]
fn keys_read_the_version_from_the_definition() {
    let mut tool = echo().definition().clone();
    tool.meta =
        Some(serde_json::from_value(serde_json::json!({"fastmcp":{"version":"2"}})).unwrap());
    assert_eq!(Component::Tool(&tool).key(), "tool:echo@2");
}

#[test]
fn resource_selectors_match_uri_and_name() {
    let resource = protocol::Resource::new("info://readme", "readme");
    let component = Component::Resource(&resource);
    assert!(Match::default().names(["readme"]).matches(component));
    assert!(Match::default().names(["info://readme"]).matches(component));
}

#[tokio::test]
async fn the_last_matching_rule_decides_for_future_tools_too() {
    let server = FastMCP::new("s")
        .disable(Match::all())
        .enable(Match::default().names(["echo"]))
        .tool(echo());
    let client = Client::connect(&server).await.unwrap();
    assert_eq!(client.list_tools().await.unwrap().len(), 1);
    server
        .handle()
        .enable_only(Match::default().tags(["absent"]));
    assert_eq!(client.list_tools().await.unwrap().len(), 0);
    server.handle().enable(Match::default().tags(["public"]));
    assert_eq!(client.list_tools().await.unwrap().len(), 1);
    client.close().await.unwrap();
}

#[test]
fn registering_or_removing_a_hidden_tool_makes_no_change_announcement() {
    let handle = FastMCP::new("s")
        .disable(Match::default().tags(["private"]))
        .handle();
    let mut changes = handle.subscribe();
    handle.add_tool(echo().tags(["private"])).unwrap();
    assert!(handle.remove_tool("echo"));
    assert!(changes.try_recv().is_none());
    handle.add_tool(echo()).unwrap();
    assert!(changes.try_recv().unwrap().tools);
}
