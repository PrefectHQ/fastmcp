//! A tool as a [`ToolTransformConfig`] changes it: its definition, and how
//! its arguments map to the tool's.

use std::{
    borrow::Cow,
    collections::{BTreeMap, BTreeSet},
    sync::Arc,
};

use serde_json::Value;

use super::{ArgTransform, ToolTransformConfig};
use crate::{
    protocol::{self, JsonObject, MetaObject},
    tools::schema,
};

/// The `_meta` namespaces the framework owns, which a config's `meta`
/// keeps, as Python does, because the server and the MCP Apps extension
/// read them.
const FRAMEWORK_META: [&str; 2] = ["fastmcp", "ui"];

/// A tool as a config changes it.
pub(super) struct Shape {
    pub(super) definition: protocol::Tool,
    /// Forwarding inherits the parent's result. Only a different,
    /// unwrapped non-object schema suppresses its structured content.
    pub(super) suppress_structured: bool,
    /// Each argument's new name, mapped to its name in the tool.
    pub(super) to_parent: BTreeMap<String, String>,
    /// The new names of the arguments clients must give.
    pub(super) required: BTreeSet<String>,
    /// The hidden arguments that get a value of the transform's, by their
    /// names in the tool.
    pub(super) hidden: BTreeMap<String, ArgTransform>,
}

impl Shape {
    /// `config` applied to `parent`, or why it cannot apply, in Python's
    /// words.
    pub(super) fn new(
        config: &ToolTransformConfig,
        parent: &protocol::Tool,
    ) -> Result<Self, String> {
        let input = &parent.input_schema;
        let empty = JsonObject::new();
        let properties = input
            .get("properties")
            .and_then(Value::as_object)
            .unwrap_or(&empty);
        let parent_required: BTreeSet<&str> = input
            .get("required")
            .and_then(Value::as_array)
            .into_iter()
            .flatten()
            .filter_map(Value::as_str)
            .collect();
        let unknown: Vec<&str> = (config.arguments.keys())
            .filter(|name| !properties.contains_key(*name))
            .map(String::as_str)
            .collect();
        if !unknown.is_empty() {
            let known: Vec<&str> = properties.keys().map(String::as_str).collect();
            return Err(format!(
                "Unknown arguments in transform_args: {}. Parent tool `{}` has: {}",
                unknown.join(", "),
                parent.name,
                known.join(", ")
            ));
        }
        let mut defs = input
            .get("$defs")
            .and_then(Value::as_object)
            .cloned()
            .unwrap_or_default();
        let mut shape = Self {
            definition: parent.clone(),
            suppress_structured: config.output_schema.as_ref().is_some_and(|schema| {
                parent.output_schema.as_deref() != Some(schema)
                    && !schema::is_object_schema(schema)
                    && schema.get(schema::WRAP_RESULT) != Some(&Value::Bool(true))
            }),
            to_parent: BTreeMap::new(),
            required: BTreeSet::new(),
            hidden: BTreeMap::new(),
        };
        let mut new_properties = JsonObject::new();
        let mut duplicates = BTreeSet::new();
        let keep = ArgTransform::new();
        for (old, schema) in properties {
            let arg = config.arguments.get(old).unwrap_or(&keep);
            let required = parent_required.contains(old.as_str());
            if arg.hide {
                let has_value = arg.default.is_some() || arg.default_factory.is_some();
                if !has_value && required {
                    return Err(format!(
                        "Hidden parameter '{old}' has no default value in parent tool and no \
                         default or default_factory provided in ArgTransform. Either provide a \
                         default or default_factory in ArgTransform or don't hide required \
                         parameters."
                    ));
                }
                shape.hidden.insert(old.clone(), arg.clone());
                continue;
            }
            let (name, schema, required) = reshaped(old, schema, arg, required, &mut defs)?;
            if new_properties
                .insert(name.clone(), Value::Object(schema))
                .is_some()
            {
                duplicates.insert(name.clone());
            }
            if required {
                shape.required.insert(name.clone());
            }
            shape.to_parent.insert(name, old.clone());
        }
        if !duplicates.is_empty() {
            let names: Vec<&str> = duplicates.iter().map(String::as_str).collect();
            return Err(format!(
                "Multiple arguments would be mapped to the same names: {}",
                names.join(", ")
            ));
        }
        let mut schema = JsonObject::new();
        schema.insert("type".to_owned(), Value::from("object"));
        let required: Vec<&str> = shape.required.iter().map(String::as_str).collect();
        schema.insert("required".to_owned(), Value::from(required));
        schema.insert("additionalProperties".to_owned(), Value::Bool(false));
        let used = used_defs(&new_properties, &defs);
        schema.insert("properties".to_owned(), Value::Object(new_properties));
        if !used.is_empty() {
            schema.insert("$defs".to_owned(), Value::Object(used));
        }
        redescribed(&mut shape.definition, config, Arc::new(schema));
        Ok(shape)
    }
}

