//! Show a fixed PNG QR code for <https://gofastmcp.com/> in an MCP Apps view.
use fastmcp::{FastMCP, resource, resources, tool, tools, tools::Content};

const PNG: &str = include_str!("qr_server/fastmcp.png.b64");

/// Return the QR code for <https://gofastmcp.com/>.
#[tool(ui = "ui://qr-server/view.html")]
fn generate_qr() -> Content {
    Content::image(PNG, "image/png")
}

/// Display the same fixed QR code in an Apps host.
#[resource("ui://qr-server/view.html")]
fn view() -> String {
    format!(
        r#"<!doctype html><title>FastMCP</title><img alt="QR code for https://gofastmcp.com/" src="data:image/png;base64,{PNG}">"#
    )
}

fn server() -> FastMCP {
    FastMCP::new("QR server")
        .tools(tools![generate_qr])
        .resources(resources![view])
}

#[tokio::main]
async fn main() -> Result<(), fastmcp::Error> {
    server().run().await
}

#[cfg(test)]
mod tests {
    use super::server;
    use fastmcp::client::Client;
    use serde_json::json;

    #[tokio::test]
    async fn qr_server_client() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()).await?;

        let tools = client.list_tools().await?;
        assert_eq!(
            json!(tools[0].meta)["ui"]["resourceUri"],
            "ui://qr-server/view.html"
        );
        let result = client.call_tool("generate_qr", json!({})).await?;
        let image = result.raw().content[0]
            .as_image()
            .ok_or("expected QR image")?;
        assert_eq!(image.mime_type, "image/png");
        assert!(image.data.starts_with("iVBORw0KGgo"));
        let page = client.read_resource("ui://qr-server/view.html").await?;
        let content = json!(page.contents[0]);
        assert_eq!(content["mimeType"], fastmcp::apps::UI_MIME_TYPE);
        assert!(
            content["text"]
                .as_str()
                .ok_or("expected HTML")?
                .contains(&image.data)
        );
        client.close().await?;
        Ok(())
    }
}
