//! Connecting to a server run as a child process over stdio.

use std::process::Stdio;

use rmcp::transport::TokioChildProcess;
use tokio::process::Command;

use super::{ClientError, ConnectOptions, ConnectTarget, Connection};

/// Runs the command as a child process and speaks MCP over its standard
/// input and output.  Its standard error goes where
/// [`ClientBuilder::stderr`](super::ClientBuilder::stderr) says, and is
/// inherited by default; the command's own standard error setting is
/// replaced.  [`Client::close`](super::Client::close) closes the child's
/// standard input and waits for it to exit, and the child is killed if the
/// client is dropped instead, even after the runtime has shut down.
impl ConnectTarget for Command {
    async fn connect(self, mut options: ConnectOptions) -> Result<Connection, ClientError> {
        let stderr = options.stderr.take().unwrap_or_else(Stdio::inherit);
        let (transport, _) = TokioChildProcess::builder(killed_on_drop(self))
            .stderr(stderr)
            .spawn()?;
        Connection::over(transport, options).await
    }
}

/// The same as for [`tokio::process::Command`].
impl ConnectTarget for std::process::Command {
    async fn connect(self, options: ConnectOptions) -> Result<Connection, ClientError> {
        Command::from(self).connect(options).await
    }
}

/// `command`, set to kill the child when its handle is dropped.  rmcp kills
/// the child from a spawned task, which never runs once the runtime has
/// shut down; tokio's `kill_on_drop` kills it as the handle is dropped.
fn killed_on_drop(mut command: Command) -> Command {
    command.kill_on_drop(true);
    command
}

#[cfg(test)]
mod tests {
    use tokio::process::Command;

    use super::killed_on_drop;

    #[test]
    fn the_child_is_killed_when_its_handle_is_dropped() {
        assert!(killed_on_drop(Command::new("true")).get_kill_on_drop());
    }
}
