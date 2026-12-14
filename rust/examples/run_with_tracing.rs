//! Trace a server to stderr, leaving stdout for MCP.
//! The test connects an OpenTelemetry exporter and verifies the parent span.
use fastmcp::{FastMCP, tool, tools};
use fastmcp_otel::Telemetry;

/// Check connectivity.
#[tool]
fn ping() -> &'static str {
    "pong"
}

fn server(telemetry: Telemetry) -> FastMCP {
    FastMCP::new("Traced server")
        .tools(tools![ping])
        .telemetry(telemetry)
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    tracing_subscriber::fmt()
        .with_writer(std::io::stderr)
        .with_span_events(tracing_subscriber::fmt::format::FmtSpan::CLOSE)
        .init();
    Ok(server(Telemetry::from_env()?).run().await?)
}

#[cfg(test)]
mod tests {
    use super::server;
    use fastmcp::client::Client;
    use fastmcp_otel::Telemetry;
    use opentelemetry::trace::{SpanKind, TracerProvider as _};
    use opentelemetry_sdk::trace::{InMemorySpanExporter, SdkTracerProvider};
    use serde_json::json;
    use tracing_subscriber::layer::SubscriberExt as _;

    #[tokio::test]
    async fn links_client_and_server_spans() -> Result<(), Box<dyn std::error::Error>> {
        let exporter = InMemorySpanExporter::default();
        let provider = SdkTracerProvider::builder()
            .with_simple_exporter(exporter.clone())
            .build();
        let telemetry = Telemetry::default();
        let layer = telemetry.layer(provider.tracer(fastmcp_otel::SCOPE));
        let _guard = tracing::subscriber::set_default(tracing_subscriber::registry().with(layer));
        let client = Client::builder()
            .telemetry(telemetry)
            .connect(&server(telemetry))
            .await?;

        client.call_tool("ping", json!({})).await?;
        client.close().await?;
        let spans = exporter.get_finished_spans()?;
        let request = |kind| {
            spans
                .iter()
                .find(|s| s.name == "tools/call ping" && s.span_kind == kind)
        };
        let sent = request(SpanKind::Client).ok_or("missing client span")?;
        let received = request(SpanKind::Server).ok_or("missing server span")?;
        assert_eq!(received.parent_span_id, sent.span_context.span_id());
        Ok(())
    }
}
