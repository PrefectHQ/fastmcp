//! The server the MCP conformance suite (`@modelcontextprotocol/conformance`)
//! runs against.  The suite calls tools, resources, and prompts by name, so
//! the names and texts here follow the suite's own example server.
//!
//! Everything is registered through the fastmcp public API.  A scenario that
//! 0.1.0 has no API for is listed in `conformance/expected-failures.yml` with
//! its reason, and has no handler here.
//!
//! It serves the transport `FASTMCP_TRANSPORT` selects and logs to standard
//! error, where `scripts/conformance.sh` reads the `listening on` line to
//! learn the port.

#![expect(
    deprecated,
    reason = "2026-07-28 deprecates sampling and roots, which the scenarios test"
)]

#[path = "server/tasks.rs"]
mod tasks;

use std::{collections::BTreeMap, time::Duration};

use fastmcp::{
    Context, Error, FastMCP, Json,
    completion::CompletionRequest,
    elicitation::{Elicitation, InputRequired},
    prompt, prompts,
    prompts::{Arguments, Message, Prompt, PromptError, PromptResult},
    protocol::{
        CacheScope, CreateMessageResult, ElicitRequest, ElicitRequestParams, ElicitResult,
        ElicitationSchema, InputRequest, ListRootsRequest, ListRootsResult, ResourceContents, Role,
    },
    resource, resources,
    skills::{Skill, SkillCatalogProvider, SkillError, SkillSource},
    tool, tools,
    tools::{Audio, Content, Image, Tool, ToolError, ToolResult},
};
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::{Value, json};

/// The suite's own fixtures: a 1x1 red PNG and a WAV file of silence.
const IMAGE_PNG: &[u8] = include_bytes!("../../testdata/image.png");
const AUDIO_WAV: &[u8] = include_bytes!("../../testdata/audio.wav");

/// A text resource block at `uri`.  `fastmcp::tools::File` puts its block
/// under `file:///`, and the suite checks for these `test://` URIs.
fn embedded_text(uri: &str, text: &str) -> Content {
    Content::resource(ResourceContents::text(text, uri).with_mime_type("text/plain"))
}

/// Tests simple text content response
#[tool]
fn test_simple_text() -> &'static str {
    "This is a simple text response for testing."
}

/// Tests that the server checks an `Mcp-Param-Region` header against the
/// argument it carries
#[tool]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro passes each argument by value"
)]
fn test_custom_header(#[schemars(extend("x-mcp-header" = "Region"))] region: String) -> String {
    format!("region: {region}")
}

/// Tests image content response
#[tool]
fn test_image_content() -> Image {
    Image::new(IMAGE_PNG, "image/png")
}

/// Tests audio content response
#[tool]
fn test_audio_content() -> Audio {
    Audio::new(AUDIO_WAV, "audio/wav")
}

/// Tests embedded resource content response
#[tool]
fn test_embedded_resource() -> Content {
    embedded_text("test://embedded-resource", "This is an embedded resource")
}

/// Tests response with multiple content types (text, image, resource)
#[tool]
fn test_multiple_content_types() -> ToolResult {
    ToolResult::new([
        Content::text("This is text content"),
        Image::new(IMAGE_PNG, "image/png").into(),
        embedded_text(
            "test://embedded-in-multiple",
            "This is an embedded resource",
        ),
    ])
}

/// Tests error response handling
#[tool]
fn test_error_handling() -> Result<String, ToolError> {
    Err(ToolError::new(
        "This tool intentionally returns an error for testing",
    ))
}

/// Tests tool that emits log messages during execution
#[tool]
async fn test_tool_with_logging(ctx: &Context) -> &'static str {
    ctx.info("Tool execution started").await;
    ctx.info("Tool processing data").await;
    ctx.info("Tool execution completed").await;
    "Tool with logging executed successfully"
}

/// Emits a log message, which the client receives only when it set a log
/// level
#[tool]
async fn test_logging_tool(ctx: &Context) -> &'static str {
    ctx.info("test_logging_tool executed").await;
    "Log attempted; the client receives it only when it asked for a log level."
}

/// Sends progress at 0, 50, and 100 of 100.
async fn send_progress(ctx: &Context) {
    for step in [0.0, 50.0, 100.0] {
        ctx.report_progress(step, Some(100.0), None).await;
    }
}

/// A tool that takes no arguments, for the tools the trigger hooks add.
#[derive(Deserialize, JsonSchema)]
struct NoArguments {}

/// Diagnostic hook of the stateless scenario: changes the tool list, so
/// that a client listening for tool changes gets a notification
#[tool]
fn test_trigger_tool_change(ctx: &Context) -> Result<&'static str, Error> {
    let added = Tool::new("test_changed_tool", |_: Context, _: NoArguments| async {
        "changed"
    });
    ctx.server()
        .add_tool(added.description("A tool that test_trigger_tool_change adds"))?;
    Ok("The tool list changed.")
}

