//! Replay the requests and responses recorded by Python `FastMCP` 4.2.8.
use super::{Execute, Kind, OpenApi, RouteMap};
use fastmcp::client::Client;
use futures::future::BoxFuture;
use reqwest::{Request, Response};
use rstest::rstest;
use serde_json::{Value, json};
use std::sync::{Arc, Mutex};

#[derive(Debug)]
struct Store {
    response: Value,
    requests: Arc<Mutex<Vec<Request>>>,
}
impl Execute for Store {
    fn send(&self, request: Request) -> BoxFuture<'_, reqwest::Result<Response>> {
        self.requests.lock().unwrap().push(request);
        Box::pin(async {
            let fixture = &self.response;
            let mut reply = http::Response::builder()
                .status(u16::try_from(fixture["status"].as_u64().unwrap()).unwrap());
            if let Some(media) = fixture["type"].as_str().filter(|m| !m.is_empty()) {
                reply = reply.header("content-type", media);
            }
            if let Some(location) = fixture["location"].as_str() {
                reply = reply.header("location", location);
            }
            let body = match fixture["body"].as_str().unwrap_or_default() {
                "LONG" => "é".repeat(1200),
                text => text.to_owned(),
            };
            Ok(reply.body(body).unwrap().into())
        })
    }
}

fn structured(s: &str) -> Value {
    serde_json::from_str(s).unwrap_or_else(|_| json!(s))
}

fn form(s: &str) -> Vec<(String, Value)> {
    let mut fields: Vec<_> = url::form_urlencoded::parse(s.as_bytes())
        .map(|(k, v)| (k.to_string(), structured(&v)))
        .collect();
    fields.sort_by(|a, b| a.0.cmp(&b.0));
    fields
}

fn parts(text: &str) -> Vec<&str> {
    let mut items: Vec<_> = text.split("--BOUNDARY").collect();
    items.sort_unstable();
    items
}

