//! Tools written with `#[tool]`, registered with `tools![..]`, and called
//! through the in-memory client.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use fastmcp::{
    Context, FastMCP, Json, State,
    client::{Client, ClientError},
    protocol::Icon,
    tool, tools,
    tools::ToolError,
};
use rstest::rstest;
use schemars::JsonSchema;
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};

#[derive(Clone)]
struct Db;

#[derive(Serialize, JsonSchema)]
struct Forecast {
    city: String,
    high_c: f64,
}

/// `Serialize` lets schemars write the default value into the schema.
#[derive(Serialize, Deserialize, JsonSchema)]
#[serde(rename_all = "lowercase")]
enum Units {
    Metric,
    Imperial,
}

fn default_units() -> Units {
    Units::Metric
}

/// Add two numbers.
#[tool]
fn add(
    /// The first addend.
    a: i64,
    /// The second addend.
    b: i64,
) -> i64 {
    a + b
}

/// Look up today's forecast for a city.
#[tool(title = "Forecast", read_only, tags = ["weather"])]
#[expect(
    clippy::unused_async,
    reason = "this tool covers the expansion for an async function"
)]
async fn forecast(
    _ctx: Context,
    State(_db): State<Db>,
    /// The city to look up.
    city: String,
    /// The units for temperatures.
    #[serde(default = "default_units")]
    units: Units,
) -> Result<Json<Forecast>, ToolError> {
    if city.is_empty() {
        return Err(ToolError::new("city must not be empty"));
    }
    let high_c = match units {
        Units::Metric => 21.0,
        Units::Imperial => 69.8,
    };
    Ok(Json(Forecast { city, high_c }))
}

/// The dashboard tool; hosts with MCP Apps render `ui://weather/dashboard`.
#[tool(ui = "ui://weather/dashboard")]
fn dashboard() -> &'static str {
    "open the dashboard"
}

/// Echoes a count, with an icon and a schema written by hand.
#[tool(
    icons = [Icon::new("https://a.example/count.svg")],
    output_schema = json!({ "type": "object", "properties": { "count": { "type": "integer" } } })
)]
fn count(n: u32) -> Json<Value> {
    Json(json!({ "count": n }))
}

async fn connect(mcp: &FastMCP) -> Client {
    Client::connect(mcp).await.unwrap()
}

fn weather() -> FastMCP {
    FastMCP::new("Weather")
        .state(Db)
        .tools(tools![add, forecast, dashboard])
}

/// The tool named `name` as `tools/list` returns it.
async fn listed(mcp: &FastMCP, name: &str) -> Value {
    let client = connect(mcp).await;
    let tools = client.list_tools().await.unwrap();
    client.close().await.unwrap();
    let tool = tools.into_iter().find(|tool| tool.name == name).unwrap();
    serde_json::to_value(tool).unwrap()
}

#[test]
fn a_tool_function_stays_callable() {
    assert_eq!(add(2, 3), 5);
}

#[rstest]
#[case::integer(json!(3))]
#[case::whole_float(json!(3.0))]
#[tokio::test]
async fn add_returns_the_sum(#[case] b: Value) {
    let client = connect(&FastMCP::new("Calculator").tools(tools![add])).await;

    let result = client
        .call_tool("add", json!({ "a": 2, "b": b }))
        .await
        .unwrap();

    assert_eq!(result.data::<i64>().unwrap(), 5);
    client.close().await.unwrap();
}