/// Diagnostic hook of the stateless scenario: changes the prompt list, so
/// that a client listening for prompt changes gets a notification
#[tool]
fn test_trigger_prompt_change(ctx: &Context) -> Result<&'static str, Error> {
    let added = Prompt::new("test_changed_prompt", |_: Context, _: Arguments| async {
        vec![Message::user("changed")]
    });
    ctx.server()
        .add_prompt(added.description("A prompt that test_trigger_prompt_change adds"))?;
    Ok("The prompt list changed.")
}

/// Tests tool that reports progress notifications
#[tool]
async fn test_tool_with_progress(ctx: &Context) -> &'static str {
    send_progress(ctx).await;
    "Progress reported"
}

/// Streams progress notifications while a call is in flight
#[tool]
async fn test_streaming_elicitation(ctx: &Context) -> &'static str {
    send_progress(ctx).await;
    "Streamed progress notifications"
}

#[derive(Default, Deserialize, JsonSchema)]
struct NameForm {
    name: String,
}

#[derive(Default, Deserialize, JsonSchema)]
struct ContextForm {
    context: String,
}

#[derive(Default, Deserialize, JsonSchema)]
struct ColorForm {
    color: String,
}

#[derive(Deserialize, JsonSchema)]
struct ConfirmForm {
    #[expect(
        dead_code,
        reason = "the suite answers with it, but the tool reads only the action"
    )]
    #[serde(default)]
    ok: bool,
}

/// The value of an accepted answer, or an empty one when the user declined
/// or cancelled.
fn accepted<T: Default>(answer: Elicitation<T>) -> T {
    match answer {
        Elicitation::Accept(value) => value,
        Elicitation::Decline | Elicitation::Cancel => T::default(),
    }
}

/// Asks for the caller's name with an input-required result
#[tool]
fn test_input_required_result_elicitation(ctx: &Context) -> Result<String, ToolError> {
    let form = accepted(ctx.elicit::<NameForm>("user_name", "What is your name?")?);
    Ok(format!("Hello, {}!", form.name))
}

/// Asks for confirmation, and says whether the client confirmed.
fn confirm(ctx: &Context) -> Result<&'static str, ToolError> {
    Ok(
        match ctx.elicit::<ConfirmForm>("confirm", "Please confirm")? {
            Elicitation::Accept(_) => "state-ok: requestState received and confirmation accepted",
            Elicitation::Decline | Elicitation::Cancel => "not confirmed",
        },
    )
}

/// Asks for confirmation and carries request state between rounds
#[tool]
fn test_input_required_result_request_state(ctx: &Context) -> Result<&'static str, ToolError> {
    confirm(ctx)
}

/// Refuses a retry whose request state was changed
#[tool]
fn test_input_required_result_tampered_state(ctx: &Context) -> Result<&'static str, ToolError> {
    confirm(ctx)
}

/// Asks two questions in two rounds before it completes
#[tool]
fn test_input_required_result_multi_round(ctx: &Context) -> Result<String, ToolError> {
    let name = accepted(ctx.elicit::<NameForm>("step1", "Step 1: What is your name?")?);
    let color = accepted(ctx.elicit::<ColorForm>("step2", "Step 2: What is your favorite color?")?);
    Ok(format!(
        "Multi-round complete: {} likes {}",
        name.name, color.color
    ))
}

/// The sampling request the capability scenarios ask for.  MCP 2026-07-28
/// deprecates sampling, and the scenarios test it.
fn greeting() -> InputRequest {
    use fastmcp::protocol::{CreateMessageRequest, CreateMessageRequestParams, SamplingMessage};
    let messages = vec![SamplingMessage::user_text("Generate a short greeting")];
    let params = CreateMessageRequestParams::new(messages, 50);
    InputRequest::CreateMessage(CreateMessageRequest::new(params))
}

