//! How a request passes through a stack of transforms: [`Next`], and the
//! list that each transform makes of the one below it.

use std::{panic::AssertUnwindSafe, sync::Arc};

use futures::{FutureExt, future::BoxFuture};

use super::{Kind, PromptKind, ResourceKind, Served, TemplateKind, ToolKind, Transform};
use crate::{Context, middleware::RequestError};

/// What the layer below every transform answers a lookup with.
pub(crate) type Base<K> = dyn Fn(String, Context) -> BoxFuture<'static, Result<Option<Served<K>>, RequestError>>
    + Send
    + Sync;

/// The layers below a transform, which a [`Transform`]'s lookup asks for
/// the component it maps a name or URI to.  It is Python's `call_next`.
pub struct Next<'a, K: Kind> {
    transforms: &'a [Arc<dyn DynTransform>],
    base: &'a Base<K>,
}

impl<K: Kind> Clone for Next<'_, K> {
    fn clone(&self) -> Self {
        *self
    }
}

impl<K: Kind> Copy for Next<'_, K> {}

impl<K: Kind> std::fmt::Debug for Next<'_, K> {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Next")
            .field("transforms", &self.transforms.len())
            .finish_non_exhaustive()
    }
}

impl<'a, K: Kind> Next<'a, K> {
    pub(crate) fn new(transforms: &'a [Arc<dyn DynTransform>], base: &'a Base<K>) -> Self {
        Self { transforms, base }
    }

    /// The component that the layers below serve as `target`, a name or
    /// URI, or `None` when they serve none.  A request that the component's
    /// handler gets names it `target`, whatever name the client used.
    ///
    /// # Errors
    ///
    /// Returns the error of a transform below, or of a provider's lookup.
    pub fn get<'b>(
        self,
        target: &'b str,
        ctx: &'b Context,
    ) -> BoxFuture<'b, Result<Option<Served<K>>, RequestError>>
    where
        'a: 'b,
    {
        let lower = match self.transforms.split_last() {
            None => (self.base)(target.to_owned(), ctx.clone()),
            Some((top, rest)) => {
                let below = Next::new(rest, self.base);
                guarded(async move { K::get(&**top, target, ctx, below).await })
            }
        };
        async move {
            let found = lower.await?;
            let rules = ctx.server().visibility();
            Ok(found
                .filter(|item| rules.allows_source(K::component(item.definition())))
                .map(|served| served.called_as(target)))
        }
        .boxed()
    }
}

/// `items` as `transforms` list them, each getting what the one before it
/// returned.
pub(crate) async fn listed<K: Kind>(
    transforms: &[Arc<dyn DynTransform>],
    mut items: Vec<Served<K>>,
    ctx: &Context,
) -> Result<Vec<Served<K>>, RequestError> {
    let rules = ctx.listing_visibility();
    items.retain(|item| rules.allows_source(K::component(item.definition())));
    for transform in transforms {
        items = guarded(async { K::list(&**transform, items, ctx).await }).await?;
        items.retain(|item| rules.allows_source(K::component(item.definition())));
    }
    Ok(items)
}

/// `work` with a panic turned into an error, so that a transform that
/// panics fails the request it serves and serves nothing.
fn guarded<'a, T: Send + 'a>(
    work: impl Future<Output = Result<T, RequestError>> + Send + 'a,
) -> BoxFuture<'a, Result<T, RequestError>> {
    AssertUnwindSafe(work)
        .catch_unwind()
        .map(|outcome| {
            outcome.unwrap_or_else(|_| {
                tracing::error!("a transform panicked, so the request fails");
                Err(RequestError::unexpected("a transform panicked".into()))
            })
        })
        .boxed()
}

/// A boxed lookup of one kind.
pub(crate) type Found<'a, K> = BoxFuture<'a, Result<Option<Served<K>>, RequestError>>;
/// A boxed list of one kind.
pub(crate) type Items<'a, K> = BoxFuture<'a, Result<Vec<Served<K>>, RequestError>>;

