//! The component entries of a [`Manifest`](super::Manifest).

use serde::{Deserialize, Serialize};
use serde_json::{Map, Value, json};

use super::meta;
use crate::{protocol, resources::template_parameter_names};

/// A tool, as the manifest describes it.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[non_exhaustive]
pub struct ToolInfo {
    /// `tool:<name>@<version>`, which identifies the tool.
    pub key: String,
    /// The tool's name.
    pub name: String,
    /// What the tool does.
    pub description: Option<String>,
    /// The schema of the arguments, which always has `properties`.
    pub input_schema: Value,
    /// The schema of the structured result.
    pub output_schema: Option<Value>,
    /// The tool's hints.  A hint set to `false` shows `false`.
    pub annotations: Option<ToolAnnotationsInfo>,
    /// The tool's tags.
    pub tags: Option<Vec<String>>,
    /// A human-readable title.
    pub title: Option<String>,
    /// The tool's icons.
    pub icons: Option<Vec<protocol::Icon>>,
    /// The tool's `_meta`, without its tags.
    pub meta: Option<Map<String, Value>>,
}

/// The hints of a tool, as Python's `model_dump` names them.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[non_exhaustive]
pub struct ToolAnnotationsInfo {
    /// A human-readable title for the tool.
    pub title: Option<String>,
    /// Whether the tool leaves its environment as it is.
    pub read_only_hint: Option<bool>,
    /// Whether the tool may make destructive changes.
    pub destructive_hint: Option<bool>,
    /// Whether a repeated call has no further effect.
    pub idempotent_hint: Option<bool>,
    /// Whether the tool reaches systems outside the server.
    pub open_world_hint: Option<bool>,
}

/// A prompt, as the manifest describes it.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[non_exhaustive]
pub struct PromptInfo {
    /// `prompt:<name>@<version>`, which identifies the prompt.
    pub key: String,
    /// The prompt's name.
    pub name: String,
    /// What the prompt is for.
    pub description: Option<String>,
    /// The prompt's arguments.
    pub arguments: Option<Vec<PromptArgumentInfo>>,
    /// The prompt's tags.
    pub tags: Option<Vec<String>>,
    /// A human-readable title.
    pub title: Option<String>,
    /// The prompt's icons.
    pub icons: Option<Vec<protocol::Icon>>,
    /// The prompt's `_meta`, without its tags.
    pub meta: Option<Map<String, Value>>,
}

/// An argument of a prompt.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[non_exhaustive]
pub struct PromptArgumentInfo {
    /// The argument's name.
    pub name: String,
    /// A human-readable title.
    pub title: Option<String>,
    /// What the argument is.
    pub description: Option<String>,
    /// Whether the prompt needs the argument.
    pub required: Option<bool>,
}

/// A resource, as the manifest describes it.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[non_exhaustive]
pub struct ResourceInfo {
    /// `resource:<uri>@<version>`, which identifies the resource.
    pub key: String,
    /// The resource's URI.
    pub uri: String,
    /// The resource's name.
    pub name: Option<String>,
    /// What the resource holds.
    pub description: Option<String>,
    /// The MIME type of its contents.
    pub mime_type: Option<String>,
    /// How a client should use the resource.
    pub annotations: Option<ResourceAnnotationsInfo>,
    /// The resource's tags.
    pub tags: Option<Vec<String>>,
    /// A human-readable title.
    pub title: Option<String>,
    /// The resource's icons.
    pub icons: Option<Vec<protocol::Icon>>,
    /// The resource's `_meta`, without its tags.
    pub meta: Option<Map<String, Value>>,
}

/// A resource template, as the manifest describes it.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[non_exhaustive]
pub struct TemplateInfo {
    /// `template:<uri template>@<version>`, which identifies the template.
    pub key: String,
    /// The template of the URIs it serves.
    pub uri_template: String,
    /// The template's name.
    pub name: Option<String>,
    /// What the resources hold.
    pub description: Option<String>,
    /// The MIME type of their contents.
    pub mime_type: Option<String>,
    /// A schema with one required string property for each variable.
    pub parameters: Option<Value>,
    /// How a client should use the resources.
    pub annotations: Option<ResourceAnnotationsInfo>,
    /// The template's tags.
    pub tags: Option<Vec<String>>,
    /// A human-readable title.
    pub title: Option<String>,
    /// The template's icons.
    pub icons: Option<Vec<protocol::Icon>>,
    /// The template's `_meta`, without its tags.
    pub meta: Option<Map<String, Value>>,
}

/// The annotations of a resource or template, as Python's `model_dump`
/// names them.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[non_exhaustive]
pub struct ResourceAnnotationsInfo {
    /// Who the resource is for.
    pub audience: Option<Vec<protocol::Role>>,
    /// How important the resource is, from 0 to 1.  A priority of zero is
    /// shown as zero.
    pub priority: Option<f64>,
    /// When the resource last changed, as an RFC 3339 timestamp.
    pub last_modified: Option<String>,
}

