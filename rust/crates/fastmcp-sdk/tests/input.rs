//! Input requests beyond a tool's form: prompts and resources that ask,
//! titled choices, URL requests, sampling and roots answers, and the checks
//! on what a client answers.

#![expect(
    deprecated,
    reason = "2026-07-28 deprecates sampling and roots, which these tests answer"
)]
#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::sync::{Arc, Mutex};

use fastmcp::{
    Context, FastMCP,
    client::{Client, ClientBuilder, ClientError},
    elicitation::{Choice, Elicitation, InputRequired},
    prompts::{Arguments, Message, Prompt, PromptError, PromptResult},
    protocol::{
        CreateMessageRequest, CreateMessageRequestParams, CreateMessageResult, ElicitRequestParams,
        ElicitResult, ElicitationAction, InputRequest, ListRootsRequest, ListRootsResult, Root,
        SamplingMessage,
    },
    resources::{Params, Resource, ResourceError},
    tools::{Tool, ToolError},
};
use rstest::rstest;
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::{Value, json};

#[derive(Deserialize, JsonSchema)]
struct Empty {}

#[derive(Deserialize, JsonSchema, Debug, PartialEq)]
struct Name {
    name: String,
}

/// A client that answers each form with `content`, and records the form's
/// schema.
fn recording(content: Value) -> (ClientBuilder, Arc<Mutex<Vec<Value>>>) {
    let seen = Arc::new(Mutex::new(Vec::new()));
    let log = Arc::clone(&seen);
    let builder = Client::builder().on_elicitation(move |request| {
        if let ElicitRequestParams::FormElicitationParams {
            requested_schema, ..
        } = &request
        {
            log.lock()
                .unwrap()
                .push(serde_json::to_value(requested_schema).unwrap());
        }
        let result = ElicitResult::new(ElicitationAction::Accept).with_content(content.clone());
        async move { result }
    });
    (builder, seen)
}

/// A client that answers each form with `content`.
fn answering(content: Value) -> ClientBuilder {
    recording(content).0
}

/// The text of calling the tool `ask` on a server with `tool`, from a
/// client built by `builder`.
async fn ask(tool: Tool, builder: ClientBuilder) -> Result<String, ClientError> {
    let client = builder.connect(&FastMCP::new("s").tool(tool)).await?;
    let result = client.call_tool("ask", json!({})).await;
    client.close().await.unwrap();
    Ok(result?.text().unwrap().to_owned())
}

fn tool<F>(handler: F) -> Tool
where
    F: Fn(&Context) -> Result<String, ToolError> + Send + Sync + 'static,
{
    let handler = Arc::new(handler);
    Tool::new("ask", move |ctx: Context, _: Empty| {
        let handler = Arc::clone(&handler);
        async move { handler(&ctx) }
    })
}

