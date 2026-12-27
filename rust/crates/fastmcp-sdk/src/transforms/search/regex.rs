//! [`RegexSearch`]: finds tools whose text a regular expression matches.

use std::time::{Duration, Instant};

use regex::RegexBuilder;
use serde_json::json;

use super::{SearchOptions, Searching, Strategy, text};
use crate::{
    Context,
    middleware::RequestError,
    protocol::{self, JsonObject},
    transforms::{Next, ServedTool, ToolKind, Transform, as_tools::definition},
};

/// The longest pattern a search takes, in characters, as in Python.
const MAX_PATTERN: usize = 1000;

/// The most memory a compiled pattern may take.  A pattern that needs more
/// finds nothing, as an invalid one does.
const MAX_COMPILED: usize = 1 << 20;

/// How long one search runs before it answers with the tools found so far.
const TIME_BUDGET: Duration = Duration::from_secs(1);

/// How much tool text one search reads before it answers with the tools
/// found so far.
const TEXT_BUDGET: usize = 1 << 20;

/// Lists a `search_tools` tool and a `call_tool` tool in place of the
/// server's tools, as Python `FastMCP`'s `RegexSearchTransform` does.
///
/// `search_tools` takes a `pattern`, a regular expression of the `regex`
/// crate's syntax, which Python's transform uses too, matched without
/// regard to case against each tool's name, description, and argument
/// names and descriptions.  It answers with the definitions of the first
/// tools that match, at most [`SearchOptions::max_results`] of them.  A
/// pattern that does not compile, or is longer than 1000 characters, finds
/// nothing.  A search stops after a second, or after reading a mebibyte of
/// tool text, and answers with what it found so far.
///
/// `call_tool` calls a tool a search could find, by name.  Both see only
/// the tools the caller may see.  A tool the search hides stays callable
/// by its own name.
///
/// ```
/// use fastmcp::{
///     FastMCP,
///     transforms::{RegexSearch, SearchOptions},
/// };
///
/// let server = FastMCP::new("big").add_transform(RegexSearch::new(SearchOptions::new()));
/// # drop(server);
/// ```
#[derive(Clone)]
pub struct RegexSearch {
    searching: Searching<Regex>,
}

impl std::fmt::Debug for RegexSearch {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("RegexSearch")
            .field("options", &self.searching.options)
            .finish_non_exhaustive()
    }
}

impl RegexSearch {
    /// The transform, with `options`.
    pub fn new(options: SearchOptions) -> Self {
        Self {
            searching: Searching::new(options, Regex),
        }
    }
}

impl Default for RegexSearch {
    fn default() -> Self {
        Self::new(SearchOptions::default())
    }
}

impl Transform for RegexSearch {
    fn list_tools(
        &self,
        tools: Vec<ServedTool>,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<ServedTool>, RequestError>> + Send {
        std::future::ready(Ok(self.searching.list_tools(tools)))
    }

    async fn get_tool(
        &self,
        name: &str,
        ctx: &Context,
        next: Next<'_, ToolKind>,
    ) -> Result<Option<ServedTool>, RequestError> {
        self.searching.get_tool(name, ctx, next).await
    }
}

/// The regular expression search.
struct Regex;

impl Strategy for Regex {
    fn definition(&self, name: &str) -> protocol::Tool {
        definition(
            name,
            "Search Tools",
            "Search for tools matching a regex pattern.\n\nReturns matching tool definitions in the same format as list_tools.\nInvalid, unsupported, or overlong patterns return an empty list.",
            json!({
                "type": "object",
                "additionalProperties": false,
                "properties": {
                    "pattern": {
                        "description": "Case-insensitive regex pattern for tool names, descriptions, and parameters, up to 1000 characters; lookarounds and backreferences are not supported",
                        "type": "string",
                    },
                },
                "required": ["pattern"],
            }),
            Some(text::output_schema()),
        )
    }

