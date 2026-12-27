//! Which provider's prompt or resource a get or a read reaches, and which
//! one the parent's `AuthMiddleware` checks: the same one, found by a
//! lookup of the name or URI rather than by the lists, as in Python.

use fastmcp::{
    Context, FastMCP,
    auth::{AuthCheck, AuthMiddleware, restrict_tag},
    client::Client,
    middleware::{Middleware, Next, RequestError},
    prompts::{Arguments, Prompt},
    protocol,
    resources::{Params, Resource},
};
use serde_json::json;

fn prompt(name: &str, reply: &'static str) -> Prompt {
    Prompt::new(name, move |_: Context, _: Arguments| async move { reply })
}

fn text(uri: &str, reply: &'static str) -> Resource {
    Resource::new(uri, move |_: Context, _: Params| async move { reply }).unwrap()
}

/// Leaves the prompt `p` and the resource `notes://p` out of the lists.
struct HidesP;

impl Middleware for HidesP {
    async fn on_list_prompts(
        &self,
        ctx: Context,
        next: Next<(), Vec<protocol::Prompt>>,
    ) -> Result<Vec<protocol::Prompt>, RequestError> {
        let mut prompts = next.run((), ctx).await?;
        prompts.retain(|prompt| prompt.name != "p");
        Ok(prompts)
    }

    async fn on_list_resources(
        &self,
        ctx: Context,
        next: Next<(), Vec<protocol::Resource>>,
    ) -> Result<Vec<protocol::Resource>, RequestError> {
        let mut resources = next.run((), ctx).await?;
        resources.retain(|resource| resource.uri != "notes://p");
        Ok(resources)
    }
}

/// What a client with no token gets and reads of `p` and `notes://p`.
async fn served(parent: &FastMCP, name: &str, uri: &str) -> (String, String) {
    let client = Client::connect(parent).await.unwrap();
    let got = client.get_prompt(name, json!({})).await;
    let read = client.read_resource(uri).await;
    client.close().await.unwrap();
    let got = got.map_or_else(
        |error| error.to_string(),
        |got| format!("{:?}", got.messages),
    );
    let read = read.map_or_else(
        |error| error.to_string(),
        |read| format!("{:?}", read.contents),
    );
    (got, read)
}

#[tokio::test]
async fn the_parents_auth_middleware_checks_the_prompt_and_resource_that_would_be_served() {
    let a = FastMCP::new("a")
        .middleware(HidesP)
        .prompt(prompt("p", "from a").tags(["admin"]))
        .resource(text("notes://p", "from a").tags(["admin"]));
    let b = FastMCP::new("b")
        .prompt(prompt("p", "from b"))
        .resource(text("notes://p", "from b"));
    let parent = FastMCP::new("parent")
        .middleware(AuthMiddleware::new(restrict_tag("admin", ["admin"])))
        .mount(&a, None)
        .mount(&b, None);

    let (got, read) = served(&parent, "p", "notes://p").await;

    assert_eq!(
        (
            got.contains("Authorization failed"),
            read.contains("Authorization failed")
        ),
        (true, true),
        "{got} {read}"
    );
}

#[tokio::test]
async fn a_mounted_server_with_an_auth_middleware_leaves_what_it_lacks_to_later_providers() {
    let allow = AuthCheck::new(|_: &fastmcp::auth::AuthContext<'_>| true);
    let a = FastMCP::new("a")
        .middleware(AuthMiddleware::new(allow))
        .mount(&FastMCP::new("empty"), None);
    let b = FastMCP::new("b")
        .prompt(prompt("q", "from b"))
        .resource(text("notes://q", "from b"));
    let parent = FastMCP::new("parent").mount(&a, None).mount(&b, None);

    let (got, read) = served(&parent, "q", "notes://q").await;

    assert_eq!(
        (got.contains("from b"), read.contains("from b")),
        (true, true),
        "{got} {read}"
    );
}
