//! Auth checks on mounted components, as Python's mount applies them: the
//! child's own checks and `AuthMiddleware` where the child serves, and the
//! parent's `AuthMiddleware` on what the parent lists and serves.

use std::collections::HashMap;

use fastmcp::{
    AccessToken, Context, FastMCP,
    auth::{AuthMiddleware, AuthProvider, VerifyError, require_scopes, restrict_tag},
    client::Client,
    prompts::{Arguments, Prompt},
    resources::{Params, Resource},
    tools::Tool,
    transport::HttpConfig,
};
use rstest::rstest;
use serde_json::{Value, json};
use tokio::net::TcpListener;

/// Accepts `reader`, with the scope `read`, and `admin`, with `read` and
/// `admin`.
#[derive(Clone)]
struct Tokens(HashMap<&'static str, AccessToken>);

impl Tokens {
    fn new() -> Self {
        let token = |name: &str, scopes: &[&str]| {
            AccessToken::new(name, "client", scopes.iter().map(|s| (*s).to_owned()))
        };
        Self(HashMap::from([
            ("reader", token("reader", &["read"])),
            ("admin", token("admin", &["read", "admin"])),
        ]))
    }
}

impl AuthProvider for Tokens {
    fn verify_token(
        &self,
        token: &str,
    ) -> impl Future<Output = Result<AccessToken, VerifyError>> + Send {
        let found = self.0.get(token).cloned();
        std::future::ready(found.ok_or_else(|| VerifyError::invalid("unknown")))
    }
}

/// A client with `token` of `mcp` served over HTTP with [`Tokens`], and
/// the sender that stops the server when dropped.
pub(super) async fn client(
    mcp: FastMCP,
    token: &str,
) -> (Client, tokio::sync::oneshot::Sender<()>) {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("http://{}/mcp", listener.local_addr().unwrap());
    let (stop, stopped) = tokio::sync::oneshot::channel::<()>();
    let mcp = mcp.auth(Tokens::new());
    tokio::spawn(async move {
        let shutdown = async move { drop(stopped.await) };
        mcp.serve_http(listener, HttpConfig::default(), shutdown)
            .await
    });
    let client = Client::builder().bearer_token(token).connect(url.as_str());
    (client.await.unwrap(), stop)
}

fn tool(name: &str) -> Tool {
    Tool::new(name, |_: Context, _: fastmcp::protocol::JsonObject| async {
        "ran"
    })
}

fn text(uri: &str) -> Resource {
    Resource::new(uri, |_: Context, _: Params| async { "text" }).unwrap()
}

fn prompt(name: &str) -> Prompt {
    Prompt::new(name, |_: Context, _: Arguments| async { "hello" })
}

/// A child with one component of each kind open to every caller, and one
/// that only `admin` passes.
fn child() -> FastMCP {
    let admin = || require_scopes(["admin"]);
    FastMCP::new("child")
        .tool(tool("search"))
        .tool(tool("purge").auth(admin()))
        .tool(tool("tagged").tags(["admin"]))
        .resource(text("notes://public"))
        .resource(text("notes://audit").auth(admin()))
        .resource(text("files://{id}"))
        .prompt(prompt("greet"))
        .prompt(prompt("confess").auth(admin()))
}

/// What `client` sees: the tools, resources, template and prompts it
/// lists, and whether it may call, read or get each of them.
async fn seen(client: &Client) -> Value {
    let tools = client.list_tools().await.unwrap();
    let resources = client.list_resources().await.unwrap();
    let templates = client.list_resource_templates().await.unwrap();
    let prompts = client.list_prompts().await.unwrap();
    let template = templates
        .first()
        .map(|template| template.uri_template.clone());
    let read = client.read_resource("files://c/7").await.is_ok();
    let mut seen =
        json!({ "tools": [], "resources": [], "prompts": [], "template": [template, read] });
    for name in ["c_search", "c_purge", "c_tagged"] {
        let listed = tools.iter().any(|tool| tool.name == name);
        let called = client.call_tool_raw(name, json!({})).await;
        let ran = called.is_ok_and(|result| result.is_error != Some(true));
        seen["tools"]
            .as_array_mut()
            .unwrap()
            .push(json!([name, listed, ran]));
    }
    for uri in ["notes://c/public", "notes://c/audit"] {
        let listed = resources.iter().any(|resource| resource.uri == uri);
        let read = client.read_resource(uri).await.is_ok();
        seen["resources"]
            .as_array_mut()
            .unwrap()
            .push(json!([uri, listed, read]));
    }
    for name in ["c_greet", "c_confess"] {
        let listed = prompts.iter().any(|prompt| prompt.name == name);
        let got = client.get_prompt(name, json!({})).await.is_ok();
        seen["prompts"]
            .as_array_mut()
            .unwrap()
            .push(json!([name, listed, got]));
    }
    seen
}

/// What a caller sees of [`child`] when the open components are open to
/// it, the `admin` ones are when `admin` is set, and the tool tagged
/// `admin` is when `tagged` is set.
fn expected(admin: bool, tagged: bool) -> Value {
    json!({
        "tools": [["c_search", true, true], ["c_purge", admin, admin], ["c_tagged", tagged, tagged]],
        "resources": [["notes://c/public", true, true], ["notes://c/audit", admin, admin]],
        "prompts": [["c_greet", true, true], ["c_confess", admin, admin]],
        "template": ["files://c/{id}", true],
    })
}

/// What a caller sees of [`child`] when nothing is open to it.
fn nothing() -> Value {
    json!({
        "tools": [["c_search", false, false], ["c_purge", false, false], ["c_tagged", false, false]],
        "resources": [["notes://c/public", false, false], ["notes://c/audit", false, false]],
        "prompts": [["c_greet", false, false], ["c_confess", false, false]],
        "template": [null, false],
    })
}

#[rstest]
#[case::reader("reader", expected(false, true))]
#[case::admin("admin", expected(true, true))]
#[tokio::test]
async fn a_mounted_component_is_served_only_to_callers_its_own_checks_allow(
    #[case] token: &str,
    #[case] expected: Value,
) {
    let parent = FastMCP::new("parent").mount(&child(), Some("c"));
    let (client, _stop) = client(parent, token).await;

    assert_eq!(seen(&client).await, expected);
}

#[rstest]
#[case::reader("reader", expected(false, false))]
#[case::admin("admin", expected(true, true))]
#[tokio::test]
async fn a_parents_auth_middleware_checks_mounted_components(
    #[case] token: &str,
    #[case] expected: Value,
) {
    let parent = FastMCP::new("parent")
        .middleware(AuthMiddleware::new(restrict_tag("admin", ["admin"])))
        .mount(&child(), Some("c"));
    let (client, _stop) = client(parent, token).await;

    assert_eq!(seen(&client).await, expected);
}

#[rstest]
#[case::reader("reader", nothing())]
#[case::admin("admin", expected(true, true))]
#[tokio::test]
async fn the_mounted_servers_auth_middleware_checks_what_it_serves_through_the_parent(
    #[case] token: &str,
    #[case] expected: Value,
) {
    let child = child().middleware(AuthMiddleware::new(require_scopes(["admin"])));
    let parent = FastMCP::new("parent").mount(&child, Some("c"));
    let (client, _stop) = client(parent, token).await;

    assert_eq!(seen(&client).await, expected);
}

/// A tool that calls the tool its `name` argument names through
/// `ServerHandle::call_tool`, and says whether it ran.
fn relay() -> Tool {
    Tool::new(
        "relay",
        |ctx: Context, args: fastmcp::protocol::JsonObject| async move {
            let name = args["name"].as_str().unwrap_or_default().to_owned();
            let params = fastmcp::protocol::CallToolRequestParams::new(name.clone());
            match ctx.server().call_tool(params, ctx.clone()).await {
                Ok(_) => "ran".to_owned(),
                Err(error) => error.to_string().replace(&name, "NAME"),
            }
        },
    )
}

async fn relayed(client: &Client, name: &str) -> String {
    let result = client.call_tool_raw("relay", json!({ "name": name })).await;
    result.unwrap().content[0].as_text().unwrap().text.clone()
}

#[tokio::test]
async fn an_in_process_call_of_a_mounted_tool_passes_the_parents_auth_middleware() {
    let parent = FastMCP::new("parent")
        .middleware(AuthMiddleware::new(restrict_tag("admin", ["admin"])))
        .tool(relay())
        .mount(&child(), Some("c"));
    let (client, _stop) = client(parent, "reader").await;

    let seen = (
        relayed(&client, "c_search").await,
        relayed(&client, "c_tagged").await,
        relayed(&client, "c_nothing").await,
    );

    assert_eq!(seen.0, "ran");
    assert_eq!(seen.1, seen.2);
}

#[rstest]
#[tokio::test]
async fn a_mounted_servers_auth_middleware_refuses_with_its_own_text(
    #[values(true, false)] child_masks: bool,
) {
    let child = child()
        .mask_error_details(child_masks)
        .middleware(AuthMiddleware::new(require_scopes(["admin"])));
    let parent = FastMCP::new("parent").mount(&child, Some("c"));
    let (client, _stop) = client(parent, "reader").await;

    let called = client.call_tool_raw("c_search", json!({})).await.unwrap();
    let got = client.get_prompt("c_greet", json!({})).await.unwrap_err();

    assert_eq!(
        (called.content[0].as_text().unwrap().text.as_str(), got.to_string()),
        (
            "Authorization failed for tool 'search': insufficient scope (required: admin)",
            "Authorization failed for prompt 'greet': insufficient scope (required: admin) (-32603)"
                .to_owned()
        )
    );
}