#[tokio::test]
async fn a_prompt_asks_for_input() {
    let prompt = Prompt::new("greet", |ctx: Context, _: Arguments| async move {
        let message = match ctx.elicit::<Name>("name", "Who?")? {
            Elicitation::Accept(Name { name }) => format!("Hello, {name}."),
            Elicitation::Decline | Elicitation::Cancel => "Hello, stranger.".to_owned(),
        };
        Ok::<_, PromptError>(PromptResult::new([Message::user(message)]))
    });
    let client = answering(json!({ "name": "Ada" }))
        .connect(&FastMCP::new("s").prompt(prompt))
        .await
        .unwrap();

    let result = client.get_prompt("greet", json!({})).await.unwrap();

    assert_eq!(
        serde_json::to_value(result.messages).unwrap()[0]["content"]["text"],
        "Hello, Ada."
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_resource_asks_for_input() {
    let resource = Resource::new("note://{id}", |ctx: Context, params: Params| async move {
        let id: String = params.parse("id")?;
        let Elicitation::Accept(Name { name }) = ctx.elicit::<Name>("name", "Who?")? else {
            return Ok::<_, ResourceError>("for nobody".to_owned());
        };
        Ok(format!("note {id} for {name}"))
    })
    .unwrap();
    let client = answering(json!({ "name": "Ada" }))
        .connect(&FastMCP::new("s").resource(resource))
        .await
        .unwrap();

    let result = client.read_resource("note://7").await.unwrap();

    assert_eq!(
        serde_json::to_value(result.contents).unwrap()[0]["text"],
        "note 7 for Ada"
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_prompt_without_the_capability_fails_with_missing_capability() {
    let prompt = Prompt::new("greet", |ctx: Context, _: Arguments| async move {
        ctx.elicit::<Name>("name", "Who?")?;
        Ok::<_, PromptError>("never")
    });
    let client = Client::connect(&FastMCP::new("s").prompt(prompt))
        .await
        .unwrap();

    let error = client.get_prompt("greet", json!({})).await.unwrap_err();

    assert!(error.to_string().contains("-32021"), "{error}");
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_tool_reads_a_sampling_answer() {
    let sample = tool(|ctx| {
        let Some(answer) = ctx.input_response::<CreateMessageResult>("capital") else {
            let params =
                CreateMessageRequestParams::new(vec![SamplingMessage::user_text("Capital?")], 20);
            let request = InputRequest::CreateMessage(CreateMessageRequest::new(params));
            let requests = [("capital".to_owned(), request)];
            return Err(ToolError::input_required(InputRequired::new(requests)));
        };
        let text = answer.message.content.first().unwrap().as_text().unwrap();
        Ok(format!("{} said {}", answer.model, text.text))
    });
    let builder = Client::builder().on_sampling(|_| async {
        Ok(CreateMessageResult::new(
            SamplingMessage::assistant_text("Paris"),
            "m1".to_owned(),
        ))
    });

    let text = ask(sample, builder).await.unwrap();

    assert_eq!(text, "m1 said Paris");
}

#[tokio::test]
async fn a_tool_reads_a_roots_answer() {
    let roots = tool(|ctx| {
        let Some(answer) = ctx.input_response::<ListRootsResult>("roots") else {
            let request = InputRequest::ListRoots(ListRootsRequest::default());
            let requests = [("roots".to_owned(), request)];
            return Err(ToolError::input_required(InputRequired::new(requests)));
        };
        let uris: Vec<_> = answer.roots.iter().map(|root| root.uri.as_str()).collect();
        Ok(uris.join(","))
    });
    let builder = Client::builder().roots([Root::new("file:///a"), Root::new("file:///b")]);

    let text = ask(roots, builder).await.unwrap();

    assert_eq!(text, "file:///a,file:///b");
}

#[tokio::test]
async fn an_answer_of_another_kind_is_not_the_answer() {
    let mixed = tool(|ctx| {
        let roots = ctx.input_response::<ListRootsResult>("name");
        let name = ctx.elicit::<Name>("name", "Who?")?;
        Ok(format!("{} {name:?}", roots.is_some()))
    });

    let text = ask(mixed, answering(json!({ "name": "Ada" })))
        .await
        .unwrap();

    assert_eq!(text, "false Accept(Name { name: \"Ada\" })");
}

#[tokio::test]
async fn a_titled_choice_shows_titles_and_returns_the_value() {
    let pick = tool(|ctx| {
        let choices = [Choice::titled("stg", "Staging"), Choice::new("prd")];
        let answer = ctx.elicit_choice("env", "Where?", choices)?;
        Ok(format!("{answer:?}"))
    });
    let (builder, seen) = recording(json!({ "value": "stg" }));

    let text = ask(pick, builder).await.unwrap();

    assert_eq!(
        (text, seen.lock().unwrap().clone()),
        (
            "Accept(\"stg\")".to_owned(),
            vec![json!({
                "type": "object",
                "properties": { "value": {
                    "type": "string",
                    "oneOf": [
                        { "const": "stg", "title": "Staging" },
                        { "const": "prd", "title": "prd" },
                    ],
                } },
                "required": ["value"],
            })]
        )
    );
}

#[tokio::test]
async fn several_choices_make_a_multi_select() {
    let pick = tool(|ctx| {
        let choices = [Choice::titled("api", "API"), Choice::new("ui")];
        let answer = ctx.elicit_choices("areas", "Which?", choices)?;
        Ok(format!("{answer:?}"))
    });
    let (builder, seen) = recording(json!({ "value": ["ui", "api"] }));

    let text = ask(pick, builder).await.unwrap();

    assert_eq!(
        (text, seen.lock().unwrap()[0]["properties"]["value"].clone()),
        (
            "Accept([\"ui\", \"api\"])".to_owned(),
            json!({
                "type": "array",
                "items": { "anyOf": [
                    { "const": "api", "title": "API" },
                    { "const": "ui", "title": "ui" },
                ] },
            })
        )
    );
}

#[rstest]
#[case::none(vec![], "a choice question needs at least one choice")]
#[case::empty_value(vec![Choice::new("")], "a choice has an empty value")]
#[case::repeated(
    vec![Choice::new("a"), Choice::titled("a", "Again")],
    "the choice \"a\" is listed twice"
)]
#[tokio::test]
async fn a_list_of_choices_that_cannot_be_a_form_is_a_tool_error(
    #[case] choices: Vec<Choice>,
    #[case] message: &str,
) {
    let single = {
        let choices = choices.clone();
        tool(move |ctx| {
            ctx.elicit_choice("c", "?", choices.clone())?;
            Ok(String::new())
        })
    };
    let multiple = tool(move |ctx| {
        ctx.elicit_choices("c", "?", choices.clone())?;
        Ok(String::new())
    });

    let from_single = ask(single, answering(json!({}))).await.unwrap_err();
    let from_multiple = ask(multiple, answering(json!({}))).await.unwrap_err();

    assert_eq!(
        (from_single.to_string(), from_multiple.to_string()),
        (message.to_owned(), message.to_owned())
    );
}

#[rstest]
#[case::in_the_list(json!({ "value": "other" }))]
#[case::a_title(json!({ "value": "Staging" }))]
#[case::not_a_string(json!({ "value": 1 }))]
#[case::missing(json!({}))]
#[tokio::test]
async fn an_answer_outside_the_choices_is_refused(#[case] answer: Value) {
    let pick = tool(|ctx| {
        ctx.elicit_choice("env", "Where?", [Choice::titled("stg", "Staging")])?;
        Ok(String::new())
    });

    let error = ask(pick, answering(answer)).await.unwrap_err();

    assert!(
        error
            .to_string()
            .starts_with("the client's answer breaks the form: "),
        "{error}"
    );
}

#[tokio::test]
async fn a_multi_select_answer_with_an_unlisted_item_is_refused() {
    let pick = tool(|ctx| {
        ctx.elicit_choices("env", "Where?", [Choice::new("stg")])?;
        Ok(String::new())
    });

    let error = ask(pick, answering(json!({ "value": ["stg", "prd"] })))
        .await
        .unwrap_err();

    assert!(
        error.to_string().ends_with(
            "the field `value` has an item that is not one of the choices the form listed"
        ),
        "{error}"
    );
}

#[tokio::test]
async fn one_value_is_asked_for_in_a_form_with_one_field() {
    let confirm = tool(|ctx| {
        let answer = ctx.elicit_value::<bool>("sure", "Sure?")?;
        Ok(format!("{answer:?}"))
    });
    let (builder, seen) = recording(json!({ "value": true }));

    let text = ask(confirm, builder).await.unwrap();

    assert_eq!(
        (text, seen.lock().unwrap()[0]["properties"].clone()),
        (
            "Accept(true)".to_owned(),
            json!({ "value": { "type": "boolean" } })
        )
    );
}

#[derive(Deserialize, JsonSchema, Debug)]
enum Priority {
    #[schemars(title = "Low priority")]
    Low,
    #[schemars(title = "High priority")]
    High,
}

#[derive(Deserialize, JsonSchema, Debug)]
#[expect(dead_code, reason = "the fields exist for the form they make")]
struct Ticket {
    #[schemars(length(min = 3, max = 80))]
    title: String,
    #[schemars(email)]
    contact: String,
    priority: Priority,
    #[schemars(length(min = 1, max = 2))]
    areas: Vec<Priority>,
    #[schemars(range(min = 1, max = 5))]
    severity: Option<u8>,
}

#[tokio::test]
async fn a_typed_form_has_titles_limits_and_multi_select() {
    let ticket = tool(|ctx| {
        let answer = ctx.elicit::<Ticket>("ticket", "Describe it")?;
        Ok(format!("{answer:?}"))
    });
    let content = json!({
        "title": "Login fails", "contact": "ada@example.com",
        "priority": "High", "areas": ["Low"], "severity": 2,
    });
    let (builder, seen) = recording(content);

    let text = ask(ticket, builder).await.unwrap();

    let form = seen.lock().unwrap()[0].clone();
    assert_eq!(
        (text, form["properties"].clone(), form["required"].clone()),
        (
            "Accept(Ticket { title: \"Login fails\", contact: \"ada@example.com\", priority: High, areas: [Low], severity: Some(2) })".to_owned(),
            json!({
                "title": { "type": "string", "minLength": 3, "maxLength": 80 },
                "contact": { "type": "string", "format": "email" },
                "priority": { "type": "string", "oneOf": [
                    { "const": "Low", "title": "Low priority" },
                    { "const": "High", "title": "High priority" },
                ] },
                "areas": {
                    "type": "array", "minItems": 1, "maxItems": 2,
                    "items": { "anyOf": [
                        { "const": "Low", "title": "Low priority" },
                        { "const": "High", "title": "High priority" },
                    ] },
                },
                "severity": { "type": "integer", "minimum": 1, "maximum": 5 },
            }),
            json!(["title", "contact", "priority", "areas"]),
        )
    );
}

#[rstest]
#[case::too_short(json!({ "title": "ab" }), "`title` is shorter than 3 characters")]
#[case::too_long(json!({ "title": "x".repeat(81) }), "`title` is longer than 80 characters")]
#[case::not_listed(json!({ "priority": "Urgent" }), "`priority` is not one of the choices")]
#[case::too_few(json!({ "areas": [] }), "`areas` has fewer than 1 items")]
#[case::too_many(json!({ "areas": ["Low", "High", "Low"] }), "`areas` has more than 2 items")]
#[case::unlisted_item(json!({ "areas": ["Urgent"] }), "`areas` has an item that is not")]
#[case::below(json!({ "severity": 0 }), "`severity` is below the minimum 1")]
#[case::above(json!({ "severity": 6 }), "`severity` is above the maximum 5")]
#[case::fraction(json!({ "severity": 2.5 }), "`severity` is not an integer")]
#[case::not_a_number(json!({ "severity": "2" }), "`severity` is not an integer")]
#[case::not_a_string(json!({ "title": 5 }), "`title` is not a string")]
#[case::not_a_list(json!({ "areas": "Low" }), "`areas` is not a list")]
#[case::null(json!({ "contact": null }), "`contact` is not a string")]
#[case::not_an_email(json!({ "contact": "not an email" }), "`contact` is not a valid email")]
#[tokio::test]
async fn an_answer_that_breaks_a_limit_is_refused(#[case] changes: Value, #[case] problem: &str) {
    let ticket = tool(|ctx| {
        ctx.elicit::<Ticket>("ticket", "Describe it")?;
        Ok(String::new())
    });
    let mut content = json!({
        "title": "Login fails", "contact": "ada@example.com",
        "priority": "High", "areas": ["Low"], "severity": 2,
    });
    content
        .as_object_mut()
        .unwrap()
        .extend(changes.as_object().unwrap().clone());

    let error = ask(ticket, answering(content)).await.unwrap_err();

    assert!(error.to_string().contains(problem), "{error}");
}

#[tokio::test]
async fn an_answer_missing_a_required_field_is_refused() {
    let ticket = tool(|ctx| {
        ctx.elicit::<Ticket>("ticket", "Describe it")?;
        Ok(String::new())
    });

    let error = ask(ticket, answering(json!({ "title": "Login fails" })))
        .await
        .unwrap_err();

    assert!(
        error
            .to_string()
            .ends_with("the field `contact` is missing"),
        "{error}"
    );
}

#[tokio::test]
async fn an_answer_that_is_not_an_object_is_refused() {
    let confirm = tool(|ctx| {
        ctx.elicit_value::<bool>("sure", "Sure?")?;
        Ok(String::new())
    });

    let error = ask(confirm, answering(json!(true))).await.unwrap_err();

    assert!(
        error.to_string().ends_with("the answer is not an object"),
        "{error}"
    );
}

#[derive(Deserialize, JsonSchema)]
#[expect(dead_code, reason = "the field exists for the form it makes")]
struct Identified {
    #[schemars(extend("format" = "uuid"))]
    id: String,
}

#[derive(Deserialize, JsonSchema)]
#[expect(dead_code, reason = "the field exists for the form it makes")]
struct Inverted {
    #[schemars(length(min = 9, max = 3))]
    code: String,
}

#[derive(Deserialize, JsonSchema)]
#[expect(dead_code, reason = "the field exists for the form it makes")]
struct Backwards {
    #[schemars(range(min = 9, max = 3))]
    count: u32,
}

#[derive(Deserialize, JsonSchema)]
#[expect(dead_code, reason = "the field exists for the form it makes")]
struct Reversed {
    #[schemars(length(min = 4, max = 1))]
    picks: Vec<Priority>,
}

#[derive(Deserialize, JsonSchema)]
#[expect(dead_code, reason = "the field exists for the form it makes")]
struct Wrapper {
    inner: Identified,
}

#[rstest]
#[case::nested(
    tool(|ctx| { ctx.elicit::<Wrapper>("f", "?")?; Ok(String::new()) }),
    "its field `inner` is not one of the strings, numbers, booleans, or enums of strings that a form accepts"
)]
#[case::not_a_struct(
    tool(|ctx| { ctx.elicit::<bool>("f", "?")?; Ok(String::new()) }),
    "a form is a struct whose fields are strings, numbers, booleans, or enums of strings"
)]
#[case::format(
    tool(|ctx| { ctx.elicit::<Identified>("f", "?")?; Ok(String::new()) }),
    "its field `id` has the format \"uuid\", which a form does not allow (email, uri, date, and date-time are the only ones)"
)]
#[case::length(
    tool(|ctx| { ctx.elicit::<Inverted>("f", "?")?; Ok(String::new()) }),
    "its field `code` has minLength 9 above maxLength 3"
)]
#[case::range(
    tool(|ctx| { ctx.elicit::<Backwards>("f", "?")?; Ok(String::new()) }),
    "its field `count` has minimum 9 above maximum 3"
)]
#[case::items(
    tool(|ctx| { ctx.elicit::<Reversed>("f", "?")?; Ok(String::new()) }),
    "its field `picks` has minItems 4 above maxItems 1"
)]
#[tokio::test]
async fn a_form_a_client_would_reject_is_refused_when_it_is_built(
    #[case] tool: Tool,
    #[case] reason: &str,
) {
    let error = ask(tool, answering(json!({}))).await.unwrap_err();

    assert!(error.to_string().ends_with(reason), "{error}");
}

