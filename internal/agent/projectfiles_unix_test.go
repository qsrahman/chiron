//go:build unix

package agent

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// Opening a named pipe blocks until something writes to it.
func TestANamedPipeAsAProjectOrUserFileIsNotOpened(t *testing.T) {
	repo, user := repoDir(t), t.TempDir()
	for _, dir := range []string{repo, user} {
		if err := syscall.Mkfifo(filepath.Join(dir, "AGENTS.md"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	_, warnings := instructionsFor(t, repo, user)

	if strings.Count(warnings, "not a regular file") != 2 {
		t.Errorf("warnings = %q", warnings)
	}
}
