use super::{CAPACITY, ChangeBus, Changed, Event};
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

#[tokio::test]
async fn a_change_relayed_in_a_loop_is_sent_once() {
    let bus = std::sync::Arc::new(ChangeBus::default());
    bus.relay(std::sync::Arc::downgrade(&bus));
    let mut changes = bus.subscribe();

    bus.publish(Changed::TOOLS);

    assert_eq!(
        (changes.recv().await, changes.try_recv()),
        (Some(Changed::TOOLS), None)
    );
}

#[test]
fn a_busy_parent_announces_a_diamond_change_only_once() {
    use std::sync::Arc;

    let leaf = ChangeBus::default();
    let left = Arc::new(ChangeBus::default());
    let right = Arc::new(ChangeBus::default());
    let root = Arc::new(ChangeBus::default());
    leaf.relay(Arc::downgrade(&left));
    leaf.relay(Arc::downgrade(&right));
    left.relay(Arc::downgrade(&root));
    right.relay(Arc::downgrade(&root));
    let change = Event::new(Changed::TOOLS, None);

    leaf.visit_parents(&mut |parent| {
        parent.broadcast(&change);
        for _ in 0..CAPACITY {
            root.publish(Changed::PROMPTS);
        }
    });

    // Three parent visits, each interleaved with an entire buffer of
    // unrelated changes, plus one tool change on the root itself.
    assert_eq!(root.revision().1, 3 * CAPACITY as u64 + 1);
}
