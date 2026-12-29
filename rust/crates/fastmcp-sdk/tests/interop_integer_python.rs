//! Compare typed integer tool arguments with Python `FastMCP` over MCP.

use std::{collections::BTreeMap, time::Duration};

use fastmcp::{Context, FastMCP, client::Client, tools::Tool};
use schemars::JsonSchema;
use serde::Deserialize;
use tokio::process::Command;

const SCRIPT: &str = concat!(
    env!("CARGO_MANIFEST_DIR"),
    "/../../interop/integer_python.py"
);

#[derive(Deserialize, JsonSchema)]
struct EchoArgs {
    count: i64,
}

#[tokio::test]
#[ignore = "requires uv and Python FastMCP"]
async fn tool_integer_arguments_match_python() {
    let mut command = Command::new("uv");
    command
        .args(["run", "--quiet", "--script", SCRIPT])
        .kill_on_drop(true);
    let python = tokio::time::timeout(Duration::from_secs(180), command.output())
        .await
        .unwrap()
        .unwrap();
    assert!(
        python.status.success(),
        "Python exited with {}: {}",
        python.status,
        String::from_utf8_lossy(&python.stderr)
    );
    let want: BTreeMap<String, Option<i64>> = serde_json::from_slice(&python.stdout).unwrap();
    assert!(
        want.contains_key("3.0"),
        "Python did not report a result for 3.0"
    );

    let server = FastMCP::new("integers")
        .tool(Tool::new("echo", |_: Context, args: EchoArgs| async move {
            args.count
        }));
    let client = Client::connect(&server).await.unwrap();
    for (number, expected) in want {
        // Parse the JSON number so decimal spellings exercise the float input path.
        let arguments = serde_json::from_str(&format!(r#"{{"count":{number}}}"#)).unwrap();
        let result = client.call_tool_raw("echo", arguments).await.unwrap();
        let got = if result.is_error == Some(true) {
            None
        } else {
            Some(
                result.structured_content.unwrap()["result"]
                    .as_i64()
                    .unwrap(),
            )
        };
        assert_eq!(got, expected, "argument {number}");
    }
    client.close().await.unwrap();
}
