//! Completion through the in-memory client.

use std::{
    collections::HashMap,
    sync::{
        Arc,
        atomic::{AtomicUsize, Ordering},
    },
};

use rstest::rstest;
use serde_json::{Value, json};

use super::{Completion, CompletionRequest};
use crate::{
    Context, FastMCP, ProtocolError,
    client::{Client, ClientError},
    prompts::{Arguments, Prompt},
    protocol::{CompletionInfo, Reference},
    resources::{Params, Resource},
    server::logs::Logs,
};

async fn nothing(_: Context, _: Arguments) -> &'static str {
    "text"
}

async fn read_nothing(_: Context, _: Params) -> &'static str {
    "text"
}

fn prefixed(
    candidates: &'static [&'static str],
) -> impl Fn(Context, CompletionRequest) -> std::future::Ready<Vec<String>> {
    move |_, request| {
        let matching = candidates.iter().filter(|c| c.starts_with(&request.value));
        std::future::ready(matching.map(|c| (*c).to_owned()).collect())
    }
}

fn poems() -> Prompt {
    Prompt::new("poem", nothing)
        .argument::<String>("theme", None)
        .complete("theme", prefixed(&["nature", "night", "love"]))
}

fn notes() -> Resource {
    Resource::new("notes://{title}/{section}", read_nothing)
        .unwrap()
        .complete("title", prefixed(&["alpha", "beta"]))
}

async fn ask(
    mcp: &FastMCP,
    reference: Reference,
    argument: &str,
    value: &str,
    resolved: &[(&str, &str)],
) -> Result<CompletionInfo, ClientError> {
    let client = Client::connect(mcp).await.unwrap();
    let resolved = resolved
        .iter()
        .map(|(k, v)| ((*k).to_owned(), (*v).to_owned()))
        .collect::<HashMap<_, _>>();
    let outcome = client.complete(reference, argument, value, resolved).await;
    client.close().await.unwrap();
    outcome
}

fn values(outcome: Result<CompletionInfo, ClientError>) -> Vec<String> {
    outcome.unwrap().values
}

fn error(outcome: Result<CompletionInfo, ClientError>) -> String {
    outcome.unwrap_err().to_string()
}

#[tokio::test]
async fn a_server_without_completion_does_not_declare_it() {
    let mcp = FastMCP::new("s").prompt(Prompt::new("poem", nothing));
    let client = Client::connect(&mcp).await.unwrap();

    let declared = client.server_capabilities().completions.clone();
    let outcome = client
        .complete(Reference::for_prompt("poem"), "theme", "n", HashMap::new())
        .await;
    client.close().await.unwrap();

    assert_eq!(
        (declared, error(outcome)),
        (
            None,
            ProtocolError::method_not_found("completion/complete").to_string()
        )
    );
}

#[tokio::test]
async fn a_server_with_a_completer_declares_completion() {
    let client = Client::connect(&FastMCP::new("s").prompt(poems()))
        .await
        .unwrap();

    let declared = client.server_capabilities().completions.clone();
    client.close().await.unwrap();

    assert_eq!(declared, Some(serde_json::Map::new()));
}

#[tokio::test]
async fn a_prompt_argument_is_completed_by_its_completer() {
    let mcp = FastMCP::new("s").prompt(poems());

    let outcome = ask(&mcp, Reference::for_prompt("poem"), "theme", "n", &[]).await;

    assert_eq!(values(outcome), ["nature", "night"]);
}

#[rstest]
#[case::by_its_template("notes://{title}/{section}")]
#[case::by_a_uri_it_serves("notes://alpha/intro")]
#[tokio::test]
async fn a_template_variable_is_completed_by_its_completer(#[case] reference: &str) {
    let mcp = FastMCP::new("s").resource(notes());

    let outcome = ask(&mcp, Reference::for_resource(reference), "title", "a", &[]).await;

    assert_eq!(values(outcome), ["alpha"]);
}

