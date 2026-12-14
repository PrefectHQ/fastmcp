//! A Python client drives the conformance server's task tools over stdio.

use std::{process::Stdio, time::Duration};

use serde_json::{Value, json};
use tokio::process::Command;

#[tokio::test]
#[ignore = "needs uv and the Python packages pinned in interop/tasks_python_client.py"]
async fn python_can_answer_cancel_and_read_a_failed_task() {
    let mut peer = Command::new("uv");
    peer.args([
        "run",
        "--script",
        "../interop/tasks_python_client.py",
        env!("CARGO_BIN_EXE_server"),
    ])
    .stderr(Stdio::inherit())
    .kill_on_drop(true);
    let output = tokio::time::timeout(Duration::from_secs(90), peer.output())
        .await
        .unwrap()
        .unwrap();
    assert!(
        output.status.success(),
        "Python exited with {}",
        output.status
    );
    let seen: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(
        seen,
        json!({
            "answer": "Deleted notes.txt: yes",
            "cancel": "cancelled",
            "failure": [-32603, "Protocol-level failure for testing"],
            "result": "Computed sum after 0 seconds",
        })
    );
}
