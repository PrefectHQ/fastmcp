use std::time::{Duration, SystemTime};

use fastmcp::protocol::JsonObject;
use rstest::rstest;
use serde_json::json;

use super::MemoryLog;
use crate::log::{EventLog, Record};

fn record(n: u64) -> Record {
    let data: JsonObject = serde_json::from_value(json!({ "n": n })).unwrap();
    Record {
        id: format!("e{n}"),
        timestamp: SystemTime::UNIX_EPOCH,
        data,
        meta: None,
    }
}

async fn log_of(count: u64, max: usize) -> (MemoryLog, String) {
    let log = MemoryLog::new(max);
    let start = log.head("t").await.unwrap();
    for n in 0..count {
        log.append("t", record(n)).await.unwrap();
    }
    (log, start)
}

fn ids(read: &crate::LogRead) -> Vec<String> {
    read.entries.iter().map(|e| e.record.id.clone()).collect()
}

#[tokio::test]
async fn a_read_returns_the_records_after_the_cursor_in_order() {
    let (log, start) = log_of(3, 10).await;

    let read = log.read("t", &start, 10).await.unwrap();

    assert_eq!(
        (
            ids(&read),
            read.truncated,
            read.more,
            read.cursor == log.head("t").await.unwrap()
        ),
        (
            vec!["e0".to_owned(), "e1".to_owned(), "e2".to_owned()],
            false,
            false,
            true
        )
    );
}

#[tokio::test]
async fn a_read_stops_at_its_count_and_resumes_from_the_last_entry() {
    let (log, start) = log_of(3, 10).await;

    let first = log.read("t", &start, 2).await.unwrap();
    let second = log.read("t", &first.cursor, 2).await.unwrap();

    assert_eq!(
        (ids(&first), first.more, ids(&second), second.more),
        (
            vec!["e0".to_owned(), "e1".to_owned()],
            true,
            vec!["e2".to_owned()],
            false
        )
    );
}

#[tokio::test]
async fn the_buffer_keeps_the_newest_records_and_reports_the_gap() {
    let (log, start) = log_of(5, 2).await;

    let read = log.read("t", &start, 10).await.unwrap();

    assert_eq!(
        (ids(&read), read.truncated),
        (vec!["e3".to_owned(), "e4".to_owned()], true)
    );
}

#[rstest]
#[case::another_process("abc-0")]
#[case::garbage("garbage")]
#[tokio::test]
async fn a_foreign_cursor_replays_the_buffer_as_a_gap(#[case] cursor: &str) {
    let (log, _) = log_of(2, 10).await;

    let read = log.read("t", cursor, 10).await.unwrap();

    assert_eq!((read.entries.len(), read.truncated), (2, true));
}

#[tokio::test]
async fn a_cursor_ahead_of_the_log_reads_nothing_as_a_gap() {
    let (log, start) = log_of(1, 10).await;
    let ahead = start.replace("-0", "-9");

    let read = log.read("t", &ahead, 10).await.unwrap();

    assert_eq!(
        (read.entries.len(), read.truncated, read.cursor),
        (0, true, log.head("t").await.unwrap())
    );
}

#[tokio::test(start_paused = true)]
async fn a_wait_returns_at_once_when_the_cursor_is_behind() {
    let (log, start) = log_of(1, 10).await;

    let arrived = log.wait("t", Some(&start), Duration::from_secs(60)).await;

    assert!(arrived.unwrap());
}

#[tokio::test(start_paused = true)]
async fn a_wait_at_the_head_times_out() {
    let (log, _) = log_of(1, 10).await;
    let head = log.head("t").await.unwrap();

    let arrived = log.wait("t", Some(&head), Duration::from_secs(1)).await;

    assert!(!arrived.unwrap());
}

#[tokio::test(start_paused = true)]
async fn a_wait_wakes_on_the_next_append() {
    let (log, _) = log_of(0, 10).await;
    let waiter = log.clone();
    let wait = tokio::spawn(async move { waiter.wait("t", None, Duration::from_secs(60)).await });
    tokio::task::yield_now().await;

    log.append("t", record(1)).await.unwrap();

    assert!(wait.await.unwrap().unwrap());
}

#[tokio::test]
async fn source_positions_are_kept_by_source() {
    let log = MemoryLog::default();

    let before = log.source_position("s").await.unwrap();
    log.save_source_position("s", "p1").await.unwrap();

    assert_eq!(
        (before, log.source_position("s").await.unwrap()),
        (None, Some("p1".to_owned()))
    );
}

#[tokio::test(start_paused = true)]
async fn a_lease_goes_to_one_holder_until_it_lapses() {
    let log = MemoryLog::default();
    let ttl = Duration::from_secs(30);

    let first = log.hold_source("s", "a", ttl).await.unwrap();
    let other = log.hold_source("s", "b", ttl).await.unwrap();
    let renewed = log.hold_source("s", "a", ttl).await.unwrap();
    tokio::time::advance(ttl * 2).await;
    let lapsed = log.hold_source("s", "b", ttl).await.unwrap();

    assert_eq!((first, other, renewed, lapsed), (true, false, true, true));
}

#[test]
fn a_log_keeps_at_least_one_record() {
    assert_eq!(MemoryLog::new(0).max_events, 1);
}
