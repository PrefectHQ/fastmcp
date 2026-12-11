//! Auth checks on components and `AuthMiddleware`, through clients that
//! send bearer tokens to a server on a socket, with Python `FastMCP`'s
//! authorization tests as the checklist.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

#[cfg(feature = "http-client")]
use std::collections::HashMap;

#[cfg(feature = "http-client")]
use fastmcp::{
    AccessToken,
    auth::{AuthProvider, AuthorizationError, VerifyError, require_roles, restrict_tag},
    protocol::{ArgumentInfo, CompleteRequestParams, Reference},
    transport::HttpConfig,
};
use fastmcp::{
    Context, FastMCP,
    auth::{AuthCheck, AuthContext, AuthMiddleware, Component, require_scopes},
    client::Client,
    prompts::{Arguments, Prompt},
    resources::{Params, Resource},
    skills::Skill,
    tools::Tool,
};
use rstest::rstest;
#[cfg(feature = "http-client")]
use serde_json::{Value, json};
#[cfg(feature = "http-client")]
use tokio::net::TcpListener;

/// Accepts each token in its table, with its scopes and claims.
#[cfg(feature = "http-client")]
#[derive(Clone, Default)]
struct Tokens(HashMap<&'static str, AccessToken>);

#[cfg(feature = "http-client")]
impl Tokens {
    fn standard() -> Self {
        Self::default()
            .with("none", &[], json!({}))
            .with("reader", &["read"], json!({}))
            .with("admin", &["read", "admin"], json!({ "roles": ["admin"] }))
    }

    fn with(mut self, token: &'static str, scopes: &[&str], claims: Value) -> Self {
        let mut verified =
            AccessToken::new(token, "client", scopes.iter().map(|s| (*s).to_owned()));
        verified.claims = serde_json::from_value(claims).unwrap();
        self.0.insert(token, verified);
        self
    }
}

#[cfg(feature = "http-client")]
impl AuthProvider for Tokens {
    fn verify_token(
        &self,
        token: &str,
    ) -> impl Future<Output = Result<AccessToken, VerifyError>> + Send {
        let found = self.0.get(token).cloned();
        std::future::ready(found.ok_or_else(|| VerifyError::invalid("unknown")))
    }
}

/// A server serving `mcp` with [`Tokens::standard`] on a socket, and
/// clients that call it with a token.
#[cfg(feature = "http-client")]
struct Served {
    url: String,
    _stop: tokio::sync::oneshot::Sender<()>,
}

#[cfg(feature = "http-client")]
impl Served {
    async fn start(mcp: FastMCP) -> Self {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let url = format!("http://{}/mcp", listener.local_addr().unwrap());
        let (stop, stopped) = tokio::sync::oneshot::channel::<()>();
        let mcp = mcp.auth(Tokens::standard());
        tokio::spawn(async move {
            let shutdown = async move { drop(stopped.await) };
            mcp.serve_http(listener, HttpConfig::default(), shutdown)
                .await
        });
        Self { url, _stop: stop }
    }

    async fn client(&self, token: &str) -> Client {
        let builder = Client::builder().bearer_token(token);
        builder.connect(self.url.as_str()).await.unwrap()
    }
}

#[derive(serde::Deserialize, schemars::JsonSchema)]
struct Empty {}

fn tool(name: &str) -> Tool {
    let name_owned = name.to_owned();
    Tool::new(name, move |_: Context, _: Empty| {
        let name = name_owned.clone();
        async move { format!("ran {name}") }
    })
}

fn text(uri: &str, body: &'static str) -> Resource {
    Resource::new(uri, move |_: Context, _: Params| async move { body }).unwrap()
}

fn prompt(name: &str) -> Prompt {
    Prompt::new(name, |_: Context, _: Arguments| async { "hello" })
}

fn admin_only() -> AuthCheck {
    require_scopes(["admin"])
}

async fn tool_names(client: &Client) -> Vec<String> {
    let tools = client.list_tools().await.unwrap();
    tools
        .into_iter()
        .map(|tool| tool.name.to_string())
        .collect()
}

#[cfg(feature = "http-client")]
async fn call(client: &Client, name: &str) -> Result<String, String> {
    match client.call_tool_raw(name, json!({})).await {
        Ok(result) => {
            let text = result.content[0].as_text().unwrap().text.clone();
            if result.is_error == Some(true) {
                Err(text)
            } else {
                Ok(text)
            }
        }
        Err(error) => Err(error.to_string()),
    }
}

#[cfg(feature = "http-client")]
async fn read(client: &Client, uri: &str) -> Result<String, String> {
    match client.read_resource(uri).await {
        Ok(result) => Ok(serde_json::to_value(&result.contents[0]).unwrap()["text"]
            .as_str()
            .unwrap()
            .to_owned()),
        Err(error) => Err(error.to_string()),
    }
}

fn guarded_server() -> FastMCP {
    FastMCP::new("s")
        .tool(tool("search"))
        .tool(tool("purge").auth(admin_only()))
        .resource(text("notes://public", "public"))
        .resource(text("notes://audit", "audit").auth(admin_only()))
        .resource(text("files://{id}", "visible template"))
        .resource(text("secret://{id}", "secret template").auth(admin_only()))
        .prompt(prompt("greet"))
        .prompt(prompt("confess").auth([admin_only(), require_scopes(["read"])]))
}

#[cfg(feature = "http-client")]
#[rstest]
#[case::reader("reader", vec!["search"])]
#[case::admin("admin", vec!["purge", "search"])]
#[tokio::test]
async fn a_guarded_tool_is_listed_only_for_callers_who_pass(
    #[case] token: &str,
    #[case] expected: Vec<&str>,
) {
    let served = Served::start(guarded_server()).await;

    let names = tool_names(&served.client(token).await).await;

    assert_eq!(names, expected);
}

#[cfg(feature = "http-client")]
#[tokio::test]
async fn a_hidden_tool_answers_as_an_unknown_one() {
    let served = Served::start(guarded_server()).await;
    let client = served.client("reader").await;

    let hidden = call(&client, "purge").await;
    let unknown = call(&client, "nothing").await;

    assert_eq!(
        hidden.unwrap_err().replace("purge", "X"),
        unknown.unwrap_err().replace("nothing", "X")
    );
}

#[cfg(feature = "http-client")]
#[tokio::test]
async fn an_admin_calls_the_guarded_tool() {
    let served = Served::start(guarded_server()).await;

    let result = call(&served.client("admin").await, "purge").await;

    assert_eq!(result, Ok("ran purge".to_owned()));
}

#[cfg(feature = "http-client")]
#[rstest]
#[case::reader("reader", vec!["notes://public"], vec!["files://{id}"])]
#[case::admin("admin", vec!["notes://audit", "notes://public"], vec!["files://{id}", "secret://{id}"])]
#[tokio::test]
async fn guarded_resources_and_templates_are_listed_only_for_callers_who_pass(
    #[case] token: &str,
    #[case] resources: Vec<&str>,
    #[case] templates: Vec<&str>,
) {
    let served = Served::start(guarded_server()).await;
    let client = served.client(token).await;

    let listed = client.list_resources().await.unwrap();
    let listed_templates = client.list_resource_templates().await.unwrap();

    assert_eq!(
        (
            listed.iter().map(|r| r.uri.as_str()).collect::<Vec<_>>(),
            (listed_templates.iter())
                .map(|t| t.uri_template.as_str())
                .collect::<Vec<_>>()
        ),
        (resources, templates)
    );
}

#[cfg(feature = "http-client")]
#[rstest]
#[case::hidden_fixed("notes://audit", "notes://missing")]
#[case::hidden_template("secret://1", "missing://1")]
#[tokio::test]
async fn a_hidden_resource_reads_as_an_unknown_uri(#[case] hidden: &str, #[case] unknown: &str) {
    let served = Served::start(guarded_server()).await;
    let client = served.client("reader").await;

    let hidden_error = read(&client, hidden).await.unwrap_err();
    let unknown_error = read(&client, unknown).await.unwrap_err();

    assert_eq!(
        hidden_error.replace(hidden, "X"),
        unknown_error.replace(unknown, "X")
    );
}

#[cfg(feature = "http-client")]
#[rstest]
#[case::reader("reader", "visible")]
#[case::admin("admin", "hidden")]
#[tokio::test]
async fn a_read_skips_a_hidden_template_for_the_next_that_matches(
    #[case] token: &str,
    #[case] expected: &str,
) {
    let mcp = FastMCP::new("s")
        .resource(text("files://{id}", "hidden").auth(admin_only()))
        .resource(text("files://{name}", "visible"));
    let served = Served::start(mcp).await;

    let body = read(&served.client(token).await, "files://1").await;

    assert_eq!(body, Ok(expected.to_owned()));
}

#[cfg(feature = "http-client")]
#[rstest]
#[case::reader("reader", vec!["greet"], false)]
#[case::admin("admin", vec!["confess", "greet"], true)]
#[tokio::test]
async fn a_guarded_prompt_is_seen_and_got_only_by_callers_who_pass(
    #[case] token: &str,
    #[case] listed: Vec<&str>,
    #[case] got: bool,
) {
    let served = Served::start(guarded_server()).await;
    let client = served.client(token).await;

    let prompts = client.list_prompts().await.unwrap();
    let result = client.get_prompt("confess", json!({})).await;

    assert_eq!(
        (
            prompts.iter().map(|p| p.name.as_str()).collect::<Vec<_>>(),
            result.is_ok()
        ),
        (listed, got)
    );
}

#[cfg(feature = "http-client")]
#[tokio::test]
async fn a_hidden_prompt_answers_as_an_unknown_one() {
    let served = Served::start(guarded_server()).await;
    let client = served.client("reader").await;

    let hidden = client.get_prompt("confess", json!({})).await;
    let unknown = client.get_prompt("nothing", json!({})).await;

    assert_eq!(
        hidden.unwrap_err().to_string().replace("confess", "X"),
        unknown.unwrap_err().to_string().replace("nothing", "X")
    );
}

#[tokio::test]
async fn in_memory_there_is_no_token_so_a_guarded_tool_is_hidden() {
    let client = Client::connect(&guarded_server()).await.unwrap();

    assert_eq!(tool_names(&client).await, vec!["search"]);
}

#[cfg(feature = "http-client")]
#[rstest]
#[case::none("none", vec!["search"])]
#[case::reader("reader", vec!["search"])]
#[case::admin("admin", vec!["purge", "search"])]
#[tokio::test]
async fn auth_middleware_with_restrict_tag_filters_the_list(
    #[case] token: &str,
    #[case] expected: Vec<&str>,
) {
    let mcp = FastMCP::new("s")
        .middleware(AuthMiddleware::new(restrict_tag("admin", ["admin"])))
        .tool(tool("purge").tags(["admin"]))
        .tool(tool("search"));
    let served = Served::start(mcp).await;

    let mut names = tool_names(&served.client(token).await).await;
    names.sort();

    assert_eq!(names, expected);
}

#[cfg(feature = "http-client")]
fn layered() -> FastMCP {
    FastMCP::new("s")
        .middleware(AuthMiddleware::new(require_scopes(["read"])))
        .middleware(AuthMiddleware::new(restrict_tag("admin", ["admin"])))
        .tool(tool("purge").tags(["admin"]))
}

#[cfg(feature = "http-client")]
#[rstest]
#[case::lacks_both(
    "none",
    "Authorization failed for tool 'purge': insufficient scope (required: admin, read)"
)]
#[case::lacks_one(
    "reader",
    "Authorization failed for tool 'purge': insufficient scope (required: admin)"
)]
#[tokio::test]
async fn a_scope_refusal_names_every_scope_of_the_layers_it_reaches(
    #[case] token: &str,
    #[case] expected: &str,
) {
    let served = Served::start(layered()).await;

    let result = call(&served.client(token).await, "purge").await;

    assert_eq!(result, Err(expected.to_owned()));
}

