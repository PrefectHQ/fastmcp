//! `PromptsAsTools` and `ResourcesAsTools`, whose tools answer with the text
//! Python `FastMCP` 4.2.8's answer with.

use fastmcp::{
    Context, FastMCP,
    auth::{AuthCheck, AuthContext},
    client::{Client, ClientBuilder},
    elicitation::Elicitation,
    prompts::{Arguments, Message, Prompt, PromptError, PromptResult},
    protocol::{
        CallToolRequestParams, CallToolResult, ElicitRequestParams, ElicitResult, ElicitationAction,
    },
    resources::{Params, Resource, ResourceContent, ResourceResult},
    transforms::{PromptsAsTools, ResourcesAsTools},
};
use rstest::rstest;
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::{Value, json};

fn hidden() -> AuthCheck {
    AuthCheck::new(|_: &AuthContext<'_>| false)
}

fn greet() -> Prompt {
    Prompt::new("greet", |_: Context, arguments: Arguments| async move {
        let name: String = arguments.get("name")?;
        Ok::<_, PromptError>(format!("Hello {name}"))
    })
    .description("Greet someone.")
    .argument::<String>("name", None)
}

fn prompts() -> FastMCP {
    FastMCP::new("s")
        .prompt(greet())
        .prompt(Prompt::new("plain", |_: Context, _: Arguments| async {
            "plain"
        }))
        .prompt(Prompt::new("secret", |_: Context, _: Arguments| async { "secret" }).auth(hidden()))
        .add_transform(PromptsAsTools::new())
}

/// The structured result and the text block of a call, or its error text.
async fn called(server: &FastMCP, tool: &str, arguments: Value) -> Value {
    let client = Client::connect(server).await.unwrap();
    let result = client.call_tool_raw(tool, arguments).await;
    client.close().await.unwrap();
    outcome(&result.unwrap())
}

fn outcome(result: &CallToolResult) -> Value {
    let text = result
        .content
        .first()
        .map(|block| block.as_text().unwrap().text.clone());
    json!({
        "error": result.is_error,
        "text": text,
        "structured": result.structured_content,
        "meta": result.meta.as_ref().and_then(|meta| meta.get("fastmcp")),
    })
}

fn answer(text: &str) -> Value {
    json!({
        "error": false,
        "text": text,
        "structured": { "result": text },
        "meta": { "wrap_result": true },
    })
}

fn refusal(text: &str) -> Value {
    json!({ "error": true, "text": text, "structured": null, "meta": null })
}

#[tokio::test]
async fn the_prompt_tools_are_listed_as_python_lists_them() {
    // The server lists its tools by name, where Python lists them in the
    // order the transform adds them.
    let client = Client::connect(&prompts()).await.unwrap();
    let tools = client.list_tools().await.unwrap();
    client.close().await.unwrap();

    let string = json!({
        "properties": { "result": { "type": "string" } },
        "required": ["result"],
        "type": "object",
        "x-fastmcp-wrap-result": true,
    });
    assert_eq!(
        serde_json::to_value(tools).unwrap(),
        json!([
            {
                "name": "get_prompt",
                "title": "Get Prompt",
                "description": "Get a prompt by name with optional arguments.\n\nReturns the rendered prompt as JSON with a messages array.\nArguments should be provided as a dict mapping argument names\nto values.",
                "inputSchema": {
                    "type": "object",
                    "additionalProperties": false,
                    "properties": {
                        "name": { "description": "The name of the prompt to get", "type": "string" },
                        "arguments": {
                            "anyOf": [{ "additionalProperties": true, "type": "object" }, { "type": "null" }],
                            "default": null,
                            "description": "Optional arguments for the prompt",
                        },
                    },
                    "required": ["name"],
                },
                "outputSchema": string,
            },
            {
                "name": "list_prompts",
                "title": "List Prompts",
                "description": "List all available prompts.\n\nReturns JSON with prompt metadata including name, description,\nand optional arguments.",
                "inputSchema": { "type": "object", "additionalProperties": false, "properties": {} },
                "outputSchema": string,
            },
        ])
    );
}

#[rstest]
#[case::list(
    "list_prompts",
    json!({}),
    answer("[\n  {\n    \"name\": \"greet\",\n    \"description\": \"Greet someone.\",\n    \"arguments\": [\n      {\n        \"name\": \"name\",\n        \"description\": null,\n        \"required\": true\n      }\n    ]\n  },\n  {\n    \"name\": \"plain\",\n    \"description\": null,\n    \"arguments\": []\n  }\n]"),
)]
#[case::get(
    "get_prompt",
    json!({ "name": "greet", "arguments": { "name": "x" } }),
    answer("{\n  \"messages\": [\n    {\n      \"role\": \"user\",\n      \"content\": \"Hello x\"\n    }\n  ]\n}"),
)]
#[case::null_arguments(
    "get_prompt",
    json!({ "name": "plain", "arguments": null }),
    answer("{\n  \"messages\": [\n    {\n      \"role\": \"user\",\n      \"content\": \"plain\"\n    }\n  ]\n}"),
)]
#[case::unknown(
    "get_prompt",
    json!({ "name": "nope" }),
    refusal("Error calling tool 'get_prompt': Unknown prompt: 'nope'"),
)]
#[case::hidden(
    "get_prompt",
    json!({ "name": "secret" }),
    refusal("Error calling tool 'get_prompt': Unknown prompt: 'secret'"),
)]
#[case::missing_argument(
    "get_prompt",
    json!({ "name": "greet" }),
    refusal("invalid arguments: \"name\" is required"),
)]
#[case::bad_arguments(
    "get_prompt",
    json!({ "label": "greet" }),
    refusal("invalid arguments: unknown field `label`, expected `name` or `arguments`"),
)]
#[tokio::test]
async fn the_prompt_tools_answer_as_python_does(
    #[case] tool: &str,
    #[case] arguments: Value,
    #[case] expected: Value,
) {
    assert_eq!(called(&prompts(), tool, arguments).await, expected);
}

