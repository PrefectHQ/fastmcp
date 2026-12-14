//! `ToolTransform`: renamed and reshaped tools and arguments.

use fastmcp::{
    Context, FastMCP,
    auth::restrict_tag,
    protocol::{CallToolResponse, CallToolResult, ContentBlock, JsonObject, ToolAnnotations},
    tools::{Tool, ToolError},
    transforms::{ArgTransform, ToolTransform, ToolTransformConfig, ToolTransformError},
};
use rstest::rstest;
use serde_json::{Value, json};

use super::{connect, text, tool_names};

#[derive(serde::Deserialize, schemars::JsonSchema)]
struct Search {
    /// The words to look for.
    q: String,
    #[serde(default = "ten")]
    limit: i64,
    debug: bool,
}

fn ten() -> i64 {
    10
}

fn search() -> Tool {
    Tool::new("search", |_: Context, args: Search| async move {
        format!("q={} limit={} debug={}", args.q, args.limit, args.debug)
    })
    .description("Search.")
}

fn server(configs: Vec<(&str, ToolTransformConfig)>) -> FastMCP {
    FastMCP::new("s")
        .tool(search())
        .add_transform(ToolTransform::new(configs).unwrap())
}

fn find_products() -> ToolTransformConfig {
    ToolTransformConfig::new()
        .name("find_products")
        .description("Find products by name.")
        .argument("q", ArgTransform::new().name("query"))
        .argument("debug", ArgTransform::new().hide().default(json!(true)))
}

async fn listed(server: &FastMCP) -> Value {
    let client = connect(server).await;
    let tools = client.list_tools().await.unwrap();
    client.close().await.unwrap();
    serde_json::to_value(tools).unwrap()
}

async fn called(server: &FastMCP, name: &str, arguments: Value) -> String {
    let client = connect(server).await;
    let result = client.call_tool_raw(name, arguments).await;
    client.close().await.unwrap();
    match result {
        Ok(result) => text(&result),
        Err(error) => error.to_string(),
    }
}

#[tokio::test]
async fn a_changed_tool_is_listed_with_its_new_name_and_schema() {
    let tools = listed(&server(vec![("search", find_products())])).await;
    let tool = &tools[0];

    assert_eq!(
        (&tool["name"], &tool["description"], &tool["inputSchema"]),
        (
            &json!("find_products"),
            &json!("Find products by name."),
            &json!({
                "type": "object",
                "properties": {
                    "limit": {"type": "integer", "format": "int64", "default": 10},
                    "query": {"type": "string", "description": "The words to look for."},
                },
                "required": ["query"],
                "additionalProperties": false,
            })
        )
    );
}

#[rstest]
#[case::renamed("find_products", json!({"query": "lamp"}), "q=lamp limit=10 debug=true")]
#[case::default_given("find_products", json!({"query": "lamp", "limit": 3}), "q=lamp limit=3 debug=true")]
#[case::old_name("search", json!({"q": "lamp"}), "unknown tool: search (-32602)")]
#[case::unexpected(
    "find_products",
    json!({"query": "lamp", "q": "x", "debug": false}),
    "Got unexpected keyword argument(s): debug, q"
)]
#[case::missing("find_products", json!({}), "Missing required argument(s): query")]
#[case::wrong_type(
    "find_products",
    json!({"query": 3}),
    "invalid arguments: \"query\" must be a string, not 3"
)]
#[tokio::test]
async fn a_call_reaches_the_tool_by_its_new_names(
    #[case] name: &str,
    #[case] arguments: Value,
    #[case] expected: &str,
) {
    let server = server(vec![("search", find_products())]);

    assert_eq!(called(&server, name, arguments).await, expected);
}

