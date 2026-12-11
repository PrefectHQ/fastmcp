//! A completion for a prompt or template the caller may not see is refused
//! as one for a reference the server does not have.

use std::collections::HashMap;

use rstest::rstest;

use crate::{
    Context, FastMCP,
    auth::{AuthMiddleware, require_scopes, restrict_tag},
    client::{Client, ClientError},
    completion::CompletionRequest,
    prompts::{Arguments, Prompt},
    protocol::{CompletionInfo, Reference},
    resources::{Params, Resource},
};

async fn value(_: Context, _: CompletionRequest) -> Vec<String> {
    vec!["value".to_owned()]
}

/// How the server keeps `secret` and `secret://{id}` from a caller with
/// no token.
#[derive(Clone, Copy)]
enum Hiding {
    Open,
    OwnChecks,
    AuthMiddleware,
}

/// A server with an open prompt that completes, so that it declares
/// completion whatever else it has, and, when `registered`, the prompt
/// `secret` and the template `secret://{id}`, hidden by `hiding`.
fn server(registered: bool, hiding: Hiding) -> FastMCP {
    let open = Prompt::new("open", |_: Context, _: Arguments| async { "hi" });
    let mut mcp = FastMCP::new("s").prompt(open.complete("id", value));
    if matches!(hiding, Hiding::AuthMiddleware) {
        mcp = mcp.middleware(AuthMiddleware::new(restrict_tag("admin", ["admin"])));
    }
    if !registered {
        return mcp;
    }
    let prompt = Prompt::new("secret", |_: Context, _: Arguments| async { "hi" });
    let template = Resource::new("secret://{id}", |_: Context, _: Params| async { "t" });
    let (prompt, template) = (
        prompt.complete("id", value),
        template.unwrap().complete("id", value),
    );
    let (prompt, template) = match hiding {
        Hiding::Open => (prompt, template),
        Hiding::OwnChecks => (
            prompt.auth(require_scopes(["admin"])),
            template.auth(require_scopes(["admin"])),
        ),
        Hiding::AuthMiddleware => (prompt.tags(["admin"]), template.tags(["admin"])),
    };
    mcp.prompt(prompt).resource(template)
}

async fn complete(mcp: &FastMCP, reference: Reference) -> Result<CompletionInfo, ClientError> {
    let client = Client::connect(mcp).await.unwrap();
    let outcome = client.complete(reference, "id", "", HashMap::new()).await;
    client.close().await.unwrap();
    outcome
}

#[rstest]
#[case::prompt_by_own_checks(Reference::for_prompt("secret"), Hiding::OwnChecks)]
#[case::template_by_own_checks(Reference::for_resource("secret://{id}"), Hiding::OwnChecks)]
#[case::served_uri_by_own_checks(Reference::for_resource("secret://1"), Hiding::OwnChecks)]
#[case::prompt_by_auth_middleware(Reference::for_prompt("secret"), Hiding::AuthMiddleware)]
#[case::template_by_auth_middleware(
    Reference::for_resource("secret://{id}"),
    Hiding::AuthMiddleware
)]
#[tokio::test]
async fn a_hidden_reference_is_refused_as_an_absent_one(
    #[case] reference: Reference,
    #[case] hiding: Hiding,
) {
    let hidden = complete(&server(true, hiding), reference.clone()).await;
    let absent = complete(&server(false, hiding), reference).await;

    let (hidden, absent) = (hidden.unwrap_err(), absent.unwrap_err());
    assert_eq!(hidden.to_string(), absent.to_string());
}

#[rstest]
#[case::prompt(Reference::for_prompt("secret"), Hiding::Open)]
#[case::template(Reference::for_resource("secret://{id}"), Hiding::Open)]
#[case::allowed_by_auth_middleware(Reference::for_prompt("open"), Hiding::AuthMiddleware)]
#[tokio::test]
async fn a_visible_reference_keeps_its_values(
    #[case] reference: Reference,
    #[case] hiding: Hiding,
) {
    let completion = complete(&server(true, hiding), reference).await.unwrap();

    assert_eq!(completion.values, ["value"]);
}
