//! `tasks/get`, `tasks/update`, and `tasks/cancel`.

use std::{
    collections::BTreeMap,
    sync::{Arc, Mutex, PoisonError},
};

use fastmcp::{
    Context, ProtocolError,
    extension::Method,
    protocol::{
        DetailedTask, ErrorData, GetTaskResult, JsonObject, Task, TaskAckResult, TaskPayload,
        TaskStatus,
    },
};
use serde::Deserialize;
use serde_json::Value;

use crate::{
    extension::Live,
    ids,
    leg::{self, INTERRUPTED},
    store::{self, LegState, Outcome, Record, Run},
};

type Slot = Arc<Mutex<Option<Arc<Live>>>>;

/// The params of `tasks/get` and `tasks/cancel`.
#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct TaskParams {
    task_id: String,
}

/// The params of `tasks/update`.
#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct UpdateParams {
    task_id: String,
    #[serde(default)]
    input_responses: BTreeMap<String, Value>,
}

/// The extension's three methods, each reading the started extension from
/// `slot`.
pub(crate) fn all(slot: &Slot) -> Vec<Method> {
    let (get_slot, update_slot, cancel_slot) = (slot.clone(), slot.clone(), slot.clone());
    vec![
        Method::new("tasks/get", move |ctx: Context, params: TaskParams| {
            let live = started(&get_slot);
            async move { get(live, &ctx, &params.task_id).await }
        }),
        Method::new("tasks/update", move |ctx: Context, params: UpdateParams| {
            let live = started(&update_slot);
            async move { update(live, &ctx, &params.task_id, params.input_responses).await }
        }),
        Method::new("tasks/cancel", move |ctx: Context, params: TaskParams| {
            let live = started(&cancel_slot);
            async move { cancel(live, &ctx, &params.task_id).await }
        }),
    ]
}

fn started(slot: &Slot) -> Option<Arc<Live>> {
    slot.lock().unwrap_or_else(PoisonError::into_inner).clone()
}

/// The one error for a task that does not exist, has expired, or is
/// another caller's, so a caller cannot tell another's task from none, as
/// in Python `FastMCP`.
fn existing<T>(value: Option<T>, id: &str) -> Result<T, ProtocolError> {
    value.ok_or_else(|| ProtocolError::invalid_params(format!("Task {id} not found")))
}

/// The task `id` that `ctx`'s caller made.  rmcp has already refused a
/// request from a client that did not declare the tasks extension, and one
/// whose `Mcp-Name` header names another task.
async fn lookup(live: &Live, ctx: &Context, id: &str) -> Result<Record, ProtocolError> {
    let key = live.store.record_key(&ids::keyspace(ctx), id);
    let record = existing(live.store.read(&key).await?, id)?;
    // A question, progress message or failure can disclose as much as the
    // final result. Check the current caller before exposing a payload
    // or accepting answers that resume the task as the original caller.
    let pinned = ctx.clone().for_task_version(record.tool_version.clone());
    if ctx
        .server()
        .find_tool(&record.name, &pinned)
        .await
        .is_none()
    {
        return Err(ProtocolError::internal(format!(
            "Component not found for task: tool:{}",
            record.name
        )));
    }
    Ok(record)
}

/// Answers `tasks/get` with the task, with its result inline once it has
/// completed, its error once it failed, and its input requests while it
/// waits for input.
async fn get(
    live: Option<Arc<Live>>,
    ctx: &Context,
    id: &str,
) -> Result<GetTaskResult, ProtocolError> {
    let live = existing(live, id)?;
    let record = lookup(&live, ctx, id).await?;
    let (record, execution) = reconcile(&live, record).await?;
    let mut updated = record.updated;
    let (payload, message) = if record.cancelled {
        (TaskPayload::Cancelled, None)
    } else {
        match (record.state, &record.outcome) {
            (LegState::Parked, _) => {
                let requests = serde_json::to_value(&record.requests).unwrap_or_default();
                let input_requests = serde_json::from_value(requests).unwrap_or_default();
                (TaskPayload::InputRequired { input_requests }, None)
            }
            (LegState::Done, Some(Outcome::Result(result))) => (
                TaskPayload::Completed {
                    result: result.clone(),
                },
                None,
            ),
            (LegState::Done, outcome) => failed(outcome.as_ref()),
            (LegState::Running, _) => running(execution, &mut updated).await?,
        }
    };
    let mut task = Task::new(
        id,
        TaskStatus::Working,
        ids::iso(record.created),
        ids::iso(updated),
    )
    .with_ttl_ms(u64::try_from(live.store.ttl.as_millis()).unwrap_or(u64::MAX))
    .with_poll_interval_ms(record.poll_ms);
    task.status_message = message;
    Ok(GetTaskResult::new(DetailedTask::new(task, payload)))
}

/// The payload and status message of a task that failed with `outcome`.
fn failed(outcome: Option<&Outcome>) -> (TaskPayload, Option<String>) {
    let error = match outcome {
        Some(Outcome::Error(error)) => error.clone(),
        _ => internal(INTERRUPTED),
    };
    let message = error
        .get("message")
        .and_then(Value::as_str)
        .map(str::to_owned);
    (TaskPayload::Failed { error }, message)
}

