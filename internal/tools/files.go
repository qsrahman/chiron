package tools

import (
	"cmp"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed descriptions/*.md
var descriptions embed.FS

// description is what the model is told about a built-in tool. It panics for a tool without one, a programming error.
func description(tool string) string {
	text, err := descriptions.ReadFile("descriptions/" + tool + ".md")
	if err != nil {
		panic(err)
	}
	return strings.TrimSpace(string(text))
}

// maxSuggestions is how many close names a "file not found" error offers.
const maxSuggestions = 3

// Files are the built-in tools that work on this machine and what they share: the directories they may use, which
// files the model has seen, which write_file asks about before it overwrites one, and the commands that are running.
type Files struct {
	roots   roots
	running processes

	mu   sync.Mutex // read_file calls run at the same time
	seen map[string]stamp
}

// stamp is enough to tell whether a file has changed since it was read.
type stamp struct {
	modified time.Time
	size     int64
}

func stampOf(info os.FileInfo) stamp { return stamp{info.ModTime(), info.Size()} }

// resolved is the path with its symlinks followed, so that one file is known by one name; the path itself if it
// cannot be, as for a file that is not there yet.
func resolved(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		return filepath.Join(dir, filepath.Base(path))
	}
	return path
}

func (f *Files) record(l location, s stamp) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen[resolved(l.abs)] = s
}

func (f *Files) seenStamp(l location) (stamp, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.seen[resolved(l.abs)]
	return s, ok
}

func (f *Files) forget() {
	f.mu.Lock()
	defer f.mu.Unlock()
	clear(f.seen)
}

// OpenFiles confines the file tools to the given directories. A relative path starts at the first, the working
// directory.
func OpenFiles(workDir string, others ...string) (*Files, error) {
	rs, err := openRoots(append([]string{workDir}, others...)...)
	if err != nil {
		return nil, err
	}
	return &Files{roots: rs, seen: map[string]stamp{}}, nil
}

// Close kills the commands still running, as when the program quits in the middle of one, and releases the
// directories.
func (f *Files) Close() {
	f.running.killAll()
	f.roots.close()
}

// Tools returns the file tools.
func (f *Files) Tools() []Tool { return []Tool{f.readTool(), f.writeTool(), f.editTool()} }

// open opens a regular file for reading. A pipe, socket or device is refused: opening a pipe nobody writes to blocks
// for ever. O_NONBLOCK covers a file that is swapped for a pipe between the check and the open.
func (f *Files) open(l location) (*os.File, os.FileInfo, error) {
	info, err := l.root.Stat(l.name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, f.notFound(l)
	}
	if err != nil {
		return nil, nil, l.explain(err)
	}
	if err := regular(l, info); err != nil {
		return nil, nil, err
	}
	file, err := l.root.OpenFile(l.name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, l.explain(err)
	}
	info, err = file.Stat()
	if err == nil {
		err = regular(l, info)
	}
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	return file, info, nil
}

// regular says what is wrong with something that is not a regular file.
func regular(l location, info os.FileInfo) error {
	switch {
	case info.IsDir():
		return fmt.Errorf("%s is a directory, not a file: list it with a shell command (ls) or another tool that lists files", l.shown)
	case !info.Mode().IsRegular():
		return fmt.Errorf("%s is not a regular file (it is a pipe, socket or device)", l.shown)
	}
	return nil
}

// notFound is the error for a file that is not there, with the names in its directory that are close to it.
func (f *Files) notFound(l location) error {
	if err := l.brokenLink(); err != nil {
		return err
	}
	message := "file not found: " + l.shown
	dir, err := l.root.Open(filepath.Dir(l.name))
	if err != nil {
		return errors.New(message)
	}
	defer dir.Close()
	names, _ := dir.Readdirnames(-1) // whatever could be listed is worth comparing

	want := filepath.Base(l.name)
	scores := map[string]float64{}
	var near []string
	for _, name := range names {
		if score := similarity(want, name); score >= similarEnough {
			scores[name] = score
			near = append(near, name)
		}
	}
	// The closest first.
	slices.SortFunc(near, func(a, b string) int {
		return cmp.Or(cmp.Compare(scores[b], scores[a]), strings.Compare(a, b))
	})
	if len(near) == 0 {
		return errors.New(message)
	}
	near = near[:min(len(near), maxSuggestions)]
	for i, name := range near {
		near[i] = filepath.Join(filepath.Dir(l.shown), name)
	}
	return fmt.Errorf("%s. Did you mean: %s?", message, strings.Join(near, ", "))
}
