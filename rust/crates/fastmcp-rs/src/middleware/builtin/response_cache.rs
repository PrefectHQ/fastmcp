//! Responses that can be replayed without running the handler.

mod hooks;
mod storage;

use crate::{
    Context,
    store::{AnyStore, MemoryStore, Store},
};
use serde::Serialize;
use std::{
    collections::HashSet,
    fmt,
    sync::{
        Arc,
        atomic::{AtomicBool, AtomicU64, Ordering},
    },
    time::Duration,
};

/// A method whose responses can be cached.
#[derive(Clone, Copy, Debug, Serialize)]
#[non_exhaustive]
pub enum CacheMethod {
    /// All tools, before pagination.
    ListTools,
    /// All fixed resources, before pagination.
    ListResources,
    /// All prompts, before pagination.
    ListPrompts,
    /// A successful completed tool call.
    CallTool,
    /// The contents of a resource.
    ReadResource,
    /// A rendered prompt.
    GetPrompt,
}

/// Totals since the cache was created. Bypassed requests do not count.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct CacheStatistics {
    /// Responses served from the cache.
    pub hits: u64,
    /// Lookups that needed the handler.
    pub misses: u64,
    /// Successful writes.
    pub puts: u64,
}

#[derive(Default)]
struct Counters {
    hits: AtomicU64,
    misses: AtomicU64,
    puts: AtomicU64,
}

tokio::task_local! {
    static DYNAMIC: Dynamic;
}

/// A response that consulted live state must be computed again next time.
/// This also covers work a handler delegates to in-process calls.
pub(crate) fn prevent_caching() {
    let _ = DYNAMIC.try_with(Dynamic::mark);
}

/// Replays successful responses for the same server, caller, metadata,
/// parameters and optional partition. Register this middleware last so
/// hits never skip another layer. Only cache repeatable operations. Use
/// [`Self::included_tools`] to opt in specific read-only tools.
///
/// A change notification or registry update invalidates previous entries.
/// Servers with skills, providers, transforms, extensions or tool injection pass
/// through, as do requests with caller rules. Responses that use sessions,
/// use `Context::insert`, run authorization checks or delegate to nested calls
/// are never stored.
#[derive(Clone)]
pub struct ResponseCachingMiddleware {
    entries: crate::store::Collection<storage::Record>,
    index: Arc<storage::Index>,
    ttl: [Duration; 6],
    counters: Arc<[Counters; 6]>,
    included: Option<HashSet<String>>,
    excluded: HashSet<String>,
    live: Arc<dyn Fn(&str) -> bool + Send + Sync>,
    partition: Arc<dyn Fn(&Context) -> String + Send + Sync>,
    max_size: usize,
    max_entries: usize,
}

impl fmt::Debug for ResponseCachingMiddleware {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("ResponseCachingMiddleware")
            .field("ttl", &self.ttl)
            .field("max_size", &self.max_size)
            .field("max_entries", &self.max_entries)
            .finish_non_exhaustive()
    }
}

impl Default for ResponseCachingMiddleware {
    fn default() -> Self {
        let list = Duration::from_secs(300);
        let content = Duration::from_hours(1);
        Self {
            entries: crate::store::Collection::new(
                AnyStore::new(MemoryStore::new()),
                "fastmcp_responses",
            ),
            index: Arc::default(),
            ttl: [list, list, list, content, content, content],
            counters: Arc::default(),
            included: None,
            excluded: HashSet::new(),
            live: Arc::new(|uri| uri.starts_with("skill://")),
            partition: Arc::new(|_| String::new()),
            max_size: 1 << 20,
            max_entries: 10_000,
        }
    }
}

impl ResponseCachingMiddleware {
    /// Cache lists for five minutes and other results for an hour in memory.
    pub fn new() -> Self {
        Self::default()
    }

    /// Use this store for cached results.
    #[must_use]
    pub fn store(mut self, store: impl Store) -> Self {
        self.entries = crate::store::Collection::new(AnyStore::new(store), "fastmcp_responses");
        self.index = Arc::default();
        self
    }

    /// Cache this method for this long. Zero disables it.
    #[must_use]
    pub fn ttl(mut self, method: CacheMethod, duration: Duration) -> Self {
        self.ttl[method as usize] = duration;
        self
    }

    /// Limit caching to calls of these tools.
    #[must_use]
    pub fn included_tools<S: Into<String>>(mut self, tools: impl IntoIterator<Item = S>) -> Self {
        self.included = Some(tools.into_iter().map(Into::into).collect());
        self
    }

    /// Never cache calls of these tools, even if included.
    #[must_use]
    pub fn excluded_tools<S: Into<String>>(mut self, tools: impl IntoIterator<Item = S>) -> Self {
        self.excluded = tools.into_iter().map(Into::into).collect();
        self
    }

    /// Always read resources matching this predicate. Defaults to skill URIs.
    #[must_use]
    pub fn live(mut self, live: impl Fn(&str) -> bool + Send + Sync + 'static) -> Self {
        self.live = Arc::new(live);
        self
    }

    /// Separate responses that also vary by request state, such as a tenant header.
    #[must_use]
    pub fn partition(
        mut self,
        partition: impl Fn(&Context) -> String + Send + Sync + 'static,
    ) -> Self {
        self.partition = Arc::new(partition);
        self
    }

    /// The largest response to cache, in JSON bytes. Defaults to 1 MiB.
    #[must_use]
    pub fn max_item_size(mut self, bytes: usize) -> Self {
        self.max_size = bytes;
        self
    }

    /// Bound entries across all methods. Oldest writes go first. Defaults to 10,000.
    #[must_use]
    pub fn max_entries(mut self, entries: usize) -> Self {
        self.max_entries = entries;
        self
    }

    /// Read the counters for this method, shared by clones.
    pub fn statistics(&self, method: CacheMethod) -> CacheStatistics {
        let counters = &self.counters[method as usize];
        CacheStatistics {
            hits: counters.hits.load(Ordering::Relaxed),
            misses: counters.misses.load(Ordering::Relaxed),
            puts: counters.puts.load(Ordering::Relaxed),
        }
    }
}

// Context clones also carry the marker because a handler can move a
// clone to another task, where the original task's scope is absent.
#[derive(Clone, Default)]
struct Dynamic(Arc<AtomicBool>);

impl Dynamic {
    fn mark(&self) {
        self.0.store(true, Ordering::Relaxed);
    }
}

impl Context {
    pub(crate) fn prevent_caching(&self) {
        if let Some(dynamic) = self.get::<Dynamic>() {
            dynamic.mark();
        }
        prevent_caching();
    }
}

/// Install the marker when dispatch polls the chain, after loading the
/// initial visibility snapshot but before any middleware can read state.
/// In-process calls share their parent's marker.
pub(crate) async fn track_response<F: Future>(ctx: Context, chain: F) -> F::Output {
    let dynamic = ctx.get::<Dynamic>().unwrap_or_default();
    ctx.insert_internal(dynamic.clone());
    DYNAMIC.scope(dynamic, chain).await
}
