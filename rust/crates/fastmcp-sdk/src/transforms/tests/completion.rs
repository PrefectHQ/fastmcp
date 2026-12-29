use super::rename;
use crate::{
    Context, FastMCP,
    auth::{AuthMiddleware, require_scopes},
    client::Client,
    prompts::{Arguments, Prompt},
    protocol,
    providers::Namespace,
    resources::{Params, Resource},
};
use rstest::rstest;
use serde_json::json;
use std::collections::HashMap;

fn greeting(name: &str) -> Prompt {
    Prompt::new(name, |_: Context, _: Arguments| async { "hello" })
        .argument::<Option<String>>("who", None)
        .complete("who", |_, _| async { vec!["ada".to_owned()] })
}

fn note(uri: &str) -> Resource {
    Resource::new(uri, |_: Context, _: Params| async { "a note" }).unwrap()
}

fn renamed_server() -> FastMCP {
    FastMCP::new("s")
        .prompt(greeting("secret"))
        .prompt(greeting("guarded").auth(require_scopes(["admin"])))
        .resource(note("data://secret"))
        .add_transform(rename("secret", "public"))
        .add_transform(rename("data://secret", "data://public"))
}

#[tokio::test]
async fn prompts_and_resources_are_served_under_their_new_names_only() {
    let client = Client::connect(&renamed_server()).await.unwrap();

    let prompts = client.list_prompts().await.unwrap();
    let resources = client.list_resources().await.unwrap();
    let got = client.get_prompt("public", json!({})).await.unwrap();
    let read = client.read_resource("data://public").await.unwrap();
    let old_prompt = client.get_prompt("secret", json!({})).await.unwrap_err();
    let old_read = client.read_resource("data://secret").await.unwrap_err();
    let hidden = client.get_prompt("guarded", json!({})).await.unwrap_err();
    client.close().await.unwrap();

    let names: Vec<_> = prompts.iter().map(|p| p.name.as_str()).collect();
    let uris: Vec<_> = resources.iter().map(|r| r.uri.as_str()).collect();
    assert_eq!((names, uris), (vec!["public"], vec!["data://public"]));
    assert_eq!(
        (
            got.messages.len(),
            read.contents.len(),
            old_prompt.to_string(),
            old_read.to_string(),
            hidden.to_string()
        ),
        (
            1,
            1,
            "unknown prompt: secret (-32602)".to_owned(),
            "unknown resource: data://secret (-32602)".to_owned(),
            "unknown prompt: guarded (-32602)".to_owned()
        )
    );
}

#[rstest]
#[case::new_name("public", Ok(vec!["ada".to_owned()]))]
#[case::old_name("secret", Err("unknown prompt: secret (-32602)".to_owned()))]
#[case::hidden("guarded", Err("unknown prompt: guarded (-32602)".to_owned()))]
#[tokio::test]
async fn a_completion_names_a_prompt_as_the_transforms_serve_it(
    #[case] name: &str,
    #[case] expected: Result<Vec<String>, String>,
) {
    let client = Client::connect(&renamed_server()).await.unwrap();

    let completed = client
        .complete(
            protocol::Reference::for_prompt(name),
            "who",
            "",
            HashMap::default(),
        )
        .await;
    client.close().await.unwrap();

    assert_eq!(
        completed.map(|info| info.values).map_err(|e| e.to_string()),
        expected
    );
}

#[rstest]
#[case::plain(std::convert::identity, "greet")]
#[case::renamed(|s: FastMCP| s.add_transform(rename("greet", "hello")), "hello")]
#[tokio::test]
async fn the_parent_completes_a_mounted_prompt_under_its_served_name(
    #[case] transform: fn(FastMCP) -> FastMCP,
    #[case] name: &str,
) {
    let child = FastMCP::new("child").prompt(greeting("greet"));
    let parent = transform(FastMCP::new("parent").mount(&child, None))
        .completion(|_, _| async { vec!["parent".to_owned()] });
    let client = Client::connect(&parent).await.unwrap();

    let completed = client
        .complete(
            protocol::Reference::for_prompt(name),
            "who",
            "",
            HashMap::default(),
        )
        .await
        .unwrap();
    client.close().await.unwrap();

    assert_eq!(completed.values, ["parent"]);
}

