package tools

import (
	"slices"
	"strings"
)

// WithoutAPIKey returns the environment without the one secret this program holds, for a program it starts: a command
// the model wrote, or an MCP server. It does not change environ.
func WithoutAPIKey(environ []string) []string {
	return slices.DeleteFunc(slices.Clone(environ), func(entry string) bool { return strings.HasPrefix(entry, "OPENAI_API_KEY=") })
}
