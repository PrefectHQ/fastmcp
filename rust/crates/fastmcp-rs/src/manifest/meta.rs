//! A component's `_meta` and tags as the manifest shows them.

use serde_json::{Map, Value, json};

use crate::{Context, protocol};

/// Marks the request that [`FastMCP::manifest`](crate::FastMCP::manifest)
/// makes to list components.
///
/// A mounted server or provider lists components that its parent shows
/// under its own names.  Python shows a mounted component's `_meta` with a
/// `fastmcp.tags` entry that the server's own components do not have, so
/// whatever lists a child's components calls [`mark_mounted`] when the
/// request's context has this value:
/// `ctx.get::<ManifestListing>().is_some()`.
#[derive(Clone, Copy, Debug)]
pub struct ManifestListing;

/// The `_meta` key that [`mark_mounted`] sets, which the manifest removes
/// before it shows a component.
pub(crate) const MOUNTED_KEY: &str = "fastmcp.manifest.mounted";

/// Marks `meta`, the `_meta` of a component that a mounted server or
/// provider lists, when `ctx` belongs to a manifest listing, and leaves it
/// as it is otherwise.  The manifest removes the mark when it shows the
/// component.
pub fn mark_mounted(ctx: &Context, meta: &mut Option<protocol::MetaObject>) {
    if ctx.get::<ManifestListing>().is_none() {
        return;
    }
    let meta = meta.get_or_insert_with(Default::default);
    meta.0.insert(MOUNTED_KEY.to_owned(), Value::Bool(true));
}

/// The tags in a component's `_meta`, in the order they were given, or
/// `None` when it has none.
pub(super) fn tags(meta: Option<&protocol::MetaObject>) -> Option<Vec<String>> {
    let tags = meta?.0.get("fastmcp")?.get("tags")?.as_array()?;
    let tags: Vec<String> = tags
        .iter()
        .filter_map(|tag| tag.as_str().map(str::to_owned))
        .collect();
    (!tags.is_empty()).then_some(tags)
}

/// A component's `_meta` as Python's inspect shows it: as its author wrote
/// it, without the tags that the server adds under `fastmcp`, and with no
/// empty `fastmcp` entry.  A component that came through a mount shows the
/// `_meta` it was listed with, whose `fastmcp.tags` is always there, as
/// Python's is.  `None` when nothing is left.
pub(super) fn public(meta: Option<&protocol::MetaObject>) -> Option<Map<String, Value>> {
    let mut out = meta?.0.clone();
    let mounted = out.remove(MOUNTED_KEY).is_some();
    let mut fastmcp = match out.remove("fastmcp") {
        Some(Value::Object(entries)) => entries,
        Some(other) => {
            out.insert("fastmcp".to_owned(), other);
            Map::new()
        }
        None => Map::new(),
    };
    if mounted {
        fastmcp.entry("tags").or_insert_with(|| json!([]));
    } else {
        fastmcp.remove("tags");
    }
    if !fastmcp.is_empty() {
        out.insert("fastmcp".to_owned(), Value::Object(fastmcp));
    }
    (!out.is_empty()).then_some(out)
}
