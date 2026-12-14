use std::sync::Arc;

use crate::transforms::tests::{echo, lookup::detached};
use rstest::rstest;
use serde_json::{Value, json};

use super::{ArgTransform, Shape, ToolTransform, ToolTransformConfig};
use crate::{
    FastMCP,
    protocol::{self, JsonObject},
    server::logs::Logs,
    transforms::{ServedTool, Transform},
};

fn object(value: Value) -> JsonObject {
    serde_json::from_value(value).unwrap_or_default()
}

/// A tool whose `point` argument's type is in `$defs`.
fn located() -> protocol::Tool {
    let schema = json!({
        "type": "object",
        "properties": {
            "point": {"$ref": "#/$defs/Point", "default": {"x": 0}},
            "label": {"type": "string"},
        },
        "required": ["label"],
        "$defs": {"Point": {"type": "object", "properties": {"x": {"type": "integer"}}}},
    });
    protocol::Tool::new_with_raw("locate", None, Arc::new(object(schema)))
}

#[rstest]
#[case::kept(ArgTransform::new(), json!(["Point"]))]
#[case::hidden(ArgTransform::new().hide(), json!(null))]
#[case::retyped(
    ArgTransform::new().schema(object(json!({"$ref": "#/$defs/Spot", "$defs": {"Spot": {"type": "string"}}}))),
    json!(["Spot"])
)]
fn defs_follow_the_arguments_that_use_them(#[case] point: ArgTransform, #[case] defs: Value) {
    let config = ToolTransformConfig::new().argument("point", point);

    let shape = Shape::new(&config, &located()).ok();
    let schema = shape.map(|shape| Value::Object((*shape.definition.input_schema).clone()));
    let names = schema
        .as_ref()
        .and_then(|schema| schema["$defs"].as_object())
        .map(|defs| defs.keys().cloned().collect::<Vec<_>>());

    assert_eq!(serde_json::to_value(names).unwrap(), defs);
}

#[test]
fn an_identical_def_from_a_new_type_is_no_collision() {
    let same = json!({"$ref": "#/$defs/Point", "$defs": {"Point": {"type": "object", "properties": {"x": {"type": "integer"}}}}});
    let config =
        ToolTransformConfig::new().argument("point", ArgTransform::new().schema(object(same)));

    assert!(Shape::new(&config, &located()).is_ok());
}

#[test]
fn a_tool_without_properties_has_none() {
    let bare = protocol::Tool::new_with_raw("bare", None, Arc::new(JsonObject::new()));

    let shape = Shape::new(&ToolTransformConfig::new().name("b"), &bare).ok();
    let schema = shape.map(|shape| Value::Object((*shape.definition.input_schema).clone()));

    assert_eq!(
        schema,
        Some(
            json!({"type": "object", "properties": {}, "required": [], "additionalProperties": false})
        )
    );
}

#[tokio::test]
async fn a_config_that_cannot_apply_is_logged_once() {
    let (logs, _guard) = Logs::capture();
    let tool = ServedTool::from(echo("t"));
    let transform = ToolTransform::new([(
        "t",
        ToolTransformConfig::new().argument("missing", ArgTransform::new()),
    )])
    .unwrap();
    let ctx = detached(&FastMCP::new("s"));

    let first = transform.list_tools(vec![tool.clone()], &ctx).await;
    let second = transform.list_tools(vec![tool], &ctx).await;

    assert_eq!(
        (
            first.map(|tools| tools.len()).ok(),
            second.map(|tools| tools.len()).ok(),
            logs.messages()
        ),
        (
            Some(0),
            Some(0),
            vec!["a tool transform cannot apply, so the tool is hidden".to_owned()]
        )
    );
}

#[tokio::test]
async fn a_configured_function_forwards_to_its_parent() {
    let config = ToolTransformConfig::new().function(|_, _, forward: super::Forward| async move {
        forward.call(JsonObject::new()).await
    });

    let shown = format!("{config:?}");

    let server = FastMCP::new("s")
        .tool(echo("t").tags(["public"]))
        .add_transform(ToolTransform::new([("t", config)]).unwrap());
    let client = crate::client::Client::connect(&server).await.unwrap();
    let response = client.call_tool_raw("t", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert!(shown.contains("function: true"), "{shown}");
    assert_eq!(response.content[0].as_text().unwrap().text, "t");
}

#[tokio::test]
async fn an_output_override_preserves_a_request_for_input() {
    let config = ToolTransformConfig::new()
        .output_schema(object(json!({"type":"string"})))
        .function(|_, _, _| async {
            let ask = protocol::InputRequiredResult::new(None, Some("continue".to_owned()));
            Ok(protocol::CallToolResponse::InputRequired(ask))
        });
    let server = FastMCP::new("s")
        .tool(echo("t"))
        .add_transform(ToolTransform::new([("t", config)]).unwrap());
    let result = server
        .handle()
        .call_tool(protocol::CallToolRequestParams::new("t"), detached(&server))
        .await
        .unwrap();
    assert!(
        matches!(result, protocol::CallToolResponse::InputRequired(input) if input.request_state.as_deref() == Some("continue"))
    );
}

#[tokio::test]
async fn an_output_override_keeps_a_replacement_functions_error_and_metadata() {
    let config = ToolTransformConfig::new()
        .output_schema(object(json!({"type":"string"})))
        .function(|_, _, _| async {
            let mut result =
                protocol::CallToolResult::success(vec![protocol::ContentBlock::text("refused")]);
            result.structured_content = Some(json!({"result":"detail"}));
            result.meta = Some(protocol::MetaObject(object(json!({"key":"value"}))));
            result.is_error = Some(true);
            Ok(protocol::CallToolResponse::Complete(result))
        });
    let server = FastMCP::new("s")
        .tool(echo("t"))
        .add_transform(ToolTransform::new([("t", config)]).unwrap());
    let client = crate::client::Client::connect(&server).await.unwrap();
    let result = client.call_tool_raw("t", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(result.content[0].as_text().unwrap().text, "refused");
    assert_eq!(result.is_error, Some(true));
    assert_eq!(result.meta.unwrap()["key"], "value");
    assert_eq!(result.structured_content, None);
}
