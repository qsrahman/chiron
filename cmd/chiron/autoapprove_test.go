package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/qsrahman/chiron/internal/tools"
)

type noArgs struct{}

func fakeBuiltins() []tools.Tool {
	nothing := func(context.Context, noArgs) (string, error) { return "", nil }
	return []tools.Tool{
		tools.MustNew("read_file", "reads", true, nothing),
		tools.MustNew("write_file", "writes", false, nothing),
		tools.MustNew("run_command", "runs", false, nothing),
	}
}

func TestTrustedBuiltinsAreTheNamedToolsThatAsk(t *testing.T) {
	got, err := trustedBuiltins([]string{"write_file", "run_command"}, fakeBuiltins())
	if err != nil || strings.Join(got, ",") != "write_file,run_command" {
		t.Errorf("got %v, %v", got, err)
	}
	if got, err := trustedBuiltins(nil, fakeBuiltins()); err != nil || len(got) != 0 {
		t.Errorf("nothing named: %v, %v", got, err)
	}
}

func TestTrustedBuiltinsRefusesANameThatIsNotABuiltinThatAsks(t *testing.T) {
	for name, want := range map[string]string{
		"write_flie": `"write_flie" is not a built-in tool`, // a typo is told, not silently left asking
		"read_file":  `"read_file" never asks`,              // read-only: nothing to allow
	} {
		_, err := trustedBuiltins([]string{name}, fakeBuiltins())
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want it to say %s", name, err, want)
		}
	}
	// The message offers what would have worked.
	_, err := trustedBuiltins([]string{"nope"}, fakeBuiltins())
	if err == nil || !strings.Contains(err.Error(), "run_command, write_file") {
		t.Errorf("err = %v, want the tools that ask, in order of name", err)
	}
}

// Without the built-in tools a name in the list must trust nothing: an MCP server may well have a tool of that name.
func TestTrustedBuiltinsTrustsNothingWithoutBuiltins(t *testing.T) {
	got, err := trustedBuiltins([]string{"write_file"}, nil)
	if err != nil || len(got) != 0 {
		t.Errorf("got %v, %v; want nothing trusted and no error", got, err)
	}
}

const writeFileCall = `event: response.completed
data: {"type":"response.completed","sequence_number":1,"response":{"id":"r","object":"response","status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"write_file","arguments":"{\"path\":\"out.txt\",\"content\":\"hello\"}","status":"completed"}]}}

`

// From the config file to the call: write_file runs under -p without --yes only when auto_approve names it.
func TestAutoApproveInTheConfigFileLetsABuiltinToolRunWithoutYes(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		extra        []string
		wrote        bool
	}{
		{"named", `"auto_approve": ["write_file"]`, nil, true},
		{"not named", `"auto_approve": ["edit_file"]`, nil, false},
		{"left out", `"sessions": false`, nil, false},
		{"named but no built-in tools", `"auto_approve": ["write_file"]`, []string{"--no-builtin"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			dir := t.TempDir()
			t.Chdir(dir)
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				if calls.Add(1) == 1 && !contains(tc.extra, "--no-builtin") {
					_, _ = io.WriteString(w, writeFileCall)
					return
				}
				_, _ = io.WriteString(w, streamedAnswer)
			}))
			t.Cleanup(srv.Close)
			cfgPath := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(cfgPath, []byte(`{"base_url": "`+srv.URL+`", `+tc.config+`}`), 0o600); err != nil {
				t.Fatal(err)
			}

			var out, errOut bytes.Buffer
			args := append([]string{"-p", "go", "--config", cfgPath, "--no-mcp"}, tc.extra...)
			if code := run(context.Background(), args, strings.NewReader(""), &out, &errOut); code != 0 {
				t.Fatalf("exit code %d, stderr: %s", code, errOut.String())
			}
			got, err := os.ReadFile(filepath.Join(dir, "out.txt"))
			if wrote := err == nil && string(got) == "hello"; wrote != tc.wrote {
				t.Errorf("file written = %v, want %v (stderr: %s)", wrote, tc.wrote, errOut.String())
			}
			if denied := strings.Contains(errOut.String(), "denied"); denied == tc.wrote && !contains(tc.extra, "--no-builtin") {
				t.Errorf("stderr = %q", errOut.String())
			}
		})
	}
}

func TestAutoApproveNamingNoToolStopsTheRun(t *testing.T) {
	isolate(t)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"base_url": "http://localhost:1", "auto_approve": ["write_flie"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{"-p", "hi", "--config", cfgPath, "--no-mcp"}, strings.NewReader(""), &out, &errOut)
	if code != 1 || !strings.Contains(errOut.String(), `"write_flie" is not a built-in tool`) {
		t.Errorf("exit code %d, stderr %q", code, errOut.String())
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
