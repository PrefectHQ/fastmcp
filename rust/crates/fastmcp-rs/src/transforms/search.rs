//! [`RegexSearch`] and [`Bm25Search`]: a search tool and a call tool listed
//! in place of a server's tools, so a model finds the tools it needs
//! instead of reading the whole list.

mod bm25;
mod catalog;
mod proxy;
mod regex;
mod text;

use std::sync::Arc;

use self::catalog::Catalog;
pub use self::{bm25::Bm25Search, regex::RegexSearch};
use crate::{
    Context,
    middleware::RequestError,
    protocol,
    transforms::{Next, ServedTool, ToolKind},
};

/// What a search transform lists and how many tools a search finds, as
/// Python `FastMCP`'s search transforms take them.
///
/// ```
/// use fastmcp::transforms::SearchOptions;
///
/// let options = SearchOptions::new()
///     .max_results(10)
///     .always_visible(["help"])
///     .search_tool_name("find_tools");
/// # drop(options);
/// ```
#[derive(Clone, Debug)]
pub struct SearchOptions {
    max_results: usize,
    always_visible: Vec<String>,
    search_tool_name: String,
    call_tool_name: String,
}

impl Default for SearchOptions {
    fn default() -> Self {
        Self {
            max_results: 5,
            always_visible: Vec::new(),
            search_tool_name: "search_tools".to_owned(),
            call_tool_name: "call_tool".to_owned(),
        }
    }
}

impl SearchOptions {
    /// The defaults: at most 5 results, no tool listed beside the search
    /// tool and the call tool, which are named `search_tools` and
    /// `call_tool`.
    pub fn new() -> Self {
        Self::default()
    }

    /// The most tools one search answers with.
    #[must_use]
    pub fn max_results(mut self, max_results: usize) -> Self {
        self.max_results = max_results;
        self
    }

    /// Tools listed as they are, before the search tool and the call tool.
    /// A search does not find them.
    #[must_use]
    pub fn always_visible<S: Into<String>>(mut self, names: impl IntoIterator<Item = S>) -> Self {
        self.always_visible = names.into_iter().map(Into::into).collect();
        self
    }

    /// The name of the search tool.
    #[must_use]
    pub fn search_tool_name(mut self, name: impl Into<String>) -> Self {
        self.search_tool_name = name.into();
        self
    }

    /// The name of the call tool, which calls a tool a search found.
    #[must_use]
    pub fn call_tool_name(mut self, name: impl Into<String>) -> Self {
        self.call_tool_name = name.into();
        self
    }

    fn pinned(&self, name: &str) -> bool {
        self.always_visible.iter().any(|pinned| pinned == name)
    }
}

/// How a search transform finds tools: the definition of its search tool,
/// and the tools a call of it finds among `tools`.
trait Strategy: Send + Sync + 'static {
    fn definition(&self, name: &str) -> protocol::Tool;

    fn search(
        &self,
        tools: Vec<protocol::Tool>,
        arguments: &protocol::JsonObject,
        max_results: usize,
    ) -> Result<Vec<protocol::Tool>, RequestError>;
}

/// The string argument `name` of a search, which its schema requires.
fn argument<'a>(arguments: &'a protocol::JsonObject, name: &str) -> Result<&'a str, RequestError> {
    let value = arguments.get(name).and_then(serde_json::Value::as_str);
    value
        .ok_or_else(|| RequestError::new(format!("invalid arguments: \"{name}\" must be a string")))
}

/// The parts of a search transform that do not depend on how it searches.
struct Searching<S> {
    options: Arc<SearchOptions>,
    catalog: Catalog,
    strategy: Arc<S>,
}

impl<S> Clone for Searching<S> {
    fn clone(&self) -> Self {
        Self {
            options: Arc::clone(&self.options),
            catalog: self.catalog.clone(),
            strategy: Arc::clone(&self.strategy),
        }
    }
}

impl<S: Strategy> Searching<S> {
    fn new(options: SearchOptions, strategy: S) -> Self {
        Self {
            options: Arc::new(options),
            catalog: Catalog::new(),
            strategy: Arc::new(strategy),
        }
    }

    /// The tools always visible, then the search tool and the call tool;
    /// while this transform reads its own catalog, `tools` as they are.
    fn list_tools(&self, tools: Vec<ServedTool>) -> Vec<ServedTool> {
        if self.catalog.reading() {
            return tools;
        }
        let pinned = tools
            .into_iter()
            .filter(|tool| self.options.pinned(&tool.definition().name));
        pinned
            .chain([self.search_tool(), self.call_tool()])
            .collect()
    }

    /// The search tool or the call tool by their names; any other tool,
    /// including one a search would find, from the layers below.
    async fn get_tool(
        &self,
        name: &str,
        ctx: &Context,
        next: Next<'_, ToolKind>,
    ) -> Result<Option<ServedTool>, RequestError> {
        if name == self.options.search_tool_name {
            return Ok(Some(self.search_tool()));
        }
        if name == self.options.call_tool_name {
            return Ok(Some(self.call_tool()));
        }
        next.get(name, ctx).await
    }

    fn search_tool(&self) -> ServedTool {
        let definition = self.strategy.definition(&self.options.search_tool_name);
        let searching = self.clone();
        ServedTool::new(
            definition,
            move |params: protocol::CallToolRequestParams, ctx| {
                let searching = searching.clone();
                async move {
                    let arguments = params.arguments.unwrap_or_default();
                    let tools = searching.catalog.read(&ctx).await?;
                    let options = &searching.options;
                    let hidden = tools.into_iter().filter(|tool| !options.pinned(&tool.name));
                    let found = searching.strategy.search(
                        hidden.collect(),
                        &arguments,
                        options.max_results,
                    )?;
                    Ok(text::found(&found))
                }
            },
        )
    }

    fn call_tool(&self) -> ServedTool {
        proxy::tool(Arc::clone(&self.options), self.catalog.clone())
    }
}
