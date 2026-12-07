package agent

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// projectFiles are looked up in each directory, first match wins. AGENTS.md is the shared convention; CLAUDE.md is
// accepted because many projects only have that one.
var projectFiles = []string{"AGENTS.md", "CLAUDE.md"}

// projectFileLimit keeps huge project files from filling the context window. All of them share it.
const projectFileLimit = 32 * 1024

// projectDoc is one file of instructions as it goes into the prompt.
type projectDoc struct {
	Path, Text string
	Truncated  bool
}

// instructionFile is a file that may be read: path is what it is called, and open reads it.
type instructionFile struct {
	path string
	open func() (*os.File, error)
}

// readProjectDocs returns the user's own AGENTS.md (from userDir, which may be "") and those of the project, from the
// root of the repository down to workDir, so that the most specific comes last. Outside a repository only workDir is
// looked at. A file that cannot be used never stops the agent from starting: it is left out, with a warning.
//
// A project's files are opened through an os.Root of the repository, which refuses a link that leads out of it: what is
// read here is sent to the model's server without anyone being asked, and a cloned repository chooses where its links
// point. The user's own file may link anywhere.
func readProjectDocs(workDir, userDir string) (docs []projectDoc, warnings []string) {
	warn := func(path string, err error) {
		warnings = append(warnings, fmt.Sprintf("%s was not read: %v", path, err))
	}

	var files []instructionFile // the most general first
	if userDir != "" {
		path := filepath.Join(userDir, projectFiles[0])
		if info, err := os.Stat(path); err == nil {
			if info.Mode().IsRegular() {
				files = append(files, instructionFile{path, func() (*os.File, error) { return os.Open(path) }})
			} else {
				warn(path, errors.New("not a regular file"))
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			warn(path, err)
		}
	}

	if real, err := filepath.EvalSymlinks(workDir); err == nil {
		workDir = real
	}
	top := repositoryRoot(workDir)
	root, err := os.OpenRoot(top)
	if err != nil {
		warn(top, err)
	} else {
		defer root.Close()
		var project []instructionFile
		for dir := workDir; ; dir = filepath.Dir(dir) {
			for _, name := range projectFiles {
				path := filepath.Join(dir, name)
				rel, err := filepath.Rel(top, path)
				if err != nil {
					warn(path, err)
					continue
				}
				// Checked before opening: a named pipe would block for ever.
				info, err := root.Stat(rel)
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				if err == nil && !info.Mode().IsRegular() {
					err = errors.New("not a regular file")
				}
				if err != nil {
					warn(path, err)
					continue
				}
				project = append(project, instructionFile{path, func() (*os.File, error) { return root.Open(rel) }})
				break
			}
			if dir == top {
				break
			}
		}
		slices.Reverse(project)
		files = append(files, project...)
	}

	// The room is given out from the nearest file up, so that the most specific one is the last to be cut.
	room := projectFileLimit
	for _, file := range slices.Backward(files) {
		if room == 0 {
			warn(file.path, fmt.Errorf("nearer files already fill the %d bytes", projectFileLimit))
			continue
		}
		data, err := readStart(file, room+1)
		if err != nil {
			warn(file.path, err)
			continue
		}
		truncated := len(data) > room
		if truncated {
			data = data[:room]
		}
		room -= len(data)
		// A cut can land inside a multi-byte character.
		if text := strings.TrimSpace(strings.ToValidUTF8(string(data), "")); text != "" {
			docs = append(docs, projectDoc{file.path, text, truncated})
		}
	}
	slices.Reverse(docs)
	return docs, warnings
}

// readStart reads at most limit bytes of a file.
func readStart(file instructionFile, limit int) ([]byte, error) {
	f, err := file.open()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, int64(limit)))
}

// repositoryRoot is the nearest directory at or above dir that holds a .git entry (a file in a worktree), or dir itself
// when there is none.
func repositoryRoot(dir string) string {
	for at := dir; ; at = filepath.Dir(at) {
		if _, err := os.Lstat(filepath.Join(at, ".git")); err == nil {
			return at
		}
		if filepath.Dir(at) == at {
			return dir
		}
	}
}