/// The object-safe form of [`Transform`] that a server stores.
#[doc(hidden)]
pub trait DynTransform: Send + Sync {
    fn project_version(&self, candidate: &mut super::VersionCandidate);
    fn list_tools<'a>(
        &'a self,
        items: Vec<Served<ToolKind>>,
        ctx: &'a Context,
    ) -> Items<'a, ToolKind>;
    fn get_tool<'a>(
        &'a self,
        target: &'a str,
        ctx: &'a Context,
        next: Next<'a, ToolKind>,
    ) -> Found<'a, ToolKind>;
    fn list_resources<'a>(
        &'a self,
        items: Vec<Served<ResourceKind>>,
        ctx: &'a Context,
    ) -> Items<'a, ResourceKind>;
    fn get_resource<'a>(
        &'a self,
        target: &'a str,
        ctx: &'a Context,
        next: Next<'a, ResourceKind>,
    ) -> Found<'a, ResourceKind>;
    fn list_resource_templates<'a>(
        &'a self,
        items: Vec<Served<TemplateKind>>,
        ctx: &'a Context,
    ) -> Items<'a, TemplateKind>;
    fn get_resource_template<'a>(
        &'a self,
        target: &'a str,
        ctx: &'a Context,
        next: Next<'a, TemplateKind>,
    ) -> Found<'a, TemplateKind>;
    fn list_prompts<'a>(
        &'a self,
        items: Vec<Served<PromptKind>>,
        ctx: &'a Context,
    ) -> Items<'a, PromptKind>;
    fn get_prompt<'a>(
        &'a self,
        target: &'a str,
        ctx: &'a Context,
        next: Next<'a, PromptKind>,
    ) -> Found<'a, PromptKind>;
}

impl<T: Transform> DynTransform for T {
    fn project_version(&self, candidate: &mut super::VersionCandidate) {
        Transform::project_version(self, candidate);
    }
    fn list_tools<'a>(
        &'a self,
        items: Vec<Served<ToolKind>>,
        ctx: &'a Context,
    ) -> Items<'a, ToolKind> {
        Transform::list_tools(self, items, ctx).boxed()
    }

    fn get_tool<'a>(
        &'a self,
        target: &'a str,
        ctx: &'a Context,
        next: Next<'a, ToolKind>,
    ) -> Found<'a, ToolKind> {
        Transform::get_tool(self, target, ctx, next).boxed()
    }

    fn list_resources<'a>(
        &'a self,
        items: Vec<Served<ResourceKind>>,
        ctx: &'a Context,
    ) -> Items<'a, ResourceKind> {
        Transform::list_resources(self, items, ctx).boxed()
    }

    fn get_resource<'a>(
        &'a self,
        target: &'a str,
        ctx: &'a Context,
        next: Next<'a, ResourceKind>,
    ) -> Found<'a, ResourceKind> {
        Transform::get_resource(self, target, ctx, next).boxed()
    }

    fn list_resource_templates<'a>(
        &'a self,
        items: Vec<Served<TemplateKind>>,
        ctx: &'a Context,
    ) -> Items<'a, TemplateKind> {
        Transform::list_resource_templates(self, items, ctx).boxed()
    }

    fn get_resource_template<'a>(
        &'a self,
        target: &'a str,
        ctx: &'a Context,
        next: Next<'a, TemplateKind>,
    ) -> Found<'a, TemplateKind> {
        Transform::get_resource_template(self, target, ctx, next).boxed()
    }

    fn list_prompts<'a>(
        &'a self,
        items: Vec<Served<PromptKind>>,
        ctx: &'a Context,
    ) -> Items<'a, PromptKind> {
        Transform::list_prompts(self, items, ctx).boxed()
    }

    fn get_prompt<'a>(
        &'a self,
        target: &'a str,
        ctx: &'a Context,
        next: Next<'a, PromptKind>,
    ) -> Found<'a, PromptKind> {
        Transform::get_prompt(self, target, ctx, next).boxed()
    }
}

#[cfg(test)]
mod tests {
    use super::Next;
    use crate::transforms::ToolKind;
    use futures::FutureExt;

    #[tokio::test]
    async fn a_cloned_lookup_preserves_the_layers_below_it() {
        let next = Next::<ToolKind>::new(&[], &|_, _| std::future::ready(Ok(None)).boxed());
        #[expect(
            clippy::clone_on_copy,
            reason = "exercise the manual Clone implementation"
        )]
        let copy = next.clone();
        let ctx = crate::transforms::tests::lookup::detached(&crate::FastMCP::new("s"));

        assert_eq!(format!("{copy:?}"), "Next { transforms: 0, .. }");
        assert!(copy.get("missing", &ctx).await.unwrap().is_none());
    }
}
