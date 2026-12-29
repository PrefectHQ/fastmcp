//! Cursor pagination for the list methods.
//!
//! A list is sorted by its items' keys (a tool's or a prompt's name, a
//! resource's URI, a template's URI template), and a cursor is the last key
//! of the page before, as in the Go port.  Paging by key keeps a client's
//! place while the server changes: a component added, removed, or replaced
//! between two pages repeats nothing and skips nothing that sorts after the
//! cursor.  Python `FastMCP` lists in registration order and pages by
//! offset, where an added component shifts every later one.

use std::num::NonZeroUsize;

use base64::{Engine, engine::general_purpose::STANDARD};
use serde_json::Value;

use super::Options;
use crate::{ProtocolError, protocol};

/// One page of a list result, with the server's cache hints.
pub(crate) struct Page<T> {
    pub(crate) items: Vec<T>,
    pub(crate) next_cursor: Option<String>,
    pub(crate) ttl_ms: Option<u64>,
    pub(crate) cache_scope: Option<protocol::CacheScope>,
}

/// One page of `items`, sorted by `key`, for a list request with `cursor`,
/// with the cache hints of `options`.
pub(crate) fn page<T>(
    items: Vec<T>,
    key: impl Fn(&T) -> &str,
    cursor: Option<&str>,
    options: &Options,
) -> Result<Page<T>, ProtocolError> {
    let (items, next_cursor) = paginate(items, key, cursor, options.list_page_size)?;
    let (ttl_ms, cache_scope) = hints(options);
    Ok(Page {
        items,
        next_cursor,
        ttl_ms,
        cache_scope,
    })
}

/// The TTL and scope that [`FastMCP::cache`](crate::FastMCP::cache) set.
/// Without them rmcp fills in a TTL of zero and a private scope.
pub(crate) fn hints(options: &Options) -> (Option<u64>, Option<protocol::CacheScope>) {
    let cache = options.cache;
    let ttl_ms = cache.map(|(ttl, _)| u64::try_from(ttl.as_millis()).unwrap_or(u64::MAX));
    (ttl_ms, cache.map(|(_, scope)| scope))
}

/// Fills a paginated result type from a [`Page`].
macro_rules! paged {
    ($result:path, $page:expr) => {
        $page.map(|page| {
            let mut result = <$result>::with_all_items(page.items);
            result.next_cursor = page.next_cursor;
            result.ttl_ms = page.ttl_ms;
            result.cache_scope = page.cache_scope;
            result
        })
    };
}

/// A cacheable result with the server's cache hints.  It is a macro, not a
/// closure or a function, so that the success path counts as covered by the
/// line that calls it, as rule 2 of the coverage rules in CONTRIBUTING.md
/// describes.
macro_rules! hinted {
    ($result:expr, $hints:expr) => {
        match $result {
            Ok(mut result) => {
                (result.ttl_ms, result.cache_scope) = $hints;
                Ok(result)
            }
            Err(error) => Err(error),
        }
    };
}

pub(crate) use {hinted, paged};

/// `items` sorted by `key`, the page of them after the key that `cursor`
/// names, and the cursor for the page after it.  With no page size the
/// whole list is one page.
pub(crate) fn paginate<T>(
    mut items: Vec<T>,
    key: impl Fn(&T) -> &str,
    cursor: Option<&str>,
    page_size: Option<NonZeroUsize>,
) -> Result<(Vec<T>, Option<String>), ProtocolError> {
    items.sort_by(|a, b| key(a).cmp(key(b)));
    let after = cursor.map(decode).transpose()?;
    let start = after.map_or(0, |after| {
        items.partition_point(|item| key(item) <= &*after)
    });
    let mut page = items.split_off(start);
    let size = page_size.map_or(usize::MAX, NonZeroUsize::get);
    let more = page.len() > size;
    page.truncate(size);
    let next = page.last().filter(|_| more).map(|last| encode(key(last)));
    Ok((page, next))
}

/// The cursor after `key`: its JSON, so that an empty key still makes a
/// cursor that is not empty, in base64, so that clients treat it as opaque.
fn encode(key: &str) -> String {
    STANDARD.encode(Value::from(key).to_string())
}

fn decode(cursor: &str) -> Result<String, ProtocolError> {
    let key = STANDARD.decode(cursor).ok();
    let key = key.and_then(|json| serde_json::from_slice(&json).ok());
    key.ok_or_else(|| ProtocolError::invalid_params(format!("invalid cursor: {cursor}")))
}

#[cfg(test)]
mod tests;
