//! Connecting to a server over Streamable HTTP.

use rmcp::transport::StreamableHttpClientTransport;

use super::{ClientError, ConnectOptions, ConnectTarget, Connection};

/// Connects to the MCP endpoint at an `http://` or `https://` URL.  Any
/// other string is [`ClientError::UnsupportedTarget`].
impl ConnectTarget for &str {
    async fn connect(self, options: ConnectOptions) -> Result<Connection, ClientError> {
        self.to_owned().connect(options).await
    }
}

/// Connects to the MCP endpoint at an `http://` or `https://` URL.  Any
/// other string is [`ClientError::UnsupportedTarget`].
impl ConnectTarget for String {
    async fn connect(self, options: ConnectOptions) -> Result<Connection, ClientError> {
        if !is_http_url(&self) {
            return Err(ClientError::UnsupportedTarget(self));
        }
        let transport = StreamableHttpClientTransport::from_uri(self);
        Connection::over(transport, options).await
    }
}

fn is_http_url(target: &str) -> bool {
    let target = target.to_ascii_lowercase();
    target.starts_with("http://") || target.starts_with("https://")
}
