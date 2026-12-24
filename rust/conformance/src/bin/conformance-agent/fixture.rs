//! The server that every language's agent serves.

#![expect(
    clippy::needless_pass_by_value,
    reason = "tools, resources and prompts take owned arguments, read from the request"
)]

use std::{error::Error, time::Duration};

use fastmcp::{
    Context, FastMCP, Json,
    completion::CompletionRequest,
    elicitation::Elicitation,
    prompt,
    prompts::{self, Message},
    protocol::{self, ContentBlock, ResourceContents, Role},
    resource, resources,
    skills::Skill,
    tool, tools,
    tools::{Content, Image, ToolError, ToolResult},
    visibility::{ComponentKind, Match},
};
use fastmcp_auth::{StaticToken, StaticTokenVerifier};
use fastmcp_events::{Batch, Event, EventsExtension};
use fastmcp_tasks::TasksExtension;
use schemars::JsonSchema;
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};

const PIXEL: &[u8] = include_bytes!("../../../testdata/pixel.png");
const LANGUAGES: [&str; 3] = ["python", "pytorch", "typescript"];
/// The projects of the alerts that have fired, oldest first.
const ALERTS: [&str; 3] = ["api", "web", "api"];
/// 2026-01-01T00:00:00Z, when the first alert fired, in Unix seconds.
const FIRST_ALERT: u64 = 1_767_225_600;
const DAY: u64 = 86_400;

/// Return the text unchanged.
#[tool]
fn echo(text: String) -> String {
    text
}

/// Add two numbers.
#[tool]
fn add(a: f64, b: f64) -> f64 {
    a + b
}

/// Fail with a message meant for the caller.
#[tool]
fn fail() -> Result<String, ToolError> {
    Err(ToolError::new("boom"))
}

/// Fail with an error nobody planned for.
#[tool]
fn crash() -> Result<String, std::io::Error> {
    Err(std::io::Error::other("kaboom"))
}

#[derive(Serialize, JsonSchema)]
struct Typed {
    count: i64,
    flag: bool,
    tags: Vec<String>,
    ratio: f64,
    note: Option<String>,
}

fn half() -> f64 {
    0.5
}

/// Return the arguments as the tool received them.
#[tool]
fn typed(
    count: i64,
    flag: bool,
    tags: Vec<String>,
    #[serde(default = "half")] ratio: f64,
    #[serde(default)] note: Option<String>,
) -> Json<Typed> {
    Json(Typed {
        count,
        flag,
        tags,
        ratio,
        note,
    })
}

#[derive(Default, Deserialize, Serialize, JsonSchema)]
#[serde(rename_all = "lowercase")]
enum IssueState {
    #[default]
    Open,
    Closed,
    All,
}

#[derive(Deserialize, Serialize, JsonSchema)]
struct Filter {
    field: String,
    value: String,
}

#[derive(Serialize, JsonSchema)]
struct Search {
    query: String,
    state: IssueState,
    labels: Vec<String>,
    filters: Vec<Filter>,
    limit: i64,
}

fn twenty() -> i64 {
    20
}

/// Take the kinds of arguments that published servers take.
#[tool]
fn search(
    /// Text to look for.
    query: String,
    #[serde(default)] state: IssueState,
    #[serde(default)] labels: Vec<String>,
    #[serde(default)] filters: Vec<Filter>,
    #[serde(default = "twenty")]
    #[schemars(range(min = 1, max = 100))]
    limit: i64,
) -> Json<Search> {
    Json(Search {
        query,
        state,
        labels,
        filters,
        limit,
    })
}

/// Return text, a link to a resource, and a resource.
#[tool]
fn links() -> ToolResult {
    ToolResult::new([
        Content::text("two files"),
        ContentBlock::ResourceLink(protocol::Resource::new("fixture://greeting", "greeting")),
        Content::resource(
            ResourceContents::text("a.txt", "fixture://files/a.txt").with_mime_type("text/plain"),
        ),
    ])
}

/// Show a chart to a host that renders apps.
#[tool(ui = "ui://fixture/chart.html")]
fn chart() -> &'static str {
    "chart"
}

/// Run as a background task for a client that supports them.
#[tool(task)]
fn build(target: String) -> String {
    format!("built {target}")
}

#[derive(Serialize, JsonSchema)]
struct Report {
    city: String,
    celsius: f64,
    conditions: Vec<String>,
}

/// Return an object with a declared output schema.
#[tool(title = "City report", read_only)]
fn report(city: String) -> Json<Report> {
    Json(Report {
        city,
        celsius: 21.5,
        conditions: vec!["clear".into(), "dry".into()],
    })
}

/// Return a list.
#[tool]
fn numbers() -> Json<Vec<i64>> {
    Json(vec![1, 2, 3])
}

/// Return nothing.
#[tool]
fn nothing() {}

/// Return an image.
#[tool]
fn picture() -> Image {
    Image::new(PIXEL, "image/png")
}

/// Report progress once per step.
#[tool]
async fn progress(ctx: &Context, steps: u32) -> &'static str {
    for step in 1..=steps {
        ctx.report_progress(
            step.into(),
            Some(steps.into()),
            Some(&format!("step {step}")),
        )
        .await;
    }
    "done"
}