fn url_tool(url: &'static str) -> Tool {
    tool(move |ctx| {
        let answer = ctx.elicit_url("consent", "Connect your calendar.", url)?;
        Ok(format!("{answer:?}"))
    })
}

fn opening(action: ElicitationAction) -> ClientBuilder {
    Client::builder().on_url_elicitation(move |request| {
        let ElicitRequestParams::UrlElicitationParams { url, message, .. } = request else {
            unreachable!("the server asked for a form")
        };
        assert_eq!(
            (url.as_str(), message.as_str()),
            ("https://example.com/consent", "Connect your calendar.")
        );
        let result = ElicitResult::new(action.clone());
        async move { result }
    })
}

#[rstest]
#[case::accept(ElicitationAction::Accept, "Accept(())")]
#[case::decline(ElicitationAction::Decline, "Decline")]
#[case::cancel(ElicitationAction::Cancel, "Cancel")]
#[tokio::test]
async fn a_url_request_returns_what_the_user_did(
    #[case] action: ElicitationAction,
    #[case] text: &str,
) {
    let answer = ask(url_tool("https://example.com/consent"), opening(action))
        .await
        .unwrap();

    assert_eq!(answer, text);
}

#[tokio::test]
async fn a_url_request_needs_the_url_capability() {
    let error = ask(
        url_tool("https://example.com/consent"),
        answering(json!({})),
    )
    .await
    .unwrap_err();

    assert!(error.to_string().contains("-32021"), "{error}");
}

