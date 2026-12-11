//! Which changes to a mounted server a listener on the parent hears: those
//! to components the mounted server's checks and `AuthMiddleware` show it,
//! decided under the names the parent lists them by.

use fastmcp::{
    Context, FastMCP,
    auth::{AuthCheck, AuthContext, AuthMiddleware, Component, require_scopes},
    client::Client,
    prompts::{Arguments, Prompt},
    protocol::JsonObject,
    resources::{Params, Resource},
    tools::Tool,
};
use rstest::rstest;
use tokio::sync::mpsc;

/// A client of `parent` with no token, and the kinds of list change it
/// hears, in order.
async fn listening(parent: &FastMCP) -> (Client, mpsc::UnboundedReceiver<String>) {
    let (sender, heard) = mpsc::unbounded_channel();
    let tell = |kind: &'static str| {
        let sender = sender.clone();
        move || drop(sender.send(kind.to_owned()))
    };
    let client = Client::builder()
        .on_tool_list_changed(tell("tools"))
        .on_prompt_list_changed(tell("prompts"))
        .on_resource_list_changed(tell("resources"))
        .connect(parent)
        .await
        .unwrap();
    (client, heard)
}

fn tool(name: &str) -> Tool {
    Tool::new(name, |_: Context, _: JsonObject| async { "ran" })
}

/// A component a test adds to a mounted server, and the list change a
/// listener hears of it by.
#[derive(Clone, Copy)]
enum Added {
    Tool,
    Prompt,
    Resource,
    Template,
}

impl Added {
    fn to(self, child: &FastMCP) {
        let handle = child.handle();
        let read = |_: Context, _: Params| async { "text" };
        match self {
            Self::Tool => handle.add_tool(tool("t")).unwrap(),
            Self::Prompt => handle
                .add_prompt(Prompt::new("p", |_: Context, _: Arguments| async { "p" }))
                .unwrap(),
            Self::Resource => handle
                .add_resource(Resource::new("data://r", read).unwrap())
                .unwrap(),
            Self::Template => handle
                .add_resource(Resource::new("data://{id}", read).unwrap())
                .unwrap(),
        }
    }

    /// The list change the parent announces after `self` is added, which a
    /// listener that hears nothing of `self` hears first.
    fn announced(self) -> &'static str {
        match self {
            Self::Tool => "prompts",
            _ => "tools",
        }
    }

    fn heard(self) -> &'static str {
        match self {
            Self::Tool => "tools",
            Self::Prompt => "prompts",
            Self::Resource | Self::Template => "resources",
        }
    }
}

/// The first list change a listener on `parent` hears after `added` is
/// added to `child` and then `parent` announces a change to its tools,
/// or, when `added` is a tool, to its prompts.
async fn first_heard(parent: &FastMCP, child: &FastMCP, added: Added) -> Option<String> {
    let (client, mut heard) = listening(parent).await;
    added.to(child);
    match added {
        Added::Tool => parent.handle().notify_prompts_changed(),
        _ => parent.handle().notify_tools_changed(),
    }
    let first = heard.recv().await;
    client.close().await.unwrap();
    first
}

#[rstest]
#[tokio::test]
async fn a_listener_does_not_hear_of_a_change_the_mounted_servers_auth_middleware_hides(
    #[values(Some("c"), None)] namespace: Option<&str>,
    #[values(Added::Tool, Added::Resource)] added: Added,
) {
    let child = FastMCP::new("child").middleware(AuthMiddleware::new(require_scopes(["admin"])));
    let parent = FastMCP::new("parent").mount(&child, namespace);

    let first = first_heard(&parent, &child, added).await;

    assert_eq!(first.as_deref(), Some(added.announced()));
}

/// Allows only what a server mounted in the namespace `c`, with the tool
/// `t` renamed `renamed`, lists to its parent.
fn mounted_names() -> AuthCheck {
    AuthCheck::new(|ctx: &AuthContext<'_>| match ctx.component {
        Component::Tool(tool) => tool.name == "c_renamed",
        Component::Prompt(prompt) => prompt.name == "c_p",
        Component::Resource(resource) => resource.uri == "data://c/r",
        Component::ResourceTemplate(template) => template.uri_template == "data://c/{id}",
        _ => false,
    })
}

#[rstest]
#[case::tool(Added::Tool)]
#[case::prompt(Added::Prompt)]
#[case::resource(Added::Resource)]
#[case::template(Added::Template)]
#[tokio::test]
async fn a_listener_hears_of_a_change_by_the_name_the_parent_lists(#[case] added: Added) {
    let child = FastMCP::new("child");
    let parent = FastMCP::new("parent")
        .middleware(AuthMiddleware::new(mounted_names()))
        .mount_with_tool_names(&child, Some("c"), [("t", "renamed")]);

    let first = first_heard(&parent, &child, added).await;

    assert_eq!(first.as_deref(), Some(added.heard()));
}