#[tokio::test]
async fn a_prompt_with_other_content_is_written_as_its_json() {
    let image = Prompt::new("image", |_: Context, _: Arguments| async {
        let content = fastmcp::protocol::ContentBlock::image("aGk=", "image/png");
        PromptResult::new([Message::new(fastmcp::protocol::Role::Assistant, content)])
    });
    let server = FastMCP::new("s")
        .prompt(image)
        .add_transform(PromptsAsTools::new());

    let outcome = called(&server, "get_prompt", json!({ "name": "image" })).await;

    assert_eq!(
        outcome["text"],
        "{\n  \"messages\": [\n    {\n      \"role\": \"assistant\",\n      \"content\": {\n        \"data\": \"aGk=\",\n        \"mimeType\": \"image/png\",\n        \"type\": \"image\"\n      }\n    }\n  ]\n}"
    );
}

#[derive(Deserialize, JsonSchema)]
struct Name {
    name: String,
}

/// A client that answers every form with the name Ada.
fn ada() -> ClientBuilder {
    Client::builder().on_elicitation(|request| {
        let answered = matches!(request, ElicitRequestParams::FormElicitationParams { .. });
        let result =
            ElicitResult::new(ElicitationAction::Accept).with_content(json!({ "name": "Ada" }));
        async move {
            assert!(answered);
            result
        }
    })
}

#[tokio::test]
async fn the_tools_pass_a_request_for_input_on_to_the_client() {
    let asking = Prompt::new("asking", |ctx: Context, _: Arguments| async move {
        let Elicitation::Accept(Name { name }) = ctx.elicit::<Name>("name", "Who?")? else {
            return Ok::<_, PromptError>("nobody".to_owned());
        };
        Ok(format!("Hello, {name}."))
    });
    let reading = Resource::new("data://asking", |ctx: Context, _: Params| async move {
        let Elicitation::Accept(Name { name }) = ctx.elicit::<Name>("name", "Who?")? else {
            return Ok::<_, fastmcp::resources::ResourceError>("nobody".to_owned());
        };
        Ok(format!("Read by {name}."))
    })
    .unwrap();
    let server = FastMCP::new("s")
        .prompt(asking)
        .resource(reading)
        .add_transform(fastmcp::providers::Namespace::new("lib"))
        .add_transform(PromptsAsTools::new())
        .add_transform(ResourcesAsTools::new());
    let client = ada().connect(&server).await.unwrap();

    let got = client
        .call_tool("get_prompt", json!({ "name": "lib_asking" }))
        .await;
    let read = client
        .call_tool("read_resource", json!({ "uri": "data://lib/asking" }))
        .await;
    client.close().await.unwrap();

    assert_eq!(
        (got.unwrap().text().unwrap().to_owned(), read.unwrap().text().unwrap().to_owned()),
        (
            "{\n  \"messages\": [\n    {\n      \"role\": \"user\",\n      \"content\": \"Hello, Ada.\"\n    }\n  ]\n}".to_owned(),
            "Read by Ada.".to_owned()
        )
    );
}

