//! One server that uses every kind of component fastmcp-sdk offers: tools
//! with injected context and state, structured results, elicitation, an MCP
//! Apps page, fixed resources, templates, a prompt, and two skills.
//!
//! Run it over stdio with `cargo run -p fastmcp-sdk-examples --example
//! kitchen_sink`, or over HTTP with `FASTMCP_TRANSPORT=http` set.  Its tests
//! call each component through the in-memory client:
//! `cargo test -p fastmcp-sdk-examples --example kitchen_sink`.

use fastmcp::{
    Context, FastMCP, Json, State, elicitation::Elicitation, prompt, prompts, prompts::Message,
    resource, resources, resources::ResourceError, skills::Skill, tool, tools, tools::ToolError,
};
use schemars::JsonSchema;
use serde::{Deserialize, Serialize};

/// Stands in for a database handle that tools share through `State`.
#[derive(Clone)]
struct Db;

#[derive(Serialize, JsonSchema)]
struct Forecast {
    city: String,
    high_c: f64,
}

// `Serialize` lets schemars write the default into the input schema.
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
async fn forecast(
    ctx: Context,
    State(_db): State<Db>,
    /// The city to look up.
    city: String,
    /// The units for temperatures.
    #[serde(default = "default_units")]
    units: Units,
) -> Result<Json<Forecast>, ToolError> {
    ctx.info(format!("looking up {city}")).await;
    ctx.report_progress(1.0, Some(2.0), Some("halfway")).await;
    if city.is_empty() {
        return Err(ToolError::new("city must not be empty"));
    }
    let high_c = match units {
        Units::Metric => 21.0,
        Units::Imperial => 69.8,
    };
    Ok(Json(Forecast { city, high_c }))
}

#[derive(Deserialize, JsonSchema)]
struct Confirm {
    confirmed: bool,
}

/// Delete a user's account after the user confirms.
#[tool(destructive)]
fn delete_account(ctx: &Context, user: String) -> Result<String, ToolError> {
    match ctx.elicit::<Confirm>("confirm", format!("Delete {user}?"))? {
        Elicitation::Accept(Confirm { confirmed: true }) => Ok(user + " deleted"),
        _ => Ok("nothing deleted".to_owned()),
    }
}

/// Open the weather dashboard.  Hosts with MCP Apps show
/// `ui://weather/dashboard` next to the result.
#[tool(ui = "ui://weather/dashboard")]
fn dashboard() -> &'static str {
    "open the dashboard"
}

/// The weather dashboard page.
#[resource("ui://weather/dashboard", mime_type = "text/html;profile=mcp-app")]
fn dashboard_html() -> &'static str {
    "<!doctype html><p>Weather</p>"
}

/// The service configuration.
#[resource("config://app", mime_type = "application/json")]
fn config() -> Json<serde_json::Value> {
    Json(serde_json::json!({ "region": "eu" }))
}

/// One user's profile.
#[resource("users://{id}/profile")]
fn user_profile(id: u32) -> Result<String, ResourceError> {
    if id == 0 {
        return Err(ResourceError::not_found("no such user"));
    }
    Ok(format!("user {id}"))
}

/// A file under the docs root.
#[resource("docs://{path*}")]
fn doc_file(path: String) -> Vec<u8> {
    path.into_bytes()
}

/// Ask for a code review.
#[prompt]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the prompt macro passes each argument as an owned value"
)]
fn review_code(
    /// The code to review.
    code: String,
    /// The language the code is written in.
    language: Option<String>,
) -> Vec<Message> {
    let language = language.unwrap_or_else(|| "text".to_owned());
    vec![Message::user(format!(
        "Review this {language} code:\n{code}"
    ))]
}

