//! The Rust side of the cross-language conformance suite: `serve` runs the
//! fixture server, and `drive` runs the client.  The contract both follow is
//! in `conformance/docs/agent.md` at the repository root.

mod drive;
mod fixture;

use std::error::Error;

use fastmcp::transport::HttpConfig;

#[tokio::main]
async fn main() -> Result<(), Box<dyn Error>> {
    tracing_subscriber::fmt()
        .with_writer(std::io::stderr)
        .with_ansi(false)
        .with_max_level(tracing::Level::WARN)
        .init();
    let mut args = std::env::args().skip(1);
    match args.next().as_deref() {
        Some("serve") => serve(args).await,
        Some("drive") => drive::drive().await,
        _ => Err("usage: conformance-agent serve [--port PORT] [--auth] | drive".into()),
    }
}

/// Serves HTTP on the port given, or stdio without one.
async fn serve(mut args: impl Iterator<Item = String>) -> Result<(), Box<dyn Error>> {
    let mut port = None;
    let mut auth = false;
    while let Some(arg) = args.next() {
        match arg.as_str() {
            "--port" => port = Some(args.next().ok_or("--port needs a value")?.parse()?),
            "--auth" => auth = true,
            _ => return Err(format!("unknown option {arg}").into()),
        }
    }
    let server = fixture::server(auth)?;
    match port {
        Some(port) => {
            let config = HttpConfig::default().host("127.0.0.1").port(port);
            server.run_http(config).await?;
        }
        None => server.run_stdio().await?,
    }
    Ok(())
}