fn resources() -> FastMCP {
    let text = |uri: &str, reply: &'static str| {
        Resource::new(uri, move |_: Context, _: Params| async move { reply }).unwrap()
    };
    FastMCP::new("s")
        .resource(text("docs://readme", "Read me.").description("The readme é."))
        .resource(text("docs://secret", "secret").auth(hidden()))
        .resource(
            Resource::new("docs://bytes", |_: Context, _: Params| async {
                ResourceResult::new([ResourceContent::blob(b"hi".to_vec())])
            })
            .unwrap()
            .mime_type("application/octet-stream"),
        )
        .resource(
            Resource::new("docs://both", |_: Context, _: Params| async {
                ResourceResult::new([
                    ResourceContent::text("one").mime_type("text/plain"),
                    ResourceContent::blob(b"hi".to_vec()),
                ])
            })
            .unwrap(),
        )
        .resource(
            Resource::new("docs://{x}/page", |_: Context, params: Params| async move {
                format!("page {}", params.get("x").unwrap())
            })
            .unwrap()
            .name("page"),
        )
        .add_transform(ResourcesAsTools::new())
}

#[tokio::test]
async fn the_resource_tools_are_listed_read_only() {
    let client = Client::connect(&resources()).await.unwrap();
    let tools = client.list_tools().await.unwrap();
    client.close().await.unwrap();

    let listed: Vec<_> = tools
        .iter()
        .map(|tool| {
            let tool = serde_json::to_value(tool).unwrap();
            json!([
                tool["name"],
                tool["title"],
                tool["annotations"],
                tool["inputSchema"]
            ])
        })
        .collect();
    assert_eq!(
        listed,
        [
            json!(["list_resources", "List Resources", { "readOnlyHint": true }, { "type": "object", "additionalProperties": false, "properties": {} }]),
            json!(["read_resource", "Read Resource", { "readOnlyHint": true }, {
                "type": "object",
                "additionalProperties": false,
                "properties": { "uri": { "description": "The URI of the resource to read", "type": "string" } },
                "required": ["uri"],
            }]),
        ]
    );
}

#[rstest]
#[case::list(
    "list_resources",
    json!({}),
    answer("[\n  {\n    \"uri\": \"docs://readme\",\n    \"name\": \"docs://readme\",\n    \"description\": \"The readme \\u00e9.\",\n    \"mime_type\": \"text/plain\"\n  },\n  {\n    \"uri\": \"docs://bytes\",\n    \"name\": \"docs://bytes\",\n    \"description\": null,\n    \"mime_type\": \"application/octet-stream\"\n  },\n  {\n    \"uri\": \"docs://both\",\n    \"name\": \"docs://both\",\n    \"description\": null,\n    \"mime_type\": null\n  },\n  {\n    \"uri_template\": \"docs://{x}/page\",\n    \"name\": \"page\",\n    \"description\": null\n  }\n]"),
)]
#[case::text("read_resource", json!({ "uri": "docs://readme" }), answer("Read me."))]
#[case::template("read_resource", json!({ "uri": "docs://a/page" }), answer("page a"))]
#[case::bytes("read_resource", json!({ "uri": "docs://bytes" }), answer("aGk="))]
#[case::several(
    "read_resource",
    json!({ "uri": "docs://both" }),
    answer(r#"[{"content": "one", "mime_type": "text/plain"}, {"content": "aGk=", "mime_type": "application/octet-stream"}]"#),
)]
#[case::unknown(
    "read_resource",
    json!({ "uri": "docs://nope" }),
    refusal("Error calling tool 'read_resource': Unknown resource: 'docs://nope'"),
)]
#[case::hidden(
    "read_resource",
    json!({ "uri": "docs://secret" }),
    refusal("Error calling tool 'read_resource': Unknown resource: 'docs://secret'"),
)]
#[tokio::test]
async fn the_resource_tools_answer_as_python_does(
    #[case] tool: &str,
    #[case] arguments: Value,
    #[case] expected: Value,
) {
    assert_eq!(called(&resources(), tool, arguments).await, expected);
}

