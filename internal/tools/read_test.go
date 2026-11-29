package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// workspace is a temporary working directory with its file tools.
func workspace(t *testing.T) (dir string, f *Files) {
	t.Helper()
	dir = t.TempDir()
	f, err := OpenFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	return dir, f
}

// toolNamed returns one of the file tools.
func toolNamed(t *testing.T, f *Files, name string) Tool {
	t.Helper()
	for _, tool := range f.Tools() {
		if tool.Name() == name {
			return tool
		}
	}
	t.Fatalf("no tool %q", name)
	return nil
}

func TestReadFile(t *testing.T) {
	dir, f := workspace(t)
	put(t, filepath.Join(dir, "three"), "one\ntwo\nthree\n")
	put(t, filepath.Join(dir, "crlf"), byteOrderMark+"one\r\ntwo\r\n")
	put(t, filepath.Join(dir, "open"), "no newline")
	put(t, filepath.Join(dir, "blank"), "")
	put(t, filepath.Join(dir, "nul"), "a\x00b")
	put(t, filepath.Join(dir, "latin1"), "caf\xe9\n")
	put(t, filepath.Join(dir, "README.md"), "x")
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name, args string
		want       string
		wantErr    string
	}{
		{name: "whole", args: `{"path":"three"}`, want: "1| one\n2| two\n3| three"},
		{name: "offset", args: `{"path":"three","offset":2}`, want: "2| two\n3| three"},
		{name: "limit", args: `{"path":"three","limit":1}`, want: "1| one\n[showing lines 1-1; more lines follow. Continue with offset=2]"},
		{name: "offset and limit to the end", args: `{"path":"three","offset":3,"limit":1}`, want: "3| three"},
		{name: "past the end", args: `{"path":"three","offset":9}`, want: "[offset 9 is past the end of the file, which has 3 lines]"},
		{name: "negative", args: `{"path":"three","offset":-1}`, wantErr: "must not be negative"},
		{name: "byte order mark and CRLF", args: `{"path":"crlf"}`, want: "1| one\n2| two"},
		{name: "no final newline", args: `{"path":"open"}`, want: "1| no newline"},
		{name: "empty", args: `{"path":"blank"}`, want: "(empty file)"},
		{name: "binary", args: `{"path":"nul"}`, wantErr: "nul: it looks like a binary file"},
		{name: "not UTF-8", args: `{"path":"latin1"}`, wantErr: "not valid UTF-8"},
		{name: "directory", args: `{"path":"sub"}`, wantErr: "is a directory"},
		{name: "pipe", args: `{"path":"pipe"}`, wantErr: "not a regular file"},
		{name: "close name", args: `{"path":"readme.txt"}`, wantErr: "file not found: readme.txt. Did you mean: README.md?"},
		{name: "nothing close", args: `{"path":"zzz"}`, wantErr: "file not found: zzz"},
		{name: "outside", args: `{"path":"/etc/hosts"}`, wantErr: "access denied"},
		{name: "unknown argument", args: `{"path":"three","lines":2}`, wantErr: "unknown field"},
	}
	read := toolNamed(t, f, "read_file")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := read.Run(context.Background(), tt.args)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Run(%s) = %q, %v; want an error with %q", tt.args, got, err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("Run(%s) = %q, %v; want %q", tt.args, got, err, tt.want)
			}
		})
	}
}

// Following the footers reads every line of a long file exactly once, and each result with its footer is small enough
// to pass the agent's cut whole.
func TestReadFileInParts(t *testing.T) {
	dir, f := workspace(t)
	var want []string
	for i := range 2000 {
		want = append(want, fmt.Sprintf("line %d é%s", i+1, strings.Repeat("x", i%40)))
	}
	put(t, filepath.Join(dir, "long"), strings.Join(want, "\n")+"\n")

	var got []string
	offset := 1
	for range 100 {
		out, err := f.read(context.Background(), readArgs{Path: "long", Offset: offset})
		if err != nil {
			t.Fatal(err)
		}
		if len(out) > maxReadBytes+200 {
			t.Fatalf("a result of %d bytes", len(out))
		}
		lines := strings.Split(out, "\n")
		last := lines[len(lines)-1]
		more := strings.HasPrefix(last, "[showing lines ")
		if more {
			lines = lines[:len(lines)-1]
		}
		for _, line := range lines {
			text, found := strings.CutPrefix(line, fmt.Sprintf("%d| ", len(got)+1))
			if !found {
				t.Fatalf("line %d is numbered wrong: %.40q", len(got)+1, line)
			}
			got = append(got, text)
		}
		if !more {
			break
		}
		if _, err := fmt.Sscanf(last[strings.Index(last, "offset="):], "offset=%d]", &offset); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("read %d lines of %d, or they differ", len(got), len(want))
	}
}

func TestReadFileCutsLongLines(t *testing.T) {
	dir, f := workspace(t)
	// A two-byte character straddles the cut, and the line is far longer than the reader's buffer.
	long := "x" + strings.Repeat("é", 100_000)
	put(t, filepath.Join(dir, "min"), long+"\nafter\n")
	put(t, filepath.Join(dir, "exact"), strings.Repeat("y", maxLineBytes)+"\r\n")

	out, err := f.read(context.Background(), readArgs{Path: "min"})
	if err != nil {
		t.Fatal(err)
	}
	want := "1| x" + strings.Repeat("é", (maxLineBytes-1)/2) + fmt.Sprintf("... [line cut: it is %d bytes long]", len(long)) + "\n2| after"
	if out != want {
		t.Errorf("got %d bytes ending %q", len(out), out[max(0, len(out)-80):])
	}
	if out, err := f.read(context.Background(), readArgs{Path: "exact"}); err != nil || out != "1| "+strings.Repeat("y", maxLineBytes) {
		t.Errorf("a line of exactly the limit should be whole: %d bytes, %v", len(out), err)
	}
}

func TestReadFileCancelled(t *testing.T) {
	dir, f := workspace(t)
	put(t, filepath.Join(dir, "f"), "x\n")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.read(ctx, readArgs{Path: "f"}); err != context.Canceled {
		t.Errorf("err = %v", err)
	}
}
