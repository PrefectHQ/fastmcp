//! Finding which provider serves a call when a provider's lookup fails.

use fastmcp::{Context, FastMCP, middleware::RequestError, protocol, providers::Provider};
use serde_json::json;

use super::{Memory, connect, text};

/// A provider whose lookups fail with an unexpected error that carries a
/// secret, as a database provider's might.
struct Leaky;

impl Provider for Leaky {
    async fn get_tool(&self, _: &str, _: &Context) -> Result<Option<protocol::Tool>, RequestError> {
        Err(std::io::Error::other("db password=hunter2").into())
    }
}

fn down() -> Memory {
    Memory {
        fail_list: true,
        ..Memory::default()
    }
}

#[tokio::test]
async fn a_provider_whose_lookup_fails_does_not_block_a_later_one() {
    let parent = FastMCP::new("parent")
        .add_provider(down(), None)
        .add_provider(Memory::default(), None);
    let client = connect(&parent).await;

    let called = client.call_tool_raw("stored", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(text(&called), "stored stored");
}

#[tokio::test]
async fn a_mounted_servers_provider_whose_lookup_fails_does_not_block_a_later_one() {
    let child = FastMCP::new("child")
        .add_provider(down(), None)
        .add_provider(Memory::default(), None);
    let parent = FastMCP::new("parent").mount(&child, Some("c"));
    let client = connect(&parent).await;

    let called = client.call_tool_raw("c_stored", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(text(&called), "stored stored");
}

#[rstest::rstest]
#[case::child_masks(true)]
#[case::child_shows(false)]
#[tokio::test]
async fn a_name_only_failing_lookups_could_serve_is_unknown(#[case] child_masks: bool) {
    let child = FastMCP::new("child")
        .mask_error_details(child_masks)
        .add_provider(Leaky, None);
    let parent = FastMCP::new("parent").mount(&child, Some("c"));
    let client = connect(&parent).await;

    let called = client.call_tool_raw("c_anything", json!({})).await;
    client.close().await.unwrap();

    assert_eq!(
        called.unwrap_err().to_string(),
        "unknown tool: c_anything (-32602)"
    );
}

/// A provider that lists a prompt and a resource but serves neither.
struct ListsOnly;

impl Provider for ListsOnly {
    async fn list_prompts(&self, _: &Context) -> Result<Vec<protocol::Prompt>, RequestError> {
        Ok(vec![protocol::Prompt::new("p", None::<String>, None)])
    }

    async fn list_resources(&self, _: &Context) -> Result<Vec<protocol::Resource>, RequestError> {
        Ok(vec![protocol::Resource::new("mem://listed", "listed")])
    }
}

#[tokio::test]
async fn what_the_provider_that_lists_it_cannot_serve_is_unknown() {
    let parent = FastMCP::new("parent").add_provider(ListsOnly, None);
    let client = connect(&parent).await;

    let got = client.get_prompt("p", json!({})).await.unwrap_err();
    let read = client.read_resource("mem://listed").await.unwrap_err();
    client.close().await.unwrap();

    assert_eq!(
        (got.to_string(), read.to_string()),
        (
            "unknown prompt: p (-32602)".to_owned(),
            "unknown resource: mem://listed (-32602)".to_owned()
        )
    );
}
