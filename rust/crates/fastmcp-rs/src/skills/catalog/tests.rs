use std::{
    collections::BTreeMap,
    sync::{
        Arc,
        atomic::{AtomicUsize, Ordering},
    },
};

use rstest::rstest;
use serde_json::{Value, json};

use super::{SHADOWED, SOURCE_FAILED};
use crate::{
    Context, FastMCP,
    client::{Client, ClientError},
    resources::{Params, Resource},
    server::logs::Logs,
    skills::{
        LoadError, Skill, SkillCatalogProvider, SkillSource,
        fixtures::{connect, directory},
        source::Skills,
    },
};

fn skill(name: &str, files: &[&str]) -> Skill {
    let skill = Skill::new(name, format!("The {name} skill."), "Body\n").unwrap();
    files.iter().fold(skill, |skill, file| {
        skill.file(*file, format!("from {file}")).unwrap()
    })
}

/// A source that serves `skills` at their paths.
fn source(skills: &[(&str, Skill)]) -> impl SkillSource {
    let skills: Skills = skills
        .iter()
        .map(|(path, skill)| ((*path).to_owned(), skill.clone()))
        .collect();
    SkillCatalogProvider::new(move |_ctx: Context| {
        let skills = skills.clone();
        async move { Ok(skills) }
    })
}

fn failing(message: &'static str) -> impl SkillSource {
    SkillCatalogProvider::new(move |_ctx: Context| async move {
        Err::<Skills, LoadError>(message.into())
    })
}

async fn uris(client: &Client) -> Vec<String> {
    let skills = client.list_skills().await.unwrap();
    skills.into_iter().map(|skill| skill.uri).collect()
}

async fn resource_uris(client: &Client) -> Vec<String> {
    let resources = client.list_resources().await.unwrap();
    resources.into_iter().map(|r| r.uri).collect()
}

fn text(result: &crate::protocol::ReadResourceResult) -> String {
    let value = serde_json::to_value(&result.contents[0]).unwrap();
    value["text"].as_str().unwrap().to_owned()
}

#[tokio::test]
async fn a_source_serves_its_skills_at_their_paths() {
    let deploy = skill("deploy", &["scripts/run.md"]);
    let client = connect(&FastMCP::new("s").skill_source(source(&[("ops/deploy", deploy)]))).await;

    let (listed, resources) = (uris(&client).await, resource_uris(&client).await);

    assert_eq!(listed, ["skill://ops/deploy/SKILL.md"]);
    assert_eq!(
        resources,
        [
            "skill://ops/deploy/SKILL.md",
            "skill://ops/deploy/_manifest",
            "skill://ops/deploy/scripts/run.md"
        ]
    );
    client.close().await.unwrap();
}

#[rstest]
#[case::skill_file("skill://ops/deploy/run.md", "from run.md")]
#[case::ordinary_resource("skill://ops/custom/x", "other")]
#[tokio::test]
async fn a_namespaced_skill_uri_reads_at_the_address_the_server_lists(
    #[case] uri: &str,
    #[case] expected: &str,
) {
    let other = Resource::new("skill://custom/x", |_: Context, _: Params| async {
        "other"
    })
    .unwrap();
    let server = FastMCP::new("s")
        .resource(other)
        .skill(skill("deploy", &["run.md"]))
        .add_transform(crate::providers::Namespace::new("ops"));
    let client = connect(&server).await;

    let listed = resource_uris(&client).await;
    let file = client.read_resource(uri).await.unwrap();
    client.close().await.unwrap();

    assert!(listed.iter().any(|listed| listed == uri));
    assert_eq!(text(&file), expected);
    assert_eq!(json!(file.contents[0])["uri"], uri);
}

