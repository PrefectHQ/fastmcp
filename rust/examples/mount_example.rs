//! Mount the news and weather servers under separate namespaces.
use fastmcp::{FastMCP, Json, resource, resources, tool, tools};
use serde_json::{Value, json};

/// Get today's weather.
#[tool]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn get_weather_forecast(location: String) -> String {
    format!("Sunny skies for {location} today!")
}

/// Today's weather observations.
#[resource("weather://forecast")]
fn weather_data() -> Json<Value> {
    Json(json!({"temperature":72,"conditions":"sunny","humidity":45,"wind_speed":5}))
}

/// List today's headlines.
#[tool]
fn get_news_headlines() -> Json<Vec<String>> {
    Json(vec![
        "Local library opens".into(),
        "City approves new park".into(),
    ])
}

/// Today's news.
#[resource("news://headlines")]
fn news_data() -> Json<Value> {
    Json(json!({"headlines":get_news_headlines().0}))
}

/// Check the gateway.
#[tool]
fn check_app_status() -> Json<Value> {
    Json(json!({"status":"running","version":"1.0.0"}))
}

fn server() -> FastMCP {
    let weather = FastMCP::new("Weather")
        .tools(tools![get_weather_forecast])
        .resources(resources![weather_data]);
    let news = FastMCP::new("News")
        .tools(tools![get_news_headlines])
        .resources(resources![news_data]);
    FastMCP::new("Gateway")
        .tools(tools![check_app_status])
        .mount(&weather, Some("weather"))
        .mount(&news, Some("news"))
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
    async fn isolates_child_names() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()).await?;

        let forecast = client
            .call_tool("weather_get_weather_forecast", json!({"location":"Denver"}))
            .await?;
        assert_eq!(forecast.text(), Some("Sunny skies for Denver today!"));
        assert!(
            client
                .call_tool("get_weather_forecast", json!({"location":"Denver"}))
                .await
                .is_err()
        );
        let news = client.read_resource("news://news/headlines").await?;
        assert_eq!(news.contents.len(), 1);
        Ok(client.close().await?)
    }
}
