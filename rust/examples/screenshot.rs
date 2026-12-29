//! Return a local RGB fixture as a PNG and report the most common color.
//! Replace the fixture with pixels from a capture API to use a real display.
use fastmcp::{
    FastMCP, tool, tools,
    tools::{Image, ToolError},
};
use std::collections::BTreeMap;

const BLUE: [u8; 3] = [0x33, 0x66, 0x99];
const PIXELS: [[u8; 3]; 4] = [BLUE, BLUE, [255, 255, 255], BLUE];

/// Encode a two-by-two screen sample.
#[tool]
fn take_screenshot() -> Result<Image, ToolError> {
    let mut bytes = Vec::new();
    {
        let mut encoder = png::Encoder::new(&mut bytes, 2, 2);
        encoder.set_color(png::ColorType::Rgb);
        let mut writer = encoder.write_header()?;
        writer.write_image_data(PIXELS.as_flattened())?;
        writer.finish()?;
    }
    Ok(Image::new(bytes, "image/png"))
}

/// Return the most common RGB color in the sample.
#[tool]
fn dominant_color() -> Result<String, ToolError> {
    let mut counts = BTreeMap::new();
    for pixel in PIXELS {
        *counts.entry(pixel).or_insert(0) += 1;
    }
    let ([r, g, b], _) = counts
        .into_iter()
        .max_by_key(|(_, count)| *count)
        .ok_or_else(|| ToolError::new("empty image"))?;
    Ok(format!("#{r:02X}{g:02X}{b:02X}"))
}

fn server() -> FastMCP {
    FastMCP::new("Screenshot Demo").tools(tools![take_screenshot, dominant_color])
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
    async fn returns_a_png_and_its_dominant_color() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()).await?;

        let image = client.call_tool("take_screenshot", json!({})).await?;
        let block = serde_json::to_value(&image.raw().content)?;
        assert_eq!(block[0]["mimeType"], "image/png");
        assert!(
            block[0]["data"]
                .as_str()
                .is_some_and(|data| data.starts_with("iVBOR"))
        );
        assert_eq!(
            client.call_tool("dominant_color", json!({})).await?.text(),
            Some("#336699")
        );
        Ok(client.close().await?)
    }
}
