//! Connecting to a server run as a child process over stdio.

use rmcp::transport::TokioChildProcess;
use tokio::process::Command;

use super::{ClientError, ConnectOptions, ConnectTarget, Connection};

/// Runs the command as a child process and speaks MCP over its standard
/// input and output.  Its standard error is inherited.
/// [`Client::close`](super::Client::close) closes the child's standard
/// input and waits for it to exit.
impl ConnectTarget for Command {
    async fn connect(self, options: ConnectOptions) -> Result<Connection, ClientError> {
        let transport = TokioChildProcess::new(self)?;
        Connection::over(transport, options).await
    }
}
