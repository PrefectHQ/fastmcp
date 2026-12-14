//! [`ToolTransform`]: renamed and reshaped tools and arguments, Python
//! `FastMCP`'s `ToolTransform`, `ToolTransformConfig`, and `ArgTransform`.

mod args;
mod forward;
mod shape;

use std::{
    collections::{BTreeMap, HashMap, HashSet},
    fmt,
    sync::{Arc, Mutex, PoisonError},
};

use futures::FutureExt;

pub use self::{args::ArgTransform, forward::Forward};
use self::{forward::ToolFn, shape::Shape};
use super::{Next, ServedTool, ToolKind, Transform};
use crate::{
    Context,
    middleware::RequestError,
    protocol::{CallToolResponse, JsonObject, ToolAnnotations},
};

/// How a [`ToolTransform`] changes one tool, Python `FastMCP`'s
/// `ToolTransformConfig` with the `transform_fn` of `Tool.from_tool`.  Each
/// setting left unset keeps what the tool has.
#[derive(Clone, Default)]
pub struct ToolTransformConfig {
    name: Option<String>,
    title: Option<String>,
    description: Option<String>,
    tags: Vec<String>,
    meta: Option<JsonObject>,
    annotations: Option<ToolAnnotations>,
    output_schema: Option<JsonObject>,
    arguments: BTreeMap<String, ArgTransform>,
    function: Option<ToolFn>,
}

impl fmt::Debug for ToolTransformConfig {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("ToolTransformConfig")
            .field("name", &self.name)
            .field("title", &self.title)
            .field("description", &self.description)
            .field("tags", &self.tags)
            .field("meta", &self.meta)
            .field("annotations", &self.annotations)
            .field("output_schema", &self.output_schema)
            .field("arguments", &self.arguments)
            .field("function", &self.function.is_some())
            .finish()
    }
}

impl ToolTransformConfig {
    /// A config that changes nothing yet.
    pub fn new() -> Self {
        Self::default()
    }

    /// The name the tool is listed and called by.  The old name no longer
    /// reaches it.
    #[must_use]
    pub fn name(mut self, name: impl Into<String>) -> Self {
        self.name = Some(name.into());
        self
    }

    /// The tool's title, in place of its own.
    #[must_use]
    pub fn title(mut self, title: impl Into<String>) -> Self {
        self.title = Some(title.into());
        self
    }

    /// The tool's description, in place of its own.
    #[must_use]
    pub fn description(mut self, description: impl Into<String>) -> Self {
        self.description = Some(description.into());
        self
    }

    /// The tool's tags, in place of its own, in `_meta.fastmcp.tags`, where
    /// [auth checks](crate::auth) such as `restrict_tag` read them.  No
    /// tags keeps the tool's.
    #[must_use]
    pub fn tags<S: Into<String>>(mut self, tags: impl IntoIterator<Item = S>) -> Self {
        self.tags = tags.into_iter().map(Into::into).collect();
        self
    }

    /// The tool's `_meta`, in place of its own, except that the tool's
    /// `fastmcp` and `ui` entries stay, under `meta`'s own, because the
    /// server and the MCP Apps extension read them.
    #[must_use]
    pub fn meta(mut self, meta: JsonObject) -> Self {
        self.meta = Some(meta);
        self
    }

    /// The tool's annotations, in place of its own.
    #[must_use]
    pub fn annotations(mut self, annotations: ToolAnnotations) -> Self {
        self.annotations = Some(annotations);
        self
    }

    /// The tool's output schema, in place of its own.
    #[must_use]
    pub fn output_schema(mut self, schema: JsonObject) -> Self {
        self.output_schema = Some(schema);
        self
    }

    /// Changes the tool's argument `name`, by its name in the tool.  An
    /// argument no call names passes through unchanged.
    #[must_use]
    pub fn argument(mut self, name: impl Into<String>, transform: ArgTransform) -> Self {
        self.arguments.insert(name.into(), transform);
        self
    }

    /// Answers calls in place of the tool.  `function` gets the call's
    /// context, the arguments the client sent by their new names, checked
    /// against the changed schema and with their defaults, and a
    /// [`Forward`] that calls the tool.
    #[must_use]
    pub fn function<F, Fut>(mut self, function: F) -> Self
    where
        F: Fn(Context, JsonObject, Forward) -> Fut + Send + Sync + 'static,
        Fut: Future<Output = Result<CallToolResponse, RequestError>> + Send + 'static,
    {
        self.function = Some(Arc::new(move |ctx, arguments, forward| {
            function(ctx, arguments, forward).boxed()
        }));
        self
    }
}

/// Why a [`ToolTransform`] cannot be built.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
pub enum ToolTransformError {
    /// Two configs give tools the same name.
    #[error(
        "ToolTransform has duplicate target name '{target}': both '{first}' and '{second}' map to it"
    )]
    DuplicateTarget {
        /// The name both tools would have.
        target: String,
        /// The tool named first, in name order.
        first: String,
        /// The other tool.
        second: String,
    },
    /// An [`ArgTransform`]'s settings contradict each other.
    #[error("tool '{tool}', argument '{argument}': {reason}")]
    Argument {
        /// The tool the config changes.
        tool: String,
        /// The argument, by its name in the tool.
        argument: String,
        /// What contradicts what.
        reason: &'static str,
    },
}

