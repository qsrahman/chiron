package main

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/qsrahman/chiron/internal/config"
)

// settingRows are the settings a run was started with, for /config. Nothing secret goes in: of the server only the
// scheme and host, of the key only where it came from, of the MCP servers only their names.
func settingRows(cfg config.Config, opts runOptions, apiKeyEnv string) [][2]string {
	onOff := map[bool]string{false: "off", true: "on"}

	key := "none"
	switch {
	case strings.TrimSpace(apiKeyEnv) != "":
		key = "set by OPENAI_API_KEY"
	case cfg.APIKey != "":
		key = "set in the config file"
	}
	output := "not set"
	if cfg.MaxOutputTokens > 0 {
		output = strconv.Itoa(cfg.MaxOutputTokens)
	}
	builtin := "on"
	if opts.noBuiltin {
		builtin = "off (--no-builtin)"
	}
	autoApprove := cmp.Or(strings.Join(cfg.AutoApprove, ", "), "none")
	if opts.noBuiltin && len(cfg.AutoApprove) > 0 {
		autoApprove += " (ignored: --no-builtin)" // the names are of built-in tools
	}

	return [][2]string{
		{"config file", cmp.Or(cfg.File, "none")},
		{"server", endpointOf(cfg.BaseURL)},
		{"api_key", key},
		{"max_output_tokens", output},
		{"sessions", onOff[cfg.Sessions]},
		{"trace", onOff[cfg.Trace]},
		{"allow_private_fetch", onOff[cfg.AllowPrivateFetch]},
		{"auto_approve", autoApprove},
		{"built-in tools", builtin},
		{"MCP servers", serverList(cfg.MCPServers, opts.noMCP)},
	}
}

// serverList names the configured MCP servers, the disabled ones apart; /servers says how they are doing.
func serverList(servers map[string]config.MCPServer, off bool) string {
	switch {
	case len(servers) == 0:
		return "none"
	case off:
		return "off (--no-mcp)"
	}
	var on, disabled []string
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		if servers[name].IsEnabled() {
			on = append(on, name)
		} else {
			disabled = append(disabled, name)
		}
	}
	list := cmp.Or(strings.Join(on, ", "), "none enabled")
	if len(disabled) > 0 {
		list += " (disabled: " + strings.Join(disabled, ", ") + ")"
	}
	return list
}