/// `definition` with `config`'s name, title, description, annotations,
/// output schema, `_meta`, and tags, and with `input_schema`.
fn redescribed(
    definition: &mut protocol::Tool,
    config: &ToolTransformConfig,
    input_schema: Arc<JsonObject>,
) {
    definition.input_schema = input_schema;
    if let Some(name) = &config.name {
        definition.name = Cow::Owned(name.clone());
    }
    if let Some(title) = &config.title {
        definition.title = Some(title.clone());
    }
    if let Some(description) = &config.description {
        definition.description = Some(Cow::Owned(description.clone()));
    }
    if let Some(annotations) = &config.annotations {
        definition.annotations = Some(annotations.clone());
    }
    if let Some(output) = &config.output_schema {
        definition.output_schema = Some(Arc::new(output.clone()));
    }
    let parent_meta = definition.meta.take().map(|meta| meta.0);
    let meta = meta(parent_meta.as_ref(), config.meta.as_ref(), &config.tags);
    definition.meta = meta.map(MetaObject);
}

/// An argument's new name, schema, and whether it is required, as `arg`
/// changes them.  `$defs` in a new type move into `defs`.
fn reshaped(
    old: &str,
    schema: &Value,
    arg: &ArgTransform,
    mut required: bool,
    defs: &mut JsonObject,
) -> Result<(String, JsonObject, bool), String> {
    let mut schema = schema.as_object().cloned().unwrap_or_default();
    if let Some(description) = &arg.description {
        schema.insert("description".to_owned(), Value::from(description.clone()));
    }
    if arg.required {
        required = true;
        schema.remove("default");
    }
    if let Some(default) = &arg.default {
        schema.insert("default".to_owned(), default.clone());
        required = false;
    }
    if let Some(typed) = &arg.schema {
        let mut typed = typed.clone();
        if let Some(Value::Object(added)) = typed.remove("$defs") {
            for (name, def) in added {
                if defs.get(&name).is_some_and(|existing| *existing != def) {
                    return Err(format!(
                        "$defs collision for '{name}': an ArgTransform introduces a definition \
                         with the same name as an existing $defs entry but a different schema. \
                         Rename one of the colliding types to avoid the conflict."
                    ));
                }
                defs.insert(name, def);
            }
        }
        schema.retain(|key, _| describes(key));
        for (key, value) in typed {
            schema.entry(key).or_insert(value);
        }
    }
    if let Some(examples) = &arg.examples {
        schema.insert("examples".to_owned(), examples.clone());
    }
    let name = arg.name.clone().unwrap_or_else(|| old.to_owned());
    Ok((name, schema, required))
}

/// Whether a schema keyword describes an argument rather than its type,
/// so that a new type keeps it.
fn describes(key: &str) -> bool {
    matches!(
        key,
        "title"
            | "description"
            | "deprecated"
            | "readOnly"
            | "writeOnly"
            | "default"
            | "examples"
            | "example"
    ) || key.starts_with("x-")
}

/// The entries of `defs` that `properties` refer to, directly or through
/// other entries, so that a hidden argument's types leave the schema with
/// it.
fn used_defs(properties: &JsonObject, defs: &JsonObject) -> JsonObject {
    let mut used = JsonObject::new();
    let mut pending = Vec::new();
    references(&Value::Object(properties.clone()), &mut pending);
    while let Some(name) = pending.pop() {
        if used.contains_key(&name) {
            continue;
        }
        if let Some(def) = defs.get(&name) {
            references(def, &mut pending);
            used.insert(name, def.clone());
        }
    }
    used
}

