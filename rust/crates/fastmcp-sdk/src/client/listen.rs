//! The `subscriptions/listen` streams that carry list-changed and
//! resource-update notifications to the client's handlers.

use std::{
    collections::HashMap,
    sync::{Mutex, MutexGuard, PoisonError},
    time::Duration,
};

use rmcp::{model::SubscriptionFilter, service::Subscription};
use tokio::task::JoinHandle;

use super::{Client, ClientError, Connection, service_error, within};

/// The tasks that read the connection's `subscriptions/listen` streams and
/// call the handlers.  Dropping them stops the tasks, which drops each
/// stream, and rmcp cancels a stream that is dropped.
#[derive(Debug, Default)]
pub(crate) struct Listeners {
    tasks: Mutex<Tasks>,
}

#[derive(Debug, Default)]
struct Tasks {
    list_changed: Option<JoinHandle<()>>,
    resources: HashMap<String, JoinHandle<()>>,
}

impl Listeners {
    fn tasks(&self) -> MutexGuard<'_, Tasks> {
        // Nothing in Tasks can be left half changed by a panic.
        self.tasks.lock().unwrap_or_else(PoisonError::into_inner)
    }

    fn keep_list_changed(&self, task: JoinHandle<()>) {
        self.tasks().list_changed = Some(task);
    }

    /// Keeps the task for `uri`, and stops the one it replaces.
    fn keep_resource(&self, uri: &str, task: JoinHandle<()>) {
        if let Some(old) = self.tasks().resources.insert(uri.to_owned(), task) {
            old.abort();
        }
    }

    fn stop_resource(&self, uri: &str) {
        if let Some(task) = self.tasks().resources.remove(uri) {
            task.abort();
        }
    }
}

impl Listeners {
    /// Stops the tasks and waits until each has dropped its stream, which
    /// is what tells the server to cancel it.  The connection closes after
    /// this, and a stream dropped later would find it closed.
    pub(crate) async fn stop(&self) {
        let tasks = std::mem::take(&mut *self.tasks());
        let all = tasks
            .list_changed
            .into_iter()
            .chain(tasks.resources.into_values());
        for task in all {
            task.abort();
            drop(task.await);
        }
    }
}

#[cfg(test)]
impl Listeners {
    /// Waits for the tasks to end on their own, which they do when the
    /// server ends their streams.
    pub(crate) async fn finished(&self) {
        let tasks = std::mem::take(&mut *self.tasks());
        for task in tasks
            .list_changed
            .into_iter()
            .chain(tasks.resources.into_values())
        {
            task.await.unwrap();
        }
    }
}

impl Drop for Listeners {
    fn drop(&mut self) {
        let tasks = std::mem::take(&mut *self.tasks());
        tasks.list_changed.iter().for_each(JoinHandle::abort);
        tasks.resources.values().for_each(JoinHandle::abort);
    }
}

/// How long to wait before the first attempt to reopen a stream that
/// ended, and the longest wait between attempts.  The wait doubles after
/// each failed attempt.
const REOPEN_DELAY: Duration = if cfg!(test) {
    Duration::from_millis(1)
} else {
    Duration::from_millis(500)
};
const REOPEN_DELAY_MAX: Duration = if cfg!(test) {
    Duration::from_millis(4)
} else {
    Duration::from_secs(30)
};

/// The failed attempts in a row after which the client stops reopening a
/// stream.
const REOPEN_ATTEMPTS: u32 = 8;

/// Reads `subscription` and gives each notification to the handlers.  When
/// the server ends the stream, or the client falls too far behind it, the
/// task logs a warning and opens the stream again with the same filter.  It
/// stops after [`REOPEN_ATTEMPTS`] failed attempts in a row.
fn forward(
    mut subscription: Subscription,
    filter: SubscriptionFilter,
    connection: &Connection,
) -> JoinHandle<()> {
    let (peer, timeout) = (connection.service().peer().clone(), connection.timeout);
    let handlers = connection.handlers.clone();
    tokio::spawn(async move {
        loop {
            while let Ok(Some(notification)) = subscription.next().await {
                handlers.deliver(notification);
            }
            tracing::warn!("a subscriptions/listen stream ended; reopening it");
            let mut delay = REOPEN_DELAY;
            let mut attempts = 0;
            subscription = loop {
                tokio::time::sleep(delay).await;
                let listening = within(timeout, async {
                    peer.listen(filter.clone()).await.map_err(service_error)
                });
                match listening.await {
                    Ok(reopened) => break reopened,
                    Err(error) => tracing::warn!(%error, "could not reopen the stream"),
                }
                attempts += 1;
                if attempts == REOPEN_ATTEMPTS {
                    tracing::warn!("giving up on reopening the stream");
                    return;
                }
                delay = (delay * 2).min(REOPEN_DELAY_MAX);
            };
        }
    })
}

