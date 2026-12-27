//! The client against an in-memory server, and older clients against it.

#![expect(
    clippy::unwrap_used,
    clippy::panic,
    reason = "test helpers fail the test the same way the tests do"
)]

use fastmcp::{
    Context, FastMCP,
    client::{Client, ClientError},
    protocol::{ClientConfig, ErrorCode},
    tools::Tool,
};
use rmcp::service::{ClientInitializeError, ClientLifecycleMode, ClientServiceExt};
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::{Value, json};

#[derive(Deserialize, JsonSchema)]
struct Empty {}

fn hello() -> Tool {
    Tool::new("hello", |_: Context, _: Empty| async { "hello" })
}

async fn connect(mcp: &FastMCP) -> Client {
    Client::connect(mcp).await.unwrap()
}

#[tokio::test]
async fn the_client_negotiates_2026_07_28_and_reads_server_info() {
    let mcp = FastMCP::new("Greeter")
        .version("1.2.3")
        .instructions("Say hello.");
    let client = connect(&mcp).await;

    let info = client
        .server_info()
        .map(|i| (i.name.as_str(), i.version.as_str()));

    assert_eq!(
        (
            client.protocol_version().as_str(),
            info,
            client.instructions()
        ),
        ("2026-07-28", Some(("Greeter", "1.2.3")), Some("Say hello."))
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn the_server_version_defaults_to_the_crate_version() {
    let client = connect(&FastMCP::new("s")).await;

    assert_eq!(
        client.server_info().map(|i| i.version.as_str()),
        Some(fastmcp::version())
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_result_gives_its_data_text_and_raw_form() {
    let client = connect(&FastMCP::new("s").tool(hello())).await;

    let result = client.call_tool("hello", json!({})).await.unwrap();

    assert_eq!(
        (
            result.text(),
            result.data::<String>().unwrap(),
            result.raw().is_error
        ),
        (Some("hello"), "hello".to_owned(), Some(false))
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_string_without_a_schema_has_text_but_no_decodable_string() {
    let client = connect(&FastMCP::new("s").tool(hello().output_schema(Value::Null))).await;

    let result = client.call_tool("hello", json!({})).await.unwrap();

    assert_eq!(result.text(), Some("hello"));
    assert!(matches!(
        result.data::<String>(),
        Err(ClientError::Decode(_))
    ));
    client.close().await.unwrap();
}

#[tokio::test]
async fn tool_arguments_that_are_not_an_object_are_a_decode_error() {
    let client = connect(&FastMCP::new("s").tool(hello())).await;

    let error = client.call_tool("hello", json!([1])).await.unwrap_err();

    assert!(matches!(error, ClientError::Decode(_)));
    client.close().await.unwrap();
}

#[tokio::test]
async fn prompt_arguments_that_are_not_an_object_are_a_decode_error() {
    let client = connect(&FastMCP::new("s")).await;

    let error = client.get_prompt("p", json!([1])).await.unwrap_err();

    assert!(matches!(error, ClientError::Decode(_)));
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_server_without_resources_or_prompts_lists_none() {
    let client = connect(&FastMCP::new("s")).await;

    let lists = (
        client.list_resources().await.unwrap().len(),
        client.list_resource_templates().await.unwrap().len(),
        client.list_prompts().await.unwrap().len(),
    );

    assert_eq!(lists, (0, 0, 0));
    client.close().await.unwrap();
}

async fn protocol_error(read: impl AsyncFnOnce(&Client) -> Result<Value, ClientError>) -> i32 {
    let client = connect(&FastMCP::new("s")).await;
    let error = read(&client).await.unwrap_err();
    client.close().await.unwrap();
    match error {
        ClientError::Protocol(error) => error.code(),
        other => panic!("expected a protocol error, got {other:?}"),
    }
}

#[tokio::test]
async fn an_unknown_resource_is_invalid_params() {
    let code =
        protocol_error(async |c| Ok(json!(c.read_resource("file:///missing").await?.contents)))
            .await;

    assert_eq!(code, -32602);
}

#[tokio::test]
async fn an_unknown_skill_file_is_invalid_params() {
    let code =
        protocol_error(async |c| Ok(json!(c.read_resource("skill://x/SKILL.md").await?.contents)))
            .await;

    assert_eq!(code, -32602);
}

#[tokio::test]
async fn an_unknown_prompt_is_invalid_params() {
    let code =
        protocol_error(async |c| Ok(json!(c.get_prompt("missing", json!({})).await?.messages)))
            .await;

    assert_eq!(code, -32602);
}

#[tokio::test]
async fn an_initialize_client_gets_unsupported_protocol_version() {
    let (server_io, client_io) = tokio::io::duplex(4096);
    let (read, write) = tokio::io::split(server_io);
    let server = tokio::spawn(async move { FastMCP::new("s").serve_io(read, write).await });

    let error = ClientConfig::default()
        .serve_with_lifecycle(client_io, ClientLifecycleMode::Initialize)
        .await
        .unwrap_err();

    let ClientInitializeError::JsonRpcError(data) = error else {
        panic!("{error:?}")
    };
    assert_eq!(
        (data.code, data.data.map(|d| d["supported"].clone())),
        (
            ErrorCode::UNSUPPORTED_PROTOCOL_VERSION,
            Some(json!(["2026-07-28"]))
        )
    );
    assert!(server.await.unwrap().is_err());
}

#[test]
fn a_client_error_shows_its_cause() {
    assert_eq!(
        ClientError::UnsupportedProtocol("it negotiated 2025-11-25".to_owned()).to_string(),
        "the server does not speak MCP 2026-07-28: it negotiated 2025-11-25"
    );
}

#[tokio::test]
async fn a_client_debugs_without_failing() {
    let client = connect(&FastMCP::new("s")).await;

    assert!(format!("{client:?}").starts_with("Client"));
    client.close().await.unwrap();
}
