//! The roots the client offers a server that asks for them.

#![expect(
    deprecated,
    reason = "2026-07-28 deprecates roots, which fastmcp still offers"
)]

use std::sync::{Arc, Mutex, PoisonError};

use super::{Client, ClientBuilder, ClientError};
use crate::protocol::Root;

/// The client's roots.  A clone shares the same list, so the client's
/// callback and [`Client::add_roots`] see one set of roots.
#[derive(Clone, Debug, Default)]
pub(crate) struct Roots {
    declared: bool,
    /// The first root [`ClientBuilder::roots`] refused, which fails connect.
    invalid: Option<String>,
    list: Arc<Mutex<Vec<Root>>>,
}

impl Roots {
    /// Whether the client declares the roots capability.
    pub(crate) fn declared(&self) -> bool {
        self.declared
    }

    /// The roots as they are now.
    pub(crate) fn current(&self) -> Vec<Root> {
        self.lock().clone()
    }

    /// The reason [`ClientBuilder::roots`] refused a root, if it did.
    pub(crate) fn invalid(&self) -> Option<&str> {
        self.invalid.as_deref()
    }

    /// Adds the roots, or none of them when any is not a `file://` URI, as
    /// the protocol requires.
    fn add(&self, roots: impl IntoIterator<Item = Root>) -> Result<(), String> {
        let roots: Vec<Root> = roots.into_iter().collect();
        if let Some(root) = roots.iter().find(|root| !is_file_uri(&root.uri)) {
            return Err(format!("the root {:?} is not a file:// URI", root.uri));
        }
        let mut list = self.lock();
        for root in roots {
            match list.iter_mut().find(|held| held.uri == root.uri) {
                Some(held) => *held = root,
                None => list.push(root),
            }
        }
        Ok(())
    }

    fn remove(&self, uris: &[&str]) {
        self.lock()
            .retain(|root| !uris.contains(&root.uri.as_str()));
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, Vec<Root>> {
        // A panic while the list is held cannot leave it half changed, so
        // a poisoned lock is still safe to use.
        self.list.lock().unwrap_or_else(PoisonError::into_inner)
    }
}

fn is_file_uri(uri: &str) -> bool {
    uri.get(..7)
        .is_some_and(|scheme| scheme.eq_ignore_ascii_case("file://"))
}

impl ClientBuilder {
    /// Offers `roots` to a server that asks for them, and declares the roots
    /// capability, even when `roots` is empty.  Call it again to offer more.
    /// The protocol requires each root to be a `file://` URI;
    /// [`connect`](Self::connect) returns [`ClientError::Config`] for the
    /// first call that gave another kind.
    ///
    /// Protocol version 2026-07-28 has no roots list-changed notification
    /// and the client declares none: a server asks for the roots in each
    /// request that needs them, so a change takes effect on the server's
    /// next request.  Change the roots after connecting with
    /// [`Client::add_roots`] and [`Client::remove_roots`].
    #[must_use]
    pub fn roots(mut self, roots: impl IntoIterator<Item = Root>) -> Self {
        self.handlers.roots.declared = true;
        if let Err(message) = self.handlers.roots.add(roots) {
            self.handlers.roots.invalid.get_or_insert(message);
        }
        self
    }
}

impl Client {
    /// Adds `roots` to those the client offers, or replaces the roots that
    /// have the same URIs.  The server sees the change the next time it
    /// asks; nothing is sent now.  A server asks only when the client was
    /// built with [`ClientBuilder::roots`], which declares the capability.
    ///
    /// # Errors
    ///
    /// Returns [`ClientError::Config`], and adds none of the roots, when one
    /// is not a `file://` URI.
    pub fn add_roots(&self, roots: impl IntoIterator<Item = Root>) -> Result<(), ClientError> {
        self.connection
            .roots()
            .add(roots)
            .map_err(ClientError::Config)
    }

    /// Removes the roots with these URIs.  As with
    /// [`add_roots`](Self::add_roots), the server sees the change the next
    /// time it asks.
    pub fn remove_roots(&self, uris: &[&str]) {
        self.connection.roots().remove(uris);
    }
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde_json::json;

    use super::{Root, Roots};
    use crate::client::{
        Client,
        probe::{self, Probe},
    };