#[tokio::test]
async fn a_source_skill_below_folders_reads_whole_through_the_client() {
    let deploy = skill("deploy", &["scripts/run.md"]);
    let client =
        connect(&FastMCP::new("s").skill_source(source(&[("ops/deploy", deploy.clone())]))).await;

    let read = client
        .read_skill("skill://ops/deploy/SKILL.md")
        .await
        .unwrap();

    assert_eq!(read, deploy);
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_source_files_and_manifest_are_read_as_resources() {
    let deploy = skill("deploy", &["scripts/run.md"]);
    let client = connect(&FastMCP::new("s").skill_source(source(&[("ops/deploy", deploy)]))).await;

    let file = client
        .read_resource("skill://ops/deploy/scripts/run.md")
        .await
        .unwrap();
    let manifest = client
        .read_resource("skill://ops/deploy/_manifest")
        .await
        .unwrap();
    let missing = client.read_resource("skill://ops/deploy/nope.md").await;

    let manifest: Value = serde_json::from_str(&text(&manifest)).unwrap();
    assert_eq!(
        (text(&file), manifest["skill"].clone(), missing.is_err()),
        ("from scripts/run.md".to_owned(), json!("deploy"), true)
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn the_server_extension_declares_directory_read() {
    let client = connect(&FastMCP::new("s").skill_source(source(&[]))).await;

    let capabilities = serde_json::to_value(client.server_capabilities()).unwrap();

    assert_eq!(
        capabilities["extensions"]["io.modelcontextprotocol/skills"],
        json!({ "directoryRead": true })
    );
    assert!(capabilities["resources"].is_object());
    client.close().await.unwrap();
}

#[tokio::test]
async fn the_server_own_skill_wins_a_path_as_a_whole() {
    let (logs, _guard) = Logs::capture();
    let own = skill("review", &[]);
    let later = skill("review", &["extra.md"]);
    let mcp = FastMCP::new("s")
        .skill_source(source(&[("review", later)]))
        .skill(own);
    let client = connect(&mcp).await;

    let (resources, entry) = (
        resource_uris(&client).await,
        client.get_skill("skill://review/SKILL.md").await.unwrap(),
    );
    let extra = client.read_resource("skill://review/extra.md").await;
    let children = directory(&client, "skill://review").await;

    assert_eq!(
        resources,
        ["skill://review/SKILL.md", "skill://review/_manifest"]
    );
    assert!(extra.is_err());
    assert_eq!(children.len(), 2);
    assert!(logs.messages().contains(&SHADOWED.to_owned()));
    assert_eq!(entry.uri, "skill://review/SKILL.md");
    client.close().await.unwrap();
}

#[tokio::test]
async fn the_first_source_wins_a_path_as_a_whole() {
    let first = skill("review", &["first.md"]);
    let second = skill("review", &["second.md"]);
    let mcp = FastMCP::new("s")
        .skill_source(source(&[("review", first)]))
        .skill_source(source(&[("review", second)]));
    let client = connect(&mcp).await;

    let second_file = client.read_resource("skill://review/second.md").await;
    let first_file = client.read_resource("skill://review/first.md").await;

    assert_eq!((second_file.is_err(), first_file.is_ok()), (true, true));
    client.close().await.unwrap();
}

#[rstest]
#[case::inside("ops", "ops/deploy")]
#[case::around("ops/deploy", "ops")]
#[tokio::test]
async fn a_later_skill_inside_or_around_an_earlier_one_is_left_out(
    #[case] first: &str,
    #[case] second: &str,
) {
    let name = |path: &str| path.rsplit('/').next().unwrap().to_owned();
    let skills = |path: &str| [(path.to_owned(), skill(&name(path), &[]))];
    let mcp = FastMCP::new("s")
        .skill_source(source(
            &skills(first)
                .each_ref()
                .map(|(p, s)| (p.as_str(), s.clone())),
        ))
        .skill_source(source(
            &skills(second)
                .each_ref()
                .map(|(p, s)| (p.as_str(), s.clone())),
        ));
    let client = connect(&mcp).await;

    let listed = uris(&client).await;

    assert_eq!(listed, [format!("skill://{first}/SKILL.md")]);
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_failing_source_is_logged_and_the_others_still_serve() {
    let (logs, _guard) = Logs::capture();
    let mcp = FastMCP::new("s")
        .skill_source(failing("database down"))
        .skill_source(source(&[("review", skill("review", &[]))]));
    let client = connect(&mcp).await;

    let (listed, file) = (
        uris(&client).await,
        client.read_resource("skill://review/SKILL.md").await,
    );

    assert_eq!(
        (listed, file.is_ok()),
        (vec!["skill://review/SKILL.md".to_owned()], true)
    );
    assert!(logs.messages().contains(&SOURCE_FAILED.to_owned()));
    client.close().await.unwrap();
}

fn message(error: &ClientError) -> String {
    error.to_string()
}

#[tokio::test]
async fn a_failing_source_fails_the_requests_for_what_nothing_else_serves() {
    let mcp = FastMCP::new("s").skill_source(failing("database down"));
    let client = connect(&mcp).await;

    let read = client
        .read_resource("skill://review/SKILL.md")
        .await
        .unwrap_err();
    let get = client
        .get_skill("skill://review/SKILL.md")
        .await
        .unwrap_err();
    let dir = client.read_directory("skill://review").await.unwrap_err();

    for error in [read, get, dir] {
        assert_eq!(
            message(&error),
            "a skill source failed: database down (-32603)"
        );
    }
    assert_eq!(uris(&client).await, Vec::<String>::new());
    client.close().await.unwrap();
}

#[tokio::test]
async fn masked_error_details_hide_why_a_source_failed() {
    let mcp = FastMCP::new("s")
        .mask_error_details(true)
        .skill_source(failing("password is hunter2"));
    let client = connect(&mcp).await;

    let error = client
        .get_skill("skill://review/SKILL.md")
        .await
        .unwrap_err();

    assert_eq!(message(&error), "a skill source failed (-32603)");
    client.close().await.unwrap();
}

#[tokio::test]
async fn paths_that_break_the_rules_fail_the_source() {
    let misnamed = SkillCatalogProvider::new(|_ctx: Context| async {
        Ok(BTreeMap::from([(
            "ops/other".to_owned(),
            skill("deploy", &[]),
        )]))
    });
    assert_eq!(format!("{misnamed:?}"), "SkillCatalogProvider");
    let client = connect(&FastMCP::new("s").skill_source(misnamed)).await;

    let error = client
        .get_skill("skill://ops/deploy/SKILL.md")
        .await
        .unwrap_err();

    assert!(
        message(&error)
            .contains("skill path \"ops/other\" must end with the skill's name \"deploy\"")
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_skill_nested_in_another_skill_of_the_same_source_fails_the_source() {
    let nested = SkillCatalogProvider::new(|_ctx: Context| async {
        Ok(BTreeMap::from([
            ("ops".to_owned(), skill("ops", &[])),
            ("ops/deploy".to_owned(), skill("deploy", &[])),
        ]))
    });
    let client = connect(&FastMCP::new("s").skill_source(nested)).await;

    let error = client.get_skill("skill://ops/SKILL.md").await.unwrap_err();

    assert!(message(&error).contains("skill path \"ops/deploy\" is nested inside another skill"));
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_path_with_a_relative_segment_fails_the_source() {
    let relative = SkillCatalogProvider::new(|_ctx: Context| async {
        Ok(BTreeMap::from([(
            "../deploy".to_owned(),
            skill("deploy", &[]),
        )]))
    });
    let client = connect(&FastMCP::new("s").skill_source(relative)).await;

    let error = client
        .get_skill("skill://deploy/SKILL.md")
        .await
        .unwrap_err();

    assert!(message(&error).contains("invalid segment"));
    client.close().await.unwrap();
}

#[tokio::test]
async fn the_loader_runs_once_for_each_request_that_needs_the_skills() {
    let calls = Arc::new(AtomicUsize::new(0));
    let counted = Arc::clone(&calls);
    let counting = SkillCatalogProvider::new(move |_ctx: Context| {
        counted.fetch_add(1, Ordering::SeqCst);
        async { Ok(Skills::new()) }
    });
    let note = Resource::new("note://1", |_: Context, _: Params| async { "note" }).unwrap();
    let client = connect(&FastMCP::new("s").skill_source(counting).resource(note)).await;

    client.read_resource("note://1").await.unwrap();
    let after_note = calls.load(Ordering::SeqCst);
    client.list_skills().await.unwrap();
    client.list_resources().await.unwrap();

    assert_eq!((after_note, calls.load(Ordering::SeqCst)), (0, 2));
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_resource_at_a_skill_uri_is_never_read_and_one_elsewhere_still_is() {
    let shadowed = Resource::new("skill://review/SKILL.md", |_: Context, _: Params| async {
        "mine"
    })
    .unwrap();
    let other = Resource::new("skill://custom/x", |_: Context, _: Params| async {
        "other"
    })
    .unwrap();
    let mcp = FastMCP::new("s")
        .resource(shadowed)
        .resource(other)
        .skill_source(source(&[("review", skill("review", &[]))]))
        .skill_source(failing("down"));
    let client = connect(&mcp).await;

    let resources = resource_uris(&client).await;
    let skill_md = client
        .read_resource("skill://review/SKILL.md")
        .await
        .unwrap();
    let custom = client.read_resource("skill://custom/x").await.unwrap();

    assert_eq!(
        resources,
        [
            "skill://custom/x",
            "skill://review/SKILL.md",
            "skill://review/_manifest"
        ]
    );
    assert_eq!(
        (text(&skill_md).starts_with("---"), text(&custom)),
        (true, "other".to_owned())
    );
    client.close().await.unwrap();
}

fn directory_server() -> FastMCP {
    let deploy = skill("deploy", &["scripts/run.md", "refs/a.md"]);
    FastMCP::new("s")
        .skill(skill("review", &[]))
        .skill_source(source(&[("ops/deploy", deploy)]))
}

#[rstest]
#[case::folder_above("skill://ops", &[("skill://ops/deploy", "inode/directory")])]
#[case::skill("skill://ops/deploy", &[
    ("skill://ops/deploy/SKILL.md", "text/markdown"),
    ("skill://ops/deploy/_manifest", "application/json"),
    ("skill://ops/deploy/refs", "inode/directory"),
    ("skill://ops/deploy/scripts", "inode/directory"),
])]
#[case::subfolder("skill://ops/deploy/scripts", &[("skill://ops/deploy/scripts/run.md", "text/markdown")])]
#[case::encoded_slash("skill://ops%2Fdeploy/scripts", &[("skill://ops/deploy/scripts/run.md", "text/markdown")])]
#[case::own_skill("skill://review", &[
    ("skill://review/SKILL.md", "text/markdown"),
    ("skill://review/_manifest", "application/json"),
])]
#[tokio::test]
async fn a_directory_lists_its_direct_children(
    #[case] uri: &str,
    #[case] children: &[(&str, &str)],
) {
    let client = connect(&directory_server()).await;

    let listed = directory(&client, uri).await;

    let expected: Vec<(String, String)> = children
        .iter()
        .map(|(uri, mime)| ((*uri).to_owned(), (*mime).to_owned()))
        .collect();
    assert_eq!(listed, expected);
    client.close().await.unwrap();
}

#[tokio::test]
async fn the_skill_md_child_carries_the_skills_description() {
    let client = connect(&directory_server()).await;

    let children = client.read_directory("skill://review").await.unwrap();

    assert_eq!(
        children[0].description.as_deref(),
        Some("The review skill.")
    );
    client.close().await.unwrap();
}

#[rstest]
#[case::a_file("skill://ops/deploy/SKILL.md", "unknown directory")]
#[case::unknown("skill://nothing", "unknown directory")]
#[case::trailing_slash("skill://ops/", "must not have a trailing slash")]
#[case::parent("skill://ops/../review", "empty or relative segment")]
#[case::encoded_parent("skill://ops/%2E%2E", "empty or relative segment")]
#[case::empty_segment("skill://ops//deploy", "empty or relative segment")]
#[case::current("skill://ops/./deploy", "empty or relative segment")]
#[case::query("skill://ops/deploy?x=1", "without a query or fragment")]
#[case::fragment("skill://ops#x", "without a query or fragment")]
#[case::no_path("skill://", "without a query or fragment")]
#[case::other_scheme("https://example.com/ops", "without a query or fragment")]
#[case::not_utf8("skill://%ff", "not valid UTF-8")]
#[tokio::test]
async fn a_uri_that_is_not_a_served_directory_is_invalid_params(
    #[case] uri: &str,
    #[case] reason: &str,
) {
    let client = connect(&directory_server()).await;

    let error = client.read_directory(uri).await.unwrap_err();

    let message = message(&error);
    assert!(
        message.contains(reason) && message.ends_with("(-32602)"),
        "{message}"
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_directory_is_read_across_pages() {
    let client = connect(&directory_server().list_page_size(1)).await;

    let children = client.read_directory("skill://ops/deploy").await.unwrap();

    assert_eq!(children.len(), 4);
    client.close().await.unwrap();
}

fn panicking() -> impl SkillSource {
    SkillCatalogProvider::new(|_ctx: Context| async { std::panic::panic_any("a row is missing") })
}

#[tokio::test]
async fn a_source_that_panics_is_left_out_and_the_rest_still_serves() {
    let (logs, _guard) = Logs::capture();
    let note = Resource::new("data://x", |_: Context, _: Params| async { "x" }).unwrap();
    let mcp = FastMCP::new("s")
        .resource(note)
        .skill(skill("own", &[]))
        .skill_source(panicking());
    let client = connect(&mcp).await;

    let resources = resource_uris(&client).await;
    let listed = uris(&client).await;
    let own = client.read_resource("skill://own/SKILL.md").await;
    let missing = client
        .read_resource("skill://other/SKILL.md")
        .await
        .unwrap_err();

    assert_eq!(
        (resources.len(), listed, own.is_ok()),
        (3, vec!["skill://own/SKILL.md".to_owned()], true)
    );
    assert_eq!(
        message(&missing),
        "a skill source failed: the source panicked (-32603)"
    );
    assert!(logs.messages().contains(&SOURCE_FAILED.to_owned()));
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_problem_that_lasts_is_logged_once() {
    let (logs, _guard) = Logs::capture();
    let mcp = FastMCP::new("s")
        .skill(skill("review", &[]))
        .skill_source(source(&[("review", skill("review", &["x.md"]))]))
        .skill_source(failing("db down"));
    let client = connect(&mcp).await;

    for _ in 0..3 {
        client.list_skills().await.unwrap();
        client.list_resources().await.unwrap();
    }

    let count = |text: &str| logs.messages().iter().filter(|m| *m == text).count();
    assert_eq!((count(SOURCE_FAILED), count(SHADOWED)), (1, 1));
    client.close().await.unwrap();
}

#[rstest]
#[case::trailing_slash("skill://review/")]
#[case::query("skill://review?x")]
#[case::parent("skill://review/%2E%2E")]
#[tokio::test]
async fn a_malformed_directory_uri_is_invalid_params_even_when_a_source_failed(#[case] uri: &str) {
    let mcp = FastMCP::new("s")
        .skill(skill("review", &[]))
        .skill_source(failing("db down"));
    let client = connect(&mcp).await;

    let error = client.read_directory(uri).await.unwrap_err();

    assert!(message(&error).ends_with("(-32602)"), "{}", message(&error));
    client.close().await.unwrap();
}
