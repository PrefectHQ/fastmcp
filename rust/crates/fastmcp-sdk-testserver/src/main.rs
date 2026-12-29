//! A server for tests that need a real process, so that the stdio and HTTP
//! transports and their coverage are exercised end to end.
//!
//! It serves the transport `FASTMCP_TRANSPORT` selects and logs to standard
//! error.  The process must exit normally to write its coverage profile.
//! Over stdio it exits when the client closes standard input.  Over HTTP
//! it exits when the test closes standard input or a signal stops the server.

use std::{io, thread};

use fastmcp::{
    Error,
    transport::{Settings, Transport},
};
use fastmcp_sdk_testserver::server;
use tokio::sync::oneshot;

/// Reads standard input until the test closes it.
async fn stdin_closed() {
    let (sender, receiver) = oneshot::channel();
    // The read can block while a signal stops the server. A detached thread
    // lets the Tokio runtime shut down while the parent still holds stdin open.
    drop(thread::spawn(move || {
        drop(io::copy(&mut io::stdin().lock(), &mut io::sink()));
        let _ = sender.send(());
    }));
    let _ = receiver.await;
}

#[tokio::main]
async fn main() -> Result<(), Error> {
    tracing_subscriber::fmt()
        .with_writer(io::stderr)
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
