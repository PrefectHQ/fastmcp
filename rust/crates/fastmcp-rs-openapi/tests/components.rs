//! Component lists recorded by the Go port from Python `FastMCP` 4.2.8.
use fastmcp::{FastMCP, client::Client, middleware::DereferenceRefsMiddleware};
use fastmcp_openapi::{Kind, OpenApi, RouteMap};
use rstest::rstest;
use serde_json::{Value, json};
use std::{fs, path::PathBuf};

// Python converts numeric schema bounds to floats, so compare JSON numbers by value.
fn numbers(value: &mut Value) {
    match value {
        Value::Number(n) if n.is_f64() && n.as_f64().unwrap_or_default().fract() == 0.0 => {
            if let Ok(i) = n.as_f64().unwrap_or_default().to_string().parse::<i64>() {
                *value = json!(i);
            }
        }
        Value::Array(a) => a.iter_mut().for_each(numbers),
        Value::Object(o) => o.values_mut().for_each(numbers),
        _ => {}
    }
}
fn normalize(mut lists: Value) -> Value {
    numbers(&mut lists);
    for (kind, key) in [
        ("tools", "name"),
        ("resources", "uri"),
        ("resourceTemplates", "uriTemplate"),
    ] {
        let Value::Array(items) = &mut lists[kind] else {
            continue;
        };
        for item in &mut *items {
            if let Value::Object(m) = item {
                m.remove("title");
            }
        }
        items.sort_by_key(|x| x[key].to_string());
    }
    lists
}

#[rstest]
#[case("default")]
#[case("components")]
#[tokio::test]
async fn python_lists(#[case] config: &str, #[files("tests/testdata/docs/*.json")] path: PathBuf) {
    let golden = path
        .parent()
        .unwrap()
        .parent()
        .unwrap()
        .join("golden")
        .join(path.file_name().unwrap());
    let expected: Value = serde_json::from_slice(&fs::read(golden).unwrap()).unwrap();
    let mut options = OpenApi::new("http://api.test");
    if config == "components" {
        options = options
            .tag("api")
            .route(RouteMap::new(Kind::Exclude).method("DELETE"))
            .route(
                RouteMap::new(Kind::Template)
                    .method("GET")
                    .pattern(regex::Regex::new(r"\{").unwrap())
                    .tag("templated"),
            )
            .route(RouteMap::new(Kind::Resource).method("GET"));
    }
    let provider = options
        .provider(serde_json::from_slice(&fs::read(path).unwrap()).unwrap())
        .unwrap();
    let server = FastMCP::new("golden")
        .middleware(DereferenceRefsMiddleware::new())
        .add_provider(provider, None);
    let client = Client::connect(&server).await.unwrap();
    let actual = json!({"tools":client.list_tools().await.unwrap(),"resources":client.list_resources().await.unwrap(),"resourceTemplates":client.list_resource_templates().await.unwrap()});
    assert_eq!(normalize(actual), normalize(expected[config].clone()));
}

#[rstest]
#[tokio::test]
async fn broken_or_external_references(#[files("tests/testdata/refused/*.json")] path: PathBuf) {
    let doc = serde_json::from_slice(&fs::read(path).unwrap()).unwrap();
    assert!(matches!(
        OpenApi::new("https://example.test").provider(doc),
        Err(fastmcp_openapi::Error::Reference(_))
    ));
}

#[rstest]
#[case("ftp://api.test")]
#[case("https://user:secret@api.test")]
#[case("https://api.test?a=1")]
#[case("https://api.test#x")]
#[case("relative")]
fn invalid_base(#[case] url: &str) {
    assert!(matches!(
        OpenApi::new(url).provider(Value::Null),
        Err(fastmcp_openapi::Error::BaseUrl)
    ));
}

#[test]
fn only_openapi_three() {
    assert!(matches!(
        OpenApi::new("https://api.test").provider(json!({"openapi":"2.0"})),
        Err(fastmcp_openapi::Error::Version)
    ));
}

fn document(operations: &Value) -> Value {
    json!({"openapi":"3.1.1","info":{"title":"Items","version":"1"},"paths":{"/items":operations}})
}

#[test]
fn cyclic_parameter_reference() {
    let op = json!({"get":{"parameters":[{"$ref":"#/paths/~1items/get/parameters/0"}]}});
    assert!(matches!(
        OpenApi::new("https://api.test").provider(document(&op)),
        Err(fastmcp_openapi::Error::Reference(_))
    ));
}

#[tokio::test]
async fn typed_route_rules_and_parameter_overrides() {
    let op = json!({
        "parameters":[{"name":"q","in":"query","schema":{"type":"integer"}}],
        "get":{"tags":["admin"],"operationId":"list__items"},
        "post":{
            "operationId":"create",
            "parameters":[{"name":"q","in":"query","schema":{"type":"string"}},{"name":"id","in":"header"}],
            "requestBody":{"required":true,"content":{"application/json":{"schema":{"title":"1 item","type":"array","items":{"type":"integer"}}}}},
            "responses":{"204":{"description":"ok"},"200":{"description":"OK","content":{"application/json":{"schema":{"type":"integer"}}}}}
        }
    });
    let config = OpenApi::new("https://api.test")
        .route(RouteMap::new(Kind::Exclude).require_tag("admin"))
        .name("create", "Add-items");
    let server = fastmcp_openapi::from_openapi(document(&op), config).unwrap();
    let client = Client::connect(&server).await.unwrap();
    let tools = client.list_tools().await.unwrap();
    assert_eq!(tools.len(), 1);
    let tool = &tools[0];
    assert_eq!(tool.name, "Add_items");
    assert_eq!(tool.input_schema["properties"]["q"]["type"], "string");
    assert_eq!(tool.input_schema["required"], json!(["body_data"]));
    assert!(tool.output_schema.is_none());
}

