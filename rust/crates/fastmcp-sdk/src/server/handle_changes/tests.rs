use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;

use crate::{
    Context, FastMCP, ServerHandle,
    client::Client,
    prompts::{Arguments, Message, Prompt},
    resources::{Params, Resource},
    server::{Changed, Changes},
    skills::Skill,
    tools::Tool,
};

#[derive(Deserialize, JsonSchema)]
struct Empty {}

fn tool(name: &str) -> Tool {
    Tool::new(name, |_: Context, _: Empty| async { "called" })
}

fn resource(uri: &str) -> Resource {
    Resource::new(uri, |_: Context, _: Params| async { "text" }).unwrap()
}

fn prompt(name: &str) -> Prompt {
    Prompt::new(name, |_: Context, _: Arguments| async {
        vec![Message::user("hi")]
    })
}

/// Everything the receiver has heard so far, without waiting for more.
fn heard(changes: &mut Changes) -> Vec<Changed> {
    let mut heard = Vec::new();
    while let Some(changed) = changes.try_recv() {
        heard.push(changed);
    }
    heard
}

#[tokio::test]
async fn a_removed_tool_is_neither_listed_nor_callable() {
    let mcp = FastMCP::new("s").tool(tool("keep")).tool(tool("drop"));
    let client = Client::connect(&mcp).await.unwrap();

    let removed = mcp.handle().remove_tool("drop");
    let listed = client.list_tools().await.unwrap();
    let called = client.call_tool("drop", json!({})).await;
    client.close().await.unwrap();

    let names: Vec<&str> = listed.iter().map(|tool| &*tool.name).collect();
    assert_eq!(
        (removed, names, called.is_err()),
        (true, vec!["keep"], true)
    );
}

#[tokio::test]
async fn a_removed_resource_and_template_are_neither_listed_nor_read() {
    let mcp = FastMCP::new("s")
        .resource(resource("a://fixed"))
        .resource(resource("a://{id}/template"));
    let client = Client::connect(&mcp).await.unwrap();

    let removed = (
        mcp.handle().remove_resource("a://fixed"),
        mcp.handle().remove_resource("a://{id}/template"),
    );
    let listed = client.list_resources().await.unwrap();
    let templates = client.list_resource_templates().await.unwrap();
    let read = client.read_resource("a://fixed").await;
    let read_templated = client.read_resource("a://1/template").await;
    client.close().await.unwrap();

    assert_eq!(
        (
            removed,
            listed.len(),
            templates.len(),
            read.is_err(),
            read_templated.is_err()
        ),
        ((true, true), 0, 0, true, true)
    );
}

#[tokio::test]
async fn a_removed_prompt_is_neither_listed_nor_got() {
    let mcp = FastMCP::new("s").prompt(prompt("drop"));
    let client = Client::connect(&mcp).await.unwrap();

    let removed = mcp.handle().remove_prompt("drop");
    let listed = client.list_prompts().await.unwrap();
    let got = client.get_prompt("drop", json!({})).await;
    client.close().await.unwrap();

    assert_eq!((removed, listed.len(), got.is_err()), (true, 0, true));
}

#[test]
fn removing_what_is_not_registered_changes_and_announces_nothing() {
    let handle = FastMCP::new("s").tool(tool("t")).handle();
    let mut changes = handle.subscribe();

    let removed = (
        handle.remove_tool("other"),
        handle.remove_resource("a://b"),
        handle.remove_prompt("p"),
    );

    assert_eq!(
        (removed, heard(&mut changes)),
        ((false, false, false), vec![])
    );
}

#[rstest::rstest]
#[case::tool(|h: &ServerHandle| h.remove_tool("x"), Changed::TOOLS)]
#[case::resource(|h: &ServerHandle| h.remove_resource("a://x"), Changed::RESOURCES)]
#[case::prompt(|h: &ServerHandle| h.remove_prompt("x"), Changed::PROMPTS)]
fn removing_a_component_announces_its_list(
    #[case] remove: fn(&ServerHandle) -> bool,
    #[case] expected: Changed,
) {
    let handle = FastMCP::new("s")
        .tool(tool("x"))
        .resource(resource("a://x"))
        .prompt(prompt("x"))
        .handle();
    let mut changes = handle.subscribe();

    remove(&handle);

    assert_eq!(heard(&mut changes), vec![expected]);
}

#[rstest::rstest]
#[case::tools(ServerHandle::notify_tools_changed, Changed::TOOLS)]
#[case::resources(ServerHandle::notify_resources_changed, Changed::RESOURCES)]
#[case::prompts(ServerHandle::notify_prompts_changed, Changed::PROMPTS)]
fn a_notify_method_announces_its_list(
    #[case] notify: fn(&ServerHandle),
    #[case] expected: Changed,
) {
    let handle = FastMCP::new("s").handle();
    let mut changes = handle.subscribe();

    notify(&handle);

    assert_eq!(heard(&mut changes), vec![expected]);
}

#[tokio::test]
async fn removing_a_resource_at_a_skill_file_uri_leaves_the_skill_served() {
    let skill = Skill::new("review", "Review a change.", "Read the diff.\n")
        .unwrap()
        .file("refs/one.md", "one")
        .unwrap();
    let mcp = FastMCP::new("s").skill(skill);
    let client = Client::connect(&mcp).await.unwrap();

    let removed = mcp.handle().remove_resource("skill://review/refs/one.md");
    let read = client.read_resource("skill://review/refs/one.md").await;
    client.close().await.unwrap();

    assert_eq!((removed, read.is_ok()), (false, true));
}

#[test]
fn concurrent_adds_and_removes_leave_each_name_in_the_state_its_last_call_set() {
    let handle = FastMCP::new("s").handle();
    let threads: Vec<_> = (0..8)
        .map(|n| {
            let handle = handle.clone();
            std::thread::spawn(move || {
                let name = format!("tool-{n}");
                for _ in 0..50 {
                    handle.add_tool(tool(&name)).unwrap();
                    assert!(handle.remove_tool(&name));
                }
                handle.add_tool(tool(&name)).unwrap();
            })
        })
        .collect();
    for thread in threads {
        thread.join().unwrap();
    }

    assert_eq!(handle.read().tools.iter().len(), 8);
}

#[test]
fn of_two_concurrent_removals_of_one_tool_one_wins_and_one_change_is_announced() {
    let handle = FastMCP::new("s").tool(tool("t")).handle();
    let mut changes = handle.subscribe();

    let racers: Vec<_> = (0..2)
        .map(|_| {
            let handle = handle.clone();
            std::thread::spawn(move || handle.remove_tool("t"))
        })
        .collect();
    let wins = racers
        .into_iter()
        .map(|racer| racer.join().unwrap())
        .filter(|won| *won)
        .count();

    assert_eq!((wins, heard(&mut changes)), (1, vec![Changed::TOOLS]));
}
