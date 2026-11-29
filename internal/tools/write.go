package tools

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aymanbagabas/go-udiff"
)

// maxEditBytes is the largest file that is read whole: to edit it, or to show what overwriting it would change.
const maxEditBytes = 8 << 20

type writeArgs struct {
	Path    string `json:"path" jsonschema:"the file: a path relative to the working directory, an absolute one, or one starting with ~/"`
	Content string `json:"content" jsonschema:"the complete new content of the file"`
}

type editArgs struct {
	Path       string `json:"path" jsonschema:"the file: a path relative to the working directory, an absolute one, or one starting with ~/"`
	OldText    string `json:"old_text" jsonschema:"the text to replace, copied from the file with its indentation; it must match one place unless replace_all is true"`
	NewText    string `json:"new_text" jsonschema:"what to put in place of the whole of old_text, the lines that stay included; empty to delete it"`
	ReplaceAll bool   `json:"replace_all,omitempty" jsonschema:"change every place old_text is found; only when the user wants all of them changed (default false)"`
}

// change is what a call to write_file or edit_file would do, worked out without writing anything. The prompt shows it
// and the call does it, so that what the user is shown is what is done.
type change struct {
	at            location
	before, after string
	exists        bool
	opaque        bool        // the file is not text, or too large: there is no old text to compare with
	stamp         stamp       // of the file as it was read for this change
	mode          os.FileMode // of the file that is replaced
	summary       string      // one line for the prompt
	done          string      // what the model is told afterwards
}

// changeTool is a tool that changes a file: it checks the whole call before the user is asked, and shows them a diff.
type changeTool[Args any] struct {
	typedTool[Args]
	files *Files
	plan  func(Args) (change, error)
}

func newChangeTool[Args any](f *Files, name string, plan func(Args) (change, error)) Tool {
	run := func(ctx context.Context, args Args) (string, error) {
		c, err := plan(args) // again: the file may have changed while the user was asked
		if err != nil {
			return "", err
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return c.done, f.apply(c)
	}
	typed := MustNew(name, description(name), false, run).(typedTool[Args])
	return changeTool[Args]{typedTool: typed, files: f, plan: plan}
}

// Validate refuses a call that cannot succeed.
func (t changeTool[Args]) Validate(arguments string) error {
	args, err := t.check(arguments)
	if err != nil {
		return err
	}
	_, err = t.plan(args)
	return err
}

// Describe is the approval prompt: the file, and the difference the call would make.
func (t changeTool[Args]) Describe(arguments string) Prompt {
	args, err := t.check(arguments)
	var c change
	if err == nil {
		c, err = t.plan(args)
	}
	if err != nil { // the file changed since Validate; the call fails the same way if it is allowed
		return Prompt{Summary: "Call " + t.Name(), Details: FormatArguments(arguments) + "\n\n" + err.Error()}
	}
	return Prompt{Summary: c.summary, Details: c.details(), Diff: true}
}

// Forget drops what is known to have been read.
func (t changeTool[Args]) Forget() { t.files.forget() }

func (f *Files) writeTool() Tool { return newChangeTool(f, "write_file", f.planWrite) }
func (f *Files) editTool() Tool  { return newChangeTool(f, "edit_file", f.planEdit) }

// target finds the file a call is to change. It is never reached through a symlink in the last place of the path: the
// change would go somewhere else than the prompt names. info is nil for a file that does not exist.
func (f *Files) target(path string) (location, os.FileInfo, error) {
	l, err := f.roots.find(path)
	if err != nil {
		return l, nil, err
	}
	info, err := l.root.Lstat(l.name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return l, nil, l.brokenLink()
	case err != nil:
		return l, nil, l.explain(err)
	case info.Mode()&fs.ModeSymlink != 0:
		return l, nil, fmt.Errorf("%s is a symbolic link; change the file it points to instead", path)
	case info.IsDir():
		return l, nil, fmt.Errorf("%s is a directory, not a file", path)
	case info.Mode().IsRegular() && info.Mode().Perm()&0o222 == 0:
		// Renaming a new file over it would get past the protection.
		return l, nil, fmt.Errorf("%s is read-only (it has no write permission): ask the user before changing that", path)
	}
	return l, info, regular(l, info)
}

func (f *Files) planWrite(a writeArgs) (change, error) {
	l, info, err := f.target(a.Path)
	if err != nil {
		return change{}, err
	}
	lines := countLines(a.Content)
	if info == nil {
		return change{
			at: l, after: a.Content,
			summary: "Create " + visiblePath(a.Path),
			done:    fmt.Sprintf("Created %s (%s)", a.Path, counted(lines, "line")),
		}, nil
	}

	// Overwriting needs the model to have seen what it replaces.
	switch seen, ok := f.seenStamp(l); {
	case !ok:
		return change{}, fmt.Errorf("%s exists and you have not read it in this session: read it with read_file first, then write it, or change part of it with edit_file", a.Path)
	case seen != stampOf(info):
		return change{}, fmt.Errorf("%s has changed since you last read it: read it again before you write it", a.Path)
	}

	c := change{
		at: l, after: a.Content, exists: true, stamp: stampOf(info), mode: info.Mode().Perm(),
		summary: "Overwrite " + visiblePath(a.Path),
		done:    fmt.Sprintf("Overwrote %s (%s)", a.Path, counted(lines, "line")),
	}
	before, _, err := f.readText(l)
	if err != nil {
		c.opaque = true
		return c, nil
	}
	c.before = before
	// The model never sees a byte order mark and would drop it.
	if strings.HasPrefix(before, byteOrderMark) && !strings.HasPrefix(c.after, byteOrderMark) {
		c.after = byteOrderMark + c.after
	}
	if c.before == c.after {
		return change{}, fmt.Errorf("no change: %s already has this content", a.Path)
	}
	return c, nil
}

func (f *Files) planEdit(a editArgs) (change, error) {
	l, _, err := f.target(a.Path)
	if err != nil {
		return change{}, err
	}
	before, info, err := f.readText(l)
	if err != nil {
		return change{}, err
	}
	text, mark := strings.CutPrefix(before, byteOrderMark)
	after, count, err := editText(text, a.OldText, a.NewText, a.ReplaceAll, a.Path)
	if err != nil {
		return change{}, err
	}
	if mark {
		after = byteOrderMark + after
	}
	replaced := counted(count, "replacement")
	return change{
		at: l, before: before, after: after, exists: true, stamp: stampOf(info), mode: info.Mode().Perm(),
		summary: fmt.Sprintf("Edit %s (%s)", visiblePath(a.Path), replaced),
		done:    fmt.Sprintf("Edited %s (%s)", a.Path, replaced),
	}, nil
}

// readText reads a whole file that is text and not too large.
func (f *Files) readText(l location) (string, os.FileInfo, error) {
	file, info, err := f.open(l)
	if err != nil {
		return "", nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxEditBytes+1))
	switch {
	case err != nil:
		return "", nil, l.explain(err)
	case len(data) > maxEditBytes:
		return "", nil, fmt.Errorf("%s is too large to edit (over %d MiB); use a shell command", l.shown, maxEditBytes>>20)
	case bytes.IndexByte(data, 0) >= 0:
		return "", nil, fmt.Errorf("%s: %w", l.shown, errBinary)
	case !utf8.Valid(data): // writing it back would damage it
		return "", nil, fmt.Errorf("%s: %w", l.shown, errNotUTF8)
	}
	return string(data), info, nil
}

