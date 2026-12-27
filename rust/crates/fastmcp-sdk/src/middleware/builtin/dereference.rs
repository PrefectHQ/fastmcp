//! [`DereferenceRefsMiddleware`].

use std::sync::Arc;

use serde_json::{Map, Value};

use crate::{
    Context,
    middleware::{Middleware, Next, RequestError},
    protocol::{JsonObject, Tool},
};

// Inlining a $ref copies its target, so an acyclic reference graph can
// expand to many times its own size.  A schema is inlined only when the
// result stays within these limits.
const MAX_NODES: usize = 100_000;
const MAX_DEPTH: usize = 128;

/// Keywords whose value is instance data, not a schema: a `$ref` key inside
/// is data, and the value is copied as it is.
const DATA_KEYWORDS: [&str; 4] = ["default", "const", "examples", "enum"];

/// Keywords whose value maps names to schemas, so the keys are names, not
/// keywords.
const SCHEMA_MAPS: [&str; 5] = [
    "properties",
    "patternProperties",
    "$defs",
    "definitions",
    "dependentSchemas",
];

/// Inlines the `$ref` pointers in the input and output schemas of the tools
/// in `tools/list`, so that each schema is self-contained, and removes the
/// schema's `$defs`.  Some clients, such as VS Code Copilot, do not handle
/// `$ref`, and `schemars` writes one for each nested type.  It is Python
/// `FastMCP`'s `DereferenceRefsMiddleware`, which Python adds by default; a
/// server here adds it only when you do.
///
/// A reference keeps the keywords written beside it, such as `description`
/// or `default`, and they win over the target's.  Only references that start
/// with `#` are followed; any other `$ref` is removed, so a schema from an
/// untrusted server cannot make anything fetch a URL.  A schema that refers
/// to itself, or that would grow past 100,000 nodes or 128 levels when
/// inlined, keeps its `$defs` and has only a `$ref` at its root resolved.
/// Python's handling of an `OpenAPI` `discriminator` is not ported, because
/// `schemars` does not write one.
#[derive(Clone, Copy, Debug, Default)]
pub struct DereferenceRefsMiddleware;

impl DereferenceRefsMiddleware {
    /// A middleware that inlines the references of every tool's schemas.
    pub fn new() -> Self {
        Self
    }
}

impl Middleware for DereferenceRefsMiddleware {
    async fn on_list_tools(
        &self,
        ctx: Context,
        next: Next<(), Vec<Tool>>,
    ) -> Result<Vec<Tool>, RequestError> {
        let mut tools = next.run((), ctx).await?;
        for tool in &mut tools {
            tool.input_schema = inlined(&tool.input_schema);
            if let Some(output) = &tool.output_schema {
                tool.output_schema = Some(inlined(output));
            }
        }
        Ok(tools)
    }
}

/// `schema` with its references inlined, or `schema` itself when it has
/// none.
pub(super) fn inlined(schema: &Arc<JsonObject>) -> Arc<JsonObject> {
    let root = Value::Object(JsonObject::clone(schema));
    if !has_ref(&root) && !schema.contains_key("$defs") {
        return Arc::clone(schema);
    }
    Arc::new(inline_all(&root).unwrap_or_else(|()| resolve_root(schema, &root)))
}

/// Whether a schema has a `$ref` anywhere.
fn has_ref(value: &Value) -> bool {
    match value {
        Value::Object(map) => map.contains_key("$ref") || map.values().any(has_ref),
        Value::Array(items) => items.iter().any(has_ref),
        _ => false,
    }
}

/// The state of one inlining.
struct Inliner<'a> {
    root: &'a Value,
    nodes: usize,
    stack: Vec<String>,
}

/// `root` with every local reference inlined and `$defs` removed, or an
/// error when it cannot be.
fn inline_all(root: &Value) -> Result<JsonObject, ()> {
    let body = strip_defs(root);
    let mut inliner = Inliner {
        root,
        nodes: 0,
        stack: Vec::new(),
    };
    match inliner.schema(&body, 0) {
        Ok(Value::Object(map)) => Ok(map),
        _ => Err(()),
    }
}

