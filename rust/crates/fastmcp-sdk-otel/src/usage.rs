//! [`UsageRecorder`], which records what `UsageMiddleware` reports on the
//! `mcp.server.operation.duration` histogram.

use fastmcp::{
    Context,
    middleware::{self, Usage},
};
use opentelemetry::{
    KeyValue,
    metrics::{Histogram, MeterProvider},
};

use crate::SCOPE;

/// The histogram Python `FastMCP`'s `UsageMiddleware` records.
pub const DURATION_METRIC: &str = "mcp.server.operation.duration";

/// The bucket boundaries, in seconds, that the OpenTelemetry MCP semantic
/// conventions recommend for [`DURATION_METRIC`], as Python's and Go's.
const DURATION_BUCKETS: [f64; 14] = [
    0.01, 0.02, 0.05, 0.1, 0.2, 0.5, 1.0, 2.0, 5.0, 10.0, 30.0, 60.0, 120.0, 300.0,
];

/// Records each [`Usage`] that a
/// [`UsageMiddleware`](fastmcp::middleware::UsageMiddleware) reports on the
/// [`DURATION_METRIC`] histogram, in seconds, as Python `FastMCP`'s
/// `UsageMiddleware` does.
///
/// Each data point has `mcp.method.name`; `gen_ai.tool.name` or
/// `gen_ai.prompt.name` when the server has the component;
/// `gen_ai.operation.name` `execute_tool` on a tool call; `error.type` and
/// `rpc.status_code` when the call failed; `mcp.protocol.version`;
/// `fastmcp.server.name`; the `network.*` attributes of the request's
/// transport, as its span has them; and `enduser.pseudo.id` or `enduser.id` for an
/// authenticated user.  The recorder has no [`Mode`](crate::Mode), as Go's
/// has none: a server that adds the middleware records the metric.
#[derive(Clone)]
pub struct UsageRecorder {
    duration: Histogram<f64>,
}

impl std::fmt::Debug for UsageRecorder {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("UsageRecorder").finish_non_exhaustive()
    }
}

impl UsageRecorder {
    /// A recorder on the meter [`SCOPE`] of `provider`.
    pub fn new(provider: &impl MeterProvider) -> Self {
        let duration = provider
            .meter(SCOPE)
            .f64_histogram(DURATION_METRIC)
            .with_unit("s")
            .with_description("MCP request duration as observed by the usage middleware.")
            .with_boundaries(DURATION_BUCKETS.to_vec())
            .build();
        Self { duration }
    }
}

impl middleware::UsageRecorder for UsageRecorder {
    fn record(&self, ctx: &Context, usage: &Usage) {
        let mut attributes = vec![KeyValue::new("mcp.method.name", usage.method)];
        let name_key = if usage.method == "tools/call" {
            attributes.push(KeyValue::new("gen_ai.operation.name", "execute_tool"));
            "gen_ai.tool.name"
        } else {
            "gen_ai.prompt.name"
        };
        let present = |key: &'static str, value: &str| {
            (!value.is_empty()).then(|| KeyValue::new(key, value.to_owned()))
        };
        attributes.extend(present(name_key, &usage.name));
        attributes.push(KeyValue::new(
            "mcp.protocol.version",
            ctx.protocol_version().as_str().to_owned(),
        ));
        attributes.push(KeyValue::new("fastmcp.server.name", ctx.server().name()));
        let network = fastmcp::telemetry::network_attributes(ctx);
        attributes.extend(
            network
                .into_iter()
                .map(|(key, value)| KeyValue::new(key, value)),
        );
        attributes.extend(user(&usage.user, usage.user_hashed));
        attributes.extend(present("error.type", &usage.error_type));
        attributes.extend(present("rpc.status_code", &usage.status_code));
        self.duration
            .record(usage.duration.as_secs_f64(), &attributes);
    }
}

/// The attribute for `user`: `enduser.pseudo.id` for a digest, else
/// `enduser.id`, or none when there is no user.
fn user(user: &str, hashed: bool) -> Option<KeyValue> {
    let key = if hashed {
        "enduser.pseudo.id"
    } else {
        "enduser.id"
    };
    (!user.is_empty()).then(|| KeyValue::new(key, user.to_owned()))
}

#[cfg(test)]
mod tests;
