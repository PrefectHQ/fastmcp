//! A server for tests that need a real process, so that the stdio and HTTP
//! transports and their coverage are exercised end to end.
//!
//! It serves the transport `FASTMCP_TRANSPORT` selects and logs to standard
//! error.  It always exits normally, because the coverage profile of a
//! process is written only when it exits: over stdio it returns when the
//! client closes standard input, and over HTTP, where standard input
//! carries nothing, it returns when the test closes standard input.

use fastmcp::{
    Error,
    transport::{Settings, Transport},
};
use fastmcp_rs_testserver::server;
use tokio::io::AsyncReadExt;

/// Reads standard input until the test closes it.
async fn stdin_closed() {
    let mut sink = Vec::new();
    drop(tokio::io::stdin().read_to_end(&mut sink).await);
}

#[tokio::main]
async fn main() -> Result<(), Error> {
    tracing_subscriber::fmt()
        .with_writer(std::io::stderr)
        .with_ansi(false)
        .init();
    let mcp = server()?;
    match Settings::from_env()?.transport {
        Transport::Http => tokio::select! {
            served = mcp.run() => served,
            () = stdin_closed() => Ok(()),
        },
        _ => mcp.run().await,
    }
}