#[rstest]
#[case::hidden_required(
    ToolTransformConfig::new().argument("q", ArgTransform::new().hide()),
)]
#[case::unknown_argument(ToolTransformConfig::new().argument("nope", ArgTransform::new()))]
#[case::duplicate_argument(
    ToolTransformConfig::new().argument("q", ArgTransform::new().name("limit")),
)]
#[case::defs_collision(
    ToolTransformConfig::new()
        .argument("q", ArgTransform::new().schema(object(json!({"$defs": {"A": {"type": "string"}}}))))
        .argument("limit", ArgTransform::new().schema(object(json!({"$defs": {"A": {"type": "integer"}}})))),
)]
#[tokio::test]
async fn a_config_that_cannot_apply_hides_the_tool(#[case] config: ToolTransformConfig) {
    let server = server(vec![("search", config)]);

    let tools = listed(&server).await;
    let call = called(&server, "search", json!({"q": "x", "debug": true})).await;

    assert_eq!(
        (tools, call.as_str()),
        (json!([]), "unknown tool: search (-32602)")
    );
}

#[tokio::test]
async fn a_hidden_tools_new_name_reaches_the_tool_that_has_it() {
    let failing = ToolTransformConfig::new()
        .name("other")
        .argument("q", ArgTransform::new().hide());
    let server = server(vec![("search", failing)]).tool(echo("other"));

    let names = {
        let client = connect(&server).await;
        let names = tool_names(&client).await;
        client.close().await.unwrap();
        names
    };

    assert_eq!(
        (names, called(&server, "other", json!({})).await),
        (vec!["other".to_owned()], "other".to_owned())
    );
}

fn echo(name: &str) -> Tool {
    let reply = name.to_owned();
    Tool::new(name, move |_: Context, _: JsonObject| {
        let reply = reply.clone();
        async move { reply }
    })
}

fn object(value: Value) -> JsonObject {
    serde_json::from_value(value).unwrap()
}

#[rstest]
#[case::required(
    ArgTransform::new().required(),
    json!({"type": "integer", "format": "int64"}),
    json!(["limit", "q"])
)]
#[case::schema_keeps_the_description(
    ArgTransform::new().description("How many.").schema(object(json!({"type": "number", "description": "x"}))),
    json!({"type": "number", "description": "How many.", "default": 10}),
    json!(["q"])
)]
#[case::examples(
    ArgTransform::new().examples(json!([5])),
    json!({"type": "integer", "format": "int64", "default": 10, "examples": [5]}),
    json!(["q"])
)]
#[tokio::test]
async fn an_argument_transform_changes_the_schema(
    #[case] limit: ArgTransform,
    #[case] property: Value,
    #[case] required: Value,
) {
    let config = ToolTransformConfig::new()
        .argument("limit", limit)
        .argument("debug", ArgTransform::new().hide().default(json!(false)));
    let tools = listed(&server(vec![("search", config)])).await;
    let schema = &tools[0]["inputSchema"];

    assert_eq!(
        (&schema["properties"]["limit"], &schema["required"]),
        (&property, &required)
    );
}

#[tokio::test]
async fn a_hidden_argument_calls_its_factory_on_each_call() {
    let counter = std::sync::Arc::new(std::sync::atomic::AtomicBool::new(false));
    let flip = std::sync::Arc::clone(&counter);
    let config = ToolTransformConfig::new().argument(
        "debug",
        ArgTransform::new().hide().default_factory(move || {
            json!(!flip.fetch_xor(true, std::sync::atomic::Ordering::SeqCst))
        }),
    );
    let server = server(vec![("search", config)]);

    let first = called(&server, "search", json!({"q": "a"})).await;
    let second = called(&server, "search", json!({"q": "a"})).await;

    assert_eq!(
        [first, second],
        ["q=a limit=10 debug=true", "q=a limit=10 debug=false"]
    );
}

#[rstest]
#[case::forwarded(json!({"query": "LAMP"}), "q=lamp limit=10 debug=true")]
#[case::raw(json!({"query": "raw"}), "q=raw limit=1 debug=false")]
#[case::refused(json!({"query": "bad"}), "Got unexpected keyword argument(s): nope")]
#[tokio::test]
async fn a_function_answers_in_place_of_the_tool(#[case] arguments: Value, #[case] expected: &str) {
    let config = find_products().function(
        |_: Context, mut arguments: JsonObject, forward| async move {
            match arguments["query"].as_str() {
                Some("raw") => {
                    let raw = json!({"q": "raw", "limit": 1, "debug": false});
                    forward.call_raw(object(raw)).await
                }
                Some("bad") => forward.call(object(json!({"nope": 1}))).await,
                _ => {
                    let query = arguments["query"].as_str().unwrap().to_lowercase();
                    arguments.insert("query".to_owned(), json!(query));
                    forward.call(arguments).await
                }
            }
        },
    );
    let server = server(vec![("search", config)]);

    assert_eq!(called(&server, "find_products", arguments).await, expected);
}

