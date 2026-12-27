//! Convert operation inputs and outputs to self-contained MCP schemas.
use super::{Error, Operation, document::pointer};
use oas3::spec::Parameter;
use serde_json::{Map, Value, json};

// JSON Schema allows booleans where object schemas are expected. Their
// equivalent object forms can carry a parameter's description and example.
fn annotated(schema: Value) -> Value {
    match schema {
        Value::Bool(true) => json!({}),
        Value::Bool(false) => json!({"not":{}}),
        other => other,
    }
}

pub(super) fn parameter(entry: &Value, param: &Parameter) -> Value {
    let schema = entry
        .get("schema")
        .or_else(|| entry["content"].as_object()?.values().next()?.get("schema"))
        .cloned()
        .unwrap_or_else(|| json!({}));
    let mut schema = annotated(schema);
    if schema.get("description").is_none()
        && let Some(desc) = param.description.as_ref().filter(|s| !s.is_empty())
    {
        schema["description"] = json!(desc);
    }
    if let Some(example) = &param.example
        && let Value::Object(m) = &mut schema
    {
        m.remove("examples");
        m.insert("example".into(), example.clone());
    }
    schema
}

pub(super) fn merge(root: &Value, source: &Value) -> Result<Value, Error> {
    let mut budget = 128;
    merge_members(root, source, &mut budget).map(annotated)
}

fn merge_members(root: &Value, source: &Value, budget: &mut usize) -> Result<Value, Error> {
    *budget = budget
        .checked_sub(1)
        .ok_or_else(|| Error::Reference("recursive composition".into()))?;
    let mut value = source.clone();
    let Some(map) = value.as_object_mut() else {
        return Ok(value);
    };
    let refs = map.remove("$ref");
    let all = map.remove("allOf");
    if refs.is_none() && all.is_none() {
        return Ok(value);
    }
    let mut members = vec![];
    if let Some(reference) = refs.as_ref().and_then(Value::as_str) {
        members.push(merge_members(root, pointer(root, reference)?, budget)?);
    }
    for member in all.as_ref().and_then(Value::as_array).into_iter().flatten() {
        members.push(merge_members(root, member, budget)?);
    }
    members.push(value);
    let mut merged = Map::new();
    let mut props = Map::new();
    let mut required = vec![];
    for mut member in members {
        if let Some(m) = member.as_object_mut() {
            for (name, prop) in m
                .remove("properties")
                .and_then(|p| p.as_object().cloned())
                .unwrap_or_default()
            {
                let mut field = prop;
                if let Some(other) = props.remove(&name)
                    && other != field
                {
                    field = json!({"allOf":[other,field]});
                }
                props.insert(name, field);
            }
            for name in m
                .remove("required")
                .as_ref()
                .and_then(Value::as_array)
                .into_iter()
                .flatten()
            {
                if !required.contains(name) {
                    required.push(name.clone());
                }
            }
            merged.append(m);
        }
    }
    if !props.is_empty() {
        merged.insert("properties".into(), Value::Object(props));
    }
    if !required.is_empty() {
        merged.insert("required".into(), Value::Array(required));
    }
    Ok(Value::Object(merged))
}

