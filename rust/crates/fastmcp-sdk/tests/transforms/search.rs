//! Search and calls through the same server and middleware a client reaches.

use fastmcp::{
    FastMCP,
    apps::AppVisibility,
    auth::{AuthMiddleware, require_scopes, restrict_tag},
    client::Client,
    transforms::{Bm25Search, RegexSearch, SearchOptions},
};
use rstest::rstest;
use serde_json::{Value, json};

use super::{connect, echo, text, tool_names};

fn catalog() -> FastMCP {
    FastMCP::new("library")
        .tool(echo("open_file"))
        .tool(echo("secret").auth(require_scopes(["admin"])))
        .tool(echo("restricted").tags(["admin"]))
        .tool(echo("app").visibility([AppVisibility::App]))
        .middleware(AuthMiddleware::new(restrict_tag("admin", ["admin"])))
        .add_transform(RegexSearch::default())
}

async fn search(client: &Client, tool: &str, arguments: Value) -> Vec<String> {
    let result = client.call_tool_raw(tool, arguments).await.unwrap();
    let found: Value = serde_json::from_str(&text(&result)).unwrap();
    assert_eq!(result.structured_content, Some(json!({"result": found})));
    assert_eq!(result.meta.unwrap()["fastmcp"]["wrap_result"], true);
    found
        .as_array()
        .unwrap()
        .iter()
        .map(|item| item["name"].as_str().unwrap().to_owned())
        .collect()
}

#[tokio::test]
async fn search_only_finds_tools_the_caller_and_model_can_see() {
    let client = connect(&catalog()).await;
    let listed = tool_names(&client).await;
    let found = search(&client, "search_tools", json!({"pattern": "."})).await;
    client.close().await.unwrap();

    assert_eq!(listed, ["call_tool", "search_tools"]);
    assert_eq!(found, ["open_file"]);
}

#[rstest]
#[case::direct("open_file", json!({}))]
#[case::proxy("call_tool", json!({"name": "open_file", "arguments": null}))]
#[tokio::test]
async fn a_tool_omitted_from_the_list_is_still_callable(#[case] name: &str, #[case] args: Value) {
    let client = connect(&catalog()).await;
    let result = client.call_tool_raw(name, args).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(text(&result), "open_file");
}

#[rstest]
#[case::own_check("secret")]
#[case::middleware("restricted")]
#[case::app_only("app")]
#[case::unknown("missing")]
#[tokio::test]
async fn the_proxy_refuses_every_invisible_tool_as_unknown(#[case] name: &str) {
    let client = connect(&catalog()).await;
    let result = client
        .call_tool_raw("call_tool", json!({"name": name}))
        .await
        .unwrap();
    client.close().await.unwrap();

    assert_eq!(
        text(&result),
        format!("Error calling tool 'call_tool': Unknown tool: '{name}'")
    );
}

#[rstest]
#[case("call_tool")]
#[case("search_tools")]
#[tokio::test]
async fn the_proxy_refuses_synthetic_tools(#[case] name: &str) {
    let client = connect(&catalog()).await;
    let result = client
        .call_tool_raw("call_tool", json!({"name": name}))
        .await
        .unwrap();
    client.close().await.unwrap();

    assert_eq!(
        text(&result),
        format!(
            "Error calling tool 'call_tool': '{name}' is a synthetic search tool and cannot be called via the call_tool proxy"
        )
    );
}

#[tokio::test]
async fn pinned_tools_do_not_count_towards_the_result_limit() {
    let options = SearchOptions::new()
        .always_visible(["help"])
        .max_results(1)
        .search_tool_name("find")
        .call_tool_name("run");
    let server = FastMCP::new("library")
        .tool(echo("help"))
        .tool(echo("open"))
        .tool(echo("save"))
        .add_transform(RegexSearch::new(options));
    let client = connect(&server).await;
    let listed = tool_names(&client).await;
    let found = search(&client, "find", json!({"pattern":"."})).await;
    client.close().await.unwrap();

    assert_eq!(listed, ["find", "help", "run"]);
    assert_eq!(found, ["open"]);
}

