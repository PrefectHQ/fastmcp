//! What a `UsageMiddleware` with [`UsageRecorder`] records on the
//! `mcp.server.operation.duration` histogram.

use std::{collections::BTreeMap, io};

use fastmcp::{
    FastMCP,
    client::Client,
    middleware::{ToolTimeoutMiddleware, UsageMiddleware, UserId},
    prompts::{Arguments, Prompt},
    protocol::JsonObject,
    tools::{Tool, ToolError},
};
use opentelemetry_sdk::metrics::{
    InMemoryMetricExporter, PeriodicReader, SdkMeterProvider,
    data::{AggregatedMetrics::F64, MetricData::Histogram, ResourceMetrics},
};
use rstest::rstest;
use serde_json::json;
use tokio::{net::TcpListener, sync::oneshot};

use super::*;

/// A server with a tool that answers, one that fails, and a prompt, that
/// reports its usage to `recorder`.
fn server(recorder: UsageRecorder) -> FastMCP {
    FastMCP::new("usage-server")
        .tool(Tool::new("greet", |_: Context, _: JsonObject| async {
            "hi"
        }))
        .tool(Tool::new(
            "failing_tool",
            |_: Context, _: JsonObject| async {
                Err::<String, ToolError>(io::Error::other("boom").into())
            },
        ))
        .prompt(Prompt::new("greeting", |_: Context, _: Arguments| async {
            "hello"
        }))
        .middleware(UsageMiddleware::new(recorder, UserId::Omit))
}

/// The histogram's name, unit, bucket boundaries, and the attributes and
/// count of each data point, sorted.
type Recorded = (
    String,
    String,
    Vec<f64>,
    Vec<(BTreeMap<String, String>, u64)>,
);

fn recorded(exporter: &InMemoryMetricExporter) -> Recorded {
    let metrics = exporter.get_finished_metrics().unwrap();
    let scope = metrics
        .iter()
        .flat_map(ResourceMetrics::scope_metrics)
        .find(|s| s.scope().name() == SCOPE)
        .unwrap();
    let metric = scope
        .metrics()
        .find(|m| m.name() == DURATION_METRIC)
        .unwrap();
    let data = metric.data();
    let F64(Histogram(h)) = data else { panic!() };
    let mut points: Vec<_> = h
        .data_points()
        .map(|p| {
            (
                p.attributes()
                    .map(|kv| (kv.key.to_string(), kv.value.to_string()))
                    .collect(),
                p.count(),
            )
        })
        .collect();
    points.sort();
    let bounds = h.data_points().next().unwrap().bounds().collect();
    (
        metric.name().to_owned(),
        metric.unit().to_owned(),
        bounds,
        points,
    )
}

fn point(attributes: &[(&str, &str)]) -> (BTreeMap<String, String>, u64) {
    let attributes = attributes
        .iter()
        .map(|(k, v)| ((*k).to_owned(), (*v).to_owned()));
    (attributes.collect(), 1)
}

#[tokio::test]
async fn each_call_and_get_is_a_data_point_with_pythons_attributes() {
    let (provider, exporter) = metered();
    let client = Client::connect(&server(UsageRecorder::new(&provider)))
        .await
        .unwrap();

    client.call_tool("greet", json!({})).await.unwrap();
    let _ = client
        .call_tool("failing_tool", json!({}))
        .await
        .unwrap_err();
    let _ = client.call_tool("missing", json!({})).await.unwrap_err();
    client.get_prompt("greeting", json!({})).await.unwrap();
    client.close().await.unwrap();
    provider.force_flush().unwrap();

    let common = [
        ("mcp.protocol.version", "2026-07-28"),
        ("fastmcp.server.name", "usage-server"),
    ];
    let tool = |name: &'static str, rest: &[(&'static str, &'static str)]| {
        let mut attributes = vec![
            ("mcp.method.name", "tools/call"),
            ("gen_ai.operation.name", "execute_tool"),
        ];
        if !name.is_empty() {
            attributes.push(("gen_ai.tool.name", name));
        }
        attributes.extend(common);
        attributes.extend(rest);
        point(&attributes)
    };
    let prompt = point(
        &[
            [
                ("mcp.method.name", "prompts/get"),
                ("gen_ai.prompt.name", "greeting"),
            ]
            .as_slice(),
            &common,
        ]
        .concat(),
    );
    let mut want = vec![
        tool("greet", &[]),
        tool("failing_tool", &[("error.type", "tool_error")]),
        tool("", &[("rpc.status_code", "-32602")]),
        prompt,
    ];
    want.sort();
    let buckets = vec![
        0.01, 0.02, 0.05, 0.1, 0.2, 0.5, 1.0, 2.0, 5.0, 10.0, 30.0, 60.0, 120.0, 300.0,
    ];
    assert_eq!(
        recorded(&exporter),
        (DURATION_METRIC.to_owned(), "s".to_owned(), buckets, want)
    );
}

