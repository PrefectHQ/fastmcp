//! A subscription tells us which list changed, but names no component.
//! Diff the listings before publishing to the front server so its existing
//! listener checks can decide whether the change is visible.
use std::{
    collections::HashMap,
    sync::{Arc, Mutex, Weak},
    time::Duration,
};

use super::{
    Lists,
    lists::{Cache, List},
};
use crate::{
    ServerHandle,
    auth::{Guarded, Listing, Touched},
    client::Client,
    protocol as p,
    providers::Namespace,
    resources::serve::Listed,
    server::{Changed, handle::Shared},
    visibility::Change,
};
use tokio::time::timeout;

#[derive(Debug, Default)]
pub(super) struct Changes {
    mounts: Arc<Mutex<Vec<Mount>>>,
    watching: tokio::sync::Mutex<Option<Watcher>>,
}

#[derive(Debug)]
struct Mount {
    server: Weak<Shared>,
    namespace: Option<Namespace>,
}

#[derive(Debug)]
struct Watcher {
    client: Weak<Client>,
    task: tokio::task::JoinHandle<()>,
}

impl Drop for Watcher {
    fn drop(&mut self) {
        self.task.abort();
    }
}
impl Changes {
    pub(super) fn register(&self, server: &ServerHandle, namespace: Option<&str>) {
        let mut mounts = self
            .mounts
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        mounts.push(Mount {
            server: Arc::downgrade(&server.shared),
            namespace: namespace
                .filter(|name| !name.is_empty())
                .map(Namespace::new),
        });
    }

    pub(super) async fn stop(&self) {
        if let Some(mut watcher) = self.watching.lock().await.take() {
            watcher.task.abort();
            let _ = (&mut watcher.task).await;
        }
    }

    pub(super) async fn watch(&self, client: &Arc<Client>, lists: &Arc<Lists>) {
        if self
            .mounts
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .is_empty()
        {
            return;
        }
        let mut watching = self.watching.lock().await;
        let weak = Arc::downgrade(client);
        if let Some(watcher) = &*watching
            && watcher.client.ptr_eq(&weak)
            && !watcher.task.is_finished()
        {
            return;
        }
        let capabilities = client.server_capabilities();
        let mut filter = p::SubscriptionFilter::new();
        filter.tools_list_changed = capabilities
            .tools
            .as_ref()
            .and_then(|c| c.list_changed)
            .filter(|enabled| *enabled);
        filter.prompts_list_changed = capabilities
            .prompts
            .as_ref()
            .and_then(|c| c.list_changed)
            .filter(|enabled| *enabled);
        filter.resources_list_changed = capabilities
            .resources
            .as_ref()
            .and_then(|c| c.list_changed)
            .filter(|enabled| *enabled);
        if filter == p::SubscriptionFilter::new() {
            return;
        }
        let Ok(Ok(mut stream)) =
            timeout(Duration::from_secs(2), client.peer().listen(filter)).await
        else {
            return;
        };
        let lists = lists.clone();
        let mounts = self.mounts.clone();
        let client = weak.clone();
        let task = tokio::spawn(async move {
            while let Ok(Some(event)) = stream.next().await {
                deliver(&mounts, &lists, &client, event).await;
            }
        });
        *watching = Some(Watcher { client: weak, task });
    }
}

async fn deliver(
    mounts: &Mutex<Vec<Mount>>,
    lists: &Lists,
    client: &Weak<Client>,
    event: p::ServerNotification,
) {
    if let Some(client) = client.upgrade()
        && let Ok(Some((changed, items))) =
            timeout(super::LIST_TIMEOUT, refresh(lists, &client, event)).await
    {
        let mut mounts = mounts
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        mounts.retain(|mount| mount.publish(changed, &items));
    }
}

impl Mount {
    fn publish(&self, changed: Changed, items: &[Listing]) -> bool {
        let Some(shared) = self.server.upgrade() else {
            return false;
        };
        if !items.is_empty() {
            let affected = items.iter().cloned().map(|mut item| {
                item.mounted(self.namespace.as_ref(), &HashMap::new());
                Some(Guarded::new(item, crate::auth::AuthChecks::default()))
            });
            // A proxy is a provider on this server. Compare its affected
            // definitions before applying the server's transforms and mounts.
            let server = ServerHandle { shared };
            let change =
                Change::registration(&server, &server.read().visibility, Touched::new(affected));
            server.shared.changes.visibility_changed(changed, change);
        }
        true
    }
}