/// The list changes in `requested` that `acknowledged` leaves out.
fn left_out(
    requested: &SubscriptionFilter,
    acknowledged: &SubscriptionFilter,
) -> Vec<&'static str> {
    [
        (
            "tools",
            requested.tools_list_changed,
            acknowledged.tools_list_changed,
        ),
        (
            "prompts",
            requested.prompts_list_changed,
            acknowledged.prompts_list_changed,
        ),
        (
            "resources",
            requested.resources_list_changed,
            acknowledged.resources_list_changed,
        ),
    ]
    .into_iter()
    .filter(|(_, asked, got)| *asked == Some(true) && *got != Some(true))
    .map(|(name, ..)| name)
    .collect()
}

impl Connection {
    async fn listen(&self, filter: SubscriptionFilter) -> Result<Subscription, ClientError> {
        let peer = self.service().peer();
        self.request(peer.listen(filter)).await
    }

    /// Opens the stream for the list-changed handlers, when there are any
    /// the server sends notifications for.  When the server refuses the
    /// stream, or acknowledges less than the client asked for, the
    /// connection is closed and the error returned: a handler that can
    /// never be called is a mistake the caller wants to hear about.
    pub(crate) async fn start_listening(self) -> Result<Connection, ClientError> {
        let Some(filter) = self.handlers.list_changed_filter(&self.info.capabilities) else {
            return Ok(self);
        };
        let opened = self.listen(filter.clone()).await.and_then(|subscription| {
            let missing = left_out(&filter, subscription.acknowledged());
            if missing.is_empty() {
                return Ok(subscription);
            }
            Err(ClientError::Subscribe(format!(
                "the server did not acknowledge the list changes of {}",
                missing.join(", ")
            )))
        });
        match opened {
            Ok(subscription) => {
                self.listeners
                    .keep_list_changed(forward(subscription, filter, &self));
                Ok(self)
            }
            Err(error) => {
                // The listen error is the one to report; the close error,
                // from a connection that is already failing, is not.
                drop(self.close().await);
                Err(error)
            }
        }
    }

    async fn subscribe(&self, uri: &str) -> Result<(), ClientError> {
        let supported = self.info.capabilities.resources.as_ref();
        if supported.and_then(|resources| resources.subscribe) != Some(true) {
            return Err(ClientError::Subscribe(
                "the server does not advertise resources.subscribe".to_owned(),
            ));
        }
        if !self.handlers.wants_resource_updates() {
            return Err(ClientError::Subscribe(
                "the client has no on_resource_updated handler".to_owned(),
            ));
        }
        let filter = SubscriptionFilter::builder()
            .resource_subscription(uri)
            .build();
        let subscription = self.listen(filter.clone()).await?;
        let accepted = subscription.acknowledged().resource_subscriptions.as_ref();
        if !accepted.is_some_and(|uris| uris.iter().any(|accepted| accepted == uri)) {
            return Err(ClientError::Subscribe(format!(
                "the server did not accept a subscription to {uri}"
            )));
        }
        self.listeners
            .keep_resource(uri, forward(subscription, filter, self));
        Ok(())
    }
}

