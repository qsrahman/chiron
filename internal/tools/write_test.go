package tools

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// call runs a tool as the agent does: the arguments are checked first, then it runs.
func call(t *testing.T, f *Files, name string, args any) (string, error) {
	t.Helper()
	tool := toolNamed(t, f, name)
	raw := arguments(t, args)
	if err := tool.(Validator).Validate(raw); err != nil {
		return "", err
	}
	return tool.Run(context.Background(), raw)
}

func arguments(t *testing.T, args any) string {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func content(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// changeOutside is a change made by someone else, with a time that differs however coarse the file system's clock is.
func changeOutside(t *testing.T, path, text string) {
	t.Helper()
	put(t, path, text)
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
}

func wantError(t *testing.T, err error, text string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), text) {
		t.Fatalf("err = %v, want one with %q", err, text)
	}
}

func TestWriteCreatesFilesAndDirectories(t *testing.T) {
	dir, f := workspace(t)

	out, err := call(t, f, "write_file", writeArgs{Path: "a/b/c.txt", Content: "one\ntwo\n"})

	if err != nil || out != "Created a/b/c.txt (2 lines)" {
		t.Fatalf("%q, %v", out, err)
	}
	if got := content(t, filepath.Join(dir, "a/b/c.txt")); got != "one\ntwo\n" {
		t.Errorf("content = %q", got)
	}
	// The model chose every byte of it, so it may write it again without reading it, and again after that.
	for _, text := range []string{"three", "four"} {
		if out, err = call(t, f, "write_file", writeArgs{Path: "a/b/c.txt", Content: text}); err != nil || out != "Overwrote a/b/c.txt (1 line)" {
			t.Fatalf("%q, %v", out, err)
		}
	}
}

func TestOverwritingNeedsACurrentRead(t *testing.T) {
	dir, f := workspace(t)
	path := filepath.Join(dir, "f")
	put(t, path, "mine\n")
	write := writeArgs{Path: "f", Content: "new\n"}

	_, err := call(t, f, "write_file", write)
	wantError(t, err, "you have not read it")

	if _, err := call(t, f, "read_file", readArgs{Path: "f", Offset: 9}); err != nil {
		t.Fatal(err)
	}
	_, err = call(t, f, "write_file", write)
	wantError(t, err, "you have not read it") // nothing of it was shown

	if _, err := call(t, f, "read_file", readArgs{Path: "./f"}); err != nil {
		t.Fatal(err)
	}
	changeOutside(t, path, "theirs\n")
	_, err = call(t, f, "write_file", write)
	wantError(t, err, "has changed since you last read it")
	if got := content(t, path); got != "theirs\n" {
		t.Fatalf("content = %q", got)
	}

	if _, err := call(t, f, "read_file", readArgs{Path: path}); err != nil { // another spelling of the same file
		t.Fatal(err)
	}
	if _, err := call(t, f, "write_file", write); err != nil {
		t.Fatal(err)
	}
}

func TestEditingUpdatesWhatWasSeenOnlyForAFileThatWasRead(t *testing.T) {
	dir, f := workspace(t)
	path := filepath.Join(dir, "f")
	edit := func(old, new string) {
		t.Helper()
		if _, err := call(t, f, "edit_file", editArgs{Path: "f", OldText: old, NewText: new}); err != nil {
			t.Fatal(err)
		}
	}
	overwrite := func() error {
		_, err := call(t, f, "write_file", writeArgs{Path: "f", Content: "whole"})
		return err
	}

	put(t, path, "a b c\n")
	edit("a", "A") // no read is needed to edit
	wantError(t, overwrite(), "you have not read it")

	if _, err := call(t, f, "read_file", readArgs{Path: "f"}); err != nil {
		t.Fatal(err)
	}
	changeOutside(t, path, "A b c d\n")
	edit("b", "B") // the edit finds its text, but the model has not seen the " d"
	wantError(t, overwrite(), "has changed since")

	if _, err := call(t, f, "read_file", readArgs{Path: "f"}); err != nil {
		t.Fatal(err)
	}
	edit("c", "C")
	if err := overwrite(); err != nil {
		t.Fatal(err)
	}
}

func TestForgetDropsWhatWasRead(t *testing.T) {
	_, f := workspace(t)
	if _, err := call(t, f, "write_file", writeArgs{Path: "f", Content: "a"}); err != nil {
		t.Fatal(err)
	}

	toolNamed(t, f, "write_file").(Forgetter).Forget()

	_, err := call(t, f, "write_file", writeArgs{Path: "f", Content: "b"})
	wantError(t, err, "you have not read it")
}

