//! The change bus: which of a server's lists changed, for whoever listens.

use std::sync::Arc;

use tokio::sync::broadcast::{self, error::RecvError};

use crate::auth::Touched;

/// How many changes a slow receiver can fall behind before it lags.  A
/// receiver that lags learns that every list changed, so this bounds memory
/// and nothing else.
const CAPACITY: usize = 64;

/// Which of a server's lists changed.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
#[non_exhaustive]
pub struct Changed {
    /// The tools changed.
    pub tools: bool,
    /// The resources or resource templates changed.
    pub resources: bool,
    /// The prompts changed.
    pub prompts: bool,
}

impl Changed {
    /// No list changed, as when only the server's options change.
    pub(crate) const NONE: Self = Self {
        tools: false,
        resources: false,
        prompts: false,
    };
    pub(crate) const TOOLS: Self = Self {
        tools: true,
        ..Self::NONE
    };
    pub(crate) const RESOURCES: Self = Self {
        resources: true,
        ..Self::NONE
    };
    pub(crate) const PROMPTS: Self = Self {
        prompts: true,
        ..Self::NONE
    };
    /// Every list, which is what a receiver that fell behind is told.
    pub(crate) const ALL: Self = Self {
        tools: true,
        resources: true,
        prompts: true,
    };
}

/// Sends each change to every [`Changes`] receiver.
#[derive(Debug)]
pub(crate) struct ChangeBus {
    sender: broadcast::Sender<Event>,
}

impl Default for ChangeBus {
    fn default() -> Self {
        Self {
            sender: broadcast::Sender::new(CAPACITY),
        }
    }
}

impl ChangeBus {
    /// Sends `changed` to the receivers, if any list changed.  With no
    /// receivers there is nobody to tell, so the send's error is dropped.
    pub(crate) fn publish(&self, changed: Changed) {
        self.send(Event {
            changed,
            touched: None,
        });
    }

    /// Sends `changed`, made by adding, replacing or removing the
    /// `touched` components, so that a listener hears of it only when it
    /// may see one of them.
    pub(crate) fn publish_touched(&self, changed: Changed, touched: Touched) {
        self.send(Event {
            changed,
            touched: Some(Arc::new(touched)),
        });
    }

    fn send(&self, event: Event) {
        if event.changed != Changed::NONE {
            drop(self.sender.send(event));
        }
    }

    pub(crate) fn subscribe(&self) -> Changes {
        Changes {
            receiver: self.sender.subscribe(),
        }
    }
}

/// The changes to a server from the moment this receiver was made, from
/// [`ServerHandle::subscribe`](crate::ServerHandle::subscribe).
#[derive(Debug)]
pub struct Changes {
    receiver: broadcast::Receiver<Event>,
}

/// One change on the bus.
#[derive(Clone, Debug)]
pub(crate) struct Event {
    pub(crate) changed: Changed,
    /// The components the change added, replaced or removed, or `None`
    /// when the change is not to registered components, such as an
    /// announcement or a skill, and every listener hears of it.
    pub(crate) touched: Option<Arc<Touched>>,
}

impl Changes {
    /// Waits for the next change.  A receiver that fell more than 64
    /// changes behind skips them and gets one change that names every list,
    /// since it cannot tell which ones it missed.  Returns `None` once the
    /// server is gone.
    pub async fn recv(&mut self) -> Option<Changed> {
        Some(self.recv_event().await?.changed)
    }

    /// [`recv`](Self::recv), with the components the change touched.  A
    /// receiver that fell behind cannot tell which those were, so it hears
    /// of every list.
    pub(crate) async fn recv_event(&mut self) -> Option<Event> {
        match self.receiver.recv().await {
            Ok(event) => Some(event),
            Err(RecvError::Lagged(_)) => Some(Event {
                changed: Changed::ALL,
                touched: None,
            }),
            Err(RecvError::Closed) => None,
        }
    }

    /// The next change if one is waiting, for tests that check that
    /// nothing more was announced.
    #[cfg(test)]
    pub(crate) fn try_recv(&mut self) -> Option<Changed> {
        self.receiver.try_recv().ok().map(|event| event.changed)
    }
}

#[cfg(test)]
mod tests;
