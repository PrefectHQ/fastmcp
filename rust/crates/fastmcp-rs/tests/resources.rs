//! Resources and templates, built with `#[resource]` and `Resource::new`,
//! read through the in-memory client.

#![expect(
    clippy::unwrap_used,
    clippy::panic,
    reason = "test helpers fail the test the same way the tests do"
)]

use fastmcp::{
    Context, FastMCP, Json, ProtocolError, State,
    client::{Client, ClientError},
    protocol::JsonObject,
    resource, resources,
    resources::{Params, Resource, ResourceContent, ResourceError, ResourceResult, TemplateError},
};
use rstest::rstest;
use serde_json::{Value, json};

/// The service configuration.
#[resource("config://app", mime_type = "application/json", title = "Config", tags = ["ops"])]
fn config() -> Json<Value> {
    Json(json!({ "region": "eu" }))
}

/// One user's profile.
#[resource("users://{id}/profile")]
async fn user_profile(id: u32) -> Result<String, ResourceError> {
    tokio::task::yield_now().await;
    if id == 0 {
        return Err(ResourceError::not_found("no such user"));
    }
    Ok(format!("user {id}"))
}

/// A file under the docs root.
#[resource("docs://{path*}")]
fn doc_file(path: String) -> Vec<u8> {
    path.into_bytes()
}

#[resource("notes://{id}")]
fn note(mut id: String) -> String {
    id.insert_str(0, "note ");
    id
}

#[resource("git://{repo}/{git-ref}", allow_traversal = ["git-ref"])]
fn git_ref(ctx: &Context, repo: String, git_ref: String) -> String {
    let _ = ctx.request_id();
    [repo, git_ref].join(" at ")
}

#[derive(Clone)]
struct Region(&'static str);

#[resource("region://current", name = "region")]
fn current_region(State(region): State<Region>) -> &'static str {
    region.0
}

fn server() -> FastMCP {
    FastMCP::new("Resources")
        .state(Region("eu"))
        .resources(resources![
            config,
            user_profile,
            doc_file,
            note,
            git_ref,
            current_region
        ])
}

async fn connect(mcp: &FastMCP) -> Client {
    Client::connect(mcp).await.unwrap()
}

/// The JSON of reading `uri` from `mcp`, or the code of the error.
async fn read(mcp: &FastMCP, uri: &str) -> Result<Value, i32> {
    let client = connect(mcp).await;
    let result = client.read_resource(uri).await;
    client.close().await.unwrap();
    match result {
        Ok(result) => Ok(json!(result.contents)),
        Err(ClientError::Protocol(error)) => Err(error.code()),
        Err(other) => panic!("expected a protocol error, got {other:?}"),
    }
}

/// The message of the error from reading `uri` from `mcp`.
async fn read_error(mcp: &FastMCP, uri: &str) -> String {
    let client = connect(mcp).await;
    let error = client.read_resource(uri).await.unwrap_err();
    client.close().await.unwrap();
    match error {
        ClientError::Protocol(error) => error.message().to_owned(),
        other => panic!("expected a protocol error, got {other:?}"),
    }
}

fn text(uri: &str, mime_type: &str, text: &str) -> Value {
    json!([{ "uri": uri, "mimeType": mime_type, "text": text }])
}

