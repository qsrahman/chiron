package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeFile creates a file under dir, with the directories it needs.
func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// repoDir returns a directory that looks like the root of a repository.
func repoDir(t *testing.T) string {
	t.Helper()
	dir := plainDir(t)
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func instructionsFor(t *testing.T, workDir, userDir string) (string, string) {
	t.Helper()
	out, warnings, err := BuildInstructions(context.Background(), workDir, userDir, fixedNow, true)
	if err != nil {
		t.Fatal(err)
	}
	return out, strings.Join(warnings, "\n")
}

func TestProjectFilesAreReadFromTheUserThenTheRepositoryRootDownToTheWorkingDirectory(t *testing.T) {
	outside := plainDir(t)
	writeFile(t, outside, "AGENTS.md", "ABOVE-THE-REPO")
	repo := filepath.Join(outside, "repo")
	writeFile(t, repo, ".git/HEAD", "")
	writeFile(t, repo, "AGENTS.md", "FROM-ROOT")
	writeFile(t, repo, "a/CLAUDE.md", "FROM-MIDDLE")
	writeFile(t, repo, "a/b/AGENTS.md", "FROM-HERE")
	writeFile(t, repo, "a/b/c/AGENTS.md", "BELOW")
	user := t.TempDir()
	writeFile(t, user, "AGENTS.md", "FROM-USER")

	out, warnings := instructionsFor(t, filepath.Join(repo, "a", "b"), user)

	last := -1
	for _, want := range []string{"FROM-USER", "FROM-ROOT", "FROM-MIDDLE", "FROM-HERE"} {
		at := strings.Index(out, want)
		if at <= last {
			t.Fatalf("%s is missing or out of order:\n%s", want, out)
		}
		last = at
	}
	for _, not := range []string{"ABOVE-THE-REPO", "BELOW"} {
		if strings.Contains(out, not) {
			t.Errorf("%s should not be read", not)
		}
	}
	if warnings != "" {
		t.Errorf("unexpected warnings: %s", warnings)
	}
}

func TestOutsideARepositoryOnlyTheWorkingDirectoryIsRead(t *testing.T) {
	parent := plainDir(t)
	writeFile(t, parent, "AGENTS.md", "FROM-PARENT")
	writeFile(t, parent, "work/AGENTS.md", "FROM-HERE")

	out, _ := instructionsFor(t, filepath.Join(parent, "work"), "")

	if !strings.Contains(out, "FROM-HERE") || strings.Contains(out, "FROM-PARENT") {
		t.Errorf("wrong files read:\n%s", out)
	}
}

// A cloned repository chooses where its links point, and what is read here goes to the model's server unasked.
func TestAProjectFileThatLinksOutOfTheRepositoryIsNotRead(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret")
	writeFile(t, filepath.Dir(secret), "secret", "PLANTED-SECRET")
	for name, link := range map[string]func(repo string) string{
		"absolute": func(string) string { return secret },
		"relative": func(repo string) string { rel, _ := filepath.Rel(repo, secret); return rel },
	} {
		t.Run(name, func(t *testing.T) {
			repo := repoDir(t)
			if err := os.Symlink(link(repo), filepath.Join(repo, "AGENTS.md")); err != nil {
				t.Fatal(err)
			}

			out, warnings := instructionsFor(t, repo, "")

			if strings.Contains(out, "PLANTED-SECRET") {
				t.Error("a file outside the repository is in the instructions")
			}
			if !strings.Contains(warnings, "AGENTS.md") {
				t.Errorf("the refused file is not reported: %q", warnings)
			}
		})
	}
}

func TestALinkThatStaysInTheRepositoryIsFollowed(t *testing.T) {
	repo := repoDir(t)
	writeFile(t, repo, "docs/rules.md", "FROM-DOCS")
	if err := os.Mkdir(filepath.Join(repo, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../docs/rules.md", filepath.Join(repo, "sub", "AGENTS.md")); err != nil {
		t.Fatal(err)
	}

	out, _ := instructionsFor(t, filepath.Join(repo, "sub"), "")

	if !strings.Contains(out, "FROM-DOCS") {
		t.Errorf("the linked file was not read:\n%s", out)
	}
}

// The user's own file may be a link anywhere, as in a repository of dotfiles.
func TestTheUsersFileMayLinkAnywhere(t *testing.T) {
	target := t.TempDir()
	writeFile(t, target, "rules.md", "FROM-DOTFILES")
	user := t.TempDir()
	if err := os.Symlink(filepath.Join(target, "rules.md"), filepath.Join(user, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}

	out, _ := instructionsFor(t, plainDir(t), user)

	if !strings.Contains(out, "FROM-DOTFILES") {
		t.Errorf("the user's file was not read:\n%s", out)
	}
}

// All files share one limit, and the nearest are the last to lose their text.
func TestTheLimitIsSharedAndTheNearestFileComesFirst(t *testing.T) {
	repo := repoDir(t)
	writeFile(t, repo, "AGENTS.md", "ROOT-START"+strings.Repeat("x", projectFileLimit))
	writeFile(t, repo, "a/AGENTS.md", "NEAR-"+strings.Repeat("y", projectFileLimit-100)+"-NEAR-END")
	user := t.TempDir()
	writeFile(t, user, "AGENTS.md", "FROM-USER")

	out, warnings := instructionsFor(t, filepath.Join(repo, "a"), user)

	if !strings.Contains(out, "-NEAR-END") || !strings.Contains(out, "ROOT-START") {
		t.Error("the nearest file should be whole and the next one in what is left")
	}
	if strings.Count(out, "x")+strings.Count(out, "y") > projectFileLimit+1000 {
		t.Error("the files together are over the limit")
	}
	if strings.Contains(out, "FROM-USER") || !strings.Contains(warnings, user) {
		t.Errorf("a file with no room left should be left out and reported: %q", warnings)
	}
}