#[cfg(feature = "http-client")]
#[tokio::test]
async fn a_scope_refusal_names_no_scope_behind_an_opaque_layer() {
    let mcp = FastMCP::new("s")
        .middleware(AuthMiddleware::new(require_scopes(["read"])))
        .middleware(AuthMiddleware::new(AuthCheck::new(
            |_: &AuthContext<'_>| true,
        )))
        .middleware(AuthMiddleware::new(require_scopes(["admin"])))
        .tool(tool("purge"));
    let served = Served::start(mcp).await;

    let result = call(&served.client("none").await, "purge").await;

    assert_eq!(
        result,
        Err(
            "Authorization failed for tool 'purge': insufficient scope (required: read)".to_owned()
        )
    );
}

#[cfg(feature = "http-client")]
#[rstest]
#[case::opaque_denial(AuthCheck::new(|_: &AuthContext<'_>| false), "purge", "Authorization failed for tool 'purge': not found or not authorized")]
#[case::unknown_tool(require_scopes(["read"]), "nothing", "Authorization failed for tool 'nothing': not found or not authorized")]
#[case::role_denial(require_roles(["admin"], |claims| claims.get("roles")), "purge", "Authorization failed for tool 'purge': not found or not authorized")]
#[case::own_message(AuthCheck::new(|_: &AuthContext<'_>| Err(AuthorizationError::new("verify your email first"))), "purge", "verify your email first")]
#[tokio::test]
async fn other_refusals_name_no_scope(
    #[case] check: AuthCheck,
    #[case] name: &str,
    #[case] expected: &str,
) {
    let mcp = FastMCP::new("s")
        .mask_error_details(true)
        .middleware(AuthMiddleware::new(check))
        .tool(tool("purge"));
    let served = Served::start(mcp).await;

    let result = call(&served.client("reader").await, name).await;

    assert_eq!(result, Err(expected.to_owned()));
}

