//! The server that the testserver binary serves, and that the transport
//! matrix test also connects to in memory, so every transport runs the same
//! components.

use fastmcp::{
    Error, FastMCP, prompt, prompts, prompts::Message, resource, resources, skills::Skill, tool,
    tools,
};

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

/// The testserver: two tools, a resource, a prompt, and a skill.
///
/// # Errors
///
/// Returns an error when the skill is invalid, which it is not.
pub fn server() -> Result<FastMCP, Error> {
    let review = Skill::new("review", "Review a pull request.", "Read the diff first.\n")?
        .file("checklist.md", "- Tests pass\n")?;
    Ok(FastMCP::new("testserver")
        .request_state_key("the testserver's request-state key, 32 bytes or more")
        .tools(tools![add, echo])
        .resources(resources![region])
        .prompts(prompts![greet])
        .skill(review))
}
