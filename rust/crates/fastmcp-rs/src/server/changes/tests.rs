use super::{CAPACITY, ChangeBus, Changed, Event, Through};
use crate::{Context, FastMCP, auth::Touched, tools::Tool};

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

#[tokio::test]
async fn a_change_relayed_in_a_loop_is_sent_once() {
    let bus = std::sync::Arc::new(ChangeBus::default());
    bus.relay(std::sync::Arc::downgrade(&bus), passed());
    let mut changes = bus.subscribe();

    bus.publish(Changed::TOOLS);

    assert_eq!(
        (changes.recv().await, changes.try_recv()),
        (Some(Changed::TOOLS), None)
    );
}

/// A relay that passes no touched components on.
fn passed() -> Through {
    std::sync::Arc::new(|_: &Touched| Touched::new([]))
}

#[tokio::test]
async fn a_change_that_arrives_again_after_another_is_sent_once() {
    let bus = ChangeBus::default();
    let mut changes = bus.subscribe();
    let (first, second) = (
        Event::new(Changed::TOOLS, None),
        Event::new(Changed::PROMPTS, None),
    );

    bus.send(&first);
    bus.send(&second);
    bus.send(&first);

    assert_eq!(
        (
            changes.recv().await,
            changes.recv().await,
            changes.try_recv()
        ),
        (Some(Changed::TOOLS), Some(Changed::PROMPTS), None)
    );
}