#[tokio::test]
async fn fixed_resources_are_listed() {
    let client = connect(&server()).await;

    let resources = json!(client.list_resources().await.unwrap());

    assert_eq!(
        resources,
        json!([
            {
                "uri": "config://app",
                "name": "config",
                "title": "Config",
                "description": "The service configuration.",
                "mimeType": "application/json",
                "_meta": { "fastmcp": { "tags": ["ops"] } }
            },
            {
                "uri": "region://current", "name": "region", "mimeType": "text/plain",
                "_meta": { "fastmcp": { "tags": [] } }
            }
        ])
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn templates_are_listed_as_written_in_uri_template_order() {
    let client = connect(&server()).await;

    let templates = client.list_resource_templates().await.unwrap();

    assert_eq!(
        templates
            .iter()
            .map(|t| (t.uri_template.as_str(), t.mime_type.as_deref()))
            .collect::<Vec<_>>(),
        [
            ("docs://{path*}", Some("application/octet-stream")),
            ("git://{repo}/{git-ref}", Some("text/plain")),
            ("notes://{id}", Some("text/plain")),
            ("users://{id}/profile", Some("text/plain")),
        ]
    );
    client.close().await.unwrap();
}

#[rstest]
#[case::json(
    "config://app",
    Ok(text("config://app", "application/json", r#"{"region":"eu"}"#))
)]
#[case::segment(
    "users://7/profile",
    Ok(text("users://7/profile", "text/plain", "user 7"))
)]
#[case::not_found("users://0/profile", Err(-32602))]
#[case::unparsable("users://x/profile", Err(-32602))]
#[case::path("docs://a/b.md", Ok(json!([{ "uri": "docs://a/b.md", "mimeType": "application/octet-stream", "blob": "YS9iLm1k" }])))]
#[case::query_on_segment("notes://a?x=1", Ok(text("notes://a?x=1", "text/plain", "note a")))]
#[case::query_on_path("docs://a?x=1", Ok(json!([{ "uri": "docs://a?x=1", "mimeType": "application/octet-stream", "blob": "YQ==" }])))]
#[case::state("region://current", Ok(text("region://current", "text/plain", "eu")))]
#[case::hyphen(
    "git://app/..%2Fmain",
    Ok(text("git://app/..%2Fmain", "text/plain", "app at ../main"))
)]
#[case::unknown("file:///missing", Err(-32602))]
#[tokio::test]
async fn resources_are_read(#[case] uri: &str, #[case] contents: Result<Value, i32>) {
    assert_eq!(read(&server(), uri).await, contents);
}

#[rstest]
#[case::dot_dot(
    "docs://../secret",
    "the value of path in docs://{path*} failed the path traversal check"
)]
#[case::encoded_dot_dot(
    "docs://a/%2E%2E/%2E%2E/secret",
    "the value of path in docs://{path*} failed the path traversal check"
)]
#[case::encoded_slash(
    "notes://a%2Fb",
    "the value of id in notes://{id} failed the path traversal check"
)]
#[case::not_exempt(
    "git://..%2Fother/main",
    "the value of repo in git://{repo}/{git-ref} failed the path traversal check"
)]
#[case::absolute(
    "docs:///etc/passwd",
    "the value of path in docs://{path*} failed the path traversal check"
)]
#[case::drive(
    "docs://C:%5CWindows",
    "the value of path in docs://{path*} failed the path traversal check"
)]
#[case::nul(
    "notes://a%00.txt",
    "the value of id in notes://{id} failed the path traversal check"
)]
#[tokio::test]
async fn traversal_is_rejected(#[case] uri: &str, #[case] message: &str) {
    assert_eq!(read_error(&server(), uri).await, message);
}

#[test]
fn a_query_expression_is_rejected() {
    let error =
        Resource::new("items://{id}{?limit}", |_: Context, _: Params| async { "" }).unwrap_err();

    assert_eq!(
        error.to_string(),
        "invalid URI template \"items://{id}{?limit}\": a variable must be {name} or {name*}, with a name of letters, digits, `_`, and `-`; query expressions such as {?a,b} are not supported"
    );
}

fn built(uri: &str, contents: ResourceResult) -> Resource {
    Resource::new(uri, move |_: Context, _: Params| {
        let contents = contents.clone();
        async move { contents }
    })
    .unwrap()
}

#[tokio::test]
async fn a_result_has_full_control_of_its_contents() {
    let meta: JsonObject = serde_json::from_value(json!({ "k": 1 })).unwrap();
    let contents = ResourceResult::new([
        ResourceContent::text("<p>"),
        ResourceContent::blob(vec![0, 1]).mime_type("image/png"),
        ResourceContent::text("x").meta(meta.clone()),
    ])
    .meta(meta);
    let mcp = FastMCP::new("s").resource(built("page://a", contents).mime_type("text/html"));
    let client = connect(&mcp).await;

    let result = client.read_resource("page://a").await.unwrap();

    assert_eq!(
        (json!(result.contents), json!(result.meta)),
        (
            json!([
                { "uri": "page://a", "mimeType": "text/html", "text": "<p>" },
                { "uri": "page://a", "mimeType": "image/png", "blob": "AAE=" },
                { "uri": "page://a", "mimeType": "text/html", "text": "x", "_meta": { "k": 1 } },
            ]),
            json!({
                "k": 1,
                "io.modelcontextprotocol/serverInfo": { "name": "s", "version": fastmcp::version() },
            })
        )
    );
    client.close().await.unwrap();
}

