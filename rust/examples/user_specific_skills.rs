//! Load project skills from the caller's verified identity and scopes.
//! The fixed identities are for a loopback demo only.
use fastmcp::{
    FastMCP,
    skills::{Skill, SkillCatalogProvider},
    transport::HttpConfig,
};
use fastmcp_auth::{StaticToken, StaticTokenVerifier};
use std::collections::BTreeMap;

fn server() -> FastMCP {
    let verifier = StaticTokenVerifier::new([
        (
            "alice-demo",
            StaticToken::new("demo", Vec::<String>::new()).subject("alice"),
        ),
        (
            "bob-demo",
            StaticToken::new("demo", ["releases:write"]).subject("bob"),
        ),
    ]);
    let provider = SkillCatalogProvider::new(|ctx| async move {
        let mut skills = BTreeMap::new();
        let Some(token) = ctx.access_token() else {
            return Ok(skills);
        };
        let (project, guide) = match token.subject.as_deref() {
            Some("alice") => ("Platform", "Page the on-call engineer for outages."),
            Some("bob") => (
                "Developer Experience",
                "Assign broken quickstarts to the docs maintainer.",
            ),
            _ => return Ok(skills),
        };
        let triage = Skill::new(
            "issue-triage",
            "Triage project issues.",
            format!("Use routing.md to assign {project} issues."),
        )?
        .file("routing.md", guide)?;
        skills.insert("issue-triage".to_owned(), triage);
        if token.scopes.iter().any(|scope| scope == "releases:write") {
            let notes = Skill::new(
                "release-notes",
                "Draft release notes.",
                format!("Summarize recent changes in {project}."),
            )?;
            skills.insert("release-notes".to_owned(), notes);
        }
        Ok(skills)
    });
    FastMCP::new("Project Skills")
        .auth(verifier)
        .skill_source(provider)
}

#[tokio::main]
async fn main() -> Result<(), fastmcp::Error> {
    server()
        .run_http(HttpConfig::default().host("127.0.0.1"))
        .await
}

#[cfg(test)]
mod tests {
    use super::server;
    use fastmcp::client::Client;
    use tokio::{net::TcpListener, sync::oneshot};

    #[tokio::test]
    async fn only_release_writers_can_read_release_notes() -> Result<(), Box<dyn std::error::Error>>
    {
        let listener = TcpListener::bind("127.0.0.1:0").await?;
        let url = format!("http://{}/mcp", listener.local_addr()?);
        let (shutdown, stopped) = oneshot::channel::<()>();
        let serving = tokio::spawn(async move {
            server()
                .serve_http(
                    listener,
                    fastmcp::transport::HttpConfig::default(),
                    async move { drop(stopped.await) },
                )
                .await
        });
        let client = Client::builder()
            .bearer_token("alice-demo")
            .connect(url.as_str())
            .await?;

        let triage = client.read_skill("skill://issue-triage/SKILL.md").await?;
        assert_eq!(
            triage.files()["routing.md"],
            b"Page the on-call engineer for outages."
        );
        let uri = "skill://release-notes/SKILL.md";
        assert!(client.read_skill(uri).await.is_err());
        client.close().await?;
        let client = Client::builder()
            .bearer_token("bob-demo")
            .connect(url.as_str())
            .await?;
        let triage = client.read_skill("skill://issue-triage/SKILL.md").await?;
        assert_eq!(
            triage.files()["routing.md"],
            b"Assign broken quickstarts to the docs maintainer."
        );
        let notes = client.read_skill(uri).await?;
        assert!(notes.files().contains_key("SKILL.md"));
        client.close().await?;
        shutdown.send(()).map_err(|()| "server stopped early")?;
        tokio::time::timeout(std::time::Duration::from_secs(5), serving).await???;
        Ok(())
    }
}
