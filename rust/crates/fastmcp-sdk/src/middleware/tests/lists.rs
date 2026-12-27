//! List hooks see the whole list, and what they return is paged.

use std::sync::Arc;

use serde_json::json;

use super::{HidesAll, Seen};
use crate::{
    Context, FastMCP,
    client::Client,
    middleware::{Middleware, Next, RequestError},
    protocol::{JsonObject, Tool},
    tools,
};

fn named(name: &str) -> tools::Tool {
    tools::Tool::new(name, |_: Context, _: JsonObject| async {})
}

/// Hides the tool named `a`, and records how many tools it saw.
struct HidesA(Seen);

impl Middleware for HidesA {
    async fn on_list_tools(
        &self,
        ctx: Context,
        next: Next<(), Vec<Tool>>,
    ) -> Result<Vec<Tool>, RequestError> {
        let mut tools = next.run((), ctx).await?;
        self.0.push(tools.len().to_string());
        tools.retain(|tool| tool.name != "a");
        Ok(tools)
    }
}

#[tokio::test]
async fn a_list_hook_sees_every_item_and_the_server_pages_what_it_returns() {
    let seen = Seen::default();
    let mcp = FastMCP::new("s")
        .list_page_size(1)
        .tools(vec![named("a"), named("b"), named("c")])
        .middleware(HidesA(seen.clone()));
    let client = Client::connect(&mcp).await.unwrap();

    let tools = client.list_tools().await.unwrap();
    client.close().await.unwrap();

    let names: Vec<_> = tools.iter().map(|tool| tool.name.to_string()).collect();
    assert_eq!(
        (names, seen.take()),
        (
            vec!["b".to_owned(), "c".to_owned()],
            vec!["3".to_owned(); 2]
        )
    );
}

#[tokio::test]
async fn an_emptied_list_is_an_empty_array() {
    let mcp = FastMCP::new("s").tool(named("a")).middleware(HidesAll);
    let client = Client::connect(&mcp).await.unwrap();

    let page = client
        .connection()
        .service()
        .list_tools(None)
        .await
        .unwrap();
    client.close().await.unwrap();

    assert_eq!(serde_json::to_value(page).unwrap()["tools"], json!([]));
}

/// Adds a tool to the list.
struct Adds;

impl Middleware for Adds {
    async fn on_list_tools(
        &self,
        ctx: Context,
        next: Next<(), Vec<Tool>>,
    ) -> Result<Vec<Tool>, RequestError> {
        let mut tools = next.run((), ctx).await?;
        tools.push(Tool::new("added", "", Arc::new(JsonObject::new())));
        Ok(tools)
    }
}

#[tokio::test]
async fn a_list_hook_can_add_items() {
    let client = Client::connect(&FastMCP::new("s").tool(named("a")).middleware(Adds))
        .await
        .unwrap();

    let tools = client.list_tools().await.unwrap();
    client.close().await.unwrap();

    let names: Vec<_> = tools.iter().map(|tool| tool.name.to_string()).collect();
    assert_eq!(names, ["a", "added"]);
}
