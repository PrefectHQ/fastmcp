//! A Rust gateway with mounted servers looks to Python's `fastmcp` client
//! exactly as the same gateway built with Python's `fastmcp` does: the same
//! names, URIs, results, contents URIs, and masked text.  The Python peer
//! is `interop/composition_python.py`, run with `uv run --script`, which
//! installs the `fastmcp` version pinned in the script, builds the Python
//! gateway, and runs one client against both.  The test is ignored because
//! it needs uv and network access; `just interop` runs it.

#![cfg(all(feature = "http-client", feature = "http-server"))]
#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::time::Duration;

use fastmcp::{
    Context, FastMCP,
    prompts::{Arguments, Prompt},
    protocol::{self, ContentBlock, JsonObject},
    resources::{Params, Resource},
    tools::{Tool, ToolResult},
    transport::HttpConfig,
};
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::{Value, json};
use tokio::{net::TcpListener, process::Command, sync::oneshot};

const SCRIPT: &str = concat!(
    env!("CARGO_MANIFEST_DIR"),
    "/../../interop/composition_python.py"
);

#[derive(Deserialize, JsonSchema)]
struct City {
    city: String,
}

/// A server with a tool, a resource link, resources whose URIs have
/// different shapes, a template, and a prompt, mounted as `weather`.
fn weather() -> FastMCP {
    let link = Tool::new("link", |_: Context, _: JsonObject| async {
        let link = protocol::Resource::new("data://cities", "cities");
        ToolResult::new([ContentBlock::ResourceLink(link)])
    });
    FastMCP::new("weather")
        .tool(Tool::new("forecast", |_: Context, args: City| async move {
            format!("sunny in {}", args.city)
        }))
        .tool(link)
        .resource(
            Resource::new("data://cities", |_: Context, _: Params| async {
                "Oslo, Rome"
            })
            .unwrap(),
        )
        .resource(
            Resource::new("file:///etc/motd", |_: Context, _: Params| async { "motd" }).unwrap(),
        )
        .resource(
            Resource::new("urn:example:config", |_: Context, _: Params| async {
                "config"
            })
            .unwrap(),
        )
        .resource(
            Resource::new(
                "data://cities/{name}",
                |_: Context, params: Params| async move {
                    format!("about {}", params.get("name").unwrap())
                },
            )
            .unwrap(),
        )
        .prompt(
            Prompt::new("brief", |_: Context, args: Arguments| async move {
                let city: String = args.get("city")?;
                Ok::<_, fastmcp::prompts::PromptError>(format!("brief for {city}"))
            })
            .argument::<String>("city", None),
        )
}

/// A server mounted with no namespace and its tool renamed.
fn almanac() -> FastMCP {
    FastMCP::new("almanac").tool(Tool::new("outlook", |_: Context, args: City| async move {
        format!("mild in {}", args.city)
    }))
}

#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn pythons_client_sees_a_rust_gateway_as_a_python_one() {
    let boom = Tool::new("boom", |_: Context, _: JsonObject| async {
        Err::<String, _>(std::io::Error::other("disk on fire"))
    });
    let gateway = FastMCP::new("gateway")
        .mask_error_details(true)
        .tool(boom)
        .mount(&weather(), Some("weather"))
        .mount_with_tool_names(&almanac(), None, [("outlook", "long_range")]);
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("http://{}/mcp", listener.local_addr().unwrap());
    let (stop, stopped) = oneshot::channel::<()>();
    let shutdown = async move { drop(stopped.await) };
    let serving = tokio::spawn(async move {
        gateway
            .serve_http(listener, HttpConfig::default(), shutdown)
            .await
    });

    let mut command = Command::new("uv");
    command.args(["run", "--quiet", "--script", SCRIPT, &url]);
    let output = tokio::time::timeout(Duration::from_secs(180), command.output()).await;
    drop(stop);
    serving.await.unwrap().unwrap();
    let output = output.unwrap().unwrap();

    assert!(
        output.status.success(),
        "the Python client exited with {}",
        output.status
    );
    let seen: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(
        (&seen["rust"], &seen["rust"]["tools"]),
        (
            &seen["python"],
            &json!(["boom", "long_range", "weather_forecast", "weather_link"])
        )
    );
    assert_eq!(
        seen["rust"]["forecast_output_schema"],
        json!({
            "type": "object",
            "properties": { "result": { "type": "string" } },
            "required": ["result"],
            "x-fastmcp-wrap-result": true
        })
    );
    assert_eq!(
        seen["rust"]["weather_forecast_result"],
        json!({
            "structured_content": { "result": "sunny in Oslo" },
            "wrap_result": true,
            "data": "sunny in Oslo"
        })
    );
}