#[tokio::test]
async fn a_function_can_answer_without_the_tool() {
    let config =
        ToolTransformConfig::new().function(|_: Context, _: JsonObject, forward| async move {
            let shown = format!("{forward:?}");
            let result = CallToolResult::success(vec![ContentBlock::text(shown)]);
            Ok(CallToolResponse::from(result))
        });
    let server = server(vec![("search", config)]);

    assert_eq!(
        called(&server, "search", json!({"q": "x", "debug": true})).await,
        "Forward { tool: \"search\", .. }"
    );
}

#[tokio::test]
async fn the_definitions_details_change() {
    let annotations = ToolAnnotations::new().read_only(true);
    let config = ToolTransformConfig::new()
        .title("Search things")
        .annotations(annotations)
        .output_schema(object(json!({"type": "object"})))
        .meta(object(json!({"team": "data"})))
        .tags(["catalog"]);
    let tools = listed(&server(vec![("search", config)])).await;

    assert_eq!(
        (
            &tools[0]["title"],
            &tools[0]["annotations"],
            &tools[0]["outputSchema"],
            &tools[0]["_meta"]
        ),
        (
            &json!("Search things"),
            &json!({"readOnlyHint": true}),
            &json!({"type": "object"}),
            &json!({"team": "data", "fastmcp": {"tags": ["catalog"]}})
        )
    );
}

#[rstest]
#[case::untagged(None, vec!["search"], "q=x limit=10 debug=true")]
#[case::tagged(Some("admin"), vec![], "unknown tool: search (-32602)")]
#[tokio::test]
async fn a_tag_the_transform_adds_reaches_the_tools_auth_checks(
    #[case] tag: Option<&str>,
    #[case] names: Vec<&str>,
    #[case] call: &str,
) {
    let guarded = search().auth(restrict_tag("admin", ["admin"]));
    let config = ToolTransformConfig::new().tags(tag);
    let server = FastMCP::new("s")
        .tool(guarded)
        .add_transform(ToolTransform::new([("search", config)]).unwrap());

    let listed = {
        let client = connect(&server).await;
        let listed = tool_names(&client).await;
        client.close().await.unwrap();
        listed
    };

    assert_eq!(
        (
            listed,
            called(&server, "search", json!({"q": "x", "debug": true})).await
        ),
        (
            names.into_iter().map(str::to_owned).collect(),
            call.to_owned()
        )
    );
}

#[tokio::test]
async fn a_masked_error_names_the_tool_the_client_called() {
    let failing = Tool::new("boom", |_: Context, _: JsonObject| async {
        Err::<String, _>(ToolError::from(std::io::Error::other("disk on fire")))
    });
    let config = ToolTransformConfig::new().name("kaboom");
    let server = FastMCP::new("s")
        .tool(failing)
        .mask_error_details(true)
        .add_transform(ToolTransform::new([("boom", config)]).unwrap());

    assert_eq!(
        called(&server, "kaboom", json!({})).await,
        "Error calling tool 'kaboom'"
    );
}

#[tokio::test]
async fn the_tool_keeps_its_name_before_the_transforms() {
    let server = server(vec![("search", find_products())]);
    let handle = server.handle();
    let ctx = {
        let snapshot = serde_json::from_value(json!({
            "requestId": 1, "method": "tools/call", "meta": {}, "httpHeaders": null, "accessToken": null,
        }))
        .unwrap();
        Context::detached(&handle, snapshot, (), fastmcp::CancellationToken::new()).unwrap()
    };

    let resolved = handle
        .served_tool("find_products", &ctx)
        .await
        .unwrap()
        .unwrap();

    assert_eq!(resolved.name_before_transforms(), Some("search"));
}

