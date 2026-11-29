//go:build unix

package tools

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// What a command printed, made fit for the model.

const (
	// maxCommandBytes is the output returned, of both streams together. With the lines around it, a result stays well
	// under the cut the agent makes at 20 KiB.
	maxCommandBytes = 15_000
	// errorShare is what stderr is sure of when both streams are too long.
	errorShare = 4_500
	// savedFor is how long a saved output is kept.
	savedFor = 24 * time.Hour
)

type commandResult struct {
	status         string // why it failed, or "" if it succeeded; the first line of the result
	stdout, stderr []byte
	note           string
}

// outputStore saves outputs too long to return, in a directory of the temporary directory that only this user can
// read.
type outputStore struct {
	dir   string
	saved atomic.Int64
}

func newOutputStore(tempDir string) *outputStore {
	return &outputStore{dir: filepath.Join(tempDir, "chiron-output-"+strconv.Itoa(os.Getuid()))}
}

// open makes the directory, and refuses one that someone else made or can get into: the temporary directory may be
// shared.
func (s *outputStore) open() error {
	if err := os.Mkdir(s.dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(s.dir)
	if err != nil {
		return err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 || !ok || int(owner.Uid) != os.Getuid() {
		return fmt.Errorf("%s is not a private directory of this user", s.dir)
	}
	return nil
}

// prune removes the outputs saved more than savedFor before now. Whatever cannot be removed is left.
func (s *outputStore) prune(now time.Time) {
	if s.open() != nil {
		return
	}
	entries, _ := os.ReadDir(s.dir)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() && now.Sub(info.ModTime()) > savedFor {
			os.Remove(filepath.Join(s.dir, e.Name()))
		}
	}
}

// save writes the text to a new file and returns its path.
func (s *outputStore) save(text string) (string, error) {
	if err := s.open(); err != nil {
		return "", err
	}
	name := fmt.Sprintf("%d-%d-%d.txt", time.Now().Unix(), os.Getpid(), s.saved.Add(1))
	path := filepath.Join(s.dir, name)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, err = file.WriteString(text)
	return path, errors.Join(err, file.Close())
}

// render lays a result out: why it failed, the output with stderr labelled, and any note. Output that is too long
// keeps its start and its end, and all of it is saved to a file that the last line names.
func (s *outputStore) render(r commandResult) string {
	out, errOut := cleanOutput(r.stdout), cleanOutput(r.stderr)
	outLimit, errLimit := shares(len(out), len(errOut))
	text := layout(r, cut(out, outLimit), cut(errOut, errLimit))
	if len(out) <= outLimit && len(errOut) <= errLimit {
		return text
	}
	path, err := s.save(layout(r, out, errOut) + "\n")
	if err != nil {
		return text + "\n[the whole output could not be saved: " + err.Error() + "]"
	}
	return text + "\n[the whole output is in " + path + ": read the part you need with read_file]"
}

func layout(r commandResult, stdout, stderr string) string {
	var parts []string
	if r.status != "" {
		parts = append(parts, r.status)
	}
	switch {
	case stderr != "":
		if stdout != "" {
			parts = append(parts, "[stdout]", stdout)
		}
		parts = append(parts, "[stderr]", stderr)
	case stdout != "":
		parts = append(parts, stdout)
	}
	if r.note != "" {
		parts = append(parts, r.note)
	}
	if len(parts) == 0 {
		return "(no output)"
	}
	return strings.Join(parts, "\n")
}

// shares divides maxCommandBytes between the two streams: what one does not need, the other gets.
func shares(stdout, stderr int) (int, int) {
	forErr := min(stderr, max(errorShare, maxCommandBytes-stdout))
	return maxCommandBytes - forErr, forErr
}

// cut keeps the start (a quarter) and the end of a text over the limit, and says how much is missing: a failing build
// says what went wrong last.
func cut(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	head, tail := limit/4, len(text)-(limit-limit/4)
	for head > 0 && !utf8.RuneStart(text[head]) {
		head--
	}
	for tail < len(text) && !utf8.RuneStart(text[tail]) {
		tail++
	}
	return fmt.Sprintf("%s\n[... %d bytes left out ...]\n%s", text[:head], tail-head, text[tail:])
}

// cleanOutput is output as a terminal would leave it: without escape codes, and with a line that rewrites itself (a
// progress bar) reduced to its last version. Binary output becomes a note.
func cleanOutput(data []byte) string {
	if bytes.IndexByte(data, 0) >= 0 {
		return fmt.Sprintf("[binary output left out: %d bytes]", len(data))
	}
	text := ansi.Strip(strings.ToValidUTF8(string(data), "�"))
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i, line := range lines {
		versions := strings.Split(strings.TrimRight(line, "\r"), "\r")
		lines[i] = versions[len(versions)-1]
	}
	return strings.Trim(strings.Join(lines, "\n"), "\n")
}
