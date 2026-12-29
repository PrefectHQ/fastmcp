//! The events extension for fastmcp-sdk servers (SEP-3415), the port of
//! Python `FastMCP`'s `fastmcp-events`.
//!
//! A server declares event types on an [`EventsExtension`], and clients
//! list them with `events/list`, read them with `events/poll`, hold an
//! `events/stream` request open to have each event pushed as it happens,
//! or subscribe with a callback URL through `events/subscribe` to have
//! them sent as HTTP POST requests.  An event type's events come from a reader that reads an
//! upstream's history from a cursor, or from an [`EventLog`] that
//! [`EventType::emit`] and sources append to.
//!
//! ```rust
//! use fastmcp::FastMCP;
//! use fastmcp_events::EventsExtension;
//! use schemars::JsonSchema;
//! use serde::{Deserialize, Serialize};
//!
//! /// A CI build finished.
//! #[derive(Serialize, Deserialize, JsonSchema)]
//! struct BuildFinished {
//!     repo: String,
//!     status: String,
//! }
//!
//! # #[tokio::main(flavor = "current_thread")]
//! # async fn main() -> Result<(), Box<dyn std::error::Error>> {
//! let events = EventsExtension::new();
//! let builds = events.event::<BuildFinished>("build.finished")?;
//! let server = FastMCP::new("ci").extension(events.clone());
//!
//! builds
//!     .emit(BuildFinished { repo: "api".into(), status: "passed".into() })
//!     .await?;
//! # drop(server);
//! # Ok(())
//! # }
//! ```
//!
//! Experimental: this API may change in any release, as Python's may.

#[cfg(doctest)]
mod doc_examples;
mod error;
mod extension;
mod log;
mod memory_log;
mod poll;
#[cfg(feature = "redis")]
mod redis_log;
mod registration;
mod source;
mod stream;
mod types;
mod webhooks;
mod wire;

pub use error::{
    BoxError, CALLBACK_ENDPOINT_ERROR, Error, EventError, FORBIDDEN, NOT_FOUND, RESOURCE_EXHAUSTED,
    UNSUPPORTED,
};
pub use extension::{
    DEFAULT_MAX_STREAMS, DEFAULT_POLL_INTERVAL, DEFAULT_STREAMS_PER_CALLER, EXTENSION_ID,
    EventsBuilder, EventsExtension,
};
pub use log::{EventLog, LogEntry, LogRead, Record};
pub use memory_log::{DEFAULT_BUFFER, MemoryLog};
#[cfg(feature = "redis")]
pub use redis_log::{DEFAULT_REDIS_MAX_EVENTS, DEFAULT_REDIS_NAME, RedisEventLog};
pub use source::EventFeed;
pub use types::{Batch, Event, EventType, Payload, Poll};
pub use webhooks::{
    SECRET_PREFIX, SUBSCRIPTION_ID_HEADER, TIMESTAMP_TOLERANCE, WEBHOOK_ID_HEADER,
    WEBHOOK_SIGNATURE_HEADER, WEBHOOK_TIMESTAMP_HEADER, WebhookVerificationError, Webhooks,
    new_webhook_secret, verify_webhook,
};

// Linked for the Redis log, which uses it.
#[cfg(feature = "redis")]
use redis as _;
