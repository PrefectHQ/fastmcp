//! Python `FastMCP` still judges the golden auth vectors the way the
//! committed files say, so the tests that replay them in Rust check against
//! the current Python behavior.  The Python side is
//! `interop/jwt_vectors.py check`, run with `uv run --script`, which
//! installs the `fastmcp` version pinned in the script.  The test is
//! ignored because it needs uv and network access; `just interop` runs it.

use std::{process::Stdio, time::Duration};

use tokio::process::Command;

const ROOT: &str = concat!(env!("CARGO_MANIFEST_DIR"), "/../..");

#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn python_still_judges_the_golden_vectors_the_same_way() {
    let script = format!("{ROOT}/interop/jwt_vectors.py");
    let golden = format!("{ROOT}/crates/fastmcp-sdk-auth/tests/golden");
    let mut command = Command::new("uv");
    command
        .args(["run", "--quiet", "--script", &script, "check", &golden])
        .stderr(Stdio::inherit())
        .kill_on_drop(true);

    // The first run downloads Python's fastmcp.
    let status = tokio::time::timeout(Duration::from_secs(300), command.status()).await;

    assert!(
        matches!(status, Ok(Ok(status)) if status.success()),
        "{status:?}"
    );
}