pub(super) fn input(
    root: &Value,
    op: &mut Operation,
    fields: Vec<Value>,
    required_body: bool,
) -> Result<Value, Error> {
    let mut props = Map::new();
    let mut required = vec![];
    let mut schema = json!({"type":"object"});
    if let Some(body) = &mut op.body {
        if let Some(fields) = body.schema["properties"]
            .as_object()
            .filter(|p| !p.is_empty())
        {
            props.clone_from(fields);
            let extra = &body.schema["additionalProperties"];
            if (extra == true || extra.is_object()) && body.is_json() {
                schema["additionalProperties"] = extra.clone();
            }
        } else {
            let mut name = body.schema["title"]
                .as_str()
                .unwrap_or("body")
                .to_ascii_lowercase()
                .replace(|c: char| !c.is_ascii_alphanumeric(), "_");
            if name.is_empty() || name.starts_with(|c: char| c.is_ascii_digit()) {
                name = "body_data".into();
            }
            props.insert(name.clone(), body.schema.clone());
            body.whole = Some(name);
        }
        if let Some(defs) = body.schema.get("$defs") {
            schema["$defs"] = defs.clone();
        }
    }
    let mut params = Map::new();
    let all: Vec<_> = op.parameters.iter().map(|(_, p)| p.name.clone()).collect();
    for ((arg, param), mut field) in op.parameters.iter_mut().zip(fields) {
        if props.contains_key(arg) || all.iter().filter(|n| n == &arg).count() > 1 {
            let location = format!("{:?}", param.location);
            *arg = format!("{arg}__{}", location.to_ascii_lowercase());
            let desc = field["description"].as_str().unwrap_or_default();
            field["description"] = json!(format!("{desc} ({location} parameter)").trim());
        }
        if param.required == Some(true) {
            required.push(json!(arg));
        }
        params.insert(arg.clone(), field);
    }
    if required_body && let Some(body) = &op.body {
        if let Some(name) = &body.whole {
            required.push(json!(name));
        } else if let Some(names) = body.schema["required"].as_array() {
            required.extend_from_slice(names);
        }
    }
    params.append(&mut props);
    schema["properties"] = Value::Object(params);
    schema["required"] = Value::Array(required);
    let input = convert(root, schema, "readOnly")?;
    if let Some(body) = &mut op.body {
        body.schema = convert(root, body.schema.take(), "readOnly")?;
    }
    Ok(input)
}

pub(super) fn output(root: &Value, schema: &Value, permissive: bool) -> Result<Value, Error> {
    let mut value = merge(root, schema)?;
    if let Some(name) = schema["$ref"]
        .as_str()
        .and_then(|r| r.strip_prefix("#/components/schemas/"))
        .filter(|s| !s.contains('/'))
    {
        value["x-fastmcp-top-level-schema"] = json!(name);
    }
    let wrap = value["type"] != "object";
    if permissive {
        let mut result = json!({"type":"object","additionalProperties":true});
        if wrap {
            result["x-fastmcp-wrap-result"] = json!(true);
            result["properties"] = json!({"result":{}});
        }
        return Ok(result);
    }
    if wrap {
        value = json!({"type":"object","properties":{"result":value},"required":["result"],"x-fastmcp-wrap-result":true});
    }
    convert(root, value, "writeOnly")
}

fn convert(root: &Value, mut value: Value, remove: &str) -> Result<Value, Error> {
    let mut defs = Map::new();
    visit(root, &mut value, remove, &mut defs, 64)?;
    if !defs.is_empty() {
        if let Some(own) = value.get_mut("$defs").and_then(Value::as_object_mut) {
            defs.append(own);
        }
        value["$defs"] = Value::Object(defs);
    }
    Ok(value)
}

fn hidden(root: &Value, field: &Value, keyword: &str) -> bool {
    let mut target = field;
    for _ in 0..64 {
        if let Some(flag) = target[keyword].as_bool() {
            return flag;
        }
        let Some(next) = target["$ref"].as_str().and_then(|r| pointer(root, r).ok()) else {
            return false;
        };
        target = next;
    }
    false
}

fn visit(
    root: &Value,
    value: &mut Value,
    remove: &str,
    defs: &mut Map<String, Value>,
    depth: u8,
) -> Result<(), Error> {
    if depth == 0 {
        return Err(Error::Reference("schema nesting exceeds 64 levels".into()));
    }
    let Some(m) = value.as_object_mut() else {
        return Ok(());
    };
    if let Some(reference) = m
        .get("$ref")
        .and_then(Value::as_str)
        .filter(|r| !r.starts_with("#/$defs/"))
    {
        pointer(root, reference)?;
        let path = percent_encoding::percent_decode_str(reference).decode_utf8_lossy();
        let path = path
            .strip_prefix("#/components/schemas/")
            .ok_or_else(|| Error::Reference(reference.into()))?;
        let (head, tail) = path.split_at(path.find('/').unwrap_or(path.len()));
        let key = head.replace("~1", "/").replace("~0", "~");
        if !defs.contains_key(&key) {
            let mut schema = root["components"]["schemas"][&key].clone();
            defs.insert(key.clone(), Value::Null);
            visit(root, &mut schema, remove, defs, depth - 1)?;
            defs.insert(key, schema);
        }

        m.insert("$ref".into(), json!(format!("#/$defs/{head}{tail}")));
    }
    if let Some(one) = m.remove("oneOf") {
        m.insert("anyOf".into(), one);
    }
    for key in [
        "readOnly",
        "writeOnly",
        "xml",
        "externalDocs",
        "deprecated",
        "discriminator",
    ] {
        m.remove(key);
    }
    let mut removed = vec![];
    for (key, child) in &mut *m {
        match key.as_str() {
            "properties" | "$defs" | "definitions" | "patternProperties" => {
                if let Some(properties) = child.as_object_mut() {
                    if key == "properties" {
                        properties.retain(|name, field| {
                            if hidden(root, field, remove) {
                                removed.push(json!(name));
                                false
                            } else {
                                true
                            }
                        });
                    }
                    for field in properties.values_mut() {
                        visit(root, field, remove, defs, depth - 1)?;
                    }
                }
            }
            "allOf" | "anyOf" | "prefixItems" => {
                for field in child.as_array_mut().into_iter().flatten() {
                    visit(root, field, remove, defs, depth - 1)?;
                }
            }
            "items" | "additionalProperties" | "not" => {
                visit(root, child, remove, defs, depth - 1)?;
            }
            _ => {}
        }
    }
    if let Some(required) = m.get_mut("required").and_then(Value::as_array_mut) {
        required.retain(|v| !removed.contains(v));
        if required.is_empty() && !removed.is_empty() {
            m.remove("required");
        }
    }
    Ok(())
}

