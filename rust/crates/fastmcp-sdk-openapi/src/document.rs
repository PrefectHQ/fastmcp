//! Keep the original JSON Schema fragments alongside the typed operation.
//! Round-tripping through the `OpenAPI` model loses inline $defs and defaults
//! whose value is null.
use super::{
    Body, Components, Error, OpenApi, Operation,
    routing::{Names, Schemas},
    schema,
};
use oas3::spec::Parameter;
use percent_encoding::percent_decode_str;
use serde_json::{Value, json};

pub(super) fn compile(mut document: Value, options: &OpenApi) -> Result<Components, Error> {
    let version = document["openapi"].as_str().unwrap_or_default();
    if !version.starts_with("3.0.") && !version.starts_with("3.1.") {
        return Err(Error::Version);
    }
    let legacy = version.starts_with("3.0.");
    document["openapi"] = json!("3.1.0");
    upgrade(&mut document, legacy);
    let mut model = document.clone();
    if legacy {
        upgrade_examples(&mut model);
    }
    let spec: oas3::Spec = serde_json::from_value(model)?;
    let mut components = Components::default();
    let mut names = Names::default();
    for (path, item) in spec.paths.unwrap_or_default() {
        for (method, route) in item.methods() {
            let raw = &document["paths"][&path];
            let operation = &raw[method.as_str().to_ascii_lowercase()];
            let mut parameters = vec![];
            let mut fields = vec![];
            for entry in [&operation["parameters"], &raw["parameters"]]
                .into_iter()
                .filter_map(Value::as_array)
                .flatten()
            {
                let entry = resolve(&document, entry)?;
                let p: Parameter = serde_json::from_value(entry.clone())?;
                if parameters.iter().any(|(_, other): &(String, Parameter)| {
                    other.name == p.name && other.location == p.location
                }) {
                    continue;
                }
                fields.push(schema::parameter(entry, &p));
                parameters.push((p.name.clone(), p));
            }
            let mut op = Operation {
                method,
                path: path.clone(),
                parameters,
                body: None,
            };
            let body = resolve(&document, &operation["requestBody"])?;
            if let Some((media, content)) = body["content"]
                .as_object()
                .and_then(|c| c.iter().find(|(_, v)| v.get("schema").is_some()))
            {
                let mut schema = schema::merge(&document, &content["schema"])?;
                schema::variants(&document, &mut schema)?;
                if schema.get("description").is_none() && body["description"].is_string() {
                    schema["description"] = body["description"].clone();
                }
                op.body = Some(Body {
                    media: media.clone(),
                    schema,
                    whole: None,
                    required: body["required"] == true,
                    encoding: content["encoding"].clone(),
                });
            }
            let input = schema::input(&document, &mut op, fields, body["required"] == true)?;
            let (mime, output) = response(&document, &operation["responses"], options.permissive)?;
            components.register(
                options,
                &mut names,
                route,
                op,
                Schemas {
                    input,
                    output,
                    mime,
                },
            );
        }
    }
    Ok(components)
}

pub(super) fn pointer<'a>(root: &'a Value, reference: &str) -> Result<&'a Value, Error> {
    reference
        .strip_prefix('#')
        .and_then(|path| root.pointer(&percent_decode_str(path).decode_utf8_lossy()))
        .ok_or_else(|| Error::Reference(reference.into()))
}

fn resolve<'a>(root: &'a Value, mut value: &'a Value) -> Result<&'a Value, Error> {
    let mut visited = std::collections::BTreeSet::new();
    while let Some(reference) = value["$ref"].as_str() {
        if !visited.insert(reference) {
            return Err(Error::Reference(reference.into()));
        }
        value = pointer(root, reference)?;
    }
    Ok(value)
}