/// Ends the round by asking the client for each request.
fn ask(requests: impl IntoIterator<Item = (&'static str, InputRequest)>) -> ToolError {
    let requests = requests
        .into_iter()
        .map(|(key, request)| (key.to_owned(), request));
    ToolError::input_required(InputRequired::new(requests))
}

/// The sampling request of a prompt for a model.  MCP 2026-07-28 deprecates
/// sampling, and the scenarios test it.
fn sampling(text: &str, max_tokens: u32) -> InputRequest {
    use fastmcp::protocol::{CreateMessageRequest, CreateMessageRequestParams, SamplingMessage};
    let params =
        CreateMessageRequestParams::new(vec![SamplingMessage::user_text(text)], max_tokens);
    InputRequest::CreateMessage(CreateMessageRequest::new(params))
}

/// The text of a sampling answer, or its kind when it is not text.
fn sampled_text(answer: &CreateMessageResult) -> String {
    let content = answer.message.content.first();
    content.and_then(|block| block.as_text()).map_or_else(
        || "content that is not text".to_owned(),
        |text| text.text.clone(),
    )
}

/// The URIs of the roots the client answered with.
fn describe_roots(answer: &ListRootsResult) -> String {
    let uris: Vec<&str> = answer.roots.iter().map(|root| root.uri.as_str()).collect();
    format!("Roots: {} ({})", uris.len(), uris.join(", "))
}

/// Asks the client's model a question with an input-required result
#[tool]
fn test_input_required_result_sampling(ctx: &Context) -> Result<String, ToolError> {
    let Some(answer) = ctx.input_response::<CreateMessageResult>("capital_question") else {
        let question = sampling("What is the capital of France?", 100);
        return Err(ask([("capital_question", question)]));
    };
    Ok(format!("Sampling response: {}", sampled_text(&answer)))
}

/// Asks for the client's roots with an input-required result
#[tool]
fn test_input_required_result_list_roots(ctx: &Context) -> Result<String, ToolError> {
    let Some(answer) = ctx.input_response::<ListRootsResult>("client_roots") else {
        let roots = InputRequest::ListRoots(ListRootsRequest::default());
        return Err(ask([("client_roots", roots)]));
    };
    Ok(describe_roots(&answer))
}

/// Asks for an elicitation, a sampling result, and the roots in one round
#[tool]
fn test_input_required_result_multiple_inputs(ctx: &Context) -> Result<String, ToolError> {
    let name = ctx.input_response::<ElicitResult>("user_name");
    let greeting = ctx.input_response::<CreateMessageResult>("greeting");
    let roots = ctx.input_response::<ListRootsResult>("client_roots");
    let (Some(name), Some(greeting), Some(roots)) = (name, greeting, roots) else {
        let schema = ElicitationSchema::from_type::<NameForm>()?;
        let params = ElicitRequestParams::FormElicitationParams {
            meta: None,
            message: "What is your name?".to_owned(),
            requested_schema: schema,
        };
        return Err(ask([
            (
                "user_name",
                InputRequest::Elicitation(ElicitRequest::new(params)),
            ),
            ("greeting", sampling("Generate a greeting", 50)),
            (
                "client_roots",
                InputRequest::ListRoots(ListRootsRequest::default()),
            ),
        ]));
    };
    let who = name.content.as_ref().and_then(|form| form["name"].as_str());
    Ok(format!(
        "Received {} from {}: {}; {:?}",
        sampled_text(&greeting),
        who.unwrap_or_default(),
        describe_roots(&roots),
        name.action
    ))
}

/// Requires the sampling client capability; used to verify
/// `MissingRequiredClientCapabilityError` (-32021) (SEP-2575)
#[tool]
fn test_missing_capability(ctx: &Context) -> Result<&'static str, ToolError> {
    if ctx.client_capabilities().sampling.is_some() {
        return Ok("Client declared the sampling capability; tool executed.");
    }
    // fastmcp refuses to send this request to a client that did not
    // declare sampling, with the error the scenario expects.
    Err(ask([("greeting", greeting())]))
}

/// Asks only for the input the client declared capabilities for
#[tool]
fn test_input_required_result_capabilities(ctx: &Context) -> Result<&'static str, ToolError> {
    if ctx.request_state::<bool>().is_some() {
        return Ok("Capability-aware input requests fulfilled");
    }
    let capabilities = ctx.client_capabilities();
    let mut requests = Vec::new();
    if capabilities.elicitation.is_some() {
        let schema = ElicitationSchema::from_type::<NameForm>()?;
        let params = ElicitRequestParams::FormElicitationParams {
            meta: None,
            message: "What is your name?".to_owned(),
            requested_schema: schema,
        };
        requests.push((
            "user_name",
            InputRequest::Elicitation(ElicitRequest::new(params)),
        ));
    }
    if capabilities.sampling.is_some() {
        requests.push(("greeting", greeting()));
    }
    if requests.is_empty() {
        return Ok("No declared client capability supports an in-band input request");
    }
    ctx.set_request_state(&true)?;
    Err(ask(requests))
}

/// A static text resource for testing
#[resource("test://static-text", mime_type = "text/plain")]
fn static_text() -> &'static str {
    "This is the content of the static text resource."
}

/// A static binary resource (image) for testing
#[resource("test://static-binary", mime_type = "image/png")]
fn static_binary() -> Vec<u8> {
    IMAGE_PNG.to_vec()
}

/// A resource template with parameter substitution
#[resource("test://template/{id}/data", mime_type = "application/json")]
fn template_data(id: String) -> Json<Value> {
    let data = format!("Data for ID: {id}");
    Json(json!({
        "id": Value::String(id),
        "templateTest": true,
        "data": data,
    }))
}