    fn search(
        &self,
        tools: Vec<protocol::Tool>,
        arguments: &JsonObject,
        max_results: usize,
    ) -> Result<Vec<protocol::Tool>, RequestError> {
        let pattern = super::argument(arguments, "pattern")?;
        Ok(matching(tools, pattern, max_results, Instant::now))
    }
}

/// The first `max_results` of `tools` whose text `pattern` matches, without
/// regard to case, read until the time `now` tells passes the time budget
/// or the text read passes the text budget.
fn matching(
    tools: Vec<protocol::Tool>,
    pattern: &str,
    max_results: usize,
    mut now: impl FnMut() -> Instant,
) -> Vec<protocol::Tool> {
    let deadline = now() + TIME_BUDGET;
    if pattern.chars().count() > MAX_PATTERN {
        return Vec::new();
    }
    let compiled = RegexBuilder::new(pattern)
        .case_insensitive(true)
        .size_limit(MAX_COMPILED)
        .build();
    let Ok(regex) = compiled else {
        return Vec::new();
    };
    let mut found = Vec::new();
    let mut read = 0;
    for tool in tools {
        if found.len() >= max_results || now() > deadline || read > TEXT_BUDGET {
            break;
        }
        let text = text::searchable(&tool);
        read += text.len();
        if regex.is_match(&text) {
            found.push(tool);
        }
    }
    found
}

#[cfg(test)]
mod tests {
    use std::{
        sync::Arc,
        time::{Duration, Instant},
    };

    use rstest::rstest;

    use super::{MAX_PATTERN, matching};
    use crate::protocol;

    fn tool(name: &str, description: &str) -> protocol::Tool {
        let schema = protocol::JsonObject::from_iter([("type".to_owned(), "object".into())]);
        protocol::Tool::new(name.to_owned(), description.to_owned(), Arc::new(schema))
    }

    fn names(tools: &[protocol::Tool]) -> Vec<String> {
        tools.iter().map(|tool| tool.name.to_string()).collect()
    }

    fn tools() -> Vec<protocol::Tool> {
        vec![
            tool("open_file", "Open a file."),
            tool("close_file", "Close a file."),
            tool("weather", "Get the WEATHER."),
            tool("menu", "The café's menu."),
        ]
    }

    #[rstest]
    #[case::any_case("FILE", 5, &["open_file", "close_file"])]
    #[case::max_results("file", 1, &["open_file"])]
    #[case::none_at_zero("file", 0, &[])]
    #[case::invalid("(", 5, &[])]
    #[case::unicode_case("CAFÉ", 5, &["menu"])]
    #[case::overlong(&"a".repeat(MAX_PATTERN + 1), 5, &[])]
    #[case::longest(&format!("{}|weather", "a".repeat(MAX_PATTERN - 8)), 5, &["weather"])]
    #[case::too_big_to_compile(r"\w{1000}\w{1000}", 5, &[])]
    fn a_pattern_finds_the_tools_it_matches(
        #[case] pattern: &str,
        #[case] max_results: usize,
        #[case] expected: &[&str],
    ) {
        let found = matching(tools(), pattern, max_results, Instant::now);
        assert_eq!(names(&found), expected);
    }

    #[test]
    fn a_search_answers_with_what_it_found_when_its_time_runs_out() {
        let start = Instant::now();
        let mut ticks = 0;
        let clock = move || {
            ticks += 1;
            start + Duration::from_millis(400) * (ticks - 1)
        };

        let found = matching(tools(), "file|weather", 5, clock);

        assert_eq!(names(&found), ["open_file", "close_file"]);
    }

    #[test]
    fn a_search_answers_with_what_it_found_when_it_has_read_enough() {
        let long = "x".repeat(super::TEXT_BUDGET);
        let tools = vec![tool("a", &long), tool("b", "b"), tool("c", "c")];

        let found = matching(tools, ".", 5, Instant::now);

        assert_eq!(names(&found), ["a"]);
    }
}
