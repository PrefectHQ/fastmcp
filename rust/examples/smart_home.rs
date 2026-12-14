//! Mount simulated Hue and Fire TV controllers on a single hub.
use fastmcp::{FastMCP, State, tool, tools};
use std::sync::Arc;
use tokio::sync::Mutex;

type Light = Arc<Mutex<bool>>;
type Television = Arc<Mutex<String>>;

fn status(on: bool) -> &'static str {
    if on { "on" } else { "off" }
}

/// Switch the simulated light.
#[tool]
async fn set_light(State(light): State<Light>, on: bool) -> &'static str {
    *light.lock().await = on;
    status(on)
}

/// Read the light's power state.
#[tool]
async fn read_lights(State(light): State<Light>) -> &'static str {
    status(*light.lock().await)
}

/// Open an app on the simulated TV.
#[tool]
async fn launch_app(State(tv): State<Television>, app: String) -> String {
    tv.lock().await.clone_from(&app);
    app
}

/// Return to the TV's home screen.
#[tool]
async fn press_home(State(tv): State<Television>) -> &'static str {
    "Home".clone_into(&mut *tv.lock().await);
    "Home"
}

/// Report the active app.
#[tool]
async fn read_status(State(tv): State<Television>) -> String {
    tv.lock().await.clone()
}

fn server() -> FastMCP {
    let lights = FastMCP::new("Hue")
        .state(Light::default())
        .tools(tools![read_lights, set_light]);
    let tv = FastMCP::new("Fire TV")
        .state(Arc::new(Mutex::new("Home".to_owned())))
        .tools(tools![read_status, launch_app, press_home]);
    FastMCP::new("Smart home")
        .mount(&lights, Some("hue"))
        .mount(&tv, Some("fire_tv"))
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
    async fn smart_home_client() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()).await?;
        let result = client
            .call_tool("hue_set_light", json!({"on":true}))
            .await?;
        assert_eq!(result.text(), Some("on"));
        let result = client
            .call_tool("fire_tv_launch_app", json!({"app":"Music"}))
            .await?;
        assert_eq!(result.text(), Some("Music"));
        let result = client.call_tool("hue_read_lights", json!({})).await?;
        assert_eq!(result.text(), Some("on"));
        let result = client.call_tool("fire_tv_read_status", json!({})).await?;
        assert_eq!(result.text(), Some("Music"));
        let result = client.call_tool("fire_tv_press_home", json!({})).await?;
        assert_eq!(result.text(), Some("Home"));

        client.close().await?;
        Ok(())
    }
}