// Each discriminator branch contributes the fields that only a caller of
// that variant can send. Common fields retain the base schema's constraints.
pub(super) fn variants(root: &Value, schema: &mut Value) -> Result<(), Error> {
    let discriminator = &schema["discriminator"];
    let (Some(tag), Some(mapping)) = (
        discriminator["propertyName"].as_str(),
        discriminator["mapping"].as_object(),
    ) else {
        return Ok(());
    };
    let mut properties = schema["properties"]
        .as_object()
        .cloned()
        .unwrap_or_default();
    let mut alternatives = std::collections::BTreeMap::<String, Vec<Value>>::new();
    let mut variants = vec![];
    for (name, target) in mapping {
        let path = target.as_str().unwrap_or_default();
        let member = if path.starts_with('#') {
            pointer(root, path)?
        } else {
            &root["components"]["schemas"][path]
        };
        let child = merge(root, member)?;
        let mut fields = vec![];
        for (key, value) in child["properties"].as_object().into_iter().flatten() {
            if !properties.contains_key(key) {
                fields.push(key.clone());
                let values = alternatives.entry(key.clone()).or_default();
                if !values.contains(value) {
                    values.push(value.clone());
                }
            }
        }
        variants.push((format!("'{name}'"), fields));
    }
    let mut uses = vec![];
    let mut labels = vec![];
    for (label, mut fields) in variants {
        fields.sort_by_key(|k| (k != tag, alternatives[k].len()));
        if !fields.is_empty() {
            uses.push(format!("{label} uses {}", fields.join(", ")));
        }
        labels.push(label);
    }
    for (key, mut fields) in alternatives {
        properties.insert(
            key,
            if fields.len() == 1 {
                fields.remove(0)
            } else {
                json!({"anyOf":fields})
            },
        );
    }
    let field = properties
        .entry(tag)
        .or_insert_with(|| json!({"type":"string"}));
    *field = annotated(field.take());
    let mut note = format!(
        "{} Selects the variant. Accepted values: {}.",
        field["description"].as_str().unwrap_or_default(),
        labels.join(", ")
    );
    if !uses.is_empty() {
        note.push(' ');
        note.push_str(&uses.join("; "));
        note.push_str(". Send only the fields belonging to the selected variant.");
    }
    field["description"] = json!(note.trim());
    schema["properties"] = Value::Object(properties);
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use rstest::rstest;

    #[rstest]
    #[case(true,json!({"description":"Selects the variant. Accepted values: 'cat'."}))]
    #[case(false,json!({"not":{},"description":"Selects the variant. Accepted values: 'cat'."}))]
    fn boolean_discriminator(#[case] flag: bool, #[case] expected: Value) {
        let mut schema = json!({"discriminator":{"propertyName":"kind","mapping":{"cat":"Cat"}},"properties":{"kind":flag}});
        let root = json!({"components":{"schemas":{"Cat":{"type":"object"}}}});
        variants(&root, &mut schema).unwrap();
        assert_eq!(schema["properties"]["kind"], expected);
    }
    #[test]
    fn boolean_parameter_schema_can_carry_an_example() {
        let raw = json!({"name":"flag","in":"query","schema":true,"example":1});
        let p = serde_json::from_value(raw.clone()).unwrap();
        assert_eq!(parameter(&raw, &p), json!({"example":1}));
    }

    #[test]
    fn false_schema_rejects_every_value() {
        assert_eq!(
            merge(&Value::Null, &Value::Bool(false)).unwrap(),
            json!({"not":{}})
        );
    }

    #[test]
    fn composed_properties_have_unique_required_names() {
        let schema =
            json!({"allOf":[true,{"type":"object","required":["id"]},{"required":["id"]}]});
        let merged = merge(&Value::Null, &schema).unwrap();
        assert_eq!(merged, json!({"type":"object","required":["id"]}));
    }

    #[test]
    fn cycles_in_composition_fail() {
        let source = json!({"$ref":"#/components/schemas/A"});
        let root = json!({"components":{"schemas":{"A":source}}});
        assert!(matches!(merge(&root, &source), Err(Error::Reference(_))));
    }

    #[test]
    fn nested_reference_must_name_a_schema() {
        let schema = json!({"items":{"$ref":"#/info"}});
        assert!(matches!(
            convert(&json!({"info":{}}), schema, "readOnly"),
            Err(Error::Reference(_))
        ));
    }

    #[test]
    fn permissive_objects_have_no_wrap_flag() {
        assert_eq!(
            output(&Value::Null, &json!({"type":"object"}), true).unwrap(),
            json!({"type":"object","additionalProperties":true})
        );
    }

    #[test]
    fn invalid_inline_definitions_are_not_traversed() {
        let schema = json!({"$defs":false});
        assert_eq!(
            convert(&Value::Null, schema.clone(), "readOnly").unwrap(),
            schema
        );
    }

    #[rstest]
    #[case(json!({}),"Selects the variant. Accepted values: 'cat', 'dog'.")]
    #[case(json!({"properties":{"age":{"type":"integer"}}}),"Selects the variant. Accepted values: 'cat', 'dog'. 'cat' uses age; 'dog' uses age. Send only the fields belonging to the selected variant.")]
    fn inferred_tag(#[case] subtype: Value, #[case] expected: &str) {
        let root = json!({"components":{"schemas":{"Animal":subtype}}});
        let mut schema = json!({"discriminator":{"propertyName":"kind","mapping":{"cat":"Animal","dog":"Animal"}}});
        variants(&root, &mut schema).unwrap();
        assert_eq!(
            schema["properties"]["kind"],
            json!({"type":"string","description":expected})
        );
    }
}