func TestChangesKeepTheModeAndTheByteOrderMark(t *testing.T) {
	dir, f := workspace(t)
	path := filepath.Join(dir, "run.sh")
	put(t, path, byteOrderMark+"echo a\r\necho b\r\n")
	if err := os.Chmod(path, 0o751); err != nil {
		t.Fatal(err)
	}

	out, err := call(t, f, "edit_file", editArgs{Path: "run.sh", OldText: "echo a", NewText: "echo A"})
	if err != nil || out != "Edited run.sh (1 replacement)" {
		t.Fatalf("%q, %v", out, err)
	}
	if got := content(t, path); got != byteOrderMark+"echo A\r\necho b\r\n" {
		t.Errorf("after the edit: %q", got)
	}
	if _, err := call(t, f, "read_file", readArgs{Path: "run.sh"}); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, f, "write_file", writeArgs{Path: "run.sh", Content: "echo c\n"}); err != nil {
		t.Fatal(err)
	}

	if got := content(t, path); got != byteOrderMark+"echo c\n" {
		t.Errorf("after the write: %q", got)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o751 {
		t.Errorf("mode = %v, %v", info.Mode(), err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("a temporary file was left: %v", entries)
	}
}

func TestAFailedWriteLeavesTheFile(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write anywhere")
	}
	dir, f := workspace(t)
	path := filepath.Join(dir, "f")
	put(t, path, "old")
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	_, err := call(t, f, "edit_file", editArgs{Path: "f", OldText: "old", NewText: "new"})

	wantError(t, err, "permission denied")
	if got := content(t, path); got != "old" {
		t.Errorf("content = %q", got)
	}
}

// Each of these must be refused by Validate, so that the user is never asked, and must change nothing.
func TestCallsThatCannotSucceed(t *testing.T) {
	dir, f := workspace(t)
	outside := t.TempDir()
	put(t, filepath.Join(outside, "o"), "keep")
	put(t, filepath.Join(dir, "f"), "x x\n")
	put(t, filepath.Join(dir, "bin"), "x\x00")
	put(t, filepath.Join(dir, "latin1"), "x\xe9")
	put(t, filepath.Join(dir, "huge"), "x"+strings.Repeat(" ", maxEditBytes))
	link(t, "f", filepath.Join(dir, "link"))
	link(t, "nowhere", filepath.Join(dir, "dangling"))
	link(t, outside, filepath.Join(dir, "away"))
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, f, "read_file", readArgs{Path: "f"}); err != nil {
		t.Fatal(err)
	}

	write := func(path, text string) writeArgs { return writeArgs{Path: path, Content: text} }
	edit := func(path, old string) editArgs { return editArgs{Path: path, OldText: old, NewText: "y"} }
	tests := []struct {
		tool, want string
		args       any
	}{
		{"write_file", "access denied", write("../up", "y")},
		{"write_file", "access denied", write(filepath.Join(outside, "o"), "y")},
		{"write_file", "symlink that leaves", write("away/new", "y")},
		{"write_file", "symbolic link", write("link", "y")},
		{"write_file", "symbolic link", write("dangling", "y")},
		{"write_file", "symbolic link", write("away", "y")},
		{"write_file", "is a directory", write("sub", "y")},
		{"write_file", "not a regular file", write("pipe", "y")},
		{"write_file", "not a directory", write("f/under", "y")},
		{"write_file", "already has this content", write("f", "x x\n")},
		{"write_file", "invalid arguments", map[string]any{"path": "n", "content": "y", "append": true}},
		{"write_file", "invalid arguments", map[string]any{"path": "n"}},
		{"edit_file", "matches 2 places", edit("f", "x")},
		{"edit_file", "could not find", edit("f", "zz")},
		{"edit_file", "file not found: g", edit("g", "x")},
		{"edit_file", "symbolic link", edit("link", "x x")},
		{"edit_file", "symlink that leaves", edit("away/o", "keep")},
		{"edit_file", "binary", edit("bin", "x")},
		{"edit_file", "UTF-8", edit("latin1", "x")},
		{"edit_file", "too large", edit("huge", "x")},
		{"edit_file", "is a directory", edit("sub", "x")},
		{"edit_file", "not a regular file", edit("pipe", "x")},
		{"edit_file", "invalid arguments", map[string]any{"path": "f", "old_text": "x x"}},
	}
	before := snapshot(t, dir, outside)
	for _, tt := range tests {
		err := toolNamed(t, f, tt.tool).(Validator).Validate(arguments(t, tt.args))
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s %v: err = %v, want one with %q", tt.tool, tt.args, err, tt.want)
		}
		// Run refuses them too, for a file that changes between the check and the call. (Arguments cannot change: the
		// agent never runs a call whose arguments Validate refused.)
		if tt.want == "invalid arguments" {
			continue
		}
		if _, err := toolNamed(t, f, tt.tool).Run(context.Background(), arguments(t, tt.args)); err == nil {
			t.Errorf("%s %v ran", tt.tool, tt.args)
		}
	}
	if after := snapshot(t, dir, outside); after != before {
		t.Errorf("something changed:\n%s\nwas:\n%s", after, before)
	}
}