#[rstest]
#[case::credentials("https://user:secret@example.com/")]
#[case::password_only("https://:secret@example.com/")]
#[case::ftp("ftp://example.com/file")]
#[case::javascript("javascript:alert(1)")]
#[case::file("file:///etc/passwd")]
#[case::relative("/consent")]
#[case::no_scheme("example.com/consent")]
#[case::no_host("https:///consent")]
#[case::empty_host_with_port("https://:8080/consent")]
#[case::space("https://example.com/a b")]
#[case::bad_port("https://example.com:abc/")]
#[case::port_out_of_range("https://example.com:99999/")]
#[case::unclosed_ipv6("https://[::1/")]
#[case::backslash_in_host("https://evil.com\\.example.com/")]
#[tokio::test]
async fn a_url_that_is_not_safe_to_send_is_refused(#[case] url: &'static str) {
    let error = ask(url_tool(url), opening(ElicitationAction::Accept))
        .await
        .unwrap_err();

    assert_eq!(
        error.to_string(),
        format!("elicit_url needs an absolute http or https URL without credentials, not {url:?}")
    );
}

#[rstest]
#[case::http("http://example.com/consent")]
#[case::upper_case("HTTPS://example.com:8443/consent?x=1#top")]
#[case::ipv6("https://[::1]:8080/")]
#[tokio::test]
async fn a_web_url_is_sent(#[case] url: &'static str) {
    let seen = Arc::new(Mutex::new(String::new()));
    let log = Arc::clone(&seen);
    let builder = Client::builder().on_url_elicitation(move |request| {
        if let ElicitRequestParams::UrlElicitationParams { url, .. } = request {
            url.clone_into(&mut log.lock().unwrap());
        }
        async { ElicitResult::new(ElicitationAction::Accept) }
    });

    ask(url_tool(url), builder).await.unwrap();

    assert_eq!(*seen.lock().unwrap(), url);
}

#[rstest]
#[case::decline(ElicitationAction::Decline, "Decline")]
#[case::cancel(ElicitationAction::Cancel, "Cancel")]
#[tokio::test]
async fn a_refused_question_has_no_value(#[case] action: ElicitationAction, #[case] text: &str) {
    let pick = tool(|ctx| {
        let one = ctx.elicit_choice("env", "Where?", [Choice::new("stg")])?;
        Ok(format!("{one:?}"))
    });
    let many = tool(|ctx| {
        let many = ctx.elicit_choices("envs", "Where?", [Choice::new("stg")])?;
        Ok(format!("{many:?}"))
    });
    let flag = tool(|ctx| {
        let flag = ctx.elicit_value::<bool>("sure", "Sure?")?;
        Ok(format!("{flag:?}"))
    });
    let refusing = || {
        let action = action.clone();
        Client::builder().on_elicitation(move |_| {
            let result = ElicitResult::new(action.clone());
            async move { result }
        })
    };

    let answers = [
        ask(pick, refusing()).await.unwrap(),
        ask(many, refusing()).await.unwrap(),
        ask(flag, refusing()).await.unwrap(),
    ];

    assert_eq!(answers, [text, text, text]);
}
