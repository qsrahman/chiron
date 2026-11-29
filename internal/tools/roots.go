package tools

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// roots are the directory trees the file tools may use. An os.Root does the confining: it refuses "..", and a
// symlink that leaves its tree, and does so when the file is opened, so nothing can change in between.
type roots []root

type root struct {
	fs *os.Root
	// spellings are the absolute paths the directory is known by: as given, and with its symlinks followed (on
	// macOS the temporary directory is under /var, a symlink to /private/var).
	spellings []string
}

// openRoots opens the directories. They are looked up in the order given.
func openRoots(dirs ...string) (roots, error) {
	var list roots
	for _, dir := range dirs {
		abs, err := filepath.Abs(dir)
		if err != nil {
			list.close()
			return nil, fmt.Errorf("opening %s: %w", dir, err)
		}
		r, err := os.OpenRoot(abs)
		if err != nil {
			list.close()
			return nil, fmt.Errorf("opening %s: %w", dir, err)
		}
		spellings := []string{abs}
		if resolved, err := filepath.EvalSymlinks(abs); err == nil && resolved != abs {
			spellings = append(spellings, resolved)
		}
		list = append(list, root{fs: r, spellings: spellings})
	}
	return list, nil
}

func (rs roots) close() {
	for _, r := range rs {
		r.fs.Close()
	}
}

// location is a path the model named, found inside a root.
type location struct {
	root  *os.Root
	name  string // relative to the root, which is what its methods take
	abs   string // the same place as an absolute path
	shown string // as the model wrote it, for messages
}

// find turns the model's path into a place inside a root. "~" is the home directory and a relative path starts at the
// first root, the working directory. ".." is collapsed before the roots are compared, so what is checked is what is
// opened. Symlinks are left to the root, which refuses one that leaves it when the file is used.
func (rs roots) find(path string) (location, error) {
	switch {
	case strings.TrimSpace(path) == "":
		return location{}, errors.New("the path is empty")
	case strings.ContainsRune(path, 0):
		return location{}, fmt.Errorf("not a valid path: %q", path)
	}
	abs := path
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return location{}, fmt.Errorf("cannot expand %s: %w", path, err)
		}
		abs = filepath.Join(home, strings.TrimPrefix(path, "~"))
	}
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(rs[0].spellings[0], abs)
	}
	abs = filepath.Clean(abs)

	for _, r := range rs {
		for _, dir := range r.spellings {
			name, err := filepath.Rel(dir, abs)
			if err == nil && filepath.IsLocal(name) {
				return location{root: r.fs, name: name, abs: abs, shown: path}, nil
			}
		}
	}
	var allowed []string
	for _, r := range rs {
		allowed = append(allowed, r.spellings[0])
	}
	return location{}, fmt.Errorf("access denied: %s is outside the directories the file tools may use (%s). If you need it, ask the user",
		path, strings.Join(slices.Compact(allowed), ", "))
}

// brokenLink says that the path goes through a symlink whose target does not exist, and which; nil if it does not.
// Without this such a path is only "not found", or "file exists" when something is to be made below it.
func (l location) brokenLink() error {
	prefix := ""
	for part := range strings.SplitSeq(l.name, string(filepath.Separator)) {
		prefix = filepath.Join(prefix, part)
		info, err := l.root.Lstat(prefix)
		if err != nil {
			return nil
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		if _, err := l.root.Stat(prefix); errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s goes through a symbolic link whose target does not exist: %s", l.shown, prefix)
		}
	}
	return nil
}

// explain words an error of the root's file calls for the model.
func (l location) explain(err error) error {
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) {
		return err
	}
	// The package has no exported value for this one.
	if pathErr.Err.Error() == "path escapes from parent" {
		return fmt.Errorf("access denied: %s goes through a symlink that leaves the allowed directory, or one with an absolute target, which is refused even when it stays inside. Use the path of the file itself, or ask the user", l.shown)
	}
	return fmt.Errorf("%s: %w", l.shown, pathErr.Err)
}
