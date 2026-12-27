//! The namespace transform.

use super::{Arguments, Context, FastMCP, Namespace, Params, Prompt, Resource, connect};
use fastmcp::auth::{AuthCheck, Component};
use serde_json::json;

#[tokio::test]
async fn a_mounted_prompt_checks_its_name_after_the_parent_namespace() {
    let check =
        AuthCheck::new(|ctx| matches!(ctx.component, Component::Prompt(p) if p.name == "ask"));
    let prompt = Prompt::new("ask", |_: Context, _: Arguments| async { "answer" });
    let child = FastMCP::new("child").prompt(prompt.auth(check));
    let server = FastMCP::new("parent")
        .mount(&child, Some("ops"))
        .add_transform(Namespace::new("v"));
    let client = connect(&server).await;
    let prompts = client.list_prompts().await.unwrap();
    let denied = client.get_prompt("v_ops_ask", json!({})).await;
    client.close().await.unwrap();

    assert_eq!(prompts.len(), 0);
    assert_eq!(
        denied.unwrap_err().to_string(),
        "unknown prompt: v_ops_ask (-32602)"
    );
}

#[tokio::test]
async fn mounted_resources_and_templates_check_their_final_uris() {
    let check = AuthCheck::new(|ctx| match ctx.component {
        Component::Resource(r) => r.uri == "data://fixed",
        Component::ResourceTemplate(t) => t.uri_template == "data://item/{id}",
        _ => false,
    });
    let fixed = Resource::new("data://fixed", |_: Context, _: Params| async { "fixed" }).unwrap();
    let template =
        Resource::new("data://item/{id}", |_: Context, _: Params| async { "item" }).unwrap();
    let child = FastMCP::new("child")
        .resource(fixed.auth(check.clone()))
        .resource(template.auth(check));
    let server = FastMCP::new("parent")
        .mount(&child, Some("ops"))
        .add_transform(Namespace::new("v"));
    let client = connect(&server).await;
    let resources = client.list_resources().await.unwrap();
    let templates = client.list_resource_templates().await.unwrap();
    let fixed = client.read_resource("data://v/ops/fixed").await;
    let variable = client.read_resource("data://v/ops/item/7").await;
    client.close().await.unwrap();

    assert_eq!(resources.len(), 0);
    assert_eq!(templates.len(), 0);
    assert_eq!(
        fixed.unwrap_err().to_string(),
        "unknown resource: data://v/ops/fixed (-32602)"
    );
    assert_eq!(
        variable.unwrap_err().to_string(),
        "unknown resource: data://v/ops/item/7 (-32602)"
    );
}
