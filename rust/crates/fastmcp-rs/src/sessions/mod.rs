//! State shared across requests by an authenticated user or a named session.
//! To expose creation and deletion to clients, add [`SessionProvider`].

mod provider;
mod quota;
mod rules;
mod scope;
pub(crate) use scope::{Scope, active, overlay};
mod state;

pub use provider::SessionProvider;
pub use state::{Session, SessionId, UserSession};

use crate::{
    AccessToken, Context, FastMCP,
    middleware::RequestError,
    store::{AnyStore, MemoryStore, Store, StoreError, Ttl},
    tools::ToolError,
};
use serde_json::json;
use sha2::{Digest, Sha256};
use std::{fmt, sync::Arc, time::Duration};
use std::{
    fmt::Write as _,
    sync::atomic::{AtomicBool, Ordering},
};
use tokio::sync::Mutex;

const STATE: &str = "fastmcp_state";
const DAY: Duration = Duration::from_hours(24);

#[derive(Clone, Debug)]
pub(crate) struct Sessions {
    store: AnyStore,
    ttl: Ttl,
    max_size: usize,
    max_count: usize,
    max_rules: usize,
    has_rules: Arc<AtomicBool>,
    rules: Arc<Mutex<()>>,
    admission: Arc<Mutex<()>>,
}

impl Sessions {
    pub(crate) fn may_have_rules(&self) -> bool {
        self.has_rules.load(Ordering::Acquire)
    }
}

impl Default for Sessions {
    fn default() -> Self {
        Self {
            store: AnyStore::new(MemoryStore::new()),
            ttl: Ttl::After(DAY),
            max_size: 1 << 20,
            max_count: 100,
            max_rules: 256,
            has_rules: Arc::default(),
            rules: Arc::default(),
            admission: Arc::default(),
        }
    }
}

impl FastMCP {
    /// Share sessions and caller visibility through this store. The default
    /// is an in-memory store private to this server.
    #[must_use]
    pub fn session_store(self, store: impl Store) -> Self {
        self.configure(|c| {
            c.sessions.has_rules.store(true, Ordering::Release);
            c.sessions.store = AnyStore::new(store);
        })
    }

    /// Expire named sessions this long after the last write. The default
    /// is one day. Zero turns off expiry.
    #[must_use]
    pub fn session_ttl(self, ttl: Duration) -> Self {
        self.configure(|c| {
            c.sessions.ttl = if ttl.is_zero() {
                Ttl::Never
            } else {
                Ttl::After(ttl)
            }
        })
    }

    /// Bound the serialized size of a session in bytes. Defaults to 1 MiB.
    /// Zero turns off the limit.
    #[must_use]
    pub fn max_session_size(self, bytes: usize) -> Self {
        self.configure(|c| c.sessions.max_size = bytes)
    }

    /// Bound the number of live named sessions per caller. Anonymous callers
    /// share one quota. Defaults to 100. Zero turns off the limit.
    #[must_use]
    pub fn max_caller_sessions(self, count: usize) -> Self {
        self.configure(|c| c.sessions.max_count = count)
    }

    /// Bound the visibility rules saved per caller. Defaults to 256.
    /// Zero turns off the limit.
    #[must_use]
    pub fn max_caller_rules(self, count: usize) -> Self {
        self.configure(|c| c.sessions.max_rules = count)
    }
}

fn principal(ctx: &Context) -> Option<String> {
    ctx.access_token().as_ref().map(hash)
}

fn hash(token: &AccessToken) -> String {
    let identity = json!([token.client_id, token.claims.get("iss"), token.subject]).to_string();
    // Python's json.dumps escapes non-ASCII characters as UTF-16 code units.
    let mut digest = Sha256::new();
    for unit in identity.encode_utf16() {
        if let Ok(byte @ 0..=126) = u8::try_from(unit) {
            digest.update([byte]);
        } else {
            digest.update(format!("\\u{unit:04x}"));
        }
    }
    digest
        .finalize()
        .iter()
        .fold(String::new(), |mut hex, byte| {
            let _ = write!(hex, "{byte:02x}");
            hex
        })
}

/// A failure accessing a session or changing caller visibility.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
#[non_exhaustive]
pub enum SessionError {
    /// An implicit user session requires an authenticated principal.
    SessionAuthError,
    /// Unknown, ended, expired, or owned by a different principal.
    InvalidSession,
    /// The serialized session would exceed the server's size limit.
    TooLarge,
    /// The caller has reached the limit on live sessions.
    TooManySessions,
    /// The caller has reached the limit on visibility rules.
    TooManyRules,
    /// The transport has no stable caller identity.
    NoCaller,
    /// Storage failed or contained an invalid document.
    Storage,
}

impl fmt::Display for SessionError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(match self {
            Self::SessionAuthError => "UserSession requires an authenticated principal.",
            Self::InvalidSession => "Invalid or unknown session.",
            Self::TooLarge => "Session exceeds the size limit.",
            Self::TooManySessions => "Too many sessions. End one with end_session first.",
            Self::TooManyRules => "Too many visibility rules. Reset visibility first.",
            Self::NoCaller => "Caller visibility requires authentication or a local transport.",
            Self::Storage => "Session storage unavailable.",
        })
    }
}

impl From<serde_json::Error> for SessionError {
    fn from(_: serde_json::Error) -> Self {
        Self::Storage
    }
}

impl From<StoreError> for SessionError {
    fn from(_: StoreError) -> Self {
        Self::Storage
    }
}

impl From<SessionError> for RequestError {
    fn from(err: SessionError) -> Self {
        Self::new(err.to_string())
    }
}

impl From<SessionError> for ToolError {
    fn from(err: SessionError) -> Self {
        RequestError::from(err).into()
    }
}

impl From<SessionError> for crate::prompts::PromptError {
    fn from(err: SessionError) -> Self {
        RequestError::from(err).into()
    }
}

impl From<SessionError> for crate::resources::ResourceError {
    fn from(err: SessionError) -> Self {
        RequestError::from(err).into()
    }
}

#[cfg(test)]
mod tests;
