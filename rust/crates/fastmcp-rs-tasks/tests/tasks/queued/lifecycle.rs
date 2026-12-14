//! Recovering a task when the store fails and counting work after expiry.

use std::time::Duration;

use redis::AsyncCommands;
use rstest::rstest;
use serde_json::json;

use super::{Queued, harness, queued};

impl Queued {
    fn record(&self, id: &str) -> String {
        format!("{}:fastmcp:task:anon:{id}", self.docket.name())
    }

    async fn wait_for_leg(&self, id: &str, tool: &str) -> docket::Result<serde_json::Value> {
        let key = format!("anon:{id}:tool:{tool}");
        let execution = self.docket.execution(&key).await.unwrap().unwrap();
        tokio::time::timeout(Duration::from_secs(5), execution.result())
            .await
            .unwrap()
    }

    async fn expire(&self, id: &str) {
        let mut redis = self.docket.redis().await.unwrap();
        let _: bool = redis.pexpire(self.record(id), 0).await.unwrap();
    }

    /// A missing state prevents the worker from reading the queued
    /// record. A missing version makes every write of a result lose
    /// the version check, even for a tool that has already run.
    async fn fail(&self, at_finish: bool) -> &str {
        let (id, tool, field, original) = if at_finish {
            (&self.blocker, "block", "version", "1")
        } else {
            (&self.id, "report", "state", "running")
        };
        let key = self.record(id);
        let mut redis = self.docket.redis().await.unwrap();
        let _: usize = redis.hdel(&key, field).await.unwrap();
        self.release.notify_one();
        let result = self.wait_for_leg(id, tool).await;
        let _: usize = redis.hset(&key, field, original).await.unwrap();
        assert!(matches!(result, Err(docket::Error::TaskFailed { .. })));
        id
    }
}

#[rstest]
#[case::read(false)]
#[case::finish(true)]
#[tokio::test]
async fn a_store_failure_fails_the_execution_and_the_task(#[case] at_finish: bool) {
    let job = queued(false).await;
    let id = job.fail(at_finish).await;
    let task = harness::get(&job.client, id).await.unwrap();
    harness::cancel(&job.client, id).await.unwrap();

    assert_eq!(task["status"], "failed");
    assert_eq!(
        task["error"]["message"],
        "The task stopped before it finished."
    );
    assert_eq!(harness::get(&job.client, id).await.unwrap(), task);
}

#[rstest]
#[case::completed("1", "1", "failed")]
#[case::abandoned_enqueue("2", "1", "failed")]
#[case::enqueue_in_progress("2", "9223372036854775807", "working")]
#[tokio::test]
async fn a_running_record_needs_a_live_execution(
    #[case] leg: &str,
    #[case] updated: &str,
    #[case] expected: &str,
) {
    let job = queued(false).await;
    job.release.notify_one();
    job.wait_for_leg(&job.id, "report").await.unwrap();
    let mut redis = job.docket.redis().await.unwrap();
    // Simulate a run without a recorded outcome, or an update that
    // committed a new leg before its caller could submit it to docket.
    let _: usize = redis::cmd("HSET")
        .arg(job.record(&job.id))
        .arg(&[
            "state", "running", "outcome", "", "leg", leg, "updated", updated,
        ])
        .query_async(&mut redis)
        .await
        .unwrap();

    let task = harness::get(&job.client, &job.id).await.unwrap();

    assert_eq!(task["status"], expected);
}

#[rstest]
#[case::queued(false)]
#[case::running(true)]
#[tokio::test]
async fn expired_work_holds_its_slot_until_the_worker_drains_it(#[case] running: bool) {
    let job = queued(false).await;
    let id = if running { &job.blocker } else { &job.id };
    job.expire(id).await;

    let refused = harness::call(&job.client, "report", json!({})).await;
    job.release.notify_one();
    job.wait_for_leg(&job.id, "report").await.unwrap();
    let admitted = harness::call(&job.client, "report", json!({})).await;

    assert_eq!(refused.unwrap_err().0, -32000);
    assert!(admitted.is_ok());
}

#[tokio::test]
async fn a_cancelled_queued_task_releases_its_slot_on_expiry() {
    let job = queued(false).await;
    harness::cancel(&job.client, &job.id).await.unwrap();
    job.expire(&job.id).await;

    let (a, b) = tokio::join!(
        harness::call(&job.client, "report", json!({})),
        harness::call(&job.client, "report", json!({}))
    );
    job.release.notify_one();

    let mut codes = [a, b].map(|result| result.err().map(|(code, _)| code));
    codes.sort();
    assert_eq!(codes, [None, Some(-32000)]);
}

#[tokio::test]
async fn cancelling_an_unreported_failure_preserves_the_failure() {
    let job = queued(false).await;
    job.fail(false).await;

    harness::cancel(&job.client, &job.id).await.unwrap();

    let task = harness::get(&job.client, &job.id).await.unwrap();
    assert_eq!(task["status"], "failed");
}

#[tokio::test]
async fn an_expired_first_execution_cannot_still_be_waiting_for_submission() {
    let job = super::queued_with_ttl(false, Duration::from_millis(950)).await;
    let mut redis = job.docket.redis().await.unwrap();
    let record = job.record(&job.id);
    let run = format!("anon:{}:tool:report", job.id);
    let _: usize = redis.hdel(&record, "state").await.unwrap();

    job.release.notify_one();
    tokio::time::timeout(Duration::from_secs(5), async {
        while job.docket.execution(&run).await.unwrap().is_some() {
            tokio::task::yield_now().await;
        }
    })
    .await
    .unwrap();
    let _: usize = redis.hset(&record, "state", "running").await.unwrap();
    let task = harness::get(&job.client, &job.id).await.unwrap();

    assert_eq!(task["status"], "failed");
}