#[rstest]
#[case::duplicate(
    vec![
        ("a", ToolTransformConfig::new().name("c")),
        ("b", ToolTransformConfig::new().name("c")),
    ],
    "ToolTransform has duplicate target name 'c': both 'a' and 'b' map to it"
)]
#[case::argument(
    vec![("a", ToolTransformConfig::new().argument("x", ArgTransform::new().hide().required()))],
    "tool 'a', argument 'x': a hidden argument cannot be required, since clients cannot give it"
)]
fn a_transform_that_contradicts_itself_is_refused(
    #[case] configs: Vec<(&str, ToolTransformConfig)>,
    #[case] message: &str,
) {
    let error: ToolTransformError = ToolTransform::new(configs).unwrap_err();

    assert_eq!(error.to_string(), message);
}

#[tokio::test]
async fn a_hidden_optional_argument_uses_the_handlers_default() {
    let config = find_products()
        .argument("limit", ArgTransform::new().hide())
        .argument("q", ArgTransform::new().default(json!("lamp")));
    let server = server(vec![("search", config)]);

    assert_eq!(
        called(&server, "find_products", json!({})).await,
        "q=lamp limit=10 debug=true"
    );
}

#[tokio::test]
async fn a_config_for_an_absent_tool_does_not_shadow_an_existing_name() {
    let server = server(vec![("absent", ToolTransformConfig::new().name("search"))]);
    let args = json!({"q": "lamp", "debug": false});

    assert_eq!(
        called(&server, "search", args).await,
        "q=lamp limit=10 debug=false"
    );
}

#[tokio::test]
async fn an_unconfigured_mounted_tool_stays_callable() {
    let child = FastMCP::new("books").tool(echo("read"));
    let server = server(vec![("search", find_products())]).mount(&child, Some("lib"));

    assert_eq!(called(&server, "lib_read", json!({})).await, "read");
}

#[tokio::test]
async fn a_new_parameter_type_keeps_the_definitions_it_references() {
    let typed = object(json!({"$ref": "#/$defs/Limit", "$defs": {"Limit":{"type":"integer"}}}));
    let config = find_products().argument("limit", ArgTransform::new().schema(typed));
    let tools = listed(&server(vec![("search", config)])).await;
    assert_eq!(tools[0]["inputSchema"]["$defs"]["Limit"]["type"], "integer");
}

#[tokio::test]
async fn mounted_auth_checks_apply_to_the_definition_the_parent_serves() {
    let child = FastMCP::new("child").tool(echo("read").auth(restrict_tag("secret", ["admin"])));
    let config = ToolTransformConfig::new().tags(["secret"]);
    let parent = FastMCP::new("parent")
        .mount(&child, Some("ops"))
        .add_transform(ToolTransform::new([("ops_read", config)]).unwrap());
    let client = connect(&parent).await;
    let names = tool_names(&client).await;
    let denied = client.call_tool_raw("ops_read", json!({})).await;
    client.close().await.unwrap();

    assert_eq!(names, Vec::<String>::new());
    assert_eq!(
        denied.unwrap_err().to_string(),
        "unknown tool: ops_read (-32602)"
    );
}

#[tokio::test]
async fn a_renamed_tool_wins_over_an_unconfigured_tool_with_the_same_name() {
    let config = ToolTransformConfig::new().name("b");
    let server = FastMCP::new("s")
        .tool(echo("b").description("original"))
        .tool(echo("a").description("renamed"))
        .add_transform(ToolTransform::new([("a", config)]).unwrap());
    let tools = listed(&server).await;
    let answer = called(&server, "b", json!({})).await;

    assert_eq!(tools[0]["description"], "renamed");
    assert_eq!(answer, "a");
}

#[tokio::test]
async fn a_denied_rename_does_not_list_the_tool_it_shadows() {
    let config = ToolTransformConfig::new().name("b").tags(["secret"]);
    let server = FastMCP::new("s")
        .tool(echo("b"))
        .tool(echo("a").auth(restrict_tag("secret", ["admin"])))
        .add_transform(ToolTransform::new([("a", config)]).unwrap());

    assert_eq!(listed(&server).await, json!([]));
    assert_eq!(
        called(&server, "b", json!({})).await,
        "unknown tool: b (-32602)"
    );
}

