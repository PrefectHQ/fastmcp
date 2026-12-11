//! The request body limit and the shutdown timeout.

#[cfg(feature = "http-client")]
use std::{sync::Arc, time::Duration};

use axum::http::StatusCode;
use tokio::net::TcpListener;
#[cfg(feature = "http-client")]
use tokio::sync::{Notify, mpsc, oneshot};

#[cfg(feature = "http-client")]
use super::{Numbers, calling};
use super::{list_tools_body, server};
use crate::transport::HttpConfig;
#[cfg(feature = "http-client")]
use crate::{Context, server::logs::Logs, tools::Tool};

#[test]
fn the_default_limit_is_4_mib() {
    assert_eq!(
        HttpConfig::default().max_request_body_bytes,
        4 * 1024 * 1024
    );
}

#[tokio::test]
async fn the_endpoint_refuses_a_body_over_the_limit() {
    let config = HttpConfig::default().max_request_body_bytes(16);
    let service = server().http_service_with(&config).unwrap();
    let request = super::list_tools("localhost", None);
    assert!(list_tools_body().to_string().len() > 16);

    let (status, _) = super::send(service, request).await;

    assert_eq!(status, StatusCode::PAYLOAD_TOO_LARGE);
}

#[tokio::test]
async fn the_endpoint_reads_a_body_within_the_limit() {
    let size = list_tools_body().to_string().len();
    let config = HttpConfig::default().max_request_body_bytes(size);
    let service = server().http_service_with(&config).unwrap();

    let (status, _) = super::send(service, super::list_tools("localhost", None)).await;

    assert_eq!(status, StatusCode::OK);
}

#[cfg(feature = "http-client")]
#[tokio::test]
async fn serve_http_gives_up_on_a_handler_that_never_finishes() {
    let (logs, _guard) = Logs::capture();
    let (started, mut waiting) = mpsc::unbounded_channel();
    let stuck = Tool::new("stuck", move |_: Context, _: Numbers| {
        let started = started.clone();
        async move {
            started.send(()).unwrap();
            std::future::pending::<()>().await;
        }
    });
    let mcp = server().tool(stuck);
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("http://{}/mcp", listener.local_addr().unwrap());
    let config = HttpConfig::default().shutdown_timeout(Duration::from_millis(50));
    let (stop, stopped) = oneshot::channel::<()>();
    let serving = tokio::spawn(async move {
        let shutdown = async move { drop(stopped.await) };
        mcp.serve_http(listener, config, shutdown).await
    });
    let call = calling(&url, "stuck").await;

    waiting.recv().await.unwrap();
    stop.send(()).unwrap();
    let served = serving.await.unwrap();

    assert!(served.is_ok(), "{served:?}");
    assert!(
        logs.messages()
            .contains(&"requests were still in flight at the shutdown timeout".to_owned()),
        "{:?}",
        logs.messages()
    );
    call.abort();
}

/// Tells `dropped` when the future that owns it is dropped.
#[cfg(feature = "http-client")]
struct DropSignal(Arc<Notify>);

#[cfg(feature = "http-client")]
impl Drop for DropSignal {
    fn drop(&mut self) {
        self.0.notify_one();
    }
}

#[cfg(feature = "http-client")]
#[tokio::test]
async fn serve_http_drops_the_handlers_it_gave_up_on() {
    let dropped = Arc::new(Notify::new());
    let (started, mut waiting) = mpsc::unbounded_channel();
    let tool_dropped = Arc::clone(&dropped);
    let stuck = Tool::new("stuck", move |_: Context, _: Numbers| {
        let (started, signal) = (started.clone(), DropSignal(Arc::clone(&tool_dropped)));
        async move {
            started.send(()).unwrap();
            let _signal = signal;
            std::future::pending::<()>().await;
        }
    });
    let mcp = server().tool(stuck);
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("http://{}/mcp", listener.local_addr().unwrap());
    let config = HttpConfig::default().shutdown_timeout(Duration::from_millis(50));
    let (stop, stopped) = oneshot::channel::<()>();
    let serving = tokio::spawn(async move {
        let shutdown = async move { drop(stopped.await) };
        mcp.serve_http(listener, config, shutdown).await
    });
    let call = calling(&url, "stuck").await;

    waiting.recv().await.unwrap();
    stop.send(()).unwrap();
    serving.await.unwrap().unwrap();

    let gone = tokio::time::timeout(Duration::from_secs(10), dropped.notified()).await;
    assert!(gone.is_ok(), "the handler is still running");
    call.abort();
}

#[tokio::test]
async fn the_abortable_listener_reports_the_address_it_is_bound_to() {
    use axum::serve::Listener;
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let address = listener.local_addr().unwrap();

    let abortable = super::super::abort::AbortableListener::new(
        listener,
        tokio_util::sync::CancellationToken::new(),
    );

    assert_eq!(abortable.local_addr().unwrap(), address);
}