#[tokio::test]
async fn a_completer_sees_the_values_already_chosen() {
    let prompt = Prompt::new("poem", nothing)
        .argument::<String>("theme", None)
        .complete(
            "theme",
            |_: Context, request: CompletionRequest| async move {
                let mut chosen: Vec<_> = request.arguments.into_iter().collect();
                chosen.sort();
                chosen
                    .into_iter()
                    .map(|(k, v)| format!("{k}={v}"))
                    .collect::<Vec<_>>()
            },
        );
    let mcp = FastMCP::new("s").prompt(prompt);

    let outcome = ask(
        &mcp,
        Reference::for_prompt("poem"),
        "theme",
        "",
        &[("a", "1"), ("b", "2")],
    )
    .await;

    assert_eq!(values(outcome), ["a=1", "b=2"]);
}

#[tokio::test]
async fn a_completer_is_told_what_is_being_completed() {
    let prompt = Prompt::new("poem", nothing)
        .argument::<String>("theme", None)
        .complete(
            "theme",
            |_: Context, request: CompletionRequest| async move {
                vec![
                    json!({
                        "ref": request.reference,
                        "argument": request.argument,
                        "value": request.value,
                        "arguments": request.arguments,
                    })
                    .to_string(),
                ]
            },
        );
    let mcp = FastMCP::new("s").prompt(prompt);

    let outcome = ask(&mcp, Reference::for_prompt("poem"), "theme", "ni", &[]).await;

    let seen: Value = serde_json::from_str(&values(outcome)[0]).unwrap();
    assert_eq!(
        seen,
        json!({
            "ref": { "type": "ref/prompt", "name": "poem" },
            "argument": "theme",
            "value": "ni",
            "arguments": {},
        })
    );
}

fn server_wide() -> FastMCP {
    FastMCP::new("s")
        .prompt(poems())
        .prompt(Prompt::new("essay", nothing).argument::<String>("topic", None))
        .completion(|_: Context, request: CompletionRequest| async move {
            Completion::new([format!("{}:{}", request.argument, request.value)])
        })
}

#[rstest]
#[case::no_completer_for_the_argument("essay", "topic", "x", "topic:x")]
#[case::a_completer_for_the_argument_wins("poem", "theme", "love", "love")]
#[tokio::test]
async fn the_server_wide_completer_answers_what_no_component_does(
    #[case] prompt: &str,
    #[case] argument: &str,
    #[case] value: &str,
    #[case] expected: &str,
) {
    let outcome = ask(
        &server_wide(),
        Reference::for_prompt(prompt),
        argument,
        value,
        &[],
    )
    .await;

    assert_eq!(values(outcome), [expected]);
}

#[tokio::test]
async fn a_server_wide_completer_alone_declares_completion() {
    let client = Client::connect(&server_wide()).await.unwrap();

    let declared = client.server_capabilities().completions.is_some();
    client.close().await.unwrap();

    assert!(declared);
}

#[tokio::test]
async fn an_argument_nothing_completes_has_no_values() {
    let mcp = FastMCP::new("s")
        .prompt(poems())
        .prompt(Prompt::new("essay", nothing));

    let outcome = ask(&mcp, Reference::for_prompt("essay"), "topic", "x", &[]).await;

    assert_eq!(values(outcome), Vec::<String>::new());
}

#[tokio::test]
async fn more_than_a_hundred_values_are_cut_with_the_total() {
    let prompt = Prompt::new("poem", nothing)
        .argument::<String>("theme", None)
        .complete("theme", |_: Context, _: CompletionRequest| async {
            (0..150).map(|n| n.to_string()).collect::<Vec<_>>()
        });
    let mcp = FastMCP::new("s").prompt(prompt);

    let info = ask(&mcp, Reference::for_prompt("poem"), "theme", "", &[])
        .await
        .unwrap();

    assert_eq!(
        (info.values.len(), info.total, info.has_more),
        (100, Some(150), Some(true))
    );
}