#[cfg(feature = "http-client")]
#[tokio::test]
async fn auth_middleware_treats_a_hidden_tool_as_unknown() {
    let mcp = guarded_server().middleware(AuthMiddleware::new(require_scopes(["read"])));
    let served = Served::start(mcp).await;

    let result = call(&served.client("reader").await, "purge").await;

    assert_eq!(
        result,
        Err("Authorization failed for tool 'purge': not found or not authorized".to_owned())
    );
}

#[cfg(feature = "http-client")]
fn read_scope_server() -> FastMCP {
    FastMCP::new("s")
        .middleware(AuthMiddleware::new(restrict_tag("admin", ["admin"])))
        .resource(text("notes://audit", "audit").tags(["admin"]))
        .resource(text("files://{id}", "file").tags(["admin"]))
        .resource(text("notes://public", "public"))
        .prompt(prompt("confess").tags(["admin"]))
        .skill(Skill::new("demo", "A demo skill.", "Body").unwrap())
}

#[cfg(feature = "http-client")]
#[rstest]
#[case::fixed(
    "reader",
    "notes://audit",
    Err("Authorization failed for resource 'notes://audit': insufficient scope (required: admin)")
)]
#[case::template(
    "reader",
    "files://1",
    Err("Authorization failed for resource 'files://1': insufficient scope (required: admin)")
)]
#[case::unknown(
    "reader",
    "nothing://1",
    Err("Authorization failed for resource 'nothing://1': not found or not authorized")
)]
#[case::open("reader", "notes://public", Ok("public"))]
#[case::admin("admin", "files://1", Ok("file"))]
#[tokio::test]
async fn auth_middleware_checks_the_resource_a_read_reaches(
    #[case] token: &str,
    #[case] uri: &str,
    #[case] expected: Result<&str, &str>,
) {
    let served = Served::start(read_scope_server()).await;

    let result = read(&served.client(token).await, uri).await;

    assert_eq!(
        result.map_err(|e| e.trim_end_matches(" (-32603)").to_owned()),
        expected.map(str::to_owned).map_err(str::to_owned)
    );
}