/// Asks for context with an input-required result
#[prompt]
fn test_input_required_result_prompt(ctx: &Context) -> Result<String, PromptError> {
    let form = accepted(
        ctx.elicit::<ContextForm>("user_context", "Please provide context for the prompt")?,
    );
    Ok(format!("Context: {}", form.context))
}

/// A simple prompt without arguments
#[prompt(title = "Simple Test Prompt")]
fn test_simple_prompt() -> &'static str {
    "This is a simple prompt for testing."
}

/// A prompt with required arguments
#[prompt(title = "Prompt With Arguments")]
#[expect(
    clippy::needless_pass_by_value,
    reason = "prompt arguments are owned values, read from the request"
)]
fn test_prompt_with_arguments(
    /// First test argument
    arg1: String,
    /// Second test argument
    arg2: String,
) -> String {
    format!("Prompt with arguments: arg1='{arg1}', arg2='{arg2}'")
}

/// A prompt that includes image content
#[prompt(title = "Prompt With Image")]
fn test_prompt_with_image() -> Vec<Message> {
    vec![
        Message::new(Role::User, Image::new(IMAGE_PNG, "image/png").into()),
        Message::user("Please analyze the image above."),
    ]
}

/// The suite names this prompt's argument `resourceUri`, which is not a
/// snake-case Rust parameter name, so the prompt is built with
/// `Prompt::new` instead of `#[prompt]`.
fn test_prompt_with_embedded_resource() -> Prompt {
    Prompt::new(
        "test_prompt_with_embedded_resource",
        |_: Context, arguments: Arguments| async move {
            let uri: String = arguments.get("resourceUri")?;
            Ok::<_, PromptError>(PromptResult::new([
                Message::new(
                    Role::User,
                    embedded_text(&uri, "Embedded resource content for testing."),
                ),
                Message::user("Please process the embedded resource above."),
            ]))
        },
    )
    .title("Prompt With Embedded Resource")
    .description("A prompt that includes an embedded resource")
    .argument::<String>("resourceUri", Some("URI of the resource to embed"))
}

/// A skill with a file in a subdirectory, so the skills scenarios have an
/// entry to enumerate and read.
fn code_review_skill() -> Result<Skill, SkillError> {
    let skill = Skill::new(
        "code-review",
        "Review a change for bugs and unclear code.",
        "Read the diff, then check each changed function against the checklist.\n",
    )?;
    skill.file("references/checklist.md", "- Does it handle empty input?\n")
}

/// A skill that a provider serves below another path, so that the
/// directory scenario has a directory below a directory to list.
fn nested_skill_provider() -> impl SkillSource {
    SkillCatalogProvider::new(|_ctx| async {
        let nested = Skill::new(
            "conformance-nested",
            "A skill that a provider serves below another path.",
            "# Conformance nested\n",
        )?
        .file("scripts/run.md", "# Run\n")?;
        Ok(BTreeMap::from([(
            "team/conformance-nested".to_owned(),
            nested,
        )]))
    })
}

fn server() -> Result<FastMCP, Error> {
    Ok(FastMCP::new("mcp-conformance-test-server")
        .cache(Duration::from_secs(60), CacheScope::Public)
        .tools(tools![
            test_simple_text,
            test_custom_header,
            test_image_content,
            test_audio_content,
            test_embedded_resource,
            test_multiple_content_types,
            test_error_handling,
            test_tool_with_logging,
            test_logging_tool,
            test_tool_with_progress,
            test_trigger_tool_change,
            test_trigger_prompt_change,
            test_streaming_elicitation,
            test_input_required_result_elicitation,
            test_input_required_result_request_state,
            test_input_required_result_tampered_state,
            test_input_required_result_multi_round,
            test_input_required_result_sampling,
            test_input_required_result_list_roots,
            test_input_required_result_multiple_inputs,
            test_missing_capability,
            test_input_required_result_capabilities,
        ])
        .resources(resources![static_text, static_binary, template_data])
        .prompts(prompts![
            test_simple_prompt,
            test_prompt_with_image,
            test_input_required_result_prompt,
        ])
        .prompt(test_prompt_with_embedded_resource())
        .prompt(prompts::of::<test_prompt_with_arguments>().complete(
            "arg1",
            |_: Context, request: CompletionRequest| async move {
                vec![
                    format!("{}-one", request.value),
                    format!("{}-two", request.value),
                ]
            },
        ))
        .skill(code_review_skill()?)
        .skill_source(nested_skill_provider())
        .tools(tasks::tools())
        .extension(fastmcp_tasks::TasksExtension::new()))
}

#[tokio::main]
async fn main() -> Result<(), Error> {
    tracing_subscriber::fmt()
        .with_writer(std::io::stderr)
        .with_ansi(false)
        .init();
    server()?.run().await
}
