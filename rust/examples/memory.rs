//! Rank observations with cosine similarity over word counts in memory.
use fastmcp::{FastMCP, State, tool, tools};
use std::{collections::HashMap, sync::Arc};
use tokio::sync::RwLock;

struct Note {
    text: String,
    counts: Vector,
}
type Notes = Arc<RwLock<Vec<Note>>>;
type Vector = HashMap<String, f64>;

fn words(text: &str) -> Vector {
    let mut counts = Vector::new();
    for word in text.split_whitespace() {
        *counts.entry(word.to_lowercase()).or_default() += 1.0;
    }
    counts
}

fn dot(a: &Vector, b: &Vector) -> f64 {
    a.iter()
        .map(|(word, count)| count * b.get(word).copied().unwrap_or_default())
        .sum()
}

fn cosine(a: &Vector, b: &Vector) -> f64 {
    let norm = (dot(a, a) * dot(b, b)).sqrt();
    if norm == 0.0 { 0.0 } else { dot(a, b) / norm }
}

/// Save observations for this process.
#[tool]
async fn remember(State(notes): State<Notes>, contents: Vec<String>) -> String {
    let count = contents.len();
    let batch: Vec<_> = contents
        .into_iter()
        .map(|text| Note {
            counts: words(&text),
            text,
        })
        .collect();
    notes.write().await.extend(batch);
    format!("Saved {count} observations")
}

/// Find the observation with the closest matching word counts.
#[tool]
async fn nearest(State(notes): State<Notes>, query: String) -> String {
    let query = words(&query);
    let notes = notes.read().await;
    let mut best = 0.0;
    let mut result = "No match";
    for note in &*notes {
        let score = cosine(&query, &note.counts);
        if score > best {
            best = score;
            result = &note.text;
        }
    }
    result.to_owned()
}

/// Read every observation in insertion order.
#[tool]
async fn read_profile(State(notes): State<Notes>) -> String {
    notes
        .read()
        .await
        .iter()
        .map(|note| note.text.as_str())
        .collect::<Vec<_>>()
        .join("\n")
}

fn server() -> FastMCP {
    FastMCP::new("Memory")
        .state(Notes::default())
        .tools(tools![remember, nearest, read_profile])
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
    async fn memory_client() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()).await?;
        let result = client
            .call_tool(
                "remember",
                json!({"contents":["I brew tea","I bake bread","I brew black tea"]}),
            )
            .await?;
        assert_eq!(result.text(), Some("Saved 3 observations"));
        let result = client
            .call_tool("nearest", json!({"query":"black tea"}))
            .await?;
        assert_eq!(result.text(), Some("I brew black tea"));
        let result = client.call_tool("read_profile", json!({})).await?;
        assert_eq!(
            result.text(),
            Some("I brew tea\nI bake bread\nI brew black tea")
        );

        client.close().await?;
        Ok(())
    }
}