fn response(
    root: &Value,
    responses: &Value,
    permissive: bool,
) -> Result<(String, Option<Value>), Error> {
    let mut choices = vec![];
    for (code, response) in responses.as_object().into_iter().flatten() {
        if code.starts_with('2') {
            choices.push((code, resolve(root, response)?));
        }
    }
    let bodiless = choices.iter().any(|(_, r)| {
        r["content"]
            .as_object()
            .is_none_or(serde_json::Map::is_empty)
    });
    let preferred = ["200", "201", "202", "204", "207"];
    choices.sort_by_key(|(code, _)| {
        preferred
            .iter()
            .position(|c| c == code)
            .unwrap_or(preferred.len())
    });
    let content = choices.first().and_then(|(_, r)| r["content"].as_object());
    let types = [
        "application/json",
        "application/vnd.api+json",
        "application/hal+json",
        "application/ld+json",
        "text/json",
    ];
    let chosen = content.and_then(|m| {
        types
            .iter()
            .find_map(|t| m.get_key_value(*t))
            .or_else(|| m.iter().next())
    });
    let Some((mime, media)) = chosen else {
        return Ok(("application/json".into(), None));
    };
    let output = if bodiless
        || media["schema"]
            .as_object()
            .is_none_or(serde_json::Map::is_empty)
    {
        None
    } else {
        Some(schema::output(root, &media["schema"], permissive)?)
    };
    Ok((mime.clone(), output))
}

// In a map of schemas, keys are user-provided names. In a schema, some
// keys contain literal instance data that must survive the upgrade intact.
fn walk(value: &mut Value, transform: &impl Fn(&mut serde_json::Map<String, Value>)) {
    match value {
        Value::Array(items) => items.iter_mut().for_each(|v| walk(v, transform)),
        Value::Object(map) => {
            for (key, child) in &mut *map {
                match (key.as_str(), child) {
                    (
                        "properties" | "schemas" | "patternProperties" | "$defs" | "definitions"
                        | "dependentSchemas" | "parameters" | "requestBodies" | "responses"
                        | "headers" | "callbacks" | "content" | "paths" | "pathItems" | "webhooks",
                        Value::Object(entries),
                    ) => {
                        for entry in entries.values_mut() {
                            walk(entry, transform);
                        }
                    }
                    ("default" | "example" | "examples" | "enum" | "const", _) => {}
                    (_, v) => walk(v, transform),
                }
            }
            transform(map);
        }
        _ => {}
    }
}

// The 3.1 model uses the examples array. Python still advertises singular
// examples in tool schemas, so keep the original spelling on the wire.
fn upgrade_examples(value: &mut Value) {
    walk(value, &|map| {
        if map.contains_key("type")
            && let Some(example) = map.remove("example")
        {
            map.entry("examples").or_insert(json!([example]));
        }
    });
}

fn upgrade(value: &mut Value, legacy: bool) {
    walk(value, &|map| {
        if map.get("nullable").is_some_and(Value::is_boolean)
            && map.remove("nullable") == Some(json!(true))
        {
            if let Some(choices) = map.get_mut("enum").and_then(Value::as_array_mut)
                && !choices.contains(&Value::Null)
            {
                choices.push(Value::Null);
            }
            if let Some(t) = map.get_mut("type") {
                match t {
                    Value::String(_) => *t = json!([t, "null"]),
                    Value::Array(types) if !types.contains(&json!("null")) => {
                        types.push(json!("null"));
                    }
                    _ => {}
                }
            } else if let Some(mut union) = map.remove("oneOf").or_else(|| map.remove("anyOf")) {
                if let Some(alts) = union.as_array_mut() {
                    alts.push(json!({"type":"null"}));
                }
                map.insert("anyOf".into(), union);
            } else {
                *map = serde_json::Map::from_iter([("anyOf".into(), json!([map,{"type":"null"}]))]);
            }
        }
        for (exclusive, bound) in [
            ("exclusiveMinimum", "minimum"),
            ("exclusiveMaximum", "maximum"),
        ] {
            if let Some(flag) = map.get(exclusive).and_then(|v| {
                v.as_bool()
                    .or_else(|| (legacy && (v == 0 || v == 1)).then_some(v == 1))
            }) {
                map.remove(exclusive);
                if flag && let Some(number) = map.remove(bound) {
                    map.insert(exclusive.into(), number);
                }
            }
        }
    });
}