#[tokio::test]
async fn a_completion_of_a_template_follows_its_namespace() {
    let template = Resource::new("files://{id}", |_: Context, _: Params| async { "file" })
        .unwrap()
        .complete("id", |_, _| async { vec!["one".to_owned()] });
    let server = FastMCP::new("s")
        .resource(template)
        .add_transform(Namespace::new("ns"));
    let client = Client::connect(&server).await.unwrap();

    let completed = client
        .complete(
            protocol::Reference::for_resource("files://ns/{id}"),
            "id",
            "",
            HashMap::default(),
        )
        .await
        .unwrap();
    let read = client.read_resource("files://ns/7").await.unwrap();
    assert_eq!(read.contents.len(), 1);
    let outside = client
        .complete(
            protocol::Reference::for_resource("files://{id}"),
            "id",
            "",
            HashMap::default(),
        )
        .await
        .unwrap_err();
    client.close().await.unwrap();

    assert_eq!(
        (completed.values, outside.to_string()),
        (
            vec!["one".to_owned()],
            "unknown resource template: files://{id} (-32602)".to_owned()
        )
    );
}

#[tokio::test]
async fn an_auth_middleware_hides_a_renamed_prompt_from_a_completion() {
    let server = renamed_server().middleware(AuthMiddleware::new(require_scopes(["admin"])));
    let client = Client::connect(&server).await.unwrap();

    let completed = client
        .complete(
            protocol::Reference::for_prompt("public"),
            "who",
            "",
            HashMap::default(),
        )
        .await
        .unwrap_err();
    client.close().await.unwrap();

    assert_eq!(completed.to_string(), "unknown prompt: public (-32602)");
}

#[tokio::test]
async fn a_namespaced_exact_template_beats_an_earlier_broad_match() {
    let broad = note("files://{path*}").complete("path", |_, _| async { vec!["broad".to_owned()] });
    let exact = note("files://dir/{id}").complete("id", |_, _| async { vec!["exact".to_owned()] });
    let server = FastMCP::new("s")
        .resource(broad)
        .resource(exact)
        .add_transform(Namespace::new("ns"));
    let client = Client::connect(&server).await.unwrap();
    let result = client
        .complete(
            protocol::Reference::for_resource("files://ns/dir/{id}"),
            "id",
            "",
            HashMap::default(),
        )
        .await;
    client.close().await.unwrap();

    assert_eq!(result.unwrap().values, ["exact"]);
}

#[tokio::test]
async fn an_absent_template_in_the_namespace_is_unknown() {
    let template = note("files://dir/{id}").complete("id", |_, _| async { vec!["one".to_owned()] });
    let server = FastMCP::new("s")
        .resource(template)
        .add_transform(Namespace::new("ns"));
    let client = Client::connect(&server).await.unwrap();
    let result = client
        .complete(
            protocol::Reference::for_resource("files://ns/missing/{id}"),
            "id",
            "",
            HashMap::default(),
        )
        .await;
    client.close().await.unwrap();

    assert_eq!(
        result.unwrap_err().to_string(),
        "unknown resource template: files://ns/missing/{id} (-32602)"
    );
}

#[tokio::test]
async fn a_disabled_prompt_cannot_complete_under_a_new_name() {
    let server = renamed_server().disable(crate::visibility::Match::default().names(["public"]));
    let client = Client::connect(&server).await.unwrap();

    let completed = client
        .complete(
            protocol::Reference::for_prompt("public"),
            "who",
            "",
            HashMap::default(),
        )
        .await;
    client.close().await.unwrap();
    assert_eq!(
        completed.unwrap_err().to_string(),
        "unknown prompt: public (-32602)"
    );
}
