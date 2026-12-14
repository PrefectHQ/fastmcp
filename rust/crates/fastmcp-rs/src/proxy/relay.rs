//! Backend notifications arrive independently of the response.
#![expect(deprecated, reason = "logging remains supported for 2026-07-28")]

use crate::{Context, protocol as p};
use std::sync::{Mutex, MutexGuard};
use tokio::sync::broadcast;

#[derive(Clone)]
enum Event {
    Progress(p::ProgressNotificationParam),
    Log(p::LoggingMessageNotificationParam),
}

#[derive(Default)]
pub(crate) struct Relay(Mutex<Option<broadcast::Sender<Event>>>);

impl Relay {
    fn channel(&self) -> MutexGuard<'_, Option<broadcast::Sender<Event>>> {
        self.0
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    // Subscribe before sending, since a fast server may report progress
    // before rmcp gives us a request handle. Slow front clients can miss
    // notifications but cannot stall the backend's reader.
    pub(super) fn listen(&self) -> Events {
        Events(
            self.channel()
                .get_or_insert_with(|| broadcast::Sender::new(64))
                .subscribe(),
        )
    }

    pub(crate) fn progress(&self, params: &p::ProgressNotificationParam) {
        if let Some(channel) = &*self.channel() {
            let _ = channel.send(Event::Progress(params.clone()));
        }
    }

    pub(crate) fn log(&self, params: &p::LoggingMessageNotificationParam) {
        // Logs have no token. Hold the lock until the send, so no request
        // can subscribe between counting the listeners and publishing.
        if let Some(channel) = &*self.channel()
            && channel.receiver_count() == 1
        {
            let _ = channel.send(Event::Log(params.clone()));
        }
    }
}

pub(super) struct Events(broadcast::Receiver<Event>);

impl Events {
    pub(super) async fn relay(&mut self, ctx: &Context, token: &p::ProgressToken) {
        use broadcast::error::RecvError;
        loop {
            match self.0.recv().await {
                Err(RecvError::Closed) => break,
                Ok(Event::Progress(p)) if &p.progress_token == token => {
                    ctx.report_progress(p.progress, p.total, p.message.as_deref())
                        .await;
                }
                Ok(Event::Progress(_)) | Err(RecvError::Lagged(_)) => {}
                Ok(Event::Log(message)) => ctx.forward_log(message).await,
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::p;
    use crate::{FastMCP, client::Client, proxy::Cache};

    #[tokio::test]
    async fn a_refresh_cannot_send_logs_to_a_concurrent_request() {
        let backend = FastMCP::new("logs");
        let client = Client::connect(&backend).await.unwrap();
        {
            let relay = &client.connection().handlers.relay;
            let mut other = relay.listen();
            let mut refresh = std::pin::pin!(Cache::<p::Tool>::load(&client, None));
            assert!(futures::poll!(&mut refresh).is_pending());
            relay.log(&p::LoggingMessageNotificationParam::new(
                p::LoggingLevel::Info,
                serde_json::json!("private"),
            ));
            refresh.await.unwrap();
            assert!(other.0.try_recv().is_err());
        }
        client.close().await.unwrap();
    }
}
