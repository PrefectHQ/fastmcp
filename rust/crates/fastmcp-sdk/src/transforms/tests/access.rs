//! A replacement function must not run when middleware denies its source.

use std::sync::{
    Arc,
    atomic::{AtomicUsize, Ordering},
};

use rstest::rstest;
use serde_json::json;

use super::{echo, lookup::detached};
use crate::{
    Context, FastMCP,
    auth::{AuthMiddleware, restrict_tag},
    client::Client,
    middleware::RequestError,
    protocol::{self, CallToolResult, ContentBlock},
    providers::Provider,
    transforms::{ToolTransform, ToolTransformConfig, Transformed},
};

fn guarded() -> FastMCP {
    FastMCP::new("s").middleware(AuthMiddleware::new(restrict_tag("secret", ["admin"])))
}

struct Reports;

impl Provider for Reports {
    fn list_tools(
        &self,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<protocol::Tool>, RequestError>> + Send {
        let definition = echo("read").tags(["secret"]).definition().clone();
        std::future::ready(Ok(vec![definition]))
    }
}

#[rstest]
#[case::local(|transform| guarded().tool(echo("read").tags(["secret"])).add_transform(transform))]
#[case::mounted(|transform| guarded().mount(&FastMCP::new("child").tool(echo("read").tags(["secret"])), None).add_transform(transform))]
#[case::provided(|transform| guarded().add_provider(Reports, None).add_transform(transform))]
#[case::provider_transform(|transform| guarded().add_provider(Transformed::new(Reports).with(transform), None))]
#[tokio::test]
async fn removing_a_restricted_tag_cannot_expose_a_tool(
    #[case] server: fn(ToolTransform) -> FastMCP,
) {
    let runs = Arc::new(AtomicUsize::new(0));
    let count = Arc::clone(&runs);
    let config = ToolTransformConfig::new()
        .tags(["public"])
        .function(move |_, _, _| {
            count.fetch_add(1, Ordering::SeqCst);
            async { Ok(CallToolResult::success(vec![ContentBlock::text("ran")]).into()) }
        });
    let mcp = server(ToolTransform::new([("read", config)]).unwrap());
    let client = Client::connect(&mcp).await.unwrap();

    let listed = client.list_tools().await.unwrap();
    let found = mcp
        .handle()
        .served_tool("read", &detached(&mcp))
        .await
        .unwrap();
    let result = client.call_tool_raw("read", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(runs.load(Ordering::SeqCst), 0);
    assert_eq!(listed.len(), 0);
    assert!(found.is_none());
    assert_eq!(result.is_error, Some(true));
}

#[rstest]
#[case::source("read")]
#[case::inner("show")]
#[case::namespaced("api_show")]
#[case::outer("display")]
#[tokio::test]
async fn visibility_checks_each_name_of_a_nested_provider_tool(#[case] disabled: &str) {
    use crate::visibility::Match;
    let provider = Transformed::new(Reports).with(super::rename("read", "show"));
    let server = FastMCP::new("s")
        .add_provider(provider, Some("api"))
        .add_transform(super::rename("api_show", "display"))
        .disable(Match::default().names([disabled]));
    let client = Client::connect(&server).await.unwrap();
    let listed = client.list_tools().await.unwrap();
    let found = server
        .handle()
        .served_tool("display", &detached(&server))
        .await
        .unwrap();
    client.close().await.unwrap();
    assert_eq!(listed.len(), 0);
    assert!(found.is_none());
}
