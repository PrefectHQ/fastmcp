//! Answering `prompts/list` and `prompts/get`.

use crate::{
    Context, ProtocolError,
    context::Incoming,
    middleware::RequestError,
    protocol::{
        GetPromptRequestParams, GetPromptResponse, ListPromptsResult, PaginatedRequestParams,
    },
    server::{
        Options,
        dispatch::Operation,
        pagination::{page, paged},
    },
};

/// A `prompts/list` request.
pub(crate) struct ListPrompts(pub(crate) Option<PaginatedRequestParams>);

impl Operation for ListPrompts {
    type Output = ListPromptsResult;

    fn incoming(&self) -> Incoming<'_> {
        Incoming::method("prompts/list")
    }

    fn cursor(&self) -> Option<String> {
        self.0.as_ref().and_then(|request| request.cursor.clone())
    }

    fn page(
        output: ListPromptsResult,
        cursor: Option<&str>,
        options: &Options,
    ) -> Result<ListPromptsResult, ProtocolError> {
        paged!(
            ListPromptsResult,
            page(output.prompts, |prompt| &prompt.name, cursor, options)
        )
    }

    fn answer(
        self,
        ctx: Context,
    ) -> impl Future<Output = Result<ListPromptsResult, RequestError>> + Send {
        let prompts = ctx.server().read().prompts.list();
        std::future::ready(Ok(ListPromptsResult::with_all_items(prompts)))
    }
}

/// A `prompts/get` request.
pub(crate) struct GetPrompt(pub(crate) GetPromptRequestParams);

impl Operation for GetPrompt {
    type Output = GetPromptResponse;

    fn incoming(&self) -> Incoming<'_> {
        let request = Incoming::method("prompts/get").on(&self.0.name, self.0.arguments.as_ref());
        request.answering(self.0.input_responses.clone(), self.0.request_state.clone())
    }

    async fn answer(self, ctx: Context) -> Result<GetPromptResponse, RequestError> {
        let prompt = ctx.server().read().prompts.get(&self.0.name);
        let prompt = prompt.ok_or_else(|| super::registry::unknown(&self.0.name))?;
        let result = prompt.get(self.0.arguments, ctx).await?;
        Ok(GetPromptResponse::Complete(result))
    }
}