#[cfg(test)]
mod tests {
    use super::*;
    use rstest::rstest;

    #[rstest]
    #[case("default")]
    #[case("example")]
    #[case("examples")]
    #[case("const")]
    #[case("enum")]
    fn schema_names_are_not_instance_keywords(#[case] name: &str) {
        let literal = json!({"type":"string","example":42,"nullable":true});
        let mut doc = json!({"components":{"schemas":{(name):{
            "type":"object","example":literal,"default":literal,
            "properties":{(name):{"type":"string","nullable":true,"example":"hello"}}
        }}}});
        upgrade(&mut doc, true);
        upgrade_examples(&mut doc);
        let schema = &doc["components"]["schemas"][name];
        assert_eq!(schema["examples"], json!([literal]));
        assert_eq!(schema["default"], literal);
        assert_eq!(
            schema["properties"][name],
            json!({"type":["string","null"],"examples":["hello"]})
        );
    }
    #[rstest]
    #[case(json!({"type":["integer"]}),json!({"type":["integer","null"]}))]
    #[case(json!({"type":["integer","null"]}),json!({"type":["integer","null"]}))]
    #[case(json!({"anyOf":[{"type":"integer"}]}),json!({"anyOf":[{"type":"integer"},{"type":"null"}]}))]
    #[case(json!({"oneOf":false}),json!({"anyOf":false}))]
    fn nullable_union(#[case] mut field: Value, #[case] expected: Value) {
        field["nullable"] = json!(true);
        upgrade(&mut field, false);
        assert_eq!(field, expected);
    }
}

#[cfg(test)]
mod operation_tests {
    use super::*;
    use crate::{Kind, RouteMap};

    #[test]
    fn nullable_array_and_exclusive_limits_in_a_composed_request() {
        let spec = json!({
          "openapi":"3.0.1","info":{"title":"test","version":"1"},
          "components":{"schemas":{"Item":{"type":"object","properties":{"count":{"type":"integer","minimum":0,"exclusiveMinimum":true}}}}},
          "paths":{"/items":{
            "delete":{"operationId":"remove"},
            "post":{"operationId":"insert","requestBody":{"content":{"application/json":{"schema":{
              "allOf":[{"$ref":"#/components/schemas/Item"},{"properties":{"count":{"maximum":25}}}],
              "properties":{
                "name":{"type":"string","exclusiveMinimum":false,"nullable":true,"enum":["a","b"]},
                "owner":{"allOf":[{"type":"string"}],"nullable":true},
                "nested":{"$ref":"#/components/schemas/Item"},
                "alias":{"$ref":"#/$defs/Alias"}
              },
              "$defs":{"Alias":{"type":"string"}}
            }}}},
            "responses":{"200":{"description":"OK","content":{"application/json":{"schema":{"$ref":"#/components/schemas/Item"}}}}}},
            "put":{"operationId":"replace","requestBody":{"content":{"application/json":{"schema":{"type":"array","title":"1 list","items":{"type":"string"}}}}},
              "responses":{"200":{"description":"OK","content":{"application/json":{"schema":{"type":"integer"}}}}}}
          }}
        });
        let config = OpenApi::new("https://items.test")
            .without_output_validation()
            .route(RouteMap::new(Kind::Exclude).method("DELETE"));
        let provider = config.provider(spec).unwrap();
        let tools = &provider.components.tools;
        assert_eq!(tools.len(), 2);
        assert!(tools[0].0.input_schema["properties"]["body_data"].is_object());
        assert_eq!(
            tools[0].0.output_schema.as_ref().unwrap()["x-fastmcp-wrap-result"],
            true
        );
        let input = &tools[1].0.input_schema;
        assert_eq!(
            input["properties"]["count"]["allOf"][0]["exclusiveMinimum"],
            0
        );
        assert_eq!(input["properties"]["owner"]["anyOf"][1]["type"], "null");
        assert_eq!(input["properties"]["name"]["enum"][2], Value::Null);
        assert!(input["$defs"]["Alias"].is_object());
        assert!(input["$defs"]["Item"].is_object());
    }
}
