//! Renew a lease and both of its index entries. The store has no
//! transaction across keys, so a failed renewal repairs its own writes.

use std::time::Duration;

use super::{
    BoxError, Subscription, Webhooks, client_index, event_index, subscription_key, timestamp,
};

impl Webhooks {
    pub(in crate::webhooks) async fn renew(
        &self,
        previous: &Subscription,
        next: &Subscription,
        grant: Duration,
    ) -> Result<(), BoxError> {
        let id = &previous.id;
        let event = event_index(&previous.name);
        let client = client_index(&previous.principal);
        let event_until = self.index(&event).await?.get(id).copied();
        let client_until = self.index(&client).await?.get(id).copied();
        let until = timestamp(next.refresh_before);
        self.check_lease(previous).await?;
        let result = async {
            self.add_to_index(&event, id, until).await?;
            self.add_to_index(&client, id, until).await?;
            self.check_lease(previous).await?;
            self.put(&subscription_key(id), next, grant).await
        }
        .await;
        if result.is_err() {
            // A failed client write must not prevent repair of the event
            // index, or the sender might stop before the old lease ends.
            let events = self
                .restore_entry(&event, previous, until, event_until)
                .await;
            let clients = self
                .restore_entry(&client, previous, until, client_until)
                .await;
            events.and(clients)?;
        }
        result
    }

    async fn check_lease(&self, previous: &Subscription) -> Result<(), BoxError> {
        if self.load_subscription(&previous.id).await?.as_ref() != Some(previous) {
            return Err("the webhook subscription changed during renewal".into());
        }
        Ok(())
    }

    /// Leave a newer lease alone and remove the entry if the old lease
    /// expired. Replacing a saved copy of the whole index would drop
    /// subscriptions added by other clients in the meantime.
    async fn restore_entry(
        &self,
        key: &str,
        previous: &Subscription,
        attempted: f64,
        original: Option<f64>,
    ) -> Result<(), BoxError> {
        let id = &previous.id;
        let mut entries = self.index(key).await?;
        if entries.get(id) != Some(&attempted) || original == Some(attempted) {
            return Ok(());
        }
        let deadline = match self.load_subscription(id).await? {
            Some(current) if &current != previous => return Ok(()),
            Some(_) => original.filter(|until| *until > timestamp(self.now())),
            None => None,
        };
        if let Some(deadline) = deadline {
            entries.insert(id.clone(), deadline);
        } else {
            entries.remove(id);
        }
        self.set_index(key, &entries).await
    }
}
