//! `subscriptions/listen`: the stream that carries list-changed and
//! resource-updated notifications to a client.
//!
//! rmcp parses the request, acknowledges the filter the handler accepts,
//! and tags each notification with the subscription's ID.  This module
//! feeds the stream from the server's change bus and from
//! [`ServerHandle::notify_resource_updated`](crate::ServerHandle::notify_resource_updated).
//!
//! A stream must hear every change made after its acknowledgment, and the
//! client may act on the acknowledgment the moment it arrives.  So the
//! receivers are made when the filter is accepted, before the
//! acknowledgment is sent, and [`Frozen::listen`] picks them up.

use std::{
    collections::VecDeque,
    sync::{Arc, Mutex},
};

use futures::StreamExt as _;
use rmcp::{
    ErrorData,
    model::SubscriptionFilter,
    service::{SubscriptionContext, SubscriptionSendError, SubscriptionSink},
};
use tokio::sync::broadcast::{self, error::RecvError};

use crate::{
    auth::Listener,
    server::{Frozen, ServerHandle, changes::Event},
};

/// How many resource URIs a receiver can fall behind before it lags.
const CAPACITY: usize = 256;

/// The resources that `notify_resource_updated` announced.
#[derive(Debug)]
pub(crate) struct Updates {
    sender: broadcast::Sender<String>,
}

impl Default for Updates {
    fn default() -> Self {
        Self {
            sender: broadcast::Sender::new(CAPACITY),
        }
    }
}

impl Updates {
    pub(crate) fn publish(&self, uri: &str) {
        // With no receiver there is nobody to tell.
        drop(self.sender.send(uri.to_owned()));
    }

    fn subscribe(&self) -> UpdateReceiver {
        UpdateReceiver(self.sender.subscribe())
    }
}

/// What an [`UpdateReceiver`] heard.
enum Update {
    Resource(String),
    /// The receiver fell behind and cannot tell which resources changed, so
    /// every resource it listens for may have.
    Missed,
}

#[derive(Debug)]
struct UpdateReceiver(broadcast::Receiver<String>);

impl UpdateReceiver {
    /// The next update, or `None` once the server is gone.
    async fn recv(&mut self) -> Option<Update> {
        match self.0.recv().await {
            Ok(uri) => Some(Update::Resource(uri)),
            Err(RecvError::Lagged(_)) => Some(Update::Missed),
            Err(RecvError::Closed) => None,
        }
    }
}

/// The receivers of a stream, made when its filter was accepted.
#[derive(Debug)]
struct Stream {
    changes: crate::Changes,
    updates: UpdateReceiver,
}

/// The streams whose filters were accepted and whose acknowledgments are
/// not yet sent, with the filter each was accepted for.  A handler holds
/// one, and rmcp makes a handler for each stateless request, so over HTTP
/// a handler's queue holds only its own request's stream, and an
/// acknowledgment that fails leaves nothing behind.  Over stdio one
/// handler serves the connection, and its queue holds the streams of its
/// listens.
#[derive(Clone, Debug, Default)]
pub(crate) struct Pending(Arc<Mutex<VecDeque<(SubscriptionFilter, Stream)>>>);

impl Pending {
    fn queue(&self) -> std::sync::MutexGuard<'_, VecDeque<(SubscriptionFilter, Stream)>> {
        // Nothing in the queue can be left half changed by a panic.
        self.0
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    /// Accepts any filter, since rmcp reduces it to what the capabilities
    /// advertise, and makes the receivers its stream will read.
    pub(crate) fn accept(
        &self,
        server: &ServerHandle,
        requested: &SubscriptionFilter,
    ) -> SubscriptionFilter {
        self.queue()
            .push_back((requested.clone(), server.new_stream()));
        requested.clone()
    }

    /// The receivers made when `requested` was accepted, or new ones when
    /// there are none.
    fn take(&self, server: &ServerHandle, requested: &SubscriptionFilter) -> Stream {
        let mut queue = self.queue();
        let found = queue.iter().position(|(filter, _)| filter == requested);
        let taken = found.and_then(|index| queue.remove(index));
        drop(queue);
        taken.map_or_else(|| server.new_stream(), |(_, stream)| stream)
    }
}

