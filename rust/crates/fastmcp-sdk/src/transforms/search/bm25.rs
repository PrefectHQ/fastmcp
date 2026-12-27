//! [`Bm25Search`]: ranks tools by how well their text answers a query in
//! words, with the BM25 Okapi score Python `FastMCP` uses.

use std::collections::HashMap;

use serde_json::json;
use unicode_normalization::UnicodeNormalization;

use super::{SearchOptions, Searching, Strategy, text};
use crate::{
    Context,
    middleware::RequestError,
    protocol::{self, JsonObject},
    transforms::{Next, ServedTool, ToolKind, Transform, as_tools::definition},
};

/// How fast a term's weight saturates as it repeats in one tool's text.
const K1: f64 = 1.5;

/// How much a tool's text length lowers the weight of each term in it.
const B: f64 = 0.75;

/// Lists a `search_tools` tool and a `call_tool` tool in place of the
/// server's tools, as Python `FastMCP`'s `BM25SearchTransform` does.
///
/// `search_tools` takes a `query` in natural language and answers with the
/// definitions of the tools whose name, description, and argument names
/// and descriptions match its words best, at most
/// [`SearchOptions::max_results`] of them, best first.  Words are compared
/// after Unicode NFKC normalization and case folding, so `ﬁle` matches
/// `FILE`.  A tool that shares no word with the query is not found.
///
/// `call_tool` calls a tool a search could find, by name.  Both see only
/// the tools the caller may see.  A tool the search hides stays callable
/// by its own name.
///
/// ```
/// use fastmcp::{
///     FastMCP,
///     transforms::{Bm25Search, SearchOptions},
/// };
///
/// let server = FastMCP::new("big").add_transform(Bm25Search::new(SearchOptions::new()));
/// # drop(server);
/// ```
#[derive(Clone)]
pub struct Bm25Search {
    searching: Searching<Bm25>,
}

impl std::fmt::Debug for Bm25Search {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Bm25Search")
            .field("options", &self.searching.options)
            .finish_non_exhaustive()
    }
}

impl Bm25Search {
    /// The transform, with `options`.
    pub fn new(options: SearchOptions) -> Self {
        Self {
            searching: Searching::new(options, Bm25),
        }
    }
}

impl Default for Bm25Search {
    fn default() -> Self {
        Self::new(SearchOptions::default())
    }
}

impl Transform for Bm25Search {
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

/// The BM25 search.
struct Bm25;

impl Strategy for Bm25 {
    fn definition(&self, name: &str) -> protocol::Tool {
        definition(
            name,
            "Search Tools",
            "Search for tools using natural language.\n\nReturns matching tool definitions ranked by relevance,\nin the same format as list_tools.",
            json!({
                "type": "object",
                "additionalProperties": false,
                "properties": {
                    "query": {
                        "description": "Natural language query to search for tools",
                        "type": "string",
                    },
                },
                "required": ["query"],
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
        let query = super::argument(arguments, "query")?;
        let documents: Vec<String> = tools.iter().map(text::searchable).collect();
        let ranked = rank(&documents, query, max_results);
        let mut tools: Vec<Option<protocol::Tool>> = tools.into_iter().map(Some).collect();
        Ok(ranked
            .into_iter()
            .filter_map(|index| tools[index].take())
            .collect())
    }
}

/// The words of `text`: runs of two or more letters or digits, after NFKC
/// normalization and case folding, as Python's `[^\W_]{2,}` finds them.
fn tokens(text: &str) -> Vec<String> {
    let folded = fold(&text.nfkc().collect::<String>());
    let words = folded.split(|c: char| !c.is_alphanumeric());
    words
        .filter(|word| word.chars().count() >= 2)
        .map(str::to_owned)
        .collect()
}

/// `text` case-folded as Python's `str.casefold` folds it, for the
/// characters whose folding differs from their lowercase.
fn fold(text: &str) -> String {
    let mut folded = String::with_capacity(text.len());
    for c in text.chars() {
        match c {
            'ß' | 'ẞ' => folded.push_str("ss"),
            'ς' => folded.push('σ'),
            c => folded.extend(c.to_lowercase()),
        }
    }
    folded
}

/// The indexes of the `top_k` of `documents` that score best against
/// `query`, best first and, among equal scores, in their order, leaving out
/// those that score nothing.
#[expect(
    clippy::cast_precision_loss,
    reason = "BM25 uses floating-point scores and counts of tokens and tools fit in the 53-bit mantissa"
)]
fn rank(documents: &[String], query: &str, top_k: usize) -> Vec<usize> {
    let query = tokens(query);
    if query.is_empty() || documents.is_empty() {
        return Vec::new();
    }
    let counts: Vec<HashMap<String, usize>> = documents
        .iter()
        .map(|document| {
            let mut counts = HashMap::new();
            for token in tokens(document) {
                *counts.entry(token).or_insert(0) += 1;
            }
            counts
        })
        .collect();
    let lengths: Vec<f64> = counts
        .iter()
        .map(|counts| counts.values().sum::<usize>() as f64)
        .collect();
    let n = documents.len() as f64;
    let average = lengths.iter().sum::<f64>() / n;
    let mut scores = vec![0.0; documents.len()];
    for token in &query {
        let df = counts
            .iter()
            .filter(|counts| counts.contains_key(token))
            .count() as f64;
        if df == 0.0 {
            continue;
        }
        let idf = ((n - df + 0.5) / (df + 0.5) + 1.0).ln();
        for (index, counts) in counts.iter().enumerate() {
            let Some(&tf) = counts.get(token) else {
                continue;
            };
            let tf = tf as f64;
            let norm = 1.0 - B + B * lengths[index] / average;
            scores[index] += idf * tf * (K1 + 1.0) / (tf + K1 * norm);
        }
    }
    let mut ranked: Vec<usize> = (0..documents.len()).collect();
    ranked.sort_by(|a, b| scores[*b].total_cmp(&scores[*a]));
    ranked.truncate(top_k);
    ranked.retain(|index| scores[*index] > 0.0);
    ranked
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::{rank, tokens};

    #[rstest]
    #[case::nfkc("Open a ﬁle", &["open", "file"])]
    #[case::fold("STRASSE Straße ΣΊΣΥΦΟς", &["strasse", "strasse", "σίσυφοσ"])]
    #[case::underscores("read_file x 42", &["read", "file", "42"])]
    #[case::fullwidth("ＡＢＣ", &["abc"])]
    fn text_is_split_into_words_as_python_splits_it(#[case] text: &str, #[case] expected: &[&str]) {
        assert_eq!(tokens(text), expected);
    }

    fn documents() -> Vec<String> {
        [
            "open_file Open a file by path. path",
            "weather Get the weather for a city. city",
            "file_stats Count the files of a file tree.",
            "nothing",
        ]
        .map(str::to_owned)
        .to_vec()
    }

    #[rstest]
    #[case::best_first("file", 5, &[0, 2])]
    #[case::top_k("file", 1, &[0])]
    #[case::no_words("a ?", 5, &[])]
    #[case::no_match("banana", 5, &[])]
    #[case::repeated_words("weather weather file", 5, &[1, 0, 2])]
    /// The expected rankings are what Python `FastMCP` 4.2.8's `_BM25Index`
    /// answers for the same documents and queries.
    fn documents_are_ranked_by_their_scores(
        #[case] query: &str,
        #[case] top_k: usize,
        #[case] expected: &[usize],
    ) {
        assert_eq!(rank(&documents(), query, top_k), expected);
    }

    #[test]
    fn no_documents_rank_nothing() {
        assert_eq!(rank(&[], "file", 5), Vec::<usize>::new());
    }
}
