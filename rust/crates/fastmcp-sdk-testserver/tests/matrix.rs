//! One scenario over every way a client reaches a server: in memory, over a
//! child process's stdio, and over Streamable HTTP to a child process, and
//! a target the client cannot reach.
//!
//! Each child process exits normally at the end of its test, because a
//! killed process writes no coverage profile.  Over stdio,
//! `client.close().await` closes the server's standard input and waits for
//! it to exit.  Over HTTP the server reads standard input only to know when
//! to stop, so the test closes it after the client closes.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::process::{ExitStatus, Stdio};

use fastmcp::client::{Client, ClientError};
use fastmcp_sdk_testserver::server;
use rstest::rstest;
use serde_json::json;
use tokio::{
    io::{AsyncBufReadExt, BufReader},
    process::{Child, ChildStderr, Command},
};

#[derive(Debug)]
enum Transport {
    Memory,
    Stdio,
    Http,
}

fn testserver(transport: &str) -> Command {
    let mut command = Command::new(env!("CARGO_BIN_EXE_fastmcp-sdk-testserver"));
    command.env("FASTMCP_TRANSPORT", transport);
    command
}

/// Reads the server's log until it says where it listens, and returns that
/// URL.  The rest of the log is drained on a task, so the server never
/// blocks on a full pipe.
async fn listening_url(stderr: ChildStderr) -> String {
    let mut lines = BufReader::new(stderr).lines();
    let mut url = None;
    while url.is_none() {
        let line = lines.next_line().await.unwrap().unwrap();
        url = line
            .split_once("listening on ")
            .map(|(_, url)| url.to_owned());
    }
    tokio::spawn(async move { while let Ok(Some(_)) = lines.next_line().await {} });
    url.unwrap()
}

/// A client connected over one transport, and the HTTP server's process,
/// which the client does not own.
struct Connected {
    client: Client,
    http_server: Option<Child>,
}

impl Connected {
    async fn open(transport: Transport) -> Connected {
        match transport {
            Transport::Memory => Connected {
                client: Client::connect(&server().unwrap()).await.unwrap(),
                http_server: None,
            },
            Transport::Stdio => Connected {
                client: Client::connect(testserver("stdio")).await.unwrap(),
                http_server: None,
            },
            Transport::Http => {
                let mut command = testserver("http");
                command
                    .env("FASTMCP_PORT", "0")
                    .stdin(Stdio::piped())
                    .stdout(Stdio::null())
                    .stderr(Stdio::piped())
                    .kill_on_drop(true);
                let mut child = command.spawn().unwrap();
                let url = listening_url(child.stderr.take().unwrap()).await;
                Connected {
                    client: Client::connect(url.as_str()).await.unwrap(),
                    http_server: Some(child),
                }
            }
        }
    }

    /// Closes the client, stops the HTTP server if there is one, and
    /// returns its exit status.
    async fn close(self) -> Option<ExitStatus> {
        self.client.close().await.unwrap();
        let mut child = self.http_server?;
        drop(child.stdin.take());
        Some(child.wait().await.unwrap())
    }
}

#[rstest]
#[case::memory(Transport::Memory)]
#[case::stdio(Transport::Stdio)]
#[case::http(Transport::Http)]
#[tokio::test]
async fn a_client_uses_every_kind_of_component(#[case] transport: Transport) {
    let connected = Connected::open(transport).await;
    let client = &connected.client;

    let name = client.server_info().unwrap().name.clone();
    let sum = client.call_tool("add", json!({"a": 2, "b": 3})).await;
    let echoed = client.call_tool("echo", json!({"text": "hi"})).await;
    let region = client.read_resource("config://region").await;
    let greeting = client.get_prompt("greet", json!({"name": "Ada"})).await;
    let nameless = client.get_prompt("greet", json!({})).await;
    let review = client.read_skill("skill://review/SKILL.md").await;
    let status = connected.close().await;

    let region = serde_json::to_value(region.unwrap().contents).unwrap();
    let greeting = serde_json::to_value(greeting.unwrap()).unwrap();
    assert_eq!(name, "testserver");
    assert_eq!(sum.unwrap().data::<i64>().unwrap(), 5);
    assert_eq!(echoed.unwrap().text(), Some("hi"));
    assert_eq!(region[0]["text"], "eu-west");
    assert_eq!(
        greeting["messages"][0]["content"]["text"],
        "Say hello to Ada."
    );
    assert!(nameless.is_err());
    assert_eq!(review.unwrap().files()["checklist.md"], b"- Tests pass\n");
    assert!(status.is_none_or(|status| status.success()), "{status:?}");
}

/// This test shares a binary with the HTTP case so that one binary runs
/// both paths of the client's URL check.  Split across two binaries, the
/// coverage gate counts a line of that check as missed.
#[tokio::test]
async fn a_string_that_is_not_an_http_url_is_an_unsupported_target() {
    let error = Client::connect("stdio://server").await.unwrap_err();

    assert!(
        matches!(&error, ClientError::UnsupportedTarget(target) if target == "stdio://server"),
        "{error}"
    );
}
