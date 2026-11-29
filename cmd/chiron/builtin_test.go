package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// callingModel plays a model that makes one call to the tool and then answers, and records the requests.
func callingModel(t *testing.T, tool, arguments string) (*httptest.Server, func() []string) {
	t.Helper()
	call := `event: response.completed
data: {"type":"response.completed","sequence_number":1,"response":{"id":"r","object":"response","status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"` + tool + `","arguments":` + arguments + `,"status":"completed"}]}}

`
	var mu sync.Mutex
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		requests = append(requests, string(body))
		first := len(requests) == 1
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if first {
			_, _ = io.WriteString(w, call)
			return
		}
		_, _ = io.WriteString(w, streamedAnswer)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), requests...)
	}
}

func TestBuiltinToolsAreOfferedUnlessSwitchedOff(t *testing.T) {
	tests := []struct {
		name    string
		setting string // added to the config file
		flags   []string
		want    bool
	}{
		{name: "by default", want: true},
		{name: "switched on", setting: `, "builtin_tools": true`, want: true},
		{name: "switched off in the file", setting: `, "builtin_tools": false`},
		{name: "switched off for one run", flags: []string{"--no-builtin"}},
		{name: "the flag wins over the file", setting: `, "builtin_tools": true`, flags: []string{"--no-builtin"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolate(t)
			srv, requests := recordingServer(t)
			cfg := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(cfg, []byte(`{"base_url": "`+srv.URL+`"`+tt.setting+`}`), 0o600); err != nil {
				t.Fatal(err)
			}

			var out, errOut bytes.Buffer
			if code := run(context.Background(), append([]string{"-p", "go", "--config", cfg}, tt.flags...), &out, &errOut); code != 0 {
				t.Fatalf("exit code %d, stderr: %s", code, errOut.String())
			}

			body, err := json.Marshal(requests()[0])
			if err != nil {
				t.Fatal(err)
			}
			first := string(body)
			// The todo tool and the guidance about tools come and go with the built-in ones.
			for _, text := range []string{`"name":"read_file"`, `"name":"shell"`, `"name":"web_fetch"`, `"name":"web_search"`, `"name":"todo"`, "# Using tools"} {
				if strings.Contains(first, text) != tt.want {
					t.Errorf("the request holds %q: %v, want %v", text, !tt.want, tt.want)
				}
			}
		})
	}
}

func TestAPromptRunReadsAFileOfTheWorkingDirectoryWithoutAsking(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("the launch is on Friday\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv, requests := callingModel(t, "read_file", `"{\"path\":\"notes.txt\"}"`)

	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"-p", "go", "--base-url", srv.URL}, &out, &errOut); code != 0 {
		t.Fatalf("exit code %d, stderr: %s", code, errOut.String())
	}

	if got := requests(); len(got) != 2 || !strings.Contains(got[1], "the launch is on Friday") {
		t.Errorf("the second request should carry the file: %v", got)
	}
	if strings.Contains(errOut.String(), "denied") {
		t.Errorf("reading asked for approval: %s", errOut.String())
	}
}

// The page is on this machine, so it takes the setting; and the user wrote its address, so a -p run needs no --yes.
func TestAllowPrivateFetchReachesTheWebTool(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		t.Run(map[bool]string{false: "by default", true: "allowed"}[allowed], func(t *testing.T) {
			isolate(t)
			site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "the page on this machine")
			}))
			t.Cleanup(site.Close)
			model, requests := callingModel(t, "web_fetch", `"{\"url\":\"`+site.URL+`/\"}"`)
			cfg := filepath.Join(t.TempDir(), "config.json")
			content := `{"base_url": "` + model.URL + `", "allow_private_fetch": ` + map[bool]string{false: "false", true: "true"}[allowed] + `}`
			if err := os.WriteFile(cfg, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}

			var out, errOut bytes.Buffer
			if code := run(context.Background(), []string{"-p", "read " + site.URL + "/", "--config", cfg}, &out, &errOut); code != 0 {
				t.Fatalf("exit code %d, stderr: %s", code, errOut.String())
			}

			second := requests()[1]
			if got := strings.Contains(second, "the page on this machine"); got != allowed {
				t.Errorf("fetched = %v: %s", got, second)
			}
			if strings.Contains(errOut.String(), "denied") {
				t.Errorf("an address the user wrote asked: %s", errOut.String())
			}
		})
	}
}

func TestBuiltinToolsStayWhenServersJoin(t *testing.T) {
	for _, off := range []bool{false, true} {
		t.Run(map[bool]string{false: "with built-ins", true: "--no-builtin"}[off], func(t *testing.T) {
			isolate(t)
			model, requests := modelServer(t)
			args := []string{"-p", "go", "--config", mcpConfig(t, model.URL, localServer(""))}
			if off {
				args = append(args, "--no-builtin")
			}

			var out, errOut bytes.Buffer
			if code := run(context.Background(), args, &out, &errOut); code != 0 {
				t.Fatalf("exit code %d, stderr: %s", code, errOut.String())
			}

			first := requests()[0]
			if !strings.Contains(first, `"local__echo"`) || !strings.Contains(first, `"name":"todo"`) {
				t.Errorf("the server's tool and todo belong in the request: %s", first)
			}
			if got := strings.Contains(first, `"name":"read_file"`); got == off {
				t.Errorf("read_file offered = %v with --no-builtin = %v", got, off)
			}
		})
	}
}