fn internal(message: &str) -> JsonObject {
    let error = ErrorData::from(ProtocolError::internal(message));
    serde_json::to_value(error)
        .ok()
        .and_then(|value| value.as_object().cloned())
        .unwrap_or_default()
}

/// The client receives its ID after the first enqueue, but an update
/// commits the next leg while the client can still poll. Give that
/// enqueue a grace period. Reads refresh the TTL but never move this
/// deadline. A missing run may already have performed side effects,
/// so fail it instead of submitting the tool a second time.
async fn reconcile(
    live: &Live,
    record: Record,
) -> Result<(Record, Option<docket::Execution>), ProtocolError> {
    if record.cancelled || record.state != LegState::Running {
        return Ok((record, None));
    }
    match live.store.run(&record.leg_key()).await? {
        Run::Active(run) => Ok((record, Some(run))),
        Run::Missing if record.leg > 1 && store::submitting(record.updated) => Ok((record, None)),
        Run::Missing | Run::Terminal => {
            leg::interrupt(live, &record).await?;
            let current = existing(live.store.read(&record.key).await?, &record.id)?;
            Ok((current, None))
        }
    }
}

async fn running(
    execution: Option<docket::Execution>,
    updated: &mut i64,
) -> Result<(TaskPayload, Option<String>), ProtocolError> {
    let Some(execution) = execution else {
        return Ok((TaskPayload::Working, None));
    };
    let progress = execution.progress().await.map_err(store::store_failed)?;
    if let Some(at) = progress.updated_at {
        *updated = (*updated).max(at.as_unix_micros());
    }
    Ok((TaskPayload::Working, progress.message))
}

/// Answers `tasks/update`: records the answers to the task's outstanding
/// input requests, and once every request has an answer, runs the next
/// leg with them.  Answers to keys the task is not waiting on are ignored,
/// so a repeated update does nothing, as the extension requires.
async fn update(
    live: Option<Arc<Live>>,
    ctx: &Context,
    id: &str,
    responses: BTreeMap<String, Value>,
) -> Result<TaskAckResult, ProtocolError> {
    let live = existing(live, id)?;
    let key = lookup(&live, ctx, id).await?.key;
    let changed = live
        .store
        .change(&key, |record| answer(record, &responses))
        .await?;
    let (record, written) = existing(changed, id)?;
    if written
        && record
            .requests
            .keys()
            .all(|key| responses.contains_key(key))
    {
        leg::enqueue(&live, &record.key, &record.base, record.leg + 1).await?;
    }
    Ok(TaskAckResult::new())
}

/// The fields that record `responses` on a task waiting for input, or
/// `None` when it is not waiting on any of their keys.  The last answer
/// starts the next leg.
fn answer(
    record: &Record,
    responses: &BTreeMap<String, Value>,
) -> Option<Vec<(&'static str, String)>> {
    if record.cancelled || record.state != LegState::Parked {
        return None;
    }
    let (mut requests, mut tool_keys, mut answers) = (
        record.requests.clone(),
        record.tool_keys.clone(),
        record.answers.clone(),
    );
    for (key, response) in responses {
        if let Some(tool_key) = tool_keys.remove(key) {
            requests.remove(key);
            answers.insert(tool_key, response.clone());
        }
    }
    if requests.len() == record.requests.len() {
        return None;
    }
    let mut fields = vec![("answers", store::json_field(Some(&answers)))];
    if requests.is_empty() {
        fields.extend([
            ("leg", (record.leg + 1).to_string()),
            ("state", LegState::Running.as_str().to_owned()),
            ("requests", String::new()),
            ("keys", String::new()),
        ]);
    } else {
        fields.extend([
            ("requests", store::json_field(Some(&requests))),
            ("keys", store::json_field(Some(&tool_keys))),
        ]);
    }
    Some(fields)
}

/// Answers `tasks/cancel`.  A task that has not ended is cancelled: its
/// running leg is cancelled, its input requests are dropped, and
/// `tasks/get` reports it cancelled from now on.  A task that has ended
/// stays as it ended.
async fn cancel(
    live: Option<Arc<Live>>,
    ctx: &Context,
    id: &str,
) -> Result<TaskAckResult, ProtocolError> {
    let live = existing(live, id)?;
    let key = live.store.record_key(&ids::keyspace(ctx), id);
    let record = existing(live.store.read(&key).await?, id)?;
    if reconcile(&live, record).await?.0.state == LegState::Done {
        return Ok(TaskAckResult::new());
    }
    let cancelled = |record: &Record| {
        let fields = vec![
            ("cancelled", "1".to_owned()),
            ("requests", String::new()),
            ("keys", String::new()),
        ];
        (!record.ended()).then_some(fields)
    };
    let changed = live.store.change(&key, cancelled).await?;
    let (record, _) = existing(changed, id)?;
    // Both the task record and Docket's execution can say cancelled
    // before the worker receives its stop signal. Retrying Docket's
    // cancellation publishes that signal again.
    if record.state == LegState::Running {
        live.store
            .docket
            .cancel(&record.leg_key())
            .await
            .map_err(store::store_failed)?;
    }
    Ok(TaskAckResult::new())
}
