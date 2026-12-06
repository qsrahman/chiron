package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qsrahman/chiron/internal/config"
)

func joined(rows [][2]string) string {
	var lines []string
	for _, r := range rows {
		lines = append(lines, r[0]+"="+r[1])
	}
	return strings.Join(lines, "\n")
}

func TestTheSettingsShownHoldNoSecret(t *testing.T) {
	cfg := config.Config{
		File:    "/home/u/.config/chiron/config.json",
		BaseURL: "https://user:hunter2@example.com/secret-path/v1?token=abc",
		APIKey:  "sk-from-the-file",
		MCPServers: map[string]config.MCPServer{
			"docs":  {URL: "https://example.com/s3cret", Headers: map[string]string{"X-Key": "header-secret"}},
			"tools": {Command: "run", Env: map[string]string{"T": "env-secret"}},
			"off":   {Command: "run", Enabled: new(false)},
		},
		MaxOutputTokens: 4000, Sessions: true, Trace: true, AllowPrivateFetch: true,
		AutoApprove: []string{"write_file", "run_command"},
	}

	got := joined(settingRows(cfg, runOptions{}, ""))

	for _, secret := range []string{"hunter2", "secret-path", "abc", "sk-from-the-file", "s3cret", "header-secret", "env-secret"} {
		if strings.Contains(got, secret) {
			t.Errorf("%q is shown:\n%s", secret, got)
		}
	}
	want := `config file=/home/u/.config/chiron/config.json
server=https://example.com
api_key=set in the config file
max_output_tokens=4000
sessions=on
trace=on
allow_private_fetch=on
auto_approve=write_file, run_command
built-in tools=on
MCP servers=docs, tools (disabled: off)`
	if got != want {
		t.Errorf("settings:\n%s\nwant:\n%s", got, want)
	}
}

func TestTheSettingsShownForADefaultRun(t *testing.T) {
	got := joined(settingRows(config.Config{}, runOptions{}, ""))

	want := `config file=none
server=https://api.openai.com
api_key=none
max_output_tokens=not set
sessions=off
trace=off
allow_private_fetch=off
auto_approve=none
built-in tools=on
MCP servers=none`
	if got != want {
		t.Errorf("settings:\n%s\nwant:\n%s", got, want)
	}
}

func TestTheSettingsSayWhereTheKeyAndTheSwitchesCameFrom(t *testing.T) {
	cfg := config.Config{APIKey: "sk-env", AutoApprove: []string{"write_file"}, MCPServers: map[string]config.MCPServer{"x": {Command: "run"}}}

	got := joined(settingRows(cfg, runOptions{noBuiltin: true, noMCP: true}, " sk-env\n"))

	for _, want := range []string{"api_key=set by OPENAI_API_KEY", "built-in tools=off (--no-builtin)", "MCP servers=off (--no-mcp)", "auto_approve=write_file (ignored: --no-builtin)"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func TestTheConfigFileIsNamedOnlyIfItWasRead(t *testing.T) {
	isolate(t)
	cfg, err := loadConfig("", "", os.Stderr)
	if err != nil || cfg.File != "" {
		t.Errorf("with no file: %q, %v", cfg.File, err)
	}
	path := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = loadConfig(path, "", os.Stderr)
	if err != nil || cfg.File != path {
		t.Errorf("with a file: %q, %v", cfg.File, err)
	}
}