#[tokio::test]
async fn bm25_normalizes_queries_before_ranking() {
    let server = FastMCP::new("library")
        .tool(echo("open_file"))
        .tool(echo("help"))
        .add_transform(Bm25Search::default());
    let client = connect(&server).await;
    let found = search(&client, "search_tools", json!({"query": "ﬁLE"})).await;
    client.close().await.unwrap();

    assert_eq!(found, ["open_file"]);
}

#[tokio::test]
async fn a_mounted_search_only_sees_its_own_tools() {
    let server = FastMCP::new("parent")
        .tool(echo("outside"))
        .mount(&catalog(), Some("lib"));
    let client = connect(&server).await;
    let found = search(&client, "lib_search_tools", json!({"pattern":"."})).await;
    client.close().await.unwrap();

    assert_eq!(found, ["open_file"]);
}

#[tokio::test]
async fn an_empty_search_has_no_text_blocks() {
    let client = connect(&catalog()).await;
    let result = client
        .call_tool_raw("search_tools", json!({"pattern":"missing"}))
        .await
        .unwrap();
    client.close().await.unwrap();

    assert_eq!(result.content, Vec::new());
    assert_eq!(result.structured_content, Some(json!({"result": []})));
}

#[tokio::test]
async fn search_matches_parameter_descriptions() {
    #[derive(serde::Deserialize, schemars::JsonSchema)]
    struct Arguments {
        /// The product identifier.
        id: String,
    }

    let tool =
        fastmcp::tools::Tool::new("find", |_: fastmcp::Context, args: Arguments| async move {
            args.id
        });
    let server = FastMCP::new("products")
        .tool(tool)
        .add_transform(RegexSearch::default());
    let client = connect(&server).await;
    let found = search(&client, "search_tools", json!({"pattern": "identifier"})).await;
    client.close().await.unwrap();

    assert_eq!(found, ["find"]);
}

#[tokio::test]
async fn search_requires_a_string_pattern() {
    let client = connect(&catalog()).await;
    let result = client
        .call_tool_raw("search_tools", json!({"pattern": 1}))
        .await
        .unwrap();
    client.close().await.unwrap();

    assert_eq!(
        text(&result),
        "invalid arguments: \"pattern\" must be a string"
    );
}

#[rstest]
#[case(false, "Error calling tool 'boom': unavailable")]
#[case(true, "Error calling tool 'boom'")]
#[tokio::test]
async fn a_failed_call_through_the_proxy_names_the_tool(
    #[case] masked: bool,
    #[case] expected: &str,
) {
    let tool = fastmcp::tools::Tool::new(
        "boom",
        |_: fastmcp::Context, _: fastmcp::protocol::JsonObject| async {
            Err::<String, _>(fastmcp::tools::ToolError::from(std::io::Error::other(
                "unavailable",
            )))
        },
    );
    let server = FastMCP::new("s")
        .mask_error_details(masked)
        .tool(tool)
        .add_transform(RegexSearch::default());
    let client = connect(&server).await;
    let result = client
        .call_tool_raw("call_tool", json!({"name":"boom"}))
        .await
        .unwrap();
    client.close().await.unwrap();

    assert_eq!(text(&result), expected);
}

#[test]
fn both_search_transforms_report_their_options() {
    let options = SearchOptions::new().search_tool_name("discover");
    let regex = RegexSearch::new(options.clone());
    let ranked = Bm25Search::new(options);
    assert!(format!("{regex:?}").contains("discover"));
    assert!(format!("{ranked:?}").contains("discover"));
}

#[tokio::test]
async fn app_only_tools_are_callable_but_disabled_tools_stay_out_of_search() {
    let server = catalog().disable(fastmcp::visibility::Match::default().names(["open_file"]));
    let client = connect(&server).await;
    let found = client
        .call_tool_raw("search_tools", json!({"pattern":"."}))
        .await
        .unwrap();
    let app = client.call_tool_raw("app", json!({})).await.unwrap();
    let disabled = client
        .call_tool_raw("call_tool", json!({"name":"open_file"}))
        .await
        .unwrap();
    client.close().await.unwrap();

    assert_eq!(found.structured_content, Some(json!({"result": []})));
    assert_eq!(text(&app), "app");
    assert_eq!(
        text(&disabled),
        "Error calling tool 'call_tool': Unknown tool: 'open_file'"
    );
}