#[tokio::test]
async fn permissive_outputs_preserve_wrapping() {
    let op = json!({"get":{"operationId":"size","responses":{"200":{"description":"OK","content":{"application/json":{"schema":{"type":"integer"}}}}}}});
    let server = fastmcp_openapi::from_openapi(
        document(&op),
        OpenApi::new("https://api.test").without_output_validation(),
    )
    .unwrap();
    let client = Client::connect(&server).await.unwrap();
    let tool = client.list_tools().await.unwrap().remove(0);
    assert_eq!(
        json!(tool.output_schema),
        json!({"type":"object","additionalProperties":true,"x-fastmcp-wrap-result":true,"properties":{"result":{}}})
    );
}

#[tokio::test]
async fn callback_overrides_rule_and_edits_the_resulting_component() {
    use fastmcp_openapi::Component;
    let spec = document(&json!({
      "get":{"operationId":"list","x-read":true},
      "post":{"operationId":"create"},
      "put":{"operationId":"replace"},
      "delete":{"operationId":"remove"}
    }));
    let options = OpenApi::new("https://api.test")
        .route(RouteMap::new(Kind::Exclude).method("DELETE"))
        .map_route(|route, kind| {
            assert_eq!(route.path, "/items");
            if route.operation.extensions.get("read") == Some(&json!(true)) {
                Kind::Resource
            } else if route.method == "PUT" {
                Kind::Template
            } else {
                kind
            }
        })
        .customize(|route, component| {
            let title = Some(format!("{} {}", route.method, route.path));
            match component {
                Component::Tool(t) => t.title = title,
                Component::Resource(r) => r.title = title,
                Component::Template(t) => t.title = title,
            }
        });
    assert!(!format!("{options:?}").contains("api.test"));
    let server = fastmcp_openapi::from_openapi(spec, options).unwrap();
    let client = Client::connect(&server).await.unwrap();
    let tools = client.list_tools().await.unwrap();
    assert_eq!(tools.len(), 1);
    assert_eq!(tools[0].title.as_deref(), Some("POST /items"));
    assert_eq!(
        client.list_resources().await.unwrap()[0].title.as_deref(),
        Some("GET /items")
    );
    assert_eq!(
        client.list_resource_templates().await.unwrap()[0]
            .title
            .as_deref(),
        Some("PUT /items")
    );
}

#[tokio::test]
async fn schema_examples_survive_the_model_upgrade() {
    let mut doc = document(&json!({"get":{
        "operationId":"find","parameters":[{"name":"page","in":"query","schema":{"type":"integer","example":4}}]
    }}));
    doc["openapi"] = json!("3.0.3");
    let options = OpenApi::new("https://api.test").map_route(|route, kind| {
        let oas3::spec::ObjectOrReference::Object(parameter) = &route.operation.parameters[0]
        else {
            panic!("inline parameter")
        };
        let model = json!(parameter.schema);
        assert_eq!(model["examples"], json!([4]));
        kind
    });
    let server = fastmcp_openapi::from_openapi(doc, options).unwrap();
    let client = Client::connect(&server).await.unwrap();
    let tool = client.list_tools().await.unwrap().remove(0);
    assert_eq!(tool.input_schema["properties"]["page"]["example"], 4);
}

#[tokio::test]
async fn access_flags_follow_references_to_component_properties() {
    let mut doc = document(&json!({"post":{
        "operationId":"save",
        "requestBody":{"required":true,"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Item"}}}},
        "responses":{"200":{"description":"OK","content":{"application/json":{"schema":{"$ref":"#/components/schemas/Item"}}}}}
    }}));
    doc["components"] = json!({"schemas":{
        "Item":{"type":"object","properties":{"id":{"$ref":"#/components/schemas/Identifier"},"note":{"$ref":"#/components/schemas/Note"}},"required":["id","note"]},
        "Identifier":{"type":"integer","readOnly":true},"Note":{"type":"string","writeOnly":true}
    }});
    let server = fastmcp_openapi::from_openapi(doc, OpenApi::new("https://api.test")).unwrap();
    let client = Client::connect(&server).await.unwrap();
    let tool = client.list_tools().await.unwrap().remove(0);
    assert_eq!(
        tool.input_schema["properties"],
        json!({"note":{"type":"string"}})
    );
    assert_eq!(tool.input_schema["required"], json!(["note"]));
    let output = tool.output_schema.unwrap();
    assert_eq!(output["properties"], json!({"id":{"type":"integer"}}));
    assert_eq!(output["required"], json!(["id"]));
}