/// Builds the server, so the tests serve the same one that `main` runs.
fn server() -> Result<FastMCP, fastmcp::Error> {
    let triage = Skill::new(
        "issue-triage",
        "Assign an incoming bug report to the team that owns it.",
        "Check for duplicates.  For a new issue, choose an owner from routing.md.\n",
    )?
    .file("routing.md", "Login failures go to Identity.\n")?;
    let authoring = Skill::from_directory(concat!(
        env!("CARGO_MANIFEST_DIR"),
        "/../skills/fastmcp-server"
    ))?;

    Ok(FastMCP::new("Kitchen sink")
        .instructions("Weather and account tools.")
        .version("1.2.3")
        .state(Db)
        .tools(tools![add, forecast, delete_account, dashboard])
        .resources(resources![config, user_profile, doc_file, dashboard_html])
        .prompts(prompts![review_code])
        .skill(triage)
        .skill(authoring))
}

#[tokio::main]
async fn main() -> Result<(), fastmcp::Error> {
    server()?.run().await
}

#[cfg(test)]
mod tests {
    use std::error::Error;

    use fastmcp::{
        client::{Client, ClientBuilder, ClientError},
        protocol::{ElicitResult, ElicitationAction},
    };
    use serde_json::{Value, json};

    use super::server;

    type TestResult = Result<(), Box<dyn Error>>;

    async fn connect(builder: ClientBuilder) -> Result<Client, Box<dyn Error>> {
        Ok(builder.connect(&server()?).await?)
    }

    /// A client that answers every question with `confirmed`.
    fn confirming(confirmed: bool) -> ClientBuilder {
        Client::builder().on_elicitation(move |_| async move {
            ElicitResult::new(ElicitationAction::Accept)
                .with_content(json!({ "confirmed": confirmed }))
        })
    }

    #[tokio::test]
    async fn add_returns_the_sum() -> TestResult {
        let client = connect(Client::builder()).await?;

        let result = client.call_tool("add", json!({ "a": 2, "b": 3 })).await?;

        assert_eq!(result.data::<i64>()?, 5);
        Ok(client.close().await?)
    }

    #[tokio::test]
    async fn forecast_uses_the_default_units() -> TestResult {
        let client = connect(Client::builder()).await?;

        let result = client
            .call_tool("forecast", json!({ "city": "Oslo" }))
            .await?;

        assert_eq!(
            result.data::<Value>()?,
            json!({ "city": "Oslo", "high_c": 21.0 })
        );
        Ok(client.close().await?)
    }

    #[tokio::test]
    async fn forecast_rejects_an_empty_city() -> TestResult {
        let client = connect(Client::builder()).await?;

        let error = client
            .call_tool("forecast", json!({ "city": "" }))
            .await
            .err();

        assert!(
            matches!(error, Some(ClientError::Tool(e)) if e.message() == "city must not be empty")
        );
        Ok(client.close().await?)
    }

    #[tokio::test]
    async fn delete_account_asks_first() -> TestResult {
        let client = connect(confirming(true)).await?;

        let result = client
            .call_tool("delete_account", json!({ "user": "ada" }))
            .await?;

        assert_eq!(result.text(), Some("ada deleted"));
        Ok(client.close().await?)
    }

    #[tokio::test]
    async fn templates_match_their_uris() -> TestResult {
        let client = connect(Client::builder()).await?;

        let profile = client.read_resource("users://7/profile").await?;

        assert_eq!(
            serde_json::to_value(&profile.contents)?[0]["text"],
            "user 7"
        );
        Ok(client.close().await?)
    }

    #[tokio::test]
    async fn review_code_fills_in_the_language() -> TestResult {
        let client = connect(Client::builder()).await?;

        let prompt = client
            .get_prompt("review_code", json!({ "code": "fn main() {}" }))
            .await?;

        assert_eq!(
            serde_json::to_value(&prompt.messages[0].content)?,
            json!({ "type": "text", "text": "Review this text code:\nfn main() {}" })
        );
        Ok(client.close().await?)
    }

    #[tokio::test]
    async fn both_skills_are_listed() -> TestResult {
        let client = connect(Client::builder()).await?;

        let names: Vec<String> = client
            .list_skills()
            .await?
            .into_iter()
            .map(|skill| skill.name().to_owned())
            .collect();

        assert_eq!(names, ["fastmcp-server", "issue-triage"]);
        Ok(client.close().await?)
    }
}
