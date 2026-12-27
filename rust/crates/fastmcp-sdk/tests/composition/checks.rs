//! A mounted server gets the checks it would get if it were served alone.

use fastmcp::{Error, FastMCP, client::Client, providers::OnDuplicate};

use super::{connect, echo};

#[derive(Clone)]
struct Db;

/// A server with a tool that needs state it never registered.
fn stateless() -> FastMCP {
    FastMCP::new("child").tool(echo("needs").requires_state::<Db>())
}

/// A server that registered a tool twice under the error policy.
fn duplicated() -> FastMCP {
    FastMCP::new("child")
        .on_duplicate(OnDuplicate::Error)
        .tool(echo("dup"))
        .tool(echo("dup"))
}

#[rstest::rstest]
#[case::missing_state(stateless())]
#[case::duplicate(duplicated())]
#[tokio::test]
async fn a_parent_fails_to_serve_as_its_mounted_child_would(#[case] child: FastMCP) {
    let parent = FastMCP::new("parent").mount(&child, Some("c"));

    let alone = Client::connect(&child).await.err().map(|e| e.to_string());
    let through = Client::connect(&parent).await.err().map(|e| e.to_string());

    assert_eq!((through.is_some(), through), (true, alone));
}

#[tokio::test]
async fn a_serving_parent_refuses_a_child_that_could_not_serve() {
    let parent = FastMCP::new("parent");
    let client = connect(&parent).await;

    let mounted = parent.handle().mount(&stateless(), Some("c"));
    let tools = client.list_tools().await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        (
            matches!(mounted, Err(Error::MissingState { .. })),
            tools.len()
        ),
        (true, 0)
    );
}
