//! Caller rules use Python's `StateValue` wrapper, separate from the state
//! of any one named session. A reset must work even on a corrupt document.
use super::{DAY, STATE, Scope, SessionError, Sessions, principal};
use crate::{
    Changed, Context, TransportKind,
    store::{Store, Ttl},
    visibility::{Change, Match, Rules},
};
use serde::{Deserialize, Serialize};
use serde_json::{Map, json};
use std::sync::Arc;

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub(super) struct Rule {
    enabled: bool,
    #[serde(flatten)]
    selector: Match,
}

pub(super) fn selectors(rules: Vec<Rule>) -> Arc<[(Match, bool)]> {
    rules.into_iter().map(|r| (r.selector, r.enabled)).collect()
}

impl Sessions {
    pub(super) async fn load_rules(&self, key: &str) -> Result<Vec<Rule>, SessionError> {
        if !self.may_have_rules() {
            return Ok(Vec::new());
        }
        let Some(mut doc) = self.store.get(STATE, key).await? else {
            return Ok(Vec::new());
        };
        let value = doc.remove("value").ok_or(SessionError::Storage)?;
        Ok(serde_json::from_value(value)?)
    }
}

impl Context {
    pub(crate) fn rules_key(&self) -> Option<String> {
        if let Some(hash) = principal(self) {
            return Some(format!("user:{hash}:_visibility_rules"));
        }
        matches!(
            self.transport(),
            Some(TransportKind::Memory | TransportKind::Stdio)
        )
        .then(|| "process:_visibility_rules".into())
    }

    /// Hide matching components for this caller. Anonymous stdio and memory
    /// clients share a process identity. Rules expire one day after a write.
    ///
    /// # Errors
    /// Fails without a stable caller, on storage failure or at the rule limit.
    pub async fn disable_components(&self, selector: Match) -> Result<(), SessionError> {
        self.change_rules(Some(Rule {
            enabled: false,
            selector: selector.normalized(),
        }))
        .await
    }

    /// Enable matching components for this caller, subject to authorization.
    ///
    /// # Errors
    /// Returns the errors of [`Context::disable_components`].
    pub async fn enable_components(&self, selector: Match) -> Result<(), SessionError> {
        self.change_rules(Some(Rule {
            enabled: true,
            selector: selector.normalized(),
        }))
        .await
    }

    /// Remove all rules for this caller, restoring server defaults.
    ///
    /// # Errors
    /// Fails without a stable caller or if storage cannot save the reset.
    pub async fn reset_visibility(&self) -> Result<(), SessionError> {
        self.change_rules(None).await
    }

    async fn change_rules(&self, change: Option<Rule>) -> Result<(), SessionError> {
        self.prevent_caching();
        let key = self.rules_key().ok_or(SessionError::NoCaller)?;
        let server = self.server();
        let sessions = server.read().sessions.clone();
        let _guard = sessions.rules.lock().await;
        let previous = sessions.load_rules(&key).await;
        let rules = if let Some(rule) = change {
            let mut rules = previous.clone()?;
            rules.retain(|old| old != &rule);
            if sessions.max_rules > 0 && rules.len() >= sessions.max_rules {
                return Err(SessionError::TooManyRules);
            }
            rules.push(rule);
            rules
        } else {
            Vec::new()
        };
        let doc = Map::from_iter([("value".into(), json!(rules))]);
        sessions.has_rules.store(true, super::Ordering::Release);
        sessions
            .store
            .put(STATE, &key, doc, Ttl::After(DAY))
            .await?;
        let base = server.read().visibility.clone();
        let before = previous.map_or_else(
            |_| Rules::default().overlay(Arc::new([(Match::all(), false)])),
            |old| base.clone().overlay(selectors(old)),
        );
        let rules = selectors(rules);
        let after = base.overlay(rules.clone());
        Scope::replace(server, &key, rules);
        server
            .shared
            .changes
            .visibility_changed(Changed::ALL, Change::caller(server, key, before, after));
        Ok(())
    }
}