    fn uris(roots: &Roots) -> Vec<String> {
        roots.current().into_iter().map(|root| root.uri).collect()
    }

    #[test]
    fn adding_a_root_with_a_known_uri_replaces_it() {
        let roots = Roots::default();
        roots
            .add([
                Root::new("file:///a").with_name("old"),
                Root::new("file:///b"),
            ])
            .unwrap();

        roots
            .add([Root::new("file:///a").with_name("new")])
            .unwrap();

        let names: Vec<_> = roots.current().into_iter().map(|r| r.name).collect();
        assert_eq!(
            (uris(&roots), names),
            (
                vec!["file:///a".to_owned(), "file:///b".to_owned()],
                vec![Some("new".to_owned()), None]
            )
        );
    }

    #[test]
    fn removing_roots_leaves_the_others() {
        let roots = Roots::default();
        roots
            .add([Root::new("file:///a"), Root::new("file:///b")])
            .unwrap();

        roots.remove(&["file:///a", "file:///unknown"]);

        assert_eq!(uris(&roots), ["file:///b"]);
    }

    #[rstest]
    #[case::a_web_page("https://example.com/")]
    #[case::a_relative_path("project")]
    #[case::the_scheme_in_the_wrong_place("/work/file://a")]
    #[tokio::test]
    async fn a_root_that_is_not_a_file_uri_fails_connect(#[case] uri: &str) {
        let builder = Client::builder().roots([Root::new("file:///ok"), Root::new(uri)]);

        let error = probe::connect(Probe::tools_only(), builder)
            .await
            .0
            .unwrap_err();

        assert_eq!(
            error.to_string(),
            format!("invalid client settings: the root {uri:?} is not a file:// URI")
        );
    }

    #[tokio::test]
    async fn the_first_invalid_root_is_the_one_reported() {
        let builder = Client::builder()
            .roots([Root::new("one://a")])
            .roots([Root::new("two://b")]);

        let error = probe::connect(Probe::tools_only(), builder)
            .await
            .0
            .unwrap_err();

        assert!(error.to_string().contains("one://a"), "{error}");
    }

    #[tokio::test]
    async fn a_file_scheme_in_any_case_is_accepted() {
        let client = connected(Client::builder().roots([Root::new("FILE:///work")])).await;

        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn add_roots_refuses_a_root_that_is_not_a_file_uri_and_adds_none() {
        let client = connected(Client::builder().roots([])).await;

        let error = client
            .add_roots([Root::new("file:///fine"), Root::new("ftp://host/x")])
            .unwrap_err();
        let seen = roots_the_server_sees(&client).await;

        assert_eq!(
            (error.to_string(), seen),
            (
                "invalid client settings: the root \"ftp://host/x\" is not a file:// URI"
                    .to_owned(),
                json!([])
            )
        );
        client.close().await.unwrap();
    }

    async fn connected(builder: crate::client::ClientBuilder) -> Client {
        probe::connect(Probe::tools_only(), builder)
            .await
            .0
            .unwrap()
    }

    async fn roots_the_server_sees(client: &Client) -> serde_json::Value {
        let answer = client.call_tool("roots", json!({})).await.unwrap();
        probe::json_of(&answer)["roots"].clone()
    }

    #[tokio::test]
    async fn a_server_asks_for_the_roots_the_client_offers() {
        let root = Root::new("file:///work").with_name("work");
        let client = connected(Client::builder().roots([root])).await;

        let seen = roots_the_server_sees(&client).await;

        assert_eq!(seen, json!([{ "uri": "file:///work", "name": "work" }]));
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn roots_changed_after_connecting_reach_the_next_request() {
        let client = connected(Client::builder().roots([Root::new("file:///a")])).await;

        client.add_roots([Root::new("file:///b")]).unwrap();
        let added = roots_the_server_sees(&client).await;
        client.remove_roots(&["file:///a"]);
        let removed = roots_the_server_sees(&client).await;

        assert_eq!(
            (added, removed),
            (
                json!([{ "uri": "file:///a" }, { "uri": "file:///b" }]),
                json!([{ "uri": "file:///b" }])
            )
        );
        client.close().await.unwrap();
    }
}