/// Adds the name of each `#/$defs/` entry `value` refers to.
fn references(value: &Value, names: &mut Vec<String>) {
    match value {
        Value::Object(object) => {
            let reference = object.get("$ref").and_then(Value::as_str);
            if let Some(name) = reference.and_then(|r| r.strip_prefix("#/$defs/")) {
                names.push(name.to_owned());
            }
            object.values().for_each(|value| references(value, names));
        }
        Value::Array(items) => items.iter().for_each(|value| references(value, names)),
        _ => {}
    }
}

/// The `_meta` of a changed tool: `parent`'s, or `replacement` with
/// `parent`'s framework namespaces kept under the replacement's own
/// entries, and with `tags`, when there are any, in place of the tool's.
fn meta(
    parent: Option<&JsonObject>,
    replacement: Option<&JsonObject>,
    tags: &[String],
) -> Option<JsonObject> {
    let mut meta = match replacement {
        None => parent.cloned(),
        Some(replacement) => {
            let mut meta = replacement.clone();
            for namespace in FRAMEWORK_META {
                let kept = parent.and_then(|parent| parent.get(namespace));
                let Some(Value::Object(kept)) =
                    kept.filter(|kept| kept.as_object().is_some_and(|k| !k.is_empty()))
                else {
                    continue;
                };
                let mut merged = kept.clone();
                if let Some(Value::Object(given)) = replacement.get(namespace) {
                    merged.extend(given.clone());
                }
                meta.insert(namespace.to_owned(), Value::Object(merged));
            }
            Some(meta)
        }
    };
    if !tags.is_empty() {
        let tags: BTreeSet<&String> = tags.iter().collect();
        let meta = meta.get_or_insert_with(JsonObject::new);
        let mut fastmcp = meta
            .get("fastmcp")
            .and_then(Value::as_object)
            .cloned()
            .unwrap_or_default();
        fastmcp.insert(
            "tags".to_owned(),
            Value::from_iter(tags.into_iter().cloned()),
        );
        meta.insert("fastmcp".to_owned(), Value::Object(fastmcp));
    }
    meta
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde_json::{Value, json};

    use super::{meta, used_defs};
    use crate::protocol::JsonObject;

    fn object(value: Value) -> JsonObject {
        serde_json::from_value(value).unwrap_or_default()
    }

    #[rstest]
    #[case::kept_when_unset(json!({"a": 1}), None, &[], Some(json!({"a": 1})))]
    #[case::none(Value::Null, None, &[], None)]
    #[case::replaced_keeping_framework(
        json!({"a": 1, "fastmcp": {"x": 1}, "ui": {"y": 2}, "other": {"z": 3}}),
        Some(json!({"b": 2, "fastmcp": {"w": 0}})),
        &[],
        Some(json!({"b": 2, "fastmcp": {"x": 1, "w": 0}, "ui": {"y": 2}}))
    )]
    #[case::empty_framework_not_kept(
        json!({"fastmcp": {}}),
        Some(json!({"b": 2})),
        &[],
        Some(json!({"b": 2}))
    )]
    #[case::tags_added(Value::Null, None, &["b", "a", "b"], Some(json!({"fastmcp": {"tags": ["a", "b"]}})))]
    #[case::tags_replace_a_non_object(
        json!({"fastmcp": 3}),
        None,
        &["a"],
        Some(json!({"fastmcp": {"tags": ["a"]}}))
    )]
    fn meta_keeps_the_framework_namespaces(
        #[case] parent: Value,
        #[case] replacement: Option<Value>,
        #[case] tags: &[&str],
        #[case] expected: Option<Value>,
    ) {
        let parent = parent.as_object().cloned();
        let replacement = replacement.map(object);
        let tags: Vec<String> = tags.iter().map(|tag| (*tag).to_owned()).collect();

        let found = meta(parent.as_ref(), replacement.as_ref(), &tags);

        assert_eq!(found, expected.map(object));
    }

    #[test]
    fn used_defs_follow_references_through_other_defs() {
        let properties = object(
            json!({"a": {"$ref": "#/$defs/A"}, "b": {"items": [{"$ref": "#/$defs/A"}]}, "c": {"$ref": "#/$defs/Gone"}}),
        );
        let defs = object(json!({
            "A": {"properties": {"b": {"$ref": "#/$defs/B"}}},
            "B": {"type": "string"},
            "C": {"type": "integer"},
        }));

        let used = used_defs(&properties, &defs);

        assert_eq!(used.keys().collect::<Vec<_>>(), ["A", "B"]);
    }
}
