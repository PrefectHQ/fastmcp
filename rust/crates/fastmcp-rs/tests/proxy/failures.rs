use super::connect;
use fastmcp::{
    Context, FastMCP, ProtocolError, create_proxy,
    prompts::{Arguments, Prompt, PromptError},
    protocol::JsonObject,
    resources::{Params, Resource, ResourceError},
    tools::{Tool, ToolError},
};
use serde_json::json;

fn failing() -> FastMCP {
    FastMCP::new("private")
        .tool(Tool::new("work", |_: Context, _: JsonObject| async {
            Err::<String, _>(ToolError::new("secret tool"))
        }))
        .tool(Tool::new("wire", |_: Context, _: JsonObject| async {
            Err::<String, _>(ToolError::protocol(ProtocolError::internal("secret wire")))
        }))
        .resource(
            Resource::new("work://data", |_: Context, _: Params| async {
                Err::<String, _>(ResourceError::new("secret resource"))
            })
            .unwrap(),
        )
        .prompt(Prompt::new("guide", |_: Context, _: Arguments| async {
            Err::<String, _>(PromptError::new("secret prompt"))
        }))
}

#[tokio::test]
async fn front_masking_hides_backend_errors_on_all_methods() {
    let proxy = create_proxy(connect(&failing()).await).mask_error_details(true);
    let client = connect(&proxy).await;
    let tool = client.call_tool("work", json!({})).await.unwrap_err();
    assert!(
        tool.to_string().contains("Error calling tool 'work'"),
        "{tool}"
    );
    let prompt = client.get_prompt("guide", json!({})).await.unwrap_err();
    assert!(
        prompt
            .to_string()
            .contains("Error rendering prompt 'guide'"),
        "{prompt}"
    );
    let read = client.read_resource("work://data").await.unwrap_err();
    assert!(
        read.to_string()
            .contains("Error reading resource 'work://data'"),
        "{read}"
    );
    assert!(!format!("{tool}{prompt}{read}").contains("secret"));
    client.close().await.unwrap();
}

#[tokio::test]
async fn backend_tool_errors_remain_tool_errors() {
    let proxy = create_proxy(connect(&failing()).await);
    let client = connect(&proxy).await;
    let tool = client.call_tool("work", json!({})).await.unwrap_err();
    assert!(tool.to_string().contains("secret tool"));
    let wire = client.call_tool("wire", json!({})).await.unwrap_err();
    assert!(
        wire.to_string()
            .contains("Error calling tool 'wire': secret wire"),
        "{wire}"
    );
    let prompt = client.get_prompt("guide", json!({})).await.unwrap_err();
    assert!(prompt.to_string().contains("secret prompt"));
    client.close().await.unwrap();
}
