//! Argument completion, `completion/complete`.

use std::collections::HashMap;

use rmcp::model::{
    ArgumentInfo, CompleteRequestParams, CompletionContext, CompletionInfo, Reference,
};

use super::{Client, ClientError};

impl Client {
    /// Asks the server for completions of the argument `argument`, whose
    /// value so far is `value`, in the prompt or resource template that
    /// `reference` names, such as `Reference::for_prompt("review")`.
    /// `resolved` holds the values already chosen for the other arguments.
    ///
    /// # Errors
    ///
    /// Returns the server's protocol error, which is method-not-found when
    /// the server does not serve completion, or a connection error.
    pub async fn complete(
        &self,
        reference: Reference,
        argument: &str,
        value: &str,
        resolved: HashMap<String, String>,
    ) -> Result<CompletionInfo, ClientError> {
        let mut params = CompleteRequestParams::new(reference, ArgumentInfo::new(argument, value));
        params.context =
            (!resolved.is_empty()).then(|| CompletionContext::with_arguments(resolved));
        params.meta = self.connection.request_meta("completion/complete");
        let service = self.connection().service();
        let result = self.connection.request(service.complete(params)).await?;
        Ok(result.completion)
    }
}

#[cfg(test)]
mod tests {
    use std::collections::HashMap;

    use rmcp::model::Reference;
    use serde_json::{Value, json};

    use crate::client::{
        Client,
        probe::{self, Probe},
    };

    /// What the probe received, which it sends back as the one completion.
    async fn echoed(reference: Reference, resolved: HashMap<String, String>) -> Value {
        let client = probe::connect(Probe::announcing_changes(), Client::builder())
            .await
            .0
            .unwrap();
        let completion = client
            .complete(reference, "name", "ad", resolved)
            .await
            .unwrap();
        client.close().await.unwrap();
        serde_json::from_str(&completion.values[0]).unwrap()
    }

    #[tokio::test]
    async fn a_prompt_argument_is_completed_with_the_values_chosen_so_far() {
        let resolved = HashMap::from([("lang".to_owned(), "rust".to_owned())]);

        let sent = echoed(Reference::for_prompt("review"), resolved).await;

        assert_eq!(
            sent,
            json!({
                "ref": { "type": "ref/prompt", "name": "review" },
                "argument": { "name": "name", "value": "ad" },
                "context": { "arguments": { "lang": "rust" } }
            })
        );
    }

    #[tokio::test]
    async fn a_resource_template_argument_is_completed_without_context() {
        let sent = echoed(Reference::for_resource("notes://{title}"), HashMap::new()).await;

        assert_eq!(
            sent,
            json!({
                "ref": { "type": "ref/resource", "uri": "notes://{title}" },
                "argument": { "name": "name", "value": "ad" },
                "context": null
            })
        );
    }
}