// apply writes a change.
func (f *Files) apply(c change) error {
	// An edit of a file that was not read, or was changed by someone else since, does not make it read.
	seen, ok := f.seenStamp(c.at)
	known := !c.exists || (ok && seen == c.stamp)

	var err error
	if c.exists {
		err = replaceFile(c.at, c.after, c.mode)
	} else {
		err = createFile(c.at, c.after)
	}
	if err != nil {
		return c.at.explain(err)
	}
	if known {
		if info, err := c.at.root.Lstat(c.at.name); err == nil {
			f.record(c.at, stampOf(info))
		}
	}
	return nil
}

// createFile makes a new file, and the directories it needs. It fails if something is there by now.
func createFile(l location, content string) error {
	if err := l.root.MkdirAll(filepath.Dir(l.name), 0o777); err != nil {
		return err
	}
	file, err := l.root.OpenFile(l.name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return err
	}
	_, err = file.WriteString(content)
	if err = errors.Join(err, file.Close()); err != nil {
		l.root.Remove(l.name) // half a file is worse than none
	}
	return err
}

// replaceFile writes the new content next to the file and renames it over the file, so that a failure leaves the file
// as it was.
func replaceFile(l location, content string, mode os.FileMode) (err error) {
	temporary := filepath.Join(filepath.Dir(l.name), ".chiron-"+rand.Text()+".tmp")
	file, err := l.root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			l.root.Remove(temporary)
		}
	}()
	_, err = file.WriteString(content)
	// Chmod, since the mode given to OpenFile is cut down by the umask.
	if err = errors.Join(err, file.Chmod(mode), file.Close()); err != nil {
		return err
	}
	return l.root.Rename(temporary, l.name)
}

// details is the change as the prompt shows it: the file first, so that it is in sight, then a unified diff.
func (c change) details() string {
	head := visiblePath(c.at.abs)
	if real := resolved(c.at.abs); real != c.at.abs {
		head += " (through a symbolic link: " + visiblePath(real) + ")"
	}
	switch {
	case !c.exists:
		head += fmt.Sprintf(" (new file, %s)", counted(countLines(c.after), "line"))
	case c.opaque:
		head += " (the old content cannot be shown: it is not text, or too large; all of it is replaced)"
	}

	before, after := c.before, c.after
	// Where both sides use CRLF throughout, showing every \r would only hide the change. Any difference in line
	// endings is shown.
	if allCRLF(before) && allCRLF(after) {
		before, after = strings.ReplaceAll(before, "\r\n", "\n"), strings.ReplaceAll(after, "\r\n", "\n")
	}
	if strings.HasPrefix(before, byteOrderMark) && strings.HasPrefix(after, byteOrderMark) {
		before, after = before[len(byteOrderMark):], after[len(byteOrderMark):]
	}
	// The two header lines name the files, which head has done.
	_, diff, found := strings.Cut(udiff.Unified("a", "b", before, after), "\n@@")
	if !found {
		return head
	}
	return head + "\n@@" + strings.TrimSuffix(diff, "\n")
}

// visiblePath quotes a path with a line break or another control character in it, which could pass for part of the diff.
func visiblePath(path string) string {
	if strings.ContainsFunc(path, unicode.IsControl) {
		return fmt.Sprintf("%q", path)
	}
	return path
}

func allCRLF(text string) bool {
	n := strings.Count(text, "\n")
	return n > 0 && strings.Count(text, "\r\n") == n
}

func countLines(text string) int {
	n := strings.Count(text, "\n")
	if text != "" && !strings.HasSuffix(text, "\n") {
		n++
	}
	return n
}

func counted(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
