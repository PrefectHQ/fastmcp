//! One leg of a task: a run of its tool on the docket's worker.  The first
//! leg runs when the task is made, and each later one when the client has
//! answered every input request of the leg before it.

use std::{collections::BTreeMap, sync::Arc, time::Duration};

use docket::{Disposition, Progress};
use fastmcp::{
    Context, ContextSink, ProtocolError,
    elicitation::TaskAnswer,
    protocol::{CallToolRequestParams, CallToolResponse, InputRequiredResult},
};
use serde::{Deserialize, Serialize};

use crate::{
    extension::{Claimed, Live, failed_outcome},
    ids,
    store::{self, LegState, Outcome, Record},
};

/// The docket task that runs one leg: the record of its task, and the
/// leg's number, which a newer leg makes stale.
#[derive(Debug, Serialize, Deserialize, docket::Task)]
#[task(name = "fastmcp.tasks.leg")]
pub(crate) struct Leg {
    record: String,
    leg: u64,
}

/// The worker could not record an outcome. Docket must report a failure
/// so a replica can resolve the task once the store is available.
#[derive(Debug)]
pub(crate) struct Interrupted;

impl std::fmt::Display for Interrupted {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(INTERRUPTED)
    }
}

impl std::error::Error for Interrupted {}

/// The message of a task whose leg docket failed: the extension's stop cut
/// it short, or it panicked outside the tool.
pub(crate) const INTERRUPTED: &str = "The task stopped before it finished.";

/// Adds leg `leg` of the task whose record is `record` to the docket.
/// When docket refuses it, the task fails with the error.
pub(crate) async fn enqueue(
    live: &Live,
    record: &str,
    base: &str,
    leg: u64,
) -> Result<(), ProtocolError> {
    let added = live
        .store
        .docket
        .add(Leg {
            record: record.to_owned(),
            leg,
        })
        .key(store::leg_key(base, leg))
        .await;
    let error = match added {
        Ok(run)
            if matches!(
                run.disposition(),
                Disposition::Scheduled | Disposition::AlreadyScheduled
            ) =>
        {
            return Ok(());
        }
        Ok(_) => ProtocolError::internal(INTERRUPTED),
        Err(error) => store::store_failed(error),
    };
    finish(live, record, leg, done(&failed_outcome(&error))).await?;
    Err(error)
}

/// Runs a leg: the tool, as the request that made the task, and records
/// how the leg ended, unless the task was cancelled or a newer leg started
/// while it ran.  A leg whose record has expired, or that is not the
/// task's running leg, does nothing.
pub(crate) async fn run(
    live: Option<Arc<Live>>,
    run: docket::Context,
    leg: Leg,
) -> Result<(), Interrupted> {
    let live = live.ok_or(Interrupted)?;
    let record = live
        .store
        .read(&leg.record)
        .await
        .map_err(|_| Interrupted)?;
    if let Some(record) = record.filter(|record| is_running(record, leg.leg)) {
        let sink = Sink {
            progress: run.progress().clone(),
            ttl: live.store.ttl,
        };
        let fields = tokio::select! {
            fields = outcome(&live, &record, sink) => fields,
            () = live.stop.cancelled() => {
                interrupt(&live, &record).await.map_err(|_| Interrupted)?;
                return Err(Interrupted);
            },
        };
        finish(&live, &leg.record, leg.leg, fields)
            .await
            .map_err(|_| Interrupted)?;
    }
    Ok(())
}

/// Whether leg `leg` is `record`'s running leg, of a task not cancelled.
fn is_running(record: &Record, leg: u64) -> bool {
    record.leg == leg && record.state == LegState::Running && !record.cancelled
}

