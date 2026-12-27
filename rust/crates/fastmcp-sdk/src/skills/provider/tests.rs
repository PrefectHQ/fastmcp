use std::path::Path;

use rstest::rstest;
use tempfile::TempDir;

use super::{SkillsDirectoryProvider, expand_home};
use crate::{
    FastMCP,
    server::logs::Logs,
    skills::fixtures::{connect, write_skill},
};

async fn listed(mcp: &FastMCP) -> Vec<String> {
    let client = connect(mcp).await;
    let skills = client.list_skills().await.unwrap();
    client.close().await.unwrap();
    skills.into_iter().map(|skill| skill.uri).collect()
}

fn two_skills() -> TempDir {
    let root = TempDir::new().unwrap();
    write_skill(root.path(), "review", "review", &[("refs/a.md", "A")]);
    write_skill(root.path(), "ops/deploy", "deploy", &[]);
    root
}

#[tokio::test]
async fn skills_are_served_at_their_paths_below_the_root() {
    let root = two_skills();
    let provider = SkillsDirectoryProvider::new([root.path()]).unwrap();

    let uris = listed(&FastMCP::new("s").skill_source(provider)).await;

    assert_eq!(
        uris,
        ["skill://ops/deploy/SKILL.md", "skill://review/SKILL.md"]
    );
}

#[tokio::test]
async fn a_client_reads_a_skill_below_a_folder_whole() {
    let root = two_skills();
    let provider = SkillsDirectoryProvider::new([root.path()]).unwrap();
    let client = connect(&FastMCP::new("s").skill_source(provider)).await;

    let skill = client.read_skill("skill://review/SKILL.md").await.unwrap();

    assert_eq!(
        skill.files().keys().collect::<Vec<_>>(),
        ["SKILL.md", "refs/a.md"]
    );
    client.close().await.unwrap();
}

#[test]
fn a_root_that_does_not_exist_holds_no_skills() {
    let root = TempDir::new().unwrap();

    let provider = SkillsDirectoryProvider::new([root.path().join("missing")]);

    assert!(provider.is_ok());
}

#[test]
fn the_first_root_wins_a_path() {
    let (first, second) = (TempDir::new().unwrap(), TempDir::new().unwrap());
    write_skill(first.path(), "review", "review", &[("first.md", "1")]);
    write_skill(second.path(), "review", "review", &[("second.md", "2")]);
    let provider = SkillsDirectoryProvider::new([first.path(), second.path()]).unwrap();

    let skills = provider.inner.current.read().unwrap().clone();

    assert_eq!(
        skills["review"].files().keys().collect::<Vec<_>>(),
        ["SKILL.md", "first.md"]
    );
}

#[test]
fn a_provider_that_is_not_lenient_names_every_invalid_folder() {
    let root = two_skills();
    write_skill(root.path(), "My_Notes", "my-notes", &[]);
    write_skill(root.path(), "other", "different", &[]);

    let error = SkillsDirectoryProvider::new([root.path()]).unwrap_err();

    let message = error.to_string();
    assert!(message.starts_with("2 skill folder(s) are not valid Agent Skills"));
    assert!(message.contains("My_Notes"), "{message}");
    assert!(message.contains("other"), "{message}");
}

#[tokio::test]
async fn skip_invalid_serves_the_valid_folders() {
    let root = two_skills();
    write_skill(root.path(), "My_Notes", "my-notes", &[]);
    let provider = SkillsDirectoryProvider::builder([root.path()])
        .skip_invalid()
        .build()
        .unwrap();

    let uris = listed(&FastMCP::new("s").skill_source(provider)).await;

    assert_eq!(
        uris,
        ["skill://ops/deploy/SKILL.md", "skill://review/SKILL.md"]
    );
}

#[tokio::test]
async fn reload_serves_what_is_on_disk_now() {
    let root = two_skills();
    let provider = SkillsDirectoryProvider::new([root.path()]).unwrap();
    let mcp = FastMCP::new("s").skill_source(provider.clone());
    write_skill(root.path(), "later", "later", &[]);
    let before = listed(&mcp).await;

    provider.reload().await.unwrap();
    let after = listed(&mcp).await;

    assert_eq!((before.len(), after.len()), (2, 3));
}

