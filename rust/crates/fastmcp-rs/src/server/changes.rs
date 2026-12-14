//! The change bus: which of a server's lists changed, for whoever listens.

use std::{
    collections::VecDeque,
    sync::{
        Arc, Mutex, PoisonError, Weak,
        atomic::{AtomicU64, Ordering},
    },
};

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

/// The id of the next change any bus publishes.
static NEXT_ID: AtomicU64 = AtomicU64::new(1);

/// How many of the changes it sent last a bus remembers, so that a change
/// that reaches it again by another path, while other changes reach it
/// too, is still sent once.
const REMEMBERED: usize = 64;

/// What a relay does to the components a change touched, on their way to
/// the bus of a server that mounts this one.
pub(crate) type Through = Arc<dyn Fn(&Touched) -> Touched + Send + Sync>;

/// The bus of a server that mounts this one, and what each of its mounts
/// of this one does to a change's touched components.
#[derive(Clone)]
struct Relay {
    bus: Weak<ChangeBus>,
    through: Vec<Through>,
}

impl Relay {
    /// `touched` as each of the relay's mounts passes it on.
    fn touched(&self, touched: &Touched) -> Touched {
        Touched::joined(self.through.iter().map(|through| through(touched)))
    }
}

/// Sends each change to every [`Changes`] receiver, and on to each relay:
/// the bus of each server that mounts this one.
pub(crate) struct ChangeBus {
    instance: [u8; 16],
    generation: AtomicU64,
    sender: broadcast::Sender<Event>,
    relays: Mutex<Vec<Relay>>,
    /// The ids of the changes this bus sent last, newest first.
    sent: Mutex<VecDeque<u64>>,
}

impl std::fmt::Debug for ChangeBus {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("ChangeBus").finish_non_exhaustive()
    }
}

impl Default for ChangeBus {
    fn default() -> Self {
        Self {
            instance: rand::random(),
            generation: AtomicU64::default(),
            sender: broadcast::Sender::new(CAPACITY),
            relays: Mutex::default(),
            sent: Mutex::default(),
        }
    }
}

impl ChangeBus {
    /// A fresh namespace on restart, even when a store survives this server.
    pub(crate) fn revision(&self) -> ([u8; 16], u64) {
        (self.instance, self.generation.load(Ordering::Acquire))
    }

    pub(crate) fn invalidate(&self) {
        self.generation.fetch_add(1, Ordering::Release);
    }

    /// Sends `changed` to the receivers and the relays, if any list
    /// changed.  With no receivers there is nobody to tell, so the send's
    /// error is dropped.
    pub(crate) fn publish(&self, changed: Changed) {
        self.send(&Event::new(changed, None));
    }

    /// Every kind may change. The listener compares its own lists before and after.
    pub(crate) fn visibility_changed(&self, changed: Changed, change: crate::visibility::Change) {
        let mut event = Event::new(changed, None);
        event.visibility = Some(Arc::new(change));
        self.send(&event);
    }

    /// Sends `changed`, made by adding, replacing or removing the
    /// `touched` components, so that a listener hears of it only when it
    /// may see one of them.
    pub(crate) fn publish_touched(&self, changed: Changed, touched: Touched) {
        self.send(&Event::new(changed, Some(Arc::new(touched))));
    }

    /// Sends `event` and relays it.  A change that reaches this bus by two
    /// paths, as from a server mounted twice below it, is sent once, as
    /// Go's subscription merges them, and a change relayed in a loop stops
    /// where it started instead of recursing until the stack overflows.
    /// The relays run on a copy of the list, so a relay into another bus
    /// holds no lock of this one.
    fn send(&self, event: &Event) {
        if event.changed == Changed::NONE || self.sent_before(event.id) {
            return;
        }
        self.invalidate();
        drop(self.sender.send(event.clone()));
        for (bus, relay) in self.live_relays() {
            let touched = event.touched.as_deref();
            let touched = touched.map(|touched| Arc::new(relay.touched(touched)));
            bus.send(&Event {
                touched,
                ..event.clone()
            });
        }
    }

    /// Whether this bus sent the change `id` lately, noting that it sends
    /// it now if not.
    fn sent_before(&self, id: u64) -> bool {
        let mut sent = self.sent.lock().unwrap_or_else(PoisonError::into_inner);
        let before = sent.contains(&id);
        if !before {
            sent.truncate(REMEMBERED - 1);
            sent.push_front(id);
        }
        before
    }

    /// Passes every later change on to `bus`, once however many times it
    /// is relayed, with what `through` makes of its touched components.  A
    /// server mounted twice on one parent relays once, with the components
    /// as each mount makes them.
    pub(crate) fn relay(&self, bus: Weak<Self>, through: Through) {
        let mut relays = self.relays.lock().unwrap_or_else(PoisonError::into_inner);
        relays.retain(|relay| relay.bus.strong_count() > 0);
        match relays.iter_mut().find(|relay| relay.bus.ptr_eq(&bus)) {
            Some(relay) => relay.through.push(through),
            None => relays.push(Relay {
                bus,
                through: vec![through],
            }),
        }
    }

    /// The relays whose bus still exists, after dropping the others, so a
    /// server mounted on many short-lived parents does not keep one relay
    /// per parent.
    fn live_relays(&self) -> Vec<(Arc<Self>, Relay)> {
        let mut relays = self.relays.lock().unwrap_or_else(PoisonError::into_inner);
        relays.retain(|relay| relay.bus.strong_count() > 0);
        let live = relays
            .iter()
            .map(|relay| Some((relay.bus.upgrade()?, relay.clone())));
        live.flatten().collect()
    }

    /// How many relays the bus keeps.
    #[cfg(test)]
    pub(crate) fn relays(&self) -> usize {
        self.relays
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .len()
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
    /// Which change this is, the same on every bus it is relayed to.
    id: u64,
    pub(crate) changed: Changed,
    /// The components the change added, replaced or removed, or `None`
    /// when the change is not to registered components, such as an
    /// announcement or a skill, and every listener hears of it.
    pub(crate) touched: Option<Arc<Touched>>,
    pub(crate) visibility: Option<Arc<crate::visibility::Change>>,
}

impl Event {
    fn new(changed: Changed, touched: Option<Arc<Touched>>) -> Self {
        Self {
            id: NEXT_ID.fetch_add(1, Ordering::Relaxed),
            changed,
            touched,
            visibility: None,
        }
    }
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
            Err(RecvError::Lagged(_)) => Some(Event::new(Changed::ALL, None)),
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