#[rstest]
#[case::text(ResourceContent::text("t"), json!([{ "uri": "raw://a", "mimeType": "text/plain", "text": "t" }]))]
#[case::blob(ResourceContent::blob(vec![1]), json!([{ "uri": "raw://a", "mimeType": "application/octet-stream", "blob": "AQ==" }]))]
#[tokio::test]
async fn contents_without_a_mime_type_get_one_from_their_kind(
    #[case] content: ResourceContent,
    #[case] contents: Value,
) {
    let mcp = FastMCP::new("s").resource(built("raw://a", ResourceResult::new([content])));

    assert_eq!(read(&mcp, "raw://a").await, Ok(contents));
}

#[tokio::test]
async fn a_macro_free_resource_reads_its_params() {
    let resource = Resource::new("items://{id}", |_: Context, params: Params| async move {
        Ok::<_, ResourceError>(format!("item {}", params.parse::<u32>("id")?))
    })
    .unwrap()
    .name("item")
    .title("Item")
    .description("One item.");
    let mcp = FastMCP::new("s").resource(resource);
    let client = connect(&mcp).await;

    let template = json!(client.list_resource_templates().await.unwrap());
    let contents = client.read_resource("items://3").await.unwrap().contents;

    assert_eq!(
        (template, json!(contents)),
        (
            json!([{
                "uriTemplate": "items://{id}", "name": "item", "title": "Item",
                "description": "One item.", "mimeType": "text/plain",
                "_meta": { "fastmcp": { "tags": [] } }
            }]),
            text("items://3", "text/plain", "item 3")
        )
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_macro_free_resource_is_named_after_its_uri() {
    let mcp = FastMCP::new("s").resource(built("raw://a", ResourceResult::default()));
    let client = connect(&mcp).await;

    let resources = client.list_resources().await.unwrap();

    assert_eq!(resources[0].name, "raw://a");
    client.close().await.unwrap();
}

fn object(value: Value) -> JsonObject {
    serde_json::from_value(value).unwrap()
}

#[tokio::test]
async fn meta_merges_and_keeps_tags_beside_the_fastmcp_key() {
    let resource = resources::of::<config>()
        .meta(object(json!({ "k": 1, "fastmcp": { "owner": "ops" } })))
        .meta(object(json!({ "j": 2 })))
        .tags(["a"]);
    let client = connect(&FastMCP::new("s").resource(resource)).await;

    let resources = client.list_resources().await.unwrap();

    assert_eq!(
        json!(resources[0].meta),
        json!({ "k": 1, "j": 2, "fastmcp": { "owner": "ops", "tags": ["a"] } })
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn an_unknown_uri_names_itself_in_the_error_data() {
    let client = connect(&server()).await;

    let error = client.read_resource("file:///missing").await.unwrap_err();

    assert!(
        matches!(&error, ClientError::Protocol(e) if e.data() == Some(&json!({ "uri": "file:///missing" }))),
        "{error:?}"
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_fixed_uri_is_read_before_a_template_that_matches_it() {
    let mcp = FastMCP::new("s")
        .resource(Resource::new("a://{x}", |_: Context, _: Params| async { "template" }).unwrap())
        .resource(Resource::new("a://b", |_: Context, _: Params| async { "fixed" }).unwrap());

    assert_eq!(
        read(&mcp, "a://b").await,
        Ok(text("a://b", "text/plain", "fixed"))
    );
}

#[tokio::test]
async fn a_later_registration_replaces_an_earlier_one() {
    let mcp = FastMCP::new("s")
        .resource(Resource::new("a://b", |_: Context, _: Params| async { "first" }).unwrap())
        .resource(Resource::new("a://b", |_: Context, _: Params| async { "second" }).unwrap());

    assert_eq!(
        read(&mcp, "a://b").await,
        Ok(text("a://b", "text/plain", "second"))
    );
}

fn failing(mask: bool) -> FastMCP {
    let resource = Resource::new("fail://io", |_: Context, _: Params| async {
        Err::<String, _>(std::io::Error::other("disk on fire"))
    });
    FastMCP::new("s")
        .mask_error_details(mask)
        .resource(resource.unwrap())
}

#[rstest]
#[case::shown(false, "disk on fire")]
#[case::masked(true, "Error reading resource 'fail://io'")]
#[tokio::test]
async fn unexpected_errors_are_internal_errors(#[case] mask: bool, #[case] message: &str) {
    assert_eq!(read_error(&failing(mask), "fail://io").await, message);
}

fn explode() -> &'static str {
    panic!("boom")
}

fn gone() -> Result<&'static str, ResourceError> {
    Err(ProtocolError::invalid_params("no such row"))?;
    Ok("")
}

#[rstest]
#[case::panic_in_the_future(
    Resource::new("fail://x", |_: Context, _: Params| async { explode() }),
    "Error reading resource 'fail://x' (-32603)"
)]
#[case::panic_before_the_future(
    Resource::new("fail://x", |_: Context, _: Params| std::future::ready(explode())),
    "Error reading resource 'fail://x' (-32603)"
)]
#[case::protocol_error_by_question_mark(
    Resource::new("fail://x", |_: Context, _: Params| async { gone() }),
    "no such row (-32602)"
)]
#[tokio::test]
async fn failures_reach_the_client_when_details_are_masked(
    #[case] resource: Result<Resource, TemplateError>,
    #[case] message: &str,
) {
    let mcp = FastMCP::new("s")
        .mask_error_details(true)
        .resource(resource.unwrap());
    let client = connect(&mcp).await;

    let error = client.read_resource("fail://x").await.unwrap_err();

    assert_eq!(error.to_string(), message);
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_resource_without_its_state_fails_at_connect() {
    let error = Client::connect(&FastMCP::new("s").resources(resources![current_region]))
        .await
        .unwrap_err();

    assert!(
        matches!(error, ClientError::Connect(message) if message.contains("region://current needs State<"))
    );
}

#[test]
fn resource_functions_stay_callable() {
    assert_eq!(doc_file("a".to_owned()), b"a");
}

fn server_with_a_template(uri: &str) -> Result<FastMCP, fastmcp::Error> {
    let resource = Resource::new(uri, |_: Context, _: Params| async { "" })?;
    Ok(FastMCP::new("s").resource(resource))
}

#[rstest]
#[case::valid("a://{x}", None)]
#[case::invalid("a://{", Some((true, "invalid URI template \"a://{\": a `{` has no matching `}`")))]
fn a_template_error_converts_into_the_crate_error(
    #[case] uri: &str,
    #[case] error: Option<(bool, &str)>,
) {
    let built = server_with_a_template(uri).err();

    assert_eq!(
        built
            .as_ref()
            .map(|e| (matches!(e, fastmcp::Error::Template(_)), e.to_string())),
        error.map(|(variant, text)| (variant, text.to_owned()))
    );
}

#[test]
fn a_template_error_names_the_template() {
    let error: TemplateError =
        Resource::new("a://{", |_: Context, _: Params| async { "" }).unwrap_err();

    assert_eq!(
        error.to_string(),
        "invalid URI template \"a://{\": a `{` has no matching `}`"
    );
}

/// What a client reads from a file resource over a file holding `bytes`,
/// served as `mime_type`: the first item, or the error's text.
async fn read_file(bytes: &[u8], mime_type: &str) -> Result<Value, String> {
    let dir = tempfile::tempdir().unwrap();
    let path = dir.path().join("data");
    std::fs::write(&path, bytes).unwrap();
    let resource = Resource::file("file://data", &path)
        .unwrap()
        .mime_type(mime_type);
    let client = Client::connect(&FastMCP::new("s").resource(resource))
        .await
        .unwrap();
    let read = client.read_resource("file://data").await;
    client.close().await.unwrap();
    read.map(|result| json!(result.contents[0]))
        .map_err(|error| {
            error
                .to_string()
                .replace(&path.display().to_string(), "<path>")
        })
}

#[rstest]
#[case::text(b"hi", "text/plain", Ok(json!({ "uri": "file://data", "mimeType": "text/plain", "text": "hi" })))]
#[case::blob(b"hi", "image/png", Ok(json!({ "uri": "file://data", "mimeType": "image/png", "blob": "aGk=" })))]
#[case::not_utf8(b"\xff", "text/plain", Err("Error reading file <path> (-32603)".to_owned()))]
#[tokio::test]
async fn a_file_resource_reads_its_file(
    #[case] bytes: &[u8],
    #[case] mime_type: &str,
    #[case] expected: Result<Value, String>,
) {
    assert_eq!(read_file(bytes, mime_type).await, expected);
}