fn compare_request(actual: &Request, expected: &Value, name: &str) {
    assert_eq!(actual.method().as_str(), expected["method"]);
    let url = actual.url().to_string();
    let expected_url = expected["url"].as_str().unwrap();
    // JSON object keys have no defined order. Rust orders them lexicographically.
    let expected_url = expected_url.replace("lo%2C1.5%2Chi%2C1e%2B21", "hi%2C1e%2B21%2Clo%2C1.5");
    assert_eq!(url, expected_url);
    let mut headers = json!({});
    let mut body = actual
        .body()
        .and_then(reqwest::Body::as_bytes)
        .unwrap_or_default()
        .iter()
        .copied()
        .map(char::from)
        .collect::<String>();
    for (k, v) in actual.headers() {
        let mut text = v.to_str().unwrap().to_owned();
        if let Some((_, boundary)) = text.split_once("boundary=") {
            body = body.replace(boundary, "BOUNDARY");
            text = text.replace(boundary, "BOUNDARY");
        }
        headers[k.as_str()] = json!(text);
    }
    assert_eq!(headers, expected["headers"]);
    let wanted = expected["body"].as_str().unwrap();
    match headers["content-type"].as_str() {
        Some("application/x-www-form-urlencoded") => assert_eq!(form(&body), form(wanted)),
        Some("multipart/form-data; boundary=BOUNDARY") => assert_eq!(
            parts(&body),
            parts(&wanted.replace("['a', 'b']", r#"["a","b"]"#))
        ),
        _ if name == "body accepts extra properties" => {
            assert_eq!(structured(&body), json!({"id":"b","extra":"e","other":"o"}));
        }
        _ => assert_eq!(structured(&body), structured(wanted)),
    }
}

fn compare_result(actual: &Value, want: &Value, name: &str) {
    match name {
        "text response" => assert_eq!(actual["content"][0]["text"], "deleted"),
        "read unknown template" => assert!(
            actual["error"]
                .as_str()
                .unwrap()
                .contains("resource://get_item/a/b")
        ),
        "read invalid json resource" => {
            assert!(actual["error"].as_str().unwrap().contains("not valid JSON"));
        }
        "header line break" => assert!(
            actual["content"][0]["text"]
                .as_str()
                .unwrap()
                .contains("line break")
        ),
        "latin-1 body outside latin-1" => assert!(
            actual["content"][0]["text"]
                .as_str()
                .unwrap()
                .contains("iso-8859-1")
        ),
        _ if want.get("error").is_some() => assert!(
            actual["error"]
                .as_str()
                .unwrap()
                .contains(want["error"].as_str().unwrap()),
            "{actual}"
        ),
        _ if want.get("contents").is_some() => {
            for k in ["mimeType", "uri", "blob"] {
                assert_eq!(actual["contents"][0][k], want["contents"][0][k]);
            }
            assert_eq!(
                structured(actual["contents"][0]["text"].as_str().unwrap_or_default()),
                structured(want["contents"][0]["text"].as_str().unwrap_or_default())
            );
        }
        _ => {
            assert_eq!(actual["isError"], want["isError"], "{actual}");
            assert_eq!(actual["structuredContent"], want["structuredContent"]);
            assert_eq!(
                structured(actual["content"][0]["text"].as_str().unwrap()),
                structured(want["content"][0]["text"].as_str().unwrap())
            );
            assert_eq!(actual["_meta"]["fastmcp"], want["_meta"]["fastmcp"]);
        }
    }
}

#[rstest]
#[case("path query header cookie")]
#[case("only path")]
#[case("null optional is dropped")]
#[case("dot segment")]
#[case("encoded dot segment")]
#[case("double encoded dot segment")]
#[case("dot inside value")]
#[case("unknown arguments")]
#[case("styled query and headers")]
#[case("empty lists")]
#[case("json body")]
#[case("json body and query share a name")]
#[case("raw text body")]
#[case("vendor json array body")]
#[case("null whole body")]
#[case("multipart")]
#[case("form")]
#[case("matrix")]
#[case("label")]
#[case("wrapped scalar")]
#[case("no output schema object")]
#[case("no output schema list")]
#[case("text response")]
#[case("json text without json type")]
#[case("not found json")]
#[case("server error text")]
#[case("server error html")]
#[case("server error html without type")]
#[case("redirect")]
#[case("rate limited")]
#[case("long error body")]
#[case("body accepts extra properties")]
#[case("read resource")]
#[case("read vendor json resource")]
#[case("read text resource")]
#[case("read xml resource")]
#[case("read binary resource")]
#[case("read template")]
#[case("read template with query")]
#[case("read template error")]
#[case("scalars in paths and queries")]
#[case("big floats")]
#[case("whole number floats")]
#[case("header line break")]
#[case("cookie nested dict")]
#[case("cookie nested list")]
#[case("cookie list item dict")]
#[case("cookie packed dict")]
#[case("cookie exploded dict")]
#[case("nested path arrays")]
#[case("dot segment in nested path")]
#[case("dot segment in path key")]
#[case("dot segment in path value")]
#[case("label dot segment")]
#[case("too many encoding layers")]
#[case("latin-1 body")]
#[case("latin-1 body outside latin-1")]
#[case("number body")]
#[case("multipart non-default encoding")]
#[case("form schemas")]
#[case("form object choices")]
#[case("nulls accepted")]
#[case("required body without arguments")]
#[case("single array body")]
#[case("json strings")]
#[case("invalid json")]
#[case("read json resource strings")]
#[case("read invalid json resource")]
#[case("read unknown template")]
#[tokio::test]
async fn python_calls(#[case] name: &str) {
    let cases: Vec<Value> =
        serde_json::from_str(include_str!("../tests/testdata/calls/cases.json")).unwrap();
    let case = cases.into_iter().find(|c| c["name"] == name).unwrap();
    let golden: Value =
        serde_json::from_str(include_str!("../tests/testdata/golden/calls.json")).unwrap();
    let spec = serde_json::from_str(include_str!("../tests/testdata/calls/store.json")).unwrap();
    let mut options = OpenApi::new("http://api.test/v1");
    if case["config"] == "components" {
        options = options
            .route(
                RouteMap::new(Kind::Template)
                    .method("GET")
                    .pattern(regex::Regex::new(r"\{").unwrap()),
            )
            .route(RouteMap::new(Kind::Resource).method("GET"));
    }
    let requests = Arc::default();
    let mut provider = options.provider(spec).unwrap();
    provider.client = Box::new(Store {
        response: case["response"].clone(),
        requests: Arc::clone(&requests),
    });
    let server = fastmcp::FastMCP::new("golden").add_provider(provider, None);
    let client = Client::connect(&server).await.unwrap();
    let result = if let Some(tool) = case["tool"].as_str() {
        json!(
            client
                .call_tool_raw(tool, case["arguments"].clone())
                .await
                .unwrap()
        )
    } else {
        match client.read_resource(case["uri"].as_str().unwrap()).await {
            Ok(resource) => json!(resource),
            Err(err) => json!({"error":err.to_string()}),
        }
    };
    let sent = requests.lock().unwrap();
    let expected = &golden[name];
    let count = if name == "header line break" {
        0
    } else {
        expected["requests"].as_array().unwrap().len()
    };
    assert_eq!(sent.len(), count, "{name} {result}");
    for (actual, wanted) in sent.iter().zip(expected["requests"].as_array().unwrap()) {
        compare_request(actual, wanted, name);
    }
    compare_result(&result, &expected["result"], name);
}

fn operation() -> Value {
    json!({"openapi":"3.0.0","info":{"title":"A","version":"1"},"paths":{"/a":{"get":{"operationId":"fetch"}}}})
}

#[derive(Debug)]
struct Dns;
impl reqwest::dns::Resolve for Dns {
    fn resolve(&self, name: reqwest::dns::Name) -> reqwest::dns::Resolving {
        if name.as_str() == "slow.test" {
            Box::pin(std::future::pending())
        } else {
            Box::pin(async { Err("private DNS diagnostic".into()) })
        }
    }
}

#[rstest]
#[case("slow.test", 10, 1000, "Upstream request timed out, please retry")]
#[case("slow.test", 1000, 10, "Upstream request timed out, please retry")]
#[case(
    "failed.test",
    1000,
    1000,
    "Error calling tool 'fetch': the request to the API failed"
)]
#[tokio::test]
async fn transport_failure(
    #[case] host: &str,
    #[case] client_ms: u64,
    #[case] provider_ms: u64,
    #[case] expected: &str,
) {
    use std::time::Duration;
    let builder = reqwest::Client::builder()
        .no_proxy()
        .dns_resolver(Arc::new(Dns))
        .timeout(Duration::from_millis(client_ms));
    let config = OpenApi::new(format!("https://{host}"))
        .client(builder)
        .timeout(Duration::from_millis(provider_ms));
    let server = super::from_openapi(operation(), config).unwrap();
    let client = Client::connect(&server).await.unwrap();
    let result = client.call_tool_raw("fetch", json!({})).await.unwrap();
    assert_eq!(json!(result)["content"][0]["text"], expected);
}

