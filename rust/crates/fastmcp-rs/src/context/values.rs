//! The values a request keeps with [`Context::insert`](crate::Context::insert).

use std::{
    any::{Any, TypeId},
    collections::HashMap,
    sync::{Arc, Mutex, PoisonError},
};

/// A map of values by type, optionally layered over the map of the request
/// that made this one.
///
/// A read looks in this map and then in each parent; a write goes to this
/// map only.  An in-process call gets a layer of its own, so a middleware
/// that stores a value while handling the call cannot replace the value
/// the calling request stored, and the call still reads what its caller
/// stored.
#[derive(Default)]
pub(super) struct Values {
    own: Mutex<HashMap<TypeId, Box<dyn Any + Send + Sync>>>,
    parent: Option<Arc<Values>>,
}

impl Values {
    /// An empty layer over `parent`.
    pub(super) fn over(parent: &Arc<Values>) -> Self {
        Self {
            own: Mutex::default(),
            parent: Some(Arc::clone(parent)),
        }
    }

    pub(super) fn insert<T: Send + Sync + 'static>(&self, value: T) {
        let mut own = self.own.lock().unwrap_or_else(PoisonError::into_inner);
        own.insert(TypeId::of::<T>(), Box::new(value));
    }

    /// All stages of this request share one value. A nested request
    /// must not inherit an HTTP connection from its caller.
    #[cfg(all(feature = "proxy", feature = "http-client"))]
    pub(super) fn local<T: Default + Send + Sync + 'static>(&self) -> Arc<T> {
        let mut own = self.own.lock().unwrap_or_else(PoisonError::into_inner);
        own.entry(TypeId::of::<Arc<T>>())
            .or_insert_with(|| Box::new(Arc::<T>::default()))
            .downcast_ref::<Arc<T>>()
            .cloned()
            .unwrap_or_default()
    }

    pub(super) fn get<T: Clone + 'static>(&self) -> Option<T> {
        let own = self.own.lock().unwrap_or_else(PoisonError::into_inner);
        let found = own
            .get(&TypeId::of::<T>())
            .and_then(|v| v.downcast_ref::<T>());
        match found {
            Some(value) => Some(value.clone()),
            None => self.parent.as_ref()?.get(),
        }
    }
}