#[tokio::test]
async fn a_completion_passes_its_own_total_and_has_more() {
    let prompt = Prompt::new("poem", nothing)
        .argument::<String>("theme", None)
        .complete("theme", |_: Context, _: CompletionRequest| async {
            Completion::new(["a"]).total(40).has_more(true)
        });
    let mcp = FastMCP::new("s").prompt(prompt);

    let info = ask(&mcp, Reference::for_prompt("poem"), "theme", "", &[])
        .await
        .unwrap();

    assert_eq!(
        (info.values, info.total, info.has_more),
        (vec!["a".to_owned()], Some(40), Some(true))
    );
}

#[tokio::test]
async fn the_server_wide_completer_does_not_run_for_an_unknown_reference() {
    let calls = Arc::new(AtomicUsize::new(0));
    let counted = Arc::clone(&calls);
    let mcp = FastMCP::new("s")
        .prompt(poems())
        .resource(notes())
        .completion(move |_: Context, _: CompletionRequest| {
            counted.fetch_add(1, Ordering::SeqCst);
            async { vec!["leak"] }
        });
    let client = Client::connect(&mcp).await.unwrap();

    let prompt = client
        .complete(Reference::for_prompt("nope"), "x", "", HashMap::new())
        .await;
    let template = client
        .complete(
            Reference::for_resource("nope://{x}"),
            "x",
            "",
            HashMap::new(),
        )
        .await;
    client.close().await.unwrap();

    assert_eq!(
        (error(prompt), error(template), calls.load(Ordering::SeqCst)),
        (
            ProtocolError::invalid_params("unknown prompt: nope").to_string(),
            ProtocolError::invalid_params("unknown resource template: nope://{x}").to_string(),
            0
        )
    );
}

#[tokio::test]
async fn a_fixed_resource_is_not_a_template_to_complete() {
    let mcp = FastMCP::new("s")
        .prompt(poems())
        .resource(Resource::new("notes://fixed", read_nothing).unwrap());

    let outcome = ask(&mcp, Reference::for_resource("notes://fixed"), "x", "", &[]).await;

    assert_eq!(
        error(outcome),
        ProtocolError::invalid_params("unknown resource template: notes://fixed").to_string()
    );
}

#[tokio::test]
async fn a_replaced_prompt_keeps_none_of_the_old_completers() {
    let replacement = Prompt::new("poem", nothing).argument::<String>("theme", None);
    let mcp = FastMCP::new("s").prompt(poems()).prompt(replacement);

    let outcome = ask(&mcp, Reference::for_prompt("poem"), "theme", "n", &[]).await;

    assert_eq!(values(outcome), Vec::<String>::new());
}

#[tokio::test]
async fn the_capability_stays_declared_when_the_last_completer_goes() {
    let mcp = FastMCP::new("s").prompt(poems());
    let client = Client::connect(&mcp).await.unwrap();
    mcp.handle()
        .add_prompt(Prompt::new("poem", nothing).argument::<String>("theme", None))
        .unwrap();
    let declared = Client::connect(&mcp)
        .await
        .unwrap()
        .server_capabilities()
        .completions
        .is_some();

    let outcome = client
        .complete(Reference::for_prompt("poem"), "theme", "n", HashMap::new())
        .await;
    client.close().await.unwrap();

    assert_eq!((declared, values(outcome)), (true, Vec::<String>::new()));
}

#[tokio::test]
async fn a_prompt_added_while_serving_can_be_completed() {
    let mcp = FastMCP::new("s")
        .completion(|_: Context, _: CompletionRequest| async { Vec::<String>::new() });
    let client = Client::connect(&mcp).await.unwrap();
    mcp.handle().add_prompt(poems()).unwrap();

    let outcome = client
        .complete(Reference::for_prompt("poem"), "theme", "l", HashMap::new())
        .await;
    client.close().await.unwrap();

    assert_eq!(values(outcome), ["love"]);
}

fn failing(
    failure: fn() -> Result<Vec<String>, crate::middleware::RequestError>,
    mask: bool,
) -> FastMCP {
    let prompt = Prompt::new("poem", nothing)
        .argument::<String>("theme", None)
        .complete(
            "theme",
            move |_: Context, _: CompletionRequest| async move { failure() },
        );
    FastMCP::new("s").mask_error_details(mask).prompt(prompt)
}