async fn refresh(
    lists: &Lists,
    client: &Client,
    event: p::ServerNotification,
) -> Option<(Changed, Vec<Listing>)> {
    use p::ServerNotification as N;
    match event {
        N::ToolListChangedNotification(_) => Some((
            Changed::TOOLS,
            diff(&lists.tools, client, Listing::Tool).await,
        )),
        N::PromptListChangedNotification(_) => Some((
            Changed::PROMPTS,
            diff(&lists.prompts, client, Listing::Prompt).await,
        )),
        N::ResourceListChangedNotification(_) => {
            lists.skills.invalidate();
            let (mut items, templates) = tokio::join!(
                diff(&lists.resources, client, |v| Listing::Resource(
                    Listed::Resource(v)
                )),
                diff(&lists.templates, client, |v| Listing::Resource(
                    Listed::Template(v)
                )),
            );
            items.extend(templates);
            Some((Changed::RESOURCES, items))
        }
        _ => None,
    }
}

async fn diff<T: List>(
    cache: &Cache<T>,
    client: &Client,
    listing: impl Fn(T) -> Listing,
) -> Vec<Listing> {
    let Some(previous) = cache.invalidate() else {
        return Vec::new();
    };
    let Ok(current) = Cache::load(client, None).await else {
        return Vec::new();
    };
    cache.baseline(&current);
    let keyed = |items: Vec<T>| {
        items
            .into_iter()
            .map(|item| (serde_json::json!(item).to_string(), item))
            .collect::<HashMap<_, _>>()
    };
    let mut previous = keyed(previous);
    let mut added = Vec::new();
    for (key, item) in keyed(current) {
        if previous.remove(&key).is_none() {
            added.push(item);
        }
    }
    added
        .into_iter()
        .chain(previous.into_values())
        .map(listing)
        .collect()
}

#[cfg(test)]
mod tests {

    use super::{Changed, Lists, Mount, p, refresh};
    use crate::{FastMCP, client::Client};
    use std::sync::Weak;

    #[tokio::test]
    async fn a_watcher_ends_with_the_backend_even_if_the_client_was_moved() {
        use std::{sync::Arc, time::Duration};
        let backend = FastMCP::new("backend");
        let client = Arc::new(Client::connect(&backend).await.unwrap());
        let front = FastMCP::new("front");
        let changes = super::Changes::default();
        changes.register(&front.handle(), None);
        changes.watch(&client, &Arc::new(Lists::default())).await;
        let mut watcher = changes.watching.lock().await.take().unwrap();
        let client = Arc::try_unwrap(client).unwrap();
        backend.handle().notify_tools_changed();
        client.close().await.unwrap();
        tokio::time::timeout(Duration::from_secs(2), &mut watcher.task)
            .await
            .unwrap()
            .unwrap();
    }

    #[test]
    fn no_changed_entries_means_no_front_notification() {
        let front = FastMCP::new("front").handle();
        let mount = Mount {
            server: std::sync::Arc::downgrade(&front.shared),
            namespace: None,
        };
        let mut events = front.subscribe();
        assert!(mount.publish(Changed::TOOLS, &[]));
        assert!(events.try_recv().is_none());
    }

    #[test]
    fn a_dropped_mount_is_removed() {
        let mount = Mount {
            server: Weak::new(),
            namespace: None,
        };
        assert!(!mount.publish(Changed::TOOLS, &[]));
    }

    #[tokio::test]
    async fn notifications_without_known_changes_do_not_broadcast() {
        let client = Client::connect(&FastMCP::new("empty")).await.unwrap();
        let lists = Lists::default();
        let notification =
            p::ResourceUpdatedNotification::new(p::ResourceUpdatedNotificationParam::new("a://b"))
                .into();
        let client = std::sync::Arc::new(client);
        let changes = super::Changes::default();
        let front = FastMCP::new("front").handle();
        changes.register(&front, None);
        let mut events = front.subscribe();
        super::deliver(
            &changes.mounts,
            &lists,
            &std::sync::Arc::downgrade(&client),
            notification,
        )
        .await;
        assert!(events.try_recv().is_none());
        let client = std::sync::Arc::try_unwrap(client).unwrap();
        let tools = p::ToolListChangedNotification::default().into();
        let (_, items) = refresh(&lists, &client, tools).await.unwrap();
        assert_eq!(items.len(), 0);
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn a_failed_listing_invalidates_without_broadcasting() {
        use crate::client::probe::{self, Probe};
        let mut remote = Probe::tools_only();
        remote.capabilities.tools = None;
        let (client, server) = probe::connect(remote, Client::builder()).await;
        let client = client.unwrap();
        let lists = Lists::default();
        lists.tools.baseline(&[]);
        let result = super::diff(&lists.tools, &client, super::Listing::Tool).await;
        assert_eq!(result.len(), 0);
        assert!(lists.tools.invalidate().is_none());
        client.close().await.unwrap();
        server.await.unwrap();
    }
}