/// Send one info and one warning message.
#[tool]
async fn logs(ctx: &Context) -> &'static str {
    ctx.info("one").await;
    ctx.warning("two").await;
    "logged"
}

#[derive(Deserialize, JsonSchema)]
struct Person {
    name: String,
}

/// Ask the client for a name, then greet it.
#[tool]
fn ask(ctx: &Context) -> Result<String, ToolError> {
    Ok(match ctx.elicit::<Person>("name", "What is your name?")? {
        Elicitation::Accept(person) => format!("Hello, {}!", person.name),
        Elicitation::Decline | Elicitation::Cancel => "No name given.".to_owned(),
    })
}

/// Run past its own timeout.
#[tool(timeout = Duration::from_millis(50))]
async fn slow() -> &'static str {
    tokio::time::sleep(Duration::from_secs(2)).await;
    "too late"
}

/// Never listed, because it is disabled.
#[tool]
fn hidden() -> &'static str {
    "you should not see this"
}

/// Answer from the mounted server.
#[tool]
fn ping() -> &'static str {
    "pong"
}

#[resource("ui://fixture/chart.html")]
fn chart_page() -> &'static str {
    "<h1>chart</h1>"
}

#[resource("fixture://greeting", mime_type = "text/plain")]
fn greeting() -> &'static str {
    "hello"
}

#[resource("fixture://pixel", mime_type = "image/png")]
fn pixel() -> Vec<u8> {
    PIXEL.to_vec()
}

#[resource("fixture://users/{user_id}/profile", mime_type = "application/json")]
fn profile(user_id: String) -> Json<Value> {
    Json(json!({ "id": user_id, "name": format!("user-{user_id}") }))
}

#[resource("fixture://files/{path*}", mime_type = "text/plain")]
fn files(path: String) -> String {
    path
}

/// Greet someone.
#[prompt]
fn greet(name: String) -> String {
    format!("Say hello to {name}.")
}

/// Ask for a code review.
#[prompt]
fn review(code: String, language: Option<String>) -> Vec<Message> {
    let language = language.as_deref().unwrap_or("python");
    vec![
        Message::user(format!("Review this {language}: {code}")),
        Message::new(Role::Assistant, Content::text("On it.")),
    ]
}

/// Prompt from the mounted server.
#[prompt]
fn hello() -> &'static str {
    "Hello from the kit."
}

/// An alert fired.
#[derive(Deserialize, Serialize, JsonSchema)]
struct AlertFired {
    project: String,
}

/// Serves a fixed history, where the cursor is a position in it.
fn alerts() -> Result<EventsExtension, fastmcp_events::Error> {
    let events = EventsExtension::builder()
        .poll_interval(Duration::from_secs(1))
        .build();
    let fired = events.event::<AlertFired>("alert.fired")?;
    fired.reader(|_, poll| async move {
        let start = match poll.cursor {
            Some(cursor) => cursor.parse::<usize>()?,
            None => ALERTS.len(),
        };
        let wanted = poll.max_events.unwrap_or(ALERTS.len());
        let end = ALERTS.len().min(start.saturating_add(wanted));
        let days = 0_u64..;
        let fired = days.zip(ALERTS).skip(start).take(wanted);
        Ok(Batch {
            events: fired
                .map(|(day, project)| {
                    let at = Duration::from_secs(FIRST_ALERT + day * DAY);
                    let project = project.to_owned();
                    Event::new(AlertFired { project })
                        .id(format!("alert-{}", day + 1))
                        .timestamp(std::time::UNIX_EPOCH + at)
                })
                .collect(),
            cursor: Some(end.to_string()),
            has_more: end < ALERTS.len(),
            ..Batch::default()
        })
    })?;
    Ok(events)
}

pub(crate) fn server(auth: bool) -> Result<FastMCP, Box<dyn Error>> {
    let kit = FastMCP::new("kit")
        .tools(tools![ping])
        .prompt(prompts::of::<hello>());
    let notes = Skill::new(
        "release-notes",
        "Write release notes.",
        "List what changed.",
    )?
    .file("template.md", "# Release")?;
    let server = FastMCP::new("conformance-fixture")
        .instructions("Call echo first.")
        .tools(tools![
            echo, add, fail, crash, typed, search, links, chart, build, report, numbers, nothing,
            picture, progress, logs, ask, slow, hidden,
        ])
        .disable(
            Match::default()
                .names(["hidden"])
                .components([ComponentKind::Tool]),
        )
        .resources(resources![chart_page, greeting, pixel, profile, files])
        .prompt(prompts::of::<greet>())
        .prompt(prompts::of::<review>().complete(
            "language",
            |_: Context, request: CompletionRequest| async move {
                LANGUAGES
                    .into_iter()
                    .filter(|name| name.starts_with(&request.value))
                    .collect::<Vec<_>>()
            },
        ))
        .skill(notes)
        .extension(TasksExtension::new())
        .extension(alerts()?)
        .mount(&kit, Some("kit"));
    Ok(if auth {
        let good = StaticToken::new("conformance", Vec::<String>::new());
        server.auth(StaticTokenVerifier::new([("good", good)]))
    } else {
        server
    })
}