#[tokio::test]
async fn a_dropped_tool_call_records_one_cancelled_duration() {
    let (provider, exporter) = metered();
    let mcp = FastMCP::new("usage-server")
        .tool(Tool::new("waiting", |_: Context, _: JsonObject| {
            std::future::pending::<String>()
        }))
        .middleware(ToolTimeoutMiddleware::new().default_limit(std::time::Duration::ZERO))
        .middleware(UsageMiddleware::new(
            UsageRecorder::new(&provider),
            UserId::Omit,
        ));
    let client = Client::connect(&mcp).await.unwrap();

    let _ = client.call_tool("waiting", json!({})).await.unwrap_err();
    client.close().await.unwrap();
    provider.force_flush().unwrap();

    assert_eq!(
        recorded(&exporter).3,
        [point(&[
            ("mcp.method.name", "tools/call"),
            ("gen_ai.operation.name", "execute_tool"),
            ("gen_ai.tool.name", "waiting"),
            ("mcp.protocol.version", "2026-07-28"),
            ("fastmcp.server.name", "usage-server"),
            ("error.type", "cancelled"),
        ])]
    );
}

/// A meter provider that exports to an in-memory exporter, and the
/// exporter.
fn metered() -> (SdkMeterProvider, InMemoryMetricExporter) {
    let exporter = InMemoryMetricExporter::default();
    let provider = SdkMeterProvider::builder()
        .with_reader(PeriodicReader::builder(exporter.clone()).build())
        .build();
    (provider, exporter)
}

#[tokio::test]
async fn a_call_over_http_has_the_network_attributes_of_its_span() {
    let (provider, exporter) = metered();
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("http://{}/mcp", listener.local_addr().unwrap());
    let (stop, stopped) = oneshot::channel::<()>();
    let mcp = server(UsageRecorder::new(&provider));
    let shutdown = async move { drop(stopped.await) };
    let serving = tokio::spawn(async move {
        let config = fastmcp::transport::HttpConfig::default();
        mcp.serve_http(listener, config, shutdown).await
    });
    let client = Client::connect(url.as_str()).await.unwrap();

    client.call_tool("greet", json!({})).await.unwrap();
    client.close().await.unwrap();
    drop(stop);
    serving.await.unwrap().unwrap();
    provider.force_flush().unwrap();

    let (_, _, _, points) = recorded(&exporter);
    let network = [
        "network.transport",
        "network.protocol.name",
        "network.protocol.version",
    ];
    let attributes = &points[0].0;
    assert_eq!(
        network.map(|key| attributes.get(key).map(String::as_str)),
        [Some("tcp"), Some("http"), Some("1.1")]
    );
}

#[rstest]
#[case::hashed("3f2a", true, Some(KeyValue::new("enduser.pseudo.id", "3f2a")))]
#[case::raw("ada", false, Some(KeyValue::new("enduser.id", "ada")))]
#[case::nobody("", false, None)]
fn a_user_is_recorded_as_its_digest_or_its_identity(
    #[case] name: &str,
    #[case] hashed: bool,
    #[case] want: Option<KeyValue>,
) {
    assert_eq!(user(name, hashed), want);
}

#[test]
fn a_recorder_debugs_without_its_histogram() {
    let recorder = UsageRecorder::new(&SdkMeterProvider::default());
    assert_eq!(format!("{recorder:?}"), "UsageRecorder { .. }");
}