#[tokio::test]
async fn add_lists_its_description_and_argument_descriptions() {
    let tool = listed(&weather(), "add").await;

    insta::assert_json_snapshot!(tool, @r#"
    {
      "_meta": {
        "fastmcp": {
          "tags": []
        }
      },
      "description": "Add two numbers.",
      "inputSchema": {
        "additionalProperties": false,
        "properties": {
          "a": {
            "description": "The first addend.",
            "format": "int64",
            "type": "integer"
          },
          "b": {
            "description": "The second addend.",
            "format": "int64",
            "type": "integer"
          }
        },
        "required": [
          "a",
          "b"
        ],
        "type": "object"
      },
      "name": "add",
      "outputSchema": {
        "properties": {
          "result": {
            "format": "int64",
            "type": "integer"
          }
        },
        "required": [
          "result"
        ],
        "type": "object",
        "x-fastmcp-wrap-result": true
      }
    }
    "#);
}

#[tokio::test]
async fn forecast_lists_its_schema_annotations_and_tags() {
    let tool = listed(&weather(), "forecast").await;

    insta::assert_json_snapshot!(tool, @r#"
    {
      "_meta": {
        "fastmcp": {
          "tags": [
            "weather"
          ]
        }
      },
      "annotations": {
        "readOnlyHint": true
      },
      "description": "Look up today's forecast for a city.",
      "inputSchema": {
        "additionalProperties": false,
        "properties": {
          "city": {
            "description": "The city to look up.",
            "type": "string"
          },
          "units": {
            "default": "metric",
            "description": "The units for temperatures.",
            "enum": [
              "metric",
              "imperial"
            ],
            "type": "string"
          }
        },
        "required": [
          "city"
        ],
        "type": "object"
      },
      "name": "forecast",
      "outputSchema": {
        "properties": {
          "city": {
            "type": "string"
          },
          "high_c": {
            "format": "double",
            "type": "number"
          }
        },
        "required": [
          "city",
          "high_c"
        ],
        "type": "object"
      },
      "title": "Forecast"
    }
    "#);
}

#[rstest]
#[case::default_units(json!({ "city": "Oslo" }), json!({ "city": "Oslo", "high_c": 21.0 }))]
#[case::imperial(json!({ "city": "Oslo", "units": "imperial" }), json!({ "city": "Oslo", "high_c": 69.8 }))]
#[tokio::test]
async fn forecast_reads_state_and_arguments(#[case] arguments: Value, #[case] forecast: Value) {
    let client = connect(&weather()).await;

    let result = client.call_tool("forecast", arguments).await.unwrap();

    assert_eq!(result.data::<Value>().unwrap(), forecast);
    client.close().await.unwrap();
}

#[tokio::test]
async fn forecast_rejects_an_empty_city() {
    let client = connect(&weather()).await;

    let error = client
        .call_tool("forecast", json!({ "city": "" }))
        .await
        .unwrap_err();

    assert!(matches!(error, ClientError::Tool(e) if e.message() == "city must not be empty"));
    client.close().await.unwrap();
}

#[tokio::test]
async fn forecast_without_its_state_fails_at_connect() {
    let error = Client::connect(&FastMCP::new("Weather").tools(tools![forecast]))
        .await
        .unwrap_err();

    assert!(matches!(error, ClientError::Connect(message) if message.contains("State<")));
}

#[tokio::test]
async fn dashboard_carries_its_ui_resource() {
    let tool = listed(&weather(), "dashboard").await;

    assert_eq!(
        tool["_meta"],
        json!({
            "fastmcp": { "tags": [] },
            "ui": { "resourceUri": "ui://weather/dashboard" }
        })
    );
}

#[tokio::test]
async fn count_lists_its_icon_and_schema_and_runs() {
    let mcp = FastMCP::new("s").tools(tools![count]);
    let tool = listed(&mcp, "count").await;
    let client = connect(&mcp).await;

    let result = client.call_tool("count", json!({ "n": 2 })).await.unwrap();

    assert_eq!(
        (
            tool["icons"].clone(),
            tool["outputSchema"].clone(),
            result.raw().structured_content.clone()
        ),
        (
            json!([{ "src": "https://a.example/count.svg" }]),
            json!({ "type": "object", "properties": { "count": { "type": "integer" } } }),
            Some(json!({ "count": 2 }))
        )
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn dashboard_returns_text() {
    let client = connect(&weather()).await;

    let result = client.call_tool("dashboard", json!({})).await.unwrap();

    assert_eq!(result.text(), Some("open the dashboard"));
    client.close().await.unwrap();
}

/// A user type that happens to share the name of fastmcp's `Context`.
mod user {
    use schemars::JsonSchema;
    use serde::Deserialize;

    #[derive(Deserialize, JsonSchema)]
    pub(crate) struct Context {
        pub(crate) topic: String,
    }
}

/// The topic of a conversation.
#[tool]
fn topic(
    /// What the conversation is about.
    #[arg]
    context: user::Context,
) -> String {
    context.topic
}

#[tokio::test]
async fn a_user_type_named_context_marked_arg_is_an_argument() {
    let tool = listed(&FastMCP::new("s").tools(tools![topic]), "topic").await;

    insta::assert_json_snapshot!(tool["inputSchema"], @r#"
    {
      "additionalProperties": false,
      "properties": {
        "context": {
          "description": "What the conversation is about.",
          "properties": {
            "topic": {
              "type": "string"
            }
          },
          "required": [
            "topic"
          ],
          "type": "object"
        }
      },
      "required": [
        "context"
      ],
      "type": "object"
    }
    "#);
}

#[tokio::test]
async fn a_user_type_named_context_marked_arg_is_read_from_the_call() {
    let client = connect(&FastMCP::new("s").tools(tools![topic])).await;

    let result = client
        .call_tool("topic", json!({ "context": { "topic": "rust" } }))
        .await
        .unwrap();

    assert_eq!(result.text(), Some("rust"));
    client.close().await.unwrap();
}

/// Look up the weather in a region.
#[tool]
fn regional_weather(#[schemars(extend("x-mcp-header" = "Region"))] region: String) -> String {
    region
}

#[tokio::test]
async fn a_parameter_can_annotate_an_mcp_header() {
    let mcp = FastMCP::new("s").tools(tools![regional_weather]);

    let tool = listed(&mcp, "regional_weather").await;

    assert_eq!(
        tool["inputSchema"]["properties"]["region"]["x-mcp-header"],
        "Region"
    );
}

/// Double a number on a blocking thread.
#[tool(blocking, name = "double", description = "Doubles n.")]
fn double_blocking(n: i64) -> i64 {
    n * 2
}

/// The protocol version of the request.
#[tool]
fn protocol(ctx: &Context) -> String {
    ctx.protocol_version().to_string()
}

#[rstest]
#[case::blocking("double", json!({ "n": 21 }), "42")]
#[case::context_by_reference("protocol", json!({}), "2026-07-28")]
#[tokio::test]
async fn other_tool_shapes_run_through_the_client(
    #[case] name: &str,
    #[case] arguments: Value,
    #[case] text: &str,
) {
    let client = connect(&FastMCP::new("s").tools(tools![double_blocking, protocol])).await;

    let result = client.call_tool(name, arguments).await.unwrap();

    assert_eq!(result.text(), Some(text));
    client.close().await.unwrap();
}

/// Panic on a blocking thread.
#[expect(
    clippy::panic,
    reason = "the test checks that a panic on a blocking thread is masked"
)]
#[tool(blocking)]
fn panic_blocking() -> String {
    panic!("the secret is 42")
}

#[tokio::test]
async fn a_panic_in_a_blocking_tool_is_masked() {
    let client = connect(&FastMCP::new("s").tools(tools![panic_blocking])).await;

    let error = client
        .call_tool("panic_blocking", json!({}))
        .await
        .unwrap_err();

    assert!(
        matches!(&error, ClientError::Tool(e) if e.message() == "Error calling tool 'panic_blocking'"),
        "{error:?}"
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn name_and_description_override_the_function() {
    let tool = listed(&FastMCP::new("s").tools(tools![double_blocking]), "double").await;

    assert_eq!(tool["description"], "Doubles n.");
}

#[rstest]
#[case::missing("add", json!({ "b": 3 }), r#"invalid arguments: "a" is required"#)]
#[case::wrong_type("add", json!({ "a": "two", "b": 3 }), r#"invalid arguments: "a" must be an integer, not a string"#)]
#[case::fraction("add", json!({ "a": 2.5, "b": 3 }), r#"invalid arguments: "a" must be an integer, not 2.5"#)]
#[case::not_a_choice("forecast", json!({ "city": "Oslo", "units": "kelvin" }), r#"invalid arguments: "units" must be one of "metric", "imperial""#)]
#[tokio::test]
async fn bad_arguments_name_the_argument(
    #[case] name: &str,
    #[case] arguments: Value,
    #[case] message: &str,
) {
    let client = connect(&weather()).await;

    let error = client.call_tool(name, arguments).await.unwrap_err();

    assert!(
        matches!(&error, ClientError::Tool(e) if e.message() == message),
        "{error:?}"
    );
    client.close().await.unwrap();
}
