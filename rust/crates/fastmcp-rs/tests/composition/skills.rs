//! A mounted server's skills, served by its parent's skills extension.

use fastmcp::{
    FastMCP,
    middleware::{Message, MessageNext, Middleware, Reply, RequestError},
    skills::Skill,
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
