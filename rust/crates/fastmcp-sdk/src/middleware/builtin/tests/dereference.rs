use std::sync::Arc;

use rstest::rstest;
use serde_json::{Value, json};

use super::super::dereference::inlined;
use crate::{
    Context, FastMCP,
    client::Client,
    middleware::{DereferenceRefsMiddleware, Middleware, Next, RequestError},
    protocol::JsonObject,
    tools::Tool,
};

fn schema(value: &Value) -> Arc<JsonObject> {
    Arc::new(value.as_object().unwrap().clone())
}

fn inline(value: &Value) -> Value {
    Value::Object(JsonObject::clone(&inlined(&schema(value))))
}

#[test]
fn a_schema_without_references_is_returned_as_it_is() {
    let plain = schema(&json!({ "type": "object", "properties": { "a": { "type": "integer" } } }));

    assert!(Arc::ptr_eq(&inlined(&plain), &plain));
}

#[rstest]
#[case::reference(
    json!({
        "$defs": { "Pet": { "type": "string", "enum": ["cat", "dog"] } },
        "properties": { "pet": { "$ref": "#/$defs/Pet" } }
    }),
    json!({ "properties": { "pet": { "type": "string", "enum": ["cat", "dog"] } } })
)]
#[case::siblings_win(
    json!({
        "$defs": { "Pet": { "type": "string", "description": "a pet" } },
        "properties": { "pet": { "$ref": "#/$defs/Pet", "description": "your pet", "default": "cat" } }
    }),
    json!({ "properties": { "pet": { "type": "string", "description": "your pet", "default": "cat" } } })
)]
#[case::chained(
    json!({
        "$defs": { "A": { "properties": { "b": { "$ref": "#/$defs/B" } } }, "B": { "type": "integer" } },
        "properties": { "a": { "$ref": "#/$defs/A" } }
    }),
    json!({ "properties": { "a": { "properties": { "b": { "type": "integer" } } } } })
)]
#[case::in_a_list(
    json!({
        "$defs": { "N": { "type": "null" } },
        "anyOf": [{ "$ref": "#/$defs/N" }, { "type": "integer" }]
    }),
    json!({ "anyOf": [{ "type": "null" }, { "type": "integer" }] })
)]
#[case::definitions_keyword(
    json!({
        "definitions": { "N": { "type": "null" } },
        "properties": { "n": { "$ref": "#/definitions/N" } }
    }),
    json!({ "properties": { "n": { "type": "null" } } })
)]
#[case::root_reference(
    json!({ "$defs": { "R": { "type": "object" } }, "$ref": "#/$defs/R", "description": "d" }),
    json!({ "type": "object", "description": "d" })
)]
#[case::data_is_not_a_schema(
    json!({
        "$defs": { "N": { "type": "null" } },
        "properties": { "x": { "default": { "$ref": "#/$defs/N" }, "enum": [{ "$ref": "#/nowhere" }] } }
    }),
    json!({ "properties": { "x": { "default": { "$ref": "#/$defs/N" }, "enum": [{ "$ref": "#/nowhere" }] } } })
)]
#[case::a_property_named_ref(
    json!({
        "$defs": { "N": { "type": "null" } },
        "properties": { "$ref": { "type": "string" } }
    }),
    json!({ "properties": { "$ref": { "type": "string" } } })
)]
#[case::remote_references_are_removed(
    json!({
        "$defs": { "N": { "type": "null" } },
        "properties": { "x": { "$ref": "https://example.com/x.json", "description": "remote" } }
    }),
    json!({ "properties": { "x": { "description": "remote" } } })
)]
fn local_references_are_inlined_and_defs_removed(#[case] input: Value, #[case] expected: Value) {
    assert_eq!(inline(&input), expected);
}

#[test]
fn a_keyword_that_should_hold_schemas_but_does_not_is_kept() {
    let input = json!({ "$defs": { "A": {} }, "properties": 3 });

    assert_eq!(inline(&input), json!({ "properties": 3 }));
}

#[test]
fn copies_of_a_large_enum_count_toward_the_node_limit() {
    // 7,006 nodes in, and 5,002,003 out when every copy is inlined.
    let values: Vec<Value> = (0..5000).map(|n| json!(n)).collect();
    let properties: serde_json::Map<String, Value> = (0..1000)
        .map(|n| (format!("p{n}"), json!({ "$ref": "#/$defs/Big" })))
        .collect();
    let input = json!({
        "$defs": { "Big": { "enum": values } },
        "properties": properties
    });

    let result = inline(&input);

    assert_eq!(result.get("$defs"), input.get("$defs"));
}

