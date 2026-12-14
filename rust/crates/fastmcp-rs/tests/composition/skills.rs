//! A mounted server's skills, served by its parent's skills extension.

use std::{
    collections::BTreeMap,
    sync::atomic::{AtomicUsize, Ordering},
};

use fastmcp::{
    FastMCP,
    auth::{AuthMiddleware, restrict_tag},
    middleware::{Message, MessageNext, Middleware, Reply, RequestError},
    skills::{Skill, SkillCatalogProvider},
    visibility::Match,
};
use rstest::rstest;

use super::{connect, read_text};

fn skilled() -> FastMCP {
    let skill = |name: &str| Skill::new(name, "Sort bugs.", "Check for duplicates.\n").unwrap();
    FastMCP::new("child")
        .list_page_size(1)
        .skills([skill("triage"), skill("review")])
}

#[rstest]
#[case::namespaced(Some("ns"), "skill://ns/triage/SKILL.md")]
#[case::bare(None, "skill://triage/SKILL.md")]
#[tokio::test]
async fn a_mounted_servers_skills_are_listed_got_and_read(
    #[case] namespace: Option<&str>,
    #[case] uri: &str,
) {
    let parent = FastMCP::new("parent").mount(&skilled(), namespace);
    let client = connect(&parent).await;

    let listed = client.list_skills().await.unwrap();
    let got = client.get_skill(uri).await.unwrap();
    let read = client.read_resource(uri).await.unwrap();
    client.close().await.unwrap();

    let uris: Vec<_> = listed.iter().map(|skill| skill.uri.as_str()).collect();
    assert_eq!(
        (uris.len(), uris.contains(&uri), got.uri, read_text(&read).0),
        (2, true, uri.to_owned(), uri.to_owned())
    );
}

/// Fails every `skills/list` with an unexpected error that names a secret.
struct Refuses;

impl Middleware for Refuses {
    async fn on_request(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        if message.method() == "skills/list" {
            return Err(std::io::Error::other("the skill index is at db://secret").into());
        }
        next.run(message).await
    }
}

#[rstest]
#[case::masked(true, "the request failed with an unexpected error")]
#[case::shown(false, "the skill index is at db://secret")]
#[tokio::test]
async fn a_child_that_refuses_its_skills_list_shows_none_as_it_masks(
    #[case] child_masks: bool,
    #[case] reason: &str,
) {
    let child = skilled()
        .mask_error_details(child_masks)
        .middleware(Refuses);
    let parent = FastMCP::new("parent").mount(&child, Some("ns"));
    let client = connect(&parent).await;

    let listed = client.list_skills().await.unwrap();
    let got = client.get_skill("skill://ns/triage/SKILL.md").await;
    client.close().await.unwrap();

    let got = got.unwrap_err().to_string();
    assert_eq!(
        (listed.len(), got.contains(reason), got.contains("secret")),
        (0, true, !child_masks)
    );
}

fn changing_child() -> FastMCP {
    let generation = AtomicUsize::new(1);
    let source = SkillCatalogProvider::new(move |_| {
        let version = generation.fetch_add(1, Ordering::SeqCst);
        async move {
            let review = Skill::new("review", format!("Review {version}"), "Read notes.")?
                .file("notes.md", "Related changes.")?;
            let test = Skill::new("test", format!("Test {version}"), "Run checks.")?;
            Ok(BTreeMap::from([
                ("review".into(), review),
                ("test".into(), test),
            ]))
        }
    });
    FastMCP::new("child").list_page_size(1).skill_source(source)
}

#[tokio::test]
async fn a_mounted_listing_uses_one_live_catalog_across_pages() {
    let child =
        changing_child().middleware(AuthMiddleware::new(restrict_tag("private", ["staff"])));
    let parent = FastMCP::new("parent").mount(&child, Some("team"));
    let client = connect(&parent).await;

    let listed = client.list_skills().await.unwrap();
    let next = client
        .get_skill("skill://team/review/SKILL.md")
        .await
        .unwrap();
    client.close().await.unwrap();

    assert_eq!(listed[0].frontmatter.description, "Review 1");
    assert_eq!(listed[1].frontmatter.description, "Test 1");
    assert_eq!(next.frontmatter.description, "Review 2");
}

fn with_notes(notes: &str) -> Skill {
    Skill::new("review", "Review changes.", "Read notes.")
        .unwrap()
        .file("notes.md", notes)
        .unwrap()
}

#[tokio::test]
async fn nested_mounts_forward_every_file_of_the_first_skill_at_a_path() {
    let first = FastMCP::new("one").skill(with_notes("first"));
    let second = FastMCP::new("two").skill(with_notes("second"));
    let team = FastMCP::new("team")
        .mount(&first, None)
        .mount(&second, None);
    let org = FastMCP::new("org").mount(&team, Some("team"));
    let parent = FastMCP::new("parent").mount(&org, Some("org"));
    let client = connect(&parent).await;

    let listed = client.list_skills().await.unwrap();
    let skill = client
        .read_skill("skill://org/team/review/SKILL.md")
        .await
        .unwrap();
    client.close().await.unwrap();

    assert_eq!(listed.len(), 1);
    assert_eq!(listed[0].uri, "skill://org/team/review/SKILL.md");
    assert_eq!(skill, with_notes("first"));
}

#[tokio::test]
async fn hiding_a_mounted_file_removes_the_whole_skill_from_discovery() {
    let child = FastMCP::new("child").skill(with_notes("notes"));
    let parent = FastMCP::new("parent")
        .mount(&child, Some("team"))
        .disable(Match::default().names(["skill://team/review/notes.md"]));
    let client = connect(&parent).await;

    let listed = client.list_skills().await.unwrap();
    let got = client.get_skill("skill://team/review/SKILL.md").await;
    client.close().await.unwrap();

    assert_eq!(listed.len(), 0);
    assert!(got.is_err());
}

#[tokio::test]
async fn a_source_can_check_a_skill_file_while_its_catalog_is_loading() {
    let source = SkillCatalogProvider::new(|ctx| async move {
        let auth = AuthMiddleware::new(restrict_tag("private", ["staff"]));
        let request = fastmcp::protocol::ReadResourceRequestParams::new("skill://review/notes.md");
        let result = auth.check_resource_access(&request, &ctx).await;
        assert!(result.is_err());
        Ok(BTreeMap::from([("review".into(), with_notes("notes"))]))
    });
    let child = FastMCP::new("child").skill_source(source);
    let parent = FastMCP::new("parent").mount(&child, None);
    let client = connect(&parent).await;

    let listed = tokio::time::timeout(std::time::Duration::from_secs(2), client.list_skills())
        .await
        .unwrap()
        .unwrap();
    client.close().await.unwrap();
    assert_eq!(listed[0].uri, "skill://review/SKILL.md");
}
