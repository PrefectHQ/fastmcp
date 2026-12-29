package fastmcp

import (
	"path/filepath"
)

// The providers below serve the skills that one coding assistant reads
// from its skills directory, at the locations Python FastMCP's providers
// for the same assistants use. Each is a [SkillsDirectoryProvider], so a
// folder that is not a valid skill is an error, and a directory that does
// not exist holds no skills.

// ClaudeSkillsProvider serves the skills in ~/.claude/skills.
func ClaudeSkillsProvider(opts ...SkillsDirectoryOption) (*SkillsDirectoryProvider, error) {
	return homeSkillsProvider(opts, nil, ".claude", "skills")
}

// CursorSkillsProvider serves the skills in ~/.cursor/skills.
func CursorSkillsProvider(opts ...SkillsDirectoryOption) (*SkillsDirectoryProvider, error) {
	return homeSkillsProvider(opts, nil, ".cursor", "skills")
}

// VSCodeSkillsProvider serves the skills in ~/.copilot/skills, where VS
// Code reads them.
func VSCodeSkillsProvider(opts ...SkillsDirectoryOption) (*SkillsDirectoryProvider, error) {
	return homeSkillsProvider(opts, nil, ".copilot", "skills")
}

// CopilotSkillsProvider serves the skills in ~/.copilot/skills.
func CopilotSkillsProvider(opts ...SkillsDirectoryOption) (*SkillsDirectoryProvider, error) {
	return homeSkillsProvider(opts, nil, ".copilot", "skills")
}

// CodexSkillsProvider serves the skills in /etc/codex/skills and then
// those in ~/.codex/skills, so a system skill wins over a user skill at
// the same path.
func CodexSkillsProvider(opts ...SkillsDirectoryOption) (*SkillsDirectoryProvider, error) {
	return homeSkillsProvider(opts, []string{"/etc/codex/skills"}, ".codex", "skills")
}

// GeminiSkillsProvider serves the skills in ~/.gemini/skills.
func GeminiSkillsProvider(opts ...SkillsDirectoryOption) (*SkillsDirectoryProvider, error) {
	return homeSkillsProvider(opts, nil, ".gemini", "skills")
}

// GooseSkillsProvider serves the skills in ~/.config/agents/skills.
func GooseSkillsProvider(opts ...SkillsDirectoryOption) (*SkillsDirectoryProvider, error) {
	return homeSkillsProvider(opts, nil, ".config", "agents", "skills")
}

// OpenCodeSkillsProvider serves the skills in ~/.config/opencode/skills.
func OpenCodeSkillsProvider(opts ...SkillsDirectoryOption) (*SkillsDirectoryProvider, error) {
	return homeSkillsProvider(opts, nil, ".config", "opencode", "skills")
}

// homeSkillsProvider serves the skills below the system roots and then
// below the directory of elem in the user's home directory.
func homeSkillsProvider(opts []SkillsDirectoryOption, system []string, elem ...string) (*SkillsDirectoryProvider, error) {
	home, err := userHomeDir()
	if err != nil {
		return nil, err
	}
	return NewSkillsDirectoryProvider(append(system, filepath.Join(append([]string{home}, elem...)...)), opts...)
}
