package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tree makes base/work (the first root), base/tmp (the second), and base/work-other and base/secret outside both.
func tree(t *testing.T) (base string, rs roots) {
	t.Helper()
	base = t.TempDir()
	for _, dir := range []string{"work/sub", "tmp", "work-other", "home"} {
		if err := os.MkdirAll(filepath.Join(base, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	put(t, filepath.Join(base, "work/sub/in.txt"), "inside")
	put(t, filepath.Join(base, "work-other/out.txt"), "outside")
	put(t, filepath.Join(base, "secret"), "secret")

	rs, err := openRoots(filepath.Join(base, "work"), filepath.Join(base, "tmp"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rs.close)
	return base, rs
}

func put(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func link(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
}

// read goes the whole way a tool does: find the place, then let the root open it.
func read(rs roots, path string) (string, error) {
	l, err := rs.find(path)
	if err != nil {
		return "", err
	}
	data, err := l.root.ReadFile(l.name)
	if err != nil {
		return "", l.explain(err)
	}
	return string(data), nil
}

func TestRoots(t *testing.T) {
	base, rs := tree(t)
	work := filepath.Join(base, "work")
	put(t, filepath.Join(base, "tmp/scratch"), "scratch")
	link(t, "sub/in.txt", filepath.Join(work, "inner"))
	link(t, "../secret", filepath.Join(work, "escape"))
	link(t, "..", filepath.Join(work, "up"))
	link(t, filepath.Join(work, "sub/in.txt"), filepath.Join(work, "absolute"))
	link(t, work, filepath.Join(base, "alias"))
	t.Setenv("HOME", work)

	tests := []struct {
		name, path string
		want       string // the content read
		wantErr    string
	}{
		{name: "relative", path: "sub/in.txt", want: "inside"},
		{name: "absolute inside the working directory", path: filepath.Join(work, "sub/in.txt"), want: "inside"},
		{name: "absolute inside the temporary directory", path: filepath.Join(base, "tmp/scratch"), want: "scratch"},
		{name: "dot dot that stays inside", path: "sub/../sub/in.txt", want: "inside"},
		{name: "home", path: "~/sub/in.txt", want: "inside"},
		{name: "relative symlink inside", path: "inner", want: "inside"},
		{name: "dot dot out", path: "../secret", wantErr: "outside the directories"},
		{name: "sibling with the same prefix", path: filepath.Join(base, "work-other/out.txt"), wantErr: "outside the directories"},
		{name: "elsewhere", path: "/etc/hosts", wantErr: "outside the directories"},
		{name: "symlink out", path: "escape", wantErr: "symlink that leaves"},
		{name: "through a symlink out", path: "up/secret", wantErr: "symlink that leaves"},
		{name: "absolute symlink inside", path: "absolute", wantErr: "absolute target"},
		{name: "a symlink to a root is not a spelling of it", path: filepath.Join(base, "alias/sub/in.txt"), wantErr: "outside the directories"},
		{name: "empty", path: " ", wantErr: "empty"},
		{name: "NUL byte", path: "a\x00b", wantErr: "not a valid path"},
		{name: "missing", path: "nothing", wantErr: "nothing: no such file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := read(rs, tt.path)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("read(%q) = %q, %v; want an error with %q", tt.path, got, err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("read(%q) = %q, %v; want %q", tt.path, got, err, tt.want)
			}
		})
	}
}

// A root opened by a path that goes through a symlink is found by both of its spellings.
func TestRootsBothSpellings(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(real, "f"), "x")
	link(t, real, filepath.Join(base, "alias"))
	resolved, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}

	rs, err := openRoots(filepath.Join(base, "alias"))
	if err != nil {
		t.Fatal(err)
	}
	defer rs.close()
	for _, path := range []string{"f", filepath.Join(base, "alias/f"), filepath.Join(resolved, "f")} {
		if got, err := read(rs, path); got != "x" {
			t.Errorf("read(%q) = %q, %v", path, got, err)
		}
	}
}

func TestOpenRootsMissingDirectory(t *testing.T) {
	if _, err := openRoots(t.TempDir(), filepath.Join(t.TempDir(), "no")); err == nil {
		t.Error("a directory that is not there should be an error")
	}
}
