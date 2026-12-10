//! The skills in the repository's `skills/` directory are valid skills.

use fastmcp::skills::Skill;

#[test]
fn the_fastmcp_server_skill_loads() {
    let skill = Skill::from_directory(concat!(
        env!("CARGO_MANIFEST_DIR"),
        "/../../skills/fastmcp-server"
    ))
    .unwrap();

    assert_eq!(
        (
            skill.name(),
            skill.description(),
            skill.files().keys().map(String::as_str).collect::<Vec<_>>()
        ),
        (
            "fastmcp-server",
            "Build, extend, or review MCP servers with FastMCP in Python, TypeScript, or Rust, \
             or with another language's MCP SDK, using documentation matched to the project's \
             version.",
            vec![
                "SKILL.md",
                "references/python.md",
                "references/rust.md",
                "references/typescript.md"
            ]
        )
    );
}
