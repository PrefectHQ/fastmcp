//! Discover bundled skills by their SKILL.md files.
use fastmcp::{FastMCP, skills::SkillsDirectoryProvider};

fn server() -> Result<FastMCP, Box<dyn std::error::Error>> {
    let root = concat!(env!("CARGO_MANIFEST_DIR"), "/sample_skills");
    let provider = SkillsDirectoryProvider::builder([root]).build()?;
    Ok(FastMCP::new("Skills Server").skill_source(provider))
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    Ok(server()?.run().await?)
}

#[cfg(test)]
mod tests {
    use super::server;
    use fastmcp::client::Client;

    #[tokio::test]
    async fn reads_bundled_skill_files() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()?).await?;

        assert_eq!(client.list_skills().await?.len(), 2);
        let skill = client.read_skill("skill://code-review/SKILL.md").await?;
        assert!(skill.files().contains_key("SKILL.md"));
        let pdf = client.read_skill("skill://pdf-processing/SKILL.md").await?;
        assert_eq!(
            pdf.files()["reference.md"],
            include_bytes!("sample_skills/pdf-processing/reference.md")
        );
        Ok(client.close().await?)
    }
}
