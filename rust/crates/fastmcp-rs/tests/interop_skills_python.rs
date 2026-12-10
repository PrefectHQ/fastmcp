//! fastmcp-rs and Python's `fastmcp` read each other's skills byte for byte, in
//! both directions.  The Python peer is `interop/skills_python.py`, run with
//! `uv run --script`, which installs the `fastmcp` version pinned in the
//! script.  Every test here is ignored because it needs uv and network
//! access; `just interop` runs them.
//!
//! The Rust client reaches the Python server over stdio.  The Python client
//! reaches the Rust server over HTTP, served in this process, because a
//! test binary writes its own output to standard output and cannot serve
//! stdio.

#![cfg(all(feature = "http-client", feature = "http-server"))]
#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::{collections::BTreeMap, future::Future, process::Stdio, time::Duration};

use base64::{Engine, engine::general_purpose::STANDARD};
use fastmcp::{FastMCP, client::Client, skills::Skill, transport::HttpConfig};
use tokio::{net::TcpListener, process::Command, sync::oneshot};

const SCRIPT: &str = concat!(
    env!("CARGO_MANIFEST_DIR"),
    "/../../interop/skills_python.py"
);

/// These must stay equal to FILES in `interop/skills_python.py`.  They
/// cover a byte-order mark and CRLF line ends in SKILL.md, a space and a
/// plus sign in file names, and bytes that are not UTF-8.
const FILES: [(&str, &[u8]); 4] = [
    (
        "SKILL.md",
        b"\xef\xbb\xbf---\r\nname: review\r\ndescription: Review code.\r\n---\r\n\r\nRead guide one.md.\r\n",
    ),
    ("guide one.md", b"Use tests.\r\n"),
    ("a+b.md", b"A plus sign in the file name.\n"),
    ("data.bin", &[0, 255, 13, 10]),
];

const LISTED: [&str; 2] = ["skill://checkout/SKILL.md", "skill://review/SKILL.md"];

/// Bounds a run whose first uv call downloads Python's `fastmcp`.
async fn bounded<T>(run: impl Future<Output = T>) -> T {
    tokio::time::timeout(Duration::from_secs(180), run)
        .await
        .unwrap()
}

/// Each file's bytes in base64, the form the Python peer prints them in.
fn encoded<'a>(files: impl IntoIterator<Item = (&'a str, &'a [u8])>) -> BTreeMap<String, String> {
    files
        .into_iter()
        .map(|(path, data)| (path.to_owned(), STANDARD.encode(data)))
        .collect()
}

fn uv(args: &[&str]) -> Command {
    let mut command = Command::new("uv");
    command
        .args(["run", "--quiet", "--script", SCRIPT])
        .args(args)
        .stderr(Stdio::inherit())
        .kill_on_drop(true);
    command
}

#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn the_rust_client_reads_python_skills_across_pages() {
    let client = bounded(Client::connect(uv(&["serve"]))).await.unwrap();

    let listed = bounded(client.list_skills()).await.unwrap();
    let read = bounded(client.read_skill("skill://review/SKILL.md"))
        .await
        .unwrap();
    client.close().await.unwrap();

    // Both ports sort skills/list by URI, so the order is compared as well.
    let uris: Vec<&str> = listed.iter().map(|skill| skill.uri.as_str()).collect();
    let files = read.files().iter().map(|(p, d)| (p.as_str(), d.as_slice()));
    assert_eq!((uris, encoded(files)), (LISTED.to_vec(), encoded(FILES)));
}

/// The Rust server, with one skill per `skills/list` page so that the
/// Python client must follow the cursor.
fn rust_server() -> FastMCP {
    FastMCP::new("Rust Skills")
        .list_page_size(1)
        .skill(Skill::from_files(FILES).unwrap())
        .skill(Skill::new("checkout", "Check out a cart.", "Confirm the cart.").unwrap())
}

/// Serves the Rust server over HTTP on a free port, runs the Python peer
/// with `args` and the server's URL, and decodes the JSON it prints.
async fn python<T: serde::de::DeserializeOwned>(args: &[&str]) -> T {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("http://{}/mcp", listener.local_addr().unwrap());
    let (stop, stopped) = oneshot::channel::<()>();
    let shutdown = async move { drop(stopped.await) };
    let server = rust_server();
    let serving = tokio::spawn(async move {
        server
            .serve_http(listener, HttpConfig::default(), shutdown)
            .await
    });

    let output = bounded(uv(&[args, &[url.as_str()]].concat()).output()).await;
    drop(stop);
    bounded(serving).await.unwrap().unwrap();

    let output = output.unwrap();
    assert!(
        output.status.success(),
        "the Python peer exited with {}",
        output.status
    );
    serde_json::from_slice(&output.stdout).unwrap()
}

#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn the_python_client_lists_rust_skills_across_pages() {
    let listed: Vec<String> = python(&["list"]).await;

    assert_eq!(listed, LISTED);
}

/// `extension` reads the skill through `skills/get`; `manifest` reads the
/// `_manifest` resource, as Python does for a server without the extension.
#[rstest::rstest]
#[case::extension("extension")]
#[case::manifest("manifest")]
#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn the_python_client_reads_rust_skills(#[case] mode: &str) {
    let read: BTreeMap<String, String> = python(&["read", "skill://review/SKILL.md", mode]).await;

    assert_eq!(read, encoded(FILES));
}