impl ToolInfo {
    pub(super) fn of(tool: &protocol::Tool) -> Self {
        Self {
            key: format!("tool:{}@", tool.name),
            name: tool.name.to_string(),
            description: tool.description.as_deref().map(str::to_owned),
            input_schema: Value::Object(input_schema(&tool.input_schema)),
            output_schema: tool
                .output_schema
                .as_ref()
                .map(|schema| Value::Object(schema.as_ref().clone())),
            annotations: tool.annotations.as_ref().map(|hints| ToolAnnotationsInfo {
                title: hints.title.clone(),
                read_only_hint: hints.read_only_hint,
                destructive_hint: hints.destructive_hint,
                idempotent_hint: hints.idempotent_hint,
                open_world_hint: hints.open_world_hint,
            }),
            tags: meta::tags(tool.meta.as_ref()),
            title: tool.title.clone(),
            icons: non_empty(tool.icons.clone()),
            meta: meta::public(tool.meta.as_ref()),
        }
    }
}

/// An object schema with `properties`, as Python's input schemas always
/// have, though a tool with no arguments may leave it out.
fn input_schema(schema: &Map<String, Value>) -> Map<String, Value> {
    let mut schema = schema.clone();
    if schema.get("type") == Some(&json!("object")) {
        schema
            .entry("properties")
            .or_insert_with(|| Value::Object(Map::new()));
    }
    schema
}

impl PromptInfo {
    pub(super) fn of(prompt: &protocol::Prompt) -> Self {
        let arguments = prompt
            .arguments
            .iter()
            .flatten()
            .map(|argument| PromptArgumentInfo {
                name: argument.name.clone(),
                title: argument.title.clone(),
                description: argument.description.clone(),
                required: argument.required,
            });
        Self {
            key: format!("prompt:{}@", prompt.name),
            name: prompt.name.clone(),
            description: prompt.description.clone(),
            arguments: non_empty(Some(arguments.collect())),
            tags: meta::tags(prompt.meta.as_ref()),
            title: prompt.title.clone(),
            icons: non_empty(prompt.icons.clone()),
            meta: meta::public(prompt.meta.as_ref()),
        }
    }
}

impl ResourceInfo {
    pub(super) fn of(resource: &protocol::Resource) -> Self {
        Self {
            key: format!("resource:{}@", resource.uri),
            uri: resource.uri.clone(),
            name: Some(resource.name.clone()),
            description: resource.description.clone(),
            mime_type: resource.mime_type.clone(),
            annotations: resource.annotations.as_ref().map(annotations),
            tags: meta::tags(resource.meta.as_ref()),
            title: resource.title.clone(),
            icons: non_empty(resource.icons.clone()),
            meta: meta::public(resource.meta.as_ref()),
        }
    }
}

impl TemplateInfo {
    pub(super) fn of(template: &protocol::ResourceTemplate) -> Self {
        Self {
            key: format!("template:{}@", template.uri_template),
            uri_template: template.uri_template.clone(),
            name: Some(template.name.clone()),
            description: template.description.clone(),
            mime_type: template.mime_type.clone(),
            parameters: Some(parameters(&template.uri_template)),
            annotations: template.annotations.as_ref().map(annotations),
            tags: meta::tags(template.meta.as_ref()),
            title: template.title.clone(),
            icons: non_empty(template.icons.clone()),
            meta: meta::public(template.meta.as_ref()),
        }
    }
}

fn annotations(annotations: &protocol::Annotations) -> ResourceAnnotationsInfo {
    ResourceAnnotationsInfo {
        audience: annotations.audience.clone(),
        priority: annotations.priority.map(f64_of),
        last_modified: annotations.last_modified.clone(),
    }
}

/// The `f64` that has the same shortest decimal form as `priority`, so that
/// a priority written as `0.1` shows as `0.1` and not as the `f32`'s
/// nearest `f64`.
fn f64_of(priority: f32) -> f64 {
    priority.to_string().parse().unwrap_or_default()
}

/// The schema of a template's parameters: an object with one required
/// string property for each variable in `uri_template`.
fn parameters(uri_template: &str) -> Value {
    let names = template_parameter_names(uri_template);
    let properties: Map<String, Value> = (names.iter())
        .map(|name| (name.clone(), json!({ "type": "string" })))
        .collect();
    json!({
        "additionalProperties": false,
        "properties": properties,
        "required": names,
        "type": "object",
    })
}

/// `items` as the manifest lists them: `None` when there are none.
fn non_empty<T>(items: Option<Vec<T>>) -> Option<Vec<T>> {
    items.filter(|items| !items.is_empty())
}