#[rstest]
#[case::queued(false)]
#[case::running(true)]
#[tokio::test]
async fn a_retry_delivers_a_cancellation_that_only_reached_the_record(#[case] running: bool) {
    let job = queued(false).await;
    let (id, tool) = if running {
        (&job.blocker, "block")
    } else {
        (&job.id, "report")
    };
    let key = format!("anon:{id}:tool:{tool}");
    let execution = job.docket.execution(&key).await.unwrap().unwrap();
    let mut redis = job.docket.redis().await.unwrap();
    // The first request ended between committing the flag and notifying Docket.
    let _: usize = redis.hset(job.record(id), "cancelled", "1").await.unwrap();

    harness::cancel(&job.client, id).await.unwrap();
    let status = execution.status().await.unwrap().unwrap();
    job.release.notify_one();

    assert_eq!(status.state, docket::State::Cancelled);
}

#[tokio::test]
async fn a_retry_stops_a_worker_when_the_first_cancel_did_not_publish() {
    let job = queued(false).await;
    let mut redis = job.docket.redis().await.unwrap();
    let key = format!("anon:{}:tool:block", job.blocker);
    let run = job.docket.execution(&key).await.unwrap().unwrap();
    // Docket 0.7.1 marks its run cancelled before publishing the stop.
    // Simulate losing that connection without waking the blocked tool.
    let _: usize = redis
        .hset(job.record(&job.blocker), "cancelled", "1")
        .await
        .unwrap();
    let _: usize = redis
        .hset(
            format!("{}:runs:{key}", job.docket.name()),
            "state",
            "cancelled",
        )
        .await
        .unwrap();
    assert_eq!(
        run.status().await.unwrap().unwrap().state,
        docket::State::Cancelled
    );

    harness::cancel(&job.client, &job.blocker).await.unwrap();
    // With concurrency one, the next job cannot run until the first
    // handler stops. Its execution status alone cannot tell us that.
    let drained =
        tokio::time::timeout(Duration::from_secs(2), job.wait_for_leg(&job.id, "report")).await;
    job.release.notify_one();

    drained.unwrap().unwrap();
}

#[tokio::test]
async fn a_terminal_record_without_an_outcome_reports_a_failure() {
    let job = queued(false).await;
    job.release.notify_one();
    job.wait_for_leg(&job.id, "report").await.unwrap();
    let mut redis = job.docket.redis().await.unwrap();
    let _: usize = redis.hdel(job.record(&job.id), "outcome").await.unwrap();

    let task = harness::get(&job.client, &job.id).await.unwrap();

    assert_eq!(task["status"], "failed");
    assert_eq!(task["error"]["code"], -32603);
}

#[tokio::test]
async fn an_execution_without_a_state_is_treated_as_missing() {
    let job = queued(false).await;
    let mut redis = job.docket.redis().await.unwrap();
    let key = format!("{}:runs:anon:{}:tool:report", job.docket.name(), job.id);
    let _: usize = redis.hdel(key, "state").await.unwrap();

    let task = harness::get(&job.client, &job.id).await.unwrap();
    job.release.notify_one();

    assert_eq!(task["status"], "failed");
}

#[tokio::test]
async fn the_worker_cannot_overwrite_a_committed_cancellation() {
    let job = queued(false).await;
    let mut redis = job.docket.redis().await.unwrap();
    let _: usize = redis
        .hset(job.record(&job.blocker), "cancelled", "1")
        .await
        .unwrap();

    job.release.notify_one();
    job.wait_for_leg(&job.blocker, "block").await.unwrap();

    let outcome: Option<String> = redis
        .hget(job.record(&job.blocker), "outcome")
        .await
        .unwrap();
    assert_eq!(outcome, None);
    let task = harness::get(&job.client, &job.blocker).await.unwrap();
    assert_eq!(task["status"], "cancelled");
}

#[tokio::test]
async fn an_abandoned_enqueue_releases_the_expired_reservation() {
    let job = queued(false).await;
    let mut redis = job.docket.redis().await.unwrap();
    let slots = format!("{}:fastmcp:task:slots", job.docket.name());
    let _: usize = redis
        .hset(&slots, job.record(&job.id), "1:never-submitted")
        .await
        .unwrap();
    job.expire(&job.id).await;

    let admitted = harness::call(&job.client, "report", json!({})).await;

    assert!(admitted.is_ok(), "{admitted:?}");
    job.release.notify_one();
}

#[rstest]
#[case::no_key("broken")]
#[case::bad_timestamp("never:leg")]
#[tokio::test]
async fn a_corrupt_reservation_cannot_open_a_slot(#[case] invalid: &str) {
    let job = queued(false).await;
    let mut redis = job.docket.redis().await.unwrap();
    let slots = format!("{}:fastmcp:task:slots", job.docket.name());
    let _: usize = redis
        .hset(&slots, job.record(&job.id), invalid)
        .await
        .unwrap();
    job.expire(&job.id).await;

    let error = harness::call(&job.client, "report", json!({}))
        .await
        .unwrap_err();
    job.release.notify_one();

    assert_eq!(
        error,
        (
            -32603,
            "The background task store failed; try again.".to_owned()
        )
    );
}