impl ServerHandle {
    fn new_stream(&self) -> Stream {
        Stream {
            changes: self.subscribe(),
            updates: self.shared.updates.subscribe(),
        }
    }
}

impl Frozen {
    /// Runs one `subscriptions/listen` stream until the client cancels it
    /// or the server shuts down, which ends it with the graceful result.
    pub(crate) async fn listen(
        &self,
        pending: &Pending,
        context: SubscriptionContext,
    ) -> Result<(), ErrorData> {
        let mut stream = pending.take(&self.server, context.requested());
        let request = self.request_context(
            context.request_context().clone(),
            crate::context::Incoming::method("subscriptions/listen"),
        )?;
        let listener = Listener::new(request);
        let sink = context.sink();
        // A stream that stops because a send failed did not end by the
        // client's cancellation or the server's shutdown, so it must not
        // report the graceful result the specification reserves for those.
        let mut failed_sends = std::pin::pin!(failures(sink, &listener, &mut stream));
        let failed = tokio::select! {
            failed = failed_sends.next() => failed,
            () = context.cancelled() => None,
            () = self.shutdown.cancelled() => None,
        };
        outcome(failed)
    }
}

/// The result of a stream that ended: graceful unless a send failed.
fn outcome(failed: Option<SubscriptionSendError>) -> Result<(), ErrorData> {
    match failed {
        None => Ok(()),
        Some(error) => Err(stream_failed(&error)),
    }
}

fn stream_failed(error: &SubscriptionSendError) -> ErrorData {
    ErrorData::internal_error(format!("the subscription stream failed: {error}"), None)
}

/// The sends that failed, which end the stream.  Each delivery is an item
/// of a stream and the first failed one ends it, so no line runs only when
/// a send fails.
fn failures<'a>(
    sink: &'a SubscriptionSink,
    listener: &'a Listener,
    stream: &'a mut Stream,
) -> impl futures::Stream<Item = SubscriptionSendError> + 'a {
    futures::stream::unfold(stream, move |stream| async move {
        Some((deliver(sink, listener, stream).await, stream))
    })
    .filter_map(|sent| std::future::ready(sent.err()))
}

/// Waits for one change or update and sends it to the sink when the
/// listener hears of it.  An error ends the stream.
async fn deliver(
    sink: &SubscriptionSink,
    listener: &Listener,
    stream: &mut Stream,
) -> Result<(), SubscriptionSendError> {
    tokio::select! {
        event = stream.changes.recv_event() => announce(sink, listener, event).await,
        update = stream.updates.recv() => announce_update(sink, listener, update).await,
    }
}

async fn announce(
    sink: &SubscriptionSink,
    listener: &Listener,
    event: Option<Event>,
) -> Result<(), SubscriptionSendError> {
    let event = event.ok_or(SubscriptionSendError::SubscriptionClosed)?;
    let changed = listener.changes(&event).await;
    if changed.tools {
        tolerate_filter(sink.notify_tool_list_changed().await)?;
    }
    if changed.resources {
        tolerate_filter(sink.notify_resource_list_changed().await)?;
    }
    if changed.prompts {
        tolerate_filter(sink.notify_prompt_list_changed().await)?;
    }
    Ok(())
}

async fn announce_update(
    sink: &SubscriptionSink,
    listener: &Listener,
    update: Option<Update>,
) -> Result<(), SubscriptionSendError> {
    let uris = match update.ok_or(SubscriptionSendError::SubscriptionClosed)? {
        Update::Resource(uri) => vec![uri],
        Update::Missed => sink
            .accepted()
            .resource_subscriptions
            .clone()
            .unwrap_or_default(),
    };
    for uri in uris {
        if listener.hears_update(&uri).await {
            tolerate_filter(sink.notify_resource_updated(uri).await)?;
        }
    }
    Ok(())
}

/// A notification the stream's filter leaves out is not an error: every
/// stream hears every change, and each sends the ones it asked for.
fn tolerate_filter(sent: Result<(), SubscriptionSendError>) -> Result<(), SubscriptionSendError> {
    match sent {
        Err(SubscriptionSendError::NotificationNotAccepted(_)) => Ok(()),
        other => other,
    }
}

#[cfg(test)]
mod tests;