// snapshot lists every file under the directories with its type and size.
func snapshot(t *testing.T, dirs ...string) string {
	t.Helper()
	var out strings.Builder
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if !d.IsDir() {
				out.WriteString(path + " " + info.Mode().String() + " " + info.ModTime().String() + "\n")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out.String()
}

// A link that leads nowhere is named as such: not "file exists" after the user was asked, and not a suggestion of
// itself.
func TestBrokenSymlinks(t *testing.T) {
	dir, f := workspace(t)
	link(t, "nowhere", filepath.Join(dir, "dangling"))
	link(t, "gone/deeper", filepath.Join(dir, "away"))
	before := snapshot(t, dir)

	for _, tt := range []struct {
		tool, link string
		args       any
	}{
		{"read_file", "dangling", readArgs{Path: "dangling"}},
		{"read_file", "dangling", readArgs{Path: "dangling/x"}},
		{"write_file", "dangling", writeArgs{Path: "dangling/x", Content: "y"}},
		{"write_file", "away", writeArgs{Path: "away/sub/x", Content: "y"}},
		{"edit_file", "away", editArgs{Path: "away/x", OldText: "a", NewText: "b"}},
	} {
		_, err := call(t, f, tt.tool, tt.args)
		want := "goes through a symbolic link whose target does not exist: " + tt.link
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s %+v: err = %v, want one with %q", tt.tool, tt.args, err, want)
		}
	}
	if after := snapshot(t, dir); after != before {
		t.Errorf("something changed:\n%s", after)
	}
}

// Replacing a file by renaming another over it would get past its permissions, so a file that was made read-only is
// refused.
func TestReadOnlyFilesAreNotChanged(t *testing.T) {
	dir, f := workspace(t)
	path := filepath.Join(dir, "locked")
	put(t, path, "keep\n")
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, f, "read_file", readArgs{Path: "locked"}); err != nil {
		t.Fatal(err)
	}

	for tool, args := range map[string]any{
		"write_file": writeArgs{Path: "locked", Content: "new"},
		"edit_file":  editArgs{Path: "locked", OldText: "keep", NewText: "new"},
	} {
		_, err := call(t, f, tool, args)
		wantError(t, err, "locked is read-only")
	}
	if got := content(t, path); got != "keep\n" {
		t.Errorf("content = %q", got)
	}
}

func TestValidateAndDescribeWriteNothing(t *testing.T) {
	dir, f := workspace(t)
	put(t, filepath.Join(dir, "f"), "a\nb\n")
	before := snapshot(t, dir)

	for name, args := range map[string]any{
		"write_file": writeArgs{Path: "new/file", Content: "x"},
		"edit_file":  editArgs{Path: "f", OldText: "a", NewText: "A"},
	} {
		tool, raw := toolNamed(t, f, name), arguments(t, args)
		if err := tool.(Validator).Validate(raw); err != nil {
			t.Fatal(err)
		}
		tool.(Describer).Describe(raw)
	}

	if after := snapshot(t, dir); after != before {
		t.Errorf("something changed:\n%s", after)
	}
	if _, err := os.Stat(filepath.Join(dir, "new")); err == nil {
		t.Error("a directory was made before the answer")
	}
}

