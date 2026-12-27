//! A mount returns protocol definitions through middleware, which cannot
//! carry a component's checks on the wire. Keep them beside each provider
//! result until the parent has paired it with its handler. Each provider
//! future has its own scope, including when their lists run concurrently.

use std::{cell::RefCell, collections::HashMap};

use super::{Kind, Served};
use crate::auth::AuthChecks;

type Checks = HashMap<String, AuthChecks>;

struct Capture {
    kind: &'static str,
    items: RefCell<Checks>,
}

tokio::task_local! {
    static CHECKS: Capture;
}

pub(crate) fn collecting() -> bool {
    CHECKS.try_with(|_| ()).is_ok()
}

/// Never mix checks from concurrent providers, even for the same name.
pub(crate) async fn provider<F: Future>(work: F) -> (F::Output, Checks) {
    match CHECKS.try_with(|capture| capture.kind) {
        Ok(kind) => collect(kind, work).await,
        Err(_) => (work.await, Checks::new()),
    }
}

pub(super) async fn collect<F: Future>(kind: &'static str, work: F) -> (F::Output, Checks) {
    let capture = Capture {
        kind,
        items: RefCell::default(),
    };
    CHECKS
        .scope(capture, async {
            let result = work.await;
            let checks = CHECKS.with(|capture| capture.items.take());
            (result, checks)
        })
        .await
}

pub(crate) fn remember(key: &str, checks: AuthChecks) {
    if !checks.is_empty() {
        let _ = CHECKS.try_with(|capture| {
            let items = &capture.items;
            items.borrow_mut().insert(key.to_owned(), checks);
        });
    }
}

pub(crate) fn record<K: Kind>(component: &Served<K>) {
    // Middleware may consult a different catalog while serving this one.
    if CHECKS
        .try_with(|capture| capture.kind == K::PREFIX)
        .unwrap_or(false)
    {
        remember(K::identity(component.definition()), component.auth.clone());
    }
}

/// Rename every key at once so an alias cannot overwrite a name the
/// same mapping still needs.
pub(crate) fn rename(map: impl Fn(&str) -> String) {
    let _ = CHECKS.try_with(|capture| {
        let items = &capture.items;
        let renamed = items
            .take()
            .into_iter()
            .map(|(key, checks)| (map(&key), checks));
        items.replace(renamed.collect());
    });
}