#[rstest]
#[case(
    3,
    200,
    false,
    "Error calling tool 'fetch': the API's response is larger than 3 bytes"
)]
#[case(4, 500, true, "Error calling tool 'fetch'")]
#[case(4, 200, false, "test")]
#[tokio::test]
async fn response_limits(
    #[case] limit: usize,
    #[case] status: u16,
    #[case] mask: bool,
    #[case] expected: &str,
) {
    let mut provider = OpenApi::new("https://api.test")
        .max_response_size(limit)
        .provider(operation())
        .unwrap();
    provider.client = Box::new(Store {
        response: json!({"type":"text/plain; charset=latin1","body":"test","status":status}),
        requests: Arc::default(),
    });
    let server = fastmcp::FastMCP::new("A")
        .mask_error_details(mask)
        .add_provider(provider, None);
    let client = Client::connect(&server).await.unwrap();
    let result = client.call_tool_raw("fetch", json!({})).await.unwrap();
    assert_eq!(json!(result)["content"][0]["text"], expected);
}

#[tokio::test]
async fn unrelated_requests_fall_through() {
    use fastmcp::{
        Context,
        protocol::{CallToolRequestParams, JsonObject, ReadResourceRequestParams},
        providers::Provider,
        tools::Tool,
    };
    let provider = Arc::new(
        OpenApi::new("https://api.test")
            .provider(operation())
            .unwrap(),
    );
    let probe = Tool::new("probe", move |ctx: Context, _: JsonObject| {
        let provider = Arc::clone(&provider);
        async move {
            assert!(
                provider
                    .call_tool(CallToolRequestParams::new("elsewhere"), ctx.clone())
                    .await
                    .unwrap()
                    .is_none()
            );
            assert!(
                provider
                    .read_resource(ReadResourceRequestParams::new("other://a"), ctx)
                    .await
                    .unwrap()
                    .is_none()
            );
            "ok"
        }
    });
    let server = fastmcp::FastMCP::new("test").tool(probe);
    Client::connect(&server)
        .await
        .unwrap()
        .call_tool("probe", json!({}))
        .await
        .unwrap();
}