#[cfg(feature = "http-client")]
#[rstest]
#[case::without_scope("none", "skill://demo/SKILL.md", false)]
#[case::with_scope("reader", "skill://demo/SKILL.md", true)]
#[case::another_spelling("reader", "skill://demo/SKILL%2Emd", false)]
#[case::not_a_skill_file("reader", "skill://other/SKILL.md", false)]
#[tokio::test]
async fn auth_middleware_checks_a_skill_file(
    #[case] token: &str,
    #[case] uri: &str,
    #[case] allowed: bool,
) {
    let mcp = FastMCP::new("s")
        .middleware(AuthMiddleware::new(require_scopes(["read"])))
        .skill(Skill::new("demo", "A demo skill.", "Body").unwrap());
    let served = Served::start(mcp).await;

    let result = read(&served.client(token).await, uri).await;

    assert_eq!(result.is_ok(), allowed);
}

#[cfg(feature = "http-client")]
#[rstest]
#[case::reader("reader", false)]
#[case::admin("admin", true)]
#[tokio::test]
async fn auth_middleware_checks_a_prompt(#[case] token: &str, #[case] allowed: bool) {
    let served = Served::start(read_scope_server()).await;
    let client = served.client(token).await;

    let listed = client.list_prompts().await.unwrap();
    let result = client.get_prompt("confess", json!({})).await;

    assert_eq!((listed.len() == 1, result.is_ok()), (allowed, allowed));
}

