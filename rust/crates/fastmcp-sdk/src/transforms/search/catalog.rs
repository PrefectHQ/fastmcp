//! The tools a search transform searches: the server's tools as a client
//! would list them, without this transform's search tool in their place.

use std::{
    collections::HashSet,
    sync::atomic::{AtomicU64, Ordering},
};

use crate::{Context, apps, middleware::RequestError, protocol};

tokio::task_local! {
    /// The search transforms reading their catalogs in this task, which
    /// list the server's tools as they are instead of a search tool.
    static READING: HashSet<u64>;
}

/// One search transform's view of the server's tools.
#[derive(Clone, Debug)]
pub(super) struct Catalog {
    id: u64,
}

impl Catalog {
    /// A catalog for a new search transform.
    pub(super) fn new() -> Self {
        static NEXT: AtomicU64 = AtomicU64::new(0);
        Self {
            id: NEXT.fetch_add(1, Ordering::Relaxed),
        }
    }

    /// Whether this transform is reading its catalog in this task.
    pub(super) fn reading(&self) -> bool {
        READING
            .try_with(|reading| reading.contains(&self.id))
            .unwrap_or(false)
    }

    /// The tools the caller may see and the model may read, each name once,
    /// listed through the server's middleware as a client's `tools/list`
    /// is.  A tool shown only to an app's page is left out: a search's
    /// result is read by the model.
    pub(super) async fn read(&self, ctx: &Context) -> Result<Vec<protocol::Tool>, RequestError> {
        let mut reading = READING.try_with(Clone::clone).unwrap_or_default();
        reading.insert(self.id);
        let tools = READING.scope(reading, ctx.list_tools()).await?;
        let mut seen = HashSet::new();
        let tools = tools
            .into_iter()
            .filter(|tool| seen.insert(tool.name.clone()))
            .filter(|tool| apps::model_visible(tool.meta.as_ref()));
        Ok(tools.collect())
    }

    /// Whether the caller may reach the tool `name` through the call tool:
    /// whether a search could find it.
    pub(super) async fn contains(&self, ctx: &Context, name: &str) -> Result<bool, RequestError> {
        let tools = self.read(ctx).await?;
        Ok(tools.iter().any(|tool| tool.name == name))
    }
}
