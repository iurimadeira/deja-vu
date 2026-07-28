package projectid

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "README"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "README")
	git(t, dir, "commit", "-qm", "root")
	return dir
}

func TestResolveUsesCanonicalOriginAcrossWorktrees(t *testing.T) {
	repo := newRepo(t)
	git(t, repo, "remote", "add", "origin", "git@github.com:IuriMadeira/Deja-Vu.git")
	worktree := filepath.Join(t.TempDir(), "checkout")
	git(t, repo, "worktree", "add", "-q", "-b", "other", worktree)

	want := "git:github.com/iurimadeira/deja-vu"
	for _, path := range []string{repo, worktree, filepath.Join(worktree, "nested")} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		got, err := Resolve(path)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID != want || got.Source != "origin" || got.Label != "deja-vu" {
			t.Fatalf("Resolve(%q) = %+v", path, got)
		}
	}
}

func TestResolveFallsBackToRootCommitThenPath(t *testing.T) {
	repo := newRepo(t)
	root := git(t, repo, "rev-list", "--max-parents=0", "HEAD")
	got, err := Resolve(repo)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "git-root:"+root || got.Source != "root" {
		t.Fatalf("repo identity = %+v", got)
	}

	dir := t.TempDir()
	a, err := Resolve(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Resolve(dir)
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != b.ID || !strings.HasPrefix(a.ID, "path:") || a.Source != "path" {
		t.Fatalf("path identities = %+v %+v", a, b)
	}
}

func TestNormalizeRemote(t *testing.T) {
	cases := map[string]string{
		"https://GitHub.com/IuriMadeira/Deja-Vu.git": "github.com/iurimadeira/deja-vu",
		"ssh://git@example.com:22/Org/Repo.git":      "example.com/Org/Repo",
		"git@example.com:Org/Repo.git":               "example.com/Org/Repo",
	}
	for input, want := range cases {
		if got, ok := normalizeRemote(input); !ok || got != want {
			t.Errorf("normalizeRemote(%q) = %q, %v; want %q", input, got, ok, want)
		}
	}
}

func TestResolveMapsForeignWorkspacePathsToLocalMainCheckout(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo := filepath.Join(home, "workspace", "app")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q")
	git(t, repo, "remote", "add", "origin", "https://github.com/acme/app.git")

	for _, foreign := range []string{
		"/Users/other/workspace/app/subdir",
		"/Users/other/workspace/.worktrees/app/change",
	} {
		got, err := Resolve(foreign)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID != "git:github.com/acme/app" {
			t.Fatalf("Resolve(%q) = %+v", foreign, got)
		}
	}
}
