//! Route selection and component naming.
use super::{Components, OpenApi, Operation};
use fastmcp::protocol::{MetaObject, Resource, ResourceTemplate, Tool};
use oas3::spec::{Operation as SpecOperation, ParameterIn};
use regex::Regex;
use serde_json::{Value, json};
use std::collections::BTreeSet;

/// An operation supplied to [`OpenApi::map_route`] and [`OpenApi::customize`].
#[derive(Debug, Clone, Copy)]
pub struct Route<'a> {
    /// Uppercase HTTP method.
    pub method: &'a str,
    /// Path template in the document.
    pub path: &'a str,
    /// Operation metadata. The keys in `extensions` omit the `x-` prefix.
    pub operation: &'a oas3::spec::Operation,
}

/// The generated MCP definition available for customization.
#[derive(Debug)]
pub enum Component<'a> {
    /// A callable tool.
    Tool(&'a mut Tool),
    /// A fixed resource.
    Resource(&'a mut Resource),
    /// A template with path parameters.
    Template(&'a mut ResourceTemplate),
}

/// Kind of MCP component to expose.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, PartialOrd, Ord)]
pub enum Kind {
    /// Callable tool, the default.
    #[default]
    Tool,
    /// Fixed resource.
    Resource,
    /// Resource template with a variable per path parameter.
    Template,
    /// Skip the operation.
    Exclude,
}

/// A rule matching an HTTP method, path template and `OpenAPI` tags.
#[derive(Debug, Default)]
#[must_use]
pub struct RouteMap {
    kind: Kind,
    methods: Vec<String>,
    pattern: Option<Regex>,
    required: Vec<String>,
    tags: Vec<String>,
}
impl RouteMap {
    /// Match every operation until narrowed by a method, path or tag.
    pub fn new(kind: Kind) -> Self {
        Self {
            kind,
            ..Self::default()
        }
    }
    /// Include this HTTP method among those the rule matches.
    pub fn method(mut self, method: &str) -> Self {
        self.methods.push(method.to_ascii_uppercase());
        self
    }
    /// Match the path template anywhere the regular expression matches.
    pub fn pattern(mut self, pattern: Regex) -> Self {
        self.pattern = Some(pattern);
        self
    }
    /// Require this tag on the operation.
    pub fn require_tag(mut self, tag: impl Into<String>) -> Self {
        self.required.push(tag.into());
        self
    }
    /// Add a tag to components selected by this rule.
    pub fn tag(mut self, tag: impl Into<String>) -> Self {
        self.tags.push(tag.into());
        self
    }

    fn matches(&self, op: &Operation, route: &SpecOperation) -> bool {
        (self.methods.is_empty() || self.methods.iter().any(|m| m == op.method.as_str()))
            && self.pattern.as_ref().is_none_or(|re| re.is_match(&op.path))
            && self.required.iter().all(|t| route.tags.contains(t))
    }
}

fn slug(text: &str) -> String {
    let mut name = String::new();
    for c in text.chars() {
        if c.is_ascii_alphanumeric() {
            name.push(c);
        } else if (c.is_whitespace() || "-._".contains(c)) && !name.ends_with('_') {
            name.push('_');
        }
    }
    name.trim_matches('_').chars().take(56).collect()
}

fn name(config: &OpenApi, op: &Operation, route: &SpecOperation) -> String {
    let id = route.operation_id.as_deref().unwrap_or_default();
    let text = if id.is_empty() {
        route.summary.as_deref().unwrap_or_default()
    } else {
        config
            .names
            .get(id)
            .map_or_else(|| id.split("__").next().unwrap_or_default(), String::as_str)
    };
    let name = slug(text);
    if name.is_empty() {
        slug(&format!("{}_{}", op.method, op.path))
    } else {
        name
    }
}

#[derive(Default)]
pub(super) struct Names(BTreeSet<(Kind, String)>);

impl Names {
    fn unique(&mut self, kind: Kind, name: &str) -> String {
        let mut candidate = name.to_owned();
        let mut i = 2;
        while !self.0.insert((kind, candidate.clone())) {
            candidate = format!("{name}_{i}");
            i += 1;
        }
        candidate
    }
}

pub(super) struct Schemas {
    pub(super) input: Value,
    pub(super) output: Option<Value>,
    pub(super) mime: String,
}

impl Components {
    pub(super) fn register(
        &mut self,
        config: &OpenApi,
        names: &mut Names,
        route: &SpecOperation,
        op: Operation,
        schemas: Schemas,
    ) {
        let default = RouteMap::default();
        let rule = config
            .routes
            .iter()
            .find(|m| m.matches(&op, route))
            .unwrap_or(&default);
        let source = Route {
            method: op.method.as_str(),
            path: &op.path,
            operation: route,
        };
        let kind = config
            .map_route
            .as_ref()
            .map_or(rule.kind, |select| select(source, rule.kind));
        let customize = |component: Component<'_>| {
            if let Some(edit) = &config.customize {
                edit(source, component);
            }
        };
        let name = names.unique(kind, &name(config, &op, route));
        let tags: BTreeSet<_> = route
            .tags
            .iter()
            .chain(&config.tags)
            .chain(&rule.tags)
            .collect();
        let mut meta = MetaObject::new();
        meta.insert("fastmcp".into(), json!({"tags":tags}));
        let description = route
            .description
            .as_ref()
            .or(route.summary.as_ref())
            .cloned();
        let uri = format!("resource://{name}");
        match kind {
            Kind::Tool => {
                let description =
                    description.unwrap_or_else(|| format!("Executes {} {}", op.method, op.path));
                let mut tool = Tool::new(
                    name,
                    description,
                    schemas.input.as_object().cloned().unwrap_or_default(),
                )
                .with_meta(meta);
                tool.output_schema = schemas
                    .output
                    .and_then(|s| s.as_object().cloned())
                    .map(Into::into);
                customize(Component::Tool(&mut tool));
                self.tools.push((tool, op));
            }
            Kind::Resource => {
                let mut resource = Resource::new(uri, name)
                    .with_description(
                        description.unwrap_or_else(|| format!("Represents {}", op.path)),
                    )
                    .with_mime_type(schemas.mime)
                    .with_meta(meta);
                customize(Component::Resource(&mut resource));
                self.resources.push((resource, op));
            }
            Kind::Template => {
                let mut template = uri;
                for param in op.variables() {
                    template.push_str("/{");
                    template.push_str(param);
                    template.push('}');
                }
                let mut resource = ResourceTemplate::new(template, name)
                    .with_description(
                        description.unwrap_or_else(|| format!("Template for {}", op.path)),
                    )
                    .with_mime_type(schemas.mime)
                    .with_meta(meta);
                customize(Component::Template(&mut resource));
                self.templates.push((resource, op));
            }
            Kind::Exclude => {}
        }
    }
}

impl Operation {
    pub(super) fn variables(&self) -> BTreeSet<&str> {
        self.parameters
            .iter()
            .filter(|(_, p)| p.location == ParameterIn::Path)
            .map(|(_, p)| p.name.as_str())
            .collect()
    }
}

impl Operation {
    pub(super) fn matches(
        &self,
        template: &str,
        uri: &str,
    ) -> Option<serde_json::Map<String, Value>> {
        let mut args = serde_json::Map::new();
        let mut parts = uri.split(['?', '#']).next()?.split('/');
        for part in template.split('/') {
            let value = parts.next()?;
            if let Some(name) = part.strip_prefix('{').and_then(|s| s.strip_suffix('}')) {
                if value.is_empty() {
                    return None;
                }
                let (arg, _) = self
                    .parameters
                    .iter()
                    .find(|(_, p)| p.location == ParameterIn::Path && p.name == name)?;
                args.insert(
                    arg.clone(),
                    Value::String(
                        percent_encoding::percent_decode_str(value)
                            .decode_utf8_lossy()
                            .into_owned(),
                    ),
                );
            } else if part != value {
                return None;
            }
        }
        parts.next().is_none().then_some(args)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn fallback_and_suffixes_are_scoped_to_component_kind() {
        let document = json!({
            "openapi":"3.0.3","info":{"title":"Example","version":"1"},
            "paths":{
                "/pets":{"get":{},"post":{"summary":"GET pets"},"put":{"operationId":"GET_pets_2"}},
                "/pet":{"get":{"operationId":"____","summary":"Fetch a pet"}}
            }
        });
        let provider = OpenApi::new("https://api.test").provider(document).unwrap();
        let mut names: Vec<_> = provider
            .components
            .tools
            .iter()
            .map(|(t, _)| t.name.as_ref())
            .collect();
        names.sort_unstable();
        assert_eq!(names, ["GET_pet", "GET_pets", "GET_pets_2", "GET_pets_3"]);
    }
}