#[cfg(feature = "http-client")]
#[rstest]
#[case::reader("reader", 1, 0)]
#[case::admin("admin", 2, 1)]
#[tokio::test]
async fn auth_middleware_filters_resource_lists(
    #[case] token: &str,
    #[case] resources: usize,
    #[case] templates: usize,
) {
    let served = Served::start(read_scope_server()).await;
    let client = served.client(token).await;

    let listed = client.list_resources().await.unwrap();
    let listed_templates = client.list_resource_templates().await.unwrap();

    // The skill's SKILL.md and its manifest.
    let skill_files = 2;
    assert_eq!(
        (listed.len() - skill_files, listed_templates.len()),
        (resources, templates)
    );
}

#[cfg(feature = "http-client")]
#[rstest]
#[case::denied_prompt(
    "reader",
    Reference::for_prompt("confess"),
    Err("Mcp error: -32602: unknown prompt: confess")
)]
#[case::denied_template(
    "reader",
    Reference::for_resource("files://{id}"),
    Err("Mcp error: -32602: unknown resource template: files://{id}")
)]
#[case::allowed_prompt("admin", Reference::for_prompt("confess"), Ok(1))]
#[case::unknown_prompt(
    "reader",
    Reference::for_prompt("nothing"),
    Err("Mcp error: -32602: unknown prompt: nothing")
)]
#[case::fixed_resource_that_no_template_serves(
    "reader",
    Reference::for_resource("notes://public"),
    Err("Mcp error: -32602: unknown resource template: notes://public")
)]
#[case::uri_an_open_template_serves("admin", Reference::for_resource("files://1"), Ok(1))]
#[tokio::test]
async fn auth_middleware_refuses_a_completion_of_a_denied_component_as_unknown(
    #[case] token: &str,
    #[case] reference: Reference,
    #[case] expected: Result<usize, &str>,
) {
    let mcp = read_scope_server().completion(|_, _| async { vec!["value".to_owned()] });
    let served = Served::start(mcp).await;
    let client = served.client(token).await;
    let argument = ArgumentInfo::new("id", "");

    let result = client
        .peer()
        .complete(CompleteRequestParams::new(reference, argument))
        .await;

    assert_eq!(
        result
            .map(|r| r.completion.values.len())
            .map_err(|e| e.to_string()),
        expected.map_err(str::to_owned)
    );
}