#[tokio::test]
async fn a_reload_that_finds_an_invalid_folder_keeps_the_last_valid_skills() {
    let root = two_skills();
    let provider = SkillsDirectoryProvider::new([root.path()]).unwrap();
    let mcp = FastMCP::new("s").skill_source(provider.clone());
    write_skill(root.path(), "bad", "worse", &[]);

    let error = provider.reload().await.unwrap_err();

    assert!(error.to_string().contains("bad"));
    assert_eq!(listed(&mcp).await.len(), 2);
}

#[tokio::test]
async fn reload_on_request_follows_the_disk_and_logs_a_broken_edit() {
    let (logs, _guard) = Logs::capture();
    let root = two_skills();
    let provider = SkillsDirectoryProvider::builder([root.path()])
        .reload_on_request()
        .build()
        .unwrap();
    let mcp = FastMCP::new("s").skill_source(provider);
    write_skill(root.path(), "later", "later", &[]);
    let with_later = listed(&mcp).await;
    write_skill(root.path(), "bad", "worse", &[]);

    let kept = listed(&mcp).await;

    assert_eq!((with_later.len(), kept), (3, with_later));
    assert!(
        logs.messages()
            .contains(&"keeping the last valid skills".to_owned())
    );
}

/// A leading `~` is the home directory.  The home is a directory that is
/// absolute on every OS, since a Unix-style path is not absolute on Windows.
#[rstest]
#[case::home("~/skills", "skills")]
#[case::only_home("~", "")]
fn a_leading_tilde_is_the_home_directory(#[case] root: &str, #[case] below: &str) {
    let home = std::env::temp_dir();

    let expanded = expand_home(Path::new(root), Some(&home)).unwrap();

    assert_eq!(expanded, home.join(below));
}

#[test]
fn a_tilde_without_a_home_directory_is_an_error() {
    let error = expand_home(Path::new("~/skills"), None).unwrap_err();

    assert_eq!(
        error.to_string(),
        "cannot find the home directory that ~ names"
    );
}

#[test]
fn an_absolute_root_is_kept() {
    let absolute = std::env::temp_dir().join("skills");

    assert_eq!(expand_home(&absolute, None).unwrap(), absolute);
}

#[test]
fn a_relative_root_is_made_absolute() {
    let expanded = expand_home(Path::new("skills"), None).unwrap();

    assert_eq!(expanded, std::env::current_dir().unwrap().join("skills"));
}

#[test]
fn a_tilde_root_without_a_home_directory_fails_the_build() {
    let builder = SkillsDirectoryProvider::builder(["~/skills"]);

    let error = builder.build_with_home(None).unwrap_err();

    assert_eq!(
        error.to_string(),
        "cannot find the home directory that ~ names"
    );
}

/// The probe holds the first scan, so the sixteen refreshes that arrive
/// meanwhile all come after it started.  Once it is released, one of them
/// scans again and the other fifteen share that scan.
#[tokio::test]
async fn a_burst_of_refreshes_during_a_scan_costs_one_more_scan() {
    let root = two_skills();
    let provider = SkillsDirectoryProvider::new([root.path()]).unwrap();
    let before = provider.inner.probe.total();
    provider.inner.probe.hold();
    let mut first = std::pin::pin!(provider.refresh());
    assert!(futures::poll!(first.as_mut()).is_pending());

    let burst = futures::future::join_all((0..16).map(|_| provider.refresh()));
    let release = async { provider.inner.probe.release() };
    let (burst, first, ()) = futures::join!(burst, first, release);

    assert!(first.is_ok() && burst.iter().all(Result::is_ok));
    assert_eq!(provider.inner.probe.total() - before, 2);
}

#[tokio::test]
async fn reloads_never_scan_at_the_same_time() {
    let root = two_skills();
    let provider = SkillsDirectoryProvider::new([root.path()]).unwrap();

    let reloads = (0..8).map(|_| provider.reload());
    let results = futures::future::join_all(reloads).await;

    assert!(results.iter().all(Result::is_ok));
    assert_eq!(
        (provider.inner.probe.total(), provider.inner.probe.peak()),
        (9, 1)
    );
}

#[tokio::test]
async fn a_reload_after_a_change_serves_the_change() {
    let root = two_skills();
    let provider = SkillsDirectoryProvider::new([root.path()]).unwrap();
    write_skill(root.path(), "review", "review", &[("new.md", "N")]);

    provider.reload().await.unwrap();

    let skills = provider.inner.current.read().unwrap().clone();
    assert!(skills["review"].files().contains_key("new.md"));
}
