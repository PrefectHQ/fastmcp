use super::{CAPACITY, ChangeBus, Changed};
use crate::{Context, FastMCP, tools::Tool};

#[tokio::test]
async fn a_receiver_gets_each_change_in_order() {
    let bus = ChangeBus::default();
    let mut changes = bus.subscribe();

    bus.publish(Changed::TOOLS);
    bus.publish(Changed::NONE);
    bus.publish(Changed::PROMPTS);

    assert_eq!(
        (changes.recv().await, changes.recv().await),
        (Some(Changed::TOOLS), Some(Changed::PROMPTS))
    );
}

#[tokio::test]
async fn a_receiver_that_falls_behind_hears_that_everything_changed() {
    let bus = ChangeBus::default();
    let mut changes = bus.subscribe();

    for _ in 0..=CAPACITY {
        bus.publish(Changed::TOOLS);
    }

    assert_eq!(changes.recv().await, Some(Changed::ALL));
}

#[tokio::test]
async fn a_receiver_ends_when_the_server_is_gone() {
    let mut changes = FastMCP::new("s").handle().subscribe();

    assert_eq!(changes.recv().await, None);
}

#[tokio::test]
async fn adding_a_tool_through_the_handle_is_a_tools_change() {
    let mcp = FastMCP::new("s");
    let mut changes = mcp.handle().subscribe();
    let tool = Tool::new("t", |_: Context, _: crate::protocol::JsonObject| async {});

    mcp.handle().add_tool(tool).unwrap();

    assert_eq!(changes.recv().await, Some(Changed::TOOLS));
}
