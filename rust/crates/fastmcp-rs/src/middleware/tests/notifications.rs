//! Notifications run through `on_message` and `on_notification`.

use std::time::Duration;

use rmcp::model::{
    CancelledNotificationParam, ClientNotification, CustomNotification, Notification,
    NotificationNoParam, NumberOrString, ProgressNotificationParam, ProgressToken, RequestId,
};
use rstest::rstest;
use serde_json::json;
use tokio::sync::mpsc;

use super::Defaults;
use crate::{
    FastMCP,
    client::Client,
    middleware::{Message, MessageNext, Middleware, Reply, RequestError},
    server::logs::Logs,
};

/// Sends the method and params of each notification it sees.
struct Notified(mpsc::UnboundedSender<String>);

impl Middleware for Notified {
    async fn on_notification(
        &self,
        message: Message,
        next: MessageNext,
    ) -> Result<Reply, RequestError> {
        let seen = format!(
            "{} {:?} {}",
            message.method(),
            message.params(),
            message.is_notification()
        );
        self.0.send(seen).unwrap();
        next.run(message).await
    }
}

fn cancelled() -> ClientNotification {
    let params = CancelledNotificationParam::new(Some(RequestId::Number(7)), None);
    ClientNotification::CancelledNotification(Notification::new(params))
}

fn progress() -> ClientNotification {
    let token = ProgressToken(NumberOrString::Number(1));
    let params = ProgressNotificationParam::new(token, 0.5);
    ClientNotification::ProgressNotification(Notification::new(params))
}

fn initialized() -> ClientNotification {
    ClientNotification::InitializedNotification(NotificationNoParam::default())
}

fn roots() -> ClientNotification {
    ClientNotification::RootsListChangedNotification(NotificationNoParam::default())
}

fn custom() -> ClientNotification {
    let custom = CustomNotification::new("x/ping", Some(json!({ "k": 1 })));
    ClientNotification::CustomNotification(custom)
}

#[rstest]
#[case::cancelled(
    cancelled,
    r#"notifications/cancelled Some(Object {"requestId": Number(7)}) true"#
)]
#[case::progress(progress, r#"notifications/progress Some(Object {"progress": Number(0.5), "progressToken": Number(1)}) true"#)]
#[case::initialized(initialized, "notifications/initialized None true")]
#[case::roots(roots, "notifications/roots/list_changed None true")]
#[case::custom(custom, r#"x/ping Some(Object {"k": Number(1)}) true"#)]
#[tokio::test]
async fn each_notification_runs_through_the_middleware(
    #[case] notification: fn() -> ClientNotification,
    #[case] seen: &str,
) {
    let (tx, mut rx) = mpsc::unbounded_channel();
    let mcp = FastMCP::new("s")
        .middleware(Defaults)
        .middleware(Notified(tx));
    let client = Client::connect(&mcp).await.unwrap();

    // rmcp drops a notification that comes before the first request that
    // is not discovery.
    client.list_tools().await.unwrap();
    client
        .peer()
        .send_notification(notification())
        .await
        .unwrap();
    let received = tokio::time::timeout(Duration::from_secs(10), rx.recv()).await;
    client.close().await.unwrap();

    assert_eq!(received.unwrap().as_deref(), Some(seen));
}

/// Fails, or panics, on every notification.
struct Breaks(bool);

impl Middleware for Breaks {
    async fn on_notification(&self, _: Message, _: MessageNext) -> Result<Reply, RequestError> {
        tokio::task::yield_now().await;
        assert!(self.0, "the middleware failed");
        Err(RequestError::new("refused"))
    }
}

#[rstest]
#[case::error(true, "a middleware failed on a notification")]
#[case::panic(false, "a middleware panicked on a notification")]
#[tokio::test]
async fn a_failing_notification_hook_is_logged(#[case] errors: bool, #[case] log: &str) {
    let (logs, _guard) = Logs::capture();
    let mcp = FastMCP::new("s").middleware(Breaks(errors));
    let handler = crate::server::handler::Handler::new(mcp.freeze(false).unwrap());

    handler.notify("x/ping", None).await;

    assert_eq!(logs.messages(), [log]);
}
