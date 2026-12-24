//! Answers each JSON command on standard input with one line of JSON.

use std::{
    collections::HashMap,
    error::Error,
    io::Write as _,
    sync::{Arc, Mutex, PoisonError},
    time::Duration,
};

use fastmcp::{
    client::{Client, ClientError},
    protocol::{ElicitRequestParams, ElicitResult, ElicitationAction, Reference},
};
use serde::Deserialize;
use serde_json::{Value, json};
use tokio::io::{AsyncBufReadExt as _, BufReader};

#[derive(Deserialize)]
#[serde(tag = "do", rename_all = "lowercase")]
enum Command {
    Connect { url: String },
    Send { method: String, params: Params },
}

/// The parameters of every method that `send` takes.
#[derive(Deserialize)]
struct Params {
    #[serde(default)]
    name: String,
    #[serde(default)]
    uri: String,
    #[serde(default = "no_arguments")]
    arguments: Value,
    r#ref: Option<Reference>,
    argument: Option<Argument>,
}

fn no_arguments() -> Value {
    json!({})
}

#[derive(Deserialize)]
struct Argument {
    name: String,
    value: String,
}

type Updates = Arc<Mutex<Vec<Value>>>;

/// Takes the progress updates seen so far, and leaves none.
fn take(updates: &Updates) -> Vec<Value> {
    std::mem::take(&mut *updates.lock().unwrap_or_else(PoisonError::into_inner))
}

pub(crate) async fn drive() -> Result<(), Box<dyn Error>> {
    let mut lines = BufReader::new(tokio::io::stdin()).lines();
    let updates = Updates::default();
    let mut client: Option<Client> = None;
    while let Some(line) = lines.next_line().await? {
        let result = match serde_json::from_str(&line)? {
            Command::Connect { url } => {
                if let Some(old) = client.take() {
                    old.close().await?;
                }
                match connect(&url, &updates).await {
                    Ok(connected) => {
                        client = Some(connected);
                        // It connects to nothing older than 2026-07-28.
                        Ok(json!({ "era": "modern" }))
                    }
                    Err(error) => Err(error),
                }
            }
            Command::Send { method, params } => {
                let client = client.as_ref().ok_or("connect first")?;
                send(client, &updates, &method, params).await
            }
        };
        let reply = match result {
            Ok(result) => json!({ "result": result }),
            Err(ClientError::Protocol(error)) => {
                json!({ "error": { "code": error.code(), "message": error.message() } })
            }
            Err(error) => json!({ "raised": error.to_string() }),
        };
        let mut out = std::io::stdout().lock();
        writeln!(out, "{reply}")?;
        out.flush()?;
    }
    if let Some(client) = client {
        client.close().await?;
    }
    Ok(())
}

async fn accept(_: ElicitRequestParams) -> ElicitResult {
    let mut answer = ElicitResult::new(ElicitationAction::Accept);
    answer.content = Some(json!({ "name": "Ada" }));
    answer
}

async fn connect(url: &str, updates: &Updates) -> Result<Client, ClientError> {
    let updates = Arc::clone(updates);
    Client::builder()
        .on_elicitation(accept)
        .on_progress(move |update| {
            let update = json!({
                "progress": update.progress,
                "total": update.total,
                "message": update.message,
            });
            updates
                .lock()
                .unwrap_or_else(PoisonError::into_inner)
                .push(update);
        })
        .connect(url)
        .await
}

/// Makes the client call that a user would write for an MCP method.
async fn send(
    client: &Client,
    updates: &Updates,
    method: &str,
    params: Params,
) -> Result<Value, ClientError> {
    Ok(match method {
        "tools/list" => json!({ "tools": client.list_tools().await? }),
        "tools/call" => {
            take(updates);
            let result = client.call_tool_raw(&params.name, params.arguments).await?;
            // The client runs progress handlers on other tasks, so the result
            // can get here first and nothing says when they have caught up.
            tokio::time::sleep(Duration::from_millis(10)).await;
            let mut answer = serde_json::to_value(result)?;
            let seen = take(updates);
            if !seen.is_empty() {
                answer["progress"] = Value::Array(seen);
            }
            answer
        }
        "resources/list" => json!({ "resources": client.list_resources().await? }),
        "resources/templates/list" => {
            json!({ "resourceTemplates": client.list_resource_templates().await? })
        }
        "resources/read" => serde_json::to_value(client.read_resource(&params.uri).await?)?,
        "prompts/list" => json!({ "prompts": client.list_prompts().await? }),
        "prompts/get" => {
            serde_json::to_value(client.get_prompt(&params.name, params.arguments).await?)?
        }
        "completion/complete" => {
            let (Some(reference), Some(argument)) = (params.r#ref, params.argument) else {
                return Err(ClientError::Config("completion needs a reference".into()));
            };
            let completion = client
                .complete(reference, &argument.name, &argument.value, HashMap::new())
                .await?;
            json!({ "completion": completion })
        }
        _ => return Err(ClientError::Config(format!("no client call for {method}"))),
    })
}
