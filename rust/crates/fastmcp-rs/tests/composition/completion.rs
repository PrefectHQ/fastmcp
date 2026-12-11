//! Completion of a mounted server's prompts and templates, which the
//! parent's completer answers, as Python's parent answers with its own
//! completion handler.

use fastmcp::{
    Context, FastMCP,
    auth::{AuthMiddleware, require_scopes, restrict_tag},
    prompts::{Arguments, Prompt},
    protocol::Reference,
    resources::{Params, Resource},
};
use rstest::rstest;

use super::auth::client;

fn prompt(name: &str) -> Prompt {
    Prompt::new(name, |_: Context, _: Arguments| async { "hello" })
}

fn text(uri: &str) -> Resource {
    Resource::new(uri, |_: Context, _: Params| async { "text" }).unwrap()
}

/// A child with a completer of its own, which a completion through the
/// parent does not run.
fn child() -> FastMCP {
    FastMCP::new("child")
        .prompt(prompt("open"))
        .prompt(prompt("confess").auth(require_scopes(["admin"])))
        .prompt(prompt("tagged").tags(["admin"]))
        .resource(text("files://{id}"))
        .completion(|_, _| async { vec!["from child".to_owned()] })
}

/// What a `reader` completing `reference` through a parent that mounts
/// [`child`] in the namespace `c` gets: the values, or the error's text.
async fn completed(parent: FastMCP, reference: Reference) -> Result<Vec<String>, String> {
    let parent = parent
        .completion(|_, _| async { vec!["from parent".to_owned()] })
        .mount(&child(), Some("c"));
    let (client, _stop) = client(parent, "reader").await;
    let completed = client
        .complete(reference, "id", "", std::collections::HashMap::new())
        .await;
    client.close().await.unwrap();
    completed
        .map(|info| info.values)
        .map_err(|error| error.to_string())
}

#[rstest]
#[case::prompt(Reference::for_prompt("c_open"), Ok(vec!["from parent".to_owned()]))]
#[case::template(Reference::for_resource("files://c/{id}"), Ok(vec!["from parent".to_owned()]))]
#[case::absent(
    Reference::for_prompt("c_absent"),
    Err("unknown prompt: c_absent (-32602)".to_owned())
)]
#[case::hidden_by_its_own_check(
    Reference::for_prompt("c_confess"),
    Err("unknown prompt: c_confess (-32602)".to_owned())
)]
#[tokio::test]
async fn a_mounted_prompt_or_template_is_completed_by_the_parent(
    #[case] reference: Reference,
    #[case] expected: Result<Vec<String>, String>,
) {
    assert_eq!(completed(FastMCP::new("parent"), reference).await, expected);
}

#[tokio::test]
async fn the_parents_auth_middleware_refuses_completion_of_a_mounted_prompt_it_denies() {
    let parent =
        FastMCP::new("parent").middleware(AuthMiddleware::new(restrict_tag("admin", ["admin"])));

    let completed = completed(parent, Reference::for_prompt("c_tagged")).await;

    assert_eq!(
        completed,
        Err("unknown prompt: c_tagged (-32602)".to_owned())
    );
}