#[cfg(feature = "http-client")]
#[tokio::test]
async fn a_component_check_sees_the_component_and_its_tags() {
    let seen = std::sync::Arc::new(std::sync::Mutex::new(Vec::new()));
    let record = std::sync::Arc::clone(&seen);
    let check = AuthCheck::new(move |ctx: &AuthContext<'_>| {
        let client = ctx.token.map(|token| token.client_id.clone());
        let tags: Vec<String> = ctx
            .component
            .tags()
            .into_iter()
            .map(str::to_owned)
            .collect();
        record.lock().unwrap().push((client, tags));
        true
    });
    let mcp = FastMCP::new("s").tool(tool("t").tags(["x"]).auth(check));
    let served = Served::start(mcp).await;

    let _ = tool_names(&served.client("reader").await).await;

    assert_eq!(
        seen.lock().unwrap().clone(),
        vec![(Some("client".to_owned()), vec!["x".to_owned()])]
    );
}

/// A server with the skills `public` and, when `secret`, `secret`, behind
/// an `AuthMiddleware` that denies every file under `skill://secret/`.
fn skill_server(secret: bool) -> FastMCP {
    let outside_secret = AuthCheck::new(|ctx: &AuthContext<'_>| match ctx.component {
        Component::Resource(resource) => !resource.uri.starts_with("skill://secret/"),
        _ => true,
    });
    let mcp = FastMCP::new("s")
        .middleware(AuthMiddleware::new(outside_secret))
        .skill(Skill::new("public", "Public.", "Body").unwrap());
    if secret {
        return mcp.skill(Skill::new("secret", "Secret.", "Secret body").unwrap());
    }
    mcp
}

/// What a caller with no token learns of the skill `secret` through the
/// skills extension.
async fn skill_discovery(mcp: &FastMCP) -> (Vec<String>, String, String) {
    let client = Client::connect(mcp).await.unwrap();
    let listed = client.list_skills().await.unwrap();
    let listed = listed.into_iter().map(|skill| skill.uri).collect();
    let got = client.get_skill("skill://secret/SKILL.md").await;
    let directory = client.read_directory("skill://secret").await;
    client.close().await.unwrap();
    let got = format!("{:?}", got.map(|_| ()).map_err(|e| e.to_string()));
    let directory = format!("{:?}", directory.map(|_| ()).map_err(|e| e.to_string()));
    (listed, got, directory)
}

#[tokio::test]
async fn skills_discovery_leaves_out_a_skill_whose_files_auth_middleware_denies() {
    let denied = skill_discovery(&skill_server(true)).await;
    let absent = skill_discovery(&skill_server(false)).await;

    assert_eq!(denied, absent);
}

#[rstest]
#[case::hidden_ui_resource(true)]
#[case::no_ui_resource(false)]
#[tokio::test]
async fn a_guarded_ui_resource_does_not_advertise_the_apps_extension(#[case] registered: bool) {
    let mut mcp = FastMCP::new("s");
    if registered {
        let ui = Resource::new("ui://secret/app.html", |_: Context, _: Params| async {
            "<html/>"
        });
        mcp = mcp.resource(ui.unwrap().auth(require_scopes(["admin"])));
    }
    let client = Client::connect(&mcp).await.unwrap();

    let extensions = client.server_capabilities().extensions.clone();

    assert_eq!(extensions, None);
    client.close().await.unwrap();
}