func TestThePromptShowsTheFileAndTheDifference(t *testing.T) {
	dir, f := workspace(t)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(dir, "f"), "one\ntwo\nthree\n")
	put(t, filepath.Join(dir, "crlf"), byteOrderMark+"one\r\ntwo\r\n")
	put(t, filepath.Join(dir, "bin"), "\x00\x01")
	for _, name := range []string{"f", "crlf"} {
		if _, err := call(t, f, "read_file", readArgs{Path: name}); err != nil {
			t.Fatal(err)
		}
	}
	// A binary file can be overwritten only if it was text when it was read.
	toolNamed(t, f, "write_file")
	l, err := f.roots.find("bin")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "bin"))
	if err != nil {
		t.Fatal(err)
	}
	f.record(l, stampOf(info))
	at := func(name string) string { return filepath.Join(dir, name) }
	through := func(name string) string {
		if real == dir {
			return at(name)
		}
		return at(name) + " (through a symbolic link: " + filepath.Join(real, name) + ")"
	}

	tests := []struct {
		name, tool string
		args       any
		summary    string
		details    string
	}{
		{"edit", "edit_file", editArgs{Path: "f", OldText: "two", NewText: "2"}, "Edit f (1 replacement)",
			through("f") + "\n@@ -1,3 +1,3 @@\n one\n-two\n+2\n three"},
		{"new file", "write_file", writeArgs{Path: "n", Content: "a\nb\n"}, "Create n",
			through("n") + " (new file, 2 lines)\n@@ -0,0 +1,2 @@\n+a\n+b"},
		{"empty new file", "write_file", writeArgs{Path: "n"}, "Create n", through("n") + " (new file, 0 lines)"},
		{"overwrite", "write_file", writeArgs{Path: "f", Content: "one\n"}, "Overwrite f",
			through("f") + "\n@@ -1,3 +1 @@\n one\n-two\n-three"},
		{"CRLF throughout is not shown", "edit_file", editArgs{Path: "crlf", OldText: "two", NewText: "2"}, "Edit crlf (1 replacement)",
			through("crlf") + "\n@@ -1,2 +1,2 @@\n one\n-two\n+2"},
		{"a change of line endings is shown", "write_file", writeArgs{Path: "crlf", Content: "one\ntwo\n"}, "Overwrite crlf",
			through("crlf") + "\n@@ -1,2 +1,2 @@\n-one\r\n-two\r\n+one\n+two"},
		{"a missing final newline", "write_file", writeArgs{Path: "f", Content: "one\ntwo\nthree"}, "Overwrite f",
			through("f") + "\n@@ -1,3 +1,3 @@\n one\n two\n-three\n+three\n\\ No newline at end of file"},
		{"not text", "write_file", writeArgs{Path: "bin", Content: "now text\n"}, "Overwrite bin",
			through("bin") + " (the old content cannot be shown: it is not text, or too large; all of it is replaced)\n@@ -0,0 +1 @@\n+now text"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool, raw := toolNamed(t, f, tt.tool), arguments(t, tt.args)
			if err := tool.(Validator).Validate(raw); err != nil {
				t.Fatal(err)
			}
			p := tool.(Describer).Describe(raw)
			want := Prompt{Summary: tt.summary, Details: tt.details, Diff: true}
			if p != want {
				t.Errorf("prompt = %#v\nwant     %#v", p, want)
			}
		})
	}
}

func TestAPathCannotPassForPartOfTheDiff(t *testing.T) {
	_, f := workspace(t)

	p := toolNamed(t, f, "write_file").(Describer).Describe(arguments(t, writeArgs{Path: "a\n@@ safe", Content: "x"}))

	if first, _, _ := strings.Cut(p.Details, "\n"); !strings.Contains(first, `a\n@@ safe`) {
		t.Errorf("details = %q", p.Details)
	}
	if strings.Contains(p.Summary, "\n") {
		t.Errorf("summary = %q", p.Summary)
	}
}

// A file that appears or changes while the user is asked is not overwritten.
func TestAChangeWhileTheUserIsAsked(t *testing.T) {
	dir, f := workspace(t)
	write := toolNamed(t, f, "write_file")
	create := arguments(t, writeArgs{Path: "n", Content: "model"})
	if err := write.(Validator).Validate(create); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(dir, "n"), "user")

	_, err := write.Run(context.Background(), create)

	wantError(t, err, "you have not read it")
	if got := content(t, filepath.Join(dir, "n")); got != "user" {
		t.Errorf("content = %q", got)
	}
}

func TestACancelledCallWritesNothing(t *testing.T) {
	dir, f := workspace(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := toolNamed(t, f, "write_file").Run(ctx, arguments(t, writeArgs{Path: "n", Content: "x"}))

	if err != context.Canceled {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "n")); err == nil {
		t.Error("the file was written")
	}
}

func TestBuiltinDefinitions(t *testing.T) {
	_, f := workspace(t)
	for _, tool := range f.Tools() {
		spec := tool.Spec().OfFunction
		if spec.Description.Value == "" {
			t.Errorf("%s has no description", spec.Name)
		}
		properties := spec.Parameters["properties"].(map[string]any)
		if len(properties) == 0 {
			t.Errorf("%s has no parameters", spec.Name)
		}
		for name, p := range properties {
			if d, _ := p.(map[string]any)["description"].(string); d == "" {
				t.Errorf("%s: the parameter %s has no description", spec.Name, name)
			}
		}
		if got, want := tool.ReadOnly(), spec.Name == "read_file"; got != want {
			t.Errorf("%s: ReadOnly() = %v", spec.Name, got)
		}
	}
}

func TestMustNewRefusesBadNamesAndDescriptions(t *testing.T) {
	for _, bad := range []struct{ name, description string }{
		{"", "d"}, {"has space", "d"}, {"a.b", "d"}, {strings.Repeat("a", 65), "d"}, {"ok", " \n"},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("MustNew(%q, %q) did not panic", bad.name, bad.description)
				}
			}()
			MustNew(bad.name, bad.description, true, func(context.Context, struct{}) (string, error) { return "", nil })
		}()
	}
	MustNew(strings.Repeat("a", 64), "d", true, func(context.Context, struct{}) (string, error) { return "", nil })
}