fn protocol_failure() -> Result<Vec<String>, crate::middleware::RequestError> {
    Err(ProtocolError::invalid_params("bad value").into())
}

fn message_failure() -> Result<Vec<String>, crate::middleware::RequestError> {
    Err(crate::middleware::RequestError::new("shown"))
}

fn unexpected_failure() -> Result<Vec<String>, crate::middleware::RequestError> {
    Err(std::fmt::Error.into())
}

#[rstest]
#[case::protocol_error(protocol_failure, true, ProtocolError::invalid_params("bad value").to_string())]
#[case::message(message_failure, true, ProtocolError::internal("shown").to_string())]
#[case::unexpected_error_shown(unexpected_failure, false, ProtocolError::internal(std::fmt::Error.to_string()).to_string())]
#[case::unexpected_error_masked(unexpected_failure, true, ProtocolError::internal("the request failed with an unexpected error").to_string())]
#[tokio::test]
async fn a_failing_completer_fails_the_request(
    #[case] failure: fn() -> Result<Vec<String>, crate::middleware::RequestError>,
    #[case] mask: bool,
    #[case] expected: String,
) {
    let outcome = ask(
        &failing(failure, mask),
        Reference::for_prompt("poem"),
        "theme",
        "",
        &[],
    )
    .await;

    assert_eq!(error(outcome), expected);
}

#[tokio::test]
async fn a_panicking_completer_fails_the_request_and_the_server_goes_on() {
    let prompt = Prompt::new("poem", nothing)
        .argument::<String>("theme", None)
        .complete(
            "theme",
            |_: Context, request: CompletionRequest| async move {
                assert!(!request.value.is_empty(), "boom");
                vec!["fine"]
            },
        );
    let client = Client::connect(&FastMCP::new("s").prompt(prompt))
        .await
        .unwrap();

    let panicked = client
        .complete(Reference::for_prompt("poem"), "theme", "", HashMap::new())
        .await;
    let after = client
        .complete(Reference::for_prompt("poem"), "theme", "x", HashMap::new())
        .await;
    client.close().await.unwrap();

    assert_eq!(
        (error(panicked), values(after)),
        (
            ProtocolError::internal("the request failed with an unexpected error").to_string(),
            vec!["fine".to_owned()]
        )
    );
}

#[tokio::test]
async fn an_argument_title_is_listed_in_either_order() {
    let prompt = Prompt::new("poem", nothing)
        .argument_title("theme", "Theme of the poem")
        .argument::<String>("theme", None);
    let client = Client::connect(&FastMCP::new("s").prompt(prompt))
        .await
        .unwrap();

    let prompts = client.list_prompts().await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        serde_json::to_value(&prompts[0].arguments).unwrap(),
        json!([{ "name": "theme", "title": "Theme of the poem", "required": true }])
    );
}

#[test]
fn titling_an_undeclared_argument_warns() {
    let prompt = Prompt::new("p", nothing).argument_title("nope", "T");
    let (logs, _guard) = Logs::capture();

    let _ = FastMCP::new("s").prompt(prompt);

    assert_eq!(
        logs.messages(),
        ["the prompt has no such argument to title"]
    );
}

#[test]
fn completing_an_undeclared_argument_warns() {
    let prompt = Prompt::new("p", nothing).complete("nope", prefixed(&[]));
    let (logs, _guard) = Logs::capture();

    let _ = FastMCP::new("s").prompt(prompt);

    assert_eq!(
        logs.messages(),
        ["the prompt completes an argument it does not declare"]
    );
}

#[rstest]
#[case::missing_variable(Resource::new("notes://{a}", read_nothing).unwrap().complete("b", prefixed(&[])))]
#[case::fixed_resource(Resource::new("notes://fixed", read_nothing).unwrap().complete("a", prefixed(&[])))]
fn a_resource_that_completes_a_missing_variable_warns(#[case] resource: Resource) {
    let (logs, _guard) = Logs::capture();

    let _ = FastMCP::new("s").resource(resource);

    assert_eq!(
        logs.messages(),
        ["the resource completes a variable its URI does not have"]
    );
}
