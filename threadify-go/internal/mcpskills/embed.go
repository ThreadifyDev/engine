// Package mcpskills exposes the canonical Threadify Agent Skills catalog from
// github.com/threadify/engine/skills over MCP via the official skills extension
// (io.modelcontextprotocol/skills) and the skill_overview / search_skill tools.
package mcpskills

const (
	// ExtensionName is the MCP Skills extension capability identifier (SEP-2640).
	ExtensionName = "io.modelcontextprotocol/skills"

	// ToolOverview is the MCP tool name that returns the skills table of contents.
	ToolOverview = "skill_overview"

	// ToolSearch is the MCP tool name that searches or fetches skill sections.
	ToolSearch = "search_skill"

	// DefaultInstructions is advertised on MCP server discovery and initialization.
	DefaultInstructions = "Use these tools to inspect threads, rulebook violations, and entity profiles on the Engine. " +
		"For repository work, SDK instrumentation, rulebooks, profiles, jobs, connectors, audits, or CLI workflows, " +
		"load the matching Threadify skill (for example skill://cli-guidance/SKILL.md, skill://sdk-guidance/SKILL.md, skill://rulebook-design/SKILL.md, or skill://connector-guidance/SKILL.md), " +
		"or call skill_overview and then search_skill."
)
