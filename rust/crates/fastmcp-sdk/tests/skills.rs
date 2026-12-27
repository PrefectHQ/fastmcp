//! Skills served by a server and read back through the client.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use fastmcp::{FastMCP, client::Client, skills::Skill};

/// A skill with a byte-order mark, CRLF line endings, a filename with a
/// space, and a binary file, which must all survive the trip byte for byte.
fn triage() -> Skill {
    Skill::new(
        "issue-triage",
        "Assign an incoming bug report to the team that owns it.",
        "Check for duplicates. For a new issue, choose an owner from routing.md.\n",
    )
    .unwrap()
    .file(
        "routing notes.md",
        "\u{feff}Login failures go to Identity.\r\n",
    )
    .unwrap()
    .file("logo.png", vec![0x89, b'P', b'N', b'G', 0x00, 0xff])
    .unwrap()
}

#[tokio::test]
async fn a_skill_round_trips_through_the_client() {
    let client = Client::connect(&FastMCP::new("Skills").skill(triage()))
        .await
        .unwrap();

    let listed = client.list_skills().await.unwrap();
    let read = client.read_skill(&listed[0].uri).await.unwrap();

    assert_eq!(
        (listed[0].uri.as_str(), read),
        ("skill://issue-triage/SKILL.md", triage())
    );
    client.close().await.unwrap();
}

#[test]
fn a_skill_written_to_a_directory_reads_back() {
    let temp = tempfile::TempDir::new().unwrap();
    let root = temp.path().join("issue-triage");
    for (path, content) in triage().files() {
        std::fs::create_dir_all(&root).unwrap();
        std::fs::write(root.join(path), content).unwrap();
    }

    assert_eq!(Skill::from_directory(&root).unwrap(), triage());
}
