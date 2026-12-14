//! Pass `--name MyServer --debug` after Cargo's `--` separator.
use fastmcp::{FastMCP, Json, State, tool, tools};
use serde_json::{Value, json};

#[derive(Clone)]
struct Config {
    name: String,
    original: String,
    debug: bool,
}

/// Report the active configuration.
#[tool]
fn get_status(State(config): State<Config>) -> Json<Value> {
    Json(
        json!({"server_name":config.name,"debug_mode":config.debug,"original_name":config.original}),
    )
}

/// Echo a message with optional debug information.
#[tool]
fn echo_message(State(config): State<Config>, message: String) -> String {
    if config.debug {
        format!("[DEBUG] Echoing: {message}")
    } else {
        message
    }
}

fn server(original: String, debug: bool) -> FastMCP {
    let name = if debug {
        format!("{original} (Debug)")
    } else {
        original.clone()
    };
    FastMCP::new(name.clone())
        .state(Config {
            name,
            original,
            debug,
        })
        .tools(tools![get_status, echo_message])
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mut args = std::env::args().skip(1);
    let mut name = String::from("ConfigurableServer");
    let mut debug = false;
    while let Some(arg) = args.next() {
        match arg.as_str() {
            "--debug" => debug = true,
            "--name" => name = args.next().ok_or("--name requires a value")?,
            _ => return Err(format!("unknown argument {arg}").into()),
        }
    }
    Ok(server(name, debug).run().await?)
}

#[cfg(test)]
mod tests {
    use super::server;
    use fastmcp::client::Client;
    use serde_json::json;

    #[tokio::test]
    async fn shows_original_and_debug_names() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server("Test".into(), true)).await?;

        let status = client
            .call_tool("get_status", json!({}))
            .await?
            .data::<serde_json::Value>()?;
        assert_eq!(
            status,
            json!({"server_name":"Test (Debug)","original_name":"Test","debug_mode":true})
        );
        let result = client
            .call_tool("echo_message", json!({"message":"ok"}))
            .await?;
        assert_eq!(result.text(), Some("[DEBUG] Echoing: ok"));
        Ok(client.close().await?)
    }
}
