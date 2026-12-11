//! What clients show about the server beside its name and version: its
//! title, description, website, and icons.

use crate::{FastMCP, protocol};

/// The server's display fields, sent in `serverInfo` and the discover
/// result.
#[derive(Clone, Debug, Default)]
pub(crate) struct Display {
    title: Option<String>,
    description: Option<String>,
    website_url: Option<String>,
    icons: Option<Vec<protocol::Icon>>,
}

impl Display {
    /// The server's identity with these fields.
    pub(crate) fn implementation(&self, name: String, version: String) -> protocol::Implementation {
        let mut implementation = protocol::Implementation::new(name, version);
        implementation.title.clone_from(&self.title);
        implementation.description.clone_from(&self.description);
        implementation.website_url.clone_from(&self.website_url);
        implementation.icons.clone_from(&self.icons);
        implementation
    }
}

impl FastMCP {
    /// The human-readable name that clients show for the server.
    #[must_use]
    pub fn title(self, title: impl Into<String>) -> Self {
        let title = title.into();
        self.configure(|c| c.display.title = Some(title))
    }

    /// A short description of the server that clients show.
    /// [`FastMCP::instructions`] is the text that tells a model how to use
    /// it.
    #[must_use]
    pub fn description(self, description: impl Into<String>) -> Self {
        let description = description.into();
        self.configure(|c| c.display.description = Some(description))
    }

    /// The address of the server's website.
    #[must_use]
    pub fn website_url(self, url: impl Into<String>) -> Self {
        let url = url.into();
        self.configure(|c| c.display.website_url = Some(url))
    }

    /// The icons that clients show for the server, replacing any set
    /// before.
    #[must_use]
    pub fn icons(self, icons: impl IntoIterator<Item = protocol::Icon>) -> Self {
        let icons = icons.into_iter().collect();
        self.configure(|c| c.display.icons = Some(icons))
    }
}

#[cfg(test)]
mod tests {
    use serde_json::json;

    use crate::{FastMCP, client::Client, protocol::Icon};

    #[tokio::test]
    async fn clients_see_the_display_fields() {
        let mcp = FastMCP::new("weather")
            .version("1.2.3")
            .title("Weather")
            .description("Forecasts by city.")
            .website_url("https://weather.example")
            .icons([Icon::new("https://weather.example/icon.png")]);
        let client = Client::connect(&mcp).await.unwrap();

        let info = json!(client.server_info().unwrap());

        assert_eq!(
            info,
            json!({
                "name": "weather",
                "version": "1.2.3",
                "title": "Weather",
                "description": "Forecasts by city.",
                "websiteUrl": "https://weather.example",
                "icons": [{ "src": "https://weather.example/icon.png" }],
            })
        );
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn a_server_without_them_sends_only_its_name_and_version() {
        let client = Client::connect(&FastMCP::new("plain").version("1"))
            .await
            .unwrap();

        let info = json!(client.server_info().unwrap());

        assert_eq!(info, json!({ "name": "plain", "version": "1" }));
        client.close().await.unwrap();
    }
}