/// Runs the tool for `record`'s current leg and returns the fields that
/// record how it ended.
async fn outcome(live: &Live, record: &Record, sink: Sink) -> Vec<(&'static str, String)> {
    let mut params = CallToolRequestParams::new(record.name.clone());
    params.arguments = record.arguments.clone();
    if record.leg > 1 {
        params.input_responses = Some(record.answers.clone());
        params.request_state = record.request_state.clone();
    }
    // The server's request-state key was checked when it was set, so the
    // context restores; a tool that panics answers with an error result,
    // as it does when it is called directly.
    let call = async {
        let cancel = live.stop.child_token();
        let ctx = Context::detached(&live.server, record.snapshot.clone(), sink, cancel)
            .map_err(|error| ProtocolError::internal(error.to_string()))?;
        let ctx = ctx.for_task_version(record.tool_version.clone());
        ctx.insert(Claimed(live.server.clone()));
        // Only the final answer moves a parked task to this running leg.
        // Polls refresh the record's TTL without changing that timestamp.
        if let Some(sealed) = params.request_state.as_deref() {
            ctx.insert(TaskAnswer {
                request_state: Arc::from(sealed),
                received_at_ms: u64::try_from(record.updated).unwrap_or(u64::MAX) / 1_000,
            });
        }
        live.server.answer_task_call(params, ctx).await
    };
    match call.await {
        Ok(CallToolResponse::Complete(result)) => {
            let value = serde_json::to_value(result).unwrap_or_default();
            done(&Outcome::Result(
                value.as_object().cloned().unwrap_or_default(),
            ))
        }
        Ok(CallToolResponse::InputRequired(asked)) => parked(record, asked),
        Ok(_) => done(&failed_outcome(&ProtocolError::internal(
            "The tool answered a call that runs as a task with another task.",
        ))),
        Err(error) => done(&failed_outcome(&error)),
    }
}

/// The fields of a leg that ended for good with `outcome`.
fn done(outcome: &Outcome) -> Vec<(&'static str, String)> {
    vec![
        ("state", LegState::Done.as_str().to_owned()),
        ("outcome", store::json_field(Some(outcome))),
    ]
}

/// The fields of a leg that ended by asking for input: each request under
/// a new key that the client answers, with the tool's own key beside it,
/// and the state the next leg resumes from.
fn parked(record: &Record, asked: InputRequiredResult) -> Vec<(&'static str, String)> {
    let requests = asked.input_requests.unwrap_or_default();
    if requests.is_empty() {
        return done(&failed_outcome(&ProtocolError::internal(
            "The tool ended a round of a background task without asking for input.",
        )));
    }
    let mut surfaced = BTreeMap::new();
    let mut tool_keys = BTreeMap::new();
    for (tool_key, request) in requests {
        let key = ids::input_key(&record.id);
        surfaced.insert(
            key.clone(),
            serde_json::to_value(request).unwrap_or_default(),
        );
        tool_keys.insert(key, tool_key);
    }
    vec![
        ("state", LegState::Parked.as_str().to_owned()),
        ("requests", store::json_field(Some(&surfaced))),
        ("keys", store::json_field(Some(&tool_keys))),
        ("answers", String::new()),
        ("request_state", asked.request_state.unwrap_or_default()),
    ]
}

/// Writes how leg `leg` ended, while it is still the task's running leg.
async fn finish(
    live: &Live,
    record: &str,
    leg: u64,
    fields: Vec<(&'static str, String)>,
) -> Result<(), ProtocolError> {
    let decide = |current: &Record| is_running(current, leg).then(|| fields.clone());
    live.store.change(record, decide).await?;
    Ok(())
}

/// A reader may observe a terminal execution after reading a running
/// record. The same leg check as a worker keeps a concurrent result,
/// cancellation, or newer leg intact.
pub(crate) async fn interrupt(live: &Live, record: &Record) -> Result<(), ProtocolError> {
    let error = failed_outcome(&ProtocolError::internal(INTERRUPTED));
    finish(live, &record.key, record.leg, done(&error)).await
}

/// Where a leg's progress goes: its message becomes the task's status
/// message, as Python `FastMCP` reports docket's progress.
struct Sink {
    progress: Progress,
    ttl: Duration,
}

impl ContextSink for Sink {
    async fn progress(&self, _: f64, _: Option<f64>, message: Option<String>) {
        if let Some(message) = message {
            let _ = self.progress.set_message(Some(&message)).await;
        }
    }

    /// Each input round gets the task TTL when signed. Polling refreshes
    /// the record, but the signed deadline stays fixed.
    fn request_state_ttl(&self) -> Option<Duration> {
        Some(self.ttl)
    }
}
