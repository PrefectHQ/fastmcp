use rstest::rstest;
use serde_json::json;

use crate::{
    Context, FastMCP,
    client::Client,
    protocol::{JsonObject, PaginatedRequestParams},
    resources::{Params, Resource},
    skills::Skill,
    tools::Tool,
};

fn tool(name: &str) -> Tool {
    Tool::new(name, |_: Context, _: JsonObject| async {})
}

async fn note(_: Context, _: Params) -> &'static str {
    "note"
}

fn after(cursor: Option<String>) -> PaginatedRequestParams {
    PaginatedRequestParams::default().with_cursor(cursor)
}

#[tokio::test]
async fn a_tool_replaced_while_a_client_pages_keeps_its_place() {
    let mcp =
        FastMCP::new("s")
            .list_page_size(2)
            .tools([tool("a"), tool("b"), tool("c"), tool("d")]);
    let client = Client::connect(&mcp).await.unwrap();
    let service = client.connection().service();

    let first = service.list_tools(None).await.unwrap();
    mcp.handle().add_tool(tool("a")).unwrap();
    let second = service
        .list_tools(Some(after(first.next_cursor.clone())))
        .await
        .unwrap();
    client.close().await.unwrap();

    let names: Vec<String> = (first.tools.iter().chain(&second.tools))
        .map(|tool| tool.name.to_string())
        .collect();
    assert_eq!(
        (names, second.next_cursor),
        (vec!["a".into(), "b".into(), "c".into(), "d".into()], None)
    );
}

#[tokio::test]
async fn a_resource_added_while_a_client_pages_repeats_nothing() {
    let review = Skill::new("review", "Review a change.", "Read the diff.\n").unwrap();
    let mcp = FastMCP::new("s")
        .list_page_size(1)
        .resource(Resource::new("n://1", note).unwrap())
        .skill(review);
    let client = Client::connect(&mcp).await.unwrap();
    let service = client.connection().service();

    let first = service.list_resources(None).await.unwrap();
    let second = service
        .list_resources(Some(after(first.next_cursor.clone())))
        .await
        .unwrap();
    mcp.handle()
        .add_resource(Resource::new("n://2", note).unwrap())
        .unwrap();
    let third = service
        .list_resources(Some(after(second.next_cursor.clone())))
        .await
        .unwrap();
    client.close().await.unwrap();

    let uris: Vec<&str> = [&first, &second, &third]
        .into_iter()
        .flat_map(|page| page.resources.iter().map(|r| r.uri.as_str()))
        .collect();
    assert_eq!(
        (uris, third.next_cursor.as_deref()),
        (
            vec![
                "n://1",
                "skill://review/SKILL.md",
                "skill://review/_manifest"
            ],
            None
        )
    );
}

use super::{encode, paginate};

#[rstest]
#[case::no_page_size(None, None, vec!["a", "b", "c", "d", "e"], None)]
#[case::first_page(None, Some(2), vec!["a", "b"], Some("b"))]
#[case::middle_page(Some("b"), Some(2), vec!["c", "d"], Some("d"))]
#[case::last_page(Some("d"), Some(2), vec!["e"], None)]
#[case::exact_end(Some("c"), Some(2), vec!["d", "e"], None)]
#[case::a_key_no_longer_listed(Some("bb"), Some(2), vec!["c", "d"], Some("d"))]
#[case::past_the_end(Some("z"), Some(2), vec![], None)]
#[case::past_the_end_unpaged(Some("z"), None, vec![], None)]
fn pages_follow_the_cursor_in_key_order(
    #[case] after: Option<&str>,
    #[case] page_size: Option<usize>,
    #[case] page: Vec<&str>,
    #[case] next: Option<&str>,
) {
    let cursor = after.map(encode);
    let page_size = page_size.and_then(std::num::NonZeroUsize::new);

    let result = paginate(
        vec!["e", "c", "a", "d", "b"],
        |k| k,
        cursor.as_deref(),
        page_size,
    );

    assert_eq!(result.ok(), Some((page, next.map(encode))));
}

#[test]
fn an_empty_key_makes_a_cursor_that_is_not_empty() {
    let size = std::num::NonZeroUsize::new(1);

    let (first, cursor) = paginate(vec!["", "a"], |k| k, None, size).unwrap();
    let (second, _) = paginate(vec!["", "a"], |k| k, cursor.as_deref(), size).unwrap();

    assert_eq!(
        (first, cursor.is_some_and(|c| !c.is_empty()), second),
        (vec![""], true, vec!["a"])
    );
}

#[rstest]
#[case::not_base64("%%%")]
#[case::not_json("YWJj")]
#[case::not_a_string("MQ==")]
fn a_malformed_cursor_is_invalid_params(#[case] cursor: &str) {
    let error = paginate(vec!["a"], |k| k, Some(cursor), None)
        .err()
        .map(|e| e.code());

    assert_eq!(error, Some(-32602));
}

#[tokio::test]
async fn a_client_reads_every_tool_by_following_the_cursors() {
    let mcp = FastMCP::new("s")
        .list_page_size(2)
        .tools([tool("c"), tool("a"), tool("b")]);
    let client = Client::connect(&mcp).await.unwrap();

    let listed = client.list_tools().await.unwrap();
    let called = client.call_tool("c", json!({})).await;
    client.close().await.unwrap();

    let names: Vec<&str> = listed.iter().map(|tool| &*tool.name).collect();
    assert_eq!((names, called.is_ok()), (vec!["a", "b", "c"], true));
}
