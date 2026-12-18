// Package skills embeds the canonical Threadify Agent Skills catalog shared by
// the Engine MCP server, threadify-agent, and threadify-cli.
package skills

import "embed"

// FS contains every canonical skill directory (<name>/SKILL.md and optional
// <name>/references/* guides and generated SDK type stubs).
//
//go:embed */SKILL.md */references/*.md */references/*.d.ts */references/*.pyi */references/*.txt
var FS embed.FS

// PreferredOrder defines the display order for skills in listings and overviews.
var PreferredOrder = []string{
	"cli-guidance",
	"sdk-guidance",
	"otel-guidance",
	"rulebook-design",
	"profile-design",
	"job-design",
	"connector-guidance",
	"process-design",
	"process-audit",
	"thread-analysis",
}
