//! Ask the client for input while serving a tool call.
use fastmcp::{Context, FastMCP, elicitation::Elicitation, tool, tools, tools::ToolError};
use schemars::JsonSchema;
use serde::Deserialize;

#[derive(Deserialize, JsonSchema)]
struct Name {
    name: String,
}

/// Ask for a name, then greet the user.
#[tool]
fn greet(ctx: &Context) -> Result<String, ToolError> {
    match ctx.elicit::<Name>("name", "What is your name?")? {
        Elicitation::Accept(answer) => Ok(format!("Hello, {}!", answer.name)),
        _ => Ok("Maybe next time!".into()),
    }
}

#[derive(Deserialize, JsonSchema)]
struct SurveyResponse {
    favorite_color: String,
    lucky_number: i32,
}

/// Collect a color and a number in one form.
#[tool]
fn survey(ctx: &Context) -> Result<String, ToolError> {
    match ctx.elicit::<SurveyResponse>("survey", "Tell us about yourself")? {
        Elicitation::Accept(answer) => Ok(format!(
            "Got it — you like {} and your lucky number is {}.",
            answer.favorite_color, answer.lucky_number
        )),
        _ => Ok("Survey skipped.".into()),
    }
}

fn server() -> FastMCP {
    FastMCP::new("Elicitation Demo").tools(tools![greet, survey])
}

#[tokio::main]
async fn main() -> Result<(), fastmcp::Error> {
    server().run().await
}

#[cfg(test)]
mod tests {
    use super::server;
    use fastmcp::client::Client;
    use fastmcp::protocol::{ElicitResult, ElicitationAction};
    use serde_json::json;

    #[tokio::test]
    async fn greets_the_name_supplied_by_the_client() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::builder()
            .on_elicitation(|_| async {
                ElicitResult::new(ElicitationAction::Accept).with_content(json!({"name":"Sam"}))
            })
            .connect(&server())
            .await?;

        assert_eq!(
            client.call_tool("greet", json!({})).await?.text(),
            Some("Hello, Sam!")
        );
        Ok(client.close().await?)
    }
}
