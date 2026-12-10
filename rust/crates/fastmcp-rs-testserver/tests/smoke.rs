//! Runs the testserver binary as a subprocess.

use std::process::Command;

#[test]
fn binary_exits_cleanly() {
    let status = Command::new(env!("CARGO_BIN_EXE_fastmcp-rs-testserver"))
        .status()
        .unwrap();

    assert!(status.success());
}