#[rstest]
#[case::prompt("get_prompt", json!({ "name": "boom" }), "Error rendering prompt 'boom'")]
#[case::resource("read_resource", json!({ "uri": "data://boom" }), "Error reading resource 'data://boom'")]
#[tokio::test]
async fn an_unexpected_failure_is_masked_when_the_server_masks(
    #[case] tool: &str,
    #[case] arguments: Value,
    #[case] text: &str,
) {
    let failing = |_: Context, _: Arguments| async {
        Err::<String, _>(PromptError::from(std::io::Error::other("disk on fire")))
    };
    let reading = |_: Context, _: Params| async {
        Err::<String, _>(fastmcp::resources::ResourceError::from(
            std::io::Error::other("disk on fire"),
        ))
    };
    let server = FastMCP::new("s")
        .mask_error_details(true)
        .prompt(Prompt::new("boom", failing))
        .resource(Resource::new("data://boom", reading).unwrap())
        .add_transform(PromptsAsTools::new())
        .add_transform(ResourcesAsTools::new());

    assert_eq!(called(&server, tool, arguments).await, refusal(text));
}

#[tokio::test]
async fn a_prompt_that_calls_its_own_tool_stops_at_the_nesting_limit() {
    use std::sync::{
        Arc,
        atomic::{AtomicUsize, Ordering},
    };

    let calls = Arc::new(AtomicUsize::new(0));
    let seen = Arc::clone(&calls);
    let again = Prompt::new("again", move |ctx: Context, _: Arguments| {
        seen.fetch_add(1, Ordering::Relaxed);
        async move {
            tokio::task::yield_now().await;
            let params = CallToolRequestParams::new("get_prompt")
                .with_arguments(serde_json::from_value(json!({ "name": "again" })).unwrap());
            let called = ctx.server().call_tool(params, ctx.clone()).await;
            let limit = "in-process calls nest too deeply (more than 32)";
            assert!(format!("{called:?}").contains(limit));
            Ok::<_, PromptError>(limit)
        }
    });
    let server = FastMCP::new("s")
        .prompt(again)
        .add_transform(PromptsAsTools::new());

    let outcome = called(&server, "get_prompt", json!({ "name": "again" })).await;
    assert_eq!(calls.load(Ordering::Relaxed), 32);
    assert!(
        outcome["text"]
            .as_str()
            .unwrap()
            .contains("in-process calls nest too deeply (more than 32)"),
        "{outcome}"
    );
}

#[tokio::test]
async fn a_search_proxy_forwards_input_requests_through_a_namespace() {
    let tool = fastmcp::tools::Tool::new(
        "greet",
        |ctx: Context, _: fastmcp::protocol::JsonObject| async move {
            let answer = ctx.elicit::<Name>("name", "Who?")?;
            Ok::<_, fastmcp::tools::ToolError>(match answer {
                Elicitation::Accept(Name { name }) => name,
                Elicitation::Decline | Elicitation::Cancel => String::new(),
            })
        },
    );
    let server = FastMCP::new("s")
        .tool(tool)
        .add_transform(fastmcp::providers::Namespace::new("lib"))
        .add_transform(fastmcp::transforms::RegexSearch::default());
    let client = ada().connect(&server).await.unwrap();
    let result = client
        .call_tool("call_tool", json!({"name":"lib_greet"}))
        .await
        .unwrap();
    client.close().await.unwrap();
    assert_eq!(result.text().unwrap(), "Ada");
}

#[tokio::test]
async fn a_masked_unknown_prompt_does_not_reveal_the_name() {
    let server = prompts().mask_error_details(true);
    let result = called(&server, "get_prompt", json!({"name": "secret"})).await;

    assert_eq!(result, refusal("Error calling tool 'get_prompt'"));
}

#[tokio::test]
async fn ordinary_tools_survive_the_prompt_transform() {
    let server = prompts().tool(super::echo("hello"));
    let result = called(&server, "hello", json!({})).await;

    assert_eq!(result["text"], "hello");
}

#[tokio::test]
async fn masked_errors_name_the_synthetic_tool_the_client_called() {
    let server = prompts()
        .mask_error_details(true)
        .add_transform(fastmcp::providers::Namespace::new("ns"));
    let result = called(&server, "ns_get_prompt", json!({"name":"missing"})).await;

    assert_eq!(result, refusal("Error calling tool 'ns_get_prompt'"));
}

#[tokio::test]
async fn the_adapter_tools_cannot_reach_disabled_components() {
    use fastmcp::visibility::Match;

    let prompts = prompts().disable(Match::default().names(["plain"]));
    let resources = resources().disable(Match::default().names(["docs://readme"]));

    let prompt = called(&prompts, "get_prompt", json!({"name":"plain"})).await;
    let file = called(&resources, "read_resource", json!({"uri":"docs://readme"})).await;

    assert_eq!(
        prompt,
        refusal("Error calling tool 'get_prompt': Unknown prompt: 'plain'")
    );
    assert_eq!(
        file,
        refusal("Error calling tool 'read_resource': Unknown resource: 'docs://readme'")
    );
}