impl Inliner<'_> {
    fn count(&mut self, depth: usize) -> Result<(), ()> {
        self.nodes += 1;
        if self.nodes > MAX_NODES || depth > MAX_DEPTH {
            return Err(());
        }
        Ok(())
    }

    /// Counts the nodes of a value that is copied as it is, such as an
    /// `enum`, toward the limit.  A definition with a large `enum` that many
    /// properties refer to would otherwise inline into an output far past
    /// the limit.
    fn weigh(&mut self, value: &Value, depth: usize) -> Result<(), ()> {
        let mut pending = vec![value];
        while let Some(node) = pending.pop() {
            self.count(depth)?;
            match node {
                Value::Array(items) => pending.extend(items),
                Value::Object(map) => pending.extend(map.values()),
                _ => {}
            }
        }
        Ok(())
    }

    /// A schema with its references inlined.
    fn schema(&mut self, schema: &Value, depth: usize) -> Result<Value, ()> {
        self.count(depth)?;
        let Value::Object(map) = schema else {
            return self.other(schema, depth);
        };
        let Some(Value::String(reference)) = map.get("$ref") else {
            return self.keywords(map, depth, Map::new());
        };
        if !reference.starts_with('#') {
            // A remote reference is dropped, with the rest of the schema kept.
            let mut rest = map.clone();
            rest.remove("$ref");
            return self.keywords(&rest, depth, Map::new());
        }
        if self.stack.contains(reference) {
            return Err(());
        }
        let target = match reference.as_str() {
            "#" => Some(self.root),
            pointer => self.root.pointer(&pointer[1..]),
        }
        .ok_or(())?;
        self.stack.push(reference.clone());
        let resolved = self.schema(&strip_defs(target), depth + 1);
        self.stack.pop();
        let Value::Object(base) = resolved? else {
            return Err(());
        };
        let mut siblings = map.clone();
        siblings.remove("$ref");
        self.keywords(&siblings, depth, base)
    }

    /// `base` with `keywords` written over it, each inlined.
    fn keywords(
        &mut self,
        keywords: &Map<String, Value>,
        depth: usize,
        base: Map<String, Value>,
    ) -> Result<Value, ()> {
        let mut out = base;
        for (key, value) in keywords {
            let done = if DATA_KEYWORDS.contains(&key.as_str()) {
                self.weigh(value, depth)?;
                value.clone()
            } else if SCHEMA_MAPS.contains(&key.as_str()) {
                self.named(value, depth + 1)?
            } else {
                self.other(value, depth + 1)?
            };
            out.insert(key.clone(), done);
        }
        Ok(Value::Object(out))
    }

    /// A map of names to schemas.
    fn named(&mut self, value: &Value, depth: usize) -> Result<Value, ()> {
        let Value::Object(map) = value else {
            return self.other(value, depth);
        };
        let mut out = Map::new();
        for (name, schema) in map {
            out.insert(name.clone(), self.schema(schema, depth + 1)?);
        }
        Ok(Value::Object(out))
    }

    /// A value that holds schemas somewhere inside, such as a list of
    /// subschemas, or a scalar.
    fn other(&mut self, value: &Value, depth: usize) -> Result<Value, ()> {
        self.count(depth)?;
        match value {
            Value::Object(_) => self.schema(value, depth + 1),
            Value::Array(items) => items
                .iter()
                .map(|item| self.other(item, depth + 1))
                .collect::<Result<Vec<_>, ()>>()
                .map(Value::Array),
            scalar => Ok(scalar.clone()),
        }
    }
}

/// `value` without its definitions, which a target carries when it is the
/// root.
fn strip_defs(value: &Value) -> Value {
    let mut value = value.clone();
    if let Value::Object(map) = &mut value {
        map.remove("$defs");
        map.remove("definitions");
    }
    value
}

/// The fallback for a schema that cannot be inlined: remote references
/// removed, and a reference at the root replaced by its target, with
/// `$defs` kept for the references inside.
fn resolve_root(schema: &JsonObject, root: &Value) -> JsonObject {
    let mut map = schema.clone();
    strip_remote_in(&mut map);
    let target = match map.get("$ref") {
        Some(Value::String(reference)) if reference.starts_with('#') && reference != "#" => {
            root.pointer(&reference[1..])
        }
        _ => None,
    };
    let Some(Value::Object(target)) = target else {
        return map;
    };
    let mut merged = target.clone();
    merged.extend(map.into_iter().filter(|(key, _)| key != "$ref"));
    merged
}

/// Removes every `$ref` that does not start with `#`.
fn strip_remote(value: &mut Value) {
    match value {
        Value::Object(map) => strip_remote_in(map),
        Value::Array(items) => items.iter_mut().for_each(strip_remote),
        _ => {}
    }
}

fn strip_remote_in(map: &mut JsonObject) {
    if map
        .get("$ref")
        .is_some_and(|r| r.as_str().is_some_and(|r| !r.starts_with('#')))
    {
        map.remove("$ref");
    }
    for (key, inner) in map.iter_mut() {
        if !DATA_KEYWORDS.contains(&key.as_str()) {
            strip_remote(inner);
        }
    }
}