#[tokio::test]
async fn a_tool_injected_by_middleware_stays_callable() {
    let server = FastMCP::new("s")
        .middleware(fastmcp::middleware::ToolInjectionMiddleware::new([echo(
            "magic",
        )]))
        .add_transform(ToolTransform::new(Vec::<(&str, ToolTransformConfig)>::new()).unwrap());
    let client = connect(&server).await;
    let names = tool_names(&client).await;
    let result = client.call_tool_raw("magic", json!({})).await;
    client.close().await.unwrap();

    assert_eq!(names, ["magic"]);
    assert_eq!(text(&result.unwrap()), "magic");
}

#[tokio::test]
async fn only_the_winning_mount_contributes_its_checks_to_an_alias() {
    let first = FastMCP::new("first").tool(echo("read"));
    let second = FastMCP::new("second").tool(echo("read").auth(restrict_tag("secret", ["admin"])));
    let server = FastMCP::new("parent")
        .mount_with_tool_names(&first, Some("ops"), [("read", "alias")])
        .mount_with_tool_names(&second, Some("ops"), [("read", "alias")])
        .add_transform(
            ToolTransform::new([("ops_alias", ToolTransformConfig::new().tags(["secret"]))])
                .unwrap(),
        );

    assert_eq!(listed(&server).await[0]["name"], "ops_alias");
    assert_eq!(called(&server, "ops_alias", json!({})).await, "read");
}

#[rstest]
#[case::non_object(ToolTransformConfig::new().output_schema(object(json!({"type":"string"}))), None)]
#[case::inherited(ToolTransformConfig::new(), Some(json!({"result":"read"})))]
#[case::object(ToolTransformConfig::new().output_schema(object(json!({"type":"object"}))), Some(json!({"result":"read"})))]
#[case::explicit_wrapper(ToolTransformConfig::new().output_schema(object(json!({"type":"string", "x-fastmcp-wrap-result":true}))), Some(json!({"result":"read"})))]
#[tokio::test]
async fn an_output_override_controls_structured_content(
    #[case] config: ToolTransformConfig,
    #[case] expected: Option<Value>,
) {
    let mcp = FastMCP::new("s")
        .tool(echo("read"))
        .add_transform(ToolTransform::new([("read", config)]).unwrap());
    let client = connect(&mcp).await;
    let result = client.call_tool_raw("read", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(text(&result), "read");
    assert_eq!(result.structured_content, expected);
    assert_eq!(result.meta.unwrap()["fastmcp"]["wrap_result"], true);
}

#[tokio::test]
async fn a_direct_call_checks_the_transformed_type_before_forwarding() {
    let config = ToolTransformConfig::new().argument(
        "q",
        ArgTransform::new().schema(object(json!({"type":"integer"}))),
    );
    let mcp = server(vec![("search", config)]);
    let answer = called(&mcp, "search", json!({"q":"lamp","debug":false})).await;
    assert_eq!(
        answer,
        "invalid arguments: \"q\" must be an integer, not a string"
    );
}

#[tokio::test]
async fn a_replacement_cannot_run_for_a_tool_the_child_middleware_denies() {
    use fastmcp::auth::{AuthMiddleware, require_scopes};
    use std::sync::{
        Arc,
        atomic::{AtomicUsize, Ordering},
    };

    let runs = Arc::new(AtomicUsize::new(0));
    let count = Arc::clone(&runs);
    let child = FastMCP::new("child")
        .tool(echo("read"))
        .middleware(AuthMiddleware::new(require_scopes(["admin"])));
    let config = ToolTransformConfig::new().function(move |_, _, _| {
        count.fetch_add(1, Ordering::SeqCst);
        async {
            Ok(CallToolResponse::from(CallToolResult::success(vec![
                ContentBlock::text("ran"),
            ])))
        }
    });
    let mcp = FastMCP::new("parent")
        .mount(&child, Some("ops"))
        .add_transform(ToolTransform::new([("ops_read", config)]).unwrap());

    let tools = listed(&mcp).await;
    let response = called(&mcp, "ops_read", json!({})).await;

    assert_eq!(runs.load(Ordering::SeqCst), 0);
    assert_eq!(tools, json!([]));
    assert_eq!(response, "unknown tool: ops_read (-32602)");
}
