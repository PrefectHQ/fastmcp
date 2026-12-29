//! Replay one local Jetstream commit. Poll from cursor `0` to read it.
use fastmcp::FastMCP;
use fastmcp_events::{Batch, Event, EventsExtension};
use schemars::JsonSchema;
use serde::{Deserialize, Serialize};

/// An AT Protocol record change.
#[derive(Serialize, Deserialize, JsonSchema)]
struct Commit {
    uri: String,
    operation: String,
}

fn server() -> Result<FastMCP, fastmcp_events::Error> {
    let events = EventsExtension::new();
    let commits = events.event::<Commit>("atproto.commit")?;
    commits.reader(|_, poll| async move {
        let mut batch = Batch {
            cursor: Some("1".into()),
            ..Batch::default()
        };
        match poll.cursor.as_deref() {
            Some("0") => {
                let commit = Commit {
                    uri: "at://did:plc:demo/app.bsky.feed.post/one".into(),
                    operation: "create".into(),
                };
                batch.events.push(Event::new(commit).id("one"));
            }
            Some("1") | None => {}
            Some(_) => return Err("unknown cursor".into()),
        }
        Ok(batch)
    })?;
    Ok(FastMCP::new("Jetstream replay").extension(events))
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    Ok(server()?.run().await?)
}

#[cfg(test)]
mod tests {
    use super::server;
    use fastmcp::client::Client;
    use fastmcp::protocol::{ClientRequest, CustomRequest, ServerResult};
    use serde_json::json;

    #[tokio::test]
    async fn polls_the_local_jetstream_replay() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()?).await?;

        let poll = CustomRequest::new(
            "events/poll",
            Some(json!({"name":"atproto.commit","cursor":"0"})),
        );
        let response = client
            .peer()
            .send_request(ClientRequest::CustomRequest(poll))
            .await?;
        let ServerResult::CustomResult(result) = response else {
            return Err("missing event batch".into());
        };
        assert_eq!(
            result.0["events"][0]["data"]["uri"],
            "at://did:plc:demo/app.bsky.feed.post/one"
        );
        assert_eq!(result.0["cursor"], "1");
        Ok(client.close().await?)
    }
}
