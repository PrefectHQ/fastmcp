//! Answering `resources/list`, `resources/templates/list`, and
//! `resources/read`.

use crate::{
    Context, ProtocolError,
    context::Incoming,
    protocol::{
        ListResourceTemplatesResult, ListResourcesResult, PaginatedRequestParams,
        ReadResourceRequestParams, ReadResourceResponse,
    },
    server::{
        Options,
        dispatch::Operation,
        pagination::{hinted, hints, page, paged},
    },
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
    fn answer(
        self,
        ctx: Context,
    ) -> impl Future<Output = Result<ListResourcesResult, ProtocolError>> + Send {
        let components = ctx.server().read();
        let mut resources = components.resources.list();
        resources.retain(|resource| !components.skills.serves(&resource.uri));
        resources.extend(components.skills.resources());
        std::future::ready(Ok(ListResourcesResult::with_all_items(resources)))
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
    ) -> impl Future<Output = Result<ListResourceTemplatesResult, ProtocolError>> + Send {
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
        Incoming::method("resources/read").on(&self.0.uri, None)
    }

    /// A skill's file or manifest, else the first resource that serves the
    /// URI.
    async fn answer(self, ctx: Context) -> Result<ReadResourceResponse, ProtocolError> {
        let (skill, found, hints) = {
            let components = ctx.server().read();
            let skill = components.skills.read(&self.0.uri);
            let found = components.resources.find(&self.0.uri);
            (skill, found, hints(&components.options))
        };
        let result = match (skill, found) {
            (Some(result), _) => Ok(result),
            (None, Ok((resource, params))) => resource.read(&self.0.uri, params, ctx).await,
            (None, Err(error)) => Err(error),
        };
        let result = hinted!(result, hints)?;
        Ok(ReadResourceResponse::Complete(result))
    }
}