impl Client {
    /// Subscribes to changes of the resource at `uri`, and returns once the
    /// server accepts.  The client calls the
    /// [`on_resource_updated`](crate::client::ClientBuilder::on_resource_updated)
    /// handler each time the resource changes, until
    /// [`unsubscribe`](Self::unsubscribe) or [`close`](Self::close).  When
    /// the server ends the stream, the client logs a warning and reopens it.
    ///
    /// # Errors
    ///
    /// Returns [`ClientError::Subscribe`] when the server does not advertise
    /// `resources.subscribe`, when the client has no `on_resource_updated`
    /// handler, or when the server does not accept the URI; and the
    /// server's protocol error or a connection error otherwise.
    pub async fn subscribe(&self, uri: &str) -> Result<(), ClientError> {
        self.connection.subscribe(uri).await
    }

    /// Ends the subscription [`subscribe`](Self::subscribe) made for `uri`.
    /// It does nothing when there is none.
    pub fn unsubscribe(&self, uri: &str) {
        self.connection.listeners.stop_resource(uri);
    }
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use tokio::sync::mpsc;

    use crate::{
        client::{
            Client, ClientBuilder, ClientError,
            probe::{self, Listen, Probe},
        },
        server::logs::Logs,
    };

    /// A builder whose list-changed handlers report their kind on a channel.
    fn reporting_changes() -> (ClientBuilder, mpsc::UnboundedReceiver<String>) {
        let (tx, rx) = mpsc::unbounded_channel();
        let tell = |kind: &'static str| {
            let tx = tx.clone();
            move || drop(tx.send(kind.to_owned()))
        };
        let builder = Client::builder()
            .on_tool_list_changed(tell("tools"))
            .on_prompt_list_changed(tell("prompts"))
            .on_resource_list_changed(tell("resources"));
        (builder, rx)
    }

    /// A builder whose resource-update handler reports each URI.
    fn reporting_updates() -> (ClientBuilder, mpsc::UnboundedReceiver<String>) {
        let (tx, rx) = mpsc::unbounded_channel();
        let builder =
            Client::builder().on_resource_updated(move |update| drop(tx.send(update.uri)));
        (builder, rx)
    }

    async fn received(rx: &mut mpsc::UnboundedReceiver<String>, count: usize) -> Vec<String> {
        let mut all = Vec::new();
        while all.len() < count {
            all.push(rx.recv().await.unwrap());
        }
        all.sort();
        all
    }

    #[tokio::test]
    async fn the_client_hears_each_kind_of_list_change_the_server_announces() {
        let (builder, mut changes) = reporting_changes();
        let (client, _server) = probe::connect(Probe::announcing_changes(), builder).await;
        let client = client.unwrap();

        let heard = received(&mut changes, 3).await;

        assert_eq!(heard, ["prompts", "resources", "tools"]);
        client.close().await.unwrap();
    }

    #[rstest]
    #[case::a_server_that_announces_no_changes(Probe::tools_only().listening(Listen::Unimplemented), true)]
    #[case::a_client_that_handles_no_changes(Probe::announcing_changes().listening(Listen::Unimplemented), false)]
    #[tokio::test]
    async fn no_stream_opens_when_there_is_nothing_to_hear(
        #[case] probe: Probe,
        #[case] handles: bool,
    ) {
        let (builder, _changes) = reporting_changes();
        let builder = if handles { builder } else { Client::builder() };

        let (client, _server) = probe::connect(probe, builder).await;

        client.unwrap().close().await.unwrap();
    }

    /// What the client logged about reopening, leaving out rmcp's own events.
    fn about_reopening(logs: &Logs) -> Vec<String> {
        let all = logs.messages();
        all.into_iter().filter(|m| m.contains("reopen")).collect()
    }

    #[tokio::test]
    async fn the_client_reopens_a_stream_the_server_ends() {
        let (logs, _guard) = Logs::capture();
        let (builder, mut changes) = reporting_changes();
        let probe = Probe::announcing_changes().listening(Listen::EndFirst);
        let client = probe::connect(probe, builder).await.0.unwrap();

        let heard = received(&mut changes, 6).await;

        assert_eq!(
            heard,
            [
                "prompts",
                "prompts",
                "resources",
                "resources",
                "tools",
                "tools"
            ]
        );
        assert_eq!(
            about_reopening(&logs),
            ["a subscriptions/listen stream ended; reopening it"]
        );
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn the_client_gives_up_when_the_server_will_not_reopen_the_stream() {
        let (logs, _guard) = Logs::capture();
        let (builder, mut changes) = reporting_changes();
        let probe = Probe::announcing_changes().listening(Listen::EndThenRefuse);
        let client = probe::connect(probe, builder).await.0.unwrap();
        received(&mut changes, 3).await;

        client.connection.listeners.finished().await;

        let warnings = about_reopening(&logs);
        assert_eq!(
            (warnings.len(), warnings.last().map(String::as_str)),
            (10, Some("giving up on reopening the stream"))
        );
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn connecting_fails_when_the_server_acknowledges_less_than_the_client_asked_for() {
        let (builder, _changes) = reporting_changes();
        let probe = Probe::announcing_changes().listening(Listen::DropAll);

        let (client, _server) = probe::connect(probe, builder).await;

        let error = client.unwrap_err();

        assert_eq!(
            error.to_string(),
            "cannot subscribe: the server did not acknowledge the list changes of tools, prompts, resources"
        );
    }

    #[tokio::test]
    async fn connecting_fails_when_the_server_refuses_the_change_stream() {
        let (builder, _changes) = reporting_changes();
        let probe = Probe::announcing_changes().listening(Listen::Unimplemented);

        let (client, server) = probe::connect(probe, builder).await;

        let error = client.unwrap_err();
        server.await.unwrap();
        assert!(matches!(error, ClientError::Protocol(_)), "{error:?}");
    }

    #[tokio::test]
    async fn a_subscription_delivers_updates_of_the_resource() {
        let (builder, mut updates) = reporting_updates();
        let (client, _server) = probe::connect(Probe::announcing_changes(), builder).await;
        let client = client.unwrap();

        client.subscribe("file:///a").await.unwrap();
        client.subscribe("file:///b").await.unwrap();

        assert_eq!(received(&mut updates, 2).await, ["file:///a", "file:///b"]);
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn subscribing_again_replaces_the_subscription() {
        let (builder, mut updates) = reporting_updates();
        let (client, _server) = probe::connect(Probe::announcing_changes(), builder).await;
        let client = client.unwrap();
        client.subscribe("file:///a").await.unwrap();

        client.subscribe("file:///a").await.unwrap();

        assert_eq!(received(&mut updates, 2).await, ["file:///a", "file:///a"]);
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn unsubscribing_cancels_the_stream_at_the_server() {
        let (builder, _updates) = reporting_updates();
        let probe = Probe::announcing_changes();
        let cancelled = probe.cancelled.clone();
        let client = probe::connect(probe, builder).await.0.unwrap();
        client.subscribe("file:///a").await.unwrap();

        client.unsubscribe("file:///a");
        client.unsubscribe("file:///never-subscribed");

        probe::cancellation(&cancelled).await;
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn closing_the_client_cancels_the_change_stream_at_the_server() {
        let (builder, mut changes) = reporting_changes();
        let probe = Probe::announcing_changes();
        let cancelled = probe.cancelled.clone();
        let client = probe::connect(probe, builder).await.0.unwrap();
        received(&mut changes, 3).await;

        client.close().await.unwrap();

        probe::cancellation(&cancelled).await;
    }

    #[rstest]
    #[case::the_server_does_not_advertise_subscribe(
        Probe::tools_only(),
        true,
        "cannot subscribe: the server does not advertise resources.subscribe"
    )]
    #[case::the_client_has_no_handler(
        Probe::announcing_changes(),
        false,
        "cannot subscribe: the client has no on_resource_updated handler"
    )]
    #[case::the_server_drops_the_uri(
        Probe::announcing_changes().listening(Listen::DropAll),
        true,
        "cannot subscribe: the server did not accept a subscription to file:///a"
    )]
    #[tokio::test]
    async fn subscribing_fails_when_it_cannot_work(
        #[case] probe: Probe,
        #[case] handles_updates: bool,
        #[case] message: &str,
    ) {
        let (updating, _updates) = reporting_updates();
        let builder = if handles_updates {
            updating
        } else {
            Client::builder()
        };
        let client = probe::connect(probe, builder).await.0.unwrap();

        let error = client.subscribe("file:///a").await.unwrap_err();

        assert_eq!(error.to_string(), message);
        client.close().await.unwrap();
    }
}