/// A [`Transform`] that changes the tools its configs name, by their names
/// in the layer below, and passes every other tool through, Python
/// `FastMCP`'s `ToolTransform`.  A renamed tool is listed and called by its
/// new name only.
///
/// A config is checked against its tool when the tool is listed or called,
/// since a provider may add the tool at any time.  One that cannot apply,
/// such as one that hides a required argument with no default or names an
/// argument the tool does not have, hides the tool and logs why, once.
/// The changed tool keeps the tool's [auth checks](crate::auth), which see
/// it as changed: a config that gives a tool a restricted tag hides it from
/// callers who lack the scope.
#[derive(Debug)]
pub struct ToolTransform {
    configs: BTreeMap<String, ToolTransformConfig>,
    /// Each name a config gives a tool, mapped to the tool's name below.
    below: HashMap<String, String>,
    /// The tools whose config could not apply, so each is logged once.
    reported: Mutex<HashSet<String>>,
}

impl ToolTransform {
    /// A transform that applies `configs`, each keyed by the name of the
    /// tool it changes.
    ///
    /// # Errors
    ///
    /// Returns an error when two configs give tools the same name, or an
    /// [`ArgTransform`]'s settings contradict each other.
    pub fn new<S: Into<String>>(
        configs: impl IntoIterator<Item = (S, ToolTransformConfig)>,
    ) -> Result<Self, ToolTransformError> {
        let configs: BTreeMap<String, ToolTransformConfig> = configs
            .into_iter()
            .map(|(name, config)| (name.into(), config))
            .collect();
        let mut below = HashMap::new();
        for (tool, config) in &configs {
            let target = config.name.clone().unwrap_or_else(|| tool.clone());
            if let Some(first) = below.insert(target.clone(), tool.clone()) {
                return Err(ToolTransformError::DuplicateTarget {
                    target,
                    first,
                    second: tool.clone(),
                });
            }
            for (argument, arg) in &config.arguments {
                if let Some(reason) = arg.contradiction() {
                    return Err(ToolTransformError::Argument {
                        tool: tool.clone(),
                        argument: argument.clone(),
                        reason,
                    });
                }
            }
        }
        Ok(Self {
            configs,
            below,
            reported: Mutex::default(),
        })
    }

    /// `tool` as `config` changes it, or `None`, logged once, when the
    /// config cannot apply to it.
    fn apply(&self, config: &ToolTransformConfig, tool: ServedTool) -> Option<ServedTool> {
        let name = tool.definition().name.to_string();
        let shape = match Shape::new(config, tool.definition()) {
            Ok(shape) => Arc::new(shape),
            Err(reason) => {
                let mut reported = self.reported.lock().unwrap_or_else(PoisonError::into_inner);
                if reported.insert(name.clone()) {
                    tracing::error!(tool = %name, %reason, "a tool transform cannot apply, so the tool is hidden");
                }
                return None;
            }
        };
        let function = config.function.clone();
        let changed = tool.with_definition(shape.definition.clone());
        Some(changed.wrap(move |params, ctx, parent| {
            forward::run(Arc::clone(&shape), function.clone(), parent, params, ctx)
        }))
    }
}

impl Transform for ToolTransform {
    fn project_version(&self, candidate: &mut super::VersionCandidate) {
        if let crate::auth::Listing::Tool(tool) = &mut candidate.0
            && let Some(config) = self.configs.get(tool.name.as_ref())
            && let Ok(shape) = Shape::new(config, tool)
        {
            *tool = shape.definition;
        }
    }

    fn list_tools(
        &self,
        tools: Vec<ServedTool>,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<ServedTool>, RequestError>> + Send {
        // Lookup gives a successful rename priority over an unchanged
        // tool of the same name. Resolve that collision before authorization
        // so a denied rename cannot expose the shadowed definition.
        let mut targets = HashSet::new();
        let mut changed = Vec::new();
        let mut unchanged = Vec::new();
        for tool in tools {
            if let Some(config) = self.configs.get(tool.definition().name.as_ref()) {
                if let Some(tool) = self.apply(config, tool) {
                    targets.insert(tool.definition().name.clone());
                    changed.push(tool);
                }
            } else {
                unchanged.push(tool);
            }
        }
        changed.extend(
            unchanged
                .into_iter()
                .filter(|tool| !targets.contains(&tool.definition().name)),
        );
        std::future::ready(Ok(changed))
    }

    async fn get_tool(
        &self,
        name: &str,
        ctx: &Context,
        next: Next<'_, ToolKind>,
    ) -> Result<Option<ServedTool>, RequestError> {
        let original = self.below.get(name).map_or(name, String::as_str);
        let found = next.get(original, ctx).await?;
        let Some(config) = self.configs.get(original) else {
            return Ok(found.filter(|tool| tool.definition().name == name));
        };
        match found.and_then(|tool| self.apply(config, tool)) {
            Some(changed) => Ok(Some(changed).filter(|tool| tool.definition().name == name)),
            // The changed tool is hidden, so its new name is free: a tool by
            // that name below answers to it, as the list shows it.
            None if original != name && !self.configs.contains_key(name) => {
                let fallback = next.get(name, ctx).await?;
                Ok(fallback.filter(|tool| tool.definition().name == name))
            }
            None => Ok(None),
        }
    }
}

#[cfg(test)]
mod tests;
