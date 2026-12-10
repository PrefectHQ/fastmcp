//! Values that the server shares with every handler, read through `State<T>`.

use std::{
    any::{Any, TypeId},
    collections::HashMap,
    sync::Arc,
};

/// A handler parameter that receives a clone of a value registered with
/// [`FastMCP::state`](crate::FastMCP::state).
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct State<T>(pub T);

/// A component's need for a `State<T>` value, checked when the server is
/// frozen.
#[derive(Clone, Debug)]
pub(crate) struct StateRequirement {
    pub(crate) component: String,
    pub(crate) type_id: TypeId,
    pub(crate) type_name: &'static str,
}

impl StateRequirement {
    pub(crate) fn of<T: 'static>(component: impl Into<String>) -> Self {
        Self {
            component: component.into(),
            type_id: TypeId::of::<T>(),
            type_name: std::any::type_name::<T>(),
        }
    }
}

/// The state values, keyed by type.
#[derive(Clone, Default)]
pub(crate) struct StateMap(HashMap<TypeId, Arc<dyn Any + Send + Sync>>);

impl StateMap {
    pub(crate) fn insert<T: Clone + Send + Sync + 'static>(&mut self, value: T) {
        self.0.insert(TypeId::of::<T>(), Arc::new(value));
    }

    pub(crate) fn get<T: Clone + 'static>(&self) -> Option<T> {
        self.0.get(&TypeId::of::<T>())?.downcast_ref::<T>().cloned()
    }

    pub(crate) fn contains(&self, type_id: TypeId) -> bool {
        self.0.contains_key(&type_id)
    }
}

impl std::fmt::Debug for StateMap {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("StateMap")
            .field("len", &self.0.len())
            .finish()
    }
}

#[cfg(test)]
mod tests {
    use super::StateMap;

    #[test]
    fn get_returns_a_clone_of_the_value_for_its_type() {
        let mut map = StateMap::default();
        map.insert(7_u8);

        assert_eq!((map.get::<u8>(), map.get::<u16>()), (Some(7), None));
    }

    #[test]
    fn debug_shows_the_count() {
        let mut map = StateMap::default();
        map.insert(7_u8);

        assert_eq!(format!("{map:?}"), "StateMap { len: 1 }");
    }
}
