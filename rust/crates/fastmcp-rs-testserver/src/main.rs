//! A server for tests that need a real process, so that the stdio and HTTP
//! transports and their coverage are exercised end to end.
//!
//! It serves the transport `FASTMCP_TRANSPORT` selects and logs to standard
//! error.  It always exits normally, because the coverage profile of a
//! process is written only when it exits: over stdio it returns when the
//! client closes standard input, and over HTTP, where standard input
//! carries nothing, it returns when the test closes standard input.

use fastmcp::{
    Error, FastMCP, prompt, prompts,
    prompts::Message,
    resource, resources,
    skills::Skill,
    tool, tools,
    transport::{Settings, Transport},
};
use tokio::io::AsyncReadExt;

/// Add two numbers.
#[tool]
fn add(a: i64, b: i64) -> i64 {
    a + b
}

/// Return the text unchanged.
#[tool]
fn echo(text: String) -> String {
    text
}

/// The region the server runs in.
#[resource("config://region")]
fn region() -> String {
    "eu-west".to_owned()
}

/// Greet someone by name.
#[expect(
    clippy::needless_pass_by_value,
    reason = "prompt arguments are owned values"
)]
#[prompt]
fn greet(name: String) -> Vec<Message> {
    vec![Message::user(format!("Say hello to {name}."))]
}

fn server() -> Result<FastMCP, Error> {
    let review = Skill::new("review", "Review a pull request.", "Read the diff first.\n")?
        .file("checklist.md", "- Tests pass\n")?;
    Ok(FastMCP::new("testserver")
        .request_state_key("the testserver's request-state key, 32 bytes or more")
        .tools(tools![add, echo])
        .resources(resources![region])
        .prompts(prompts![greet])
        .skill(review))
}

/// Reads standard input until the test closes it.
async fn stdin_closed() {
    let mut sink = Vec::new();
    drop(tokio::io::stdin().read_to_end(&mut sink).await);
}

#[tokio::main]
async fn main() -> Result<(), Error> {
    tracing_subscriber::fmt()
        .with_writer(std::io::stderr)
        .with_ansi(false)
        .init();
    let mcp = server()?;
    match Settings::from_env()?.transport {
        Transport::Http => tokio::select! {
            served = mcp.run() => served,
            () = stdin_closed() => Ok(()),
        },
        _ => mcp.run().await,
    }
}