#[cfg(test)]
mod access_tests {
    use super::*;
    #[test]
    fn references_cannot_expand_the_stack_without_bound() {
        let mut schema = json!({});
        for _ in 0..65 {
            schema = json!({"items":schema});
        }
        assert!(matches!(
            convert(&Value::Null, schema, "readOnly"),
            Err(Error::Reference(_))
        ));
    }
    #[test]
    fn a_cyclic_reference_has_no_access_flag() {
        let root = json!({"components":{"schemas":{"X":{"$ref":"#/components/schemas/X"}}}});
        assert!(!hidden(
            &root,
            &root["components"]["schemas"]["X"],
            "readOnly"
        ));
    }

    #[test]
    fn drop_a_required_list_emptied_by_access_filtering() {
        let schema = json!({"type":"object","properties":{"password":{"writeOnly":true}},"required":["password"]});
        assert_eq!(
            output(&Value::Null, &schema, false).unwrap(),
            json!({"type":"object","properties":{}})
        );
    }
    #[test]
    fn distinct_variants_describe_conflicting_properties() {
        let root = json!({"components":{"schemas":{"A":{"properties":{"kind":{"type":"string"},"len":{"type":"string"}}},"B":{"properties":{"len":{"type":"integer"}}}}}});
        let mut schema = json!({"properties":{"kind":{"type":"string"}},"discriminator":{"propertyName":"kind","mapping":{"a":"#/components/schemas/A","b":"B"}}});
        variants(&root, &mut schema).unwrap();
        assert_eq!(
            schema["properties"]["len"],
            json!({"anyOf":[{"type":"string"},{"type":"integer"}]})
        );
    }
}
