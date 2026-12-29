use crate::run;
use rstest::rstest;
#[rstest]
#[tokio::test]
async fn discovery(
    #[values(
        "auth0_mcp",
        "authkit",
        "aws_oauth",
        "azure_oauth",
        "clerk_oauth",
        "discord_oauth",
        "github_oauth",
        "google_oauth",
        "huggingface_oauth",
        "keycloak_oauth",
        "oci_oauth",
        "propelauth_oauth",
        "scalekit_oauth",
        "workos_oauth"
    )]
    name: &str,
) -> Result<(), Box<dyn std::error::Error>> {
    assert_eq!(run(name).await?, ["http://127.0.0.1:8000/mcp"]);
    Ok(())
}

#[tokio::test]
async fn mounted() -> Result<(), Box<dyn std::error::Error>> {
    assert_eq!(
        run("mounted").await?,
        [
            "http://127.0.0.1:8000/api/mcp/github/mcp",
            "http://127.0.0.1:8000/api/mcp/google/mcp"
        ]
    );
    Ok(())
}
