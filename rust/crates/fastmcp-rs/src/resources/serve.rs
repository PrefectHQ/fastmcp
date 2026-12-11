//! Answering `resources/list`, `resources/templates/list`, and
//! `resources/read`.

use crate::{
    Context, ProtocolError,
    context::Incoming,
    middleware::RequestError,
    protocol::{
        ListResourceTemplatesResult, ListResourcesResult, PaginatedRequestParams,
        ReadResourceRequestParams, ReadResourceResponse,
    },
    server::{
        Options,
        dispatch::Operation,
        pagination::{hints, page, paged},
    },
    skills,
};

/// A `resources/list` request.
pub(crate) struct ListResources(pub(crate) Option<PaginatedRequestParams>);

impl Operation for ListResources {
    type Output = ListResourcesResult;

    fn incoming(&self) -> Incoming<'_> {
        Incoming::method("resources/list")
    }

    fn cursor(&self) -> Option<String> {
        self.0.as_ref().and_then(|request| request.cursor.clone())
    }

    fn page(
        output: ListResourcesResult,
        cursor: Option<&str>,
        options: &Options,
    ) -> Result<ListResourcesResult, ProtocolError> {
        paged!(
            ListResourcesResult,
            page(output.resources, |resource| &resource.uri, cursor, options)
        )
    }

    /// The resources, then each skill's files.  A resource at a skill
    /// file's URI is never read, so only the skill's file is listed.
    async fn answer(self, ctx: Context) -> Result<ListResourcesResult, RequestError> {
        let catalog = skills::request_catalog(&ctx).await;
        let mut resources = ctx.server().read().resources.list();
        resources.retain(|resource| !catalog.serves(&resource.uri));
        resources.extend(catalog.resources());
        Ok(ListResourcesResult::with_all_items(resources))
    }
}

/// A `resources/templates/list` request.
pub(crate) struct ListResourceTemplates(pub(crate) Option<PaginatedRequestParams>);

impl Operation for ListResourceTemplates {
    type Output = ListResourceTemplatesResult;

    fn incoming(&self) -> Incoming<'_> {
        Incoming::method("resources/templates/list")
    }

    fn cursor(&self) -> Option<String> {
        self.0.as_ref().and_then(|request| request.cursor.clone())
    }

    fn page(
        output: ListResourceTemplatesResult,
        cursor: Option<&str>,
        options: &Options,
    ) -> Result<ListResourceTemplatesResult, ProtocolError> {
        paged!(
            ListResourceTemplatesResult,
            page(
                output.resource_templates,
                |template| &template.uri_template,
                cursor,
                options
            )
        )
    }

    fn answer(
        self,
        ctx: Context,
    ) -> impl Future<Output = Result<ListResourceTemplatesResult, RequestError>> + Send {
        let templates = ctx.server().read().resources.list_templates();
        let result = ListResourceTemplatesResult::with_all_items(templates);
        std::future::ready(Ok(result))
    }
}

/// A `resources/read` request.
pub(crate) struct ReadResource(pub(crate) ReadResourceRequestParams);

impl Operation for ReadResource {
    type Output = ReadResourceResponse;

    fn incoming(&self) -> Incoming<'_> {
        let request = Incoming::method("resources/read").on(&self.0.uri, None);
        request.answering(self.0.input_responses.clone(), self.0.request_state.clone())
    }

    /// A skill's file or manifest, else the first resource that serves the
    /// URI.  When a skill source failed and nothing serves a `skill://` URI,
    /// the read fails with the source's error, since the file may be in
    /// what failed.
    async fn answer(self, ctx: Context) -> Result<ReadResourceResponse, RequestError> {
        let catalog = if self.0.uri.starts_with("skill://") {
            Some(skills::request_catalog(&ctx).await)
        } else {
            None
        };
        let skill = catalog
            .as_ref()
            .and_then(|catalog| catalog.read(&self.0.uri));
        let (found, hints) = {
            let components = ctx.server().read();
            (
                components.resources.find(&self.0.uri),
                hints(&components.options),
            )
        };
        let result = match (skill, found) {
            (Some(result), _) => Ok(ReadResourceResponse::Complete(result)),
            (None, Ok((resource, params))) => resource.read(&self.0.uri, params, ctx).await,
            (None, Err(error)) => Err(catalog
                .and_then(|catalog| catalog.failure(&ctx))
                .unwrap_or(error)
                .into()),
        };
        // Only a finished read carries cache hints; a request for input is
        // not cacheable.
        result.map(|response| match response {
            ReadResourceResponse::Complete(mut result) => {
                (result.ttl_ms, result.cache_scope) = hints;
                ReadResourceResponse::Complete(result)
            }
            other => other,
        })
    }
}