fn chain(depth: usize, branching: bool) -> Value {
    let mut defs = serde_json::Map::new();
    defs.insert("d0".to_owned(), json!({ "type": "integer" }));
    for level in 1..=depth {
        let previous = json!({ "$ref": format!("#/$defs/d{}", level - 1) });
        let body = if branching {
            json!({ "anyOf": [previous.clone(), previous] })
        } else {
            json!({ "items": previous })
        };
        defs.insert(format!("d{level}"), body);
    }
    json!({ "$defs": defs, "properties": { "x": { "$ref": format!("#/$defs/d{depth}") } } })
}

#[rstest]
#[case::cycle(json!({
    "$defs": { "Tree": { "properties": { "child": { "$ref": "#/$defs/Tree" } } } },
    "$ref": "#/$defs/Tree"
}))]
#[case::self_reference(json!({ "properties": { "me": { "$ref": "#" } } }))]
#[case::missing_target(json!({ "properties": { "x": { "$ref": "#/$defs/Missing" } } }))]
#[case::not_a_schema_object(json!({
    "$defs": { "Any": true },
    "properties": { "x": { "$ref": "#/$defs/Any" } }
}))]
#[case::too_many_nodes(chain(20, true))]
#[case::too_deep(chain(130, false))]
fn a_schema_that_cannot_be_inlined_keeps_its_defs(#[case] input: Value) {
    let result = inline(&input);

    assert_eq!(result.get("$defs"), input.get("$defs"));
}

#[test]
fn a_root_reference_of_a_cyclic_schema_is_resolved_and_the_defs_kept() {
    let input = json!({
        "$defs": { "Tree": { "type": "object", "properties": { "child": { "$ref": "#/$defs/Tree" } } } },
        "$ref": "#/$defs/Tree",
        "title": "T"
    });

    let result = inline(&input);

    assert_eq!(
        result,
        json!({
            "type": "object",
            "properties": { "child": { "$ref": "#/$defs/Tree" } },
            "title": "T",
            "$defs": input["$defs"]
        })
    );
}

#[test]
fn a_remote_reference_is_removed_even_when_the_schema_cannot_be_inlined() {
    let input = json!({
        "properties": {
            "me": { "$ref": "#" },
            "far": { "$ref": "file:///etc/passwd" },
            "kept": { "default": { "$ref": "file:///x" } }
        }
    });

    let result = inline(&input);

    assert_eq!(
        result,
        json!({
            "properties": {
                "me": { "$ref": "#" },
                "far": {},
                "kept": { "default": { "$ref": "file:///x" } }
            }
        })
    );
}

/// Gives every tool listed a schema with a reference, which the schemas
/// generated here do not have: `schemars` inlines them.
struct WithRefs {
    output: bool,
}

impl Middleware for WithRefs {
    async fn on_list_tools(
        &self,
        ctx: Context,
        next: Next<(), Vec<crate::protocol::Tool>>,
    ) -> Result<Vec<crate::protocol::Tool>, RequestError> {
        let mut tools = next.run((), ctx).await?;
        for tool in &mut tools {
            tool.input_schema = schema(&json!({
                "$defs": { "N": { "type": "integer" } },
                "properties": { "n": { "$ref": "#/$defs/N" } }
            }));
            tool.output_schema = self.output.then(|| {
                schema(&json!({ "$ref": "#/$defs/N", "$defs": { "N": { "type": "integer" } } }))
            });
        }
        Ok(tools)
    }
}

#[rstest]
#[case::with_output(true, Some(json!({ "type": "integer" })))]
#[case::without_output(false, None)]
#[tokio::test]
async fn the_input_and_output_schemas_of_a_listed_tool_are_inlined(
    #[case] output: bool,
    #[case] expected_output: Option<Value>,
) {
    let tool = Tool::new("t", |_: Context, _: JsonObject| async { "x" });
    let mcp = FastMCP::new("s")
        .tool(tool)
        .middleware(DereferenceRefsMiddleware::new())
        .middleware(WithRefs { output });
    let client = Client::connect(&mcp).await.unwrap();

    let listed = client.list_tools().await.unwrap().remove(0);
    client.close().await.unwrap();

    assert_eq!(
        (
            Value::Object(JsonObject::clone(&listed.input_schema)),
            listed
                .output_schema
                .map(|schema| Value::Object(JsonObject::clone(&schema)))
        ),
        (
            json!({ "properties": { "n": { "type": "integer" } } }),
            expected_output
        )
    );
}
